package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// A notice the dispatcher handed on that did not go out (ADR
// new-lost-notice). Its task is tried again, with a wait that doubles, for
// about an hour: an outage of the way to the owner (the proxy, the
// cluster's DNS, the messaging service) is ridden out. One that still
// fails is recorded as notice.failed, which `dispatcher notices` shows,
// and is told to the owner in the next notice the dispatcher hands on, as
// a line naming it; one that a notice carried is told once that notice's
// task is done, and carried again by a later one if that one fails too.
// Where no notice comes within UnsentWait of a failure, a notice of its
// own says so. The notice itself is never sent again: the line names it,
// and its words are in the log.

// TypeFailed records a notice handed on whose task ended failed: its
// retries spent, its words refused, or its attempt killed while it ran
// (then it may have gone: MayHaveGone).
const TypeFailed = "notice.failed"

// UnsentMark is where the reader keeps the notices that did not go out and
// were not yet told in one that did.
const UnsentMark = "notices-unsent"

// unsentType is the type of the record a notice of unsent notices is given
// for; its ID names it, its task's ID too.
const unsentType = "notice.unsent"

// UnsentWait is how long a notice that did not go out waits for another
// notice to carry it before one of its own is given.
const UnsentWait = 15 * time.Minute

// unsentMost bounds the notices kept to be told; the oldest past it are
// dropped from the mark (their notice.failed stays in the log), and a
// line names at most unsentNamed of them.
const (
	unsentMost  = 50
	unsentNamed = 3
)

// Failed is what a notice.failed says: the notice as its notice.sent kept
// it, and how its task ended.
type Failed struct {
	Given
	// SentAt is when it was handed on, as its notice.sent says.
	SentAt time.Time `json:"sent_at,omitzero"`
	// Attempts is how many attempts its task made.
	Attempts int `json:"attempts"`
	// Why is how its last attempt ended, as the dispatcher heard it.
	Why string `json:"why,omitempty"`
	// MayHaveGone says its last attempt was killed while it ran (its
	// Job's deadline, or its time limit): it may have reached the owner.
	MayHaveGone bool `json:"may_have_gone,omitempty"`
	// Refused says notify-owner refused its words.
	Refused bool `json:"refused,omitempty"`
}

// unsent is a notice that did not go out, to be told.
type unsent struct {
	Task  string    `json:"task"`
	Title string    `json:"title"`
	At    time.Time `json:"at"` // when it was handed on
	Maybe bool      `json:"maybe,omitempty"`
	// Since is when it last failed to be told: its own task's failure, or
	// that of the notice that carried it.
	Since time.Time `json:"since"`
	// By is the notice task that carries it now; "" while none does.
	By string `json:"by,omitempty"`
}

type unsentState struct {
	Unsent []unsent `json:"unsent,omitempty"`
	// Own counts the notices of unsent notices given, which name theirs.
	Own int `json:"own,omitempty"`
}

func (n *Notifier) unsentState(ctx context.Context) (unsentState, error) {
	var st unsentState
	_, err := n.Log.Mark(ctx, UnsentMark, &st)
	return st, err
}

// isOwnUnsent says a notice task is a notice of unsent notices.
func isOwnUnsent(task string) bool { return strings.HasPrefix(task, TaskID(unsentType+"/")) }

// carry puts the notices not yet told, and not carried by another, in a
// notice about to be handed on as task: a line at the end of its text,
// within Most. It says which it carries, and the state to keep once the
// notice is handed on (nil when it carries none).
func (n *Notifier) carry(ctx context.Context, no Notice, r dispatch.Record, task string) (Notice, []string, *unsentState, error) {
	st, err := n.unsentState(ctx)
	if err != nil {
		return no, nil, nil, err
	}
	var items, tasks []string
	for i := range st.Unsent {
		u := &st.Unsent[i]
		if u.By != "" && u.By != task {
			continue
		}
		u.By = task
		tasks = append(tasks, u.Task)
		if len(items) < unsentNamed {
			item := fmt.Sprintf("“%s” (%s", line(u.Title, 80), at(u.At))
			if u.Maybe {
				item += "; it may have reached you"
			}
			items = append(items, item+")")
		}
	}
	if len(tasks) == 0 {
		return no, nil, nil, nil
	}
	list := strings.Join(items, ", ")
	if more := len(tasks) - len(items); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	words := "An earlier notice did not reach you"
	if len(tasks) > 1 {
		words = fmt.Sprintf("%d earlier notices did not reach you", len(tasks))
	}
	carried := fmt.Sprintf("%s: %s. See: %s.", words, list, n.deploy("dispatch notices"))
	if no.Text == "" {
		no.Text = carried
	} else {
		no = n.fitTo(no, r, Most-len([]rune(carried))-1)
		no.Text += "\n" + carried
	}
	return no, tasks, &st, nil
}

