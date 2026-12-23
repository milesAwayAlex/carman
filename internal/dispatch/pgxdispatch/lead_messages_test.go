package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/budget"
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
// opens a standing session for it, and its pod is told of it apart from
// the messages that wait (for a session that never has a listener, ADR
// 0148: the watcher types a line for it only there).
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
	if len(at.Waiting) != 0 || len(at.Unheard) != 0 || len(at.IfRunning) != 1 || at.IfRunning[0].Session != "sess-d" ||
		len(at.IfRunning[0].Messages) != 1 || len(at.IfRunning[0].From) != 1 || at.IfRunning[0].From[0] != "the dispatcher" {
		t.Errorf("the pod is told to attend to messages that never wait, or not told of them apart: waiting %+v, unheard %+v, apart %+v", at.Waiting, at.Unheard, at.IfRunning)
	}
	// A watcher from before they were told apart (the image a pod started
	// on, against this dispatcher) reads the answer as it did: no session
	// is unheard for a message that never waits, so it types nothing into
	// a window whose listener takes it.
	wire, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Unheard []struct {
			Session  string   `json:"session"`
			Name     string   `json:"name,omitempty"`
			Messages []string `json:"messages"`
		} `json:"unheard"`
	}
	if err := json.Unmarshal(wire, &old); err != nil || len(old.Unheard) != 0 {
		t.Errorf("an older watcher is told a session is unheard for a message that never waits: %s (%v)", wire, err)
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

// TestR7AMessagesTaskCountsWithTaskCreateOnPostgres (ADR 0117): on
// Postgres, a message's task made for agent/desk and the desk's own top-
// level task count in one day of its grant, a task made of a message
// routed again is not counted twice, and past the count both are refused.
func TestR7AMessagesTaskCountsWithTaskCreateOnPostgres(t *testing.T) {
	s, _ := lifecycle(t)
	ctx := context.Background()
	s.Creators = map[string]budget.Grant{"desk": {Items: 2, Budget: 8_000_000}}
	s.Writers = map[string][]string{"lead": {"desk"}}
	desk := message.Caller{Agent: "desk", Pod: "agent-desk-0"}
	own, err := s.Create(ctx, desk, records.NewTask{Title: "by task create", Done: "d", Agent: "lead", Session: "sess-d"})
	if err != nil {
		t.Fatal(err)
	}
	msg := records.NewTask{ID: "message/m1", Title: "lead this", Agent: "lead", Message: "m1"}
	tk, err := s.CreateFor(ctx, "desk", "sess-d", msg)
	if err != nil || tk.Creator != "agent/desk" || tk.Budget != 8_000_000 {
		t.Fatalf("the message's task: %+v %v", tk, err)
	}
	if again, err := s.CreateFor(ctx, "desk", "sess-d", msg); err != nil || again.ID != tk.ID {
		t.Fatalf("routed again: %+v %v", again, err)
	}
	if err := s.MayStart(ctx, "desk"); !errors.Is(err, records.ErrForbidden) || !strings.Contains(err.Error(), "made 2 top-level tasks") {
		t.Errorf("at its count (%s and %s): %v", own.ID, tk.ID, err)
	}
	if _, err := s.CreateFor(ctx, "desk", "sess-d", records.NewTask{ID: "message/m2", Title: "more", Agent: "lead", Message: "m2"}); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a message past the count: %v", err)
	}
	if _, err := s.Create(ctx, desk, records.NewTask{Title: "more", Done: "d", Agent: "lead", Session: "sess-d"}); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("task create past the count: %v", err)
	}
}

