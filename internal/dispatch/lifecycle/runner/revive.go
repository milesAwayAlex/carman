package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// StopAfter is how long a session that ended may keep its pod before
// Reconcile ends it: its own task finished in a turn that goes on.
const StopAfter = 10 * time.Minute

// HandoverStopAfter is how long a session that handed its task over may
// keep its pod: the next session's pod waits for the volume it holds.
const HandoverStopAfter = 3 * time.Minute

// Stop ends the pods of a session that has ended (records.Stopper): its
// pods that are pending or running, found by the session's labels, are
// deleted, and the supervisor ends each within its grace. The Job is left
// to end of itself (backoffLimit 0), so that its end is recorded and the
// dispatcher's attempt, with its place in the sessions' pool, ends with it:
// a Job deleted while it runs is never told ended. A Job whose pod has not
// come yet ends when the pod comes, told at its start that the session has
// ended. One already gone is no error.
//
// Before a pod is deleted, the end of its Job is recorded as the
// dispatcher's (kube.TypeJobEnding), with the session's end for its
// cause: the Job's failure that follows is its doing, not the Job's, and
// is not told to the owner as a failure. A turn cut at its task's limit,
// or a session with no end on record, is marked to be told all the same.
// A pod whose Job could not be marked is not deleted; Reconcile finds it
// again. When the delete fails the mark is withdrawn, so that a failure
// of the pod's own before the next try is told.
func (r *Runner) Stop(ctx context.Context, sessionID string) error {
	if r.Kube == nil {
		return nil
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				DeletionTimestamp *string           `json:"deletionTimestamp"`
				Labels            map[string]string `json:"labels"`
				OwnerReferences   []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
					UID  string `json:"uid"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	sel := LabelSession + "=" + kube.LabelValue(sessionID) + "," + LabelLifecycle + "=session"
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.List("pods", sel), nil, &list); err != nil {
		return err
	}
	var errs []error
	var pods []string
	var why *kube.JobEnding
	for _, p := range list.Items {
		if p.Metadata.DeletionTimestamp != nil || (p.Status.Phase != "Pending" && p.Status.Phase != "Running" && p.Status.Phase != "") {
			continue
		}
		var mark kube.JobEnding
		if job := jobOf(p.Metadata.Labels); job != "" && r.Emit != nil {
			if why == nil {
				w := r.stopCause(ctx, sessionID)
				why = &w
			}
			mark = *why
			mark.Job, mark.UID = job, p.Metadata.Labels["batch.kubernetes.io/controller-uid"]
			for _, o := range p.Metadata.OwnerReferences {
				if o.Kind == "Job" && o.Name == job && o.UID != "" {
					mark.UID = o.UID
				}
			}
			if err := r.Emit(ctx, kube.Ending(mark, Source, r.now())); err != nil {
				errs = append(errs, fmt.Errorf("pod %s: recording that its Job %s is ended: %w", p.Metadata.Name, job, err))
				continue
			}
		}
		err := r.Kube.Do(ctx, http.MethodDelete, r.Kube.Path("pods")+"/"+p.Metadata.Name, nil, nil)
		if err != nil && !kube.IsStatus(err, http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("pod %s: %w", p.Metadata.Name, err))
			if mark.Job != "" {
				// The pod runs on: a failure of its own before the next
				// try is told (the watcher reads the latest mark).
				back := mark
				back.Withdrawn, back.Tell, back.Cause = true, false, "its pod "+p.Metadata.Name+" was not deleted: "+err.Error()
				wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				if err := r.Emit(wctx, kube.Ending(back, Source, r.now())); err != nil {
					errs = append(errs, fmt.Errorf("pod %s: withdrawing the mark on its Job %s: %w", p.Metadata.Name, mark.Job, err))
				}
				cancel()
			}
			continue
		}
		pods = append(pods, p.Metadata.Name)
	}
	if len(pods) > 0 {
		_, err := r.Records.SessionEvent(ctx, sessionID, "stopped", map[string]any{"pods": pods}, nil)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// jobOf is the Job a pod is of, by the labels its Job gave it.
func jobOf(labels map[string]string) string {
	if j := labels["batch.kubernetes.io/job-name"]; j != "" {
		return j
	}
	return labels["job-name"]
}

// stopCause is why Stop ends a session's pods, in the dispatcher's words:
// the session's end, as its record says. A turn cut at its task's limit
// is an overrun, and a session with no end on record is not one Stop
// should meet: their Jobs' ends are told all the same.
func (r *Runner) stopCause(ctx context.Context, sessionID string) kube.JobEnding {
	s, ok, err := r.Records.Session(ctx, sessionID)
	switch {
	case err != nil || !ok:
		return kube.JobEnding{Cause: fmt.Sprintf("the dispatcher ended the pods of session %s, whose end it could not read", short(sessionID)), Tell: true}
	case s.Ended.IsZero():
		return kube.JobEnding{Cause: fmt.Sprintf("the dispatcher ended the pods of session %s of task %s, which had not ended", short(sessionID), s.Task), Tell: true}
	}
	return kube.JobEnding{Cause: fmt.Sprintf("its session %s of task %s ended: %s", short(sessionID), s.Task, s.EndReason), Tell: s.Cut != ""}
}

// Retries is how many times Revive wakes a session again, after a turn
// that failed or a first start that did not come, before it escalates
// the task to the owner.
const Retries = 3

// LimitUnsaid is how long a turn refused for the plan's usage limit by its
// harness's code (Codex's usage_limit_exceeded, ADR 0148, decision 8), with
// no reset the standing or its words said, waits before each wake: the
// refusal holds for longer than the retries' minutes.
const LimitUnsaid = time.Hour

// LimitHeldAtMost is the longest a wake is held for a reset a pod said
// (Codex's), past a weekly window: then it is woken, and escalated as any
// failed turn, so that a wrong word parks no session unseen.
const LimitHeldAtMost = 8 * 24 * time.Hour

// RetryWait is how long after a failure (or the last retry) the retry
// after n others comes: 2, 8 and 32 minutes; the task is escalated 32
// minutes after the last.
func RetryWait(n int) time.Duration {
	d := 2 * time.Minute
	for i := 0; i < n; i++ {
		d *= 4
	}
	return d
}

// startWait is how long a task may go without its first session started
// before Revive begins it again.
const startWait = 5 * time.Minute

// Revive keeps open tasks going, once a minute: a task with no session
// (the dispatcher stopped between recording it and starting its session)
// is begun; a session that never had its first pod is started again; a
// session whose last turn failed is told so in a message from the
// dispatcher, which wakes it. Each at most Retries times, waiting longer
// each time; then the task is escalated to the owner. Only tasks open
// are looked at, and of those waiting on something of their own only a
// wake lost on the way (review M1); held, escalated and finished ones are
// not. It gives how many it acted on.
func (r *Runner) Revive(ctx context.Context) (int, error) {
	tasks, err := r.Records.Tasks(ctx, records.TaskFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, t := range tasks {
		if !r.Runs(t.Agent) {
			continue
		}
		var did bool
		var err error
		switch {
		case t.State == records.Open:
			did, err = r.revive(ctx, t)
		case t.State == records.Waiting && !strings.HasPrefix(t.Waits, records.WaitsRoom) && !strings.HasPrefix(t.Waits, records.WaitsMore):
			// Waiting on something of its own (a child, an answer): only a
			// wake lost on the way to it is taken up (review M1).
			did, err = r.reviveWaiting(ctx, t)
		default:
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", t.ID, err))
		}
		if did {
			n++
		}
	}
	return n, errors.Join(errs...)
}

func (r *Runner) revive(ctx context.Context, t Task) (bool, error) {
	now := r.now()
	if t.Conversation() && len(t.Sessions) == 0 {
		// Its opening was cut off: the owner opens it again, and nothing
		// starts it without him (ADR 0118).
		return false, nil
	}
	if len(t.Sessions) == 0 {
		if now.Sub(t.Created) < startWait {
			return false, nil
		}
		return true, r.begin(ctx, t, "it had no session")
	}
	s, ok, err := r.Records.Session(ctx, t.Sessions[len(t.Sessions)-1])
	if err != nil || !ok || !s.Ended.IsZero() {
		return false, err // an ended latest session is a hand-over's
	}
	if t.Conversation() && s.Seq <= 1 && s.Profile.Harness == "" {
		// Its first start is a wake for the owner (Open, Attach), never a
		// start with a brief (ADR 0118).
		return false, nil
	}
	// A start that did not record its volume; not one that went cold.
	if s.Volume == "" && s.Profile.Harness == "" {
		if now.Sub(s.Created) < startWait {
			return false, nil
		}
		return true, r.begin(ctx, t, "its session's start did not finish")
	}
	started := s.Profile.Harness != ""
	if started && s.TurnFailed.IsZero() {
		return r.quiet(ctx, t, s, now)
	}
	// Its task's third kill for memory escalates it, with the facts,
	// instead of a wake (ADR 0140).
	var end PodEnd
	if started && t.Routine == "" {
		var did bool
		if s, end, did, err = r.killsFirst(ctx, t, s); did || err != nil {
			return did, err
		}
	}
	// Woken again (by its last try, or by a note of what ended with its
	// pod) and in a turn now, or a wake of it on its way: its failed-turn
	// mark clears only when that turn ends well, and no further try is
	// sent, nor the task escalated, meanwhile (ADR 0140).
	// Held off no longer than HoldLimit with nothing heard of it: a turn
	// that asks nothing of the model, or a wake that does not come, has
	// its task escalated (review of ADR 0140, 3).
	held := ""
	if started && s.Activity == records.Turn && (s.Tier == records.TierPod || s.Tier == records.TierHeld) {
		held = "it is in a turn that has asked nothing of the model"
	} else if started {
		if w, err := r.Records.MessageWaits(ctx, s.ID); err != nil {
			return false, err
		} else if w.Open {
			held = "a wake of it, on its way, has not come"
		}
	}
	if held != "" {
		since := latest(s.TurnFailed, s.RetriedAt, s.LastRequest, s.LastWake)
		// An owner's conversation may wait on the owner in its turn.
		if now.Sub(since) < HoldLimit || t.Conversation() {
			return false, nil
		}
		if t.Routine == "" {
			woken := ""
			if s.Retries > 0 {
				woken = fmt.Sprintf(", it was woken again (try %d of %d),", s.Retries, Retries)
			}
			return true, r.escalate(ctx, t, s, fmt.Sprintf("session %s's last turn failed (%s)%s and %s since %s",
				short(s.ID), s.TurnError, woken, held, clock(since)))
		}
	}
	// A scheduled routine's run that did not finish is not taken up again
	// in its conversation: it failed, as its Job did when it ended in error,
	// and the next tick runs the routine again.
	if started && t.Routine != "" {
		_, err := r.Records.FinishAs(ctx, "dispatcher", t.ID, records.Failed,
			records.Result{First: clip("the routine "+t.Routine+"'s run did not finish: "+s.TurnError, 300)})
		return true, err
	}
	// A turn stopped at the plan's usage limit is woken once the limit has
	// reset, if its words say when (ADR 0067), or its harness's code and
	// the standing it read (Codex: ADR 0148, decision 8), and not before.
	if started {
		reset, limited := s.TurnResets, s.TurnLimited
		if !limited {
			reset, limited = message.LimitReset(s.TurnError, s.TurnFailed)
		} else if reset.IsZero() {
			// Refused for the limit by its code, with no reset said: an
			// hour after it each time, not the retries' minutes.
			reset = s.TurnFailed.Add(LimitUnsaid)
		} else if most := s.TurnFailed.Add(LimitHeldAtMost); reset.After(most) {
			// A reset said further off than any window is held no longer.
			reset = most
		}
		if limited && !reset.IsZero() && now.Before(reset.Add(time.Minute)) {
			return false, nil
		}
	}
	// After the last try, the wait before escalating is the last one's.
	wait := RetryWait(min(s.Retries, Retries-1))
	if !started {
		wait = max(wait, startWait)
	}
	if now.Sub(latest(s.Created, s.TurnFailed, s.RetriedAt)) < wait {
		return false, nil
	}
	if !started {
		// Its start may only be waiting for a place: not again while it is.
		if st, err := r.startState(ctx, s); err != nil {
			return false, err
		} else if st == string(dispatch.Pending) || st == string(dispatch.Running) || st == string(dispatch.Waiting) {
			return false, nil
		}
	}
	why := "its first pod did not start"
	if started {
		why = "its last turn failed: " + s.TurnError
		if end.Cause != "" {
			why += " (" + end.Cause + ")"
		}
	}
	if s.Retries >= Retries {
		return true, r.escalate(ctx, t, s, fmt.Sprintf("session %s was woken %d times and %s", short(s.ID), s.Retries, why))
	}
	s, err = r.Records.SessionEvent(ctx, s.ID, "revived", map[string]any{"try": s.Retries + 1, "why": why},
		func(x *Session) error { x.Retries++; x.RetriedAt = now; return nil })
	if err != nil {
		return false, err
	}
	if !started {
		class, err := r.class(ctx, s.Agent)
		if err != nil {
			return true, err
		}
		return true, r.submit(ctx, s, class, startTask(s), PriorityStart, map[string]string{EnvLifecycle: Start})
	}
	if r.Tell == nil {
		return true, errors.New("the runner has no way to tell a session")
	}
	return true, r.Tell(ctx, message.SessionAddress(s.ID), ReviveWords(t.ID, s, end))
}

// ReviveWords are the message that wakes a session whose last turn
// failed: why, and for a pod that ended, how it ended and what to do
// now (ADR 0140); then which try it is.
func ReviveWords(taskID string, s Session, end PodEnd) string {
	if words := PodEndWords(taskID, end); words != "" {
		return fmt.Sprintf("The dispatcher: your last turn did not finish. %s Go on with your task %s from where it stopped (try %d of %d).",
			words, taskID, s.Retries, Retries)
	}
	return fmt.Sprintf("The dispatcher: your last turn did not finish (%s). Go on with your task %s from where it stopped "+
		"(try %d of %d). If it cannot go on, say so: dispatcher task state %s escalated 'WHY'.", s.TurnError, taskID, s.Retries, Retries, taskID)
}

// HoldLimit is how long Revive holds off for a session whose last turn
// failed while it is in a turn again, or a wake of it is on its way,
// nothing heard of it (no model request, no wake) meanwhile: past it,
// the task is escalated. A turn's commands are bounded well within it.
const HoldLimit = time.Hour

// NudgeAfter is how long an open task may sit, its session's last turn
// ended well and its pod gone, nothing happening to it, before the
// session is asked to finish it or say what it waits on; as long again
// after that, the owner is told (review M2).
const NudgeAfter = 30 * time.Minute

// quiet takes up an open task whose session's last turn ended well and
// that has no pod: a wake of it whose pod ended before a turn is made
// again (review M1); one left open, waiting on no child, is asked once
// to finish or say what it waits on, and then the owner is told, once
// while the task does not change (review M2).
func (r *Runner) quiet(ctx context.Context, t Task, s Session, now time.Time) (bool, error) {
	if s.Tier == records.TierPod || s.Tier == records.TierHeld || s.Cut != "" || s.Attached != nil || s.FollowUp != nil {
		return false, nil
	}
	w, err := r.Records.MessageWaits(ctx, s.ID)
	if err != nil {
		return false, err
	}
	if len(w.Lost) > 0 {
		return r.wakeAgain(ctx, t, s, w.Lost, now)
	}
	// A routine's run ends with its turn; a hand-over asked for is the
	// dispatcher's own to finish. A wake of it on its way (waiting for a
	// place or a restore), or a message it asked for at a time, is what
	// it waits on (review S1, S2).
	if t.Routine != "" || s.HandoverAsked != nil || w.Open || !w.Timer.IsZero() {
		return false, nil
	}
	// An owner's conversation is not woken to be asked about its task: he
	// comes and goes, and closes it himself (ADR 0118).
	if t.Conversation() {
		return false, nil
	}
	// The owner's visit counts as something happening.
	if now.Sub(latest(s.LastRequest, s.LastWake, t.Changed, s.AskedToFinish, s.IdleTold, s.Visited)) < NudgeAfter {
		return false, nil
	}
	kids, err := r.Records.Children(ctx, t.ID)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(kids, func(k Task) bool { return !records.Finished(k.State) }) {
		return false, nil // a child's end wakes it
	}
	if r.Tell == nil {
		return false, errors.New("the runner has no way to tell a session")
	}
	idle := now.Sub(latest(s.LastRequest, s.LastWake))
	switch {
	case !s.AskedToFinish.After(t.Changed):
		if _, err := r.Records.SessionEvent(ctx, s.ID, "asked-to-finish", map[string]any{"task": t.ID},
			func(x *Session) error { x.AskedToFinish = now; return nil }); err != nil {
			return false, err
		}
		body := fmt.Sprintf("The dispatcher: your task %s is open, and your last turn ended %s ago without finishing it or saying what it waits on. "+
			"If it is done: dispatcher task finish %s done 'FIRST LINE OF THE RESULT'. If it waits on something outside (an answer, a person): "+
			"dispatcher task state %s waiting 'ON WHAT'. If it cannot go on: dispatcher task state %s escalated 'WHY'. "+
			"Otherwise go on with it. You are asked this once; after that the owner is told.", t.ID, idle.Round(time.Minute), t.ID, t.ID, t.ID)
		return true, r.Tell(ctx, message.SessionAddress(s.ID), body)
	case !s.IdleTold.After(s.AskedToFinish):
		// An item of the owner's queue: the queue says it stalled itself.
		if queued, err := r.Records.QueuedTask(ctx, t); err != nil || queued {
			return false, err
		}
		if _, err := r.Records.SessionEvent(ctx, s.ID, "idle.told", map[string]any{"task": t.ID},
			func(x *Session) error { x.IdleTold = now; return nil }); err != nil {
			return false, err
		}
		body := fmt.Sprintf("Task %s (%s) of agent %s is open and nothing is happening to it: its session %s was asked at %s to finish it or say what it waits on, "+
			"and its turns since ended without doing either. It is not woken again until something changes. `dispatcher task show %s` shows it; "+
			"a message to its session goes on with it, and `dispatcher task cancel %s` ends it.",
			t.ID, t.Title, t.Agent, short(s.ID), s.AskedToFinish.UTC().Format("15:04 UTC"), t.ID, t.ID)
		return true, r.Tell(ctx, message.Owner, body)
	}
	return false, nil
}

// wakeAgain wakes a session whose wake ended before its pod gave it its
// messages (before a turn, or after one, to a message that waited for
// that wake), the messages given to it with the dispatcher's: at
// once, then after the waits of a failed turn; then its task is escalated.
func (r *Runner) wakeAgain(ctx context.Context, t Task, s Session, lost []string, now time.Time) (bool, error) {
	if s.Retries > 0 && now.Sub(s.RetriedAt) < RetryWait(min(s.Retries, Retries-1)) {
		return false, nil
	}
	why := "a pod woken for its messages (" + strings.Join(lost, ", ") + ") ended before they were given to it"
	if s.Retries >= Retries {
		return true, r.escalate(ctx, t, s, fmt.Sprintf("session %s was woken %d times and %s", short(s.ID), s.Retries, why))
	}
	if r.Tell == nil {
		return false, errors.New("the runner has no way to tell a session")
	}
	s, err := r.Records.SessionEvent(ctx, s.ID, "revived", map[string]any{"try": s.Retries + 1, "why": why, "messages": lost},
		func(x *Session) error { x.Retries++; x.RetriedAt = now; return nil })
	if err != nil {
		return false, err
	}
	body := fmt.Sprintf("The dispatcher: a pod started to give you your messages ended before it gave you them all (try %d of %d to wake you again). "+
		"The messages that waited are given to you with this one; go on with your task %s.", s.Retries, Retries, t.ID)
	return true, r.Tell(ctx, message.SessionAddress(s.ID), body)
}

// reviveWaiting wakes again the session of a task waiting on something of
// its own whose wake for it ended before its turn: the child's end, the
// answer it waits on, never handed over.
func (r *Runner) reviveWaiting(ctx context.Context, t Task) (bool, error) {
	if len(t.Sessions) == 0 {
		return false, nil
	}
	s, ok, err := r.Records.Session(ctx, t.Sessions[len(t.Sessions)-1])
	if err == nil && ok && s.Ended.IsZero() && t.Routine == "" {
		// A third kill for memory escalates a task waiting on something of
		// its own as well (ADR 0140): the note that would have
		// woken its session is not sent.
		if _, _, did, err := r.killsFirst(ctx, t, s); did || err != nil {
			return did, err
		}
	}
	if err != nil || !ok || !s.Ended.IsZero() || s.Profile.Harness == "" || !s.TurnFailed.IsZero() ||
		s.Tier == records.TierPod || s.Tier == records.TierHeld || s.Cut != "" || s.Attached != nil || s.FollowUp != nil {
		return false, err
	}
	w, err := r.Records.MessageWaits(ctx, s.ID)
	if err != nil || len(w.Lost) == 0 {
		return false, err
	}
	return r.wakeAgain(ctx, t, s, w.Lost, r.now())
}

// begin starts a task's first session again; a refusal escalates it.
func (r *Runner) begin(ctx context.Context, t Task, why string) error {
	if _, err := r.Begin(ctx, t.ID); err != nil {
		return errors.Join(err, r.escalate(ctx, t, Session{}, "its first session did not start ("+why+"): "+err.Error()))
	}
	return nil
}

func (r *Runner) escalate(ctx context.Context, t Task, s Session, why string) error {
	if r.Escalate == nil {
		return errors.New("the runner has no way to escalate a task")
	}
	if s.ID != "" {
		// The owner who sets it open again gives it its tries again, and
		// the fallback by rule its count of cuts (review of slice C8, F1).
		if _, err := r.Records.SessionEvent(ctx, s.ID, "revive.escalated", map[string]any{"why": why},
			func(x *Session) error { x.Retries, x.RetriedAt, x.TurnCuts = 0, r.now(), 0; return nil }); err != nil {
			return err
		}
	}
	return r.Escalate(ctx, t.ID, why)
}

// startTask is the dispatcher's task of a session's start: its first, and
// one for each retry.
func startTask(s Session) string {
	if s.Retries == 0 {
		return "lifecycle-start/" + s.ID
	}
	return fmt.Sprintf("lifecycle-start/%s/%d", s.ID, s.Retries)
}

// startState is where the session's latest start is: "" when the
// dispatcher has no task of it.
func (r *Runner) startState(ctx context.Context, s Session) (string, error) {
	if r.Explain == nil {
		return "", nil
	}
	st, err := r.Explain(ctx, startTask(s))
	if errors.Is(err, dispatch.ErrNotFound) {
		return "", nil
	}
	return string(st.State), err
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
