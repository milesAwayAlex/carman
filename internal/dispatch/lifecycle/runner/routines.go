package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// A schedule's tick for an agent under the lifecycle (ADR
// 0103): the dispatcher's task of the tick carries these
// in its payload, and its start makes a lifecycle task for each routine in
// turn, in place of a Job.
const (
	// EnvRoutines are the tick's routines, in order, separated by commas.
	EnvRoutines = "TASK_ROUTINES"
	// EnvRoutineAgent is the agent whose routines they are.
	EnvRoutineAgent = "TASK_ROUTINE_AGENT"
	// EnvRoutineBudget is each routine's task's budget, in weighted
	// tokens; none: sessions.messageBudget.
	EnvRoutineBudget = "TASK_ROUTINE_BUDGET"
)

// RoutineEnv is a routine's name as run-routine puts it in a variable's
// name (CMEM_ROUTINE_MODELS_NAME): capitals, _ for -.
func RoutineEnv(routine string) string {
	return strings.ReplaceAll(strings.ToUpper(routine), "-", "_")
}

var notInID = regexp.MustCompile(`[^a-z0-9._-]+`)

// RoutineTask is the id of the task a tick's routine runs in: the same
// for the same tick and routine, however often its start is called, and
// made of what a session's name may hold (it is the session's name for
// messages).
func RoutineTask(scheduled, routine string) string {
	return "tr-" + strings.Trim(notInID.ReplaceAllString(strings.ToLower(scheduled), "-"), "-") + "-" + routine
}

// RoutineResult is a routine's run as its task's result: the first line
// that says something, then the whole.
func RoutineResult(said string) records.Result {
	said = strings.TrimSpace(said)
	first := ""
	for _, line := range strings.Split(said, "\n") {
		if line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "#*")); line != "" {
			first = line
			break
		}
	}
	if first == "" {
		first = "the routine's run said nothing"
	}
	if len(said) > 60<<10 {
		said = said[:60<<10] + "\n\n(cut here: the rest is in the session's /session/routine.log)"
	}
	return records.Result{First: clip(first, 200), Report: said}
}

// RoutineRun is what a tick's task carries for a lifecycle agent.
type RoutineRun struct {
	Agent    string
	Routines []string
	Budget   int64
	// Next is the schedule's next tick after this one's, where the starter
	// knows the schedule: a routine not begun by then does not run.
	Next time.Time
}

// RoutineRunOf reads a tick's routines from a task's environment; ok is
// false for any other task.
func RoutineRunOf(env map[string]string) (RoutineRun, bool, error) {
	if env[EnvRoutines] == "" {
		return RoutineRun{}, false, nil
	}
	run := RoutineRun{Agent: env[EnvRoutineAgent]}
	for _, r := range strings.Split(env[EnvRoutines], ",") {
		if r = strings.TrimSpace(r); r != "" {
			run.Routines = append(run.Routines, r)
		}
	}
	if run.Agent == "" || len(run.Routines) == 0 {
		return run, true, fmt.Errorf("%w: a scheduled routine's run names its agent and routines", dispatch.ErrInvalid)
	}
	if v := strings.TrimSpace(env[EnvRoutineBudget]); v != "" && v != "0" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return run, true, fmt.Errorf("%w: %s is a number of weighted tokens; got %q", dispatch.ErrInvalid, EnvRoutineBudget, v)
		}
		run.Budget = n
	}
	return run, true, nil
}

// TaskFinishedType is the event a waiting tick is woken by: the end of
// its routine's task.
const TaskFinishedType = records.TaskFinished

// notRunFirst begins the result of a routine's task that did not run.
const notRunFirst = "did not run: "

