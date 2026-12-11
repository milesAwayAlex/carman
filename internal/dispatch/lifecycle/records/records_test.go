package records

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/message"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type told struct {
	mu   sync.Mutex
	msgs []string
}

func (t *told) tell(_ context.Context, to, body string) error {
	t.mu.Lock()
	t.msgs = append(t.msgs, to+": "+body)
	t.mu.Unlock()
	return nil
}

type starter struct {
	s     *Service
	fail  error
	begun int
}

func (st *starter) Begin(ctx context.Context, task string) (Session, error) {
	if st.fail != nil {
		return Session{}, st.fail
	}
	st.begun++
	// As the runner does: the task's latest session, if it has not ended.
	if t, ok, err := st.s.Store.Task(ctx, task); err == nil && ok && len(t.Sessions) > 0 {
		if ss, ok, err := st.s.Store.Session(ctx, t.Sessions[len(t.Sessions)-1]); err == nil && ok && ss.Ended.IsZero() {
			return ss, nil
		}
	}
	return st.s.StartSession(ctx, task, Profile{Model: "opus", Image: "agent@sha256:1"})
}

var (
	owner = message.Caller{Owner: true}
	place = message.Caller{Host: true, Agent: "mac"}
)

func agent(name string) message.Caller {
	return message.Caller{Agent: name, Pod: "agent-" + name + "-0"}
}

func newService(t *testing.T) (*Service, *Memory, *clock, *told) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)}
	m := NewMemory()
	m.Now = c.now
	tl := &told{}
	s := &Service{Store: m, Now: c.now, Tell: tl.tell, Creators: map[string]budget.Grant{"platform": {Items: 2, Hard: 1}}}
	s.Starter = &starter{s: s}
	return s, m, c, tl
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func top(t *testing.T, s *Service, c message.Caller, title string) Task {
	t.Helper()
	return must[Task](t)(s.Create(context.Background(), c, NewTask{Title: title, Done: "it is done", Agent: "platform", Session: ""}))
}

func TestR1ATaskSaysHowItIsDoneBeforeWorkStarts(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	_, err := s.Create(ctx, owner, NewTask{Title: "x", Agent: "platform"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "done-criterion") {
		t.Fatalf("a task with no done-criterion: %v", err)
	}
	tk := must[Task](t)(s.CreateAs(ctx, "agent/director", message.Owner, NewTask{Title: "from a message", Brief: "do it", Agent: "platform"}))
	if tk.Done == "" || tk.Creator != "agent/director" || tk.OnBehalf != message.Owner {
		t.Fatalf("a task the dispatcher made of a message: %+v", tk)
	}
}

func TestR1TaskRecordAndItsFirstSession(t *testing.T) {
	s, m, _, _ := newService(t)
	tk := top(t, s, owner, "build the records")
	if tk.Creator != "owner" || tk.State != Open || tk.Depth != 1 || len(tk.Sessions) != 1 {
		t.Fatalf("task: %+v", tk)
	}
	ss, ok, _ := s.Session(context.Background(), tk.Sessions[0])
	if !ok || ss.Task != tk.ID || ss.Tier != TierPod || ss.Activity != NoHarn || ss.Profile.Model != "opus" || ss.Seq != 1 || len(ss.ID) != 36 {
		t.Fatalf("session: %+v", ss)
	}
	var types []string
	for _, e := range m.Events() {
		types = append(types, e.Type)
	}
	want := []string{TaskCreated, TaskSession, SessionStarted}
	if strings.Join(types, " ") != strings.Join(want, " ") {
		t.Fatalf("events %v, want %v", types, want)
	}
}

func TestATaskWhoseSessionDoesNotStartIsEscalated(t *testing.T) {
	s, _, _, _ := newService(t)
	s.Starter = &starter{s: s, fail: errors.New("no room for a volume")}
	tk := top(t, s, owner, "x")
	if tk.State != Escalated || !strings.Contains(tk.Waits, "no room for a volume") {
		t.Fatalf("task: %+v", tk)
	}
}

func TestWhoMayCreateTopLevelTasks(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	top(t, s, place, "from the owner's machine")
	_, err := s.Create(ctx, agent("other"), NewTask{Title: "x", Done: "d", Agent: "platform"})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems") {
		t.Fatalf("an agent with no grant: %v", err)
	}
	_, err = s.Create(ctx, message.Caller{Agent: "platform"}, NewTask{Title: "x", Done: "d", Agent: "platform"})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("the shared agent token, no pod: %v", err)
	}
	a := top(t, s, agent("platform"), "one")
	if a.Creator != "agent/platform" || a.OnBehalf != message.Owner {
		t.Fatalf("an agent's top-level task: %+v", a)
	}
	top(t, s, agent("platform"), "two")
	_, err = s.Create(ctx, agent("platform"), NewTask{Title: "three", Done: "d", Agent: "platform"})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems: 2") {
		t.Fatalf("past the grant's count: %v", err)
	}
	c.add(25 * time.Hour)
	top(t, s, agent("platform"), "a day later")
}

