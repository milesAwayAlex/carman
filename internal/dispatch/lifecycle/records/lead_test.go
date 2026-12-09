package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/message"
)

// leadService is a lifecycle with a lead agent, which the desk may write
// to, and the desk's grant with a ceiling on its budgets (ADR 0117).
func leadService(t *testing.T) (*Service, *Memory, *told) {
	t.Helper()
	s, m, _, _ := newService(t)
	s.Creators = map[string]budget.Grant{"desk": {Items: 2, Budget: 50_000_000}, "platform": {Items: 5}}
	s.Writers = map[string][]string{"lead": {"desk"}, "assistant": {"platform"}}
	tl := &told{}
	s.TellIfRunning = tl.tell
	return s, m, tl
}

// TestR7AnAgentsBudgetsAreWithinItsGrant (ADR 0117, ADR
// new-unattended-limits): an agent's top-level task names at most its
// addsBudget; one that names none is given that ceiling, whatever the
// message budget. An agent with no ceiling: as named, or the message
// budget. The owner's are not capped.
func TestR7AnAgentsBudgetsAreWithinItsGrant(t *testing.T) {
	s, m, _ := leadService(t)
	ctx := context.Background()
	desk := agent("desk")
	if _, err := s.Create(ctx, desk, NewTask{Title: "x", Done: "d", Agent: "lead", Budget: 60_000_000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsBudget: 50000000") {
		t.Fatalf("past the ceiling: %v", err)
	}
	named := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "named", Done: "d", Agent: "lead", Budget: 30_000_000}))
	unnamed := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "unnamed", Done: "d", Agent: "lead"}))
	if named.Budget != 30_000_000 || unnamed.Budget != 50_000_000 || unnamed.OnBehalf != message.Owner {
		t.Fatalf("budgets: named %d, unnamed %d (%s)", named.Budget, unnamed.Budget, unnamed.OnBehalf)
	}
	defaulted := false
	for _, e := range m.Events() {
		if e.Type == TaskCreated && e.Subject == unnamed.ID && strings.Contains(string(e.Data), `"budget_default":true`) {
			defaulted = true
		}
	}
	if !defaulted {
		t.Errorf("the budget the ceiling gave is not recorded as the default")
	}
	// A message budget above the ceiling: still the ceiling.
	s.MessageBudget = 80_000_000
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 50_000_000}
	if tk := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "big default", Done: "d", Agent: "lead"})); tk.Budget != 50_000_000 {
		t.Errorf("with a larger message budget: %d", tk.Budget)
	}
	// No ceiling: as named, or the message budget; the owner: as he names it.
	if tk := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "p", Done: "d", Agent: "assistant", Budget: 90_000_000})); tk.Budget != 90_000_000 {
		t.Errorf("an agent with no ceiling, naming one: %d", tk.Budget)
	}
	if tk := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "p2", Done: "d", Agent: "assistant"})); tk.Budget != 80_000_000 {
		t.Errorf("an agent with no ceiling, naming none: %d; want the message budget", tk.Budget)
	}
	if tk := must[Task](t)(s.CreateFor(ctx, "platform", "sess-p", NewTask{ID: "message/mp", Title: "m", Brief: "m", Agent: "assistant", Message: "mp"})); tk.Budget != 80_000_000 {
		t.Errorf("a message's task from an agent with no ceiling: %d; want the message budget", tk.Budget)
	}
	if tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "o", Done: "d", Agent: "lead", Budget: 200_000_000})); tk.Budget != 200_000_000 {
		t.Errorf("the owner's: %d", tk.Budget)
	}
}

