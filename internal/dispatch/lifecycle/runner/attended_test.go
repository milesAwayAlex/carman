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
	h.runner.AttendedGrace, h.runner.AttendedPodDeadline, h.runner.AttendedPool = 10*time.Minute, 24*time.Hour, true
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
	// With no attended pool (its agent no longer attended), the sessions'
	// pool, not none (review C5).
	h.runner.AttendedPool = false
	if place := h.runner.PoolOf(h.session(t, ss.ID).Profile); place != Pool {
		t.Errorf("with no attended pool: %q", place)
	}
}

func (h *reviving) full(t *testing.T) (older, newer string, third records.Session) {
	t.Helper()
	ctx := context.Background()
	h.runner.AttendedRunning, h.runner.AttendedPool = 2, true
	_, older = h.conversation(t, "older")
	h.report(t, "p-older", Report{Session: older, Kind: KindIdle})
	h.now = h.now.Add(time.Minute)
	_, newer = h.conversation(t, "newer")
	h.report(t, "p-newer", Report{Session: newer, Kind: KindIdle})
	h.now = h.now.Add(time.Minute)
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
	return older, newer, third
}

func (h *reviving) attachDoing(t *testing.T, id string) string {
	t.Helper()
	st, err := h.runner.Attach(context.Background(), id, "owner")
	if err != nil || st.Wake == "" {
		t.Fatalf("the attach: %+v, %v", st, err)
	}
	return st.Doing
}

// R7 (ADR 0118, review M2, S1): his wake that finds the attended pool
// full asks the pod woken longest ago that nobody is attached to, in no
// turn and with no command running, to end; its supervisor decides. One
// per wake, recorded on it: asked again, nothing more is asked, nor once
// that pod has ended; another only when the one asked did not end.
func TestR7_AnAttachToAFullPoolAsksTheOldestIdlePodToEnd(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	older, newer, third := h.full(t)
	if d := h.attachDoing(t, third.ID); !strings.Contains(d, "builder/older, idle, is asked to end") {
		t.Fatalf("the attach: %q", d)
	}
	if y := h.session(t, older).Yield; y == nil || y.For != third.ID {
		t.Fatalf("older asked: %+v", y)
	}
	if w := h.session(t, third.ID).Wakes; len(w) != 1 || w[0].Room != older {
		t.Fatalf("the wake: %+v", w)
	}
	if why, _ := h.records.Yielding(ctx, older); !strings.Contains(why, third.ID) {
		t.Errorf("what older's pod is told: %q", why)
	}
	if _, ok := h.api.pods["p-older"]; !ok {
		t.Error("the pod was deleted from outside, not ended by its supervisor")
	}
	// Asked again: the same one, no other.
	if d := h.attachDoing(t, third.ID); !strings.Contains(d, "builder/older, idle, is asked to end") || h.session(t, newer).Yield != nil {
		t.Errorf("asked again: %q, newer %+v", d, h.session(t, newer).Yield)
	}
	// Older's pod ends; its Job holds the place a moment more: nothing
	// more is asked (the review's probe).
	h.report(t, "p-older", Report{Session: older, Kind: KindHot, Reason: "suspended"})
	if d := h.attachDoing(t, third.ID); !strings.Contains(d, "builder/older ended for it") || h.session(t, newer).Yield != nil {
		t.Errorf("once it ended: %q, newer %+v", d, h.session(t, newer).Yield)
	}
	if h.session(t, older).Yield != nil {
		t.Error("the ask outlived the pod")
	}
}

// R7 (ADR 0118, review N2): an ask to end holds only while his wake
// waits: not once it has its pod another way, nor once he has stopped
// asking for longer than records.YieldFor.
func TestR7_AnAskToEndOutlivesNotHisWait(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	older, _, third := h.full(t)
	h.attachDoing(t, third.ID)
	if why, _ := h.records.Yielding(ctx, older); why == "" {
		t.Fatal("not asked while he waits")
	}
	h.now = h.now.Add(records.YieldFor + time.Minute)
	if why, _ := h.records.Yielding(ctx, older); why != "" {
		t.Errorf("asked after he stopped waiting: %q", why)
	}
	h.attachDoing(t, third.ID) // he asks again: the ask is kept fresh
	if why, _ := h.records.Yielding(ctx, older); why == "" {
		t.Error("not asked again while he waits again")
	}
	// His pod came another way: the ask is void.
	h.pod("p-third", third.ID)
	h.report(t, "p-third", Report{Session: third.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332"})
	if why, _ := h.records.Yielding(ctx, older); why != "" {
		t.Errorf("asked once his pod came: %q", why)
	}
}

// R7 (ADR 0118, review S1): a pod asked to end that is given a turn first
// is not ended; the next is asked.
func TestR7_APodGivenATurnWhenAskedIsPassedOver(t *testing.T) {
	h := newReviving(t)
	older, newer, third := h.full(t)
	h.attachDoing(t, third.ID)
	h.report(t, "p-older", Report{Session: older, Kind: KindTurn})
	if d := h.attachDoing(t, third.ID); !strings.Contains(d, "builder/newer, idle, is asked to end") {
		t.Fatalf("after older took a turn: %q", d)
	}
	if h.session(t, older).Yield != nil || h.session(t, newer).Yield == nil {
		t.Errorf("asks: older %+v, newer %+v", h.session(t, older).Yield, h.session(t, newer).Yield)
	}
}

// R7 (ADR 0118, review C6): a pod he is at, one in a turn and one running
// a command are not asked; the wake waits, naming them.
func TestR7_AFullPoolOfBusyPodsWaits(t *testing.T) {
	h := newReviving(t)
	older, newer, third := h.full(t)
	h.report(t, "p-older", Report{Session: older, Kind: KindTurn})
	h.report(t, "p-newer", Report{Session: newer, Kind: KindRegistered, Command: &Command{ID: "c1", Cmd: "make", Started: h.now}})
	if d := h.attachDoing(t, third.ID); !strings.Contains(d, "every pod there is attached, in a turn or running a command: builder/newer, builder/older") {
		t.Errorf("with none to ask: %q", d)
	}
	if h.session(t, older).Yield != nil || h.session(t, newer).Yield != nil {
		t.Error("a busy pod was asked")
	}
}
