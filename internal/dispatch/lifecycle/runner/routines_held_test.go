package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
)

// A schedule's run held before it starts (ADR new-scheduled-held): its
// time runs from its session's start, it waits to start until its
// start_by or its schedule's next run, whichever is first, and one never
// started by then did not run, which is told once and is not a failure.

// heldTick is a tick at 14:00 with its start_by twelve hours on, and a
// run of 2h10m, as a daily schedule gives one.
var heldTick = dispatch.TaskSpec{ID: "agent-builder@2026-12-05T08:00:00Z", Class: "agent-builder", AttemptTimeout: 130 * time.Minute,
	StartBy: time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)}

func heldAttempt(n int, wake *dispatch.Wake) dispatch.Attempt {
	return dispatch.Attempt{Task: heldTick, Number: n, Name: dispatch.AttemptName(heldTick.ID, n), Wake: wake}
}

var newsletter = RoutineRun{Agent: "builder", Routines: []string{"newsletter"}, Next: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)}

// heldForDisk holds the routine's session's start for disk, as the
// dispatcher's admission asks, since the hold began 21 minutes before.
func (h *scheduling) heldForDisk(t *testing.T, sid string) {
	t.Helper()
	for _, st := range h.submitted {
		if st.ID == "lifecycle-start/"+sid {
			if ok, _ := h.runner.AdmitDisk(context.Background(), st, heldGate(h.now.Add(-21*time.Minute))); ok {
				t.Fatal("the start was not held for disk")
			}
			return
		}
	}
	t.Fatalf("no start was submitted for session %s", sid)
}

// wakeBy wakes the tick's attempt n by its wait's deadline, at it.
func (h *scheduling) wakeBy(t *testing.T, n int, runs ...RoutineRun) dispatch.Finished {
	t.Helper()
	run := newsletter
	if len(runs) > 0 {
		run = runs[0]
	}
	f := h.ended[RoutineEvent(heldAttempt(n-1, nil).Name)]
	if f.Wait == nil {
		t.Fatalf("attempt %d ended %+v; want waiting", n-1, f)
	}
	h.now = f.Wait.Deadline
	if err := h.runner.StartRoutines(context.Background(), heldAttempt(n, &dispatch.Wake{Wait: *f.Wait}), run); err != nil {
		t.Fatal(err)
	}
	return h.ended[RoutineEvent(heldAttempt(n, nil).Name)]
}

