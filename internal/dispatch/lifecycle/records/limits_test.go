package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// toldTo are the messages told to an address, oldest first.
func toldTo(tl *told, to string) []string {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	var out []string
	for _, m := range tl.msgs {
		if body, ok := strings.CutPrefix(m, to+": "); ok {
			out = append(out, body)
		}
	}
	return out
}

func events(m *Memory, typ, subject string) int {
	n := 0
	for _, e := range m.Events() {
		if e.Type == typ && e.Subject == subject {
			n++
		}
	}
	return n
}

// A budget and a deadline warn first: at WarnAt the session is told how
// much is left and to plan to finish or ask, once for each limit; a new
// budget warns again near its own end.
func TestR7ASessionIsWarnedBeforeItsBudgetAndItsDeadline(t *testing.T) {
	s, m, c, tl := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000, Deadline: c.now().Add(10 * time.Hour)}))
	ss := running(t, s, tk, "vol-1")
	// Waiting on something of its own, it is still at work: warned.
	must[Task](t)(s.SetState(ctx, agent("platform"), ss.ID, tk.ID, Waiting, "its children"))
	spend(t, s, ss.ID, 790)
	if n, err := s.Warnings(ctx); err != nil || n != 0 {
		t.Fatalf("at 79%%: warned %d, %v", n, err)
	}
	spend(t, s, ss.ID, 20)
	if n, err := s.Warnings(ctx); err != nil || n != 1 {
		t.Fatalf("at 81%%: warned %d, %v", n, err)
	}
	w := asked(t, tl, ss.ID)
	for _, want := range []string{"810 of its budget of 1000", "190 are left", "Plan to finish within it", "dispatcher task ask " + tk.ID + " --budget N", "goes to the owner", "one turn to wrap up"} {
		if !strings.Contains(w, want) {
			t.Fatalf("the warning has no %q: %q", want, w)
		}
	}
	if n, _ := s.Warnings(ctx); n != 0 {
		t.Fatal("warned twice of one budget")
	}
	if events(m, TaskWarned, tk.ID) != 1 {
		t.Fatal("the warning is not on record")
	}
	// The deadline at 80% of its time.
	c.add(7*time.Hour + 59*time.Minute)
	if n, _ := s.Warnings(ctx); n != 0 {
		t.Fatal("warned of the deadline early")
	}
	c.add(2 * time.Minute)
	if n, _ := s.Warnings(ctx); n != 1 {
		t.Fatal("not warned of the deadline")
	}
	if w := asked(t, tl, ss.ID); !strings.Contains(w, "its deadline") || !strings.Contains(w, "1h59m0s away") || strings.Contains(w, "budget of 1000") {
		t.Fatalf("the deadline's warning: %q", w)
	}
	// Given more, it is warned again near the new budget's end.
	must[Task](t)(s.Extend(ctx, owner, tk.ID, 2000, time.Time{}))
	if n, _ := s.Warnings(ctx); n != 0 {
		t.Fatal("warned at 40% of a new budget")
	}
	spend(t, s, ss.ID, 800)
	if n, _ := s.Warnings(ctx); n != 1 || !strings.Contains(asked(t, tl, ss.ID), "1610 of its budget of 2000") {
		t.Fatalf("near the new budget: %q", asked(t, tl, ss.ID))
	}
	// A session with no pod is not woken for a warning: it is told when
	// its next wake brings one.
	must[Session](t)(s.SessionEvent(ctx, ss.ID, "hot", nil, func(x *Session) error { x.Tier, x.Activity = TierHot, NoHarn; return nil }))
	must[Task](t)(s.Extend(ctx, owner, tk.ID, 3000, time.Time{}))
	spend(t, s, ss.ID, 900)
	if n, _ := s.Warnings(ctx); n != 0 {
		t.Fatal("a hot session was woken for a warning")
	}
	running(t, s, tk, "vol-1")
	if n, _ := s.Warnings(ctx); n != 1 || !strings.Contains(asked(t, tl, ss.ID), "2510 of its budget of 3000") {
		t.Fatalf("not warned once it had a pod: %q", asked(t, tl, ss.ID))
	}
	// At the limit itself it is the hand-over's, not a warning.
	spend(t, s, ss.ID, 500)
	tk2 := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "spent", Done: "d", Agent: "platform", Budget: 100}))
	s2 := running(t, s, tk2, "vol-2")
	spend(t, s, s2.ID, 150)
	if n, _ := s.Warnings(ctx); n != 0 {
		t.Fatal("a task at its limit was warned")
	}
}