// StartRoutines is the start of a tick's task for an agent under the
// lifecycle (the dispatcher's Starter, for such a task): the first of its
// routines whose task has not finished is made a task, once, owner-made
// (the owner's definition schedules it), its brief the routine, its budget
// the run's; and the attempt ends waiting for that task's end. Woken by
// it, the next routine's task is made; once all have finished, the
// attempt ends done, or failed if any did not finish done. So a missed or
// held tick, an `after` on it, and its notices are the dispatcher's as for
// any scheduled task, and the tick holds no place of the installation's
// work while its routines run (a waiting task does not count as running):
// their sessions' pods are in the sessions' pool.
//
// The run's time (the tick's attempt timeout) runs from its first
// routine's session's start, not from the tick (ADR new-scheduled-held):
// that routine's task is made with that time to run (records.Task.RunFor)
// and no deadline, which the records set as the dispatcher starts its
// session's pod; each routine after it has what is left of that time
// (less what those before it ran, each from its start to its end), from
// its own start, and the same rule for its start. What holds the
// start before (the disk, the sessions' pool, the admission rule, an
// account, room among the agent's sessions) is the platform's and is not
// counted against it. Until it begins, the tick waits for it until its
// time to start is over (startBy: the tick's start_by or the schedule's
// next run, whichever is first); begun, until its deadline and the
// wrap-up's length. Woken past that deadline, the routine's task is
// finished failed, its pods ended, and the attempt fails, as a Job past
// its deadline does. Never begun by its time to start, the routine did
// not run: its task is cancelled with why (the hold, since when),
// lifecycle.routine.not-run is recorded, which the owner is told once,
// and the attempt fails saying so; the routines after it do not run in
// this tick.
func (r *Runner) StartRoutines(ctx context.Context, a dispatch.Attempt, run RoutineRun) error {
	if r.Emit == nil {
		return errors.New("the runner cannot end a scheduled run's attempt")
	}
	if !r.Runs(run.Agent) {
		return fmt.Errorf("%w: agent %s", ErrNotRun, run.Agent)
	}
	now := r.now()
	byDeadline := a.Wake != nil && a.Wake.Event == nil
	var failed []string
	// used is the run's time the routines before this one ran, each from
	// its start to its end.
	var used time.Duration
	for i, name := range run.Routines {
		id := RoutineTask(a.Task.ID, name)
		t, ok, err := r.Records.Task(ctx, id)
		if err != nil {
			return err
		}
		if ok && t.State == records.Cancelled && t.Result != nil && strings.HasPrefix(t.Result.First, notRunFirst) {
			// Not run, and said so (a start of the attempt again).
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, notRunWords(name, t.Result.First, run.Routines[i+1:]))
		}
		if ok && records.Finished(t.State) {
			if !t.DeadlineFrom.IsZero() && t.Finished.After(t.DeadlineFrom) {
				used += t.Finished.Sub(t.DeadlineFrom)
			}
			if t.State != records.Done {
				failed = append(failed, fmt.Sprintf("%s %s: %s", name, t.State, resultFirst(t)))
			}
			continue
		}
		if ok && byDeadline && t.State == records.Escalated {
			// Held at a limit, its hand-over written (ADR 0102): the owner,
			// told, extends it or cancels it; the run is over.
			rest := ""
			if later := run.Routines[i+1:]; len(later) > 0 {
				rest = "; " + strings.Join(later, ", ") + " does not run in this tick"
			}
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, fmt.Sprintf("the routine %s reached a limit and its task %s is held for the owner, with its hand-over: dispatcher task extend %s, or cancel it%s (%s)", name, id, id, rest, t.Waits))
		}
		if ok && t.Begun() {
			// Woken past the deadline by the wrap-up's length too: at its
			// deadline the routine is warned, wraps up and hands over first.
			end := t.Deadline.Add(r.landing())
			if !now.Before(end) {
				// Its time and the wrap-up's are over: as a Job at its
				// deadline, it fails.
				why := fmt.Sprintf("the scheduled run %s passed its time (%s) with the routine %s unfinished", a.Task.ID, a.Task.AttemptTimeout, name)
				if _, err := r.Records.FinishAs(ctx, "dispatcher", id, records.Failed, records.Result{First: why}); err != nil && !errors.Is(err, dispatch.ErrInvalid) {
					return err
				}
				return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, why)
			}
			return r.endAttempt(ctx, a, dispatch.OutcomeWaiting, &dispatch.Wait{Type: TaskFinishedType, Subject: id, Deadline: end},
				fmt.Sprintf("the routine %s runs in task %s", name, id))
		}
		// What is left of the run's time: all of it for the first routine;
		// for one after it, less what those before it ran, each from its
		// start, so that a hold before any of them is not counted.
		left := a.Task.AttemptTimeout - used
		if ok {
			left = t.RunFor
		}
		if !ok && left <= 0 {
			// No pod for a routine that could not run before the end.
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, fmt.Sprintf("the scheduled run %s passed its time (%s) before the routine %s began", a.Task.ID, a.Task.AttemptTimeout, name))
		}
		made := now
		if ok {
			made = t.Created
		}
		until, by := startBy(a.Task, run, made, left, i == 0)
		if ok && !now.Before(until) {
			return r.notRun(ctx, a, run, i, t, until, by)
		}
		if !ok {
			if err := r.makeRoutine(ctx, a, run, i, left); err != nil {
				return err // not started: the dispatcher starts it again
			}
		}
		// Not begun: woken by its end, by its time to start, or, to read
		// again whether it has begun and so has a deadline, once the time
		// it would have had from now is over (its deadline can be no
		// earlier than that from any start after now).
		wake := now.Add(left + r.landing())
		if until.Before(wake) {
			wake = until
		}
		return r.endAttempt(ctx, a, dispatch.OutcomeWaiting, &dispatch.Wait{Type: TaskFinishedType, Subject: id, Deadline: wake},
			fmt.Sprintf("the routine %s runs in task %s, once its session starts (by %s)", name, id, until.UTC().Format(time.RFC3339)))
	}
	if len(failed) > 0 {
		return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, "not every routine finished done: "+strings.Join(failed, "; "))
	}
	return r.endAttempt(ctx, a, dispatch.OutcomeDone, nil, fmt.Sprintf("%d routine(s) done", len(run.Routines)))
}

