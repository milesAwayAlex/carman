package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// A session's pod ended by its Job's deadline (sessions.podDeadline, 12h;
// sessions.attended.podDeadline, 24h, for the owner's conversations) is an
// ordinary end of the pod, not a failure: the session goes on in the next
// pod, woken as for any end of one (a cut turn by Revive, its commands'
// ends by their messages, the next message otherwise). The notice of the
// Job's end is withheld (notice: pod_deadline); the runner puts the end on
// the session's record with what it cut and what wakes the session, and
// tells the owner only when work was cut and nothing takes it up by
// itself (ADR new-deadline-not-failure).

// deadlineLook is how far back the Jobs' ends are looked at for a
// session's pod its deadline ended.
const deadlineLook = 2 * time.Hour

// deadlineSettle is how long after such a Job's end its session's record
// may still name the pod (its supervisor's last reports, or the
// reconciler's, on their way) before the end is put on record as it is.
const deadlineSettle = PodEndWait + 2*time.Minute

// DeadlineEnd is what lifecycle.session.pod.deadline says of a session's
// pod its Job's deadline ended.
type DeadlineEnd struct {
	Job string    `json:"job"`
	Pod string    `json:"pod,omitempty"`
	At  time.Time `json:"at"`
	// Ran is how long the pod ran, when the Job's start is known.
	Ran time.Duration `json:"ran,omitempty"`
	// InTurn: the end cut a turn of the session's.
	InTurn bool `json:"in_turn"`
	// Commands are the registered commands that ran when it ended.
	Commands []string `json:"commands,omitempty"`
	// Woken is what wakes the session now, in words; TakenUp, that what
	// the end cut is taken up by itself (or it cut nothing).
	Woken   string `json:"woken"`
	TakenUp bool   `json:"taken_up"`
	// Told: the owner was told, as the cut work is not taken up.
	Told bool `json:"told,omitempty"`
}

// PodDeadlines puts on record, once, each session's pod that its Job's
// deadline ended (lately: deadlineLook), once the session's record has
// taken the pod's end: whether it was in a turn, the commands it had
// registered that ran, and what wakes the session now. Where a turn was
// cut and the dispatcher does not take it up by itself (its task is not
// open: waiting on something, escalated, held at a limit), the owner is
// told so, plainly, before it is put on record. It gives how many it put
// on record.
func (r *Runner) PodDeadlines(ctx context.Context) (int, error) {
	if r.JobEnds == nil {
		return 0, nil
	}
	ends, err := r.JobEnds(ctx)
	if err != nil {
		return 0, err
	}
	now := r.now()
	n := 0
	var errs []error
	for _, j := range ends {
		if j.Session == "" || j.Outcome != "failed" || j.EndedBy != "" || j.Why == nil || j.Why.Killed != "deadline" || now.Sub(j.Ended) > deadlineLook {
			continue
		}
		did, err := r.podDeadline(ctx, j, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("session %s, Job %s: %w", j.Session, j.Job, err))
		}
		if did {
			n++
		}
	}
	return n, errors.Join(errs...)
}