// At its limit a top-level task's session gets a wrap-up turn, and the
// owner is told once, with the session's status (its hand-over), not a
// bare "budget spent".
func TestR7AtItsLimitATopLevelTaskReachesTheOwnerWithItsStatus(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	ss := running(t, s, tk, "vol-1")
	spend(t, s, ss.ID, 1200)
	s.Handovers(ctx)
	w := asked(t, tl, ss.ID)
	for _, want := range []string{"This is your wrap-up turn", "Start no new work", "commit and push", "what more the task needs to finish and why", "It goes to the owner"} {
		if !strings.Contains(w, want) {
			t.Fatalf("the request has no %q: %q", want, w)
		}
	}
	if n := len(toldTo(tl, message.Owner)); n != 0 {
		t.Fatalf("the owner told %d times before the hand-over", n)
	}
	status := "Done: the parser. Left: the tests. Needs 500 more: the tests are long. Pushed: branch x."
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), ss.ID, tk.ID, status, ""))
	if tk.State != Escalated {
		t.Fatalf("a top-level task at its limit: %s", tk.State)
	}
	got := toldTo(tl, message.Owner)
	if len(got) != 1 || !strings.Contains(got[0], status) || !strings.Contains(got[0], "reached its limit: budget is spent") ||
		!strings.Contains(got[0], "dispatcher task extend "+tk.ID+" --budget N") || !strings.Contains(got[0], "wrapped up") {
		t.Fatalf("the owner was told %q", got)
	}
}

// A child at its own limit is its parent's session's to give more, not
// the owner's: the parent is told with the status and what it has left,
// and gives more from its own; past what it has, it is refused, and the
// child's own session may not give itself more.
func TestR7AChildAtItsLimitGoesToItsParentNotTheOwner(t *testing.T) {
	s, _, c, tl := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000, Deadline: c.now().Add(10 * time.Hour)}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	spend(t, s, ks.ID, 1000)
	if a, _, _ := s.Handovers(ctx); a != 1 {
		t.Fatalf("asked %d; want the child's session only", a)
	}
	if w := asked(t, tl, ks.ID); !strings.Contains(w, "It goes to the session of your parent task "+root.ID) {
		t.Fatalf("the child's request: %q", w)
	}
	k = must[Task](t)(s.Handover(ctx, pa, ks.ID, k.ID, "Done: A. Left: B. Needs 2000 more.", ""))
	if k.State != Waiting || !strings.HasPrefix(k.Waits, WaitsMore) || !strings.Contains(k.Waits, "the session of task "+root.ID) {
		t.Fatalf("the held child: %s %q", k.State, k.Waits)
	}
	if got := toldTo(tl, message.Owner); len(got) != 0 {
		t.Fatalf("the owner was told of a child's limit: %q", got)
	}
	toParent := asked(t, tl, rs.ID)
	for _, want := range []string{"child " + k.ID, "not the owner", "Needs 2000 more", "9000 weighted tokens left to give", "dispatcher task extend " + k.ID + " --budget N"} {
		if !strings.Contains(toParent, want) {
			t.Fatalf("the parent was told no %q: %q", want, toParent)
		}
	}
	// Its own session gives itself nothing; nor does the parent past what it has.
	if _, err := s.Grant(ctx, pa, ks.ID, k.ID, More{Budget: 3000}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a child giving itself more: %v", err)
	}
	if _, err := s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 20_000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "9000 weighted tokens left to give") || !strings.Contains(err.Error(), "dispatcher task ask "+root.ID) {
		t.Fatalf("more than the parent has: %v", err)
	}
	if _, err := s.Grant(ctx, pa, rs.ID, k.ID, More{Deadline: c.now().Add(11 * time.Hour)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no later than its parent's") {
		t.Fatalf("a later deadline than the parent's: %v", err)
	}
	if _, err := s.Grant(ctx, pa, rs.ID, k.ID, More{Hard: 2}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a parent giving children on the strongest model: %v", err)
	}
	k = must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 3000}))
	if k.State != Open || k.Budget != 3000 || len(k.Sessions) != 2 || k.Handovers[0].To != k.Sessions[1] {
		t.Fatalf("the child given more by its parent: %s %q, sessions %v", k.State, k.Waits, k.Sessions)
	}
	// What the parent gave is reserved out of its own.
	err := s.Store.Update(ctx, func(tx Tx) error {
		r, _, _ := tx.Task(root.ID)
		left, err := budgetLeft(tx, r)
		if left != 7000 {
			t.Errorf("the parent has %d left; want 7000", left)
		}
		return err
	})
	must0(t, err)
	// A live child is told what it was given.
	ns := k.Sessions[1]
	running(t, s, k, "vol-k")
	must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Deadline: c.now().Add(5 * time.Hour)}))
	if w := asked(t, tl, ns); !strings.Contains(w, "was given a deadline of") || !strings.Contains(w, "Go on with it") {
		t.Fatalf("the child's session was told %q", w)
	}
}