// What a routine's time to start was set by.
const (
	ByStartBy = "start_by"     // the tick's task's start_by (the schedule's startWithin)
	ByNextRun = "the next run" // the schedule's next tick
	ByItsTime = "its time"     // neither known, or past already: its own time from its making
)

// startBy is when a tick's routine, its task made at made with left of
// the run's time, is to have begun at the latest, and by what: the earlier
// of the tick's start_by (the first routine's only: it bounds the run's
// start) and the schedule's next tick that are after its making; with neither (none known, or both past: the tick's own task held
// in its pool past its start_by, which the dispatcher told as not started
// and then starts late as a Job's tick does, ADR 0059; or the routines
// before it ran long), its own time from its making.
func startBy(tick dispatch.TaskSpec, run RoutineRun, made time.Time, left time.Duration, first bool) (time.Time, string) {
	var until time.Time
	by := ByItsTime
	startBy := tick.StartBy
	if !first {
		// The tick's start_by bounds the run's start, which the first
		// routine's was.
		startBy = time.Time{}
	}
	for _, c := range []struct {
		at time.Time
		by string
	}{{startBy, ByStartBy}, {run.Next, ByNextRun}} {
		if c.at.After(made) && (until.IsZero() || c.at.Before(until)) {
			until, by = c.at, c.by
		}
	}
	if until.IsZero() {
		until = made.Add(left)
	}
	return until, by
}

// makeRoutine makes the task of a tick's routine i, once, with left of
// the run's time to run from its start.
func (r *Runner) makeRoutine(ctx context.Context, a dispatch.Attempt, run RoutineRun, i int, left time.Duration) error {
	name := run.Routines[i]
	brief := fmt.Sprintf("Run the routine %s of agent %s, for the schedule's run %s (routine %d of %d). "+
		"Its first turn is the routine itself, run as every scheduled run of it is (cmem routine, with the agent's models and limits); "+
		"the session's pod finishes this task when that run ends. A session that takes it over after a hand-over runs the routine again, "+
		"given the hand-over to go on from.", name, run.Agent, a.Task.ID, i+1, len(run.Routines))
	_, err := r.Records.CreateAs(ctx, message.Owner, "", records.NewTask{ID: RoutineTask(a.Task.ID, name), Title: "the routine " + name + " (" + a.Task.ID + ")",
		Brief: brief, Done: "The routine " + name + " has run to its end.", Agent: run.Agent, Budget: run.Budget, RunFor: left,
		Routine: name, Scheduled: a.Task.ID})
	return err
}

// notRun ends a tick whose routine i never began by its time to start:
// the platform held its session (ADR new-scheduled-held). Recorded once
// (lifecycle.routine.not-run, which the owner is told), its task
// cancelled with why, and the attempt failed saying so, not as a run
// that failed.
func (r *Runner) notRun(ctx context.Context, a dispatch.Attempt, run RoutineRun, i int, t Task, until time.Time, by string) error {
	name := run.Routines[i]
	why, since, session := r.heldWhy(ctx, t)
	n := records.NotRun{Scheduled: a.Task.ID, Routine: name, Agent: run.Agent, Session: session, Until: until.UTC(), By: by,
		Why: clip(why, 400), Since: since.UTC(), Rest: run.Routines[i+1:]}
	if !run.Next.IsZero() && run.Next.After(r.now()) {
		n.Next = run.Next.UTC()
	}
	first := clip(fmt.Sprintf("%sits session never started: %s (since %s); it waited to start until %s (%s)",
		notRunFirst, n.Why, since.UTC().Format("15:04 UTC"), until.UTC().Format(time.RFC3339), by), 600)
	// The task's end and the event the owner is told of are one
	// transaction, refused if the run began since it was read.
	if _, err := r.Records.NotRun(ctx, t.ID, first, n); err != nil {
		if errors.Is(err, dispatch.ErrInvalid) {
			// Begun as it was ended, or ended meanwhile: the
			// dispatcher starts the attempt again, which reads it anew.
			return fmt.Errorf("the routine %s's task %s changed as it was to be ended as not run: %w", name, t.ID, err)
		}
		return err
	}
	r.endStart(ctx, session, first)
	return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, notRunWords(name, first, run.Routines[i+1:]))
}

