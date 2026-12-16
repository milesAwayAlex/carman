package pgxdispatch

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/message"
)

// waitedFor says whether a message has waited for that key.
func waitedFor(t *testing.T, inst *Dispatcher, msg, key string) bool {
	t.Helper()
	recs, err := inst.OfTypeAbout(context.Background(), message.TypeWaiting, msg)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if strings.HasSuffix(r.ID, "/"+key) {
			return true
		}
	}
	return false
}

// R2: a message held for a session whose pod ends is routed at that end.
// Where that routing fails (the runner not ready, the database or the
// cluster not answering), the session is on record as ended all the
// same, and the sweep routes what waits for it again, for a bounded
// time; past it, the message is put on record as not routed, which its
// sender is told of after the wait (ADR 0075) and which the runner
// takes as a lost wake, waking the session again (review M1). Before,
// nothing routed it again: the sweep passes by a session that has ended.
func TestR2ASessionsEndWhoseRoutingFailedIsRoutedAgain(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	now := time.Now()
	s.Now = func() time.Time { return now }
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	s.Lifecycle = lc
	router := &message.Router{Service: s, Logger: slog.Default()}

	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	wake := message.TaskPrefix + res.ID
	// The pod says the session has ended; the routing of what waits
	// fails once.
	lc.notYet = 1
	_ = s.Present(ctx, p, message.Presence{Session: "sess-1", State: message.Ended})
	cl.set(p.Pod, false)
	if _, err := inst.Explain(ctx, wake); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("the routing that failed woke the session: %v", err)
	}
	if err := router.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, wake); err != nil {
		t.Fatalf("the message was not routed again once the routing worked: %v", err)
	}
	if x, _, err := inst.GetSession(ctx, "sess-1"); err != nil || !x.Reroute.IsZero() {
		t.Fatalf("routed, the session is still to be routed again: %+v %v", x.Reroute, err)
	}

	// Routing that goes on failing is given up after RerouteFor, on
	// record; the runner then takes the message as a lost wake.
	q := pod("life", "life-pod-2")
	cl.set(q.Pod, true)
	if err := s.Present(ctx, q, message.Presence{Session: "sess-2", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	held, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-2", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	lc.notYet = 1000
	_ = s.Present(ctx, q, message.Presence{Session: "sess-2", State: message.Ended})
	cl.set(q.Pod, false)
	if err := router.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if waitedFor(t, inst, held.ID, "routing") {
		t.Fatal("given up at once")
	}
	now = now.Add(message.RerouteFor + time.Second)
	if err := router.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if !waitedFor(t, inst, held.ID, "routing") {
		t.Fatal("routing that goes on failing was not given up on record")
	}
	if x, _, err := inst.GetSession(ctx, "sess-2"); err != nil || !x.Reroute.IsZero() {
		t.Fatalf("given up, the session is still to be routed again: %+v %v", x.Reroute, err)
	}
	if w, err := s.Waits(ctx, "sess-2"); err != nil || len(w.Lost) != 1 || w.Lost[0] != held.ID {
		t.Fatalf("a message not routed is not a lost wake for the runner: %+v %v", w, err)
	}
}

// R2: a message held at the end of a pod woken for an earlier message is
// given a wake of its own. The pod's wake is still on record as running
// while its pod ends (the Job's end comes after the session's), and the
// message used to wait for it: a wake that would hand it nothing, left to
// the runner's lost wake a minute later, and to nothing for a task that
// is escalated or finished.
func TestR2AMessageHeldAtAWakesEndGetsAWakeOfItsOwn(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	s.JobName = kube.JobName
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	old := pod("life", "life-pod-1")
	cl.set(old.Pod, true)
	if err := s.Present(ctx, old, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, old, message.Presence{Session: "sess-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	cl.set(old.Pod, false)

	first, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "a timer", "")
	if err != nil {
		t.Fatal(err)
	}
	wake := message.TaskPrefix + first.ID
	eventually(t, "the wake runs", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Running
	})
	// The wake's pod takes its message, and says, at the end of its
	// grace, that the session has ended, while the Job still runs.
	w := pod("life", kube.JobName(wake, 1)+"-abcde")
	cl.set(w.Pod, true)
	if err := s.Present(ctx, w, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(ctx, w, "sess-1", "start", []string{first.ID}, 0); err != nil {
		t.Fatal(err)
	}
	held, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, w, message.Presence{Session: "sess-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+held.ID); err != nil {
		t.Fatalf("the message held at the pod's end has no wake of its own (it waits for the ending pod's: %v): %v",
			waitedFor(t, inst, held.ID, wake), err)
	}
	// One that comes after waits for that new wake, not for the old.
	late, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "and another", "")
	if err != nil {
		t.Fatal(err)
	}
	if !waitedFor(t, inst, late.ID, message.TaskPrefix+held.ID) {
		t.Fatalf("a later message did not wait for the new wake: %+v", late)
	}
}

// R2: a wake on its way is still the one a message waits for. The
// session's last pod is not the wake's (it ended before the wake began),
// so a message routed while the wake runs waits for it and makes no
// second wake.
func TestR2AWakeOnItsWayIsNotTakenForAnEndingOne(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	s.JobName = kube.JobName
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	old := pod("life", "life-pod-1")
	cl.set(old.Pod, true)
	if err := s.Present(ctx, old, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, old, message.Presence{Session: "sess-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	cl.set(old.Pod, false)
	first, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "a timer", "")
	if err != nil {
		t.Fatal(err)
	}
	wake := message.TaskPrefix + first.ID
	eventually(t, "the wake runs", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Running
	})
	second, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+second.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("a second wake was made while one was on its way: %v", err)
	}
	if !waitedFor(t, inst, second.ID, wake) {
		t.Fatalf("the message did not wait for the wake on its way: %+v", second)
	}
}
