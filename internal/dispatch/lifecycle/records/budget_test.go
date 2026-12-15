package records

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// spend has the meter see a session use so many weighted tokens.
func spend(t *testing.T, s *Service, session string, n int64) {
	t.Helper()
	must0(t, s.Observe(context.Background(), map[string]Seen{session: {Agent: "platform", Last: time.Now(), Prompt: 10, Weighted: n}}))
}

func inTurn(t *testing.T, s *Service, session string) {
	t.Helper()
	must[Session](t)(s.SessionEvent(context.Background(), session, "turn", nil, func(x *Session) error { x.Activity = Turn; return nil }))
}

func latestOf(t *testing.T, s *Service, id string) (Task, Session) {
	t.Helper()
	tk, _, _ := s.Task(context.Background(), id)
	ss, _, _ := s.Session(context.Background(), latest(tk))
	return tk, ss
}

// The second review's probe (N1): a parent with a budget of 1000 made
// three children of 1000 each, each given all the parent had left, and at
// a tree of 2700 only the parent was asked. Now the first child's 1000 is
// reserved out of the parent's and the others are refused; and a tree
// over its budget asks every open task in it, not only its root.
func TestR7TheReviewersProbeAParentOf1000AndThreeChildrenOf1000(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	p := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "p", Done: "d", Agent: "platform", Budget: 1000}))
	ps := running(t, s, p, "vol-p")
	k := must[Task](t)(child(t, s, p, "k0", NewTask{Budget: 1000}))
	if k.Budget != 1000 {
		t.Fatalf("the first child: budget %d", k.Budget)
	}
	for i := 1; i < 3; i++ {
		if _, err := child(t, s, p, "k", NewTask{Budget: 1000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "none of its budget left") {
			t.Fatalf("child %d of a parent with all reserved: %v", i, err)
		}
	}
	// The child spends within its own budget, the parent a little of its
	// own: the parent's tree is over, and both are asked.
	ks := running(t, s, k, "vol-k")
	spend(t, s, ks.ID, 900)
	spend(t, s, ps.ID, 200)
	if a, _, err := s.Handovers(ctx); err != nil || a != 2 {
		t.Fatalf("a tree of 1100 of 1000: asked %d, %v", a, err)
	}
	if w := asked(t, tl, ks.ID); !strings.Contains(w, "the budget of task "+p.ID+", which its task is under, is spent by that task's tree (1100 of 1000") {
		t.Fatalf("the child's request: %q", w)
	}
	if w := asked(t, tl, ps.ID); !strings.Contains(w, "its task's budget is spent (1100 of 1000") {
		t.Fatalf("the parent's request: %q", w)
	}
}

// N1's arithmetic: ten children a task, three deep, each asking anything
// (the review's 111 tasks, where a 20M root could spend about 111 times it).
// Whatever they ask, the budgets of a task's children never sum past what
// it has, so a tree whose every task spends all its budget stays within
// its root's.
func TestR7AFullTreeSpendsNoMoreThanItsRootsBudget(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxLive = 1000
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	const budget = 20_000_000
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: budget}))
	asks := []int64{0, 1, 1000, budget / 100}
	tasks := []Task{root}
	for i := 0; i < len(tasks); i++ {
		p := tasks[i]
		if p.Depth >= MaxDepth {
			continue
		}
		var sum int64
		for j := 0; j < 10; j++ {
			ask := asks[rng.Intn(len(asks))]
			if j == 9 {
				ask = 10 * budget // the last asks for more than all there is
			}
			k, err := child(t, s, p, "k", NewTask{Budget: ask})
			if errors.Is(err, ErrInvalid) && strings.Contains(err.Error(), "none of its budget left") {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			sum += k.Budget
			tasks = append(tasks, k)
		}
		if sum > p.Budget {
			t.Fatalf("task %s at depth %d: its children's budgets sum to %d of its %d", p.ID, p.Depth, sum, p.Budget)
		}
	}
	// Each task spends what it has not given its children.
	for i, tk := range tasks {
		tk, _, _ = s.Task(ctx, tk.ID)
		var kids int64
		for _, k := range tasks[1:] {
			if k.Parent == tk.ID {
				kids += k.Budget
			}
		}
		must0(t, s.Observe(ctx, map[string]Seen{tk.Sessions[0]: {Seq: int64(i + 1), Agent: "platform", Last: time.Now(), Weighted: tk.Budget - kids}}))
	}
	var used int64
	err := s.Store.Update(ctx, func(tx Tx) error {
		r, _, _ := tx.Task(root.ID)
		u, err := treeUsage(tx, r)
		used = u
		return err
	})
	if err != nil || used > budget {
		t.Fatalf("%d tasks spent %d of the root's %d (%v)", len(tasks), used, budget, err)
	}
	t.Logf("%d tasks, the tree used %d of %d", len(tasks), used, budget)
}

