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
// itself (ADR 0146).

// deadlineLook is how far back the Jobs' ends are looked at for a
// session's pod its deadline ended (of the latest the runner reads): a
// day, so that a dispatcher away for hours still puts each on record and
// tells what is to be told; each end once, by its record.
const deadlineLook = 24 * time.Hour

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
			// On record: the owner is told what is still to be told.
			return false, r.tellDeadline(ctx, s.ID, e)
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
		if (j.Started != nil && c.Started.Before(j.Started.Add(-time.Minute))) || c.Started.After(j.Ended) {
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
	untold := ""
	if !e.TakenUp {
		untold, e.Told = DeadlineWords(s, t, e), true
	}
	// On record first, once (its transaction refuses a second, of another
	// pass or dispatcher); then the owner is told, and that on record too:
	// a tell that failed, or a dispatcher stopped before its record, is
	// told at a later pass (review of ADR 0146, 2).
	var noted PodEnd
	_, err = r.Records.SessionEvent(ctx, s.ID, "pod.deadline", e, func(x *Session) error {
		for _, p := range x.PodEnds {
			if p.Noted && (p.Job == j.Job || of(p.Pod)) {
				return errNoted
			}
		}
		end := PodEnd{Pod: e.Pod, At: e.At, Cause: records.EndDeadline, Reason: clip(j.Why.Message, 300)}
		if old, ok := records.PodEndOf(*x, e.Pod); ok && old.Cause == records.EndDeadline {
			end = old
		}
		end.Job, end.Noted, end.Untold = j.Job, true, untold
		if end.Pod == "" {
			end.Pod = j.Job // the pod's name is not known: its Job's
		}
		records.AddPodEnd(x, end)
		noted = end
		return nil
	})
	if errors.Is(err, errNoted) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, r.tellDeadline(ctx, s.ID, noted)
}

// errNoted: the end is on record already.
var errNoted = errors.New("the pod's deadline is on record already")

// tellLease is how long a pass that is telling the owner of a pod's
// deadline holds the tell on record before another may tell it.
const tellLease = 2 * time.Minute

// errTelling: another pass (or dispatcher) is telling it now.
var errTelling = errors.New("the owner is being told of it now")

// tellDeadline tells the owner of a pod's end on record whose cut work
// nothing takes up, if he is still to be told, and puts it on record that
// he was. The tell is taken on record first (Telling, for tellLease), so
// that two passes or dispatchers do not both tell it; one that stopped
// before its tell went is told by another once its lease has passed.
// Told and not yet on record (a store error) is remembered, not told
// again by this process (review of ADR 0146, A).
func (r *Runner) tellDeadline(ctx context.Context, session string, end PodEnd) error {
	if end.Untold == "" {
		return nil
	}
	if r.Tell == nil {
		return errors.New("the runner has no way to tell the owner")
	}
	if !r.toldDeadline(end.Job) {
		now := r.now()
		words := ""
		_, err := r.Records.SessionEvent(ctx, session, "pod.deadline.telling", map[string]any{"job": end.Job}, func(x *Session) error {
			for i := range x.PodEnds {
				p := &x.PodEnds[i]
				if p.Job != end.Job {
					continue
				}
				if p.Untold == "" {
					return errNoted
				}
				if !p.Telling.IsZero() && now.Sub(p.Telling) < tellLease {
					return errTelling
				}
				p.Telling, words = now, p.Untold
				return nil
			}
			return errNoted
		})
		if errors.Is(err, errNoted) || errors.Is(err, errTelling) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := r.Tell(ctx, message.Owner, words); err != nil {
			return err // told again once the lease has passed
		}
		r.toldOfDeadline(end.Job, true)
	}
	_, err := r.Records.SessionEvent(ctx, session, "pod.deadline.told", map[string]any{"job": end.Job, "pod": end.Pod}, func(x *Session) error {
		for i := range x.PodEnds {
			if x.PodEnds[i].Job == end.Job {
				x.PodEnds[i].Untold, x.PodEnds[i].Telling = "", time.Time{}
			}
		}
		return nil
	})
	if err == nil {
		r.toldOfDeadline(end.Job, false)
	}
	return err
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