func (r *Runner) podDeadline(ctx context.Context, j kube.JobEnded, now time.Time) (bool, error) {
	s, ok, err := r.Records.Session(ctx, j.Session)
	if err != nil || !ok {
		return false, err
	}
	of := func(pod string) bool {
		return pod != "" && (pod == j.Why.Pod || strings.HasPrefix(pod, j.Job+"-"))
	}
	for _, e := range s.PodEnds {
		if e.Noted && (e.Job == j.Job || of(e.Pod)) {
			return false, nil
		}
	}
	onIt := of(s.Pod) && (s.Tier == records.TierPod || s.Tier == records.TierHeld)
	if onIt && now.Sub(j.Ended) < deadlineSettle {
		return false, nil // its last reports, or the reconciler's, are on their way
	}
	pod := j.Why.Pod
	for _, p := range []string{s.TurnPod, s.Pod} {
		if pod == "" && of(p) {
			pod = p
		}
	}
	e := DeadlineEnd{Job: j.Job, Pod: pod, At: j.Ended}
	if j.Started != nil {
		e.Ran = j.Ended.Sub(*j.Started).Round(time.Minute)
	}
	e.InTurn = (of(s.TurnPod) && !s.TurnFailed.IsZero()) || (onIt && s.Activity == records.Turn)
	for _, c := range s.Commands {
		if j.Started != nil && c.Started.Before(j.Started.Add(-time.Minute)) || c.Started.After(j.Ended) {
			continue
		}
		if c.Exited == nil || !c.Exited.Before(j.Ended.Add(-2*time.Minute)) {
			e.Commands = append(e.Commands, ClipCmd(c.Cmd))
		}
	}
	t, _, err := r.Records.Task(ctx, s.Task)
	if err != nil {
		return false, err
	}
	w, err := r.Records.MessageWaits(ctx, s.ID)
	if err != nil {
		return false, err
	}
	e.Woken, e.TakenUp = deadlineWoken(s, t, w, e, of)
	if !e.TakenUp {
		if r.Tell == nil {
			return false, errors.New("the runner has no way to tell the owner")
		}
		if !r.toldDeadline(j.Job) {
			if err := r.Tell(ctx, message.Owner, DeadlineWords(s, t, e)); err != nil {
				return false, err
			}
			r.toldOfDeadline(j.Job, true)
		}
		e.Told = true
	}
	_, err = r.Records.SessionEvent(ctx, s.ID, "pod.deadline", e, func(x *Session) error {
		end := PodEnd{Pod: e.Pod, At: e.At, Cause: records.EndDeadline, Reason: clip(j.Why.Message, 300), Job: j.Job, Noted: true}
		if old, ok := records.PodEndOf(*x, e.Pod); ok && old.Cause == records.EndDeadline {
			old.Job, old.Noted = j.Job, true
			end = old
		}
		if end.Pod == "" {
			end.Pod = j.Job // the pod's name is not known: its Job's
		}
		records.AddPodEnd(x, end)
		return nil
	})
	if err != nil {
		return false, err
	}
	r.toldOfDeadline(j.Job, false)
	return true, nil
}

// deadlineWoken is what wakes a session whose pod its deadline ended, in
// words, and whether what the end cut is taken up by itself.
func deadlineWoken(s Session, t Task, w message.SessionWaits, e DeadlineEnd, of func(string) bool) (string, bool) {
	switch {
	case !s.Ended.IsZero():
		return "nothing: the session has ended (" + s.EndReason + ")", true
	case e.InTurn && t.Routine != "":
		return "nothing: a scheduled run's cut turn is not taken up again; its run is failed, which is told as the routine's failure", true
	case e.InTurn && t.State != records.Open:
		return fmt.Sprintf("nothing: its task %s is %s, and the dispatcher wakes a cut turn's session only for an open task", t.ID, t.State), false
	case (s.Tier == records.TierPod || s.Tier == records.TierHeld) && s.Pod != "" && !of(s.Pod):
		return "it runs again, in pod " + s.Pod, true
	case w.Open:
		return "a wake of it is on its way (a message for it: its commands' ends, a timer, a child's end)", true
	case e.InTurn:
		return "the dispatcher wakes it to go on with the cut turn (Revive, from 2 minutes after the cut, three tries, then its task is escalated)", true
	case len(w.Lost) > 0:
		return "the dispatcher wakes it again with the messages its last wake did not give it", true
	case len(e.Commands) > 0:
		return "its commands' ends were sent to it as messages, which woke it", true
	}
	return "nothing yet: it was between turns with nothing running, and the next message to it wakes it", true
}

// DeadlineWords tell the owner of a turn its pod's deadline cut that
// nothing takes up by itself.
func DeadlineWords(s Session, t Task, e DeadlineEnd) string {
	ran := ""
	if e.Ran > 0 {
		ran = fmt.Sprintf(", after %s", e.Ran)
	}
	cmds := ""
	if len(e.Commands) > 0 {
		cmds = fmt.Sprintf(" Its registered commands ended with it: %s.", strings.Join(e.Commands, "; "))
	}
	return fmt.Sprintf("Session %s of task %s (%s, agent %s): its pod reached its Job's deadline at %s%s and ended during a turn, which was cut.%s "+
		"Nothing wakes it again by itself: %s. To have it go on, send it a message (dispatcher send session/%s 'GO ON'), or set its task open; "+
		"`dispatcher task show %s` shows it.",
		short(s.ID), t.ID, t.Title, s.Agent, e.At.UTC().Format("2006-01-02 15:04 UTC"), ran, cmds, e.Woken, s.ID, t.ID)
}

// toldDeadline says the owner was told of a Job's end at a pass whose
// record did not go through; toldOfDeadline remembers it (or forgets it,
// once on record).
func (r *Runner) toldDeadline(job string) bool {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	return r.deadlineTold[job]
}

func (r *Runner) toldOfDeadline(job string, told bool) {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	if !told {
		delete(r.deadlineTold, job)
		return
	}
	if r.deadlineTold == nil {
		r.deadlineTold = map[string]bool{}
	}
	r.deadlineTold[job] = true
}