func TestOnlyLifecycleAgentsTakeTasks(t *testing.T) {
	s, _, _, _ := newService(t)
	s.Agents = func(n string) bool { return n == "platform" }
	_, err := s.Create(context.Background(), owner, NewTask{Title: "x", Done: "d", Agent: "dreamer"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "lifecycle: sessions") {
		t.Fatalf("an agent not under the lifecycle: %v", err)
	}
}

// child makes a child of the task as its latest session.
func child(t *testing.T, s *Service, parent Task, title string, in NewTask) (Task, error) {
	t.Helper()
	p, _, _ := s.Task(context.Background(), parent.ID)
	in.Title, in.Session = title, p.Sessions[len(p.Sessions)-1]
	if in.Done == "" {
		in.Done = "d"
	}
	return s.Create(context.Background(), agent(p.Agent), in)
}

func TestR2ChildrenDrawOnTheParentAndGoThreeDeep(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	deadline := c.now().Add(4 * time.Hour)
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 1000, Deadline: deadline}))
	// A child asking nothing is given half of what its parent has left.
	k1 := must[Task](t)(child(t, s, root, "k1", NewTask{Deadline: deadline.Add(time.Hour)}))
	if k1.Parent != root.ID || k1.Depth != 2 || k1.Budget != 500 || !k1.Deadline.Equal(deadline) || k1.Agent != "platform" || k1.OnBehalf != "owner" {
		t.Fatalf("child: %+v", k1)
	}
	k2 := must[Task](t)(child(t, s, k1, "k2", NewTask{Budget: 300}))
	if k2.Depth != 3 || k2.Budget != 300 {
		t.Fatalf("grandchild: %+v", k2)
	}
	if _, err := child(t, s, k2, "k3", NewTask{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "deep") {
		t.Fatalf("a fourth level: %v", err)
	}
	// A child's budget is reserved out of its parent's: one asking more
	// than is left gets what is left, and then there is none.
	k1b := must[Task](t)(child(t, s, root, "k1b", NewTask{Budget: 5000}))
	if k1b.Budget != 500 {
		t.Fatalf("a child asking 5000 of the 500 left: %d", k1b.Budget)
	}
	if _, err := child(t, s, root, "k1c", NewTask{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "none of its budget left") {
		t.Fatalf("a child when all is reserved: %v", err)
	}
	// What a child's tree used past its budget is the parent's too, and
	// what a finished child did not spend goes back.
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{k2.Sessions[0]: {Agent: "platform", Last: c.now(), Prompt: 9000, Weighted: 800}}))
	must[Task](t)(s.Cancel(ctx, owner, "", k1b.ID, "not needed"))
	k1c := must[Task](t)(child(t, s, root, "k1c", NewTask{}))
	if k1c.Budget != 100 {
		t.Fatalf("a child's budget after k1's tree used 800 and k1b gave its 500 back: %d", k1c.Budget)
	}
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{k1c.Sessions[0]: {Agent: "platform", Last: c.now(), Weighted: 200}}))
	if _, err := child(t, s, root, "k1d", NewTask{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "budget is spent") {
		t.Fatalf("a child when the tree has spent the budget: %v", err)
	}
	// A session makes children of its own task only.
	other := top(t, s, owner, "other")
	_, err := s.Create(ctx, agent("platform"), NewTask{Title: "x", Done: "d", Parent: other.ID, Session: k1.Sessions[0]})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("a child of another task: %v", err)
	}
	// Another agent may not act in a session that is not its own.
	_, err = s.Create(ctx, agent("intruder"), NewTask{Title: "x", Done: "d", Session: k1.Sessions[0]})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("another agent naming the session: %v", err)
	}
}

