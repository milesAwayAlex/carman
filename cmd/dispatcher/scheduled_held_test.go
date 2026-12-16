package main

import (
	"context"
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
)

// TestR2ATicksRoutineKnowsItsSchedulesNextRun (ADR new-scheduled-held): a
// lifecycle tick's routine waits to start until its start_by or its
// schedule's next run, whichever is first; the starter reads the next run
// from the schedule its task's ID names, and none for any other task.
func TestR2ATicksRoutineKnowsItsSchedulesNextRun(t *testing.T) {
	ss, err := parseSchedules(`[{"name":"assistant","class":"agent-assistant","cron":"0 14 * * *","startWithin":"12h","lifecycle":"assistant","routines":["newsletter"]},
		{"name":"hourly","class":"agent-assistant","cron":"5 * * * *","lifecycle":"assistant","routines":["inbox"]}]`)
	if err != nil {
		t.Fatal(err)
	}
	tick := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	if got := nextTick(ss, dispatch.ScheduledTaskID("assistant", tick)); !got.Equal(tick.Add(24 * time.Hour)) {
		t.Errorf("the daily schedule's next run: %v", got)
	}
	if got := nextTick(ss, dispatch.ScheduledTaskID("hourly", time.Date(2026, 12, 16, 14, 5, 0, 0, time.UTC))); !got.Equal(time.Date(2026, 12, 16, 15, 5, 0, 0, time.UTC)) {
		t.Errorf("the hourly schedule's next run: %v", got)
	}
	// An interval's schedule, and a name with an @ of its own.
	ss = append(ss, dispatch.Schedule{Name: "every@10m", Interval: 10 * time.Minute})
	if got := nextTick(ss, dispatch.ScheduledTaskID("every@10m", tick)); !got.Equal(tick.Add(10 * time.Minute)) {
		t.Errorf("the interval schedule's next run: %v", got)
	}
	for _, id := range []string{"lifecycle-start/x", "gone@2026-12-16T14:00:00Z", "assistant@not-a-time"} {
		if got := nextTick(ss, id); !got.IsZero() {
			t.Errorf("%s: next run %v; want none known", id, got)
		}
	}
}

// TestR2AQueuedItemHeldBeforeItStartsIsNotFailed (ADR new-scheduled-held):
// an item of the owner's queue is no schedule's run and has no time to
// start by. Its lifecycle task has no deadline (none was given), so a
// session the platform holds from starting (here, for disk) for a day
// costs it nothing: the item stays started, its task open and not
// stalled, until the session starts and its task finishes.
func TestR2AQueuedItemHeldBeforeItStartsIsNotFailed(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "general", Share: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "general", Title: "write the digest"}); err != nil {
		t.Fatal(err)
	}
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"assistant": true}}}
	mem := records.NewMemory()
	mem.Now = now
	rec := &records.Service{Store: mem, Now: now}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	statuses := map[string]message.Status{}
	var task records.Task
	q := &queueRunner{cfg: queueConfig{Agent: "assistant", Running: 1}, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: func(context.Context, string) (bool, string) { return false, "" },
		task: w.taskOfMessage, cancel: w.cancelTask,
		send: func(ctx context.Context, id, to, body string, o message.SendOptions) error {
			statuses[id] = message.Status{Message: message.Message{ID: id}}
			_, tid, err := w.FromMessage(ctx, message.Message{ID: id, From: message.Owner, To: "agent/" + to, Body: body}, to)
			task, _, _ = rec.Task(ctx, tid)
			return err
		},
		status: func(_ context.Context, id string) (message.Status, error) { return statuses[id], nil }}
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if task.ID == "" || len(task.Sessions) != 1 || !task.Deadline.IsZero() || task.RunFor != 0 {
		t.Fatalf("the item's task: %+v; want one session, no deadline", task)
	}
	held := l.now
	if _, err := rec.SessionEvent(ctx, task.Sessions[0], "disk.waiting", nil, func(x *records.Session) error { x.DiskSince = held; return nil }); err != nil {
		t.Fatal(err)
	}
	l.now = l.now.Add(24 * time.Hour)
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	v, _ := list.View(ctx, owner)
	it := v.Streams[0].Items[0]
	tk, _, _ := w.taskOfMessage(ctx, task.Message)
	if it.State != budget.Started || tk.State != records.Open || tk.Stalled {
		t.Errorf("a day held for disk: item %s (%s), task %s, stalled %v; want started, open, not stalled", it.State, it.Note, tk.State, tk.Stalled)
	}
	if strings.Contains(it.Note, "failed") {
		t.Errorf("the item's note: %q", it.Note)
	}
}

// TestR10ARoutineNotBegunShowsItsTimeFromItsStart: task show says of a
// schedule's routine whose session has not started what time it will
// have from its start, in place of a deadline it does not have yet.
func TestR10ARoutineNotBegunShowsItsTimeFromItsStart(t *testing.T) {
	now := time.Date(2026, 12, 16, 16, 25, 0, 0, time.UTC)
	held := records.Session{ID: "e0117ffc-0000", Seq: 1, Tier: records.TierPod, Activity: records.NoHarn, DiskSince: now.Add(-145 * time.Minute)}
	task := records.Task{ID: "tr-x-newsletter", Title: "the routine newsletter", State: records.Open, Agent: "assistant", Created: now.Add(-145 * time.Minute),
		Routine: "newsletter", RunFor: 130 * time.Minute}
	var out strings.Builder
	printShown(&out, records.Shown{Node: records.Node{Task: task, Latest: &held}, Sessions: []records.Session{held}}, now)
	if !strings.Contains(out.String(), "; 2h10m0s from its session's start") || strings.Contains(out.String(), "deadline") {
		t.Errorf("task show:\n%s", out.String())
	}
	task.Deadline = now.Add(time.Hour)
	out.Reset()
	printShown(&out, records.Shown{Node: records.Node{Task: task, Latest: &held}, Sessions: []records.Session{held}}, now)
	if !strings.Contains(out.String(), "; deadline 2026-12-16T17:25:00Z") {
		t.Errorf("begun, task show:\n%s", out.String())
	}
}