// TestR2ARefusalAtTheRoutingIsToldWhereItCostsNoRun (ADR 0117): a
// message refused as it is routed is told to an interactive sender, and to
// a headless one only if it runs: a run that ended is not started again to
// hear it, nor anything for a sender with no session. A timed message is
// checked again when it is sent; an answer to an agent by name starts a
// task as any message to it does.
func TestR2ARefusalAtTheRoutingIsToldWhereItCostsNoRun(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	s.Lifecycle = lc
	s.Writers = map[string][]string{"life": {"desk", "trial"}, "trial": {"life"}}
	grant := map[string]bool{"desk": true, "trial": true}
	s.MayStart = func(_ context.Context, agent string) error {
		if grant[agent] {
			return nil
		}
		return fmt.Errorf("%w: agent/%s has no grant (addsItems)", message.ErrForbidden, agent)
	}
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "sess-d", "front", message.Idle)
	h := pod("trial", "pod-h")
	cl.set(h.Pod, true)
	if err := s.Present(ctx, h, message.Presence{Session: "sess-h", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	// Sent within the grant as read at the send, routed after its run has
	// ended, past the grant then.
	lc.notYet = 1
	res, err := s.Send(ctx, h, "sess-h", "life", "two in one run", "")
	if err != nil || res.State != "waiting" {
		t.Fatalf("the headless sender's message: %+v %v", res, err)
	}
	cl.set(h.Pod, false)
	lc.forbid = "agent/trial has made 2 top-level tasks in the last 24 hours (addsItems: 2)"
	if detail, err := s.Route(ctx, sentMessage(t, inst, res.ID)); err != nil || !strings.Contains(detail, "refused") {
		t.Fatalf("routed past the grant: %q %v", detail, err)
	}
	if st, _ := s.Status(ctx, message.Caller{Owner: true}, res.ID); st.State != "refused" {
		t.Errorf("its status: %s", st.State)
	}
	if len(lc.made) != 0 {
		t.Errorf("a task, or a run for the sender, was made: %v", lc.made)
	}
	// The notice was not kept for the run that ended.
	if recs, _ := inst.Unmarked(ctx, []string{"session/sess-h"}, "delivered", 10); len(recs) != 0 {
		t.Errorf("the notice for a headless sender waits for it: %d", len(recs))
	}
	sentTo := func(to string) []message.Message {
		var out []message.Message
		recs, _ := inst.EventsOf(ctx, 0, message.TypeSent, 1000)
		for _, r := range recs {
			var m message.Message
			if json.Unmarshal(r.Data, &m) == nil && m.From == "dispatcher" && m.To == to {
				out = append(out, m)
			}
		}
		return out
	}
	if ms := sentTo("session/sess-h"); len(ms) != 1 || !ms[0].IfRunning {
		t.Errorf("the headless sender's notice: %+v; want one that never waits", ms)
	}
	// An interactive sender is told by an ordinary message.
	res, err = s.Send(ctx, d, "sess-d", "life", "and this", "")
	if err != nil || res.State != "refused" {
		t.Fatalf("the desk's message: %+v %v", res, err)
	}
	if ms := sentTo("session/sess-d"); len(ms) != 1 || ms[0].IfRunning {
		t.Errorf("the interactive sender's notice: %+v", ms)
	}
	// A sender with no session is not told by a message.
	lp := pod("life", "life-pod-1")
	cl.set(lp.Pod, true)
	ask, err := s.Send(ctx, lp, "", "trial/sess-h", "what is 2+2?", "")
	if err != nil || ask.State == "refused" {
		t.Fatalf("the lifecycle pod's question: %+v %v", ask, err)
	}
	lc.forbid = ""
	// An answer to agent/life starts a task under the answerer's grant:
	// refused at the send without one.
	grant["trial"] = false
	cl.set(h.Pod, true)
	res, err = s.Send(ctx, h, "sess-h", "", "4", ask.ID)
	if err != nil || res.State != "refused" || !strings.Contains(res.Detail, "addsItems") {
		t.Errorf("an answer to agent/life from an agent with no grant: %+v %v", res, err)
	}
	if m := (message.Message{From: "session/sess-h", Agent: "trial", Answers: ask.ID, To: "agent/life"}); !message.StartsUnderGrant(m) {
		t.Errorf("an answer to an agent by name does not start under its grant")
	}
	lc.forbid = "past it"
	grant["trial"] = true
	if res, err := s.Send(ctx, h, "sess-h", "", "4", ask.ID); err != nil || res.State != "refused" || len(sentTo("agent/life")) != 0 {
		t.Errorf("an answer refused at the routing: %+v %v; told agent/life %d", res, err, len(sentTo("agent/life")))
	}
	lc.forbid = ""

	// A timed message passes when asked for, and is refused when it is
	// sent past the grant.
	now := time.Now()
	s.Now = func() time.Time { return now }
	timed, err := s.SendAt(ctx, d, "sess-d", "agent/life", "remind the lead", "1m", message.SendOptions{})
	if err != nil {
		t.Fatalf("a timed message within the grant: %v", err)
	}
	grant["desk"] = false
	now = now.Add(2 * time.Minute)
	if err := s.SendDue(ctx); err != nil {
		t.Fatal(err)
	}
	if _, done, ok, err := s.TimedStatus(ctx, timed.ID); err != nil || !ok || done == nil || done.How != "refused" || !strings.Contains(done.Why, "addsItems") {
		t.Errorf("the timed message, sent past the grant: %+v %v %v", done, ok, err)
	}
}