func TestR2ATaskDoesNotFinishWithUnsettledChildren(t *testing.T) {
	s, m, _, tl := newService(t)
	ctx := context.Background()
	root := top(t, s, owner, "root")
	rs := root.Sessions[0]
	a := must[Task](t)(child(t, s, root, "a", NewTask{}))
	b := must[Task](t)(child(t, s, root, "b", NewTask{}))
	cc := must[Task](t)(child(t, s, root, "c", NewTask{}))
	_, err := s.Finish(ctx, agent("platform"), rs, root.ID, Done, Result{First: "all done"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), a.ID) || !strings.Contains(err.Error(), "settle") {
		t.Fatalf("finishing with children open: %v", err)
	}
	// A child finishes in its own session; its parent's session is told.
	must[Task](t)(s.Finish(ctx, agent("platform"), a.Sessions[0], a.ID, Done, Result{First: "a is built", Links: []string{"https://example.test/pr/1"}}))
	if len(tl.msgs) != 1 || !strings.HasPrefix(tl.msgs[0], "session/"+rs+": ") || !strings.Contains(tl.msgs[0], "a is built") || !strings.Contains(tl.msgs[0], "settle "+a.ID+" collect") {
		t.Fatalf("told: %v", tl.msgs)
	}
	if _, err := s.Settle(ctx, agent("platform"), rs, b.ID, "collect", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("collecting a child that has not finished: %v", err)
	}
	if _, err := s.Settle(ctx, agent("platform"), a.Sessions[0], a.ID, "collect", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a child settling itself: %v", err)
	}
	must[Task](t)(s.Settle(ctx, agent("platform"), rs, a.ID, "collect", ""))
	bc := must[Task](t)(s.Settle(ctx, agent("platform"), rs, b.ID, "cancel", "not needed"))
	if bc.State != Cancelled || bc.Settled != Dropped {
		t.Fatalf("a child cancelled by its parent: %+v", bc)
	}
	ch := must[Task](t)(s.Settle(ctx, owner, "", cc.ID, "hand", "I will see to it"))
	if ch.Settled != Handed || ch.State != Open || len(ch.Interventions) != 1 {
		t.Fatalf("a child handed to the owner: %+v", ch)
	}
	done := must[Task](t)(s.Finish(ctx, agent("platform"), rs, root.ID, Done, Result{First: "all done"}))
	if ss, _, _ := s.Session(ctx, rs); ss.Ended.IsZero() || ss.EndReason != "its task is done" || ss.Tier != TierPod {
		t.Fatalf("a finished task's session: %+v", ss)
	}
	if live, _ := s.Sessions(ctx, SessionFilter{Task: root.ID}); len(live) != 0 {
		t.Fatalf("ended sessions chosen as live: %d", len(live))
	}
	if all, _ := s.Sessions(ctx, SessionFilter{Task: root.ID, Ended: true}); len(all) != 1 {
		t.Fatalf("ended sessions with Ended: %d", len(all))
	}
	if done.State != Done || done.Result.First != "all done" || done.Finished.IsZero() || len(done.Interventions) != 0 {
		t.Fatalf("finished: %+v", done)
	}
	if _, err := s.Finish(ctx, agent("platform"), rs, root.ID, Failed, Result{First: "again"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("finishing twice: %v", err)
	}
	// The handed child is a root of the owner's view now.
	trees := must[[]Node](t)(s.Tree(ctx, owner, time.Time{}))
	if len(trees) != 1 || trees[0].ID != cc.ID {
		t.Fatalf("roots: %+v", trees)
	}
	n := 0
	for _, e := range m.Events() {
		if e.Type == TaskSettled {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("settled events: %d", n)
	}
}

func TestTheReconcilerCancelsChildrenOfAFinishedParentAfterTheGrace(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	root := top(t, s, owner, "root")
	k := must[Task](t)(child(t, s, root, "k", NewTask{}))
	kk := must[Task](t)(child(t, s, k, "kk", NewTask{}))
	must[Task](t)(s.Cancel(ctx, owner, "", root.ID, "changed my mind"))
	if n := must[int](t)(s.Reconcile(ctx)); n != 0 {
		t.Fatalf("cancelled within the grace: %d", n)
	}
	c.add(11 * time.Minute)
	if n := must[int](t)(s.Reconcile(ctx)); n != 1 {
		t.Fatalf("cancelled after the grace: %d", n)
	}
	got, _, _ := s.Task(ctx, k.ID)
	if got.State != Cancelled || got.Settled != Dropped || !strings.Contains(got.Result.First, root.ID) {
		t.Fatalf("child: %+v", got)
	}
	c.add(11 * time.Minute)
	if n := must[int](t)(s.Reconcile(ctx)); n != 1 {
		t.Fatalf("the grandchild, a grace after its parent: %d", n)
	}
	got, _, _ = s.Task(ctx, kk.ID)
	if got.State != Cancelled {
		t.Fatalf("grandchild: %+v", got)
	}
	reconciled := 0
	for _, e := range m.Events() {
		if e.Type == TaskFinished && strings.Contains(string(e.Data), `"reconciled":true`) {
			reconciled++
		}
	}
	if reconciled != 2 {
		t.Fatalf("reconciled on record: %d", reconciled)
	}
}

func TestWhoMayCancel(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	mine := top(t, s, agent("platform"), "mine")
	if _, err := s.Cancel(ctx, agent("other"), "", mine.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another agent: %v", err)
	}
	if _, err := s.Cancel(ctx, agent("platform"), mine.Sessions[0], mine.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a task's own session cancelling it (it fails it instead): %v", err)
	}
	got := must[Task](t)(s.Cancel(ctx, agent("platform"), "", mine.ID, "made by mistake"))
	if got.State != Cancelled || len(got.Interventions) != 1 {
		t.Fatalf("cancelled by its creator: %+v", got)
	}
}

func TestR10TheOwnersViewPutsWhatNeedsHimFirst(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	running := top(t, s, owner, "running")
	c.add(time.Minute)
	top(t, s, owner, "stalled")
	c.add(time.Minute)
	esc := top(t, s, owner, "escalated")
	must[Task](t)(s.SetState(ctx, agent("platform"), esc.Sessions[0], esc.ID, Escalated, "which account?"))
	c.add(3 * time.Hour)
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{running.Sessions[0]: {Agent: "platform", Last: c.now(), Prompt: 120000, Weighted: 50}}))
	must[Task](t)(s.Progress(ctx, agent("platform"), running.Sessions[0], running.ID, "tests pass, docs next"))
	k := must[Task](t)(child(t, s, running, "k", NewTask{}))
	must[Task](t)(s.Finish(ctx, agent("platform"), k.Sessions[0], k.ID, Done, Result{First: "ok"}))
	trees := must[[]Node](t)(s.Tree(ctx, owner, c.now().Add(-time.Hour)))
	var order []string
	for _, n := range trees {
		order = append(order, n.Title)
	}
	if strings.Join(order, ",") != "escalated,stalled,running" {
		t.Fatalf("order: %v", order)
	}
	r := trees[2]
	if r.ChildrenDone != 1 || r.ChildrenTotal != 1 || r.TreeUsage != 50 || r.Progress != "tests pass, docs next" || r.Latest == nil || r.Latest.PromptTokens != 120000 || !trees[1].Stalled {
		t.Fatalf("running: %+v", r)
	}
	// An agent sees what it does or made, not the rest.
	other := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "elsewhere", Done: "d", Agent: "ops"}))
	seen := must[[]Node](t)(s.Tree(ctx, agent("platform"), time.Time{}))
	for _, n := range seen {
		if n.ID == other.ID {
			t.Fatal("an agent saw another agent's task")
		}
	}
	if _, err := s.Show(ctx, agent("platform"), other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("show of another agent's task: %v", err)
	}
	sh := must[Shown](t)(s.Show(ctx, owner, running.ID))
	if len(sh.Sessions) != 1 || sh.ChildrenTotal != 1 {
		t.Fatalf("show: %+v", sh)
	}
}

