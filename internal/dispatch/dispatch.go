// Package dispatch is the dispatcher's contract: the types and interfaces
// every implementation provides, and the behavior they must have. It holds
// no implementation. The acceptance suite is in dispatchtest.
//
// The dispatcher keeps a durable, append-only log of events, runs tasks
// through their life (pending, running, waiting, done, failed), fires
// schedules, and records in the log every transition it makes, so that what
// did not happen is visible too. All of it must survive the dispatcher's
// process dying at any moment (R6).
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"carman/internal/dispatch/cron"
)

// Event is one entry in the log. The field names follow the CloudEvents
// attributes of the same names (id, type, source, subject, time, data).
type Event struct {
	// ID is unique in the log. Emitting an event whose ID the log already
	// has changes nothing and is not an error, even if the other fields
	// differ: the first one stays.
	ID string `json:"id"`
	// Type, for example "task.finished". Required.
	Type string `json:"type"`
	// Source says who emitted it. Required.
	Source string `json:"source"`
	// Subject is what the event is about, for example a task's ID.
	Subject string `json:"subject,omitempty"`
	// Time is when it happened. When zero, Emit sets it to the time of
	// appending.
	Time time.Time `json:"time"`
	// Data is the body: JSON, or empty.
	Data json.RawMessage `json:"data,omitempty"`
}

// Record is an event as the log holds it.
type Record struct {
	// Seq is the event's position in the log. It increases along the log
	// but need not be dense.
	Seq int64
	Event
}

// TaskSpec is what a caller submits.
type TaskSpec struct {
	// ID is chosen by the caller. Submitting an ID that exists changes
	// nothing and is not an error: the first spec stays.
	ID string `json:"id"`
	// Class names the kind of work; the starter and admission read it.
	Class string `json:"class"`
	// Priority: higher runs first.
	Priority int `json:"priority"`
	// Payload is passed through to the starter.
	Payload json.RawMessage `json:"payload,omitempty"`
	// StartBy, when not zero, is the time by which the task's first attempt
	// must have started. If it has not, the dispatcher emits one
	// task.not-started event and the task stays pending.
	StartBy time.Time `json:"start_by,omitzero"`
	// AttemptTimeout limits how long one attempt may run, counted from its
	// task.started event. Required, positive.
	AttemptTimeout time.Duration `json:"attempt_timeout"`
	// After, when set, is a class. The task's first attempt does not start
	// while a task of that class submitted before it is pending, running or
	// waiting, however that task ends; Explain says ReasonAfter with the
	// task's ID. A task submitted later never holds it, so two tasks cannot
	// hold each other. Once AfterWithin has passed since the task was
	// submitted it is no longer held: the dispatcher emits one
	// task.after-lapsed event and the task starts as any other would.
	After string `json:"after,omitempty"`
	// AfterWithin is required, positive, when After is set.
	AfterWithin time.Duration `json:"after_within,omitempty"`
	// Pool, when Config.Pools gives it a limit, is counted against that
	// limit and not MaxRunning, and is given to admission with the
	// running tasks of its pool only. A pool with no limit there is the
	// main one's: MaxRunning.
	Pool string `json:"pool,omitempty"`
	// Retries is how many times more the task is tried when an attempt
	// fails: 0, the default, for never, at most MaxRetries. An attempt whose
	// task.finished says failed (or gives no outcome the dispatcher knows)
	// ends the task only once they are spent; before that the dispatcher
	// records task.retrying and the task waits RetryAfter (for an event of
	// type TypeRetry about it, or the deadline), then its next attempt
	// starts as a woken one does. An overrun is not tried again: its work
	// may still be running. Nor is a failed attempt whose task.finished says
	// its work may be done (Finished.MayHaveWorked), or that its command
	// refused what it was given (Finished.Refused).
	Retries int `json:"retries,omitempty"`
	// RetryAfter is how long the task waits before it is tried again:
	// required, positive, with Retries.
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	// RetryDoubles doubles the wait at each retry: RetryAfter before the
	// second attempt, twice that before the third, and so on, so that a
	// few retries outlast an outage of an hour (a notice: ADR
	// 0152) without trying every few minutes.
	RetryDoubles bool `json:"retry_doubles,omitempty"`
}

// MaxRetries bounds TaskSpec.Retries.
const MaxRetries = 10