// A task's own session asks for more: to its parent's session, with the
// task's standing and how to give it; a top-level task's, and children on
// the strongest model, to the owner.
func TestR7ASessionAsksForMore(t *testing.T) {
	s, m, c, tl := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	spend(t, s, ks.ID, 700)
	must[Task](t)(s.Progress(ctx, pa, ks.ID, k.ID, "half of the tests pass"))
	to := must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2500}, "Done: the parser. Left: the tests, about 1500."))
	if to != message.SessionAddress(rs.ID) {
		t.Fatalf("a child's ask went to %s", to)
	}
	w := asked(t, tl, rs.ID)
	for _, want := range []string{"asks for more: a budget of 2500", "Left: the tests, about 1500", "used 700 of its budget of 1000", "half of the tests pass", "dispatcher task extend " + k.ID + " --budget 2500", "not the owner's"} {
		if !strings.Contains(w, want) {
			t.Fatalf("the parent was told no %q: %q", want, w)
		}
	}
	if events(m, TaskAsked, k.ID) != 1 {
		t.Fatal("the ask is not on record")
	}
	// One ask an hour while none is given: a second is refused, saying when.
	if _, err := s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2500}, "again"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ask again after") {
		t.Fatalf("a second ask within the hour: %v", err)
	}
	// Given more, it may ask again at once.
	must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 1500}))
	if to := must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Hard: 1}, "a decision")); to != message.Owner {
		t.Fatalf("an ask for children on the strongest model went to %s", to)
	}
	c.add(61 * time.Minute)
	if to := must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Deadline: time.Now().Add(time.Hour)}, "Done: most. Left: one review.")); to != message.Owner {
		t.Fatalf("a top-level task's ask went to %s", to)
	}
	// An ask that was not sent is not counted: said again, it goes.
	s.Tell = func(context.Context, string, string) error { return errors.New("the dispatcher is down") }
	if _, err := s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2600}, "Left: the tests."); err == nil || !strings.Contains(err.Error(), "say it again") {
		t.Fatalf("an ask not sent: %v", err)
	}
	s.Tell = tl.tell
	must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2600}, "Left: the tests."))
	c.add(61 * time.Minute)
	if _, err := s.Ask(ctx, pa, rs.ID, k.ID, More{Budget: 5}, "x"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("asking for another task: %v", err)
	}
	if _, err := s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 5}, " "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an ask that says nothing: %v", err)
	}
	if _, err := s.Ask(ctx, pa, ks.ID, k.ID, More{}, "why"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an ask for nothing: %v", err)
	}
}