// A budget holds the whole tree under it: a child the owner gave more than
// its parent could, spending past the parent's budget, has every open task
// of the parent's tree asked; each waits, naming the task to extend, and
// extending that one sets the tasks its limit held going again.
func TestR7AnAncestorsBudgetHoldsItsWholeTree(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 1000}))
	running(t, s, root, "vol-r")
	k1 := must[Task](t)(child(t, s, root, "k1", NewTask{}))
	k2 := must[Task](t)(child(t, s, root, "k2", NewTask{}))
	if k1.Budget != 500 || k2.Budget != 250 {
		t.Fatalf("children's budgets %d and %d", k1.Budget, k2.Budget)
	}
	k1 = must[Task](t)(s.Extend(ctx, owner, k1.ID, 5000, time.Time{}))
	running(t, s, k1, "vol-1")
	running(t, s, k2, "vol-2")
	spend(t, s, k1.Sessions[0], 1100)
	if a, _, err := s.Handovers(ctx); err != nil || a != 3 {
		t.Fatalf("the root's tree at 1100 of 1000: asked %d, %v", a, err)
	}
	if w := asked(t, tl, k2.Sessions[0]); !strings.Contains(w, "task "+root.ID+", which its task is under") || !strings.Contains(w, "stops its pod") {
		t.Fatalf("k2's request: %q", w)
	}
	pa := agent("platform")
	for _, id := range []string{root.ID, k1.ID, k2.ID} {
		tk, ss := latestOf(t, s, id)
		if ss.HandoverAsked == nil || ss.HandoverAsked.Over != root.ID {
			t.Fatalf("task %s's session was asked %+v", id, ss.HandoverAsked)
		}
		tk = must[Task](t)(s.Handover(ctx, pa, ss.ID, tk.ID, "Done: some. Left: the rest.", ""))
		if tk.State != Escalated || !strings.Contains(tk.Waits, "dispatcher task extend "+root.ID+" ") {
			t.Fatalf("task %s after its hand-over: %s %q", id, tk.State, tk.Waits)
		}
	}
	// k2 itself is within its budget; the root's holds it.
	if _, err := s.Extend(ctx, owner, k2.ID, 300, time.Time{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "still held") {
		t.Fatalf("extending k2 under a spent root: %v", err)
	}
	if _, err := child(t, s, k1, "k1a", NewTask{}); err == nil {
		t.Fatal("a child made under a tree past its budget")
	}
	must[Task](t)(s.Extend(ctx, owner, root.ID, 10_000, time.Time{}))
	for _, id := range []string{root.ID, k1.ID, k2.ID} {
		tk, ss := latestOf(t, s, id)
		if tk.State != Open || len(tk.Sessions) != 2 || tk.Handovers[0].To != ss.ID || !ss.Ended.IsZero() {
			t.Fatalf("task %s after the root was extended: %s %q, sessions %v", id, tk.State, tk.Waits, tk.Sessions)
		}
	}
}

