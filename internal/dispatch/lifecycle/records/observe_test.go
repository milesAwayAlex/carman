package records

import (
	"context"
	"testing"
	"time"
)

// TestR10ObserveTakesTheMainConversationOfEitherHarness (ADR 0148,
// decision 8; ADR 0099): the meter's word on a session's main
// conversation. On the first harness it is the answers naming the
// session's own id (Last), whatever conversations the record also says;
// on Codex it is the conversation on the session's record, never a
// subagent's or a nested Codex's, and none while no conversation is on
// record. The use is the session's and its task's whatever the
// conversation.
func TestR10ObserveTakesTheMainConversationOfEitherHarness(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	const conv, sub = "019b2c3d-0000-7000-8000-0000000000aa", "019b2c3d-0000-7000-8000-0000000000bb"
	t1 := c.now().Add(time.Minute)
	t2 := t1.Add(time.Minute)

	first := top(t, s, owner, "on the first harness")
	fid := first.Sessions[0]
	must0(t, s.Observe(ctx, map[string]Seen{fid: {Seq: 1, Agent: "platform", Last: t1, Prompt: 50000, Weighted: 100,
		Conversations: map[string]SeenAt{sub: {Last: t2, Prompt: 7}}}}))
	if ss, _, _ := s.Session(ctx, fid); !ss.LastRequest.Equal(t1) || ss.PromptTokens != 50000 || ss.Usage != 100 {
		t.Fatalf("the first harness's session: %+v", ss)
	}

	codex := top(t, s, owner, "on Codex")
	cid := codex.Sessions[0]
	// Its conversation not on record yet: its use counted, no answer main.
	must0(t, s.Observe(ctx, map[string]Seen{cid: {Seq: 2, Agent: "platform", Weighted: 40,
		Conversations: map[string]SeenAt{conv: {Last: t1, Prompt: 9000}}}}))
	if ss, _, _ := s.Session(ctx, cid); !ss.LastRequest.IsZero() || ss.PromptTokens != 0 || ss.Usage != 40 {
		t.Fatalf("before its conversation is on record: %+v", ss)
	}
	must[Session](t)(s.SessionEvent(ctx, cid, "conversation", nil, func(x *Session) error { x.Conversation = conv; return nil }))
	// Its own conversation is main; a later subagent's is not.
	must0(t, s.Observe(ctx, map[string]Seen{cid: {Seq: 3, Agent: "platform", Weighted: 60,
		Conversations: map[string]SeenAt{conv: {Last: t1, Prompt: 120000}, sub: {Last: t2, Prompt: 3}}}}))
	ss, _, _ := s.Session(ctx, cid)
	if !ss.LastRequest.Equal(t1) || ss.PromptTokens != 120000 || ss.Usage != 100 {
		t.Fatalf("the Codex session: %+v", ss)
	}
	// A record of the subagent alone moves nothing but the use.
	must0(t, s.Observe(ctx, map[string]Seen{cid: {Seq: 4, Agent: "platform", Weighted: 5,
		Conversations: map[string]SeenAt{sub: {Last: t2.Add(time.Minute), Prompt: 3}}}}))
	ss, _, _ = s.Session(ctx, cid)
	if !ss.LastRequest.Equal(t1) || ss.PromptTokens != 120000 || ss.Usage != 105 {
		t.Fatalf("after a subagent's record: %+v", ss)
	}
	if tk, _, _ := s.Task(ctx, codex.ID); tk.Usage != 105 {
		t.Fatalf("the task's usage: %d", tk.Usage)
	}
}

// TestR7ACodexFollowUpIsChargedByItsAnswersTime (ADR 0101, ADR 0148): a
// finished task's Codex session spends for a follow-up by when its
// answers came, of whatever conversation: a record with no answer of the
// session's own id is the follow-up's, not the finished task's.
func TestR7ACodexFollowUpIsChargedByItsAnswersTime(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	const conv = "019b2c3d-0000-7000-8000-0000000000aa"
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "t", Done: "d", Agent: "platform", Budget: 1_000_000}))
	ss := running(t, s, tk, "session-vol")
	must[Session](t)(s.SessionEvent(ctx, ss.ID, "conversation", nil, func(x *Session) error { x.Conversation = conv; return nil }))
	tk = finishOwn(t, s, tk, "done")
	if _, ok, err := s.FollowUpFor(ctx, ss.ID, "agent/builder", false, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	c.add(time.Minute)
	must0(t, s.Observe(ctx, map[string]Seen{ss.ID: {Seq: 1, Agent: "platform", Weighted: 700,
		Conversations: map[string]SeenAt{conv: {Last: c.now(), Prompt: 9000}}}}))
	got, _, _ := s.Session(ctx, ss.ID)
	if got.FollowUp == nil || got.FollowUp.Usage != 700 {
		t.Fatalf("the follow-up: %+v", got.FollowUp)
	}
	if kt, _, _ := s.Task(ctx, tk.ID); kt.Usage != tk.Usage {
		t.Fatalf("the finished task was charged: %d, was %d", kt.Usage, tk.Usage)
	}
}