// TestR2_AHeldRunsTimeRunsFromItsStart: the run of 2026-12-16's newsletter
// that failed unrun. Its session held for disk past the 2h10m a run has
// (and the wrap-up's 15 minutes) is not failed: the tick waits on, and
// once the session starts the run has its whole time from then; past
// that, a run that started and ran out of time fails as before.
func TestR2_AHeldRunsTimeRunsFromItsStart(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	if err := h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter); err != nil {
		t.Fatal(err)
	}
	id := RoutineTask(heldTick.ID, "newsletter")
	task, _, _ := h.records.Task(ctx, id)
	if task.RunFor != 130*time.Minute || !task.Deadline.IsZero() {
		t.Fatalf("the routine's task: run for %v, deadline %v; want its time to begin at its start", task.RunFor, task.Deadline)
	}
	h.heldForDisk(t, task.Sessions[0])
	f := h.ended[RoutineEvent(heldAttempt(1, nil).Name)]
	if want := h.now.Add(145 * time.Minute); f.Outcome != dispatch.OutcomeWaiting || !f.Wait.Deadline.Equal(want) {
		t.Fatalf("attempt 1 ended %+v; want waiting until %v, to read again whether it has begun", f, want)
	}
	// 16:25 in the incident: the tick is woken and waits on.
	f2 := h.wakeBy(t, 2)
	task, _, _ = h.records.Task(ctx, id)
	if f2.Outcome != dispatch.OutcomeWaiting || task.State != records.Open || len(h.notRuns()) != 0 {
		t.Fatalf("woken past the run's time, never begun: attempt %+v, task %s, not run %v; want waiting on", f2, task.State, h.notRuns())
	}
	if want := h.now.Add(145 * time.Minute); !f2.Wait.Deadline.Equal(want) {
		t.Errorf("waits until %v; want %v", f2.Wait.Deadline, want)
	}
	// The hold ends and the session starts at 16:40: the run has its
	// 2h10m from then.
	h.now = h.now.Add(15 * time.Minute)
	began := h.now
	h.begin(t, task.Sessions[0])
	task, _, _ = h.records.Task(ctx, id)
	if !task.Deadline.Equal(began.Add(130*time.Minute)) || !task.DeadlineFrom.Equal(began) {
		t.Fatalf("begun at %v: deadline %v from %v", began, task.Deadline, task.DeadlineFrom)
	}
	if s, _, _ := h.records.Session(ctx, task.Sessions[0]); !strings.Contains(s.Waited, "for disk") {
		t.Errorf("its first turn is told %q; want how long it waited for disk", s.Waited)
	}
	f3 := h.wakeBy(t, 3)
	if f3.Outcome != dispatch.OutcomeWaiting || !f3.Wait.Deadline.Equal(task.Deadline.Add(15*time.Minute)) {
		t.Fatalf("woken after its start: %+v; want waiting until its deadline and the wrap-up's length", f3)
	}
	// Started, and out of its time: failed as before.
	f4 := h.wakeBy(t, 4)
	task, _, _ = h.records.Task(ctx, id)
	if f4.Outcome != dispatch.OutcomeFailed || task.State != records.Failed || !strings.Contains(task.Result.First, "passed its time") || len(h.notRuns()) != 0 {
		t.Errorf("past the time it began: attempt %+v, task %s %+v; want failed as a run that ran out of time", f4, task.State, task.Result)
	}
}

// TestR10_ARunNeverStartedDidNotRun: held for disk until its start_by, a
// routine did not run: its task is cancelled (not failed) with why, the
// hold and since when; lifecycle.routine.not-run is recorded once, which
// the owner is told; the tick ends saying it did not run. Started again,
// the tick says the same and records nothing more.
func TestR10_ARunNeverStartedDidNotRun(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	held := ""
	h.runner.Explain = func(_ context.Context, id string) (dispatch.TaskStatus, error) {
		if !strings.HasPrefix(id, "lifecycle-start/") {
			return dispatch.TaskStatus{}, dispatch.ErrNotFound
		}
		return dispatch.TaskStatus{State: dispatch.Pending, Reason: dispatch.Reason{Kind: dispatch.ReasonAdmission, Detail: held}}, nil
	}
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter)
	id := RoutineTask(heldTick.ID, "newsletter")
	task, _, _ := h.records.Task(ctx, id)
	heldSince := h.now
	h.heldForDisk(t, task.Sessions[0])
	hold, _ := heldGate(heldSince.Add(-21 * time.Minute)).Held()
	held = hold.Words()
	n := 1
	for f := h.ended[RoutineEvent(heldAttempt(1, nil).Name)]; f.Outcome == dispatch.OutcomeWaiting; n++ {
		if n > 10 {
			t.Fatal("still waiting after ten wakes")
		}
		f = h.wakeBy(t, n+1)
	}
	if !h.now.Equal(heldTick.StartBy) {
		t.Errorf("ended at %v; want at its start_by %v", h.now, heldTick.StartBy)
	}
	task, _, _ = h.records.Task(ctx, id)
	if task.State != records.Cancelled || !strings.HasPrefix(task.Result.First, "did not run: ") || !strings.Contains(task.Result.First, "for disk") ||
		!strings.Contains(task.Result.First, "since 08:00 UTC") || !strings.Contains(task.Result.First, "start_by") {
		t.Fatalf("the routine's task: %s %+v; want cancelled, saying it did not run, the hold and since when", task.State, task.Result)
	}
	if s, _, _ := h.records.Session(ctx, task.Sessions[0]); s.Ended.IsZero() {
		t.Error("its session goes on; want it ended, so that its start is refused when the hold ends")
	}
	if len(h.notRuns()) != 1 {
		t.Fatalf("not run recorded %d times; want once", len(h.notRuns()))
	}
	for _, nr := range h.notRuns() {
		if nr.Routine != "newsletter" || nr.Scheduled != heldTick.ID || nr.Agent != "builder" || nr.By != ByStartBy || !nr.Until.Equal(heldTick.StartBy) ||
			!nr.Since.Equal(heldSince) || !strings.HasPrefix(nr.Why, "for disk: ") || !strings.Contains(nr.Why, "held since") || !nr.Next.Equal(newsletter.Next) {
			t.Errorf("not run: %+v", nr)
		}
	}
	end := h.ended[RoutineEvent(heldAttempt(n, nil).Name)]
	if end.Outcome != dispatch.OutcomeFailed || !strings.Contains(end.Message, "the routine newsletter did not run: ") || strings.Contains(end.Message, "passed its time") {
		t.Errorf("the tick ended %+v; want ended saying the routine did not run", end)
	}
	// Started again (a restart): the same end, nothing recorded again.
	if err := h.runner.StartRoutines(ctx, heldAttempt(n+1, &dispatch.Wake{}), newsletter); err != nil {
		t.Fatal(err)
	}
	if again := h.ended[RoutineEvent(heldAttempt(n+1, nil).Name)]; again.Outcome != dispatch.OutcomeFailed || !strings.Contains(again.Message, "did not run") || len(h.notRuns()) != 1 {
		t.Errorf("started again: %+v, not run %d", again, len(h.notRuns()))
	}
}

