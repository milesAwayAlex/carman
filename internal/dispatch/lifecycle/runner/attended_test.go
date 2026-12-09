package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// conversation opens an owner's conversation with builder, and gives its
// session once its first pod, woken for him, has come.
func (h *reviving) conversation(t *testing.T, name string) (records.Task, string) {
	t.Helper()
	h.records.Attended = map[string][]string{"builder": nil}
	tk, ss, err := h.records.Open(context.Background(), message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	pod := "p-" + name
	h.pod(pod, ss.ID)
	h.report(t, pod, Report{Session: ss.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332"})
	return tk, ss.ID
}

func (h *reviving) session(t *testing.T, id string) records.Session {
	t.Helper()
	ss, ok, err := h.records.Session(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("session %s: %v %v", id, ok, err)
	}
	return ss
}

// R10 (ADR 0118, review S3): an owner's conversation left open and quiet
// is not woken to be asked to finish, nor is the owner told it is stuck:
// he comes and goes, and closes it himself.
func TestR10_AQuietConversationIsNotNudged(t *testing.T) {
	h := newReviving(t)
	_, sid := h.conversation(t, "plan")
	pod := "p-plan"
	h.report(t, pod, Report{Session: sid, Kind: KindAttached, Reason: "carman go"})
	h.report(t, pod, Report{Session: sid, Kind: KindTurn})
	h.report(t, pod, Report{Session: sid, Kind: KindIdle})
	h.report(t, pod, Report{Session: sid, Kind: KindLeft})
	h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	for range 4 {
		h.revive(t, NudgeAfter+time.Minute)
	}
	if len(h.told) != 0 || len(h.escalated) != 0 {
		t.Errorf("told %v, escalated %v", h.told, h.escalated)
	}
}

// R7 (ADR 0118): every pod of an owner's conversation is in the attended
// pool, with its grace and its pod's deadline; a task that is no
// conversation stays in the sessions' pool.
func TestR7_AConversationsPodsAreInTheAttendedPool(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	h.runner.AttendedGrace, h.runner.AttendedPodDeadline = 10*time.Minute, 24*time.Hour
	h.records.Attended = map[string][]string{"builder": nil}
	_, ss, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	wake := h.submitted[len(h.submitted)-1]
	if wake.Pool != PoolAttended || wake.AttemptTimeout < 24*time.Hour {
		t.Fatalf("its wake: pool %q, timeout %v", wake.Pool, wake.AttemptTimeout)
	}
	a := dispatch.Attempt{Task: wake, Number: 1, Name: dispatch.AttemptName(wake.ID, 1)}
	if err := h.starter.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	job := h.api.jobs[kube.JobName(wake.ID, 1)]
	c := asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any)
	if kube.Dig(job, "spec", "activeDeadlineSeconds") != float64(24*3600) || env(c)["SESSION_GRACE"] != "10m0s" {
		t.Errorf("its job: deadline %v, grace %q", kube.Dig(job, "spec", "activeDeadlineSeconds"), env(c)["SESSION_GRACE"])
	}
	if place, timeout := h.runner.PoolOf(h.session(t, ss.ID).Profile), h.runner.TimeoutOf(h.session(t, ss.ID).Profile); place != PoolAttended || timeout < 24*time.Hour {
		t.Errorf("a headless wake's place: %q, %v", place, timeout)
	}
	plain := h.task("plain")
	start := h.submitted[len(h.submitted)-1]
	if start.ID != "lifecycle-start/"+plain.Sessions[0] || start.Pool != Pool {
		t.Errorf("a task that is no conversation: %+v", start)
	}
}

// R7 (ADR 0118): his leaving starts the away count, his attach ends it,
// and the messages that waited for him are routed again then, after the
// count is reset.
func TestR7_HisAttachResetsTheAwayCountThenRoutesWhatWaited(t *testing.T) {
	h := newReviving(t)
	_, sid := h.conversation(t, "plan")
	pod := "p-plan"
	var back []string
	h.runner.Back = func(_ context.Context, id string) error {
		if ss := h.session(t, id); ss.Away != nil {
			t.Errorf("routed again before the count was reset: %+v", ss.Away)
		}
		back = append(back, id)
		return nil
	}
	h.report(t, pod, Report{Session: sid, Kind: KindAttached, Reason: "carman go"})
	if len(back) != 1 || back[0] != sid {
		t.Fatalf("routed again at his attach: %v", back)
	}
	h.now = h.now.Add(time.Minute)
	h.report(t, pod, Report{Session: sid, Kind: KindLeft})
	if ss := h.session(t, sid); ss.Away == nil || !ss.Away.Since.Equal(h.now) || ss.Attached != nil {
		t.Fatalf("his leaving: away %+v, attached %+v", ss.Away, ss.Attached)
	}
	// A spent conversation is not woken again for a failed turn.
	if _, err := h.records.SessionEvent(context.Background(), sid, "x", nil, func(x *records.Session) error {
		x.Away.Spent, x.TurnFailed, x.TurnError = h.now, h.now, "overloaded"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	h.revive(t, time.Hour)
	if len(h.told) != 0 {
		t.Errorf("a spent conversation was woken: %v", h.told)
	}
	h.report(t, pod, Report{Session: sid, Kind: KindAttached, Reason: "carman go"})
	if ss := h.session(t, sid); ss.Away != nil || ss.Spent() || len(back) != 2 {
		t.Errorf("back: away %+v, routed %v", ss.Away, back)
	}
}

// R7 (ADR 0118): his wake that finds the attended pool full suspends the
// pod woken longest ago that nobody is attached to, in no turn and with no
// command running; one at a time; and when every pod there is his or
// busy, it waits and says which.
func TestR7_AnAttachToAFullPoolSuspendsTheOldestIdlePod(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	h.runner.AttendedRunning = 2
	_, older := h.conversation(t, "older")
	h.report(t, "p-older", Report{Session: older, Kind: KindIdle})
	h.now = h.now.Add(time.Minute)
	_, newer := h.conversation(t, "newer")
	h.report(t, "p-newer", Report{Session: newer, Kind: KindIdle})
	h.now = h.now.Add(time.Minute)
	h.records.Attended = map[string][]string{"builder": nil}
	_, third, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "third"})
	if err != nil {
		t.Fatal(err)
	}
	wake := h.submitted[len(h.submitted)-1].ID
	h.runner.Explain = func(_ context.Context, id string) (dispatch.TaskStatus, error) {
		if id == wake {
			return dispatch.TaskStatus{State: dispatch.Pending, Reason: dispatch.Reason{Kind: dispatch.ReasonLimit}}, nil
		}
		return dispatch.TaskStatus{}, dispatch.ErrNotFound
	}
	st, err := h.runner.Attach(ctx, third.ID, "owner")
	if err != nil || st.Wake != wake || !strings.Contains(st.Doing, "builder/older, idle, is being ended") {
		t.Fatalf("the attach: %+v, %v", st, err)
	}
	if _, ok := h.api.pods["p-older"]; ok {
		t.Errorf("the oldest idle pod was not ended")
	}
	if _, ok := h.api.pods["p-newer"]; !ok {
		t.Errorf("the newer pod was ended")
	}
	// Asked again while that pod is still on record: no second one.
	st, err = h.runner.Attach(ctx, third.ID, "owner")
	if err != nil || !strings.Contains(st.Doing, "builder/older is being ended for it") {
		t.Errorf("asked again: %+v, %v", st, err)
	}
	if _, ok := h.api.pods["p-newer"]; !ok {
		t.Errorf("a second pod was ended")
	}
	// Every other pod his or busy: it waits, naming them.
	h.pod("p-older", older) // its supervisor says so as the pod ends
	h.report(t, "p-older", Report{Session: older, Kind: KindHot, Reason: "ended"})
	h.report(t, "p-newer", Report{Session: newer, Kind: KindAttached, Reason: "carman go"})
	st, err = h.runner.Attach(ctx, third.ID, "owner")
	if err != nil || !strings.Contains(st.Doing, "every pod there is attached, in a turn or running a command: builder/newer") {
		t.Errorf("with none to suspend: %+v, %v", st, err)
	}
}