// A session asked at its budget that goes on in its turn is handed over by
// the dispatcher CutAfter after the request, and its pod stopped; the turn
// is on record as cut, not failed. One that is idle is not cut: it spends
// nothing, and has the hand-over's wait.
func TestR7ASessionInATurnPastItsBudgetIsCut(t *testing.T) {
	s, m, c, tl := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	idle := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "idle", Done: "d", Agent: "platform", Budget: 1000}))
	ss := running(t, s, tk, "vol-1")
	is := running(t, s, idle, "vol-2")
	inTurn(t, s, ss.ID)
	spend(t, s, ss.ID, 1200)
	spend(t, s, is.ID, 1200)
	if a, _, _ := s.Handovers(ctx); a != 2 {
		t.Fatalf("asked %d", a)
	}
	if w := asked(t, tl, ss.ID); !strings.Contains(w, "This is your wrap-up turn") || !strings.Contains(w, "commit and push") ||
		!strings.Contains(w, "still in a turn 10m0s after its wrap-up turn began, the dispatcher hands over for it with what its records say and stops its pod") {
		t.Fatalf("the request: %q", w)
	}
	c.add(9 * time.Minute)
	if _, h, _ := s.Handovers(ctx); h != 0 || len(st.got()) != 0 {
		t.Fatalf("cut before the grace: handed %d, stopped %v", h, st.got())
	}
	c.add(time.Minute)
	if _, h, err := s.Handovers(ctx); h != 1 || err != nil {
		t.Fatalf("at the grace: handed %d, %v", h, err)
	}
	if got := st.got(); len(got) != 1 || got[0] != ss.ID {
		t.Fatalf("stopped %v, want %s", got, ss.ID)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	ss, _, _ = s.Session(ctx, ss.ID)
	if tk.State != Escalated || len(tk.Handovers) != 1 || tk.Handovers[0].By != "dispatcher" || tk.Handovers[0].Why != ByBudget {
		t.Fatalf("the task: %s %+v", tk.State, tk.Handovers)
	}
	if ss.Ended.IsZero() || ss.Cut != ByBudget || !ss.TurnFailed.IsZero() || !strings.Contains(ss.EndReason, "cut") {
		t.Fatalf("the session: ended %v, cut %q, failed %v, %q", ss.Ended, ss.Cut, ss.TurnFailed, ss.EndReason)
	}
	cuts := 0
	for _, e := range m.Events() {
		if e.Type == SessionPrefix+"cut" && e.Subject == ss.ID {
			cuts++
		}
	}
	if cuts != 1 {
		t.Fatalf("%d cut events", cuts)
	}
	// The idle one is left to the hand-over's wait.
	if x, _, _ := s.Session(ctx, is.ID); !x.Ended.IsZero() {
		t.Fatal("an idle session was cut")
	}
	// A deadline cuts as a budget does.
	s2, _, c2, _ := newService(t)
	st2 := &stopping{starter: starter{s: s2}}
	s2.Starter = st2
	d := must[Task](t)(s2.Create(ctx, owner, NewTask{Title: "timed", Done: "d", Agent: "platform", Deadline: c2.now().Add(time.Hour)}))
	ds := running(t, s2, d, "vol-3")
	inTurn(t, s2, ds.ID)
	c2.add(time.Hour)
	s2.Handovers(ctx)
	c2.add(10 * time.Minute)
	if _, h, _ := s2.Handovers(ctx); h != 1 || len(st2.got()) != 1 {
		t.Fatalf("at a deadline: handed %d, stopped %v", h, st2.got())
	}
	if x, _, _ := s2.Session(ctx, ds.ID); x.Cut != ByDeadline {
		t.Fatalf("cut %q", x.Cut)
	}
}

// A session asked for compactions, still in its turn when its budget is
// spent, is asked again at the limit, and cut after the grace from then.
func TestR7AnAskForCompactionsIsRaisedAtTheBudget(t *testing.T) {
	s, _, c, tl := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	ss := running(t, s, tk, "vol-1")
	must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	inTurn(t, s, ss.ID)
	if a, _, _ := s.Handovers(ctx); a != 1 {
		t.Fatal("not asked at its compactions")
	}
	c.add(10 * time.Minute)
	if a, h, _ := s.Handovers(ctx); a+h != 0 {
		t.Fatalf("a compaction's ask cut: asked %d, handed %d", a, h)
	}
	spend(t, s, ss.ID, 1000)
	if a, _, _ := s.Handovers(ctx); a != 1 {
		t.Fatal("not asked again at the budget")
	}
	if w := asked(t, tl, ss.ID); !strings.Contains(w, "budget is spent") {
		t.Fatalf("the second request: %q", w)
	}
	c.add(10 * time.Minute)
	if _, h, _ := s.Handovers(ctx); h != 1 || len(st.got()) != 1 {
		t.Fatalf("after the grace: handed %d, stopped %v", h, st.got())
	}
	if tk, _, _ = s.Task(ctx, tk.ID); tk.State != Escalated {
		t.Fatalf("task %s", tk.State)
	}
}

