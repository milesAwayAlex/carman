package pgxdispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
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
	s := &records.Service{Store: inst.Lifecycle(), Grace: time.Millisecond}
	s.Starter = lifeStarter{s}
	return s, inst
}

// The records on Postgres: a tree, its rules, a session's events, and a
// change that fails leaving nothing (ADR new-session-lifecycle).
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
	kid, err := s.Create(ctx, me, records.NewTask{Title: "kid", Done: "d", Session: root.Sessions[0], Budget: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if kid.Parent != root.ID || kid.Budget != 1000 || kid.Depth != 2 {
		t.Fatalf("kid: %+v", kid)
	}
	if err := s.Observe(ctx, map[string]records.Seen{kid.Sessions[0]: {Last: time.Now(), Prompt: 200000, Weighted: 400}}); err != nil {
		t.Fatal(err)
	}
	kid2, err := s.Create(ctx, me, records.NewTask{Title: "kid2", Done: "d", Session: root.Sessions[0]})
	if err != nil || kid2.Budget != 600 {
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
	// A session's change and its event, or neither.
	id := root.Sessions[0]
	if _, err := s.SessionEvent(ctx, id, "hot", nil, func(x *records.Session) error { x.Tier = records.TierHot; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionEvent(ctx, id, "cold", nil, func(x *records.Session) error { x.Tier = records.TierCold; return errors.New("no") }); err == nil {
		t.Fatal("a failing change")
	}
	hot, err := s.Sessions(ctx, records.SessionFilter{Tier: records.TierHot})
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
	if err != nil || len(trees) != 1 || trees[0].ChildrenTotal != 2 || trees[0].TreeUsage != 400 {
		t.Fatalf("tree: %+v %v", trees, err)
	}
	open, err := s.Tree(ctx, owner, time.Time{})
	if err != nil || len(open) != 0 {
		t.Fatalf("open trees: %+v %v", open, err)
	}
}
