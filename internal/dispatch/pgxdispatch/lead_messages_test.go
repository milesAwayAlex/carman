package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// sentMessage is a message as the log has it.
func sentMessage(t *testing.T, inst *Dispatcher, id string) message.Message {
	t.Helper()
	recs, err := inst.OfTypeAbout(context.Background(), message.TypeSent, id)
	if err != nil || len(recs) == 0 {
		t.Fatalf("message %s: %d records, %v", id, len(recs), err)
	}
	var m message.Message
	if err := json.Unmarshal(recs[0].Data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestR2ALifecycleSessionStartsNoTaskOfItsOwnAgent (ADR 0117): a session
// of an agent whose work is tasks does not write to its own agent by
// name, which would start a top-level task outside its task's tree; the
// refusal points to a child and to its own session. A timed message to
// its agent is refused when it is asked for. To its own session it writes.
func TestR2ALifecycleSessionStartsNoTaskOfItsOwnAgent(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	s.Lifecycle, s.OwnAgent = lc, records.OwnAgentWords
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-l", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Send(ctx, p, "sess-l", "agent/life", "more work", "")
	if err != nil || res.State != "refused" || !strings.Contains(res.Detail, "dispatcher task create") || !strings.Contains(res.Detail, "session/ID") {
		t.Fatalf("a session to its own agent: %+v %v", res, err)
	}
	if len(lc.made) != 0 {
		t.Errorf("a task was made of it: %v", lc.made)
	}
	if _, err := s.SendAt(ctx, p, "sess-l", "agent/life", "remind me", "90m", message.SendOptions{}); !errors.Is(err, message.ErrForbidden) || !strings.Contains(err.Error(), "session/ID") {
		t.Errorf("a timed message to its own agent, asked for: %v", err)
	}
	if res, err := s.SendAt(ctx, p, "sess-l", "session/sess-l", "remind me", "90m", message.SendOptions{}); err != nil || res.State != "timed" {
		t.Errorf("a timed message to its own session: %+v %v", res, err)
	}
	if res, err := s.Send(ctx, p, "sess-l", "session/sess-l", "a note to myself", ""); err != nil || res.State == "refused" {
		t.Errorf("a message to its own session: %+v %v", res, err)
	}
	// The owner writes to it by name as before.
	if res, err := s.Send(ctx, message.Caller{Owner: true}, "", "agent/life", "from the owner", ""); err != nil || res.State == "refused" || len(lc.made) != 1 {
		t.Errorf("the owner to the agent: %+v %v, made %v", res, err, lc.made)
	}
}

// TestR2AnotherAgentsMessageStartsATaskUnderItsGrant (ADR 0117): another
// agent's message to a lifecycle agent by name starts a task only within
// the sender's grant. The assistant's case: an agent its writtenBy names
// but with no addsItems is refused when it sends, saying why. One with a
// grant starts a task, and past its count at the routing the message is
// refused then, and its sender told. A brief the improvement loop vouches
// for starts one under no grant; the owner is not asked.
func TestR2AnotherAgentsMessageStartsATaskUnderItsGrant(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	s.Lifecycle = lc
	s.Writers = map[string][]string{"life": {"desk", "trial"}}
	var asked []string
	s.MayStart = func(_ context.Context, agent string) error {
		asked = append(asked, agent)
		if agent == "desk" {
			return nil
		}
		return fmt.Errorf("%w: agent/%s has no grant to add work (addsItems on its entry)", message.ErrForbidden, agent)
	}
	d, a := pod("desk", "pod-d"), pod("trial", "pod-a")
	start(t, s, cl, d, "sess-d", "front", message.Idle)
	start(t, s, cl, a, "sess-a", "alpha", message.Idle)

	res, err := s.Send(ctx, a, "sess-a", "life", "do this for me", "")
	if err != nil || res.State != "refused" || !strings.Contains(res.Detail, "addsItems") {
		t.Fatalf("an agent with no grant: %+v %v", res, err)
	}
	if recs, _ := inst.OfTypeAbout(ctx, message.TypeRefused, res.ID); len(recs) != 1 {
		t.Errorf("its refusal is not recorded")
	}
	res, err = s.Send(ctx, d, "sess-d", "life", "lead this", "")
	if err != nil || res.State == "refused" || len(lc.made) != 1 || lc.made[0] != res.ID {
		t.Fatalf("an agent with a grant: %+v %v, made %v", res, err, lc.made)
	}
	if m := sentMessage(t, inst, res.ID); !message.StartsUnderGrant(m) || m.Agent != "desk" || m.From != "session/sess-d" {
		t.Errorf("the desk's message is not one that starts under its grant: %+v", m)
	}
	// The owner is not asked of a grant.
	n := len(asked)
	if res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "the owner's", ""); err != nil || res.State == "refused" || len(asked) != n {
		t.Errorf("the owner: %+v %v, grants asked %v", res, err, asked[n:])
	}
	// The improvement loop's vouched brief: under no grant.
	res, err = s.SendVouched(ctx, a, "sess-a", "agent/life", "a brief the owner agreed to")
	if err != nil || res.State == "refused" {
		t.Fatalf("a vouched brief: %+v %v", res, err)
	}
	if m := sentMessage(t, inst, res.ID); !m.Vouched || message.StartsUnderGrant(m) {
		t.Errorf("the vouched brief: %+v", m)
	}
	// Past the grant when it is routed: refused then, the sender told.
	lc.forbid = "agent/desk has made 2 top-level tasks in the last 24 hours, as many as the installation lets it (addsItems: 2)"
	res, err = s.Send(ctx, d, "sess-d", "life", "and this", "")
	if err != nil || res.State != "refused" || !strings.Contains(res.Detail, "addsItems: 2") {
		t.Fatalf("past the grant at the routing: %+v %v", res, err)
	}
	st, err := s.Status(ctx, message.Caller{Owner: true}, res.ID)
	if err != nil || st.State != "refused" {
		t.Errorf("its status: %s %v", st.State, err)
	}
	unread, err := inst.Unread(ctx, []string{"session/sess-d"}, "dispatcher", 10)
	if err != nil {
		t.Fatal(err)
	}
	toldOf := false
	for _, r := range unread {
		var m message.Message
		if json.Unmarshal(r.Data, &m) == nil && strings.Contains(m.Body, res.ID) && strings.Contains(m.Body, "refused as it was routed") {
			toldOf = true
		}
	}
	if !toldOf {
		t.Errorf("the sender was not told its message was refused at the routing: %d unread", len(unread))
	}
}

// TestR10AMessageThatNeverWaits (ADR 0117): the dispatcher's message that
// a task ended, to the session that made it, is delivered to a session
// that runs, and to one that does not, recorded as not told; nothing
// opens a standing session for it, nor tells its pod it is unheard.
func TestR10AMessageThatNeverWaits(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	now := time.Now()
	s.Now = func() time.Time { return now }
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "sess-d", "front", message.Idle)
	gone := pod("desk", "pod-d2")
	start(t, s, cl, gone, "sess-e", "back", message.Idle)
	cl.set(gone.Pod, false)
	later := pod("desk", "pod-d3")
	start(t, s, cl, later, "sess-f", "third", message.Idle)

	if err := s.FromDispatcherIfRunning(ctx, "session/sess-e", "Task t1 ended."); err != nil {
		t.Fatal(err)
	}
	if err := s.FromDispatcherIfRunning(ctx, "session/sess-d", "Task t2 ended."); err != nil {
		t.Fatal(err)
	}
	// Routed while it ran, then its harness went.
	if err := s.FromDispatcherIfRunning(ctx, "session/sess-f", "Task t3 ended."); err != nil {
		t.Fatal(err)
	}
	cl.set(later.Pod, false)
	if err := s.FromDispatcherIfRunning(ctx, "agent/desk", "x"); !errors.Is(err, message.ErrInvalid) {
		t.Errorf("one that never waits, to an agent by name: %v", err)
	}
	now = now.Add(time.Minute)
	at, err := s.Attending(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(at.Waiting) != 0 || len(at.Unheard) != 0 {
		t.Errorf("the pod is told to attend to messages that never wait: waiting %+v, unheard %+v", at.Waiting, at.Unheard)
	}
	// An ordinary message for the session that went is waited for.
	if _, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-f", "are you there?", ""); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.Attending(ctx, d); len(at.Waiting) != 1 || at.Waiting[0].Name != "third" || len(at.Waiting[0].Messages) != 1 {
		t.Errorf("an ordinary message is not waited for: %+v", at.Waiting)
	}
	// The one not running is on record as not told.
	recs, _ := s.Store.Unmarked(ctx, []string{"session/sess-e"}, "delivered", 10)
	if len(recs) != 0 {
		t.Errorf("the message for the session not running waits: %d", len(recs))
	}
}