// Check says whether a task can be submitted.
func (t TaskSpec) Check() error {
	if t.ID == "" || t.Class == "" || t.AttemptTimeout <= 0 {
		return fmt.Errorf("%w: task needs id, class and a positive attempt timeout", ErrInvalid)
	}
	if t.Retries < 0 || t.Retries > MaxRetries || t.RetryAfter < 0 || (t.Retries > 0) != (t.RetryAfter > 0) {
		return fmt.Errorf("%w: a task tried again needs retries (at most %d) and a positive wait, together", ErrInvalid, MaxRetries)
	}
	if (t.After != "") != (t.AfterWithin > 0) || t.AfterWithin < 0 {
		return fmt.Errorf("%w: a task after another needs a class and a positive wait, together", ErrInvalid)
	}
	return nil
}

// State is where a task is in its life.
type State string

const (
	// Pending: submitted or woken, not yet started. A start that has been
	// called but has not yet returned success is still pending.
	Pending State = "pending"
	// Running: the starter returned success for the current attempt, and
	// no task.finished for it has been acted on.
	Running State = "running"
	// Waiting: the current attempt finished asking to wait for an event.
	Waiting State = "waiting"
	// Done and Failed are final.
	Done   State = "done"
	Failed State = "failed"
)

// Attempt is what the starter is given. Attempts are numbered from 1; the
// number goes up only when a waiting task is woken.
type Attempt struct {
	Task   TaskSpec
	Number int
	// Name is AttemptName(Task.ID, Number): the same every time the same
	// attempt is started again, so that a starter can be idempotent.
	Name string
	// Wake says why this attempt was started; nil for attempt 1.
	Wake *Wake
}

// AttemptName is the name of a task's attempt.
func AttemptName(taskID string, number int) string {
	return taskID + "#" + strconv.Itoa(number)
}

// Wait is what a task waits for: an event with this type and subject that
// comes after, in the log, the task.finished event that asked for the wait,
// or else the deadline.
type Wait struct {
	Type     string    `json:"type"`
	Subject  string    `json:"subject"`
	Deadline time.Time `json:"deadline"`
}

// Wake is why a waiting task became pending again.
type Wake struct {
	Wait Wait `json:"wait"`
	// Event is the event that matched; nil when the deadline passed.
	Event *Event `json:"event,omitempty"`
}

// Starter starts the work for an attempt (in production, a Kubernetes Job).
//
// Start may be called more than once for one attempt: after a crash, or after
// it returned an error. It is never called for an attempt once a
// task.finished event for that attempt is in the log, nor for an attempt
// whose task has moved on (overran, waiting, woken, final).
//
// An error means the attempt did not start. The task stays pending and the
// same attempt is started again later, subject to the running limit and
// admission as before.
type Starter interface {
	Start(ctx context.Context, a Attempt) error
}

// Admission says whether task may start now, given the tasks that are
// running (including any whose start is in progress). When it says no, the
// task stays pending, reason is shown by Explain, and it is asked again
// later. A task held back does not hold back tasks after it in order.
type Admission func(ctx context.Context, task TaskSpec, running []TaskSpec) (ok bool, reason string)

// Config is what a dispatcher instance is given when it starts.
type Config struct {
	Starter Starter
	// Admission is nil to admit everything.
	Admission Admission
	// MaxRunning limits how many tasks are running (or being started) at
	// once, of those in no pool Pools names. Must be positive.
	MaxRunning int
	// Pools are limits of their own: a task whose Pool is named here is
	// counted against it, apart from MaxRunning and the other pools. A
	// limit must be positive.
	Pools map[string]int
}

// PoolOf is the pool a task is counted in under cfg: its own when cfg
// gives it a limit, else the main one ("").
func (cfg Config) PoolOf(t TaskSpec) string {
	if t.Pool != "" && cfg.Pools[t.Pool] > 0 {
		return t.Pool
	}
	return ""
}

// Limit is how many tasks of a pool may run at once.
func (cfg Config) Limit(pool string) int {
	if pool == "" {
		return cfg.MaxRunning
	}
	return cfg.Pools[pool]
}