// TestR2_TheNextRunBoundsAHeldRun: a schedule whose next run comes before
// the tick's start_by waits for its session until that run, not past it,
// and says so; with neither known, its own time from its making.
func TestR2_TheNextRunBoundsAHeldRun(t *testing.T) {
	made := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	hourly := RoutineRun{Next: made.Add(time.Hour)}
	if until, by := startBy(heldTick, hourly, made, heldTick.AttemptTimeout, true); !until.Equal(hourly.Next) || by != ByNextRun {
		t.Errorf("hourly: until %v by %s; want the next run", until, by)
	}
	if until, by := startBy(heldTick, newsletter, made, heldTick.AttemptTimeout, true); !until.Equal(heldTick.StartBy) || by != ByStartBy {
		t.Errorf("daily: until %v by %s; want its start_by", until, by)
	}
	bare := heldTick
	bare.StartBy = time.Time{}
	if until, by := startBy(bare, RoutineRun{}, made, heldTick.AttemptTimeout, true); !until.Equal(made.Add(130*time.Minute)) || by != ByItsTime {
		t.Errorf("neither: until %v by %s; want its own time", until, by)
	}
	// The tick's own task started past its start_by (told as not started
	// by the dispatcher, and run late as a Job's is): its own time.
	late := heldTick.StartBy.Add(time.Minute)
	if until, by := startBy(heldTick, newsletter, late, heldTick.AttemptTimeout, true); !until.Equal(newsletter.Next) || by != ByNextRun {
		t.Errorf("made past its start_by: until %v by %s; want the next run, still ahead", until, by)
	}
	if until, by := startBy(heldTick, RoutineRun{Next: heldTick.StartBy}, late, time.Hour, true); !until.Equal(late.Add(time.Hour)) || by != ByItsTime {
		t.Errorf("made past both: until %v by %s; want its own time (what is left of the run's) from its making", until, by)
	}
	// A routine after the first: the next run, not the tick's start_by.
	if until, by := startBy(heldTick, newsletter, made, time.Hour, false); !until.Equal(newsletter.Next) || by != ByNextRun {
		t.Errorf("made past both: until %v by %s; want its own time (what is left of the run's) from its making", until, by)
	}

	h := newScheduling(t)
	ctx := context.Background()
	run := RoutineRun{Agent: "builder", Routines: []string{"newsletter"}, Next: h.now.Add(time.Hour)}
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), run)
	f := h.ended[RoutineEvent(heldAttempt(1, nil).Name)]
	if !f.Wait.Deadline.Equal(run.Next) {
		t.Fatalf("waits until %v; want the next run at %v", f.Wait.Deadline, run.Next)
	}
	h.now = run.Next
	h.runner.StartRoutines(ctx, heldAttempt(2, &dispatch.Wake{Wait: *f.Wait}), run)
	task, _, _ := h.records.Task(ctx, RoutineTask(heldTick.ID, "newsletter"))
	if task.State != records.Cancelled || !strings.Contains(task.Result.First, "(the next run)") {
		t.Errorf("at the next run: %s %+v; want not run, by the next run", task.State, task.Result)
	}
}