// An ask, and a parent's extend, are told counted against the session
// whose command caused them; the owner's extend and a child's end against
// nobody (ADR 0120).
func TestR2AnAskAndAnExtendAreCountedAgainstTheirSession(t *testing.T) {
	s, _, _, tl := newService(t)
	var counted []string
	s.TellFor = func(ctx context.Context, to, body, as string, _ *message.Ask) (string, error) {
		counted = append(counted, to+" as "+as)
		return "", tl.tell(ctx, to, body)
	}
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2000}, "Left: the tests."))
	must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 2000}))
	must[Task](t)(s.Grant(ctx, owner, "", k.ID, More{Budget: 2500}))
	want := []string{
		message.SessionAddress(rs.ID) + " as " + message.SessionAddress(ks.ID),
		message.SessionAddress(ks.ID) + " as " + message.SessionAddress(rs.ID),
	}
	if strings.Join(counted, "; ") != strings.Join(want, "; ") {
		t.Fatalf("counted: %q; want %q", counted, want)
	}
	if w := asked(t, tl, ks.ID); !strings.Contains(w, "a budget of 2500 weighted tokens by owner") {
		t.Errorf("the owner's extend was not told uncounted: %q", w)
	}
	must[Task](t)(s.Finish(ctx, pa, ks.ID, k.ID, Done, Result{First: "done"}))
	if len(counted) != 2 || !strings.Contains(asked(t, tl, rs.ID), "is done: done") {
		t.Errorf("a child's end: counted %q, told %q", counted, asked(t, tl, rs.ID))
	}
}

// An ask carries itself in parts to whoever is told (the owner's notice
// is made of them): the task, the asking session, what it asks in words
// and as the flags of task extend that give it, and its words; an extend
// carries none.
func TestR2AnAskCarriesWhatTheOwnersNoticeNeeds(t *testing.T) {
	s, _, _, tl := newService(t)
	var asks []*message.Ask
	s.TellFor = func(ctx context.Context, to, body, as string, ask *message.Ask) (string, error) {
		asks = append(asks, ask)
		return "", tl.tell(ctx, to, body)
	}
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	if to := must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Hard: 2}, "Done: the data. Left: which store to keep.")); to != message.Owner {
		t.Fatalf("the ask went to %s", to)
	}
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2000}, "Left: the tests."))
	must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 2000}))
	if len(asks) != 3 || asks[2] != nil {
		t.Fatalf("told with %+v", asks)
	}
	want := message.Ask{Task: root.ID, Title: "root", Session: rs.ID, What: "2 children on the strongest model", Flags: "--strongest 2", Words: "Done: the data. Left: which store to keep."}
	if asks[0] != nil {
		// Its message's id, chosen by the ask (ADR new-carman-give).
		want.Message = asks[0].Message
	}
	if asks[0] == nil || asks[0].Message == "" || *asks[0] != want {
		t.Errorf("the owner's ask: %+v, want %+v", asks[0], want)
	}
	if a := asks[1]; a == nil || a.Task != k.ID || a.Flags != "--budget 2000" || a.Session != ks.ID {
		t.Errorf("the parent's ask: %+v", a)
	}
}

// A held ask, and a held extend, are said in the command's answer; a held
// ask is not counted as asked, so it may be said again at once (ADR
// 0120).
func TestR2AHeldAskOrExtendIsSaid(t *testing.T) {
	s, m, _, tl := newService(t)
	const why = "session/x has started 24 runs by messages; it starts when the owner lifts the limit (dispatch lift session/x)"
	s.TellFor = func(ctx context.Context, to, body, as string, _ *message.Ask) (string, error) {
		return why, tl.tell(ctx, to, body)
	}
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	var held *Held
	to, err := s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2000}, "Left: the tests.")
	if !errors.As(err, &held) || held.Why != why || to != message.SessionAddress(rs.ID) {
		t.Fatalf("a held ask: %q, %v", to, err)
	}
	if got, _, _ := m.Task(ctx, k.ID); !got.Asked.IsZero() {
		t.Errorf("a held ask is counted as asked")
	}
	if _, err := s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 2000}, "Left: the tests."); !errors.As(err, &held) {
		t.Errorf("asked again at once: %v", err)
	}
	got, err := s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 2000})
	if !errors.As(err, &held) || held.Why != why || held.To != message.SessionAddress(ks.ID) || got.Budget != 2000 {
		t.Fatalf("a held extend: %+v, %v", got, err)
	}
	if got, _, _ := m.Task(ctx, k.ID); got.Budget != 2000 {
		t.Errorf("a held extend was not given: %d", got.Budget)
	}
}