// Schedule submits a task at every tick: every Interval, or at the times a
// cron expression names in a time zone.
//
// With Interval, ticks are the multiples of Interval since the Unix epoch,
// so they are the same in every instance. With Cron, they are the instants
// at which the wall clock of TimeZone reads a time the expression matches
// (package cron says how a change of clock is treated). The first tick a
// schedule fires is the first one after it was declared. For tick T the
// task is Template with ID ScheduledTaskID(Name, T), and StartBy
// T+StartWithin when StartWithin is positive.
//
// When ticks have passed without firing (the dispatcher was down), it fires
// once, for the latest tick that has passed, and emits one schedule.missed
// event whose data says how many ticks were skipped. Schedules that fire
// together are submitted in the order of the ticks they fire, earliest
// first, so that a task after another (TaskSpec.After) is submitted after it.
type Schedule struct {
	// Name identifies the schedule. Declaring a name again replaces its
	// timing and template and keeps what it has fired.
	Name string `json:"name"`
	// Interval is a whole number of seconds, at least one. Exactly one of
	// Interval and Cron is set.
	Interval time.Duration `json:"interval,omitempty"`
	// Cron is five fields (minute hour day month weekday), or six with
	// seconds first; TimeZone is an IANA name, UTC when empty.
	Cron     string `json:"cron,omitempty"`
	TimeZone string `json:"time_zone,omitempty"`
	// Template is the task to submit; its ID and StartBy are ignored.
	Template    TaskSpec      `json:"template"`
	StartWithin time.Duration `json:"start_within,omitempty"`
}

// Check says whether a schedule can be declared.
func (s Schedule) Check() error {
	if s.Name == "" {
		return fmt.Errorf("%w: a schedule needs a name", ErrInvalid)
	}
	if s.Template.Class == "" || s.Template.AttemptTimeout <= 0 {
		return fmt.Errorf("%w: schedule template needs a class and a positive attempt timeout", ErrInvalid)
	}
	tmpl := s.Template
	tmpl.ID = s.Name
	if err := tmpl.Check(); err != nil {
		return err
	}
	if (s.Interval != 0) == (s.Cron != "") {
		return fmt.Errorf("%w: a schedule has an interval or a cron expression, not both or neither", ErrInvalid)
	}
	if s.Cron != "" {
		if _, err := cron.Parse(s.Cron, s.TimeZone); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return nil
	}
	if s.TimeZone != "" {
		return fmt.Errorf("%w: a time zone goes with a cron expression", ErrInvalid)
	}
	if s.Interval < time.Second || s.Interval%time.Second != 0 {
		return fmt.Errorf("%w: schedule needs an interval of whole seconds", ErrInvalid)
	}
	return nil
}

// Latest is the latest tick at or before now, or the zero time when there
// is none (or the schedule does not check).
func (s Schedule) Latest(now time.Time) time.Time {
	if s.Cron == "" {
		if s.Interval < time.Second {
			return time.Time{}
		}
		iv := int64(s.Interval / time.Second)
		sec := now.Unix()
		return time.Unix(sec-sec%iv, 0).UTC()
	}
	e, err := cron.Parse(s.Cron, s.TimeZone)
	if err != nil {
		return time.Time{}
	}
	return e.Prev(now).UTC()
}

// Next is the first tick after t, or the zero time when there is none.
func (s Schedule) Next(t time.Time) time.Time {
	if s.Cron == "" {
		if s.Interval < time.Second {
			return time.Time{}
		}
		return s.Latest(t).Add(s.Interval)
	}
	e, err := cron.Parse(s.Cron, s.TimeZone)
	if err != nil {
		return time.Time{}
	}
	return e.Next(t).UTC()
}

// Due says what a schedule that last fired (or was declared) at last fires
// at now: the latest tick after last and at or before now, and how many
// ticks before it were skipped; the zero time when nothing is due. A count
// above a hundred thousand is given as that.
func (s Schedule) Due(last, now time.Time) (tick time.Time, skipped int) {
	tick = s.Latest(now)
	if tick.IsZero() || !tick.After(last) {
		return time.Time{}, 0
	}
	if s.Cron == "" {
		return tick, int(tick.Sub(last)/s.Interval) - 1
	}
	e, _ := cron.Parse(s.Cron, s.TimeZone)
	return tick, e.Count(last, tick, 100000)
}

// ScheduledTaskID is the ID of the task a schedule submits for a tick.
func ScheduledTaskID(name string, tick time.Time) string {
	return name + "@" + tick.UTC().Format(time.RFC3339)
}

// ReasonKind says why a task is not running.
//
// A pending task's reason is what happened the last time the dispatcher
// considered it. The dispatcher considers pending tasks, in priority order,
// whenever a place under its pool's limit (MaxRunning, or Config.Pools) is free. A task that admission refused
// shows ReasonAdmission until it is considered again, even while the limit
// is reached: the limit is not what holds it, and a place freeing would not
// start it. A task that admission never refused shows ReasonLimit while the
// limit is reached.
type ReasonKind string

