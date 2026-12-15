package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"carman/internal/dispatch/budget"
)

// aideService is a lifecycle with one attended agent, aide, whose
// grant gives what it adds at most 3M.
func aideService(t *testing.T) *Service {
	t.Helper()
	s, _, _, _ := newService(t)
	s.Starter = &opener{starter: starter{s: s}}
	s.Attended = map[string][]string{"aide": nil}
	s.Creators = map[string]budget.Grant{"aide": {Items: 5, Budget: 3_000_000}}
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
	s := aideService(t)
	ctx := context.Background()
	tk, ss := conversationIn(t, s, "plan")
	for range 3 {
		must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	}
	if a, h, err := s.Handovers(ctx); err != nil || a+h != 0 {
		t.Errorf("after three compactions: asked %d, handed %d, %v", a, h, err)
	}
	_, err := s.Handover(ctx, agent("aide"), ss.ID, tk.ID, "Done: x. Left: y.", "")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not handed over") {
		t.Errorf("its session handing it over: %v", err)
	}
	if tk, _, _ = s.Task(ctx, tk.ID); len(tk.Sessions) != 1 || len(tk.Handovers) != 0 {
		t.Errorf("its task: sessions %v, hand-overs %v", tk.Sessions, tk.Handovers)
	}
}

// TestR7AConversationsChildHasADR0115sBudget (ADR 0118, the child cap
// removed on the owner's word): a child of his conversation is given its
// budget as ADR 0115 gives it, its agent's addsBudget no ceiling: none
// named is the message budget, a named one is kept, and its parent's
// session may raise it.
func TestR7AConversationsChildHasADR0115sBudget(t *testing.T) {
	s := aideService(t)
	ctx := context.Background()
	_, ss := conversationIn(t, s, "plan")
	small := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "small", Done: "d", Session: ss.ID}))
	if small.Budget != 20_000_000 {
		t.Errorf("a child naming no budget: %d", small.Budget)
	}
	big := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "big", Done: "d", Session: ss.ID, Budget: 50_000_000}))
	if big.Budget != 50_000_000 {
		t.Errorf("a child asking 50M: %d", big.Budget)
	}
	if big = must[Task](t)(s.Grant(ctx, agent("aide"), ss.ID, big.ID, More{Budget: 60_000_000})); big.Budget != 60_000_000 {
		t.Errorf("raised by its parent's session: %d", big.Budget)
	}
}
