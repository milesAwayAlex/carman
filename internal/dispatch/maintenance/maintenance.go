// Package maintenance keeps the installation's maintenance windows (ADR
// 0135): a planned stop of the cluster, its node or its
// services, opened by the owner or his machine with a reason and an
// expected length, and ended by its opener or at the cap, whatever
// happens.
//
// While a window is open the dispatcher records every failure as it
// always does, and the notices that the stop explains (a Job, pod or
// session ended by it, a reading that could not be taken, a missed
// schedule) are held: recorded as notice.withheld with the window, and not
// sent. At its end the owner is sent one notice of what failed, what came
// back and what has not; what has not come back within Grace after the end
// is told then as usual (package notice does the telling; this package
// keeps the windows, says what a window explains, and checks what came
// back).
//
// A window is events in the dispatcher's log, so that it outlives the
// dispatcher's own restart, which a planned stop usually includes:
// maintenance.opened, maintenance.closed (by its opener, the owner, or the
// cap) and maintenance.settled (the grace after its end has passed, and
// what had not come back was told).
package maintenance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/owners"
)

// The events of a window. Its ID is the subject of each.
const (
	TypeOpened  = "maintenance.opened"
	TypeClosed  = "maintenance.closed"
	TypeSettled = "maintenance.settled"
	// Prefix is reserved: only the dispatcher writes these (an agent's
	// emit of one is refused).
	Prefix = "maintenance."
	Source = "maintenance"
)

// Types are the types of a window's events.
var Types = []string{TypeOpened, TypeClosed, TypeSettled}

// The rules' numbers, and why (ADR 0135, section 2).
const (
	// Cap is the longest a window is open: the longest maintenance here
	// (a deploy, about 7 minutes, that restarts a standing pod whose start
	// with a large home takes up to 15) with room to spare. A window ends
	// at it whatever happens, and is never extended.
	Cap = 30 * time.Minute
	// Grace is how long after a window's end what failed in it has to
	// come back before it is told as usual: the longest start of a pod
	// here, so that what was started at the end has its full time.
	Grace = 15 * time.Minute
	// Cooldown is how long after a window's end before another may open:
	// a window cannot be opened again at once to hold what follows one.
	Cooldown = time.Hour
	// PerDay is how many windows may open in any 24 hours.
	PerDay = 3
	// ReasonMost is how long a reason may be, in characters.
	ReasonMost = 300
)

var (
	// ErrRefused is a window that may not be opened or closed now; the
	// error says why.
	ErrRefused = errors.New("refused")
	// ErrForbidden is a caller who may not open or close a window.
	ErrForbidden = errors.New("not allowed")
	// ErrNone is no window to close.
	ErrNone = errors.New("no window is open")
)

// Opened is a window as it was opened (maintenance.opened).
type Opened struct {
	ID string `json:"window"`
	// By is who opened it: owner, or place/NAME (the owner's machine).
	By string `json:"by"`
	// Session is the session on the owner's machine that opened it, if
	// it said.
	Session  string    `json:"session,omitempty"`
	Reason   string    `json:"reason"`
	Expected string    `json:"expected"` // a duration, as Go writes one
	At       time.Time `json:"at"`
	// Ends is when it ends at the latest: At plus the cap.
	Ends  time.Time `json:"ends"`
	Cap   string    `json:"cap"`
	Grace string    `json:"grace"`
	// Namespace is the installation's own, the only one whose failures
	// it explains.
	Namespace string `json:"namespace,omitempty"`
	// Nonce tells two openings at one moment apart: the log keeps the
	// first of one ID.
	Nonce string `json:"nonce"`
}

// Closed is a window's end (maintenance.closed).
type Closed struct {
	ID string `json:"window"`
	// By is who closed it: its opener, the owner, or "cap".
	By  string    `json:"by"`
	Cap bool      `json:"cap,omitempty"`
	At  time.Time `json:"at"`
	// Said is what the closer said of the resumption: recorded, and never
	// taken for what the dispatcher checks itself.
	Said string `json:"said,omitempty"`
}

// Settled is the grace after a window's end passed (maintenance.settled):
// the events held in it that came back, and those told as usual then.
type Settled struct {
	ID   string    `json:"window"`
	Back []string  `json:"back,omitempty"`
	Told []string  `json:"told,omitempty"`
	At   time.Time `json:"at"`
}

// Window is a window as the log has it.
type Window struct {
	Opened
	Seq     int64    `json:"seq"` // of its maintenance.opened
	Closed  *Closed  `json:"closed,omitempty"`
	Settled *Settled `json:"settled,omitempty"`
}

// End is when the window ended, or will at the latest: when it was
// closed, or its cap.
func (w Window) End() time.Time {
	if w.Closed != nil && w.Closed.At.Before(w.Ends) {
		return w.Closed.At
	}
	return w.Ends
}

