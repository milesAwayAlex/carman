package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
)

type lifeStarter struct{ s *records.Service }

func (st lifeStarter) Begin(ctx context.Context, task string) (records.Session, error) {
	return st.s.StartSession(ctx, task, records.Profile{Model: "opus"})
}

func lifecycle(t *testing.T) (*records.Service, *Dispatcher) {
	t.Helper()
	d := factory(t).(db)
	inst, err := OpenWith(context.Background(), d.url, newFake().config(1), "b1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inst.Kill)
	s := &records.Service{Store: inst.Lifecycle(), Grace: time.Millisecond, Creators: map[string]budget.Grant{"platform": {Items: 1}}}
	s.Starter = lifeStarter{s}
	return s, inst
}

// The records on Postgres: a tree, its rules, a session's events, and a
// change that fails leaving nothing (ADR 0099).
func TestR2LifecycleRecordsOnPostgres(t *testing.T) {
	s, d := lifecycle(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	root, err := s.Create(ctx, owner, records.NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Sessions) != 1 {
		t.Fatalf("root: %+v", root)
	}
	me := message.Caller{Agent: "platform", Pod: "agent-platform-0"}
	kid, err := s.Create(ctx, me, records.NewTask{Title: "kid", Done: "d", Session: root.Sessions[0], Budget: 600})
	if err != nil {
		t.Fatal(err)
	}
	if kid.Parent != root.ID || kid.Budget != 600 || kid.Depth != 2 {
		t.Fatalf("kid: %+v", kid)
	}
	if err := s.Observe(ctx, map[string]records.Seen{kid.Sessions[0]: {Agent: "platform", Last: time.Now(), Prompt: 200000, Weighted: 400}}); err != nil {
		t.Fatal(err)
	}
	kid2, err := s.Create(ctx, me, records.NewTask{Title: "kid2", Done: "d", Session: root.Sessions[0]})
	// The first child's 600 is reserved: the second is given half the rest.
	if err != nil || kid2.Budget != 200 {
		t.Fatalf("a second child of what is left: %+v %v", kid2, err)
	}
	if _, err := s.Finish(ctx, me, root.Sessions[0], root.ID, records.Done, records.Result{First: "x"}); !errors.Is(err, records.ErrInvalid) {
		t.Fatalf("finishing with children: %v", err)
	}
	if _, err := s.Finish(ctx, me, kid.Sessions[0], kid.ID, records.Done, records.Result{First: "kid done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Settle(ctx, me, root.Sessions[0], kid.ID, "collect", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAs(ctx, "dispatcher", root.ID, records.Failed, records.Result{First: "deadline passed"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if n, err := s.Reconcile(ctx); err != nil || n != 1 {
		t.Fatalf("reconciled %d: %v", n, err)
	}
	got, ok, err := s.Task(ctx, kid2.ID)
	if err != nil || !ok || got.State != records.Cancelled || got.Settled != records.Dropped {
		t.Fatalf("kid2: %+v %v", got, err)
	}
	// The grant's count, read in the transaction (MadeBy).
	if _, err := s.Create(ctx, me, records.NewTask{Title: "top", Done: "d", Agent: "platform"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, me, records.NewTask{Title: "top2", Done: "d", Agent: "platform"}); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("past the grant: %v", err)
	}
	// A session's change and its event, or neither.
	id := root.Sessions[0]
	if _, err := s.SessionEvent(ctx, id, "hot", nil, func(x *records.Session) error { x.Tier = records.TierHot; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionEvent(ctx, id, "cold", nil, func(x *records.Session) error { x.Tier = records.TierCold; return errors.New("no") }); err == nil {
		t.Fatal("a failing change")
	}
	hot, err := s.Sessions(ctx, records.SessionFilter{Tier: records.TierHot, Ended: true})
	if err != nil || len(hot) != 1 || hot[0].ID != id {
		t.Fatalf("hot: %+v %v", hot, err)
	}
	recs, err := d.EventsOfTypes(ctx, 0, []string{"lifecycle.session.hot", "lifecycle.session.cold", records.TaskFinished}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, r := range recs {
		types = append(types, r.Type)
	}
	if strings.Join(types, " ") != "lifecycle.task.finished lifecycle.task.finished lifecycle.task.finished lifecycle.session.hot" {
		t.Fatalf("events: %v", types)
	}
	trees, err := s.Tree(ctx, owner, time.Now().Add(-time.Hour))
	if err != nil || len(trees) != 2 || trees[0].ChildrenTotal != 2 || trees[0].TreeUsage != 400 {
		t.Fatalf("tree: %+v %v", trees, err)
	}
	open, err := s.Tree(ctx, owner, time.Time{})
	if err != nil || len(open) != 1 || open[0].Title != "top" {
		t.Fatalf("open trees: %+v %v", open, err)
	}
}

// TestR10LifecycleTakesACodexSessionsMainConversation (ADR 0148,
// decision 8): a meter record of a Codex session says its answers by
// Codex's conversation; the projection takes as main the one on the
// session's record, the others' use counted and nothing more.
func TestR10LifecycleTakesACodexSessionsMainConversation(t *testing.T) {
	s, d := lifecycle(t)
	ctx := context.Background()
	usage := func(id string, seen map[string]*meter.SessionSeen) {
		b, _ := json.Marshal(meter.Record{Agent: "platform", Provider: meter.ProviderCodex, Seen: seen})
		emit(t, d, dispatch.Event{ID: id, Type: meter.TypeModelUsage, Source: "meter", Data: b})
	}
	usage("before", map[string]*meter.SessionSeen{"x": {Weighted: 1}})
	if err := s.Project(ctx, d); err != nil {
		t.Fatal(err)
	}
	root, err := s.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "root", Done: "d", Agent: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	id := root.Sessions[0]
	const conv, sub = "019b2c3d-0000-7000-8000-0000000000aa", "019b2c3d-0000-7000-8000-0000000000bb"
	if _, err := s.SessionEvent(ctx, id, "conversation", nil, func(x *records.Session) error { x.Conversation = conv; return nil }); err != nil {
		t.Fatal(err)
	}
	last := time.Now().UTC().Truncate(time.Millisecond)
	usage("c1", map[string]*meter.SessionSeen{id: {Weighted: 70, Conversations: map[string]*meter.ConversationSeen{
		conv: {Last: last, Prompt: 150000}, sub: {Last: last.Add(time.Minute), Prompt: 20}}}})
	if err := s.Project(ctx, d); err != nil {
		t.Fatal(err)
	}
	ss, _, _ := s.Session(ctx, id)
	if !ss.LastRequest.Equal(last) || ss.PromptTokens != 150000 || ss.Usage != 70 {
		t.Fatalf("session: %+v", ss)
	}
}

// The meter's records reach the sessions' records once each (ADR
// 0099): last request, prompt and usage.
func TestR10LifecycleTakesTheMetersRecords(t *testing.T) {
	s, d := lifecycle(t)
	ctx := context.Background()
	usage := func(id string, seen map[string]*meter.SessionSeen) {
		b, _ := json.Marshal(meter.Record{Agent: "platform", Seen: seen})
		emit(t, d, dispatch.Event{ID: id, Type: meter.TypeModelUsage, Source: "meter", Data: b})
	}
	usage("before", map[string]*meter.SessionSeen{"x": {Last: time.Now()}})
	if err := s.Project(ctx, d); err != nil {
		t.Fatal(err)
	}
	root, err := s.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "root", Done: "d", Agent: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	id := root.Sessions[0]
	last := time.Now().UTC().Truncate(time.Millisecond)
	usage("u1", map[string]*meter.SessionSeen{id: {Last: last.Add(-time.Minute), Prompt: 1000, Weighted: 70}, "not-ours": {Last: last}})
	usage("u2", map[string]*meter.SessionSeen{id: {Last: last, Prompt: 205000, Weighted: 30}})
	for range 2 {
		if err := s.Project(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	ss, _, _ := s.Session(ctx, id)
	if !ss.LastRequest.Equal(last) || ss.PromptTokens != 205000 || ss.Usage != 100 {
		t.Fatalf("session: %+v", ss)
	}
	tk, _, _ := s.Task(ctx, root.ID)
	if tk.Usage != 100 {
		t.Fatalf("task usage: %d", tk.Usage)
	}
	// A record taken again, as by a second dispatcher, counts once.
	recs, _ := d.EventsOfTypes(ctx, 0, []string{meter.TypeModelUsage}, 10)
	b := recs[len(recs)-1]
	var m meter.Record
	json.Unmarshal(b.Data, &m)
	if err := s.Observe(ctx, map[string]records.Seen{id: {Agent: "platform", Seq: b.Seq, Last: last, Weighted: 30}}); err != nil {
		t.Fatal(err)
	}
	ss, _, _ = s.Session(ctx, id)
	if ss.Usage != 100 {
		t.Fatalf("counted twice: %d", ss.Usage)
	}
}

// S4 of the lifecycle's review, on Postgres: an agent's live sessions and
// a session's children on the strongest model are counted in the
// transaction that adds one.
func TestR2LifecycleLimitsOnPostgres(t *testing.T) {
	s, _ := lifecycle(t)
	ctx := context.Background()
	s.MaxLive, s.HardChildren = 4, map[string]int{"platform": 1}
	s.Strong = func(m string) bool { return m == "fable" }
	owner := message.Caller{Owner: true}
	root, err := s.Create(ctx, owner, records.NewTask{Title: "root", Done: "d", Agent: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	me := message.Caller{Agent: "platform", Pod: "agent-platform-0"}
	if _, err := s.Create(ctx, me, records.NewTask{Title: "hard", Done: "d", Session: root.Sessions[0], Model: "fable"}); err != nil {
		t.Fatal(err)
	}
	// The task's own one (ADR 0102), then the agent's grant,
	// kept on the record as the grant's.
	if g, err := s.Create(ctx, me, records.NewTask{Title: "hard again", Done: "d", Session: root.Sessions[0], Model: "fable"}); err != nil {
		t.Fatalf("a second child on the strongest model, the grant's: %v", err)
	} else if g, _, _ = s.Task(ctx, g.ID); !g.HardGrant {
		t.Fatal("the grant's child is not kept as the grant's")
	}
	if _, err := s.Create(ctx, me, records.NewTask{Title: "hard a third time", Done: "d", Session: root.Sessions[0], Model: "fable"}); !errors.Is(err, records.ErrForbidden) || !strings.Contains(err.Error(), "hardChildren: 1") {
		t.Fatalf("a third child on the strongest model: %v", err)
	}
	if _, err := s.Create(ctx, me, records.NewTask{Title: "third", Done: "d", Session: root.Sessions[0]}); err != nil {
		t.Fatal(err)
	}
	fourth, err := s.Create(ctx, owner, records.NewTask{Title: "fourth", Done: "d", Agent: "platform"})
	if err != nil || fourth.State != records.Waiting || !strings.Contains(fourth.Waits, "sessions.maxLive: 4") || len(fourth.Sessions) != 0 {
		t.Fatalf("a fourth session with a pod: %+v %v; want the task waiting for room", fourth, err)
	}
	if err := s.Room(ctx, "platform", "other"); !errors.Is(err, records.ErrNoRoom) {
		t.Fatalf("room at the limit: %v", err)
	}
	if _, err := s.Cancel(ctx, owner, "", root.ID, "enough"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.StartHeld(ctx); err != nil || n != 1 {
		t.Fatalf("started %d: %v", n, err)
	}
}

// roomStarter refuses every start while the agent has no room, as the
// session runner's Amend does for a wake past sessions.maxLive.
type roomStarter struct {
	*fake
	mu   sync.Mutex
	full bool
}

func (r *roomStarter) Start(ctx context.Context, a dispatch.Attempt) error {
	r.mu.Lock()
	full := r.full
	r.mu.Unlock()
	if full {
		return fmt.Errorf("session s1: %w: agent life has 5 sessions with a pod", records.ErrNoRoom)
	}
	return r.fake.Start(ctx, a)
}

// S4, as decided after the review: a wake past the agent's limit is kept
// by the dispatcher, pending with the reason, and started once there is
// room; it is not dropped.
func TestR2AWakePastTheLimitIsKeptAndStartedLater(t *testing.T) {
	d := factory(t).(db)
	rs := &roomStarter{fake: newFake(), full: true}
	cfg := rs.fake.config(5)
	cfg.Starter = rs
	inst, err := OpenWith(context.Background(), d.url, cfg, "b1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inst.Kill)
	submit(t, inst, "message-run/m1", 0)
	eventually(t, "the wake refused for room", func() bool {
		st, err := inst.Explain(context.Background(), "message-run/m1")
		return err == nil && st.State == dispatch.Pending && st.Reason.Kind == dispatch.ReasonStartFailed && strings.Contains(st.Reason.Detail, "no room")
	})
	rs.mu.Lock()
	rs.full = false
	rs.mu.Unlock()
	eventually(t, "the wake started once there was room", func() bool {
		st, err := inst.Explain(context.Background(), "message-run/m1")
		return err == nil && st.State == dispatch.Running
	})
}

// endedStarter refuses every start as the session runner's Amend does for
// a session that has ended: it ends the attempt failed in the log, then
// refuses.
type endedStarter struct {
	*fake
	mu    sync.Mutex
	inst  *Dispatcher
	tries int
}

func (e *endedStarter) Start(ctx context.Context, a dispatch.Attempt) error {
	e.mu.Lock()
	e.tries++
	inst := e.inst
	e.mu.Unlock()
	data, _ := json.Marshal(dispatch.Finished{Attempt: a.Name, Outcome: dispatch.OutcomeFailed, Message: "session s1 has ended"})
	err := inst.Emit(ctx, dispatch.Event{ID: "lifecycle.refused/" + a.Name, Type: dispatch.TypeFinished, Source: "lifecycle", Subject: a.Task.ID, Data: data})
	return errors.Join(errors.New("session s1 has ended: no pod is started for it"), err)
}

// N6: a wake for a session that has ended, refused by Amend with its
// attempt ended in the log, fails and is not tried again each second.
func TestN6AWakeForAnEndedSessionEnds(t *testing.T) {
	d := factory(t).(db)
	es := &endedStarter{fake: newFake()}
	cfg := es.fake.config(5)
	cfg.Starter = es
	es.mu.Lock()
	inst, err := OpenWith(context.Background(), d.url, cfg, "b1", Options{})
	if err != nil {
		es.mu.Unlock()
		t.Fatal(err)
	}
	es.inst = inst
	es.mu.Unlock()
	t.Cleanup(inst.Kill)
	submit(t, inst, "message-run/m1", 0)
	eventually(t, "the wake for an ended session failed", func() bool {
		st, err := inst.Explain(context.Background(), "message-run/m1")
		return err == nil && st.State == dispatch.Failed
	})
	time.Sleep(3 * time.Second)
	es.mu.Lock()
	defer es.mu.Unlock()
	if es.tries > 2 {
		t.Errorf("the wake was tried %d times", es.tries)
	}
}

// R6 (ADR 0101): on Postgres, a session of a finished task
// resumed for a follow-up is among the sessions that have not ended, so
// the runner and the tiers take it up as any other, while its task stays
// finished; once the follow-up ends it is on the task's record.
func TestR6AFollowUpOnPostgres(t *testing.T) {
	s, _ := lifecycle(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	tk, err := s.Create(ctx, owner, records.NewTask{Title: "done once", Done: "d", Agent: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	sid := tk.Sessions[0]
	if _, err := s.Finish(ctx, owner, "", tk.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	live, _ := s.Sessions(ctx, records.SessionFilter{Agent: "platform"})
	if len(live) != 0 {
		t.Fatalf("live sessions after the finish: %d", len(live))
	}
	if _, ok, err := s.FollowUpFor(ctx, sid, "agent/director", false, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	open, err := s.Tasks(ctx, records.TaskFilter{})
	if err != nil || len(open) != 0 {
		t.Fatalf("open tasks: %+v %v", open, err)
	}
	live, _ = s.Sessions(ctx, records.SessionFilter{Agent: "platform"})
	if len(live) != 1 || live[0].ID != sid || live[0].Resumed == nil || live[0].FollowUp == nil {
		t.Fatalf("live sessions after the follow-up: %+v", live)
	}
	if _, err := s.SessionEvent(ctx, sid, "hot", nil, func(x *records.Session) error { x.Tier, x.Pod = records.TierHot, ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EndFollowUp(ctx, sid, ""); err != nil || !ok {
		t.Fatalf("ended: %v %v", ok, err)
	}
	live, _ = s.Sessions(ctx, records.SessionFilter{Agent: "platform"})
	got, _, _ := s.Task(ctx, tk.ID)
	if len(live) != 0 || got.State != records.Done || len(got.FollowUps) != 1 || got.FollowUps[0].By != "agent/director" {
		t.Fatalf("after the follow-up: live %+v, task %+v", live, got)
	}
}

// TestR2ARoutinesTimeBeginsAtItsStartOnPostgres (ADR 0159):
// on the Postgres records, a task made with a time from its start has no
// deadline until its session's start, which sets it in the same
// transaction (lifecycle.task.began); one not begun is ended as not run
// with its event in one transaction, and one begun is refused.
func TestR2ARoutinesTimeBeginsAtItsStartOnPostgres(t *testing.T) {
	s, d := lifecycle(t)
	ctx := context.Background()
	mk := func(id string) records.Task {
		t.Helper()
		k, err := s.CreateAs(ctx, "owner", "", records.NewTask{ID: id, Title: id, Agent: "platform", RunFor: 2 * time.Hour, Routine: "r", Scheduled: "s@x"})
		if err != nil || k.Begun() || !k.Deadline.IsZero() || len(k.Sessions) != 1 {
			t.Fatalf("made: %+v %v", k, err)
		}
		return k
	}
	a := mk("tr-a")
	if _, err := s.Starting(ctx, a.Sessions[0], map[string]any{"job": "j"}, nil); err != nil {
		t.Fatal(err)
	}
	a, _, _ = s.Task(ctx, a.ID)
	if !a.Begun() || a.Deadline.Sub(a.DeadlineFrom) != 2*time.Hour {
		t.Fatalf("begun: deadline %v from %v", a.Deadline, a.DeadlineFrom)
	}
	if _, err := s.NotRun(ctx, a.ID, "did not run: x", records.NotRun{Routine: "r"}); !errors.Is(err, records.ErrInvalid) {
		t.Errorf("a begun run ended as not run: %v", err)
	}
	b := mk("tr-b")
	if _, err := s.NotRun(ctx, b.ID, "did not run: held for disk", records.NotRun{Routine: "r", Why: "for disk"}); err != nil {
		t.Fatal(err)
	}
	b, _, _ = s.Task(ctx, b.ID)
	if b.State != records.Cancelled || b.Result.First != "did not run: held for disk" {
		t.Errorf("not run: %s %+v", b.State, b.Result)
	}
	types := map[string]int{}
	recs, err := d.EventsOfTypes(ctx, 0, []string{records.TaskBegan, records.RoutineNotRun}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Subject == a.ID || r.Subject == b.ID {
			types[r.Type+" "+r.Subject]++
		}
	}
	if types[records.TaskBegan+" tr-a"] != 1 || types[records.RoutineNotRun+" tr-b"] != 1 || types[records.RoutineNotRun+" tr-a"] != 0 || types[records.TaskBegan+" tr-b"] != 0 {
		t.Errorf("events: %v", types)
	}
}

// R7: one durable window for the queue and direct work. The task made
// from an item and a fixed request spend no second turn in that window.
func TestR7SplitCountsCommittedCreationsOnce(t *testing.T) {
	s, d := lifecycle(t)
	ctx := t.Context()
	owner := message.Caller{Owner: true}
	tiers, err := modeltier.Parse(`{"work":{"model":"plain","split":{"tier":"work-codex","share":0.5}},"work-codex":{"model":"gpt-other","harness":"codex"}}`)
	if err != nil {
		t.Fatal(err)
	}
	s.Tiers = tiers
	s.Router = &modeltier.Router{Tiers: tiers, Counts: d.SplitCounts,
		Entry: func(context.Context, string) (map[string]string, error) {
			return map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions"}, nil
		},
		Held: func(context.Context, string) (bool, string) { return false, "" }}
	list := &budget.Service{Store: d, QueueAgent: "worker", Tiers: tiers, DefaultTier: "work", Router: s.Router}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "jobs", Share: 1}); err != nil {
		t.Fatal(err)
	}
	for _, fixed := range []bool{true, false} {
		a, err := s.Create(ctx, owner, records.NewTask{Title: "direct", Agent: "worker", Done: "ok", Tier: "work", FixedTier: fixed})
		if err != nil || a.AssignedTier() != "work" || (a.Split == nil) != fixed {
			t.Fatal(a, err)
		}
	}
	// Switch definitions between a committed task and a queued item.
	tiers, err = modeltier.Parse(`{"work":{"claude":{"config":{"model":"plain"},"weight":1},"codex":{"config":{"model":"gpt-other","effort":"high"},"weight":1}}}`)
	if err != nil {
		t.Fatal(err)
	}
	s.Tiers, s.Router.Tiers, list.Tiers = tiers, tiers, tiers
	item, err := list.Change(ctx, owner, budget.Change{Priority: "jobs", Title: "queued"})
	if err != nil || item.Tier != "work-codex" || item.TierAsked != "work" || item.HarnessName != "codex" || item.Effort != "high" || item.Split.Own != 1 {
		t.Fatal(item, err)
	}
	a, err := s.CreateAs(ctx, message.Owner, "", records.NewTask{Title: "from item", Agent: "worker", Tier: item.Tier, Model: item.Model, Split: item.Split, Resolved: true})
	if err != nil || a.TierAsked != "work" || a.TierAnswered != "work-codex" || a.Split == nil {
		t.Fatal(a, err)
	}
	// Forced assignments neither count as draws nor displace them.
	s.Router.Held = func(_ context.Context, tier string) (bool, string) { return tier == "work-codex", "no room" }
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "jobs", Title: "forced"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, owner, records.NewTask{Title: "forced", Agent: "worker", Done: "ok", Tier: "work"}); err != nil {
		t.Fatal(err)
	}
	if counts, err := d.SplitCounts(ctx, "work", "work-codex", 99); err != nil || counts["work"] != 1 || counts["work-codex"] != 1 {
		t.Fatal(counts, err)
	}
	if counts, err := d.SplitCounts(ctx, "work", "work-codex", 1); err != nil || counts["work"] != 0 || counts["work-codex"] != 1 {
		t.Fatal(counts, err)
	}
}

func TestR7SplitSignInRefusedUntilPassed(t *testing.T) {
	_, d := lifecycle(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	for i, step := range []struct {
		typ, step    string
		offset, want int
	}{
		{meter.TypeCodexRefresh, "asked", 1, 0},
		{meter.TypeCodexUnanswered, "unanswered", 2, 2},
		{meter.TypeCodexRefresh, "asked", 3, 2},
		{meter.TypeCodexRefresh, "passed", 4, 0},
		{meter.TypeCodexRefused, "refused", 5, 5},
		{meter.TypeCodexRefresh, "passed", 7, 0},
		{meter.TypeCodexRefused, "refused", 6, 0}, // late delivery
		{"renewal.failed", "", 8, 8},
		{meter.TypeCodexRefresh, "renewed", 10, 0},      // no turn needed
		{meter.TypeCodexUnanswered, "unanswered", 9, 0}, // late delivery
		{meter.TypeCodexRefused, "refused", 12, 12},
		{meter.TypeCodexRefresh, "renewed", 11, 12}, // a newer refusal stands
		{meter.TypeCodexRefresh, "renewed", 13, 0},
	} {
		data, _ := json.Marshal(map[string]string{"step": step.step})
		if err := d.Emit(ctx, dispatch.Event{ID: fmt.Sprint(i), Type: step.typ, Subject: meter.ProviderCodex, Source: "meter/proxy", Data: data, Time: at.Add(time.Duration(step.offset) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		var want time.Time
		if step.want != 0 {
			want = at.Add(time.Duration(step.want) * time.Second)
		}
		if got, err := d.CodexSignInRefused(ctx); err != nil || !got.Equal(want) {
			t.Fatalf("after %v got %v %v, want %v", step, got, err, want)
		}
	}
}

// R7: the log separates partial availability from a full draw. Reports
// group by the original assignment, even for a third candidate.
func TestR7WeightedHistoryAndReport(t *testing.T) {
	s, d := lifecycle(t)
	s.Starter = nil
	s.MaxLive = 20
	owner := message.Caller{Owner: true}
	ctx := t.Context()
	s.Tiers = modeltier.Set{
		"work": {Model: "a", Weights: map[string]int{"work": 1, "b": 1, "c": 1}},
		"b":    {Model: "second"},
		"c":    {Model: "third"},
	}
	held := ""
	s.Router = &modeltier.Router{Tiers: s.Tiers, Counts: d.SplitCounts,
		Entry: func(context.Context, string) (map[string]string, error) {
			return map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions"}, nil
		},
		Held: func(_ context.Context, name string) (bool, string) { return name == held, "no room" }}
	for _, step := range []struct{ held, want string }{{"", "work"}, {"work", "b"}, {"work", "c"}, {"", "b"}, {"", "c"}} {
		held = step.held
		a, err := s.Create(ctx, owner, records.NewTask{Title: "draw", Done: "ok", Agent: "worker", Tier: "work"})
		if err != nil || a.AssignedTier() != step.want {
			t.Fatal(step, a, err)
		}
	}
	rows, err := s.SplitReport(ctx, owner, time.Time{})
	if err != nil || len(rows) != 3 || rows[0].Side != "b" || rows[0].Tasks != 2 || rows[1].Side != "c" || rows[1].Tasks != 2 || rows[2].Tasks != 1 {
		t.Fatal(rows, err)
	}
}