func TestR6SessionEventsChangeTheRecordWithTheirEvent(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	id := tk.Sessions[0]
	c.add(time.Minute)
	ss := must[Session](t)(s.SessionEvent(ctx, id, "hot", map[string]string{"pod": "gone"}, func(x *Session) error {
		x.Tier, x.Activity, x.Volume = TierHot, NoHarn, "vol-1"
		return nil
	}))
	if ss.Tier != TierHot || ss.Volume != "vol-1" {
		t.Fatalf("session: %+v", ss)
	}
	if _, err := s.SessionEvent(ctx, id, "cold", nil, func(x *Session) error { x.Tier = TierCold; return errors.New("copy failed") }); err == nil {
		t.Fatal("a change that fails")
	}
	got, _, _ := s.Session(ctx, id)
	if got.Tier != TierHot {
		t.Fatalf("a failed change was kept: %+v", got)
	}
	ev := m.Events()
	last := ev[len(ev)-1]
	if last.Type != "lifecycle.session.hot" || last.Subject != id || !strings.Contains(string(last.Data), `"tier":"hot"`) {
		t.Fatalf("event: %+v %s", last, last.Data)
	}
	hot := must[[]Session](t)(s.Sessions(ctx, SessionFilter{Tier: TierHot}))
	if len(hot) != 1 {
		t.Fatalf("hot sessions: %d", len(hot))
	}
	// The meter's word: the latest request stays the latest.
	t1 := c.now()
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{id: {Agent: "platform", Last: t1, Prompt: 210000, Weighted: 10}, "not-ours": {Agent: "platform", Last: t1}}))
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{id: {Agent: "platform", Last: t1.Add(-time.Minute), Prompt: 5, Weighted: 5}}))
	got, _, _ = s.Session(ctx, id)
	if !got.LastRequest.Equal(t1) || got.PromptTokens != 210000 || got.Usage != 15 {
		t.Fatalf("observed: %+v", got)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	if tk.Usage != 15 {
		t.Fatalf("task usage: %d", tk.Usage)
	}
}

func TestR2SettlingByCancelFinishesTheChildAndEndsItsSessions(t *testing.T) {
	s, m, _, tl := newService(t)
	ctx := context.Background()
	root := top(t, s, owner, "root")
	k := must[Task](t)(child(t, s, root, "k", NewTask{}))
	must[Task](t)(s.Settle(ctx, owner, "", k.ID, "cancel", "not now"))
	ss, _, _ := s.Session(ctx, k.Sessions[0])
	if ss.Ended.IsZero() || ss.EndReason != "its task is cancelled" {
		t.Fatalf("the child's session: %+v", ss)
	}
	finished := 0
	for _, e := range m.Events() {
		if e.Type == TaskFinished && e.Subject == k.ID {
			finished++
		}
	}
	if finished != 1 {
		t.Fatalf("finish events of the child: %d", finished)
	}
	// The owner cancelled it, so its parent is told.
	if len(tl.msgs) != 1 || !strings.Contains(tl.msgs[0], "cancelled") {
		t.Fatalf("told: %v", tl.msgs)
	}
}

func TestAnEndedSessionActsOnItsTaskNoMore(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	first := tk.Sessions[0]
	must[Session](t)(s.SessionEvent(ctx, first, "ended", nil, func(x *Session) error {
		x.Ended, x.EndReason = time.Now(), "handed over"
		return nil
	}))
	must[Session](t)(s.StartSession(ctx, tk.ID, Profile{}))
	for name, err := range map[string]error{
		"progress": errOf(s.Progress(ctx, agent("platform"), first, tk.ID, "x")),
		"finish":   errOf(s.Finish(ctx, agent("platform"), first, tk.ID, Done, Result{First: "x"})),
		"child":    errOf(s.Create(ctx, agent("platform"), NewTask{Title: "k", Done: "d", Session: first})),
	} {
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "handed over") {
			t.Errorf("%s from an ended session: %v", name, err)
		}
	}
}

func errOf[T any](_ T, err error) error { return err }