// OpenAt says the window is open at t.
func (w Window) OpenAt(t time.Time) bool { return !t.Before(w.At) && t.Before(w.End()) }

// Covers says t falls within the window: from its opening to its end.
func (w Window) Covers(t time.Time) bool {
	return !t.IsZero() && !t.Before(w.At) && !t.After(w.End())
}

// GraceEnds is when what has not come back is told.
func (w Window) GraceEnds() time.Time { return w.End().Add(Grace) }

// ExpectedLength is the length its opener expected.
func (w Window) ExpectedLength() time.Duration {
	d, _ := time.ParseDuration(w.Expected)
	return d
}

// Log is what the windows need of the dispatcher.
type Log interface {
	Emit(ctx context.Context, e dispatch.Event) error
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
	Explain(ctx context.Context, taskID string) (dispatch.TaskStatus, error)
	Mark(ctx context.Context, name string, v any) (bool, error)
}

// Service keeps the windows.
type Service struct {
	Log Log
	// Namespace is the installation's own.
	Namespace string
	// Readings are the job templates whose Jobs take a reading (the usage
	// reading's): one that failed comes back with the next reading.
	Readings []string
	// Sessions reads the lifecycle's sessions, to tell a session idle at
	// the stop, whose pod is made only when it is woken, from one
	// expected back (ADR new-after-stop-noise); nil where there are
	// none, and every session's pod is then expected back.
	Sessions SessionReader
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SessionReader is what the windows read of the lifecycle's sessions.
type SessionReader interface {
	// Session is a session's record; not found where the session is not
	// the lifecycle's (a job's kept conversation) or the records are not
	// there.
	Session(ctx context.Context, id string) (records.Session, bool, error)
	// Children are a task's children.
	Children(ctx context.Context, task string) ([]records.Task, error)
	// Timed are the messages asked for at a time that wait to be sent to
	// the session (message.SessionAddress).
	Timed(ctx context.Context, session string) ([]message.Timed, error)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Windows are the latest n windows, the latest first.
func (s *Service) Windows(ctx context.Context, n int) ([]Window, error) {
	opened, err := s.Log.Last(ctx, TypeOpened, n)
	if err != nil {
		return nil, err
	}
	// A window's close and settle follow its opening; the latest n of
	// each cover the latest n windows.
	closed, err := s.Log.Last(ctx, TypeClosed, n)
	if err != nil {
		return nil, err
	}
	settled, err := s.Log.Last(ctx, TypeSettled, n)
	if err != nil {
		return nil, err
	}
	var out []Window
	for i := len(opened) - 1; i >= 0; i-- {
		var w Window
		if json.Unmarshal(opened[i].Data, &w.Opened) != nil || w.ID == "" {
			continue
		}
		w.Seq = opened[i].Seq
		for _, r := range closed {
			var c Closed
			if json.Unmarshal(r.Data, &c) == nil && c.ID == w.ID {
				w.Closed = &c
			}
		}
		for _, r := range settled {
			var st Settled
			if json.Unmarshal(r.Data, &st) == nil && st.ID == w.ID {
				w.Settled = &st
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// Window is the window of that ID, or the latest when id is empty.
func (s *Service) Window(ctx context.Context, id string) (Window, bool, error) {
	if id == "" {
		ws, err := s.Windows(ctx, 1)
		if err != nil || len(ws) == 0 {
			return Window{}, false, err
		}
		return ws[0], true, nil
	}
	n, err := strconv.Atoi(id)
	if err != nil || n < 1 {
		return Window{}, false, fmt.Errorf("%w: a window is named by its number (1, 2, ...), not %q", ErrRefused, id)
	}
	// Read back far enough to reach it.
	ws, err := s.Windows(ctx, 50)
	if err != nil {
		return Window{}, false, err
	}
	for _, w := range ws {
		if w.ID == id {
			return w, true, nil
		}
	}
	return Window{}, false, nil
}

// Open opens a window for its opener: "owner", or "place/NAME" for the
// owner's machine. Agents in the cluster open none (the API refuses them
// before this).
func (s *Service) Open(ctx context.Context, by, session, reason string, expected time.Duration) (Window, error) {
	reason = strings.Join(strings.Fields(reason), " ")
	switch {
	case by != "owner" && !strings.HasPrefix(by, "place/"):
		return Window{}, fmt.Errorf("%w: a window is opened by the owner or his machine, not %s", ErrForbidden, by)
	case reason == "":
		return Window{}, fmt.Errorf("%w: say why: the reason is recorded with the window and told at its end", ErrRefused)
	case len([]rune(reason)) > ReasonMost:
		return Window{}, fmt.Errorf("%w: the reason is %d characters at most", ErrRefused, ReasonMost)
	case expected <= 0:
		return Window{}, fmt.Errorf("%w: say how long the work is expected to take (--expected 10m)", ErrRefused)
	case expected > Cap:
		return Window{}, fmt.Errorf("%w: a window is %s at most (its cap, at which it ends whatever happens); work expected to take %s is told as usual, or done in parts an hour apart",
			ErrRefused, span(Cap), span(expected))
	}
	now := s.now()
	ws, err := s.Windows(ctx, PerDay+1)
	if err != nil {
		return Window{}, err
	}
	if len(ws) > 0 {
		last := ws[0]
		switch {
		case last.OpenAt(now):
			return Window{}, fmt.Errorf("%w: window %s is open (opened by %s at %s for %q, until %s at the latest): one at a time",
				ErrRefused, last.ID, last.By, clock(last.At), last.Reason, clock(last.End()))
		case now.Before(last.End().Add(Cooldown)):
			return Window{}, fmt.Errorf("%w: window %s ended at %s; another may open from %s (%s after the last one's end), so that a window is never opened again at once to hold what follows one",
				ErrRefused, last.ID, clock(last.End()), clock(last.End().Add(Cooldown)), span(Cooldown))
		case last.Closed == nil || last.Settled == nil:
			// The notices close a window at its cap and settle it after
			// its grace; until they have, no other opens, so that what
			// it held is never left untold.
			return Window{}, fmt.Errorf("%w: window %s ended at %s and is not yet settled (what it held and did not come back is told %s after its end); another opens only after",
				ErrRefused, last.ID, clock(last.End()), span(Grace))
		}
		count := 0
		for _, w := range ws {
			if now.Sub(w.At) < 24*time.Hour {
				count++
			}
		}
		if count >= PerDay {
			return Window{}, fmt.Errorf("%w: %d windows opened in the last 24 hours, the most there may be; the next may open from %s",
				ErrRefused, count, clock(ws[PerDay-1].At.Add(24*time.Hour)))
		}
	}
	next := 1
	if len(ws) > 0 {
		if n, err := strconv.Atoi(ws[0].ID); err == nil {
			next = n + 1
		}
	}
	b := make([]byte, 8)
	rand.Read(b)
	o := Opened{ID: strconv.Itoa(next), By: by, Session: session, Reason: reason, Expected: expected.String(), At: now, Ends: now.Add(Cap),
		Cap: Cap.String(), Grace: Grace.String(), Namespace: s.Namespace, Nonce: hex.EncodeToString(b)}
	data, _ := json.Marshal(o)
	if err := s.Log.Emit(ctx, dispatch.Event{ID: TypeOpened + "/" + o.ID, Type: TypeOpened, Source: Source, Subject: o.ID, Time: now, Data: data}); err != nil {
		return Window{}, err
	}
	// Two at one moment: the log keeps the first of an ID; the other is
	// refused here.
	w, found, err := s.Window(ctx, o.ID)
	if err != nil {
		return Window{}, err
	}
	if !found || w.Nonce != o.Nonce {
		return Window{}, fmt.Errorf("%w: another window was opened at the same moment (%s): one at a time", ErrRefused, o.ID)
	}
	return w, nil
}

// Close ends the open window: by its opener or the owner. said is what
// the closer says of the resumption, recorded as theirs.
func (s *Service) Close(ctx context.Context, by string, owner bool, said string) (Window, error) {
	now := s.now()
	w, found, err := s.Window(ctx, "")
	if err != nil {
		return Window{}, err
	}
	if !found || !w.OpenAt(now) {
		return Window{}, ErrNone
	}
	if !owner && by != w.By {
		return Window{}, fmt.Errorf("%w: window %s was opened by %s; it, or the owner, closes it (%s is neither); it ends at its cap at %s anyway",
			ErrForbidden, w.ID, w.By, by, clock(w.Ends))
	}
	said = strings.TrimSpace(said)
	if r := []rune(said); len(r) > 1000 {
		said = string(r[:1000]) + "…"
	}
	w, err = s.close(ctx, w, Closed{ID: w.ID, By: by, At: now, Said: said})
	if err == nil && (w.Closed == nil || w.Closed.By != by || !w.Closed.At.Equal(now)) {
		// The cap's close came first: the log keeps one.
		return w, fmt.Errorf("%w: window %s had ended at its cap at %s; what you said is not recorded with it", ErrNone, w.ID, clock(w.End()))
	}
	return w, err
}

// CloseAtCap closes the latest window if its cap has passed and nobody
// closed it: it ends at the cap whatever happens. It says whether it did.
func (s *Service) CloseAtCap(ctx context.Context) (bool, error) {
	w, found, err := s.Window(ctx, "")
	if err != nil || !found || w.Closed != nil || s.now().Before(w.Ends) {
		return false, err
	}
	return true, s.CloseWindowAtCap(ctx, w)
}

// CloseWindowAtCap records a window closed at its cap.
func (s *Service) CloseWindowAtCap(ctx context.Context, w Window) error {
	_, err := s.close(ctx, w, Closed{ID: w.ID, By: "cap", Cap: true, At: w.Ends})
	return err
}

func (s *Service) close(ctx context.Context, w Window, c Closed) (Window, error) {
	data, _ := json.Marshal(c)
	// One close a window: the first stays (the cap's and its opener's at
	// one moment).
	if err := s.Log.Emit(ctx, dispatch.Event{ID: TypeClosed + "/" + w.ID, Type: TypeClosed, Source: Source, Subject: w.ID, Time: c.At, Data: data}); err != nil {
		return w, err
	}
	w, _, err := s.Window(ctx, w.ID)
	return w, err
}

// Settle records that a window's grace has passed: what came back and
// what was told.
func (s *Service) Settle(ctx context.Context, w Window, back, told []string) error {
	st := Settled{ID: w.ID, Back: back, Told: told, At: s.now()}
	data, _ := json.Marshal(st)
	return s.Log.Emit(ctx, dispatch.Event{ID: TypeSettled + "/" + w.ID, Type: TypeSettled, Source: Source, Subject: w.ID, Time: st.At, Data: data})
}

// TypeTaskFinished is a lifecycle task's end (ADR 0099), told when a
// scheduled routine's ended failed.
const TypeTaskFinished = "lifecycle.task.finished"

// Kind is what a held failure is, for the notice at the end.
type Kind string

const (
	KindJob      Kind = "job"      // a Job or a pod of the installation's that ended failed
	KindTask     Kind = "task"     // a task whose Job's end was never heard, or that did not start in time
	KindSession  Kind = "session"  // a session's task (a scheduled routine) that ended failed
	KindReading  Kind = "reading"  // a reading that could not be taken: disk, sandbox, usage
	KindSchedule Kind = "schedule" // a schedule's run that did not happen
)

// Explained says whether a window explains an event that gives a notice,
// and if so what it is and the moment it is about: a Job, pod or session
// ended, a reading not taken, a run missed. Nothing else is: a message
// (from an agent, or the owner's), a model switched, a disk low, objects
// with no owner. Only what the dispatcher saw of the installation's own
// namespace and node: it watches no other namespace's Jobs.
func (s *Service) Explained(r dispatch.Record) (Kind, time.Time, bool) {
	switch r.Type {
	case kube.TypeJobEnded:
		var j kube.JobEnded
		if json.Unmarshal(r.Data, &j) != nil || j.Outcome != "failed" {
			return "", time.Time{}, false
		}
		if slices.Contains(s.Readings, j.Template) {
			return KindReading, j.Ended, true
		}
		return KindJob, j.Ended, true
	case dispatch.TypeOverran, dispatch.TypeNotStarted:
		return KindTask, r.Time, true
	case TypeTaskFinished:
		var f struct{ State, Routine string }
		if json.Unmarshal(r.Data, &f) != nil || f.State != "failed" || f.Routine == "" {
			return "", time.Time{}, false
		}
		return KindSession, r.Time, true
	case kube.TypeRunMissed:
		var m kube.RunMissed
		if json.Unmarshal(r.Data, &m) != nil {
			return "", time.Time{}, false
		}
		return KindSchedule, m.Tick, true
	case dispatch.TypeMissed:
		// The dispatcher was down across ticks: the latest, which it ran
		// when it came back.
		var tr dispatch.Transition
		if json.Unmarshal(r.Data, &tr) == nil && tr.Tick != nil {
			return KindSchedule, *tr.Tick, true
		}
		return KindSchedule, r.Time, true
	case disk.TypeUnread:
		var d disk.Unread
		if json.Unmarshal(r.Data, &d) != nil {
			return "", time.Time{}, false
		}
		return KindReading, d.Since, true
	case owners.TypeUnread:
		var d owners.Unread
		if json.Unmarshal(r.Data, &d) != nil {
			return "", time.Time{}, false
		}
		return KindReading, d.Since, true
	}
	return "", time.Time{}, false
}

// Holds is the window that holds the notice of an event: one whose time
// the event's moment falls in, not yet settled. A moment before the
// window opened is not held: a failure that was there first is told.
func Holds(ws []Window, moment time.Time) (Window, bool) {
	for _, w := range ws {
		if w.Settled == nil && w.Covers(moment) {
			return w, true
		}
	}
	return Window{}, false
}

// Holding is the window that holds the notice of an event, if one does:
// one its moment falls in (Holds); or, for a Job that was running at a
// window's end and ended failed within the grace after it, that window:
// the cluster marks a Job the stop killed failed only once it is back,
// which may be after the window was closed. Such a hold is told after
// the grace unless it came back, as any other.
func (s *Service) Holding(ws []Window, r dispatch.Record) (Window, bool) {
	_, moment, ok := s.Explained(r)
	if !ok {
		return Window{}, false
	}
	if w, held := Holds(ws, moment); held {
		return w, true
	}
	if r.Type != kube.TypeJobEnded {
		return Window{}, false
	}
	var j kube.JobEnded
	if json.Unmarshal(r.Data, &j) != nil || j.Started == nil {
		return Window{}, false
	}
	for _, w := range ws {
		if w.Settled == nil && j.Started.Before(w.End()) && j.Ended.After(w.End()) && !j.Ended.After(w.GraceEnds()) {
			return w, true
		}
	}
	return Window{}, false
}

// Back is whether what an event says failed has come back since, as the
// dispatcher sees it for itself, and how.
type Back struct {
	Back bool   `json:"back"`
	How  string `json:"how"`
	// OnDemand: not back, and not needed back: a session idle when its
	// pod went, whose pod is made when it is woken (counted with Back).
	OnDemand bool `json:"on_demand,omitempty"`
}

// Came checks whether what the event r says failed has come back: a task
// that runs or is done, a session with a pod again, a Job of the same
// template that succeeded since, a reading taken since, a missed run
// that ran since, a missed schedule whose latest tick's task runs or is
// done, an attempt that overran followed by a new one (overranBack).
func (s *Service) Came(ctx context.Context, r dispatch.Record) (Back, error) {
	kind, _, ok := s.Explained(r)
	if !ok {
		return Back{}, nil
	}
	switch r.Type {
	case kube.TypeJobEnded:
		var j kube.JobEnded
		_ = json.Unmarshal(r.Data, &j)
		if kind == KindReading {
			// The reading job's own readings (its source), not the
			// meter's, which any agent's call gives.
			if seen, err := s.after(ctx, r.Seq, []string{"usage.observed"}, func(x dispatch.Record) bool {
				return strings.HasSuffix(x.Source, "usage-reading")
			}); err != nil || seen {
				return Back{Back: seen, How: "a reading was taken since"}, err
			}
		}
		if j.Task != "" {
			b, err := s.taskBack(ctx, r.Seq, j.Task)
			if err != nil || b.Back {
				return b, err
			}
			return s.onDemand(ctx, j, b)
		}
		// A Job made by name alone (a session's copy, archive or
		// restore: OP-SESSION-SECONDS) is of the kind its name says
		// without its last number; any other, of its template.
		kind := func(k kube.JobEnded) string {
			if k.Template == k.Job {
				return family(k.Job)
			}
			return k.Template
		}
		ok, err := s.after(ctx, r.Seq, []string{kube.TypeJobEnded}, func(x dispatch.Record) bool {
			var k kube.JobEnded
			// One that was already running when the failed one started
			// is not it made again.
			return json.Unmarshal(x.Data, &k) == nil && k.Outcome == "succeeded" && kind(k) == kind(j) &&
				(j.Started == nil || k.Started == nil || !k.Started.Before(*j.Started))
		})
		if ok {
			return Back{Back: true, How: "a Job of " + kind(j) + " succeeded since"}, err
		}
		return Back{How: "no Job of " + kind(j) + " succeeded since"}, err
	case dispatch.TypeNotStarted:
		return s.taskBack(ctx, r.Seq, r.Subject)
	case dispatch.TypeOverran:
		return s.overranBack(ctx, r)
	case kube.TypeRunMissed:
		// Back only when a run of it succeeded since: a tick missed and
		// never run again is not back, whenever its next tick is.
		var m kube.RunMissed
		_ = json.Unmarshal(r.Data, &m)
		ok, err := s.after(ctx, r.Seq, []string{kube.TypeJobEnded}, func(x dispatch.Record) bool {
			var k kube.JobEnded
			return json.Unmarshal(x.Data, &k) == nil && k.Template == m.CronJob && k.Outcome == "succeeded" &&
				(k.Started == nil || !k.Started.Before(m.Tick))
		})
		if ok || err != nil {
			return Back{Back: ok, How: "it has run since"}, err
		}
		return Back{How: "it has not run since"}, nil
	case dispatch.TypeMissed:
		// The dispatcher submitted the latest tick's task when it came
		// back: back when that task runs or is done.
		var tr dispatch.Transition
		if json.Unmarshal(r.Data, &tr) != nil || tr.Tick == nil {
			return Back{How: "the missed event names no tick"}, nil
		}
		return s.taskBack(ctx, r.Seq, dispatch.ScheduledTaskID(r.Subject, *tr.Tick))
	case disk.TypeUnread:
		return s.readsAgain(ctx, disk.MarkName)
	case owners.TypeUnread:
		return s.readsAgain(ctx, owners.MarkName)
	}
	// A session's task that ended failed does not come back by itself.
	return Back{How: "a failed task does not run again by itself"}, nil
}

// onDemand is a session's pod that failed in a window and has not come
// back, judged by what the session waited on when it went (ADR
// new-after-stop-noise): one idle then, its pod made only when something
// wakes it (its storage hot or cold), with nothing that would wake it by
// itself, is not needed back, and counts as back, told nothing of; one in
// a turn, or that held a registered command, an open child task, a
// message asked for at a time or a wake on its record, is expected back,
// and not is how it says what. b is what taskBack found.
func (s *Service) onDemand(ctx context.Context, j kube.JobEnded, b Back) (Back, error) {
	if s.Sessions == nil {
		return b, nil
	}
	st, err := s.Log.Explain(ctx, j.Task)
	if err != nil {
		return b, nil // taskBack read it a moment ago; not known now is not back
	}
	id := sessionOf(st.Spec)
	if id == "" {
		return b, nil
	}
	// A record that cannot be read leaves it expected back, said, and
	// the other holds go on: never a hold counted back on a guess.
	x, found, err := s.Sessions.Session(ctx, id)
	if err != nil {
		return Back{How: b.How + "; its session's record could not be read (" + clip(err.Error(), 120) + ")"}, nil
	}
	if !found {
		return b, nil
	}
	waited, err := s.waited(ctx, x, j)
	if err != nil {
		return Back{How: b.How + "; what its session waited on could not be read (" + clip(err.Error(), 120) + ")"}, nil
	}
	if len(waited) > 0 {
		return Back{How: b.How + "; it is expected back: " + strings.Join(waited, ", ")}, nil
	}
	tier := x.Tier
	switch x.Tier {
	case records.TierHot, records.TierCold:
	case records.TierPod:
		// Its record not yet put off the pod that went (the runner finds
		// it gone a minute or more after): it goes to hot.
		if x.Activity == records.Turn {
			return b, nil
		}
		tier = records.TierHot
	default:
		// Ended, handed over, archived or forgotten: as before.
		return b, nil
	}
	if !x.Ended.IsZero() {
		return b, nil
	}
	return Back{Back: true, OnDemand: true, How: "not needed back: idle when its pod went, with nothing that wakes it by itself; " +
		"its pod is made when it is woken (it is " + tier + ")"}, nil
}

// waited is what a session whose pod failed waited on that would wake it,
// or should have: a turn (cut, or failed and to be taken up), a
// registered command that ran in that pod, an open child task, a message
// asked for at a time, a wake on its record.
func (s *Service) waited(ctx context.Context, x records.Session, j kube.JobEnded) ([]string, error) {
	var out []string
	turn := x.Activity == records.Turn && (x.Tier == records.TierPod || x.Tier == records.TierHeld) || !x.TurnFailed.IsZero()
	if !turn {
		// The runner, putting a gone pod's session hot, records what it
		// was doing (lifecycle.session.hot's detail) and sets a failed
		// turn only where Revive takes it up: not for a turn already cut
		// at a limit, nor a follow-up's.
		var err error
		if turn, err = s.wentInTurn(ctx, x.ID, j); err != nil {
			return nil, err
		}
	}
	if turn {
		out = append(out, "it was in a turn")
	}
	if x.Tier == records.TierHeld {
		out = append(out, "its pod held its registered commands")
	}
	for _, c := range x.Commands {
		// One that ran in that pod and ended with it (no code: the pod's
		// end, not the command's), or is still on record as running.
		if c.Exited == nil || c.Code == nil && (j.Started == nil || !c.Exited.Before(*j.Started)) {
			out = append(out, "a registered command ("+clip(c.Cmd, 60)+")")
		}
	}
	for _, w := range x.Wakes {
		if w.Kind != "compact" {
			out = append(out, "a wake on its record ("+w.Kind+")")
		}
	}
	kids, err := s.Sessions.Children(ctx, x.Task)
	if err != nil {
		return nil, err
	}
	for _, k := range kids {
		if !records.Finished(k.State) {
			out = append(out, "an open child task ("+k.ID+")")
		}
	}
	timed, err := s.Sessions.Timed(ctx, x.ID)
	if err != nil {
		return nil, err
	}
	for _, t := range timed {
		out = append(out, "a message asked for at "+t.At.UTC().Format("15:04")+" UTC")
	}
	return out, nil
}

// TypeSessionHot is the runner's record of a session put off a pod that
// went (lifecycle.session.hot), whose detail says what it was doing.
const TypeSessionHot = records.SessionPrefix + "hot"

// wentInTurn says whether the runner found the session in a turn when it
// put it off that pod: its latest records of that kind (a window's span
// holds far fewer), of this session since the pod started.
func (s *Service) wentInTurn(ctx context.Context, session string, j kube.JobEnded) (bool, error) {
	recs, err := s.Log.Last(ctx, TypeSessionHot, 200)
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		if r.Subject != session || j.Started != nil && r.Time.Before(*j.Started) {
			continue
		}
		var d struct {
			Detail struct {
				Activity string `json:"activity"`
			} `json:"detail"`
		}
		if json.Unmarshal(r.Data, &d) == nil && d.Detail.Activity == records.Turn {
			return true, nil
		}
	}
	return false, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// overranBack: an attempt that overran is back when its task is done, or
// when a later attempt of it started since and none has overrun since. A
// task that runs is not enough: the attempt that overran may still be the
// one running, and one that overruns again is not back.
func (s *Service) overranBack(ctx context.Context, r dispatch.Record) (Back, error) {
	id := r.Subject
	var o dispatch.Transition
	_ = json.Unmarshal(r.Data, &o)
	again, err := s.after(ctx, r.Seq, []string{dispatch.TypeOverran}, func(x dispatch.Record) bool { return x.Subject == id })
	if err != nil {
		return Back{}, err
	}
	if again {
		return Back{How: "its task overran again since"}, nil
	}
	st, err := s.Log.Explain(ctx, id)
	if errors.Is(err, dispatch.ErrNotFound) {
		return Back{How: "the dispatcher has no such task"}, nil
	}
	if err != nil {
		return Back{}, err
	}
	if st.State == dispatch.Done {
		return Back{Back: true, How: "its task is done"}, nil
	}
	if st.State != dispatch.Running {
		return s.taskBack(ctx, r.Seq, id)
	}
	started, err := s.after(ctx, r.Seq, []string{dispatch.TypeStarted}, func(x dispatch.Record) bool {
		var t dispatch.Transition
		return x.Subject == id && json.Unmarshal(x.Data, &t) == nil && (o.Attempt == "" || t.Attempt != o.Attempt)
	})
	if started {
		return Back{Back: true, How: "its task runs again, a new attempt"}, err
	}
	return Back{How: "its task runs no attempt started since it overran"}, err
}

// taskBack: the task runs or is done, or, for a session's task, a task of
// that session started since (it was woken, or opened again).
func (s *Service) taskBack(ctx context.Context, after int64, id string) (Back, error) {
	st, err := s.Log.Explain(ctx, id)
	if errors.Is(err, dispatch.ErrNotFound) {
		return Back{How: "the dispatcher has no such task"}, nil
	}
	if err != nil {
		return Back{}, err
	}
	switch st.State {
	case dispatch.Running:
		return Back{Back: true, How: "its task runs again"}, nil
	case dispatch.Done:
		return Back{Back: true, How: "its task is done"}, nil
	}
	session := sessionOf(st.Spec)
	if session == "" {
		return Back{How: "its task is " + string(st.State)}, nil
	}
	ok, err := s.after(ctx, after, []string{dispatch.TypeStarted}, func(x dispatch.Record) bool {
		if x.Subject == id {
			return true
		}
		o, err := s.Log.Explain(ctx, x.Subject)
		return err == nil && sessionOf(o.Spec) == session
	})
	if ok {
		return Back{Back: true, How: "its session has a pod again"}, err
	}
	return Back{How: "its session has no pod since"}, err
}

// family is a Job's name without its last number: copy-SESSION-1765350000
// is of copy-SESSION.
func family(name string) string {
	i := strings.LastIndexByte(name, '-')
	if i <= 0 || i == len(name)-1 || strings.Trim(name[i+1:], "0123456789") != "" {
		return name
	}
	return name[:i]
}

func sessionOf(t dispatch.TaskSpec) string {
	var p kube.Payload
	if json.Unmarshal(t.Payload, &p) != nil {
		return ""
	}
	return p.Env["TASK_SESSION"]
}

// readsAgain: a watch reads again when its place says it is not failing.
func (s *Service) readsAgain(ctx context.Context, mark string) (Back, error) {
	var st struct {
		FailingSince *time.Time `json:"failing_since"`
	}
	found, err := s.Log.Mark(ctx, mark, &st)
	if err != nil {
		return Back{}, err
	}
	if found && st.FailingSince == nil {
		return Back{Back: true, How: "it reads again"}, nil
	}
	return Back{How: "it still cannot read"}, nil
}

// after says whether an event of those types after seq matches.
func (s *Service) after(ctx context.Context, seq int64, types []string, match func(dispatch.Record) bool) (bool, error) {
	for {
		recs, err := s.Log.EventsOfTypes(ctx, seq, types, 200)
		if err != nil {
			return false, err
		}
		for _, r := range recs {
			if match(r) {
				return true, nil
			}
			seq = r.Seq
		}
		if len(recs) < 200 {
			return false, nil
		}
	}
}

// TypeWithheld is package notice's record of a notice not sent; one held
// by a window names it (window) and the event it is about (event,
// event_seq).
const TypeWithheld = "notice.withheld"

// Held is a notice a window held, with whether what it is about came
// back.
type Held struct {
	// Event is the event it is about, About its type, Title the notice's.
	Event  string    `json:"event"`
	About  string    `json:"about"`
	Title  string    `json:"title"`
	Kind   Kind      `json:"kind"`
	Moment time.Time `json:"moment"`
	// What is what failed, in a few words: the Job, the session's pod,
	// the task, the reading.
	What string `json:"what"`
	// Missing: the event it is about is not in the log where the hold
	// says; it is not back, and is told as such.
	Missing bool `json:"missing,omitempty"`
	Back
	// Record is the event itself.
	Record dispatch.Record `json:"-"`
}

// Held are the notices the window held, in the log's order, each checked
// for having come back now.
func (s *Service) Held(ctx context.Context, w Window) ([]Held, error) {
	var out []Held
	seq := w.Seq
	for {
		recs, err := s.Log.EventsOfTypes(ctx, seq, []string{TypeWithheld}, 200)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			seq = r.Seq
			var g struct {
				Title, Event, About, Window string
				EventSeq                    int64 `json:"event_seq"`
				After                       bool  `json:"after_window"`
			}
			// Not a notice told after the grace (recorded withheld while
			// notices are off): the hold is the record.
			if json.Unmarshal(r.Data, &g) != nil || g.Window != w.ID || g.After {
				continue
			}
			var orig []dispatch.Record
			if g.EventSeq > 0 {
				if orig, err = s.Log.EventsOfTypes(ctx, g.EventSeq-1, []string{g.About}, 1); err != nil {
					return nil, err
				}
			}
			if len(orig) == 0 || orig[0].ID != g.Event {
				// A hold whose event cannot be found is not back: it is
				// told, as what it is, rather than dropped.
				out = append(out, Held{Event: g.Event, About: g.About, Title: g.Title, What: "the event " + g.Event, Missing: true,
					Back:   Back{How: "the event it is about is not in the log"},
					Record: dispatch.Record{Seq: g.EventSeq, Event: dispatch.Event{ID: g.Event, Type: g.About}}})
				continue
			}
			h := Held{Event: g.Event, About: g.About, Title: g.Title, Record: orig[0]}
			h.Kind, h.Moment, _ = s.Explained(orig[0])
			h.What = s.what(ctx, orig[0])
			if h.Back, err = s.Came(ctx, orig[0]); err != nil {
				return nil, err
			}
			out = append(out, h)
		}
		if len(recs) < 200 {
			return out, nil
		}
	}
}

// what names what an event says failed, in a few words.
func (s *Service) what(ctx context.Context, r dispatch.Record) string {
	switch r.Type {
	case kube.TypeJobEnded:
		var j kube.JobEnded
		_ = json.Unmarshal(r.Data, &j)
		if j.Task != "" {
			if st, err := s.Log.Explain(ctx, j.Task); err == nil {
				if id := sessionOf(st.Spec); id != "" {
					return fmt.Sprintf("session %s's pod (%s)", id[:min(len(id), 8)], j.Template)
				}
			}
		}
		return "the Job " + j.Job
	case dispatch.TypeOverran, dispatch.TypeNotStarted:
		return "the task " + r.Subject
	case TypeTaskFinished:
		var f struct{ Routine, Agent string }
		_ = json.Unmarshal(r.Data, &f)
		return fmt.Sprintf("the routine %s of %s", f.Routine, f.Agent)
	case kube.TypeRunMissed:
		var m kube.RunMissed
		_ = json.Unmarshal(r.Data, &m)
		return fmt.Sprintf("the run of %s at %s", m.CronJob, m.Tick.UTC().Format("15:04"))
	case dispatch.TypeMissed:
		return "the schedule " + r.Subject
	case disk.TypeUnread:
		return "the nodes' disk reading"
	case owners.TypeUnread:
		return "the sandbox's listing"
	}
	return r.Type
}

func clock(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// span is a length for a person: 30 min, 1h30.
func span(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dh%02d", int(d.Hours()), int(d.Minutes())%60)
}