// noticeEnded takes in the end of a notice's task: done, what it carried
// was told; failed, it is recorded as notice.failed and kept to be told,
// with what it carried.
func (n *Notifier) noticeEnded(ctx context.Context, r dispatch.Record) error {
	st, err := n.unsentState(ctx)
	if err != nil {
		return err
	}
	if r.Type == dispatch.TypeDone {
		return n.told(ctx, st, r.Subject)
	}
	// A failure taken in already (the log read again after a restart) is
	// not kept again: it may have been told since.
	key := strings.TrimPrefix(r.Subject, "notice/")
	if _, done, err := n.Log.Event(ctx, TypeFailed+"/"+key); err != nil || done {
		return err
	}
	var tr dispatch.Transition
	_ = json.Unmarshal(r.Data, &tr)
	f := Failed{Attempts: attemptNumber(tr.Attempt)}
	switch {
	case tr.Overran:
		f.Why, f.MayHaveGone = "its attempt ran past its time limit; the dispatcher never heard that its Job ended", true
	case tr.Event != "":
		rec, found, err := n.Log.Event(ctx, tr.Event)
		if err != nil {
			return err
		}
		var fin dispatch.Finished
		if found && json.Unmarshal(rec.Data, &fin) == nil {
			f.Why, f.MayHaveGone, f.Refused = line(fin.Message, 300), fin.MayHaveWorked, fin.Refused
		}
		// Its command ended well as its Job's deadline passed: it went.
		if f.MayHaveGone {
			job, found, err := n.Log.Event(ctx, kube.TypeJobEnded+"/"+strings.TrimPrefix(tr.Event, dispatch.TypeFinished+"/"))
			if err != nil {
				return err
			}
			var j kube.JobEnded
			if found && json.Unmarshal(job.Data, &j) == nil && j.ExitCode != nil && *j.ExitCode == 0 {
				return n.told(ctx, st, r.Subject)
			}
		}
	}
	subject := r.Subject
	rec, found, err := n.Log.Event(ctx, TypeSent+"/"+key)
	if err != nil {
		return err
	}
	if found && json.Unmarshal(rec.Data, &f.Given) == nil {
		f.SentAt, subject = rec.Time, rec.Subject
	} else if s, err := n.Log.Explain(ctx, r.Subject); err == nil {
		// A notice handed on before its record said so: its words from
		// its task.
		var p kube.Payload
		_ = json.Unmarshal(s.Spec.Payload, &p)
		f.Title, f.Text = p.Env["TASK_TITLE"], p.Env["TASK_TEXT"]
	}
	f.Given.Task = r.Subject
	if f.SentAt.IsZero() {
		f.SentAt = r.Time
	}
	n.Logger.Error("a notice did not go out", "task", r.Subject, "attempt", tr.Attempt, "why", f.Why, "may_have_gone", f.MayHaveGone)
	// What it carried is carried again by the next; it is kept itself,
	// unless it was a notice of unsent notices only, which says nothing
	// they do not.
	known := false
	for i := range st.Unsent {
		if st.Unsent[i].By == r.Subject {
			st.Unsent[i].By, st.Unsent[i].Since = "", r.Time
		}
		known = known || st.Unsent[i].Task == r.Subject
	}
	if !known && !isOwnUnsent(r.Subject) {
		title := f.Title
		if title == "" {
			title = "a notice of task " + r.Subject
		}
		st.Unsent = append(st.Unsent, unsent{Task: r.Subject, Title: title, At: f.SentAt, Since: r.Time, Maybe: f.MayHaveGone})
		if len(st.Unsent) > unsentMost {
			st.Unsent = st.Unsent[len(st.Unsent)-unsentMost:]
		}
	}
	// The record last: a pass that stops before it takes the failure in
	// again, which keeps it once.
	if err := n.Log.SetMark(ctx, UnsentMark, st); err != nil {
		return err
	}
	data, _ := json.Marshal(f)
	return n.Log.Emit(ctx, dispatch.Event{ID: TypeFailed + "/" + key, Type: TypeFailed, Source: Source, Subject: subject, Data: data})
}

// told forgets the notices a notice task that went carried.
func (n *Notifier) told(ctx context.Context, st unsentState, task string) error {
	kept := st.Unsent[:0]
	for _, u := range st.Unsent {
		if u.By != task {
			kept = append(kept, u)
		}
	}
	if len(kept) == len(st.Unsent) {
		return nil
	}
	st.Unsent = kept
	return n.Log.SetMark(ctx, UnsentMark, st)
}

// unsentDue gives a notice of its own for the notices that did not go out
// where none has carried them within UnsentWait of the latest failure to
// tell them (their own, or that of a notice that carried them):
// the way to the owner may be back, and nothing else may be told for a
// while.
func (n *Notifier) unsentDue(ctx context.Context) error {
	if !n.Enabled {
		return nil
	}
	st, err := n.unsentState(ctx)
	if err != nil {
		return err
	}
	var latest time.Time
	waiting := 0
	for _, u := range st.Unsent {
		if u.By == "" {
			waiting++
			if u.Since.After(latest) {
				latest = u.Since
			}
		}
	}
	if waiting == 0 || n.now().Sub(latest) < UnsentWait {
		return nil
	}
	r := dispatch.Record{Event: dispatch.Event{ID: fmt.Sprintf("%s/%d", unsentType, st.Own+1), Type: unsentType, Source: Source, Subject: "notices"}}
	no := Notice{Title: "Notices that did not reach you", Urgency: "today", Importance: "normal", Event: r.ID}
	return n.give(ctx, r, no, giving{})
}

// carried is what give keeps once a notice is handed on: the state with
// the notices it carries, and one more of its own where it is one.
func (n *Notifier) carried(ctx context.Context, st *unsentState, r dispatch.Record) error {
	if st == nil {
		return nil
	}
	if r.Type == unsentType {
		st.Own++
	}
	return n.Log.SetMark(ctx, UnsentMark, st)
}