func TestASessionIsCheckedAgainstItsPod(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	asked := 0
	s.SessionOf = func(_ context.Context, c message.Caller, session string) (bool, error) {
		asked++
		if c.Pod != "agent-platform-0" {
			return true, errors.New("session runs in pod agent-platform-0, not in this one")
		}
		return false, nil // not known to messaging yet: a records session may be
	}
	other := message.Caller{Agent: "platform", Pod: "agent-platform-other"}
	if _, err := s.Progress(ctx, other, tk.Sessions[0], tk.ID, "x"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another pod of the same agent: %v", err)
	}
	must[Task](t)(s.Progress(ctx, agent("platform"), tk.Sessions[0], tk.ID, "x"))
	// A session that is not of these records must be known.
	if _, err := s.Create(ctx, agent("platform"), NewTask{Title: "t", Done: "d", Agent: "platform", Session: "unknown"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an unknown session: %v", err)
	}
	if asked != 3 {
		t.Fatalf("asked %d", asked)
	}
}

func TestR10AMeterRecordChargesOnlyItsAgentsSessions(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	must[error](t)(nil, s.Observe(ctx, map[string]Seen{tk.Sessions[0]: {Agent: "intruder", Last: c.now(), Prompt: 1, Weighted: 1000000}}))
	got, _, _ := s.Task(ctx, tk.ID)
	ss, _, _ := s.Session(ctx, tk.Sessions[0])
	if got.Usage != 0 || !ss.LastRequest.IsZero() {
		t.Fatalf("charged by another agent's pod: %+v %+v", got, ss)
	}
}

func TestTheGrantBoundsTasksOnTheStrongestModel(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	s.Strong = func(m string) bool { return m == "fable" }
	must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "a", Done: "d", Agent: "platform", Model: "fable"}))
	_, err := s.Create(ctx, agent("platform"), NewTask{Title: "b", Done: "d", Agent: "platform", Model: "fable"})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsHardItems: 1") {
		t.Fatalf("a second on the strongest model: %v", err)
	}
	must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "c", Done: "d", Agent: "platform", Model: "opus"}))
	s.Creators["platform"] = budget.Grant{Items: 5}
	if _, err := s.Create(ctx, agent("platform"), NewTask{Title: "d", Done: "d", Agent: "platform", Model: "fable"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "no hard items") {
		t.Fatalf("no hard items granted: %v", err)
	}
	// The owner's are not counted.
	must[Task](t)(s.Create(ctx, owner, NewTask{Title: "e", Done: "d", Agent: "platform", Model: "fable"}))
}

// stopping is a starter that is a Stopper too, as the runner is.
type stopping struct {
	starter
	mu      sync.Mutex
	stopped []string
}

func (st *stopping) Stop(_ context.Context, session string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stopped = append(st.stopped, session)
	return nil
}

func (st *stopping) got() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]string(nil), st.stopped...)
}

// S3: a task cancelled, by the owner or by the reconciler as a child of a
// finished parent, or finished by the dispatcher (a deadline), has its sessions' pods ended
// at once; one its own session finishes does not, its pod ending when the
// turn is over.
func TestS3CancellingOrFinishingATaskStopsItsPods(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st

	a := top(t, s, owner, "cancelled by the owner")
	must[Task](t)(s.Cancel(ctx, owner, "", a.ID, "changed my mind"))
	if got := st.got(); len(got) != 1 || got[0] != a.Sessions[0] {
		t.Fatalf("stopped %v, want %s", got, a.Sessions[0])
	}

	b := top(t, s, agent("platform"), "finished by its own session")
	must[Task](t)(s.Finish(ctx, agent("platform"), b.Sessions[0], b.ID, Done, Result{First: "done"}))
	if got := st.got(); len(got) != 1 {
		t.Fatalf("its own session's finish stopped its pod mid-turn: %v", got)
	}

	root := top(t, s, owner, "root")
	k := must[Task](t)(child(t, s, root, "k", NewTask{}))
	must[Task](t)(s.FinishAs(ctx, "dispatcher", root.ID, Failed, Result{First: "deadline passed"}))
	if got := st.got(); len(got) != 2 || got[1] != root.Sessions[0] {
		t.Fatalf("the dispatcher's finish: stopped %v", got)
	}
	c.add(11 * time.Minute)
	must[int](t)(s.Reconcile(ctx))
	if got := st.got(); len(got) != 3 || got[2] != k.Sessions[0] {
		t.Fatalf("the reconciler's cancel of a child: stopped %v, want %s", got, k.Sessions[0])
	}
}

// S4 of the review: a task has at most MaxChildren children, all it ever
// had counted, so that a session cannot fan out without end.
func TestR2ATaskHasAtMostMaxChildren(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxLive = 100
	ctx := context.Background()
	root := top(t, s, owner, "root")
	for i := range 10 {
		k := must[Task](t)(child(t, s, root, "k", NewTask{}))
		if i%2 == 0 {
			must[Task](t)(s.Settle(ctx, agent("platform"), root.Sessions[0], k.ID, "cancel", "not needed"))
		}
	}
	_, err := child(t, s, root, "eleventh", NewTask{})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "sessions.maxChildren: 10") {
		t.Fatalf("an eleventh child, five of the ten cancelled: %v", err)
	}
	s.MaxChildren = 11
	must[Task](t)(child(t, s, root, "eleventh", NewTask{}))
}

