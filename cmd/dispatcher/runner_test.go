package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// M2: the sessions' pods are counted in a pool of their own, six unless
// the chart says otherwise.
func TestM2SessionPodsPool(t *testing.T) {
	env := map[string]string{"DISPATCHER_LIFECYCLE_AGENTS": "builder"}
	get := func(k string) string { return env[k] }
	w, err := sessionRunningOf(get)
	if err != nil {
		t.Fatal(err)
	}
	if p := w.pools(); p[runner.Pool] != 6 || len(p) != 1 {
		t.Errorf("pools %v, want sessions: 6", p)
	}
	env["DISPATCHER_SESSION_MAX_RUNNING"] = "5"
	if w, err = sessionRunningOf(get); err != nil || w.pools()[runner.Pool] != 5 {
		t.Errorf("pools %v (%v), want sessions: 5", w.pools(), err)
	}
	env["DISPATCHER_SESSION_MAX_RUNNING"] = "0"
	if _, err := sessionRunningOf(get); err == nil {
		t.Error("a limit of none is taken")
	}
	if (*sessionRunning)(nil).pools() != nil {
		t.Error("pools with no lifecycle agent")
	}
}

// fakeBegin starts a task's session in the records, as the runner would.
type fakeBegin struct {
	rec   *records.Service
	calls int
}

func (f *fakeBegin) Begin(ctx context.Context, task string) (records.Session, error) {
	f.calls++
	t, _, err := f.rec.Task(ctx, task)
	if err != nil {
		return records.Session{}, err
	}
	if len(t.Sessions) > 0 {
		s, _, err := f.rec.Session(ctx, t.Sessions[len(t.Sessions)-1])
		return s, err
	}
	return f.rec.StartSession(ctx, task, records.Profile{Model: "m"})
}

// S2: a message to a lifecycle agent is made a task once, however often it
// is routed (a restart between making it and marking it delivered), with
// one wake for the message; before the records are there, the error is
// one the router tries again.
func TestS2TaskOfAMessageIsMadeOnce(t *testing.T) {
	ctx := context.Background()
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"builder": true}}}
	m := message.Message{ID: "1205-0900-abcdef", From: message.Owner, To: "agent/builder", Body: "Fix the thing\nin detail"}
	if _, _, err := w.FromMessage(ctx, m, "builder"); !errors.Is(err, message.ErrRetry) {
		t.Fatalf("before the records are there: %v, want one to try again", err)
	}
	if err := w.Wakeable(ctx, "s1"); !errors.Is(err, message.ErrRetry) {
		t.Fatalf("Wakeable before the records are there: %v, want one to try again", err)
	}
	// A dispatcher that will run no sessions (no cluster) refuses for good.
	none := &sessionRunning{cfg: w.cfg}
	if r := none.wire(ctx, nil, nil, nil, nil, slog.Default()); r != nil {
		t.Fatal("a runner with no records or cluster")
	}
	if _, _, err := none.FromMessage(ctx, m, "builder"); err == nil || errors.Is(err, message.ErrRetry) {
		t.Fatalf("with no runner to come: %v, want a final refusal", err)
	}

	rec := &records.Service{Store: records.NewMemory()}
	begin := &fakeBegin{rec: rec}
	rec.Starter = begin
	w.records.Store(rec)
	s1, t1, err := w.FromMessage(ctx, m, "builder")
	if err != nil {
		t.Fatal(err)
	}
	s2, t2, err := w.FromMessage(ctx, m, "builder")
	if err != nil {
		t.Fatal(err)
	}
	if s1 != s2 || t1 != t2 || t1 != TaskOfMessage(m.ID) {
		t.Errorf("routed twice: %s %s, then %s %s", s1, t1, s2, t2)
	}
	tasks, _ := rec.Tasks(ctx, records.TaskFilter{})
	if len(tasks) != 1 {
		t.Errorf("%d tasks made of one message", len(tasks))
	}
	s, _, _ := rec.Session(ctx, s1)
	if len(s.Wakes) != 1 || s.Wakes[0].Ref != m.ID {
		t.Errorf("wakes %+v, want the message once", s.Wakes)
	}
	// Another sender's task cannot be had by naming its id.
	if _, _, err := w.FromMessage(ctx, message.Message{ID: m.ID, From: "agent/other", Body: "x"}, "builder"); err == nil {
		t.Error("a task of another creator's message was given")
	}
}

// R6 (ADR 0101): the router's follow-up is told whether the
// message is an answer: another agent's answer to a session whose task
// finished does not resume it (it waits with the session), a new message
// does, and the task stays finished.
func TestR6AnAnswerIsNoFollowUpThroughTheRouter(t *testing.T) {
	ctx := context.Background()
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"builder": true}}}
	rec := &records.Service{Store: records.NewMemory()}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	tk, err := rec.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "t", Done: "d", Agent: "builder"})
	if err != nil {
		t.Fatal(err)
	}
	sid := tk.Sessions[0]
	if _, err := rec.Finish(ctx, message.Caller{Agent: "builder", Pod: "p"}, sid, tk.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	answer := message.Message{ID: "a1", From: "agent/director", To: message.SessionAddress(sid), Answers: "q1", Body: "thanks"}
	if _, ok, err := w.FollowUp(ctx, sid, answer); ok || err == nil || errors.Is(err, message.ErrRetry) || !strings.Contains(err.Error(), "an answer does not resume") {
		t.Fatalf("an answer: %v %v", ok, err)
	}
	answer.ID, answer.Answers = "m1", ""
	if to, ok, err := w.FollowUp(ctx, sid, answer); !ok || err != nil || to != sid {
		t.Fatalf("a new message: %q %v %v", to, ok, err)
	}
	if got, _, _ := rec.Task(ctx, tk.ID); got.State != records.Done {
		t.Fatalf("the task after a follow-up: %+v", got)
	}
}