// TestR2AMessageToAnotherAgentIsATaskUnderTheSendersGrant (ADR 0117): the
// task a message from another agent makes is the sender agent's on the
// owner's behalf, counted in its day of tasks with task create's, once
// however often it is routed, and refused past it; an agent with no grant
// makes none, nor one of its own agent. MayStart says the same before.
func TestR2AMessageToAnotherAgentIsATaskUnderTheSendersGrant(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	if err := s.MayStart(ctx, "desk"); err != nil {
		t.Fatalf("the desk, with its grant: %v", err)
	}
	if err := s.MayStart(ctx, "lead"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems") {
		t.Errorf("an agent with no grant: %v", err)
	}
	first := must[Task](t)(s.Create(ctx, agent("desk"), NewTask{Title: "by task create", Done: "d", Agent: "lead"}))
	msg := NewTask{ID: "message/m1", Title: "lead this", Brief: "lead this", Agent: "lead", Message: "m1"}
	tk := must[Task](t)(s.CreateFor(ctx, "desk", "sess-d", msg))
	if tk.Creator != "agent/desk" || tk.CreatorSession != "sess-d" || tk.OnBehalf != message.Owner || tk.Budget != 50_000_000 || tk.Message != "m1" {
		t.Fatalf("the message's task: %+v", tk)
	}
	if again := must[Task](t)(s.CreateFor(ctx, "desk", "sess-d", msg)); again.ID != tk.ID {
		t.Errorf("routed again, another task: %s", again.ID)
	}
	if err := s.MayStart(ctx, "desk"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems: 2") {
		t.Errorf("the desk at its count, task create's and the message's: %v (first %s)", err, first.ID)
	}
	if _, err := s.CreateFor(ctx, "desk", "sess-d", NewTask{ID: "message/m2", Title: "more", Agent: "lead", Message: "m2"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems: 2") {
		t.Errorf("past the count: %v", err)
	}
	if _, err := s.CreateFor(ctx, "assistant", "sess-a", NewTask{ID: "message/m3", Title: "x", Agent: "lead", Message: "m3"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent with no grant, and not in the lead's writtenBy: %v", err)
	}
	if _, err := s.CreateFor(ctx, "lead", "sess-l", NewTask{ID: "message/m4", Title: "x", Agent: "lead", Message: "m4"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "dispatcher task create") {
		t.Errorf("a task of its own agent: %v", err)
	}
	// A message from an agent with a ceiling above the message budget is
	// within both.
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 8_000_000}
	if tk := must[Task](t)(s.CreateFor(ctx, "desk", "sess-d", NewTask{ID: "message/m5", Title: "small", Agent: "lead", Message: "m5"})); tk.Budget != 8_000_000 {
		t.Errorf("under a lower ceiling: %d", tk.Budget)
	}
}

// TestR10TheSessionThatMadeATaskIsToldOfItsEnd (ADR 0117): a top-level
// task made by a session tells that session when it ends, and a queue
// item's task the session that added the item; a message's task tells its
// sender by its answer only. An item's task keeps the owner as its
// creator, says who added it, and counts in nobody's day of tasks.
func TestR10TheSessionThatMadeATaskIsToldOfItsEnd(t *testing.T) {
	s, _, tl := leadService(t)
	ctx := context.Background()
	made := must[Task](t)(s.Create(ctx, agent("desk"), NewTask{Title: "made", Done: "d", Agent: "lead", Session: "sess-d"}))
	byMsg := must[Task](t)(s.CreateFor(ctx, "desk", "sess-d", NewTask{ID: "message/m1", Title: "by message", Agent: "lead", Message: "m1"}))
	item := must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{ID: "message/q1", Title: "an item", Agent: "lead", Message: "q1", AddedBy: "agent/desk", AddedSession: "sess-q"}))
	if item.Creator != message.Owner || item.AddedBy != "agent/desk" || item.AddedSession != "sess-q" {
		t.Fatalf("the item's task: %+v", item)
	}
	if err := s.Store.Update(ctx, func(tx Tx) error {
		n, err := tx.MadeBy("agent/desk", item.Created.Add(-1))
		if len(n) != 2 {
			t.Errorf("the desk's day of tasks: %d; want 2, the item's not among them", len(n))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []Task{made, byMsg, item} {
		must[Task](t)(s.Finish(ctx, owner, "", tk.ID, Done, Result{First: tk.Title + " done."}))
	}
	got := strings.Join(tl.msgs, "\n")
	if !strings.Contains(got, "session/sess-d: Task "+made.ID+" (made), which you made (session sess-d), is done: made done.") ||
		!strings.Contains(got, "session/sess-q: Task "+item.ID+" (an item), which you added to the owner's queue (session sess-q), is done: an item done.") ||
		strings.Contains(got, byMsg.ID) || len(tl.msgs) != 2 {
		t.Errorf("told:\n%s", got)
	}
}

// TestR2AStandingPodNamesItsSessionToMakeATask (ADR 0117): a standing
// agent's pod makes a task as one of its sessions; a job agent's need not.
func TestR2AStandingPodNamesItsSessionToMakeATask(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	s.Standing = func(_ context.Context, a string) (bool, error) { return a == "desk", nil }
	if _, err := s.Create(ctx, agent("desk"), NewTask{Title: "x", Done: "d", Agent: "lead"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "DISPATCHER_SESSION") {
		t.Errorf("a standing pod with no session: %v", err)
	}
	if tk, err := s.Create(ctx, agent("desk"), NewTask{Title: "x", Done: "d", Agent: "lead", Session: "sess-d"}); err != nil || tk.CreatorSession != "sess-d" {
		t.Errorf("a standing pod naming its session: %+v %v", tk, err)
	}
	if _, err := s.Create(ctx, agent("platform"), NewTask{Title: "x", Done: "d", Agent: "assistant"}); err != nil {
		t.Errorf("a job agent's pod with no session: %v", err)
	}
	if _, err := s.Create(ctx, owner, NewTask{Title: "x", Done: "d", Agent: "lead"}); err != nil {
		t.Errorf("the owner: %v", err)
	}
	// Not known whether it is one (the cluster did not answer): refused,
	// with the same way through.
	s.Standing = func(context.Context, string) (bool, error) { return false, errors.New("the API server timed out") }
	if _, err := s.Create(ctx, agent("desk"), NewTask{Title: "x", Done: "d", Agent: "lead"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the API server timed out") || !strings.Contains(err.Error(), "DISPATCHER_SESSION") {
		t.Errorf("the cluster not answering: %v", err)
	}
	if _, err := s.Create(ctx, agent("desk"), NewTask{Title: "x", Done: "d", Agent: "lead", Session: "sess-d"}); err != nil {
		t.Errorf("the cluster not answering, a session named: %v", err)
	}
}

// TestR2AMessagesTaskMadeIsNotRefusedWhenRoutedAgain (ADR 0117): a
// message's task routed again after its sender's grant was lowered is the
// task made, not a refusal.
func TestR2AMessagesTaskMadeIsNotRefusedWhenRoutedAgain(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	msg := NewTask{ID: "message/m1", Title: "lead this", Agent: "lead", Message: "m1"}
	tk := must[Task](t)(s.CreateFor(ctx, "desk", "sess-d", msg))
	s.Creators["desk"] = budget.Grant{Items: 1, Budget: 1_000_000}
	again, err := s.CreateFor(ctx, "desk", "sess-d", msg)
	if err != nil || again.ID != tk.ID || again.Budget != tk.Budget {
		t.Fatalf("routed again under a lowered grant: %+v %v", again, err)
	}
	// Another sender cannot have it by its id.
	if _, err := s.CreateFor(ctx, "platform", "sess-p", NewTask{ID: "message/m1", Title: "x", Agent: "lead", Message: "m1"}); err == nil {
		t.Error("another sender's task was given by its id")
	}
}