// Past maxChildren a child is refused with how to go on; the owner, or
// the parent's session up to its own, raises one task's.
func TestR7MaxChildrenSaysHowToGoOnAndIsRaisedPerTask(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxChildren, s.MaxLive = 2, 100
	ctx := context.Background()
	pa := agent("platform")
	root := top(t, s, owner, "root")
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k1", NewTask{}))
	must[Task](t)(child(t, s, root, "k2", NewTask{}))
	_, err := child(t, s, root, "k3", NewTask{})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("a third child: %v", err)
	}
	for _, want := range []string{"sessions.maxChildren: 2", "do the rest of the work in this session", "dispatcher task ask " + root.ID + " --children N", "the owner", "dispatcher task extend " + root.ID + " --children N"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal has no %q: %v", want, err)
		}
	}
	must[Task](t)(s.Grant(ctx, owner, "", root.ID, More{Children: 3}))
	must[Task](t)(child(t, s, root, "k3", NewTask{}))
	if _, err := child(t, s, root, "k4", NewTask{}); err == nil || !strings.Contains(err.Error(), "raised to 3 for it") {
		t.Fatalf("past the raised count: %v", err)
	}
	// The parent's session raises a child's, up to what it may have itself.
	if _, err := s.Grant(ctx, pa, rs.ID, k.ID, More{Children: 4}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a child given more children than its parent may have: %v", err)
	}
	if k = must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Children: 3})); k.ChildLimit != 3 {
		t.Fatalf("the child's own: %d", k.ChildLimit)
	}
}