// TestR7AQueuedItemsTierBecomesItsTask (ADR 0106): a message the
// queue sends for an item of a tier carries the tier's model, resolved,
// with the tier's name; the task made of it for a lifecycle agent is on
// that model and effort and records the tier asked.
func TestR7AQueuedItemsTierBecomesItsTask(t *testing.T) {
	ctx := context.Background()
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"assistant": true}}}
	rec := &records.Service{Store: records.NewMemory(), Tiers: modeltier.Set{"work": {Model: "claude-opus-5-5", Effort: "high"}}}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	m := message.Message{ID: "1207-0300-abcdef", From: message.Owner, To: "agent/assistant", Body: "From the owner's queue, item work-1",
		Model: "claude-opus-5-5", Effort: "high", Tier: "work"}
	_, id, err := w.FromMessage(ctx, m, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	tk, _, _ := rec.Task(ctx, id)
	if tk.Model != "claude-opus-5-5" || tk.Effort != "high" || tk.TierAsked != "work" {
		t.Fatalf("the task: model %q, effort %q, tier %q", tk.Model, tk.Effort, tk.TierAsked)
	}
	// The tier changed after the item was made: the item keeps the model
	// and effort it was given (ADR 0106), and starts.
	rec.Tiers = modeltier.Set{"work": {Model: "claude-sonnet-5-5", Effort: "medium"}}
	m.ID = "1207-0301-abcdef"
	if _, id, err = w.FromMessage(ctx, m, "assistant"); err != nil {
		t.Fatalf("an item made before its tier changed: %v", err)
	}
	if tk, _, _ = rec.Task(ctx, id); tk.Model != "claude-opus-5-5" || tk.Effort != "high" || tk.TierAsked != "work" {
		t.Fatalf("an item made before its tier changed: model %q, effort %q, tier %q", tk.Model, tk.Effort, tk.TierAsked)
	}
	// Its tier gone since: the same.
	rec.Tiers = modeltier.Set{"hard": {Model: "claude-fable-5-2", Effort: "high"}}
	m.ID = "1207-0302-abcdef"
	if _, id, err = w.FromMessage(ctx, m, "assistant"); err != nil {
		t.Fatalf("an item whose tier is gone: %v", err)
	}
	if tk, _, _ = rec.Task(ctx, id); tk.Model != "claude-opus-5-5" || tk.TierAsked != "work" {
		t.Fatalf("an item whose tier is gone: model %q, tier %q", tk.Model, tk.TierAsked)
	}
	// Asked of the dispatcher's API, a tier and another model is still
	// refused, and so is a tier it does not know.
	if _, err := rec.CreateAs(ctx, message.Owner, "", records.NewTask{Title: "x", Agent: "assistant", Model: "claude-opus-5-5", Tier: "hard"}); !errors.Is(err, records.ErrInvalid) {
		t.Fatalf("a tier and another model: %v", err)
	}
	if _, err := rec.CreateAs(ctx, message.Owner, "", records.NewTask{Title: "x", Agent: "assistant", Tier: "work"}); !errors.Is(err, records.ErrInvalid) {
		t.Fatalf("a tier not known: %v", err)
	}
}

// TestR4AQueuedItemsScopeBecomesItsTasks (ADR 0111): the
// queue sends an item's scope with it, and the task made of it for a
// lifecycle agent records it, for its sessions' CMEM_SCOPE.
func TestR4AQueuedItemsScopeBecomesItsTasks(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "work", Title: "fix the rounding", Scope: "repo:github.com/acme/billing"}); err != nil {
		t.Fatal(err)
	}
	var sends []message.SendOptions
	q := &queueRunner{cfg: queueConfig{Agent: "assistant", Running: 1}, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: func(context.Context, string) (bool, string) { return false, "" },
		send: func(_ context.Context, _, _, _ string, o message.SendOptions) error {
			sends = append(sends, o)
			return nil
		},
		status: func(context.Context, string) (message.Status, error) { return message.Status{}, nil }}
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sends) != 1 || sends[0].Scope != "repo:github.com/acme/billing" {
		t.Fatalf("sent %+v", sends)
	}

	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"assistant": true}}}
	rec := &records.Service{Store: records.NewMemory()}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	m := message.Message{ID: "1208-0600-abcdef", From: message.Owner, To: "agent/assistant", Body: "From the owner's queue, item work-1", Scope: sends[0].Scope}
	_, id, err := w.FromMessage(ctx, m, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if tk, _, _ := rec.Task(ctx, id); tk.Scope != "repo:github.com/acme/billing" {
		t.Fatalf("the task's scope: %q", tk.Scope)
	}
}