// TestR2_ARunThatBeganIsNotEndedAsNotRun: the records refuse to end as
// not run a task whose run has begun (its start raced the tick's end),
// and a task's time runs from its start or ends at a deadline, not both.
func TestR2_ARunThatBeganIsNotEndedAsNotRun(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter)
	id := RoutineTask(heldTick.ID, "newsletter")
	task, _, _ := h.records.Task(ctx, id)
	h.begin(t, task.Sessions[0])
	if _, err := h.records.NotRun(ctx, id, "did not run: x", records.NotRun{Routine: "newsletter"}); !errors.Is(err, dispatch.ErrInvalid) {
		t.Errorf("a begun run ended as not run: %v", err)
	}
	if task, _, _ := h.records.Task(ctx, id); task.State != records.Open {
		t.Errorf("the begun run is %s", task.State)
	}
	// Its start comes as the tick ends it: the tick reads it anew.
	// (A tick whose start_by is an hour after it.)
	h.now = h.now.Add(time.Hour)
	soon := heldAttempt(2, &dispatch.Wake{})
	soon.Task.StartBy = h.now
	if err := h.runner.StartRoutines(ctx, soon, newsletter); err != nil {
		t.Fatal(err)
	}
	if f := h.ended[RoutineEvent(heldAttempt(2, nil).Name)]; f.Outcome != dispatch.OutcomeWaiting || len(h.notRuns()) != 0 {
		t.Errorf("a begun run at its start_by: %+v, not run %d; want waiting for its end", f, len(h.notRuns()))
	}
	if _, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{ID: "both", Title: "t", Agent: "builder", RunFor: time.Hour, Deadline: h.now.Add(time.Hour)}); !errors.Is(err, records.ErrInvalid) {
		t.Errorf("a task with a time from its start and a deadline: %v", err)
	}
}

// TestR2_AHeldRunWaitingForRoomOrThePoolSaysSo: the words of why a run
// did not start, for each of the platform's holds: room among its agent's
// sessions, the admission rule (an account, a window), a full pool.
func TestR2_AHeldRunWaitingForRoomOrThePoolSaysSo(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter)
	task, _, _ := h.records.Task(ctx, RoutineTask(heldTick.ID, "newsletter"))
	for _, c := range []struct {
		reason dispatch.Reason
		want   string
	}{
		{dispatch.Reason{Kind: dispatch.ReasonAdmission, Detail: "no account has room for claude-opus-5-5 until 18:00 UTC"}, "held by the dispatcher's admission: no account has room"},
		{dispatch.Reason{Kind: dispatch.ReasonLimit}, "the sessions' pool was full"},
	} {
		h.runner.Explain = func(context.Context, string) (dispatch.TaskStatus, error) {
			return dispatch.TaskStatus{State: dispatch.Pending, Reason: c.reason}, nil
		}
		why, since, sid := h.runner.heldWhy(ctx, task)
		if !strings.Contains(why, c.want) || !since.Equal(task.Created) || sid != task.Sessions[0] {
			t.Errorf("%s: %q since %v (%s)", c.reason.Kind, why, since, sid)
		}
	}
	roomAt := h.now.Add(-time.Hour)
	waiting := records.Task{Created: h.now, RoomSince: roomAt, Waits: "for room: agent builder has 2 sessions with a pod, its most"}
	if why, since, _ := h.runner.heldWhy(ctx, waiting); why != waiting.Waits || !since.Equal(roomAt) {
		t.Errorf("a task with no session yet, waiting for room: %q since %v", why, since)
	}
}