// An agent whose entry sets its own maxLive (MaxLiveOf) is held at that
// number, not sessions.maxLive, and is told which setting held it; an
// agent with none keeps the installation's.
func TestAnAgentsOwnMaxLiveTakesThePlaceOfTheInstallations(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive, s.MaxLiveOf = 1, map[string]int{"platform": 3}
	ctx := context.Background()
	var tasks []Task
	for _, title := range []string{"a", "b", "c", "d"} {
		c.add(time.Second)
		tasks = append(tasks, must[Task](t)(s.Create(ctx, owner, NewTask{Title: title, Done: "d", Agent: "platform"})))
	}
	for i, x := range tasks[:3] {
		if x.State != Open || len(x.Sessions) != 1 {
			t.Fatalf("task %d of the agent's 3: %s %q, sessions %v; want open with a session", i+1, x.State, x.Waits, x.Sessions)
		}
	}
	if d := tasks[3]; d.State != Waiting || !strings.HasPrefix(d.Waits, WaitsRoom) || !strings.Contains(d.Waits, "(maxLive on its entry: 3)") || len(d.Sessions) != 0 {
		t.Fatalf("the fourth, past its agent's own 3: %s %q, sessions %v; want waiting for room by its entry", d.State, d.Waits, d.Sessions)
	}
	if err := s.Room(ctx, "platform", "other"); !errors.Is(err, ErrNoRoom) || !strings.Contains(err.Error(), "maxLive on its entry: 3") {
		t.Errorf("room for a wake at the agent's own limit: %v", err)
	}
	// Another agent, with no number of its own, has the installation's 1.
	first := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "e", Done: "d", Agent: "builder"}))
	second := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "f", Done: "d", Agent: "builder"}))
	if first.State != Open || second.State != Waiting || !strings.Contains(second.Waits, "(sessions.maxLive: 1)") {
		t.Fatalf("an agent with no maxLive of its own: %s, then %s %q; want open, then waiting by sessions.maxLive", first.State, second.State, second.Waits)
	}
}

// S4 of the review, as decided after it: an agent has at most MaxLive
// sessions with a pod. A task past it is recorded and waits for room,
// never refused, and starts, oldest first, when a session leaves its
// pod; a task's own new session (a hand-over's) is not held by it.
func TestR1AnAgentHasAtMostMaxLiveSessionsWithAPod(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 2
	ctx := context.Background()
	a := top(t, s, owner, "a")
	b := top(t, s, owner, "b")
	var held []Task
	for _, mk := range []func() (Task, error){
		func() (Task, error) { return s.Create(ctx, owner, NewTask{Title: "c", Done: "d", Agent: "platform"}) },
		func() (Task, error) { return child(t, s, a, "k", NewTask{}) },
		func() (Task, error) {
			return s.CreateAs(ctx, "agent/director", "", NewTask{Title: "m", Agent: "platform", Message: "msg-1"})
		},
	} {
		c.add(time.Second)
		held = append(held, must[Task](t)(mk()))
	}
	for _, h := range held {
		if h.State != Waiting || !strings.HasPrefix(h.Waits, WaitsRoom) || !strings.Contains(h.Waits, "sessions.maxLive: 2") || len(h.Sessions) != 0 {
			t.Fatalf("a task past the limit: %s %q, sessions %v; want waiting for room", h.State, h.Waits, h.Sessions)
		}
	}
	if err := s.Room(ctx, "platform", "other"); !errors.Is(err, ErrNoRoom) {
		t.Errorf("room for a wake at the limit: %v", err)
	}
	// Another agent's are its own; a task's new session still starts.
	must[Task](t)(s.Create(ctx, owner, NewTask{Title: "elsewhere", Done: "d", Agent: "builder"}))
	must[Session](t)(s.StartSession(ctx, a.ID, Profile{Model: "opus"}))
	if n := must[int](t)(s.StartHeld(ctx)); n != 0 {
		t.Fatalf("started %d with no room", n)
	}
	// Sessions that leave their pods make room: a suspended one holds none.
	for _, id := range a.Sessions {
		must[Session](t)(s.SessionEvent(ctx, id, "hot", nil, func(x *Session) error { x.Tier = TierHot; return nil }))
	}
	a, _, _ = s.Task(ctx, a.ID)
	must[Session](t)(s.SessionEvent(ctx, a.Sessions[1], "hot", nil, func(x *Session) error { x.Tier = TierHot; return nil }))
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	if first, _, _ := s.Task(ctx, held[0].ID); first.State != Open || first.Waits != "" || len(first.Sessions) != 1 {
		t.Fatalf("the oldest waiting task: %s %q %v; want open with a session", first.State, first.Waits, first.Sessions)
	}
	must[Task](t)(s.Cancel(ctx, owner, "", b.ID, "not needed"))
	must[Task](t)(s.Cancel(ctx, owner, "", held[0].ID, "not needed"))
	if n := must[int](t)(s.StartHeld(ctx)); n != 2 {
		t.Fatalf("started %d with room for two", n)
	}
	m, _, _ := s.Task(ctx, held[2].ID)
	ss, _, _ := s.Session(ctx, m.Sessions[0])
	if len(ss.Wakes) != 1 || ss.Wakes[0].Kind != "message" || ss.Wakes[0].Ref != "msg-1" {
		t.Fatalf("the message's task's session was not given the message: %+v", ss.Wakes)
	}
	// Begun again (a message routed twice), it is not given it twice.
	must[bool](t)(s.begin(ctx, m), nil)
	ss, _, _ = s.Session(ctx, m.Sessions[0])
	if len(ss.Wakes) != 1 {
		t.Fatalf("begun again: wakes %+v", ss.Wakes)
	}
	// A message cannot be named through the API.
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "x", Done: "d", Agent: "builder", Message: "msg-2"}))
	if tk.Message != "" {
		t.Fatalf("a caller named a message: %q", tk.Message)
	}
}

