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

// R7 (ADR 0118): with an attended agent, its conversations' pods have a
// pool of their own, six unless the chart says otherwise, with their own
// grace and deadline; a value that is no number or duration fails.
func TestR7AttendedPool(t *testing.T) {
	env := map[string]string{"DISPATCHER_LIFECYCLE_AGENTS": "builder,aide", "DISPATCHER_ATTENDED_AGENTS": `{"aide":[]}`}
	get := func(k string) string { return env[k] }
	w, err := sessionRunningOf(get)
	if err != nil {
		t.Fatal(err)
	}
	if p := w.pools(); p[runner.Pool] != 6 || p[runner.PoolAttended] != 6 || len(p) != 2 {
		t.Errorf("pools %v, want sessions and attended: 6", p)
	}
	env["DISPATCHER_ATTENDED_MAX_RUNNING"], env["DISPATCHER_ATTENDED_GRACE"], env["DISPATCHER_ATTENDED_POD_DEADLINE"] = "3", "10m", "24h"
	if w, err = sessionRunningOf(get); err != nil || w.pools()[runner.PoolAttended] != 3 || w.cfg.AttendedGrace != 10*time.Minute || w.cfg.AttendedPodDeadline != 24*time.Hour {
		t.Errorf("from the chart: %+v (%v)", w.cfg, err)
	}
	// A message's wake of a conversation is placed in its pool (review C6).
	rec := &records.Service{Store: records.NewMemory()}
	if err := rec.Store.Update(context.Background(), func(tx records.Tx) error {
		return tx.PutSession(records.Session{ID: "s-conv", Task: "t1", Agent: "aide", Profile: records.Profile{Attended: true}})
	}); err != nil {
		t.Fatal(err)
	}
	w.records.Store(rec)
	if pool, timeout := w.Place(context.Background(), "s-conv", map[string]string{}); pool != runner.PoolAttended || timeout < 24*time.Hour {
		t.Errorf("a conversation's wake: %q, %v", pool, timeout)
	}
	if pool, _ := w.Place(context.Background(), "s-other", map[string]string{}); pool != runner.Pool {
		t.Errorf("another session's wake: %q", pool)
	}
	for k, bad := range map[string]string{"DISPATCHER_ATTENDED_MAX_RUNNING": "0", "DISPATCHER_ATTENDED_GRACE": "ten", "DISPATCHER_ATTENDED_POD_DEADLINE": "0s"} {
		was := env[k]
		env[k] = bad
		if _, err := sessionRunningOf(get); err == nil {
			t.Errorf("%s=%s is taken", k, bad)
		}
		env[k] = was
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

// TestR2AQueuedItemTakesItsTasksFinish (ADR 0079, 0099): an item sent to
// a lifecycle agent is done with the first line its task finished with,
// not with the words its first turn ended on (a reply to a hook's
// reminder), and not before the task is finished; a later answer of the
// same task changes nothing. A task that fails fails its item; one that
// stalls unfinished after an answer fails it too, so that its slot is not
// held for ever; and an item put back or dropped while its task is open
// cancels the task, so that it does not run twice at once.
func TestR2AQueuedItemTakesItsTasksFinish(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "general", Share: 1}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"review the work", "a task that fails", "a task that stalls", "put back", "dropped"} {
		if _, err := list.Change(ctx, owner, budget.Change{Priority: "general", Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"assistant": true}}}
	mem := records.NewMemory()
	mem.Now = now
	rec := &records.Service{Store: mem, Now: now}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	statuses := map[string]message.Status{}
	var bodies []string
	var tasks []records.Task
	q := &queueRunner{cfg: queueConfig{Agent: "assistant", Running: 5}, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: func(context.Context, string) (bool, string) { return false, "" },
		task: w.taskOfMessage, cancel: w.cancelTask,
		send: func(ctx context.Context, id, to, body string, o message.SendOptions) error {
			bodies = append(bodies, body)
			statuses[id] = message.Status{Message: message.Message{ID: id}}
			_, tid, err := w.FromMessage(ctx, message.Message{ID: id, From: message.Owner, To: "agent/" + to, Body: body}, to)
			tk, _, _ := rec.Task(ctx, tid)
			tasks = append(tasks, tk)
			return err
		},
		status: func(_ context.Context, id string) (message.Status, error) { return statuses[id], nil }}
	pass := func(after time.Duration) {
		t.Helper()
		l.now = l.now.Add(after)
		if err := q.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	items := func() string {
		v, _ := list.View(ctx, owner)
		var out []string
		for _, it := range append(v.Streams[0].Items, v.Streams[0].Recent...) {
			out = append(out, it.ID+"="+it.State+":"+it.Note)
		}
		return strings.Join(out, " | ")
	}
	answer := func(tk records.Task, body string) {
		st := statuses[tk.Message]
		st.Answers = append(st.Answers, message.Message{ID: "a" + tk.Message, Answers: tk.Message, Body: body, Sent: l.now})
		statuses[tk.Message] = st
	}
	finish := func(tk records.Task, state, first string) {
		t.Helper()
		if _, err := rec.Finish(ctx, message.Caller{Agent: "assistant", Pod: "p"}, tk.Sessions[0], tk.ID, state, records.Result{First: first}); err != nil {
			t.Fatal(err)
		}
	}
	list.Stopping = q.Stopping
	pass(0)
	if len(tasks) != 5 || !strings.Contains(bodies[0], "The first line you finish its task with is what his list shows") {
		t.Fatalf("sent %d, made tasks %+v; the words: %q", len(bodies), tasks, bodies)
	}
	if got := items(); !strings.Contains(got, "general-1=started:on the agent's own model; waits for task "+tasks[0].ID+" to finish") {
		t.Fatalf("what the list says of a running item: %s", got)
	}
	// The first turn ends on a reply to the Stop hook's reminder: the item
	// is not done by it, a minute on or ten.
	answer(tasks[0], "The memory entry about Go's test cache does not change the result.")
	answer(tasks[2], "Waiting on the build.\nmore")
	pass(2 * time.Minute)
	pass(10 * time.Minute)
	if got := items(); !strings.Contains(got, "general-1=started:") || !strings.Contains(got, "general-3=started:") {
		t.Fatalf("before the tasks finished: %s", got)
	}
	// Put back and dropped while their tasks are open: each task is
	// cancelled, and the item put back runs again on a task of its own.
	for _, c := range []budget.Change{{ID: "general-4", State: budget.Waiting}, {ID: "general-5", State: budget.Dropped}} {
		if _, err := list.Change(ctx, owner, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int{3, 4} {
		if tk, _, _ := rec.Task(ctx, tasks[i].ID); tk.State != records.Cancelled || !strings.Contains(tk.Result.First, "item general-") {
			t.Errorf("the task of an item put back or dropped: %s %+v", tk.State, tk.Result)
		}
	}
	pass(10 * time.Second)
	if len(tasks) != 6 || tasks[5].ID == tasks[3].ID {
		t.Errorf("the item put back was not started again on a new task: %d tasks", len(tasks))
	}
	// Two hours with nothing happening to it, after an answer: failed.
	l.now = l.now.Add(2 * time.Hour)
	answer(tasks[0], "Still at it.")
	finish(tasks[0], records.Done, "Review done: 1 must-fix, 1 should-fix, 4 nits.")
	answer(tasks[0], "The memory entry about Go's test cache does not change the result.")
	finish(tasks[1], records.Failed, "The repository could not be cloned.")
	pass(10 * time.Second)
	// A later turn of the finished task answers again: nothing changes.
	answer(tasks[0], "A reminder I had set: nothing left to do.")
	pass(2 * time.Minute)
	got := items()
	if !strings.Contains(got, "general-1=done:Review done: 1 must-fix, 1 should-fix, 4 nits.") ||
		!strings.Contains(got, "general-2=failed:its task failed, saying: The repository could not be cloned.") || strings.Contains(got, "memory entry") ||
		!strings.Contains(got, "general-3=failed:its task "+tasks[2].ID+" stalled unfinished (nothing for 2h); its last answer: Waiting on the build.") {
		t.Fatalf("after the tasks finished: %s", got)
	}
	// The stalled item's task is not left open behind it.
	if tk, _, _ := rec.Task(ctx, tasks[2].ID); tk.State != records.Cancelled || !strings.Contains(tk.Result.First, "item general-3 failed") {
		t.Errorf("the stalled item's task: %s %+v", tk.State, tk.Result)
	}
}

// TestR2AQueuedItemGoesToTheAgentItNames (ADR 0117): an item that names
// one of the queue's agents is sent there, and one that names none to the
// queue's own. Each is recorded with the agent it went to; one sent to a
// lifecycle agent is its task, made with the item's budget, which the
// queue waits on, and one sent to a job agent is not. An item for an agent
// the queue no longer sends to waits, saying why, and is not sent. Put
// back, the lead's item's task is cancelled; the job agent's has none.
func TestR2AQueuedItemGoesToTheAgentItNames(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now, QueueAgent: "builder", QueueAgents: []string{"builder", "lead", "spare"}}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "general", Share: 1}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []budget.Change{
		{Priority: "general", Title: "for the default"},
		{Priority: "general", Title: "for the lead", Agent: "lead", Budget: 5_000_000},
		{Priority: "general", Title: "for one taken off", Agent: "spare"},
	} {
		if _, err := list.Change(ctx, owner, ch); err != nil {
			t.Fatal(err)
		}
	}
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"lead": true}}}
	mem := records.NewMemory()
	mem.Now = now
	rec := &records.Service{Store: mem, Now: now}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	statuses := map[string]message.Status{}
	sentTo := map[string]string{}
	var tasks []records.Task
	cfg, _, err := parseQueue(`{"agent":"builder","agents":["lead"],"running":5}`, nil)
	if err != nil || strings.Join(cfg.Agents, ",") != "builder,lead" {
		t.Fatalf("the queue's agents: %+v %v", cfg.Agents, err)
	}
	list.QueueAgents = cfg.Agents // spare is taken off after it was named
	var cancelled []string
	q := &queueRunner{cfg: cfg, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: func(context.Context, string) (bool, string) { return false, "" },
		task: w.taskOfMessage, lifecycle: w.cfg.Runs,
		cancel: func(ctx context.Context, id, why string) error {
			cancelled = append(cancelled, id)
			return w.cancelTask(ctx, id, why)
		},
		send: func(ctx context.Context, id, to, body string, o message.SendOptions) error {
			sentTo[id] = to
			statuses[id] = message.Status{Message: message.Message{ID: id}}
			if to != "lead" {
				return nil
			}
			_, tid, err := w.FromMessage(ctx, message.Message{ID: id, From: message.Owner, To: "agent/" + to, Body: body, Budget: o.Budget}, to)
			tk, _, _ := rec.Task(ctx, tid)
			tasks = append(tasks, tk)
			return err
		},
		status: func(_ context.Context, id string) (message.Status, error) { return statuses[id], nil }}
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sentTo) != 2 || len(tasks) != 1 || tasks[0].Agent != "lead" || tasks[0].Budget != 5_000_000 {
		t.Fatalf("sent %v; tasks %+v", sentTo, tasks)
	}
	v, _ := list.View(ctx, owner)
	got := map[string]budget.Item{}
	for _, it := range append(v.Streams[0].Items, v.Streams[0].Recent...) {
		got[it.Title] = it
	}
	if it := got["for the default"]; it.State != budget.Started || it.Agent != "" || it.SentTo != "builder" || strings.Contains(it.Note, "waits for task") {
		t.Errorf("the default's item: %+v", it)
	}
	if it := got["for the lead"]; it.State != budget.Started || it.Agent != "lead" || it.SentTo != "lead" || !strings.Contains(it.Note, "waits for task "+tasks[0].ID) {
		t.Errorf("the lead's item: %+v", it)
	}
	if it := got["for one taken off"]; it.State != budget.Waiting || !strings.Contains(q.Held(ctx, it), "does not send items to agent spare now (queue.agents: builder, lead)") {
		t.Errorf("the item for an agent taken off: %+v, held: %s", it, q.Held(ctx, it))
	}
	started, _ := q.started(ctx)
	for _, s := range started {
		if s.Agent != sentTo[s.Message] {
			t.Errorf("queue.started says %s for a message sent to %s", s.Agent, sentTo[s.Message])
		}
	}
	// The lead's item waits on its task, and ends with it.
	if _, err := rec.Finish(ctx, message.Caller{Agent: "lead", Pod: "p"}, tasks[0].Sessions[0], tasks[0].ID, records.Done, records.Result{First: "Led."}); err != nil {
		t.Fatal(err)
	}
	l.now = l.now.Add(time.Minute)
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	v, _ = list.View(ctx, owner)
	for _, it := range append(v.Streams[0].Items, v.Streams[0].Recent...) {
		if it.Title == "for the lead" && (it.State != budget.Done || it.Note != "Led.") {
			t.Errorf("the lead's item after its task finished: %+v", it)
		}
		if it.Title == "for the default" && it.State != budget.Started {
			t.Errorf("the default's item, whose run has not answered: %+v", it)
		}
	}
	// Put back to wait: the lead's item's open task is cancelled, and the
	// job agent's item has no task to cancel.
	list.Stopping = q.Stopping
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "general", Title: "lead again", Agent: "lead"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || len(cancelled) != 0 {
		t.Fatalf("the second lead item: tasks %d, cancelled %v", len(tasks), cancelled)
	}
	v, _ = list.View(ctx, owner)
	for _, it := range v.Streams[0].Items {
		if it.State != budget.Started {
			continue
		}
		if _, err := list.Change(ctx, owner, budget.Change{ID: it.ID, State: budget.Waiting}); err != nil {
			t.Fatalf("putting %s back: %v", it.ID, err)
		}
	}
	if len(cancelled) != 1 || cancelled[0] != tasks[1].ID {
		t.Errorf("put back, the tasks cancelled: %v; want only the lead's %s", cancelled, tasks[1].ID)
	}
	if tk, _, _ := rec.Task(ctx, tasks[1].ID); tk.State != records.Cancelled {
		t.Errorf("the lead's item's task, put back: %s", tk.State)
	}
}