// Each task may start one child on the strongest model to make a decision
// its session could not after gathering data, handing it the data; past
// it, the agent's grant, then the owner. The decision child decides or
// escalates to the owner, who is told, and so is its parent.
func TestR7EachTaskMayStartOneDecisionChild(t *testing.T) {
	s, _, _, tl := newService(t)
	s.MaxLive = 100
	s.Strong = func(m string) bool { return m == "fable" }
	s.Strongest = "fable"
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Model: "opus", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	if _, err := child(t, s, root, "DECIDE: x", NewTask{Decide: true}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "brief") {
		t.Fatalf("a decision with no data: %v", err)
	}
	if _, err := s.Create(ctx, owner, NewTask{Title: "DECIDE", Agent: "platform", Decide: true, Brief: "data", Top: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a top-level decision: %v", err)
	}
	d := must[Task](t)(child(t, s, root, "DECIDE: which store", NewTask{Decide: true, Brief: "Options: A, B. Data: ..."}))
	if d.Model != "fable" || !d.Decision || d.HardGrant {
		t.Fatalf("the decision child: model %q, decision %v, grant %v", d.Model, d.Decision, d.HardGrant)
	}
	if _, err := child(t, s, root, "DECIDE: on opus", NewTask{Decide: true, Brief: "data", Model: "opus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a decision child on another model: %v", err)
	}
	// One that says no done-criterion is given the decision's; the
	// owner's is not counted against the task's own.
	if o := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "DECIDE: his", Agent: "platform", Parent: root.ID, Decide: true, Brief: "data"})); o.Done != DecisionDone || o.Model != "fable" {
		t.Fatalf("the owner's decision child: done %q, model %q", o.Done, o.Model)
	}
	_, err := child(t, s, root, "DECIDE: another", NewTask{Decide: true, Brief: "data"})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "may make 1 children on the strongest model and has made 1") || !strings.Contains(err.Error(), "dispatcher task ask "+root.ID+" --strongest N") {
		t.Fatalf("a second decision child: %v", err)
	}
	// The agent's grant gives more, counted apart.
	s.HardChildren = map[string]int{"platform": 1}
	if g := must[Task](t)(child(t, s, root, "DECIDE: another", NewTask{Decide: true, Brief: "data"})); !g.HardGrant {
		t.Fatal("a child past the task's own is not marked as the grant's")
	}
	if _, err := child(t, s, root, "DECIDE: a third", NewTask{Decide: true, Brief: "data"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("past both: %v", err)
	}
	// The owner raises one task's own.
	must[Task](t)(s.Grant(ctx, owner, "", root.ID, More{Hard: 2}))
	must[Task](t)(child(t, s, root, "DECIDE: a third", NewTask{Decide: true, Brief: "data"}))
	// A task on the strongest model makes none of its own.
	ds := running(t, s, d, "vol-d")
	if _, err := child(t, s, d, "DECIDE: deeper", NewTask{Decide: true, Brief: "data"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "runs on the strongest model itself") {
		t.Fatalf("a decision child's own decision child: %v", err)
	}
	// It escalates: the owner is told, with how to answer, and the parent.
	must[Task](t)(s.SetState(ctx, pa, ds.ID, d.ID, Escalated, "A or B turns on what you will pay; I recommend A."))
	got := toldTo(tl, message.Owner)
	if len(got) != 1 || !strings.Contains(got[0], "Decision task "+d.ID) || !strings.Contains(got[0], "I recommend A") || !strings.Contains(got[0], "dispatcher send session/"+ds.ID) {
		t.Fatalf("the owner was told %q", got)
	}
	if w := asked(t, tl, rs.ID); !strings.Contains(w, "Your decision child "+d.ID) || !strings.Contains(w, "waits for him") {
		t.Fatalf("the parent was told %q", w)
	}
	// A task that is no decision escalates as before, telling nobody.
	must[Task](t)(s.SetState(ctx, pa, rs.ID, root.ID, Escalated, "stuck"))
	if n := len(toldTo(tl, message.Owner)); n != 1 {
		t.Fatalf("the owner told %d times", n)
	}
}

// At the cap of hand-overs a child waits for its parent's session, which
// is told and lets it go on.
func TestR7ACappedChildWaitsForItsParent(t *testing.T) {
	s, _, _, tl := newService(t)
	s.MaxHandovers = 1
	ctx := context.Background()
	pa := agent("platform")
	root := top(t, s, owner, "root")
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{}))
	ks := running(t, s, k, "vol-k")
	k = must[Task](t)(s.Handover(ctx, pa, ks.ID, k.ID, "first", ""))
	if k.State != Open || len(k.Sessions) != 2 {
		t.Fatalf("the first hand-over: %s", k.State)
	}
	k2 := running(t, s, k, "vol-k")
	k = must[Task](t)(s.Handover(ctx, pa, k2.ID, k.ID, "Done: most. Left: a little.", ""))
	if k.State != Waiting || !strings.HasPrefix(k.Waits, WaitsMore) || !strings.Contains(k.Waits, "sessions.handover.max: 1") {
		t.Fatalf("the capped child: %s %q", k.State, k.Waits)
	}
	if w := asked(t, tl, rs.ID); !strings.Contains(w, "Done: most. Left: a little.") || !strings.Contains(w, "dispatcher task extend "+k.ID+";") {
		t.Fatalf("the parent was told %q", w)
	}
	if got := toldTo(tl, message.Owner); len(got) != 0 {
		t.Fatalf("the owner was told of a child's cap: %q", got)
	}
	if k = must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{})); k.State != Open || len(k.Sessions) != 3 {
		t.Fatalf("let go on by its parent: %s, %d sessions", k.State, len(k.Sessions))
	}
}