// S4 of the review: a child goes on the strongest model only within the
// count its agent's grant gives (hardChildren), none unless named; one
// that names no model does not inherit it past the count.
func TestR2ChildrenOnTheStrongestModelOnlyWithinTheGrant(t *testing.T) {
	s, m, c, _ := newService(t)
	s.MaxLive = 100
	ctx := context.Background()
	s.Strong = func(m string) bool { return m == "fable" }
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Model: "fable"}))
	if _, err := child(t, s, root, "named", NewTask{Model: "fable"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "hardChildren: 0") {
		t.Fatalf("a child naming the strongest model with no grant: %v", err)
	}
	k := must[Task](t)(child(t, s, root, "unnamed", NewTask{}))
	if k.Model != "" {
		t.Fatalf("a child inherited the strongest model with no grant: %q", k.Model)
	}
	var said bool
	for _, e := range m.Events() {
		if e.Type == TaskCreated && e.Subject == k.ID {
			said = strings.Contains(string(e.Data), `"model_not_inherited":"fable"`)
		}
	}
	if !said {
		t.Error("the child's record does not say the model was not inherited")
	}
	s.HardChildren = map[string]int{"platform": 1}
	if k := must[Task](t)(child(t, s, root, "inherits", NewTask{})); k.Model != "fable" {
		t.Fatalf("within the grant, a child takes its parent's model: %q", k.Model)
	}
	if _, err := child(t, s, root, "named", NewTask{Model: "fable"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "hardChildren: 1") {
		t.Fatalf("past the grant: %v", err)
	}
	must[Task](t)(child(t, s, root, "another model", NewTask{Model: "opus"}))
	// The owner's are not counted, and a day later there is room again.
	must[Task](t)(s.Create(ctx, owner, NewTask{Title: "his", Done: "d", Parent: root.ID, Model: "fable"}))
	c.add(25 * time.Hour)
	must[Task](t)(child(t, s, root, "a day later", NewTask{Model: "fable"}))
}

// S4 of the review: a task the dispatcher makes of a message has a budget.
func TestR1ATaskMadeOfAMessageHasABudget(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	if tk := must[Task](t)(s.CreateAs(ctx, "agent/director", "", NewTask{Title: "m", Agent: "platform"})); tk.Budget != 20_000_000 {
		t.Errorf("default budget %d", tk.Budget)
	}
	s.MessageBudget = 5000
	if tk := must[Task](t)(s.CreateAs(ctx, "agent/director", "", NewTask{Title: "m", Agent: "platform"})); tk.Budget != 5000 {
		t.Errorf("the installation's budget %d", tk.Budget)
	}
	if tk := must[Task](t)(s.CreateAs(ctx, "agent/director", "", NewTask{Title: "m", Agent: "platform", Budget: 70})); tk.Budget != 70 {
		t.Errorf("a budget given %d", tk.Budget)
	}
}

// TestR10ATaskWaitingOnSomethingIsNotStalled: a task with a child
// unfinished, or whose latest session waits on a child, a timer or a
// command, is not stalled however long it is quiet; the owner's view and
// Stalled (the queue's) say the same. One that waits on nothing is.
func TestR10ATaskWaitingOnSomethingIsNotStalled(t *testing.T) {
	s, _, c, _ := newService(t)
	ctx := context.Background()
	parent := top(t, s, owner, "waits on its child")
	kid := must[Task](t)(child(t, s, parent, "the child", NewTask{}))
	waiting := map[string]Task{}
	for _, kind := range []string{"child", "timer", "command", "message"} {
		tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "waits on a " + kind, Done: "d", Agent: "w-" + kind}))
		must[Session](t)(s.SessionEvent(ctx, tk.Sessions[0], "wake", nil, func(x *Session) error {
			if kind != "timer" {
				x.Wakes = append(x.Wakes, Wake{Kind: kind, Ref: "r", At: c.now().Add(time.Hour)})
			}
			return nil
		}))
		waiting[kind] = tk
	}
	// A timer is a message its session asked for at a time, as messaging
	// says it (review S2), not a wake on its record.
	timed := map[string]bool{waiting["timer"].Sessions[0]: true}
	s.Waits = func(_ context.Context, session string) (message.SessionWaits, error) {
		if timed[session] {
			return message.SessionWaits{Timer: c.now().Add(time.Hour)}, nil
		}
		return message.SessionWaits{}, nil
	}
	idle := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "waits on nothing", Done: "d", Agent: "idle"}))
	c.add(3 * time.Hour)
	want := map[string]bool{parent.ID: false, kid.ID: true, idle.ID: true,
		waiting["child"].ID: false, waiting["timer"].ID: false, waiting["command"].ID: false, waiting["message"].ID: true}
	for id, stalled := range want {
		tk, _, _ := s.Task(ctx, id)
		got, quiet, err := s.Stalled(ctx, tk)
		if err != nil || got != stalled || quiet < 3*time.Hour {
			t.Errorf("%s: stalled %v after %s (%v), want %v", tk.Title, got, quiet, err, stalled)
		}
	}
	var walk func(ns []Node)
	walk = func(ns []Node) {
		for _, n := range ns {
			if n.Stalled != want[n.ID] {
				t.Errorf("the owner's view: %s stalled %v, want %v", n.Title, n.Stalled, want[n.ID])
			}
			walk(n.Children)
		}
	}
	walk(must[[]Node](t)(s.Tree(ctx, owner, time.Time{})))
}