// TestR2AMessagesTaskIsGivenByWhoAskedForIt (ADR 0117): another agent's
// message makes a task under its grant, made by that agent on the owner's
// behalf, or is refused as forbidden, which the router does not try
// again; a queue item an agent added makes the owner's task, which says
// who added it; a vouched brief makes one as before.
func TestR2AMessagesTaskIsGivenByWhoAskedForIt(t *testing.T) {
	ctx := context.Background()
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"lead": true}}}
	rec := &records.Service{Store: records.NewMemory(), Creators: map[string]budget.Grant{"desk": {Items: 1, Budget: 8_000_000}},
		Writers: map[string][]string{"lead": {"desk", "trial"}}}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	desks := message.Message{ID: "1209-0100-000001", From: "session/sess-d", Agent: "desk", To: "agent/lead", Body: "Lead this"}
	_, id, err := w.FromMessage(ctx, desks, "lead")
	if err != nil {
		t.Fatal(err)
	}
	tk, _, _ := rec.Task(ctx, id)
	if tk.Creator != "agent/desk" || tk.CreatorSession != "sess-d" || tk.OnBehalf != message.Owner || tk.Budget != 8_000_000 {
		t.Errorf("the desk's message's task: %+v", tk)
	}
	for _, m := range []message.Message{
		{ID: "1209-0100-000002", From: "session/sess-d", Agent: "desk", To: "agent/lead", Body: "past its count"},
		{ID: "1209-0100-000003", From: "session/sess-a", Agent: "trial", To: "agent/lead", Body: "no grant"},
	} {
		if _, _, err := w.FromMessage(ctx, m, "lead"); !errors.Is(err, message.ErrForbidden) || errors.Is(err, message.ErrRetry) {
			t.Errorf("%s: %v; want forbidden, for good", m.Body, err)
		}
	}
	item := message.Message{ID: "1209-0100-000004", From: message.Owner, To: "agent/lead", Body: "an item", AddedBy: "desk", AddedSession: "sess-q"}
	if _, id, err = w.FromMessage(ctx, item, "lead"); err != nil {
		t.Fatal(err)
	}
	if tk, _, _ := rec.Task(ctx, id); tk.Creator != message.Owner || tk.AddedBy != "agent/desk" || tk.AddedSession != "sess-q" {
		t.Errorf("an item's task: %+v", tk)
	}
	brief := message.Message{ID: "1209-0100-000005", From: "session/sess-a", Agent: "trial", To: "agent/lead", Body: "a brief", Vouched: true}
	if _, id, err = w.FromMessage(ctx, brief, "lead"); err != nil {
		t.Fatalf("a vouched brief: %v", err)
	}
	if tk, _, _ := rec.Task(ctx, id); tk.Creator != "session/sess-a" || tk.OnBehalf != "" {
		t.Errorf("a vouched brief's task: %+v", tk)
	}
}