// The review's probe of a grant under a grant: root -> k -> g, g at its own
// budget and k at its own, both held by k's. The root's session gives k
// more: k goes on, and g, held now by its own, is told to k's new session,
// the one that may give it more, with g's hand-over; not to the root's.
func TestR7AGrandchildHeldByItsOwnIsToldToItsParent(t *testing.T) {
	s, _, _, tl := newService(t)
	s.MaxLive = 100
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 100_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 3000}))
	ks := running(t, s, k, "vol-k")
	g := must[Task](t)(child(t, s, k, "g", NewTask{Budget: 2000}))
	gs := running(t, s, g, "vol-g")
	spend(t, s, gs.ID, 2000)
	spend(t, s, ks.ID, 1000)
	s.Handovers(ctx)
	must[Task](t)(s.Handover(ctx, pa, ks.ID, k.ID, "k: done some.", ""))
	must[Task](t)(s.Handover(ctx, pa, gs.ID, g.ID, "g: Done: half. Left: half.", ""))
	before := len(toldTo(tl, message.SessionAddress(rs.ID)))
	k = must[Task](t)(s.Grant(ctx, pa, rs.ID, k.ID, More{Budget: 6000}))
	if k.State != Open || len(k.Sessions) != 2 {
		t.Fatalf("k given more: %s", k.State)
	}
	g, _, _ = s.Task(ctx, g.ID)
	if g.State != Waiting || !strings.Contains(g.Waits, "extend "+g.ID+" ") {
		t.Fatalf("g: %s %q", g.State, g.Waits)
	}
	if w := asked(t, tl, k.Sessions[1]); !strings.Contains(w, "child "+g.ID) || !strings.Contains(w, "g: Done: half.") {
		t.Fatalf("k's new session was told %q", w)
	}
	for _, m := range toldTo(tl, message.SessionAddress(rs.ID))[before:] {
		if strings.Contains(m, g.ID) {
			t.Fatalf("the root's session was told of g: %q", m)
		}
	}
}