const (
	// ReasonNone: nothing holds the task back (it is about to start, or is
	// running, or is final).
	ReasonNone ReasonKind = ""
	// ReasonLimit: as many tasks of its pool are running as its limit
	// (MaxRunning, or Config.Pools), and admission did not refuse the task
	// the last time it was considered.
	ReasonLimit ReasonKind = "limit"
	// ReasonAdmission: admission said no the last time the task was
	// considered; Detail is its reason.
	ReasonAdmission ReasonKind = "admission"
	// ReasonWaiting: Wait says for what and until when.
	ReasonWaiting ReasonKind = "waiting"
	// ReasonStartFailed: the last start call returned an error; Detail is it.
	ReasonStartFailed ReasonKind = "start-failed"
	// ReasonAfter: a task of the class After names, submitted before this
	// one, has not ended; Detail is its ID. It is checked before the limit
	// and admission, and is shown while it holds whatever else would.
	ReasonAfter ReasonKind = "after"
)

// Reason is the explanation Explain gives.
type Reason struct {
	Kind   ReasonKind
	Detail string
	Wait   *Wait
}

// TaskStatus is a task's state and, when it is not running, why.
type TaskStatus struct {
	Spec    TaskSpec
	State   State
	Attempt int // the current or next attempt's number, 0 before the first start
	Reason  Reason
}

// Dispatcher is one running instance. It works from the moment it is
// started until its process stops; it reacts to a submission, an event or a
// passing deadline within about a second. More than one instance may run on
// one database for a short time (a rolling restart); together they still
// start each attempt once and record each transition once.
type Dispatcher interface {
	// Emit appends an event to the log. When it returns nil, the event is
	// durable. Its effects (finishing or waking a task) follow
	// asynchronously.
	Emit(ctx context.Context, e Event) error
	// Events returns up to limit records with Seq greater than after, in
	// log order. A reader that has seen Seq n never later sees a new
	// record with Seq at or below n.
	Events(ctx context.Context, after int64, limit int) ([]Record, error)
	// Submit records a task as pending. When it returns nil, the task is
	// durable and its task.submitted event is in the log.
	Submit(ctx context.Context, t TaskSpec) error
	// Declare records a schedule. Durable when it returns nil.
	Declare(ctx context.Context, s Schedule) error
	// Undeclare removes a schedule: it fires no more, and what it submitted
	// carries on. Removing one that is not there is not an error. Declared
	// again later, it is a new schedule.
	Undeclare(ctx context.Context, name string) error
	// Schedules lists the schedules declared, by name.
	Schedules(ctx context.Context) ([]Schedule, error)
	// Explain returns a task's status, or ErrNotFound.
	Explain(ctx context.Context, taskID string) (TaskStatus, error)
}

var (
	ErrNotFound = errors.New("dispatch: no such task")
	ErrInvalid  = errors.New("dispatch: invalid")
)

// Event types. Those other than TypeFinished are emitted by the dispatcher
// itself, with Source, exactly once per transition however often it crashed,
// and with the ID TransitionID(type, subject, key). Their data is a
// Transition.
const (
	// TypeFinished is emitted from outside, by whatever watches the work.
	// Subject is the task ID; data is a Finished. It is acted on only when
	// its attempt is the task's current one and the task is running or
	// pending; otherwise it is ignored. A pending task's current attempt is
	// the one it would start next: after a crash the dispatcher may not know
	// whether that attempt's start happened, and the watcher's word is taken.
	// The attempt is then not started again, and its task.started is
	// recorded before the outcome, so that the log has every attempt's
	// start before its end.
	TypeFinished = "task.finished"

	TypeSubmitted   = "task.submitted"    // key "": data has Spec
	TypeStarted     = "task.started"      // key attempt name
	TypeDone        = "task.done"         // key attempt name; data has Event
	TypeFailed      = "task.failed"       // key attempt name; data has Event, or Overran
	TypeOverran     = "task.overran"      // key attempt name; precedes its task.failed
	TypeWaiting     = "task.waiting"      // key attempt name; data has Wait
	TypeWoken       = "task.woken"        // key the woken attempt's name; data has Wake
	TypeNotStarted  = "task.not-started"  // key ""; data has StartBy
	TypeMissed      = "schedule.missed"   // subject schedule name; key the tick fired; data has Tick, Skipped
	TypeAfterLapsed = "task.after-lapsed" // key ""; data has After, the ID of the task still not ended
	TypeRetrying    = "task.retrying"     // key attempt name; data has Event and Wait: a failed attempt to be tried again
)

