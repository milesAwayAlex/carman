package runner

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// wake starts the Job of a message's wake of a session, as the dispatcher
// would, and gives what Start said.
func (h *harness) wake(session, msg string) error {
	env := map[string]string{EnvSession: session}
	Payload(env)
	payload, _ := json.Marshal(map[string]any{"env": env})
	w := dispatch.TaskSpec{ID: "message-run/" + msg, Class: "agent-builder", Payload: payload}
	return h.starter.Start(context.Background(), dispatch.Attempt{Task: w, Number: 1, Name: dispatch.AttemptName(w.ID, 1)})
}

// R6 (ADR new-follow-up): a session whose task finished gets no pod
// until a message asks it a follow-up; then the message's wake starts one,
// which is told how it was resumed, until a turn has been told. A failed
// turn of it is not one to try again; when its pod goes the follow-up
// ends, on the task's record, and the session gets no pod again.
func TestR6_AResumedSessionIsWokenAndToldHow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p1"}, sid, task.ID, records.Done, records.Result{First: "changed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if err := h.wake(sid, "m0"); err == nil {
		t.Fatal("a pod was started for a session whose task finished")
	}
	if _, ok, err := h.records.FollowUpFor(ctx, sid, message.Owner, true, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	if err := h.wake(sid, "m1"); err != nil {
		t.Fatalf("the resumed session's wake: %v", err)
	}
	h.pod("p2", sid)
	reply, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "2.1.332"})
	if err != nil {
		t.Fatal(err)
	}
	pr := reply.(PodReply)
	if pr.Ended != "" || pr.Resumed == nil || pr.Resumed.By != message.Owner || pr.Resumed.Was != records.Done || pr.Resumed.First != "changed" || pr.Resumed.From != records.TierHot {
		t.Fatalf("the pod's reply: %+v %+v", pr, pr.Resumed)
	}
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindTurn, Resume: true, Resumed: true}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Resumed != nil {
		t.Fatalf("still to be told after a turn was: %+v", s.Resumed)
	}
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "overloaded"}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, sid); !s.TurnFailed.IsZero() || s.FollowUp == nil || s.FollowUp.Failed != "overloaded" {
		t.Fatalf("a follow-up's failed turn: %+v %+v", s, s.FollowUp)
	}
	reply, err = h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	if err != nil {
		t.Fatal(err)
	}
	if r := reply.(map[string]string); r["ended"] == "" {
		t.Fatalf("the reply to its pod's end: %+v", r)
	}
	s, _, _ := h.records.Session(ctx, sid)
	tk, _, _ := h.records.Task(ctx, task.ID)
	if s.Ended.IsZero() || s.FollowUp != nil || tk.State != records.Done || len(tk.FollowUps) != 1 || tk.FollowUps[0].Outcome != records.FollowUpFailed {
		t.Fatalf("after the follow-up: %+v, task %+v", s, tk)
	}
	if err := h.wake(sid, "m2"); err == nil {
		t.Fatal("a pod was started for a session whose follow-up ended")
	}
}

// N5: the session that takes over a task whose latest session went cold
// while it was held gets no new, empty volume: its pod's start restores
// the copy of the session before.
func TestN5_ASuccessorFromAColdCopyMakesNoVolume(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "bounded", Agent: "builder", Budget: 100})
	if err != nil {
		t.Fatal(err)
	}
	task, _, _ = h.records.Task(ctx, task.ID)
	old := task.Sessions[0]
	if err := h.records.Observe(ctx, map[string]records.Seen{old: {Agent: "builder", Last: h.now, Prompt: 10, Weighted: 200}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.records.Handovers(ctx); err != nil {
		t.Fatal(err)
	}
	h.pod("p1", old)
	if _, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "p1"}, old, task.ID, "Done: most."); err != nil {
		t.Fatal(err)
	}
	if _, err := h.records.SessionEvent(ctx, old, "cold", nil, func(x *records.Session) error {
		x.Tier, x.Volume, x.Pod = records.TierCold, "", ""
		x.Cold = &records.Copy{Repository: "s3:x", Snapshot: "c01d", At: h.now}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	claims := len(h.api.claims)
	h.now = h.now.Add(time.Hour)
	task, err = h.records.Extend(ctx, message.Caller{Owner: true}, task.ID, 5000, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	next := task.Sessions[1]
	s, _, _ := h.records.Session(ctx, next)
	if s.Tier != records.TierCold || s.Volume != "" || s.Cold == nil || s.Cold.Session != old || len(h.api.claims) != claims {
		t.Fatalf("the next session: %+v, claims %d (were %d)", s, len(h.api.claims), claims)
	}
	var started bool
	for _, x := range h.submitted {
		started = started || x.ID == "lifecycle-start/"+next
	}
	if !started {
		t.Fatalf("its start was not submitted: %+v", h.submitted)
	}
	h.runner.Tiers = tiersFunc(func(ctx context.Context, id string) (string, error) {
		if id != next {
			t.Errorf("restored %s", id)
		}
		_, err := h.records.SessionEvent(ctx, id, "restored", nil, func(x *records.Session) error {
			x.Tier, x.Volume = records.TierHot, "session-"+id+"-1"
			return nil
		})
		return "session-" + id + "-1", err
	})
	env := map[string]string{EnvSession: next, EnvLifecycle: Start}
	payload, _ := json.Marshal(map[string]any{"env": env})
	st := dispatch.TaskSpec{ID: "lifecycle-start/" + next, Class: "agent-builder", Payload: payload}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: st, Number: 1, Name: dispatch.AttemptName(st.ID, 1)}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, next); s.Tier != records.TierPod || s.Volume != "session-"+next+"-1" {
		t.Fatalf("started on the restored volume: %+v", s)
	}
}
