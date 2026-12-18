package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// sessionJob is a session's pod's Job as the cluster has it: started at
// start, with its deadline, running unless cond names how it ended.
func (h *harness) sessionJob(name, task, attempt, lifecycle string, start time.Time, deadline time.Duration, cond string) {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	status := map[string]any{"startTime": start.UTC().Format(time.RFC3339), "active": 1}
	if cond != "" {
		status["conditions"] = []any{map[string]any{"type": cond, "status": "True"}}
		status["active"] = 0
	}
	ann := map[string]any{kube.AnnotationTask: task, kube.AnnotationAttempt: attempt}
	if attempt == "" {
		ann = map[string]any{}
	}
	h.api.jobs[name] = map[string]any{
		"metadata": map[string]any{"name": name, "labels": map[string]any{"lifecycle": lifecycle, "session": "s1"}, "annotations": ann},
		"spec":     map[string]any{"activeDeadlineSeconds": int64(deadline.Seconds())},
		"status":   status,
	}
}

// R10 (ADR new-session-overran): a lead session's pod whose Job the
// cluster had not ended at its deadline (2026-12-16 21:47:51 for 12h; it
// ended it 2h05m late) has its attempt held, by a task.overdue renewed
// while the Job runs, so that the dispatcher does not tell it "ran too
// long" before the Job's own end. Not before the cluster has had its
// moment; not a Job that ended, a volume's job, a Job of no attempt, or
// one at twice its deadline, which is told.
func TestR10_ASessionsPodPastItsJobsDeadlineIsHeldNotOverrun(t *testing.T) {
	h := newHarness(t)
	var got []dispatch.Event
	fail := false
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		if fail {
			return errors.New("the log is away")
		}
		got = append(got, e)
		return nil
	}
	start := time.Date(2026, 12, 16, 21, 47, 51, 0, time.UTC)
	const task, attempt = "message/1216-2147-742c9928c582", "message/1216-2147-742c9928c582#1"
	h.sessionJob("message-1216-2147-742c9928c582-x3d7f0ac2-1", task, attempt, "session", start, 12*time.Hour, "")
	h.sessionJob("lifecycle-start-ended-1", "lifecycle-start/ended/1", "lifecycle-start/ended/1#1", "session", start, 12*time.Hour, "Failed")
	h.sessionJob("volume-copy-1", "", "", "volume-job", start, 12*time.Hour, "")
	h.sessionJob("by-hand-1", "", "", "session", start, 12*time.Hour, "")
	h.sessionJob("lifecycle-attach-long-1", "lifecycle-attach/long/1", "lifecycle-attach/long/1#1", "session", start.Add(-12*time.Hour), 12*time.Hour, "")
	pass := func(at time.Time) int {
		t.Helper()
		h.now = at
		n, err := h.runner.HoldOverdue(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := start.Add(12 * time.Hour)
	if n := pass(deadline.Add(time.Minute)); n != 0 || len(got) != 0 {
		t.Fatalf("a minute past its deadline: held %d (%v), want none: the cluster ends a Job in seconds", n, got)
	}
	if n := pass(deadline.Add(2 * time.Minute)); n != 1 || len(got) != 1 {
		t.Fatalf("two minutes past its deadline: held %d (%v), want the running Job's attempt alone", n, got)
	}
	e := got[0]
	var o dispatch.Overdue
	if err := json.Unmarshal(e.Data, &o); err != nil {
		t.Fatal(err)
	}
	if e.Type != dispatch.TypeOverdue || e.Subject != task || e.Source != Source || o.Attempt != attempt ||
		!o.Until.Equal(h.now.Add(overdueHold)) || !strings.Contains(o.Why, "message-1216-2147-742c9928c582-x3d7f0ac2-1") {
		t.Errorf("the hold: %+v %+v", e, o)
	}
	// Held: not again each pass, but before the hold runs out.
	if n := pass(deadline.Add(5 * time.Minute)); n != 0 {
		t.Errorf("held again three minutes into a hold of %s", overdueHold)
	}
	fail = true
	h.now = deadline.Add(12 * time.Minute)
	if _, err := h.runner.HoldOverdue(context.Background()); err == nil {
		t.Errorf("a hold the log did not take: no error")
	}
	fail = false
	if n := pass(deadline.Add(13 * time.Minute)); n != 1 || len(got) != 2 || got[1].ID == got[0].ID {
		t.Fatalf("with half the hold left: held %d (%v), want it renewed under an ID of its own", n, got)
	}
	// Two hours on, as on 2026-12-17, the Job runs still: held still.
	if n := pass(deadline.Add(2*time.Hour + 5*time.Minute)); n != 1 {
		t.Errorf("two hours past its deadline, still running: held %d", n)
	}
	// The cluster ends it: no hold, and its end is the one told (ADR 0146).
	h.sessionJob("message-1216-2147-742c9928c582-x3d7f0ac2-1", task, attempt, "session", start, 12*time.Hour, "Failed")
	if n := pass(deadline.Add(2*time.Hour + 20*time.Minute)); n != 0 {
		t.Errorf("held a Job that ended")
	}
	// A Job the cluster runs at twice its deadline is not held: its
	// attempt is overrun and told.
	h.sessionJob("message-1216-2147-742c9928c582-x3d7f0ac2-1", task, attempt, "session", start, 12*time.Hour, "")
	if n := pass(start.Add(24 * time.Hour)); n != 0 {
		t.Errorf("held a Job at twice its deadline")
	}
	for _, e := range got {
		if e.Subject != task {
			t.Errorf("held %s, whose Job ended, is no task's, a volume's, or at twice its deadline", e.Subject)
		}
	}
}