// TestR10_ARunThatBeganAsItWasEndedIsNotToldNotRun (review, must 1): the
// tick read its routine as not begun, and its session started before the
// tick ended it: nothing is told, the task is not ended, and the tick's
// next start reads it begun and waits for it.
func TestR10_ARunThatBeganAsItWasEndedIsNotToldNotRun(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter)
	id := RoutineTask(heldTick.ID, "newsletter")
	stale, _, _ := h.records.Task(ctx, id)
	h.now = heldTick.StartBy.Add(-time.Minute)
	h.begin(t, stale.Sessions[0])
	h.now = heldTick.StartBy
	if err := h.runner.notRun(ctx, heldAttempt(2, &dispatch.Wake{}), newsletter, 0, stale, heldTick.StartBy, ByStartBy); !errors.Is(err, dispatch.ErrInvalid) {
		t.Fatalf("ending a run that began since it was read: %v", err)
	}
	if task, _, _ := h.records.Task(ctx, id); task.State != records.Open || len(h.notRuns()) != 0 {
		t.Fatalf("task %s, not run %v; want open, nothing told", task.State, h.notRuns())
	}
	if err := h.runner.StartRoutines(ctx, heldAttempt(3, &dispatch.Wake{}), newsletter); err != nil {
		t.Fatal(err)
	}
	if f := h.ended[RoutineEvent(heldAttempt(3, nil).Name)]; f.Outcome != dispatch.OutcomeWaiting || len(h.notRuns()) != 0 {
		t.Errorf("read again: %+v; want waiting for the run that began", f)
	}
}

// TestR2_ARoutineAfterTheFirstHeldIsNotFailed (review, must 2): of a
// tick's two routines, the first runs an hour of the run's 2h10m; the
// second's session is then held for disk past the run's whole time. It is
// not failed: it has the 1h10m left from its own start, and, held past
// the tick's start_by (which bounds the run's start, not this one's) until
// the schedule's next run, it did not run; the first routine's own
// session's start is ended in the dispatcher with it.
func TestR2_ARoutineAfterTheFirstHeldIsNotFailed(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	var ended []dispatch.Event
	emit := h.runner.Emit
	h.runner.Emit = func(ctx context.Context, e dispatch.Event) error {
		ended = append(ended, e)
		return emit(ctx, e)
	}
	h.runner.Explain = func(_ context.Context, id string) (dispatch.TaskStatus, error) {
		return dispatch.TaskStatus{Spec: dispatch.TaskSpec{ID: id, Class: "agent-builder"}, State: dispatch.Pending,
			Reason: dispatch.Reason{Kind: dispatch.ReasonAdmission, Detail: "for disk: held since 08:59 UTC"}}, nil
	}
	two := RoutineRun{Agent: "builder", Routines: []string{"tidy", "digest"}, Next: newsletter.Next}
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), two)
	first, _, _ := h.records.Task(ctx, RoutineTask(heldTick.ID, "tidy"))
	h.begin(t, first.Sessions[0])
	h.now = h.now.Add(time.Hour)
	if _, err := h.records.FinishAs(ctx, "dispatcher", first.ID, records.Done, records.Result{First: "tidied"}); err != nil {
		t.Fatal(err)
	}
	f1 := h.ended[RoutineEvent(heldAttempt(1, nil).Name)]
	if err := h.runner.StartRoutines(ctx, heldAttempt(2, &dispatch.Wake{Wait: *f1.Wait, Event: &dispatch.Event{Type: TaskFinishedType}}), two); err != nil {
		t.Fatal(err)
	}
	second, _, _ := h.records.Task(ctx, RoutineTask(heldTick.ID, "digest"))
	if second.RunFor != 70*time.Minute || !second.Deadline.IsZero() {
		t.Fatalf("the second: runs for %v, deadline %v; want the 1h10m left, from its start", second.RunFor, second.Deadline)
	}
	h.heldForDisk(t, second.Sessions[0])
	// Past the run's whole time from the tick, and from the first's start.
	f := h.wakeBy(t, 3, two)
	if second, _, _ = h.records.Task(ctx, second.ID); f.Outcome != dispatch.OutcomeWaiting || second.State != records.Open {
		t.Fatalf("held past the run's time: %+v, %s; want waiting on", f, second.State)
	}
	for n := 4; f.Outcome == dispatch.OutcomeWaiting; n++ {
		if n > 20 {
			t.Fatal("still waiting")
		}
		f = h.wakeBy(t, n, two)
	}
	second, _, _ = h.records.Task(ctx, second.ID)
	if second.State != records.Cancelled || !strings.Contains(f.Message, "the routine digest did not run") || len(h.notRuns()) != 1 || !h.now.Equal(two.Next) {
		t.Errorf("at its start_by: %s %+v, tick %+v, not run %d", second.State, second.Result, f, len(h.notRuns()))
	}
	var refused bool
	for _, e := range ended {
		refused = refused || (e.Type == dispatch.TypeFinished && e.Subject == "lifecycle-start/"+second.Sessions[0])
	}
	if !refused {
		t.Errorf("the session's start, still held, was not ended in the dispatcher: %+v", ended)
	}
}