// The review's note: hand-overs had no cap, so a task with no budget could
// chain sessions for ever. Past sessions.handover.max since the owner last
// let it go on, a hand-over escalates the task; extended with nothing, it
// goes on, and the count starts again.
func TestR7HandOversOfATaskAreCapped(t *testing.T) {
	s, _, _, tl := newService(t)
	s.MaxHandovers = 2
	ctx := context.Background()
	pa := agent("platform")
	tk := top(t, s, owner, "endless")
	handover := func() Task {
		t.Helper()
		return must[Task](t)(s.Handover(ctx, pa, latest(tk), tk.ID, "Done: a part. Left: more.", ""))
	}
	for i := 0; i < 2; i++ {
		if tk = handover(); tk.State != Open || len(tk.Sessions) != i+2 {
			t.Fatalf("hand-over %d: %s, sessions %d", i+1, tk.State, len(tk.Sessions))
		}
	}
	// The latest session, asked at its compactions, is told what follows.
	_, ss := latestOf(t, s, tk.ID)
	must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	s.Handovers(ctx)
	if w := asked(t, tl, ss.ID); !strings.Contains(w, "sessions.handover.max") || strings.Contains(w, "goes on at once") {
		t.Fatalf("the request at the cap: %q", w)
	}
	if tk = handover(); tk.State != Escalated || len(tk.Sessions) != 3 || !strings.Contains(tk.Waits, "sessions.handover.max: 2") {
		t.Fatalf("past the cap: %s %q, sessions %d", tk.State, tk.Waits, len(tk.Sessions))
	}
	if _, held, _ := s.Held(ctx, latest(tk)); !held {
		t.Fatal("messages for its session do not wait")
	}
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 0, time.Time{}))
	if tk.State != Open || len(tk.Sessions) != 4 || tk.HandoverBase != 3 || tk.Handovers[2].To != latest(tk) {
		t.Fatalf("let go on: %s, sessions %d, base %d", tk.State, len(tk.Sessions), tk.HandoverBase)
	}
	if tk = handover(); tk.State != Open {
		t.Fatalf("the first hand-over after: %s", tk.State)
	}
	if _, err := s.Extend(ctx, owner, tk.ID, 0, time.Time{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("extending with nothing a task not held: %v", err)
	}
}

// handAll hands over each task's latest session, as itself.
func handAll(t *testing.T, s *Service, ids ...string) {
	t.Helper()
	for _, id := range ids {
		tk, ss := latestOf(t, s, id)
		must[Task](t)(s.Handover(context.Background(), agent("platform"), ss.ID, tk.ID, "Done: some. Left: the rest.", ""))
	}
}

// The review of N1's fix, probe A: a child takes its parent's deadline, so
// past it both are held, the root named. Extending the root's deadline
// moves the child's with it, and both go on.
func TestR7ExtendingADeadlineCarriesItToTheTasksThatTookIt(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	dl := s.now().Add(time.Hour)
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Deadline: dl}))
	running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{}))
	g := must[Task](t)(child(t, s, k, "g", NewTask{}))
	own := must[Task](t)(child(t, s, root, "own", NewTask{Deadline: dl.Add(-30 * time.Minute)}))
	c.add(2 * time.Hour)
	if a, _, _ := s.Handovers(ctx); a != 4 {
		t.Fatalf("asked %d", a)
	}
	handAll(t, s, root.ID, k.ID, g.ID, own.ID)
	later := s.now().Add(24 * time.Hour)
	must[Task](t)(s.Extend(ctx, owner, root.ID, 0, later))
	for _, id := range []string{root.ID, k.ID, g.ID} {
		tk, _ := latestOf(t, s, id)
		if tk.State != Open || !tk.Deadline.Equal(later) || len(tk.Sessions) != 2 {
			t.Fatalf("task %s after the root's deadline moved: %s %q, deadline %v", id, tk.State, tk.Waits, tk.Deadline)
		}
	}
	// One with an earlier deadline of its own keeps it, and is held by it,
	// for its parent's session to give it more.
	if tk, _ := latestOf(t, s, own.ID); tk.State != Waiting || !strings.HasPrefix(tk.Waits, WaitsMore) || !tk.Deadline.Equal(dl.Add(-30*time.Minute)) || !strings.Contains(tk.Waits, "extend "+own.ID+" ") {
		t.Fatalf("a child with its own deadline: %s %q", tk.State, tk.Waits)
	}
}

