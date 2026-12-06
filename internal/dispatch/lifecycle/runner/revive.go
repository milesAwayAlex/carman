package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
func (r *Runner) Stop(ctx context.Context, sessionID string) error {
	if r.Kube == nil {
		return nil
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string  `json:"name"`
				DeletionTimestamp *string `json:"deletionTimestamp"`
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
	for _, p := range list.Items {
		if p.Metadata.DeletionTimestamp != nil || (p.Status.Phase != "Pending" && p.Status.Phase != "Running" && p.Status.Phase != "") {
			continue
		}
		err := r.Kube.Do(ctx, http.MethodDelete, r.Kube.Path("pods")+"/"+p.Metadata.Name, nil, nil)
		if err != nil && !kube.IsStatus(err, http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("pod %s: %w", p.Metadata.Name, err))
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

// Retries is how many times Revive wakes a session again, after a turn
// that failed or a first start that did not come, before it escalates
// the task to the owner.
const Retries = 3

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
// (not waiting, escalated or finished) are looked at. It gives how many
// it acted on.
func (r *Runner) Revive(ctx context.Context) (int, error) {
	tasks, err := r.Records.Tasks(ctx, records.TaskFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, t := range tasks {
		if t.State != records.Open || !r.Runs(t.Agent) {
			continue
		}
		did, err := r.revive(ctx, t)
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
	if s.Volume == "" {
		if now.Sub(s.Created) < startWait {
			return false, nil
		}
		return true, r.begin(ctx, t, "its session's start did not finish")
	}
	started := s.Profile.Harness != ""
	if started && s.TurnFailed.IsZero() {
		return false, nil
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
	// reset, if its words say when (ADR 0067), and not before.
	if started {
		if reset, limited := message.LimitReset(s.TurnError, s.TurnFailed); limited && !reset.IsZero() && now.Before(reset.Add(time.Minute)) {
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
	body := fmt.Sprintf("The dispatcher: your last turn did not finish (%s). Go on with your task %s from where it stopped "+
		"(try %d of %d). If it cannot go on, say so: dispatcher task state %s escalated 'WHY'.", s.TurnError, t.ID, s.Retries, Retries, t.ID)
	return true, r.Tell(ctx, message.SessionAddress(s.ID), body)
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
		// The owner who sets it open again gives it its tries again.
		if _, err := r.Records.SessionEvent(ctx, s.ID, "revive.escalated", map[string]any{"why": why},
			func(x *Session) error { x.Retries, x.RetriedAt = 0, r.now(); return nil }); err != nil {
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
