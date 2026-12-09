package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"carman/internal/dispatch/budget"
)

// capService is a lifecycle with one attended agent, aide, beside
// platform, whose grant gives what it makes at most 3M.
func capService(t *testing.T) *Service {
	t.Helper()
	s, _, _, _ := newService(t)
	s.Starter = &opener{starter: starter{s: s}}
	s.Attended = map[string][]string{"aide": nil}
	s.Creators = map[string]budget.Grant{"platform": {Items: 5, Budget: 3_000_000}}
	return s
}

// conversationIn opens a conversation whose session is in its pod, idle.
func conversationIn(t *testing.T, s *Service, name string) (Task, Session) {
	t.Helper()
	tk, ss, err := s.Open(context.Background(), owner, NewConversation{Agent: "aide", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return tk, running(t, s, tk, "session-"+ss.ID)
}

// TestR6AConversationIsNotHandedOver (ADR 0118, review S2): however often
// its harness compacts it, the owner's conversation keeps its session,
// and its session may not hand its task over by itself.
func TestR6AConversationIsNotHandedOver(t *testing.T) {
	s := capService(t)
	ctx := context.Background()
	tk, ss := conversationIn(t, s, "plan")
	for range 3 {
		must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	}
	if a, h, err := s.Handovers(ctx); err != nil || a+h != 0 {
		t.Errorf("after three compactions: asked %d, handed %d, %v", a, h, err)
	}
	_, err := s.Handover(ctx, agent("aide"), ss.ID, tk.ID, "Done: x. Left: y.")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not handed over") {
		t.Errorf("its session handing it over: %v", err)
	}
	if tk, _, _ = s.Task(ctx, tk.ID); len(tk.Sessions) != 1 || len(tk.Handovers) != 0 {
		t.Errorf("its task: sessions %v, hand-overs %v", tk.Sessions, tk.Handovers)
	}
}

// TestR7AChildUnderATaskWithNoBudgetIsCapped (ADR 0118): for every
// lifecycle agent, a child an agent's session makes under a task with no
// budget gets at most the agent's addsBudget, else sessions.messageBudget,
// at creation and when its parent's session raises it; the owner is not
// capped.
func TestR7AChildUnderATaskWithNoBudgetIsCapped(t *testing.T) {
	s := capService(t)
	ctx := context.Background()
	root := top(t, s, owner, "open-ended")
	running(t, s, root, "session-vol-1")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 9_000_000}))
	if k.Budget != 3_000_000 {
		t.Errorf("a child asking more than its agent's addsBudget: %d", k.Budget)
	}
	k2 := must[Task](t)(child(t, s, root, "k2", NewTask{}))
	if k2.Budget != 3_000_000 {
		t.Errorf("a child asking nothing: %d", k2.Budget)
	}
	if _, err := s.Grant(ctx, agent("platform"), root.Sessions[0], k.ID, More{Budget: 4_000_000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "at most 3000000") {
		t.Errorf("raised past the ceiling by its parent's session: %v", err)
	}
	var words string
	must0(t, s.Store.Update(ctx, func(tx Tx) error {
		var err error
		words, err = s.remainderWords(tx, root)
		return err
	}))
	if !strings.Contains(words, "has no budget of its own; you may give a child at most 3000000") {
		t.Errorf("what its session is told it may give (review S2): %q", words)
	}
	if k = must[Task](t)(s.Grant(ctx, owner, "", k.ID, More{Budget: 40_000_000})); k.Budget != 40_000_000 {
		t.Errorf("raised by the owner: %d", k.Budget)
	}
	// Under his conversation, which has no budget, while he is there or
	// not: the agent's ceiling, here the message budget.
	_, ss := conversationIn(t, s, "plan")
	if big := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "big", Done: "d", Session: ss.ID, Budget: 50_000_000})); big.Budget != 20_000_000 {
		t.Errorf("a conversation's child asking 50M: %d", big.Budget)
	}
}
