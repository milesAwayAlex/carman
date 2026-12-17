package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// scheduling is the reviving harness with the dispatcher's log of what
// ended a tick's attempts.
type scheduling struct {
	*reviving
	ended map[string]dispatch.Finished
}

// notRuns are the lifecycle.routine.not-run events in the records' log, by
// ID (the log keeps one of an ID).
func (h *scheduling) notRuns() map[string]records.NotRun {
	out := map[string]records.NotRun{}
	for _, e := range h.mem.Events() {
		if e.Type == records.RoutineNotRun {
			var n records.NotRun
			json.Unmarshal(e.Data, &n)
			out[e.ID] = n
		}
	}
	return out
}

func newScheduling(t *testing.T) *scheduling {
	h := &scheduling{reviving: newReviving(t), ended: map[string]dispatch.Finished{}}
	// The agent's template has a ladder of its own for one routine.
	cj := h.api.cronjobs["agent-builder"]
	c := asList(dig(cj, "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	c["env"] = append(asList(c["env"]), map[string]any{"name": "CMEM_ROUTINE_MODELS_DISTIL_NOTES", "value": "claude-fable-5-2,claude-opus-5-5"})
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		if e.Type != dispatch.TypeFinished {
			t.Errorf("the runner emitted %s; want only task.finished", e.Type)
		}
		if _, ok := h.ended[e.ID]; ok {
			return nil // the log keeps the first of an id
		}
		var f dispatch.Finished
		json.Unmarshal(e.Data, &f)
		h.ended[e.ID] = f
		return nil
	}
	return h
}

// begin starts a routine's session as the dispatcher does once nothing
// holds it: its start's task, submitted at its making, is started (the
// runner amends its Job), which begins the task's time.
func (h *scheduling) begin(t *testing.T, sid string) {
	t.Helper()
	for _, st := range h.submitted {
		if st.ID == "lifecycle-start/"+sid {
			if err := h.starter.Start(context.Background(), dispatch.Attempt{Task: st, Number: 1, Name: dispatch.AttemptName(st.ID, 1)}); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no start was submitted for session %s", sid)
}

func dig(m map[string]any, path ...string) any {
	var v any = m
	for _, p := range path {
		mm, _ := v.(map[string]any)
		v = mm[p]
	}
	return v
}

var tick = dispatch.TaskSpec{ID: "agent-builder@2026-12-06T10:17:00Z", Class: "agent-builder", AttemptTimeout: 40 * time.Minute}

func attempt(n int, wake *dispatch.Wake) dispatch.Attempt {
	return dispatch.Attempt{Task: tick, Number: n, Name: dispatch.AttemptName(tick.ID, n), Wake: wake}
}

var run2 = RoutineRun{Agent: "builder", Routines: []string{"tidy", "distil-notes"}, Budget: 3_000_000}

// R2: a schedule's tick for an agent under the lifecycle makes a task of
// each of its routines in turn, owner-made, its routine and tick on
// record, its budget the run's; the tick's attempt waits for each task's
// end, and ends done once all have.
func TestR2_ATickRunsItsRoutinesAsTasksInTurn(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	if err := h.runner.StartRoutines(ctx, attempt(1, nil), run2); err != nil {
		t.Fatal(err)
	}
	first := RoutineTask(tick.ID, "tidy")
	if first != "tr-agent-builder-2026-12-06t10-17-00z-tidy" {
		t.Errorf("the routine's task is %s", first)
	}
	task, ok, _ := h.records.Task(ctx, first)
	if !ok || task.Routine != "tidy" || task.Scheduled != tick.ID || task.Creator != "owner" || task.Budget != 3_000_000 ||
		task.Agent != "builder" || len(task.Sessions) != 1 || task.Done == "" || task.RunFor != 40*time.Minute || !task.Deadline.IsZero() {
		t.Fatalf("the first routine's task = %+v; want the tick's time to run from its start, no deadline before it", task)
	}
	s, _, _ := h.records.Session(ctx, task.Sessions[0])
	if s.Profile.Model != "claude-opus-5-5" {
		t.Errorf("tidy's session starts on %s; want the agent's ladder's first", s.Profile.Model)
	}
	f := h.ended[RoutineEvent(attempt(1, nil).Name)]
	if f.Outcome != dispatch.OutcomeWaiting || f.Wait == nil || f.Wait.Type != "lifecycle.task.finished" || f.Wait.Subject != first ||
		!f.Wait.Deadline.Equal(task.Created.Add(40*time.Minute)) {
		t.Fatalf("attempt 1 ended %+v; want waiting for its task's end, by its time to start (its own time: the tick has no start_by)", f)
	}
	// Its session starts five minutes on: the run's time begins then.
	h.now = h.now.Add(5 * time.Minute)
	h.begin(t, task.Sessions[0])
	task, _, _ = h.records.Task(ctx, first)
	if !task.Deadline.Equal(h.now.Add(40*time.Minute)) || !task.DeadlineFrom.Equal(h.now) {
		t.Fatalf("begun: deadline %v from %v; want 40m from its start", task.Deadline, task.DeadlineFrom)
	}
	if _, ok, _ := h.records.Task(ctx, RoutineTask(tick.ID, "distil-notes")); ok {
		t.Fatal("the second routine's task was made before the first finished")
	}
	// Started again (a restart), it makes nothing more.
	if err := h.runner.StartRoutines(ctx, attempt(1, nil), run2); err != nil {
		t.Fatal(err)
	}
	if all, _ := h.records.Tasks(ctx, records.TaskFilter{}); len(all) != 1 {
		t.Errorf("%d tasks after a second start; want 1", len(all))
	}
	// Its pod finishes it; the wake makes the next, on its routine's own ladder.
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.now = h.now.Add(20 * time.Minute)
	reply := h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Finish: records.Done, Result: "## Report\n\nTidied three entries."}).(map[string]string)
	if reply["ended"] == "" {
		t.Errorf("the reply to the routine's end = %v; want that the session has ended", reply)
	}
	task, _, _ = h.records.Task(ctx, first)
	if task.State != records.Done || task.Result.First != "Report" || !strings.Contains(task.Result.Report, "Tidied three") {
		t.Fatalf("the finished task = %s %+v", task.State, task.Result)
	}
	wake := &dispatch.Wake{Wait: *f.Wait, Event: &dispatch.Event{Type: "lifecycle.task.finished", Subject: first}}
	if err := h.runner.StartRoutines(ctx, attempt(2, wake), run2); err != nil {
		t.Fatal(err)
	}
	second, ok, _ := h.records.Task(ctx, RoutineTask(tick.ID, "distil-notes"))
	if !ok || second.Routine != "distil-notes" {
		t.Fatalf("the second routine's task = %+v", second)
	}
	s, _, _ = h.records.Session(ctx, second.Sessions[0])
	if s.Profile.Model != "claude-fable-5-2" {
		t.Errorf("distil-notes's session starts on %s; want its own ladder's first", s.Profile.Model)
	}
	// The first ran 20 minutes of the run's 40: the second has the rest,
	// from its own start, and the same time to start.
	ran := task.Finished.Sub(task.DeadlineFrom)
	if f2 := h.ended[RoutineEvent(attempt(2, nil).Name)]; f2.Outcome != dispatch.OutcomeWaiting || f2.Wait.Subject != second.ID ||
		ran != 20*time.Minute || second.RunFor != 40*time.Minute-ran || !second.Deadline.IsZero() || !f2.Wait.Deadline.Equal(second.Created.Add(second.RunFor)) {
		t.Errorf("attempt 2 ended %+v, the second runs for %v (the first ran %v); want what is left of the run's time, from its start", f2, second.RunFor, ran)
	}
	if _, err := h.records.FinishAs(ctx, "dispatcher", second.ID, records.Done, records.Result{First: "distilled"}); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.StartRoutines(ctx, attempt(3, wake), run2); err != nil {
		t.Fatal(err)
	}
	if f3 := h.ended[RoutineEvent(attempt(3, nil).Name)]; f3.Outcome != dispatch.OutcomeDone {
		t.Errorf("attempt 3 ended %+v; want done", f3)
	}
}

// A routine that did not finish done fails the tick, and the routines
// after it still run, as run-routine ran them after one that failed.
func TestR2_ATickWithARoutineFailedFails(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	first := RoutineTask(tick.ID, "tidy")
	if _, err := h.records.FinishAs(ctx, "dispatcher", first, records.Failed, records.Result{First: "2 writes refused"}); err != nil {
		t.Fatal(err)
	}
	h.runner.StartRoutines(ctx, attempt(2, nil), run2)
	second := RoutineTask(tick.ID, "distil-notes")
	if _, ok, _ := h.records.Task(ctx, second); !ok {
		t.Fatal("the routine after a failed one was not run")
	}
	h.records.FinishAs(ctx, "dispatcher", second, records.Done, records.Result{First: "ok"})
	h.runner.StartRoutines(ctx, attempt(3, nil), run2)
	if f := h.ended[RoutineEvent(attempt(3, nil).Name)]; f.Outcome != dispatch.OutcomeFailed || !strings.Contains(f.Message, "tidy failed: 2 writes refused") {
		t.Errorf("the tick ended %+v; want failed, naming the routine", f)
	}
}

// Woken by its deadline, the tick fails as a Job past its deadline did, and
// the routine's task is finished failed (its pods ended), so nothing runs on.
func TestR2_ATickPastItsTimeFailsItsRoutine(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	first := RoutineTask(tick.ID, "tidy")
	f := h.ended[RoutineEvent(attempt(1, nil).Name)]
	task, _, _ := h.records.Task(ctx, first)
	h.begin(t, task.Sessions[0])
	task, _, _ = h.records.Task(ctx, first)
	h.now = task.Deadline.Add(15*time.Minute + time.Second)
	if err := h.runner.StartRoutines(ctx, attempt(2, &dispatch.Wake{Wait: *f.Wait}), run2); err != nil {
		t.Fatal(err)
	}
	task, _, _ = h.records.Task(ctx, first)
	if task.State != records.Failed || !strings.Contains(task.Result.First, "passed its time") {
		t.Errorf("the routine's task = %s %+v; want failed, past its time", task.State, task.Result)
	}
	if f2 := h.ended[RoutineEvent(attempt(2, nil).Name)]; f2.Outcome != dispatch.OutcomeFailed {
		t.Errorf("the tick ended %+v; want failed", f2)
	}
	if _, ok, _ := h.records.Task(ctx, RoutineTask(tick.ID, "distil-notes")); ok {
		t.Error("a routine was begun after the tick's time was over")
	}
}

// A routine held at its limit after its wrap-up and hand-over (ADR 0102)
// is left to the owner, who was told: the tick fails, the task stays held.
func TestR2_ATickPastItsTimeLeavesAHeldRoutineToTheOwner(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	first := RoutineTask(tick.ID, "tidy")
	f := h.ended[RoutineEvent(attempt(1, nil).Name)]
	if _, err := h.records.SetStateAs(ctx, "dispatcher", first, records.Escalated, "its budget is spent; the next starts with the hand-over when the owner lets it"); err != nil {
		t.Fatal(err)
	}
	h.now = f.Wait.Deadline.Add(time.Second)
	if err := h.runner.StartRoutines(ctx, attempt(2, &dispatch.Wake{Wait: *f.Wait}), run2); err != nil {
		t.Fatal(err)
	}
	task, _, _ := h.records.Task(ctx, first)
	if task.State != records.Escalated {
		t.Errorf("the held routine's task = %s %+v; want left escalated for the owner", task.State, task.Result)
	}
	if f2 := h.ended[RoutineEvent(attempt(2, nil).Name)]; f2.Outcome != dispatch.OutcomeFailed || !strings.Contains(f2.Message, "held for the owner") ||
		!strings.Contains(f2.Message, "distil-notes does not run in this tick") {
		t.Errorf("the tick ended %+v; want failed, the routine held for the owner", f2)
	}
}

// A routine that finished at the very end of the tick's time leaves the
// next one unbegun: no task, no pod, and the tick fails.
func TestR2_ATickPastItsTimeBeginsNoNextRoutine(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	first := RoutineTask(tick.ID, "tidy")
	f := h.ended[RoutineEvent(attempt(1, nil).Name)]
	task, _, _ := h.records.Task(ctx, first)
	h.begin(t, task.Sessions[0])
	task, _, _ = h.records.Task(ctx, first)
	h.now = task.Deadline.Add(time.Second)
	if _, err := h.records.FinishAs(ctx, "dispatcher", first, records.Done, records.Result{First: "tidied"}); err != nil {
		t.Fatal(err)
	}
	wake := &dispatch.Wake{Wait: *f.Wait, Event: &dispatch.Event{Type: "lifecycle.task.finished", Subject: first}}
	if err := h.runner.StartRoutines(ctx, attempt(2, wake), run2); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := h.records.Task(ctx, RoutineTask(tick.ID, "distil-notes")); ok {
		t.Error("the next routine was begun after the tick's time was over")
	}
	if f2 := h.ended[RoutineEvent(attempt(2, nil).Name)]; f2.Outcome != dispatch.OutcomeFailed || !strings.Contains(f2.Message, "before the routine distil-notes began") {
		t.Errorf("the tick ended %+v; want failed, the next routine unbegun", f2)
	}
}

// Only a routine's task is finished by its pod, and a routine's run that
// did not finish (its pod gone in the run) is finished failed, not woken
// to go on: the next tick runs it again.
func TestR6_ARoutinesTaskIsFinishedByItsPodOnly(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	plain := h.task("a change")
	h.pod("p0", plain.Sessions[0])
	h.report(t, "p0", Report{Session: plain.Sessions[0], Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if _, err := h.runner.Report(ctx, "builder", "p0", Report{Session: plain.Sessions[0], Kind: KindIdle, Finish: records.Done, Result: "x"}); !errors.Is(err, dispatch.ErrInvalid) {
		t.Errorf("a task that runs no routine finished by its pod: %v", err)
	}
	if _, err := h.runner.Report(ctx, "builder", "p0", Report{Session: plain.Sessions[0], Kind: KindIdle, Finish: "maybe"}); !errors.Is(err, dispatch.ErrInvalid) {
		t.Errorf("a finish that is neither done nor failed: %v", err)
	}

	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	task, _, _ := h.records.Task(ctx, RoutineTask(tick.ID, "tidy"))
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the routine's run"})
	if n := h.revive(t, 3*time.Minute); n != 1 {
		t.Fatalf("revived %d; want the routine's task finished", n)
	}
	task, _, _ = h.records.Task(ctx, task.ID)
	if task.State != records.Failed || !strings.Contains(task.Result.First, "did not finish") || len(h.told) != 0 {
		t.Errorf("task %s %+v, told %v; want failed and nobody woken", task.State, task.Result, h.told)
	}
}

// A routine's run that made a child and left it unsettled still finishes
// its task as it ended: the run is over, and the child is the
// reconciler's to cancel after the grace.
func TestR6_ARoutineThatLeftAChildStillFinishesItsTask(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, attempt(1, nil), run2)
	task, _, _ := h.records.Task(ctx, RoutineTask(tick.ID, "tidy"))
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn, Routine: "tidy"})
	if _, err := h.records.Create(ctx, message.Caller{Agent: "builder", Pod: "p1"}, records.NewTask{Title: "a side job", Done: "d", Parent: task.ID, Session: sid}); err != nil {
		t.Fatalf("the routine's session made no child: %v", err)
	}
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Finish: records.Done, Result: "Tidied."})
	task, _, _ = h.records.Task(ctx, task.ID)
	if task.State != records.Done {
		t.Errorf("task %s %+v; want done though a child is unsettled", task.State, task.Result)
	}
}

