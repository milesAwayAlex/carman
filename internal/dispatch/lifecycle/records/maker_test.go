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
	// Nor its pod with no session said, while a session of it works under it.
	if _, err := s.Grant(ctx, desk, "", own.ID, More{Budget: 2000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the task it works under") {
		t.Errorf("no session said, a live session under it: %v", err)
	}
	if got := must[Task](t)(s.Grant(ctx, desk, "sess-d", own.ID, More{Budget: 2000})); got.Budget != 2000 {
		t.Errorf("another session of the desk: %d", got.Budget)
	}

	// A later deadline, not an earlier one.
	later := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	if got := must[Task](t)(s.Grant(ctx, desk, "sess-d", made.ID, More{Deadline: later})); !got.Deadline.Equal(later) {
		t.Errorf("a later deadline: %s", got.Deadline)
	}
	if _, err := s.Grant(ctx, desk, "sess-d", made.ID, More{Deadline: later.Add(-time.Hour)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "a later deadline") {
		t.Errorf("an earlier deadline: %v", err)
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

// TestR7TheMakerDoesNotLiftTheCapOfHandOvers (review of ADR
// new-maker-extends, must-fix): a top-level task held at the cap of
// hand-overs is the owner's to let go on; its maker's later deadline or
// budget is refused, and the task stays held. A maker's grant that lifts a
// limit does not reset the count, so a task handed over that many times
// since the owner last let it go on is the owner's whatever held it.
func TestR7TheMakerDoesNotLiftTheCapOfHandOvers(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	s.MaxHandovers = 1
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 50_000}
	desk, lead := agent("desk"), agent("lead")
	tk := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "lead it", Done: "d", Agent: "lead", Budget: 2000, Session: "sess-made"}))
	ls := running(t, s, tk, "vol-l")
	tk = must[Task](t)(s.Handover(ctx, lead, ls.ID, tk.ID, "first"))
	ls = running(t, s, tk, "vol-l")
	tk = must[Task](t)(s.Handover(ctx, lead, ls.ID, tk.ID, "second"))
	if tk.State != Escalated || !strings.Contains(tk.Waits, "sessions.handover.max: 1") {
		t.Fatalf("at the cap: %s %q", tk.State, tk.Waits)
	}
	for _, m := range []More{{Deadline: time.Now().Add(48 * time.Hour)}, {Budget: 3000}} {
		_, err := s.Grant(ctx, desk, "sess-other", tk.ID, m)
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the owner lets it go on") {
			t.Errorf("the maker gave %s at the cap: %v", m.words(), err)
		}
		t.Logf("refusal: %v", err)
	}
	if _, err := s.Grant(ctx, desk, "", tk.ID, More{Deadline: time.Now().Add(48 * time.Hour)}); !errors.Is(err, ErrForbidden) {
		t.Errorf("the maker's pod with no session at the cap: %v", err)
	}
	got, _, _ := s.Store.Task(ctx, tk.ID)
	if got.State != Escalated || len(got.Sessions) != 2 || got.HandoverBase != 0 || got.Budget != 2000 {
		t.Fatalf("after the maker's refused grants: %s, %d sessions, base %d, budget %d", got.State, len(got.Sessions), got.HandoverBase, got.Budget)
	}
	// The owner lets it go on.
	if got = must[Task](t)(s.Grant(ctx, owner, "", tk.ID, More{})); got.State != Open || len(got.Sessions) != 3 || got.HandoverBase != 2 {
		t.Fatalf("let go on by the owner: %s, %d sessions, base %d", got.State, len(got.Sessions), got.HandoverBase)
	}
}

// TestR7TheMakersGrantAtALimitKeepsTheCount: held at its budget, the
// maker's grant lets the task go on and leaves the count of hand-overs as
// it was; held at its budget after as many hand-overs as the cap, the
// maker's grant is refused.
func TestR7TheMakersGrantAtALimitKeepsTheCount(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	s.MaxHandovers = 2
	s.Creators["desk"] = budget.Grant{Items: 9, Budget: 50_000}
	desk, lead := agent("desk"), agent("lead")
	tk := must[Task](t)(s.Create(ctx, desk, NewTask{Title: "lead it", Done: "d", Agent: "lead", Budget: 2000, Session: "sess-made"}))
	var spent int64
	atLimit := func() {
		t.Helper()
		ls := running(t, s, tk, "vol-l")
		spent = tk.Budget
		must0(t, s.Observe(ctx, map[string]Seen{ls.ID: {Agent: "lead", Last: time.Now(), Prompt: 10, Weighted: spent}}))
		s.Handovers(ctx)
		tk = must[Task](t)(s.Handover(ctx, lead, ls.ID, tk.ID, "at the limit"))
		if tk.State != Escalated {
			t.Fatalf("at its budget: %s %q", tk.State, tk.Waits)
		}
	}
	atLimit()
	tk = must[Task](t)(s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 4000}))
	if tk.State != Open || tk.HandoverBase != 0 {
		t.Fatalf("lifted by the maker: %s, base %d", tk.State, tk.HandoverBase)
	}
	atLimit()
	if _, err := s.Grant(ctx, desk, "sess-other", tk.ID, More{Budget: 8000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "the owner lets it go on") {
		t.Fatalf("the maker at a limit after the cap's count of hand-overs: %v", err)
	}
	if tk = must[Task](t)(s.Grant(ctx, owner, "", tk.ID, More{Budget: 8000})); tk.State != Open || tk.HandoverBase != 2 {
		t.Fatalf("lifted by the owner: %s, base %d", tk.State, tk.HandoverBase)
	}
}