// TestR2_ATickStartedAgainMidWaitWaitsOn (review, should 5c and 5d): the
// dispatcher started again while a begun run waits (no wake) waits for it
// until its deadline and the wrap-up's; a routine's task made before this
// change (a deadline from its making, no time from its start) is taken as
// begun and fails past that deadline as before.
func TestR2_ATickStartedAgainMidWaitWaitsOn(t *testing.T) {
	h := newScheduling(t)
	ctx := context.Background()
	h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter)
	id := RoutineTask(heldTick.ID, "newsletter")
	task, _, _ := h.records.Task(ctx, id)
	h.begin(t, task.Sessions[0])
	task, _, _ = h.records.Task(ctx, id)
	h.now = h.now.Add(time.Hour)
	if err := h.runner.StartRoutines(ctx, heldAttempt(1, nil), newsletter); err != nil {
		t.Fatal(err)
	}
	if f := h.ended[RoutineEvent(heldAttempt(1, nil).Name)]; f.Outcome != dispatch.OutcomeWaiting {
		t.Errorf("started again: %+v", f)
	}

	old := newScheduling(t)
	old.runner.StartRoutines(ctx, heldAttempt(1, nil), RoutineRun{Agent: "builder", Routines: []string{"tidy"}}) // makes nothing of "legacy"
	made, err := old.records.CreateAs(ctx, "owner", "", records.NewTask{ID: RoutineTask(heldTick.ID, "legacy"), Title: "legacy", Agent: "builder",
		Deadline: old.now.Add(130 * time.Minute), Routine: "legacy", Scheduled: heldTick.ID})
	if err != nil || !made.Begun() {
		t.Fatalf("a task made as before: %+v, %v", made, err)
	}
	old.now = made.Deadline.Add(15 * time.Minute)
	legacy := RoutineRun{Agent: "builder", Routines: []string{"legacy"}}
	if err := old.runner.StartRoutines(ctx, heldAttempt(2, &dispatch.Wake{}), legacy); err != nil {
		t.Fatal(err)
	}
	if f := old.ended[RoutineEvent(heldAttempt(2, nil).Name)]; f.Outcome != dispatch.OutcomeFailed || !strings.Contains(f.Message, "passed its time") || len(old.notRuns()) != 0 {
		t.Errorf("a task made as before, past its deadline: %+v", f)
	}
}
