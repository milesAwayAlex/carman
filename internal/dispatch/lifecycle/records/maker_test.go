package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/message"
)

// TestR7TheAgentThatMadeATopLevelTaskGivesItMoreWithinItsGrant (ADR
// new-maker-extends): a top-level task an agent made on the owner's
// behalf, at its limit and escalated, is given a later budget or deadline
// by any session of that agent (the making session may be gone), within
// its addsBudget as making it would be; past that it is refused with the
// room left. The extension is recorded as the agent's, its notice counted
// against the session that gave it, and the task goes on.
func TestR7TheAgentThatMadeATopLevelTaskGivesItMoreWithinItsGrant(t *testing.T) {
	s, m, tl := leadService(t)
	ctx := context.Background()
	s.Tell = tl.tell
	var counted []string
	s.TellFor = func(ctx context.Context, to, body, as string) (string, error) {
		counted = append(counted, to+" as "+as)
		return "", tl.tell(ctx, to, body)
	}
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 5000}
	desk := agent("desk")
	tk := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "lead it", Done: "d", Agent: "lead", Budget: 2000, Session: "sess-made"}))
	ls := running(t, s, tk, "vol-l")
	must0(t, s.Observe(ctx, map[string]Seen{ls.ID: {Agent: "lead", Last: time.Now(), Prompt: 10, Weighted: 2000}}))
	s.Handovers(ctx)
	tk = must[Task](t)(s.Handover(ctx, agent("lead"), ls.ID, tk.ID, "Done: A. Left: B. Needs 3000 more."))
	if tk.State != Escalated {
		t.Fatalf("the lead's task at its limit: %s", tk.State)
	}
	if got := toldTo(tl, message.Owner); len(got) != 1 || !strings.Contains(got[0], "agent/desk, which made it on your behalf, may give it that too") {
		t.Fatalf("the owner was told %q", got)
	}

	// Past the ceiling: refused, naming the room left.
	_, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 6000})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsBudget: 5000") || !strings.Contains(err.Error(), "room for 3000 more") || !strings.Contains(err.Error(), "--budget 5000") {
		t.Fatalf("past addsBudget: %v", err)
	}
	t.Logf("refusal: %v", err)

	// Within it, from another session of the agent: given, and it goes on.
	got := must[Task](t)(s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 5000}))
	if got.Budget != 5000 || got.State != Open || len(got.Sessions) != 2 {
		t.Fatalf("given within addsBudget: budget %d, %s %q, sessions %v", got.Budget, got.State, got.Waits, got.Sessions)
	}
	if n := len(got.Interventions); n == 0 || got.Interventions[n-1].Who != "agent/desk" {
		t.Errorf("who gave it is not recorded: %+v", got.Interventions)
	}
	byMaker := false
	for _, e := range m.Events() {
		if e.Type == TaskExtended && e.Subject == tk.ID && strings.Contains(string(e.Data), `"by":"agent/desk"`) && strings.Contains(string(e.Data), `"by_maker":true`) {
			byMaker = true
		}
	}
	if !byMaker {
		t.Errorf("the extension is not recorded as the maker's")
	}
	// A live session is told, counted against the session that gave it.
	ns := running(t, s, got, "vol-l")
	got = must[Task](t)(s.Grant(ctx, desk, "sess-other", tk.ID, More{Deadline: time.Now().Add(100 * 24 * time.Hour)}))
	if w := asked(t, tl, ns.ID); !strings.Contains(w, "was given a deadline of") || !strings.Contains(w, "by agent/desk") {
		t.Fatalf("the lead's session was told %q", w)
	}
	if want := message.SessionAddress(ns.ID) + " as " + message.SessionAddress("sess-other"); len(counted) != 1 || counted[0] != want {
		t.Errorf("counted %q; want %q", counted, want)
	}
	t.Logf("told: %s", asked(t, tl, ns.ID))

	// No room left at the ceiling; the owner raises it, and there is again.
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 5001}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "leaves no room; ask the owner") {
		t.Fatalf("at the ceiling: %v", err)
	}
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 50_000}
	if got := must[Task](t)(s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 40_000})); got.Budget != 40_000 {
		t.Errorf("after the ceiling was raised: %d", got.Budget)
	}
	// Less, children, or nothing: not the maker's.
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 30_000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "more, not less") {
		t.Errorf("a lower budget: %v", err)
	}
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Children: 12}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the owner's to give") {
		t.Errorf("more children: %v", err)
	}
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Hard: 1}); !errors.Is(err, ErrForbidden) {
		t.Errorf("children on the strongest model: %v", err)
	}
	// An agent whose grant is gone gives no more.
	s.Creators["desk"] = budget.Grant{}
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 45_000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "no longer adds work") {
		t.Errorf("with no grant: %v", err)
	}
}