// Probe B: a child at its own budget and its root's at once. Extending the
// root leaves the child held by its own, now named in what it waits on,
// and its parent's session is told (ADR 0102).
func TestR7AChildStillHeldByItsOwnBudgetNamesItself(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 1000}))
	running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	running(t, s, k, "vol-k")
	spend(t, s, k.Sessions[0], 1000)
	s.Handovers(ctx)
	handAll(t, s, root.ID, k.ID)
	if tk, _ := latestOf(t, s, k.ID); !strings.Contains(tk.Waits, "extend "+root.ID+" ") {
		t.Fatalf("the child names %q", tk.Waits)
	}
	must[Task](t)(s.Extend(ctx, owner, root.ID, 5000, time.Time{}))
	if tk, _ := latestOf(t, s, root.ID); tk.State != Open {
		t.Fatalf("the root: %s", tk.State)
	}
	tk, _ := latestOf(t, s, k.ID)
	if tk.State != Waiting || !strings.HasPrefix(tk.Waits, WaitsMore) || !strings.Contains(tk.Waits, "its task's budget is spent (1000 of 1000") || !strings.Contains(tk.Waits, "extend "+k.ID+" ") {
		t.Fatalf("the child still held: %s %q", tk.State, tk.Waits)
	}
	// Held now by its own limit, it is its parent's to give more: the
	// root's new session is told, with the child's hand-over; the owner,
	// who extended the root, is not given it as still held.
	rt, _ := latestOf(t, s, root.ID)
	if w := asked(t, tl, latest(rt)); !strings.Contains(w, "child "+k.ID) || !strings.Contains(w, "reached its limit: budget is spent") || !strings.Contains(w, "Done: some.") {
		t.Fatalf("the root's session was told %q", w)
	}
	for _, m := range toldTo(tl, "owner") {
		if strings.Contains(m, k.ID) && strings.Contains(m, "still held") {
			t.Fatalf("the owner was told of a child its parent gives more: %q", m)
		}
	}
	must[Task](t)(s.Extend(ctx, owner, k.ID, 2000, time.Time{}))
	if tk, _ := latestOf(t, s, k.ID); tk.State != Open {
		t.Fatalf("the child extended: %s", tk.State)
	}
}

// Probe C: extended a minute after its session was asked at its budget,
// the request is withdrawn and the session told; it is not cut.
func TestR7AnExtensionWithdrawsTheRequestItLifts(t *testing.T) {
	s, m, c, tl := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	ss := running(t, s, tk, "vol-1")
	inTurn(t, s, ss.ID)
	spend(t, s, ss.ID, 1200)
	s.Handovers(ctx)
	c.add(time.Minute)
	must[Task](t)(s.Extend(ctx, owner, tk.ID, 100_000, time.Time{}))
	if w := asked(t, tl, ss.ID); !strings.Contains(w, "withdraws its request") {
		t.Fatalf("the session was not told: %q", w)
	}
	c.add(5 * time.Minute)
	if a, h, _ := s.Handovers(ctx); a+h != 0 || len(st.got()) != 0 {
		t.Fatalf("after the extension: asked %d, handed %d, stopped %v", a, h, st.got())
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	ss, _, _ = s.Session(ctx, ss.ID)
	if tk.State != Open || ss.HandoverAsked != nil || !ss.Ended.IsZero() {
		t.Fatalf("task %s, session asked %+v, ended %v", tk.State, ss.HandoverAsked, ss.Ended)
	}
	n := 0
	for _, e := range m.Events() {
		if e.Type == SessionPrefix+"handover.withdrawn" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d withdrawals on record", n)
	}
}

// The hand-over reads the limit again: the dispatcher's own, of a request
// no limit holds now, withdraws it; a session's own goes on at once as one
// given unasked.
func TestR7AHandOverReadsTheLimitAgain(t *testing.T) {
	s, _, c, _ := newService(t)
	s.HandoverWait = 10 * time.Minute
	ctx := context.Background()
	a := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "a", Done: "d", Agent: "platform", Budget: 1000}))
	b := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "b", Done: "d", Agent: "platform", Budget: 1000}))
	as, bs := running(t, s, a, "vol-a"), running(t, s, b, "vol-b")
	spend(t, s, as.ID, 1000)
	spend(t, s, bs.ID, 1000)
	s.Handovers(ctx)
	// Raised behind the records' back, as a race with Extend would leave it.
	for _, id := range []string{a.ID, b.ID} {
		must0(t, s.Store.Update(ctx, func(tx Tx) error {
			x, _, _ := tx.Task(id)
			x.Budget = 5000
			return tx.PutTask(x)
		}))
	}
	c.add(10 * time.Minute)
	if _, h, _ := s.Handovers(ctx); h != 0 {
		t.Fatalf("handed %d on a lifted limit", h)
	}
	if x, _, _ := s.Session(ctx, as.ID); x.HandoverAsked != nil || !x.Ended.IsZero() {
		t.Fatalf("a: asked %+v ended %v", x.HandoverAsked, x.Ended)
	}
	b = must[Task](t)(s.Handover(ctx, agent("platform"), bs.ID, b.ID, "Done: all I could.", ""))
	if b.State != Open || len(b.Sessions) != 2 || b.Handovers[0].Why != ByOwn {
		t.Fatalf("b: %s, sessions %d, %+v", b.State, len(b.Sessions), b.Handovers)
	}
}