// endStart ends the dispatcher's task of a session's start that still
// waits, its session ended as its routine did not run, so that it does
// not stay held for disk (or a place) in the dispatcher's list until the
// hold ends; its start would be refused then all the same. What cannot be
// read or ended stays for that refusal.
func (r *Runner) endStart(ctx context.Context, session, why string) {
	if session == "" || r.Explain == nil {
		return
	}
	s, ok, err := r.Records.Session(ctx, session)
	if err != nil || !ok {
		return
	}
	id := startTask(s)
	st, err := r.Explain(ctx, id)
	if err != nil || st.State != dispatch.Pending {
		return
	}
	a := dispatch.Attempt{Task: st.Spec, Number: max(st.Attempt, 1)}
	a.Task.ID = id
	a.Name = dispatch.AttemptName(id, a.Number)
	_ = r.refuse(ctx, a, fmt.Errorf("session %s has ended: its routine's task %s", session, why))
}

func notRunWords(name, first string, rest []string) string {
	words := "the routine " + name + " " + first
	if len(rest) > 0 {
		words += "; " + strings.Join(rest, ", ") + " does not run in this tick"
	}
	return words
}

// heldWhy says why a routine's task's session has not started, and since
// when: the hold on new sessions for disk, room among its agent's
// sessions, or what the dispatcher says of its start's task (the
// admission rule and its reason, a full pool, a start that failed).
func (r *Runner) heldWhy(ctx context.Context, t Task) (why string, since time.Time, session string) {
	since = t.Created
	if len(t.Sessions) == 0 {
		if !t.RoomSince.IsZero() {
			since = t.RoomSince
		}
		if t.Waits != "" {
			return t.Waits, since, ""
		}
		return "it waited for room among its agent's sessions (sessions.maxLive)", since, ""
	}
	session = t.Sessions[len(t.Sessions)-1]
	s, ok, err := r.Records.Session(ctx, session)
	if err != nil || !ok {
		return "its session's record could not be read", since, session
	}
	var st dispatch.TaskStatus
	explained := false
	if r.Explain != nil {
		if got, err := r.Explain(ctx, startTask(s)); err == nil {
			st, explained = got, true
		}
	}
	detail := ""
	if explained && st.Reason.Detail != "" {
		detail = st.Reason.Detail
	}
	switch {
	case !s.DiskSince.IsZero():
		since = s.DiskSince
		if strings.HasPrefix(detail, "for disk") {
			return detail, since, session
		}
		return DiskWaitWords(s.DiskSince), since, session
	case !s.RoomSince.IsZero():
		return "it waited for room among agent " + s.Agent + "'s sessions with a pod (sessions.maxLive)", s.RoomSince, session
	case !explained:
		return "its start's task (" + startTask(s) + ") was not found", since, session
	}
	switch st.Reason.Kind {
	case dispatch.ReasonAdmission:
		return "held by the dispatcher's admission: " + detail, since, session
	case dispatch.ReasonLimit:
		return "the sessions' pool was full: every place in it was taken", since, session
	case dispatch.ReasonStartFailed:
		return "its start failed and is tried again: " + detail, since, session
	case dispatch.ReasonAfter:
		return "it waited for " + detail + " to end", since, session
	}
	return "its start's task (" + startTask(s) + ") is " + string(st.State), since, session
}

func (r *Runner) landing() time.Duration {
	if r.Landing > 0 {
		return r.Landing
	}
	return 15 * time.Minute
}

// RoutineEvent is the id of the event that ends a tick's attempt.
func RoutineEvent(attempt string) string { return "lifecycle.routine/" + attempt }

func (r *Runner) endAttempt(ctx context.Context, a dispatch.Attempt, outcome dispatch.Outcome, wait *dispatch.Wait, why string) error {
	data, _ := json.Marshal(dispatch.Finished{Attempt: a.Name, Outcome: outcome, Wait: wait, Message: clip(why, 500)})
	return r.Emit(ctx, dispatch.Event{ID: RoutineEvent(a.Name), Type: dispatch.TypeFinished, Source: Source,
		Subject: a.Task.ID, Time: r.now(), Data: data})
}

func resultFirst(t Task) string {
	if t.Result == nil {
		return "no result"
	}
	return t.Result.First
}