// TestR7OnlyTheMakerGivesATopLevelTaskMoreAndOnlyItsOwn (ADR
// new-maker-extends): another agent, the task's own session and a session
// under it give it nothing; the owner's tasks, a queue item's task, an
// attended agent's and a child stay as they were; an agent with no
// ceiling gives as making would.
func TestR7OnlyTheMakerGivesATopLevelTaskMoreAndOnlyItsOwn(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	desk := agent("desk")
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 50_000}
	s.Writers["desk"] = []string{"platform"}
	forbidden := func(what string, c message.Caller, session, id string, m More) {
		t.Helper()
		if _, err := s.Grant(ctx, c, session, id, m); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", what, err)
		}
	}
	made := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "made", Done: "d", Agent: "lead", Budget: 1000, Session: "sess-d"}))
	forbidden("another agent", agent("platform"), "sess-p", made.ID, More{Budget: 2000})
	if _, err := s.Grant(ctx, agent("platform"), "sess-p", made.ID, More{Budget: 2000}); err == nil || !strings.Contains(err.Error(), "a session of that agent, within its addsBudget") {
		t.Errorf("the refusal does not say who may: %v", err)
	}

	// The owner's task, a queue item the desk added, a child of the desk's.
	mine := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "his", Done: "d", Agent: "lead", Budget: 1000}))
	forbidden("the owner's task", desk, "sess-d", mine.ID, More{Budget: 2000})
	item := must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{ID: "message/q1", Title: "an item", Agent: "lead", Message: "q1", AddedBy: "agent/desk", AddedSession: "sess-q", Budget: 1000}))
	forbidden("a queue item's task", desk, "sess-q", item.ID, More{Budget: 2000})
	ms := running(t, s, made, "vol-m")
	k := must[Task](t)(s.Create(ctx, agent("lead"), NewTask{Title: "k", Done: "d", Budget: 100, Session: ms.ID}))
	forbidden("a child of the desk's task", desk, "sess-d", k.ID, More{Budget: 200})

	// A task the desk made for itself: its own session, and a session
	// under it, give it nothing; another of its sessions does.
	own := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "own", Done: "d", Agent: "desk", Budget: 1000, Session: "sess-d"}))
	os := running(t, s, own, "vol-o")
	if _, err := s.Grant(ctx, desk, os.ID, own.ID, More{Budget: 2000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the task it works under") {
		t.Errorf("the task's own session: %v", err)
	}
	ok := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "under", Done: "d", Budget: 100, Session: os.ID}))
	oks := running(t, s, ok, "vol-ok")
	if _, err := s.Grant(ctx, desk, oks.ID, own.ID, More{Budget: 2000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the task it works under") {
		t.Errorf("a session under it: %v", err)
	}
	if got := must[Task](t)(s.Grant(ctx, desk, "sess-d", own.ID, More{Budget: 2000})); got.Budget != 2000 {
		t.Errorf("another session of the desk: %d", got.Budget)
	}

	// An attended agent's task stays the owner's.
	s.Attended = map[string][]string{"lead": nil}
	forbidden("an attended agent's", desk, "sess-d", made.ID, More{Budget: 2000})
	s.Attended = nil

	// No ceiling: as making a task would be.
	pt := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "p", Done: "d", Agent: "assistant", Budget: 1000}))
	if got := must[Task](t)(s.Grant(ctx, agent("platform"), "", pt.ID, More{Budget: 90_000_000})); got.Budget != 90_000_000 {
		t.Errorf("an agent with no ceiling: %d", got.Budget)
	}
	// The owner gives anything still.
	if got := must[Task](t)(s.Grant(ctx, owner, "", made.ID, More{Budget: 900_000, Children: 9})); got.Budget != 900_000 || got.ChildLimit != 9 {
		t.Errorf("the owner: %d, %d", got.Budget, got.ChildLimit)
	}
}