func TestR2ASessionMakesChildrenOnlyForAgentsItMayWriteTo(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	s.Writers = map[string][]string{"assistant": {"dreamer"}, "platform": {"desk"}, "dreamer": {"platform"}}
	s.Strongest = "fable"
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "dreamer", Budget: 1000}))
	// Another agent's, whose writtenBy does not name the session's.
	if _, err := child(t, s, root, "as platform", NewTask{Agent: "platform"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "writtenBy") {
		t.Fatalf("a child for an agent that does not let dreamer write to it: %v", err)
	}
	// Its own agent, named or not, and one whose writtenBy names it.
	for _, a := range []string{"", "dreamer", "assistant"} {
		k := must[Task](t)(child(t, s, root, "as "+a, NewTask{Agent: a, Budget: 100}))
		if want := map[string]string{"": "dreamer"}[a]; k.Agent != a && k.Agent != want {
			t.Fatalf("a child naming %q runs as %s", a, k.Agent)
		}
	}
	// A decision child is its parent's agent's.
	d := must[Task](t)(child(t, s, root, "DECIDE: x", NewTask{Decide: true, Brief: "the options", Budget: 100}))
	if d.Agent != "dreamer" {
		t.Fatalf("a decision child: %+v", d)
	}
	// The owner hands work under a task to any agent.
	must[Task](t)(s.Create(ctx, owner, NewTask{Title: "owner's", Done: "d", Agent: "platform", Parent: root.ID, Budget: 100}))
	// So does a top-level task by an agent's grant: for itself, or one
	// whose writtenBy names it.
	if _, err := s.Create(ctx, agent("platform"), NewTask{Title: "top", Done: "d", Agent: "assistant", Top: true}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "writtenBy") {
		t.Fatalf("a granted top-level task for an agent that does not let platform write to it: %v", err)
	}
	if tk := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "top", Done: "d", Agent: "dreamer", Top: true})); tk.Agent != "dreamer" || tk.OnBehalf != message.Owner {
		t.Fatalf("a granted top-level task for dreamer: %+v", tk)
	}
}

func TestR7ATaskMadeByAnyoneButTheOwnerHasABudget(t *testing.T) {
	s, m, _, _ := newService(t)
	ctx := context.Background()
	s.MessageBudget, s.MaxLive = 7000, 20
	if o := top(t, s, owner, "the owner's"); o.Budget != 0 {
		t.Fatalf("the owner's task with no budget: %d", o.Budget)
	}
	granted := top(t, s, agent("platform"), "on the owner's behalf")
	machine := top(t, s, place, "from his machine")
	if granted.Budget != 7000 || machine.Budget != 7000 {
		t.Fatalf("budgets of an agent's and his machine's top-level tasks: %d, %d", granted.Budget, machine.Budget)
	}
	msg := must[Task](t)(s.CreateAs(ctx, "agent/desk", message.Owner, NewTask{Title: "of a message", Brief: "b", Agent: "platform"}))
	given := must[Task](t)(s.CreateAs(ctx, "agent/desk", message.Owner, NewTask{Title: "with one", Brief: "b", Agent: "platform", Budget: 10}))
	defaulted := map[string]bool{}
	for _, e := range m.Events() {
		if e.Type == TaskCreated && strings.Contains(string(e.Data), `"budget_default":true`) {
			defaulted[e.Subject] = true
		}
	}
	if !defaulted[granted.ID] || !defaulted[machine.ID] || !defaulted[msg.ID] || defaulted[given.ID] || msg.Budget != 7000 {
		t.Fatalf("the default is not recorded: %v", defaulted)
	}
	// A child an agent's session makes under a task with no budget gets
	// the default; under one with a budget, half of what is left; and
	// one it asks for, what it asks.
	open := top(t, s, owner, "no budget")
	if k := must[Task](t)(child(t, s, open, "k", NewTask{})); k.Budget != 7000 {
		t.Fatalf("an agent's child under a task with no budget: %d", k.Budget)
	}
	if k := must[Task](t)(child(t, s, open, "asks", NewTask{Budget: 50})); k.Budget != 50 {
		t.Fatalf("an agent's child asking 50: %d", k.Budget)
	}
	if k := must[Task](t)(child(t, s, granted, "half", NewTask{})); k.Budget != 3500 {
		t.Fatalf("a child of the defaulted task: %d", k.Budget)
	}
	// The owner's own child under a task with no budget has none.
	if k := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "owner's child", Done: "d", Parent: open.ID})); k.Budget != 0 {
		t.Fatalf("the owner's child: %d", k.Budget)
	}
}