// TypeOverdue is emitted from outside, by whatever watches the work, as
// TypeFinished is: the attempt's work is known to be still running past
// the time its end was due (a session's pod whose Job the cluster has not
// yet ended at its own deadline). Subject is the task ID; data is an
// Overdue. It is acted on only while its attempt is the task's current one
// and running: the attempt is not overrun before Until (its limit is the
// later of its own and Until), and nothing else changes. The event is the
// record; the dispatcher emits no transition for it.
const TypeOverdue = "task.overdue"

// Overdue is the data of a task.overdue event.
type Overdue struct {
	Attempt string    `json:"attempt"`
	Until   time.Time `json:"until"`
	// Why says what is known to run, for whoever reads the log.
	Why string `json:"why,omitempty"`
}

// TypeRetry is what a task to be tried again waits for (TaskSpec.Retries),
// with its ID as the subject. The dispatcher emits none: the deadline wakes
// it, or such an event sooner.
const TypeRetry = "task.retry"

// RetryWait is what a task whose attempt failed waits for, from now,
// retried times already tried again.
func RetryWait(t TaskSpec, now time.Time, retried int) Wait {
	wait := t.RetryAfter
	// Doubled, it stops short of what a duration holds.
	for i := 0; t.RetryDoubles && i < min(retried, MaxRetries) && wait <= math.MaxInt64/2; i++ {
		wait *= 2
	}
	return Wait{Type: TypeRetry, Subject: t.ID, Deadline: now.Add(wait)}
}

// Source is the source of the dispatcher's own events.
const Source = "dispatcher"

// TransitionID is the ID of a dispatcher event.
func TransitionID(typ, subject, key string) string {
	return typ + "/" + subject + "/" + key
}

// Outcome is how an attempt ended.
type Outcome string

const (
	OutcomeDone    Outcome = "done"
	OutcomeFailed  Outcome = "failed"
	OutcomeWaiting Outcome = "waiting"
)

// Finished is the data of a task.finished event.
type Finished struct {
	Attempt string  `json:"attempt"`
	Outcome Outcome `json:"outcome"`
	// Wait is required when Outcome is waiting.
	Wait    *Wait  `json:"wait,omitempty"`
	Message string `json:"message,omitempty"`
	// MayHaveWorked, on a failed attempt, says its work may have been done
	// all the same: its command ended well though its Job failed (its
	// deadline passed as it ended), or it was killed while it ran. Such an
	// attempt ends its task whatever retries are left: work like a notice
	// is better done once than twice.
	MayHaveWorked bool `json:"may_have_worked,omitempty"`
	// Refused, on a failed attempt, says its command refused what it was
	// given (it exited ExitRefused): a notice past the installation's
	// bound. Such an attempt ends its task whatever retries are left: it
	// would be refused the same again.
	Refused bool `json:"refused,omitempty"`
}

// ExitRefused is the exit code of a task's command that refused what it
// was given, as sysexits' EX_DATAERR: notify-owner, the platform's wrapper,
// exits so when the installation's command refuses the notice's words.
const ExitRefused = 65

// Transition is the data of a dispatcher event; only the fields its type
// names are set.
type Transition struct {
	Attempt string     `json:"attempt,omitempty"`
	Spec    *TaskSpec  `json:"spec,omitempty"`
	Event   string     `json:"event,omitempty"` // the task.finished event's ID
	Overran bool       `json:"overran,omitempty"`
	Wait    *Wait      `json:"wait,omitempty"`
	Wake    *Wake      `json:"wake,omitempty"`
	StartBy *time.Time `json:"start_by,omitempty"`
	Tick    *time.Time `json:"tick,omitempty"`
	Skipped int        `json:"skipped,omitempty"`
	After   string     `json:"after,omitempty"`
	// Queued is how long a started attempt waited (task.started).
	Queued *Queued `json:"queued,omitempty"`
}

// Queued is how long an attempt waited before it started (ADR
// 0132): since its task was last made pending (submitted, woken
// for its next attempt), and of that how long its pool was full. A wait
// for anything else (admission, a task it runs after, a start that failed)
// is the difference. Pool is the pool it was counted in ("" the main one).
type Queued struct {
	Pool      string `json:"pool,omitempty"`
	PendingMS int64  `json:"pending_ms"`
	PlaceMS   int64  `json:"place_ms"`
}