// A routine's run that ends after it was asked to hand over at its
// task's limit, without handing over, is not finished half-done: what it
// said is the dispatcher's hand-over, and the task is held for the owner
// (ADR 0102). With no such request it finishes as it ended.
func TestR6_ARoutineAskedAtItsLimitIsHeldNotFinished(t *testing.T) {
	for _, c := range []struct{ over, lifted bool }{{true, false}, {false, false}, {true, true}} {
		over := c.over && !c.lifted
		h := newScheduling(t)
		ctx := context.Background()
		h.runner.StartRoutines(ctx, attempt(1, nil), RoutineRun{Agent: "builder", Routines: []string{"tidy"}, Budget: 1000})
		task, _, _ := h.records.Task(ctx, RoutineTask(tick.ID, "tidy"))
		sid := task.Sessions[0]
		h.pod("p1", sid)
		h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
		h.report(t, "p1", Report{Session: sid, Kind: KindTurn, Routine: "tidy"})
		if c.over {
			if err := h.records.Observe(ctx, map[string]records.Seen{sid: {Agent: "builder", Last: h.now, Weighted: 1200}}); err != nil {
				t.Fatal(err)
			}
			if asked, _, err := h.records.Handovers(ctx); err != nil || asked != 1 {
				t.Fatalf("asked %d, %v; want the session asked to hand over at its budget", asked, err)
			}
		}
		if c.lifted {
			// The owner gives more before the run ends: it finishes its task.
			if _, err := h.records.Grant(ctx, message.Caller{Owner: true}, "", task.ID, records.More{Budget: 5000}); err != nil {
				t.Fatal(err)
			}
		}
		h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Finish: records.Done, Result: "Status: half of the entries merged; the rest is left."})
		task, _, _ = h.records.Task(ctx, task.ID)
		switch {
		case over && (task.State != records.Escalated || len(task.Handovers) != 1 || !strings.Contains(task.Handovers[0].Text, "half of the entries merged")):
			t.Errorf("past its budget: task %s, hand-overs %+v; want held for the owner with the run's words as its hand-over", task.State, task.Handovers)
		case !over && (task.State != records.Done || len(task.Handovers) != 0):
			t.Errorf("within its budget (lifted: %v): task %s, hand-overs %d; want done", c.lifted, task.State, len(task.Handovers))
		}
	}
}

func TestR2_RoutineRunOfItsTasksPayload(t *testing.T) {
	run, ok, err := RoutineRunOf(map[string]string{EnvRoutines: "consolidate, distill", EnvRoutineAgent: "dreamer", EnvRoutineBudget: "5000000"})
	if !ok || err != nil || run.Agent != "dreamer" || strings.Join(run.Routines, ",") != "consolidate,distill" || run.Budget != 5_000_000 {
		t.Errorf("RoutineRunOf = %+v, %v, %v", run, ok, err)
	}
	if _, ok, _ := RoutineRunOf(map[string]string{"TASK_MESSAGE": "m"}); ok {
		t.Error("a task with no routines was taken for a tick's")
	}
	if _, _, err := RoutineRunOf(map[string]string{EnvRoutines: "x"}); err == nil {
		t.Error("a tick that names no agent was taken")
	}
	if r := RoutineResult("\n# Consolidation\n\nMerged."); r.First != "Consolidation" || r.Report == "" {
		t.Errorf("RoutineResult = %+v", r)
	}
}
