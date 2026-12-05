package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// fakeLifecycle stands for the session runner, for messaging.
type fakeLifecycle struct {
	mu      sync.Mutex
	made    []string // messages a task was made of
	ended   map[string]bool
	next    map[string]string // a session that handed its task over, and who took it
	timeout time.Duration
	pods    map[string]string // a session's pod, and the session it was made for
	full    bool              // the agent has no room: a task waits to start
}

func (f *fakeLifecycle) Runs(agent string) bool        { return agent == "life" }
func (f *fakeLifecycle) Timeout() time.Duration        { return f.timeout }
func (f *fakeLifecycle) Payload(env map[string]string) { env["TASK_LIFECYCLE"] = "wake" }
func (f *fakeLifecycle) FromMessage(_ context.Context, m message.Message, agent string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made = append(f.made, m.ID)
	if f.full {
		return "", "t1", nil
	}
	return "sess-new", "t1", nil
}
func (f *fakeLifecycle) Successor(_ context.Context, session string) (string, bool, error) {
	next, ok := f.next[session]
	return next, ok, nil
}

func (f *fakeLifecycle) Claim(_ context.Context, c message.Caller, session string) error {
	if want, ok := f.pods[c.Pod]; ok && want != session {
		return fmt.Errorf("%w: pod %s was made for session %s", message.ErrForbidden, c.Pod, want)
	}
	return nil
}
func (f *fakeLifecycle) Wakeable(_ context.Context, session string) error {
	if f.ended[session] {
		return errors.New("it ended with its task")
	}
	return nil
}

// M-lifecycle: a message to an agent whose sessions live apart from pods
// becomes a task (once); a message to one of its sessions that has no pod
// wakes it in a new one, for as long as a pod may run; one that ended is
// not woken.
func TestR2LifecycleMessages(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: 12 * time.Hour}
	s.Lifecycle = lc

	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Fix the thing\nin detail", "")
	if err != nil {
		t.Fatal(err)
	}
	// Routed again (a router's second look), nothing more is made.
	if _, err := s.Route(ctx, message.Message{ID: res.ID, From: message.Owner, To: "agent/life", Body: "Fix the thing\nin detail"}); err != nil {
		t.Fatal(err)
	}
	if len(lc.made) != 1 || lc.made[0] != res.ID {
		t.Errorf("tasks made of %v; want one, of %s", lc.made, res.ID)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("a message run was submitted beside the task: %v", err)
	}

	// A session of the agent, whose pod has gone.
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "and then this", "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := inst.Explain(ctx, message.TaskPrefix+res.ID)
	if err != nil {
		t.Fatalf("no wake for a session with no pod: %v (%+v)", err, res)
	}
	var payload struct{ Env map[string]string }
	json.Unmarshal(st.Spec.Payload, &payload)
	if payload.Env["TASK_LIFECYCLE"] != "wake" || payload.Env["TASK_SESSION"] != "sess-1" || st.Spec.AttemptTimeout != 12*time.Hour || st.Spec.Class != "agent-life" {
		t.Errorf("the wake: %+v, env %v", st.Spec, payload.Env)
	}

	// One that ended with its task is not woken, and the sender is told.
	if err := s.Present(ctx, p, message.Presence{Session: "sess-2", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	lc.ended["sess-2"] = true
	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-2", "still there?", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("an ended session was woken: %v", err)
	}
	if !strings.Contains(res.Detail, "ended with its task") {
		t.Errorf("the sender was told %q", res.Detail)
	}
}

// A message for a session that handed its task over goes to the session
// that took it, once, quoted by the dispatcher, whether or not the old
// session's pod is still there.
func TestR6LifecycleMessagesFollowAHandOver(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{"sess-old": true}, next: map[string]string{"sess-old": "sess-next"}, timeout: 12 * time.Hour}
	s.Lifecycle = lc
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	for _, id := range []string{"sess-old", "sess-next"} {
		if err := s.Present(ctx, p, message.Presence{Session: id, Kind: "headless", State: message.Idle}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-old", "the timer you asked for", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, "sent on to session sess-nex") {
		t.Errorf("the sender was told %q", res.Detail)
	}
	if _, err := s.Route(ctx, message.Message{ID: res.ID, From: message.Owner, To: "session/sess-old", Body: "the timer you asked for"}); err != nil {
		t.Fatal(err)
	}
	recs, err := inst.EventsOf(ctx, 0, message.TypeSent, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var quoted []string
	for _, r := range recs {
		var m message.Message
		json.Unmarshal(r.Data, &m)
		if m.To == "session/sess-next" {
			quoted = append(quoted, m.Body)
		}
	}
	if len(quoted) != 1 || !strings.Contains(quoted[0], "the timer you asked for") || !strings.Contains(quoted[0], "dispatcher send owner") {
		t.Errorf("messages to the next session: %q", quoted)
	}
}

// S5 of the lifecycle's review: a pod of an agent under the lifecycle
// acts, in messaging, as the session it was made for and no other, even
// one of its agent's whose pod has gone.
func TestS5ALifecyclePodActsAsItsOwnSessionOnly(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life"}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, pods: map[string]string{"life-a": "sess-a", "life-b": "sess-b"}}
	s.Lifecycle = lc
	pa, pb := pod("life", "life-a"), pod("life", "life-b")
	cl.set(pa.Pod, true)
	if err := s.Present(ctx, pa, message.Presence{Session: "sess-a", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(pa.Pod, false)
	cl.set(pb.Pod, true)
	if err := s.Present(ctx, pb, message.Presence{Session: "sess-a", Kind: "headless", State: message.Busy}); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("a sibling's pod saying it is the session: %v; want forbidden", err)
	}
	if _, err := s.Send(ctx, pb, "sess-a", "owner", "from your sibling", ""); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("a sibling's pod sending as the session: %v; want forbidden", err)
	}
	if _, err := s.Send(ctx, pb, "sess-b", "owner", "from its own pod", ""); err != nil {
		t.Errorf("a session's pod sending as it: %v", err)
	}
}

// S4, as decided after the review: a message to an agent at its limit of
// sessions with a pod is made a task that waits for room, not refused;
// its sender is told so.
func TestR2ALifecycleMessageWaitsForRoom(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life"}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, full: true}
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Fix the thing", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, "waits for room") {
		t.Fatalf("the sender was told %s: %q", res.State, res.Detail)
	}
}