// TestR7ATaskRecordsTheTierItWasAskedFor (ADR 0106): a tier's
// name, given as the tier or where the model is, makes a task on its
// model and effort and is recorded as the tier asked; an effort said
// stands; a child that names no model inherits the tier whole; a decision
// child is of the tier whose model the strongest is; an unknown tier, or
// a tier and another model, is refused; a model named directly asks for
// no tier.
func TestR7ATaskRecordsTheTierItWasAskedFor(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxLive = 100
	s.Strong = func(m string) bool { return m == "fable" }
	s.Strongest = "fable"
	s.Tiers = modeltier.Set{"work": {Model: "opus", Effort: "high"}, "hard": {Model: "fable", Effort: "high"}, "scoped": {Model: "sonnet", Effort: "medium"}}
	ctx := context.Background()
	mk := func(in NewTask) (Task, error) {
		in.Title, in.Done, in.Agent = "x", "d", "platform"
		return s.Create(ctx, owner, in)
	}
	root := must[Task](t)(mk(NewTask{Tier: "work", Budget: 10_000}))
	if root.Model != "opus" || root.Effort != "high" || root.TierAsked != "work" {
		t.Fatalf("by --tier: %+v", root)
	}
	if k := must[Task](t)(mk(NewTask{Model: "scoped", Effort: "low"})); k.Model != "sonnet" || k.Effort != "low" || k.TierAsked != "scoped" {
		t.Fatalf("a tier's name as the model, an effort said: %+v", k)
	}
	if k := must[Task](t)(mk(NewTask{Model: "opus"})); k.TierAsked != "" || k.Effort != "" {
		t.Fatalf("a model named: %+v", k)
	}
	if _, err := mk(NewTask{Tier: "huge"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "hard, scoped, work") {
		t.Fatalf("an unknown tier: %v", err)
	}
	if _, err := mk(NewTask{Tier: "work", Model: "sonnet"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a tier and another model: %v", err)
	}
	running(t, s, root, "vol-r")
	if k := must[Task](t)(child(t, s, root, "inherits", NewTask{})); k.Model != "opus" || k.Effort != "high" || k.TierAsked != "work" {
		t.Fatalf("a child naming nothing: %+v", k)
	}
	if k := must[Task](t)(child(t, s, root, "its own", NewTask{Tier: "scoped"})); k.Model != "sonnet" || k.TierAsked != "scoped" {
		t.Fatalf("a child naming a tier: %+v", k)
	}
	if d := must[Task](t)(child(t, s, root, "DECIDE: x", NewTask{Decide: true, Brief: "data"})); d.Model != "fable" || d.TierAsked != "hard" || d.Effort != "" {
		t.Fatalf("a decision child: %+v", d)
	}
	// A child of a hard task that may not have the strongest model takes
	// the agent's own, and neither the tier nor its effort.
	hard := must[Task](t)(mk(NewTask{Tier: "hard"}))
	running(t, s, hard, "vol-h")
	if k := must[Task](t)(child(t, s, hard, "past it", NewTask{})); k.Model != "" || k.TierAsked != "" || k.Effort != "" {
		t.Fatalf("a child past the strongest's limit: %+v", k)
	}
	// The hard tier and the strongest spell one model differently: a
	// decision child asked for by the tier is taken, on the strongest.
	s.Strongest, s.Strong = "claude-fable-5-2", func(m string) bool { return strings.Contains(m, "fable") }
	s.Tiers["hard"] = modeltier.Tier{Model: "claude-fable-5-2[1m]", Effort: "high"}
	other := must[Task](t)(mk(NewTask{Tier: "work"}))
	running(t, s, other, "vol-o")
	if d := must[Task](t)(child(t, s, other, "DECIDE: y", NewTask{Decide: true, Tier: "hard", Brief: "data"})); d.Model != "claude-fable-5-2" || d.TierAsked != "hard" {
		t.Fatalf("a decision child by the hard tier: %+v", d)
	}
}

// TestM8ATaskOnACodexTierRecordsItsHarness (ADR 0148, decision 1): a
// task records its tier's harness, the first harness where it names a
// model, none where it names neither (its agent's own, said at its
// session's start); a task on a Codex tier is made on Codex (B3b), by
// --tier, by a tier's name as its model, and as a child; an attended
// agent's is refused at its making, with the reason the seam's list gives
// (C3); a child inherits its parent's harness as it was made, whatever the
// tier says since.
func TestM8ATaskOnACodexTierRecordsItsHarness(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxLive = 100
	s.Tiers = modeltier.Set{"work": {Model: "opus", Effort: "high", Harness: "claude"}, "check": {Model: "haiku"},
		"work-codex": {Model: "gpt-6.3-astra", Effort: "high", Harness: "codex"}}
	s.Attended = map[string][]string{"studio": nil}
	ctx := context.Background()
	mk := func(in NewTask) (Task, error) {
		in.Title, in.Done = "x", "d"
		if in.Agent == "" {
			in.Agent = "platform"
		}
		return s.Create(ctx, owner, in)
	}
	for _, in := range []NewTask{{Tier: "work"}, {Tier: "check"}, {Model: "opus"}} {
		if k := must[Task](t)(mk(in)); k.HarnessName != "claude" {
			t.Fatalf("%+v: harness %q", in, k.HarnessName)
		}
	}
	// Naming neither: its agent's own, which its session's start says.
	if k := must[Task](t)(mk(NewTask{})); k.HarnessName != "" {
		t.Fatalf("its agent's own: harness %q", k.HarnessName)
	}
	for _, in := range []NewTask{{Tier: "work-codex"}, {Model: "work-codex"}} {
		if k := must[Task](t)(mk(in)); k.HarnessName != "codex" {
			t.Fatalf("%+v: harness %q", in, k.HarnessName)
		}
	}
	// Since slice C3, an attended agent's too.
	if k, err := mk(NewTask{Tier: "work-codex", Agent: "studio"}); err != nil || k.HarnessName != "codex" {
		t.Fatalf("an attended agent's task on a Codex tier: %+v %v", k, err)
	}
	root := must[Task](t)(mk(NewTask{Tier: "work", Budget: 10_000}))
	running(t, s, root, "vol-c")
	if k, err := child(t, s, root, "on codex", NewTask{Tier: "work-codex"}); err != nil || k.HarnessName != "codex" {
		t.Fatalf("a child on a Codex tier: %+v %v", k, err)
	}
	// The tier redefined since: a child that inherits keeps the harness
	// its parent was made on.
	s.Tiers["work"] = modeltier.Tier{Model: "opus", Effort: "high", Harness: "codex"}
	if k := must[Task](t)(child(t, s, root, "inherits", NewTask{})); k.HarnessName != "claude" || k.TierAsked != "work" {
		t.Fatalf("a child naming nothing: %+v", k)
	}
	// A decision child runs on the strongest: on Codex where that is a
	// Codex tier's model, not on the first harness.
	s.Strongest = "gpt-6.3-astra"
	if k, err := child(t, s, root, "DECIDE: z", NewTask{Decide: true, Brief: "data"}); err != nil || k.HarnessName != "codex" {
		t.Fatalf("a decision child on a Codex strongest: %+v %v", k, err)
	}
}
