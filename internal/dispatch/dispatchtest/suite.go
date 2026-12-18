package dispatchtest

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
)

type test struct {
	name    string
	restart bool // kills an instance or opens more than one
	run     func(t *testing.T, f Factory)
}

var tests = []test{
	{"R2_Lifecycle", false, testLifecycle},
	{"R2_Duplicates", false, testDuplicates},
	{"R7_PriorityAndLimit", false, testPriorityAndLimit},
	{"R7_AdmissionHoldsThenReleases", false, testAdmission},
	{"R7_ReasonIsTheLastConsideration", false, testReasonAtLimit},
	{"R7_PoolsCountedApart", false, testPools},
	{"Overrun", false, testOverrun},
	{"R10_AnAttemptKnownRunningIsHeldNotOverrun", false, testOverdue},
	{"R6_FailedTaskTriedAgain", false, testRetry},
	{"NotStartedInTime", false, testNotStarted},
	{"R2_AHeldScheduledJobsTimeRunsFromItsStart", false, testHeldTimeNotCounted},
	{"After", false, testAfter},
	{"AfterLapses", false, testAfterLapses},
	{"R2_WaitWokenByEvent", false, testWakeByEvent},
	{"R2_WaitWokenByDeadline", false, testWakeByDeadline},
	{"R2_WaitEventBeforeRegistered", false, testEventBeforeRegistered},
	{"R2_WaitSameEventTwice", false, testSameWakeTwice},
	{"R2_Schedule", false, testSchedule},
	{"R2_CronSchedule", false, testCronSchedule},
	{"R2_Undeclare", false, testUndeclare},
	{"R6_Restart", true, testRestart},
	{"R6_RestartAtEachStep", true, testRestartAtEachStep},
	{"R6_RestartAsDifferentBuild", true, testDifferentBuild},
	{"R6_TwoInstances", true, testTwoInstances},
}

// Run runs the whole suite against the implementation f makes.
func Run(t *testing.T, f Factory) { run(t, f, true) }

// RunWithoutRestart runs only the tests that never kill an instance or open
// a second one. It exists for the in-memory implementation, which is not
// durable; a candidate uses Run.
func RunWithoutRestart(t *testing.T, f Factory) { run(t, f, false) }

func run(t *testing.T, f Factory, restart bool) {
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.restart && !restart {
				t.Skip("a restart test, and this implementation is not durable")
			}
			t.Parallel()
			tc.run(t, f)
		})
	}
}

func testLifecycle(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.submit(d, spec("t1", 0))
	c := e.waitCall(attempt("t1", 1))
	if c.attempt.Number != 1 || c.attempt.Wake != nil || c.attempt.Task.Class != "test" ||
		string(c.attempt.Task.Payload) != `{"n":1}` {
		t.Errorf("Start got %+v", c.attempt)
	}
	e.waitEvent(d, tid(dispatch.TypeStarted, "t1", attempt("t1", 1)), react)
	if st := e.explain(d, "t1"); st.State != dispatch.Running || st.Attempt != 1 || st.Reason.Kind != dispatch.ReasonNone {
		t.Errorf("while running, explain says %+v", st)
	}
	e.finish(d, attempt("t1", 1), dispatch.OutcomeDone, nil)
	e.waitState(d, "t1", dispatch.Done)
	e.wantTransitions(d, "t1",
		dispatch.TypeSubmitted, dispatch.TypeStarted+" t1#1", dispatch.TypeDone+" t1#1")

	// The order of the whole log: submitted, started, finished, done.
	var types []string
	for _, r := range e.log(d) {
		if r.Subject == "t1" {
			types = append(types, r.Type)
		}
	}
	want := []string{dispatch.TypeSubmitted, dispatch.TypeStarted, dispatch.TypeFinished, dispatch.TypeDone}
	if strings.Join(types, " ") != strings.Join(want, " ") {
		t.Errorf("log about t1: %v, want %v", types, want)
	}
	if _, err := explainErr(d, "nope"); err != dispatch.ErrNotFound {
		t.Errorf("explain of an unknown task: %v, want ErrNotFound", err)
	}
	e.expectNoCall(attempt("t1", 1), 1)
	e.check(d)
}

func explainErr(d dispatch.Dispatcher, id string) (dispatch.TaskStatus, error) {
	c, cancel := ctx()
	defer cancel()
	return d.Explain(c, id)
}

func testDuplicates(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.submit(d, spec("t1", 3))
	e.submit(d, spec("t1", 7)) // same ID: the first spec stays
	ev := dispatch.Event{ID: "e1", Type: "note", Subject: "x", Data: json.RawMessage(`{"a":1}`)}
	e.emit(d, ev)
	ev.Data = json.RawMessage(`{"a":2}`)
	e.emit(d, ev)
	n := 0
	for _, r := range e.log(d) {
		if r.ID == "e1" {
			n++
			if string(r.Data) != `{"a":1}` {
				t.Errorf("the second emit of e1 replaced its data: %s", r.Data)
			}
		}
	}
	if n != 1 {
		t.Errorf("e1 is in the log %d times", n)
	}
	e.waitEvent(d, tid(dispatch.TypeStarted, "t1", attempt("t1", 1)), react)
	if st := e.explain(d, "t1"); st.Spec.Priority != 3 {
		t.Errorf("the second submission changed the task: priority %d", st.Spec.Priority)
	}
	// The same finished event twice, then another for the same attempt.
	e.finish(d, attempt("t1", 1), dispatch.OutcomeWaiting, &dispatch.Wait{Type: "x", Subject: "y", Deadline: time.Now().Add(time.Minute)})
	e.finish(d, attempt("t1", 1), dispatch.OutcomeWaiting, &dispatch.Wait{Type: "x", Subject: "y", Deadline: time.Now().Add(time.Minute)})
	e.waitState(d, "t1", dispatch.Waiting)
	other := finishedEvent(attempt("t1", 1), dispatch.OutcomeDone, nil)
	other.ID = "finished-again"
	e.emit(d, other)
	time.Sleep(1500 * time.Millisecond)
	if st := e.explain(d, "t1"); st.State != dispatch.Waiting {
		t.Errorf("a second finished event for an attempt that had finished moved the task to %s", st.State)
	}
	e.wantTransitions(d, "t1",
		dispatch.TypeSubmitted, dispatch.TypeStarted+" t1#1", dispatch.TypeWaiting+" t1#1")
	e.expectNoCall(attempt("t1", 1), 1)
	e.check(d)
}

func testPriorityAndLimit(t *testing.T, f Factory) {
	e := newEnv(t, f, 1)
	d := e.open("b1")
	e.submit(d, spec("block", 0))
	e.waitEvent(d, tid(dispatch.TypeStarted, "block", attempt("block", 1)), react)
	e.submit(d, spec("low1", 1))
	e.submit(d, spec("high", 5))
	e.submit(d, spec("low2", 1))
	e.eventually(react, "high to be held by the limit", func() bool {
		return e.explain(d, "high").Reason.Kind == dispatch.ReasonLimit
	})
	for _, id := range []string{"block", "high", "low1", "low2"} {
		e.waitEvent(d, tid(dispatch.TypeStarted, id, attempt(id, 1)), react)
		time.Sleep(300 * time.Millisecond) // nothing else starts while one runs
		if order := e.startOrder(); len(order) != map[string]int{"block": 1, "high": 2, "low1": 3, "low2": 4}[id] {
			t.Fatalf("with a limit of one, started %v", order)
		}
		e.finish(d, attempt(id, 1), dispatch.OutcomeDone, nil)
	}
	want := "block#1 high#1 low1#1 low2#1"
	if got := strings.Join(e.startOrder(), " "); got != want {
		t.Errorf("start order %s, want %s", got, want)
	}
	e.waitState(d, "low2", dispatch.Done)
	e.check(d)
}

func testAdmission(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.setHold("held", "over budget")
	e.submit(d, spec("held", 9))
	e.submit(d, spec("free", 1))
	// A held task does not hold back the ones after it.
	e.waitEvent(d, tid(dispatch.TypeStarted, "free", attempt("free", 1)), react)
	e.eventually(react, "held to show admission's reason", func() bool {
		st := e.explain(d, "held")
		return st.State == dispatch.Pending && st.Reason.Kind == dispatch.ReasonAdmission && st.Reason.Detail == "over budget"
	})
	time.Sleep(time.Second)
	e.expectNoCall(attempt("held", 1), 0)
	e.setHold("held", "")
	e.waitEvent(d, tid(dispatch.TypeStarted, "held", attempt("held", 1)), react)
	e.check(d)
}

func testOverrun(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	s := spec("slow", 0)
	s.AttemptTimeout = time.Second
	e.submit(d, s)
	start := e.waitEvent(d, tid(dispatch.TypeStarted, "slow", attempt("slow", 1)), react)
	over := e.waitEvent(d, tid(dispatch.TypeOverran, "slow", attempt("slow", 1)), react)
	// The limit is counted from when the dispatcher took the attempt as
	// started, which is a moment before it stamped the started event; the
	// two events' times can be that moment less than the limit apart (seen:
	// 999.984ms). Ten milliseconds is far more than that and far less than
	// an overrun judged early would be.
	if since := over.Time.Sub(start.Time); since < time.Second-10*time.Millisecond {
		t.Errorf("overran %s after starting, before its limit of 1s", since)
	}
	e.waitState(d, "slow", dispatch.Failed)
	// A finished event after the overrun changes nothing.
	e.finish(d, attempt("slow", 1), dispatch.OutcomeDone, nil)
	time.Sleep(1500 * time.Millisecond)
	if st := e.explain(d, "slow"); st.State != dispatch.Failed {
		t.Errorf("after the overrun and a late finished event the task is %s", st.State)
	}
	e.wantTransitions(d, "slow", dispatch.TypeSubmitted, dispatch.TypeStarted+" slow#1",
		dispatch.TypeOverran+" slow#1", dispatch.TypeFailed+" slow#1")
	e.check(d)
}

// testOverdue: an attempt whose work is known to run past its limit (a
// session's pod whose Job the cluster has not ended at its own deadline,
// ADR new-session-overran) is not overrun while a task.overdue holds it:
// at the hold's end it is, told as before. A hold of another attempt, or
// of a task not running, holds nothing; a finished attempt ends its task
// whatever holds it.
func testOverdue(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	overdue := func(task, attempt string, until time.Time) {
		data, _ := json.Marshal(dispatch.Overdue{Attempt: attempt, Until: until, Why: "its Job runs past its deadline"})
		e.emit(d, dispatch.Event{ID: "overdue/" + attempt + "/" + until.Format(time.RFC3339Nano), Type: dispatch.TypeOverdue,
			Source: "watcher", Subject: task, Data: data})
	}
	s := spec("slow", 0)
	s.AttemptTimeout = time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeStarted, "slow", attempt("slow", 1)), react)
	// Another attempt's hold, however long, is not this one's.
	overdue("slow", attempt("slow", 2), time.Now().Add(time.Minute))
	until := time.Now().Add(3 * time.Second)
	overdue("slow", attempt("slow", 1), until)
	// An earlier hold after it does not shorten it.
	overdue("slow", attempt("slow", 1), time.Now().Add(1500*time.Millisecond))
	over := e.waitEvent(d, tid(dispatch.TypeOverran, "slow", attempt("slow", 1)), react+3*time.Second)
	if over.Time.Before(until.Add(-clockSkew)) {
		t.Errorf("overran at %s, before its hold to %s", over.Time.Format(time.StampMilli), until.Format(time.StampMilli))
	}
	e.waitState(d, "slow", dispatch.Failed)
	e.wantTransitions(d, "slow", dispatch.TypeSubmitted, dispatch.TypeStarted+" slow#1",
		dispatch.TypeOverran+" slow#1", dispatch.TypeFailed+" slow#1")

	// Held, then finished: done, as any attempt that ends.
	s = spec("ends", 0)
	s.AttemptTimeout = time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeStarted, "ends", attempt("ends", 1)), react)
	overdue("ends", attempt("ends", 1), time.Now().Add(time.Minute))
	time.Sleep(1500 * time.Millisecond)
	if st := e.explain(d, "ends"); st.State != dispatch.Running {
		t.Fatalf("held past its limit: %s, want running", st.State)
	}
	e.finish(d, attempt("ends", 1), dispatch.OutcomeDone, nil)
	e.waitState(d, "ends", dispatch.Done)

	// A hold of a task not yet running holds nothing once it starts.
	e.setHold("later", "not now")
	s = spec("later", 0)
	s.AttemptTimeout = time.Second
	e.submit(d, s)
	overdue("later", attempt("later", 1), time.Now().Add(time.Minute))
	e.setHold("later", "")
	start := e.waitEvent(d, tid(dispatch.TypeStarted, "later", attempt("later", 1)), react)
	over = e.waitEvent(d, tid(dispatch.TypeOverran, "later", attempt("later", 1)), react)
	if since := over.Time.Sub(start.Time); since > 3*time.Second {
		t.Errorf("overran %s after its start: held by an event from before it ran", since)
	}
	e.check(d)
}

// testHeldTimeNotCounted: a scheduled Job's task (ADR 0159)
// held by admission (the disk, the admission rule, an account) past its
// start_by and longer than its attempt timeout is not overrun for that
// wait: its time is counted from its start, and it starts late, told as
// not started once (ADR 0059).
func testHeldTimeNotCounted(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.setHold("held", "for disk: held since 13:39 UTC")
	s := spec("held", 0)
	s.AttemptTimeout = time.Second
	s.StartBy = time.Now().Add(500 * time.Millisecond)
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeNotStarted, "held", ""), react)
	time.Sleep(1500 * time.Millisecond)
	if st := e.explain(d, "held"); st.State != dispatch.Pending || st.Reason.Kind != dispatch.ReasonAdmission {
		t.Fatalf("held past its time: %s %+v, want pending, held by admission", st.State, st.Reason)
	}
	e.setHold("held", "")
	start := e.waitEvent(d, tid(dispatch.TypeStarted, "held", attempt("held", 1)), react)
	over := e.waitEvent(d, tid(dispatch.TypeOverran, "held", attempt("held", 1)), react)
	if since := over.Time.Sub(start.Time); since < time.Second-10*time.Millisecond {
		t.Errorf("overran %s after its start, its wait counted", since)
	}
	e.wantTransitions(d, "held", dispatch.TypeSubmitted, dispatch.TypeNotStarted, dispatch.TypeStarted+" held#1",
		dispatch.TypeOverran+" held#1", dispatch.TypeFailed+" held#1")
	e.check(d)
}

func testNotStarted(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.setHold("late", "not now")
	s := spec("late", 0)
	s.StartBy = time.Now().Add(time.Second)
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeNotStarted, "late", ""), react)
	time.Sleep(1500 * time.Millisecond)
	if st := e.explain(d, "late"); st.State != dispatch.Pending {
		t.Errorf("a task not started in time is %s, want pending", st.State)
	}
	e.setHold("late", "")
	e.waitEvent(d, tid(dispatch.TypeStarted, "late", attempt("late", 1)), react)
	e.wantTransitions(d, "late", dispatch.TypeSubmitted, dispatch.TypeNotStarted, dispatch.TypeStarted+" late#1")
	e.check(d)
}

// startAndWait runs task id to its first attempt and has it finish waiting.
func (e *env) startAndWait(d dispatch.Dispatcher, id string, w dispatch.Wait) {
	e.t.Helper()
	e.submit(d, spec(id, 0))
	e.waitEvent(d, tid(dispatch.TypeStarted, id, attempt(id, 1)), react)
	e.finish(d, attempt(id, 1), dispatch.OutcomeWaiting, &w)
}

func testWakeByEvent(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	w := dispatch.Wait{Type: "ci.done", Subject: "pr-1", Deadline: time.Now().Add(time.Minute)}
	e.startAndWait(d, "t1", w)
	st := e.waitState(d, "t1", dispatch.Waiting)
	if st.Reason.Kind != dispatch.ReasonWaiting || st.Reason.Wait == nil ||
		st.Reason.Wait.Type != "ci.done" || st.Reason.Wait.Subject != "pr-1" || !st.Reason.Wait.Deadline.Equal(w.Deadline) {
		t.Errorf("explain of a waiting task: %+v", st)
	}
	e.emit(d, dispatch.Event{ID: "other", Type: "ci.done", Subject: "pr-2"})
	time.Sleep(time.Second)
	e.expectNoCall(attempt("t1", 2), 0)
	e.emit(d, dispatch.Event{ID: "ci-1", Type: "ci.done", Subject: "pr-1", Data: json.RawMessage(`{"ok":true}`)})
	c := e.waitCall(attempt("t1", 2))
	if c.attempt.Number != 2 || c.attempt.Wake == nil || c.attempt.Wake.Event == nil || c.attempt.Wake.Event.ID != "ci-1" {
		t.Errorf("the woken attempt was told %+v", c.attempt.Wake)
	}
	e.waitEvent(d, tid(dispatch.TypeStarted, "t1", attempt("t1", 2)), react)
	e.finish(d, attempt("t1", 2), dispatch.OutcomeDone, nil)
	e.waitState(d, "t1", dispatch.Done)
	e.wantTransitions(d, "t1", dispatch.TypeSubmitted, dispatch.TypeStarted+" t1#1", dispatch.TypeWaiting+" t1#1",
		dispatch.TypeWoken+" t1#1", dispatch.TypeStarted+" t1#2", dispatch.TypeDone+" t1#2")
	e.check(d)
}

func testWakeByDeadline(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	w := dispatch.Wait{Type: "ci.done", Subject: "pr-1", Deadline: time.Now().Add(2 * time.Second)}
	e.startAndWait(d, "t1", w)
	c := e.waitCall(attempt("t1", 2))
	if early := w.Deadline.Sub(time.Now()); early > clockSkew {
		t.Errorf("woken %s before the deadline", early)
	}
	if c.attempt.Wake == nil || c.attempt.Wake.Event != nil || !c.attempt.Wake.Wait.Deadline.Equal(w.Deadline) {
		t.Errorf("the attempt woken by the deadline was told %+v", c.attempt.Wake)
	}
	e.waitEvent(d, tid(dispatch.TypeWoken, "t1", attempt("t1", 1)), react)
	e.check(d)
}

func testEventBeforeRegistered(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.submit(d, spec("t1", 0))
	e.waitEvent(d, tid(dispatch.TypeStarted, "t1", attempt("t1", 1)), react)
	// A matching event before the finished event does not count; one right
	// after it does, though the dispatcher has not yet acted on either.
	e.emit(d, dispatch.Event{ID: "early", Type: "ci.done", Subject: "pr-1"})
	e.finish(d, attempt("t1", 1), dispatch.OutcomeWaiting,
		&dispatch.Wait{Type: "ci.done", Subject: "pr-1", Deadline: time.Now().Add(time.Minute)})
	e.emit(d, dispatch.Event{ID: "right-after", Type: "ci.done", Subject: "pr-1"})
	c := e.waitCall(attempt("t1", 2))
	if c.attempt.Wake == nil || c.attempt.Wake.Event == nil || c.attempt.Wake.Event.ID != "right-after" {
		t.Errorf("woken by %+v, want the event right after the finished one", c.attempt.Wake)
	}
	e.check(d)
}

func testSameWakeTwice(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	w := dispatch.Wait{Type: "ci.done", Subject: "pr-1", Deadline: time.Now().Add(time.Minute)}
	e.startAndWait(d, "t1", w)
	e.waitState(d, "t1", dispatch.Waiting)
	wake := dispatch.Event{ID: "ci-1", Type: "ci.done", Subject: "pr-1"}
	e.emit(d, wake)
	e.emit(d, wake)
	e.waitEvent(d, tid(dispatch.TypeStarted, "t1", attempt("t1", 2)), react)
	// Attempt 2 waits for the same thing; the same event again is the
	// same event, so only the deadline wakes it.
	w.Deadline = time.Now().Add(2 * time.Second)
	e.finish(d, attempt("t1", 2), dispatch.OutcomeWaiting, &w)
	e.waitState(d, "t1", dispatch.Waiting)
	e.emit(d, wake)
	c := e.waitCall(attempt("t1", 3))
	if c.attempt.Wake == nil || c.attempt.Wake.Event != nil {
		t.Errorf("attempt 3 was woken by %+v, want the deadline", c.attempt.Wake)
	}
	e.expectNoCall(attempt("t1", 2), 1)
	e.check(d)
}

func everySecond(name string) dispatch.Schedule {
	s := spec("", 0)
	s.Class = "scheduled"
	return dispatch.Schedule{Name: name, Interval: time.Second, Template: s}
}

// ticks lists the ticks of the tasks schedule name submitted, in order.
func (e *env) ticks(d dispatch.Dispatcher, name string) []time.Time {
	var out []time.Time
	for _, r := range e.log(d) {
		if r.Type != dispatch.TypeSubmitted || !strings.HasPrefix(r.Subject, name+"@") {
			continue
		}
		tk, err := time.Parse(time.RFC3339, strings.TrimPrefix(r.Subject, name+"@"))
		if err != nil {
			e.t.Errorf("scheduled task %s: %v", r.Subject, err)
		}
		out = append(out, tk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func (e *env) missed(d dispatch.Dispatcher, name string) []dispatch.Transition {
	var out []dispatch.Transition
	for _, r := range e.log(d) {
		if r.Type == dispatch.TypeMissed && r.Subject == name {
			var tr dispatch.Transition
			json.Unmarshal(r.Data, &tr)
			out = append(out, tr)
		}
	}
	return out
}

func testSchedule(t *testing.T, f Factory) {
	e := newEnv(t, f, 8)
	d := e.open("b1")
	c, cancel := ctx()
	defer cancel()
	for range 2 {
		if err := d.Declare(c, everySecond("s")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(3500 * time.Millisecond)
	ticks := e.ticks(d, "s")
	if len(ticks) < 2 || len(ticks) > 4 {
		t.Fatalf("in 3.5s a schedule every second fired %d times: %v", len(ticks), ticks)
	}
	for i, tk := range ticks {
		if i > 0 && tk.Sub(ticks[i-1]) != time.Second {
			t.Errorf("ticks %v are not one second apart", ticks)
		}
	}
	if m := e.missed(d, "s"); len(m) != 0 {
		t.Errorf("a schedule that never stopped missed ticks: %+v", m)
	}
	st := e.explain(d, dispatch.ScheduledTaskID("s", ticks[0]))
	if st.Spec.Class != "scheduled" {
		t.Errorf("the scheduled task is %+v", st.Spec)
	}
	e.check(d)
}

// cronEvery is a schedule by cron expression, in a zone that is not UTC.
// A cron tick is a minute; the six-field form, with seconds first, goes
// through the same arithmetic in seconds.
func cronEvery(name, expr string) dispatch.Schedule {
	s := everySecond(name)
	s.Interval, s.Cron, s.TimeZone = 0, expr, "America/New_York"
	return s
}

func testCronSchedule(t *testing.T, f Factory) {
	e := newEnv(t, f, 8)
	d := e.open("b1")
	c, cancel := ctx()
	defer cancel()
	for _, bad := range []dispatch.Schedule{cronEvery("x", "61 * * * *"), {Name: "y", Interval: time.Second, Cron: "* * * * *", Template: everySecond("y").Template}} {
		if err := d.Declare(c, bad); !errors.Is(err, dispatch.ErrInvalid) {
			t.Errorf("declaring %+v: %v, want ErrInvalid", bad, err)
		}
	}
	if err := d.Declare(c, cronEvery("c", "*/2 * * * * *")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5500 * time.Millisecond)
	ticks := e.ticks(d, "c")
	if len(ticks) < 2 || len(ticks) > 3 {
		t.Fatalf("in 5.5s a schedule every two seconds fired %d times: %v", len(ticks), ticks)
	}
	for i, tk := range ticks {
		if tk.Second()%2 != 0 || (i > 0 && tk.Sub(ticks[i-1]) != 2*time.Second) {
			t.Errorf("ticks %v are not the even seconds", ticks)
		}
	}
	if m := e.missed(d, "c"); len(m) != 0 {
		t.Errorf("a schedule that never stopped missed ticks: %+v", m)
	}
	ss, err := d.Schedules(c)
	if err != nil || len(ss) != 1 || ss[0].Cron != "*/2 * * * * *" || ss[0].TimeZone != "America/New_York" {
		t.Errorf("schedules: %+v, %v", ss, err)
	}
	e.check(d)
}

// testUndeclare: a schedule removed fires no more, and is not listed.
func testUndeclare(t *testing.T, f Factory) {
	e := newEnv(t, f, 8)
	d := e.open("b1")
	c, cancel := ctx()
	defer cancel()
	for _, n := range []string{"keep", "drop"} {
		if err := d.Declare(c, everySecond(n)); err != nil {
			t.Fatal(err)
		}
	}
	e.eventually(react, "the schedule to fire", func() bool { return len(e.ticks(d, "drop")) > 0 })
	if err := d.Undeclare(c, "drop"); err != nil {
		t.Fatal(err)
	}
	if err := d.Undeclare(c, "never-declared"); err != nil {
		t.Errorf("removing what is not there: %v", err)
	}
	gone := time.Now()
	time.Sleep(2500 * time.Millisecond)
	ticks := e.ticks(d, "drop")
	if last := ticks[len(ticks)-1]; last.After(gone.Add(time.Second)) {
		t.Errorf("removed at %s, it fired for %s", gone.Format(time.RFC3339Nano), last.Format(time.RFC3339))
	}
	ss, err := d.Schedules(c)
	if err != nil || len(ss) != 1 || ss[0].Name != "keep" {
		t.Errorf("schedules after removing one: %+v, %v", ss, err)
	}
	e.check(d)
}

// testReasonAtLimit: a task admission refused goes on showing admission's
// reason while the limit is reached; one never refused shows the limit.
func testReasonAtLimit(t *testing.T, f Factory) {
	e := newEnv(t, f, 1)
	d := e.open("b1")
	e.submit(d, spec("block", 0))
	e.waitEvent(d, tid(dispatch.TypeStarted, "block", attempt("block", 1)), react)
	e.setHold("held", "over budget")
	e.submit(d, spec("held", 9))
	e.submit(d, spec("low", 1))
	// Neither has been considered: the limit holds both.
	e.eventually(react, "held and low to be held by the limit", func() bool {
		return e.explain(d, "held").Reason.Kind == dispatch.ReasonLimit &&
			e.explain(d, "low").Reason.Kind == dispatch.ReasonLimit
	})
	e.finish(d, attempt("block", 1), dispatch.OutcomeDone, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "low", attempt("low", 1)), react)
	e.staysReason(d, "held", dispatch.ReasonAdmission, "over budget")
	e.submit(d, spec("later", 5))
	e.eventually(react, "later to be held by the limit", func() bool {
		return e.explain(d, "later").Reason.Kind == dispatch.ReasonLimit
	})
	e.staysReason(d, "held", dispatch.ReasonAdmission, "over budget")
	e.expectNoCall(attempt("held", 1), 0)
	e.check(d)
}

func pooled(id string, priority int, pool string) dispatch.TaskSpec {
	s := spec(id, priority)
	s.Pool = pool
	return s
}

// A pool the config gives a limit is counted apart from MaxRunning and
// from the other pools, in priority order within it; admission is given
// the running tasks of the task's own pool. A pool the config does not
// name is the main one's.
func testPools(t *testing.T, f Factory) {
	e := newEnv(t, f, 1)
	e.pools = map[string]int{"sessions": 2}
	e.admitted = map[string][]string{}
	d := e.open("b1")
	e.submit(d, spec("main1", 0))
	e.waitEvent(d, tid(dispatch.TypeStarted, "main1", attempt("main1", 1)), react)
	e.submit(d, pooled("s1", 0, "sessions"))
	e.waitEvent(d, tid(dispatch.TypeStarted, "s1", attempt("s1", 1)), react)
	e.submit(d, pooled("s2", 0, "sessions"))
	e.waitEvent(d, tid(dispatch.TypeStarted, "s2", attempt("s2", 1)), react)
	e.submit(d, pooled("s3", 0, "sessions"))
	e.submit(d, pooled("s4", 5, "sessions"))
	e.submit(d, spec("main2", 9))
	e.submit(d, pooled("other", 9, "unnamed"))
	e.eventually(react, "s3, s4, main2 and other to be held by their limits", func() bool {
		return e.explain(d, "s3").Reason.Kind == dispatch.ReasonLimit && e.explain(d, "s4").Reason.Kind == dispatch.ReasonLimit &&
			e.explain(d, "main2").Reason.Kind == dispatch.ReasonLimit && e.explain(d, "other").Reason.Kind == dispatch.ReasonLimit
	})
	e.finish(d, attempt("s1", 1), dispatch.OutcomeDone, nil)
	// The higher priority first within the pool; the main pool is still full.
	e.waitEvent(d, tid(dispatch.TypeStarted, "s4", attempt("s4", 1)), react)
	time.Sleep(300 * time.Millisecond)
	e.expectNoCall(attempt("s3", 1), 0)
	e.expectNoCall(attempt("main2", 1), 0)
	e.mu.Lock()
	given := strings.Join(e.admitted["s4"], " ")
	e.mu.Unlock()
	if given != "s2" {
		t.Errorf("admission was given %q for s4, want the running tasks of its pool only (s2)", given)
	}
	e.finish(d, attempt("main1", 1), dispatch.OutcomeDone, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "main2", attempt("main2", 1)), react)
	e.finish(d, attempt("main2", 1), dispatch.OutcomeDone, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "other", attempt("other", 1)), react)
	e.finish(d, attempt("s2", 1), dispatch.OutcomeDone, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "s3", attempt("s3", 1)), react)
	e.check(d)
}

// staysReason checks, from now and for a second, that a pending task shows
// kind and detail every time it is asked.
func (e *env) staysReason(d dispatch.Dispatcher, id string, kind dispatch.ReasonKind, detail string) {
	e.t.Helper()
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		st := e.explain(d, id)
		if st.State != dispatch.Pending || st.Reason.Kind != kind || st.Reason.Detail != detail {
			e.t.Fatalf("%s: state %s, reason %q %q; want pending, %q %q",
				id, st.State, st.Reason.Kind, st.Reason.Detail, kind, detail)
		}
	}
}

func after(id, class string, within time.Duration) dispatch.TaskSpec {
	s := spec(id, 0)
	s.After, s.AfterWithin = class, within
	return s
}

func testAfter(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	c, cancel := ctx()
	defer cancel()
	if err := d.Submit(c, after("bad", "a", 0)); !errors.Is(err, dispatch.ErrInvalid) {
		t.Errorf("a task after a class with no wait: %v, want ErrInvalid", err)
	}
	first := spec("first", 0)
	first.Class = "a"
	e.submit(d, first)
	e.waitEvent(d, tid(dispatch.TypeStarted, "first", attempt("first", 1)), react)
	e.submit(d, after("second", "a", time.Hour))
	// Nothing of class b was submitted before it: it starts at once.
	e.submit(d, after("free", "b", time.Hour))
	e.waitEvent(d, tid(dispatch.TypeStarted, "free", attempt("free", 1)), react)
	e.eventually(react, "second to be held after first", func() bool {
		st := e.explain(d, "second")
		return st.Reason.Kind == dispatch.ReasonAfter && st.Reason.Detail == "first"
	})
	// A task of the class submitted later does not hold it.
	later := spec("later", 0)
	later.Class = "a"
	e.setHold("later", "not now")
	e.submit(d, later)
	e.staysReason(d, "second", dispatch.ReasonAfter, "first")
	e.expectNoCall(attempt("second", 1), 0)
	// However first ends, second starts.
	e.finish(d, attempt("first", 1), dispatch.OutcomeFailed, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "second", attempt("second", 1)), react)
	e.wantTransitions(d, "second", dispatch.TypeSubmitted, dispatch.TypeStarted+" second#1")
	e.check(d)
}

func testAfterLapses(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	e.setHold("stuck", "not now")
	stuck := spec("stuck", 0)
	stuck.Class = "a"
	e.submit(d, stuck)
	e.submit(d, after("next", "a", time.Second))
	r := e.waitEvent(d, tid(dispatch.TypeAfterLapsed, "next", ""), react+time.Second)
	var tr dispatch.Transition
	if err := json.Unmarshal(r.Data, &tr); err != nil || tr.After != "stuck" {
		t.Errorf("task.after-lapsed data %s, want after stuck", r.Data)
	}
	e.waitEvent(d, tid(dispatch.TypeStarted, "next", attempt("next", 1)), react)
	e.wantTransitions(d, "next", dispatch.TypeSubmitted, dispatch.TypeAfterLapsed, dispatch.TypeStarted+" next#1")
	e.check(d)
}

// testRetry: a task given retries is tried again after a failed attempt,
// RetryAfter later (twice as long at each retry, where it doubles), as a
// woken attempt, until they are spent; one that then succeeds is done. An overrun is not tried again, nor an attempt whose
// work may be done though it failed; a spec that asks for retries without a
// wait, or too many, is refused.
func testRetry(t *testing.T, f Factory) {
	e := newEnv(t, f, 4)
	d := e.open("b1")
	c, cancel := ctx()
	defer cancel()
	for _, bad := range []struct {
		n     int
		after time.Duration
	}{{1, 0}, {0, time.Second}, {-1, time.Second}, {dispatch.MaxRetries + 1, time.Second}} {
		s := spec("bad", 0)
		s.Retries, s.RetryAfter = bad.n, bad.after
		if err := d.Submit(c, s); !errors.Is(err, dispatch.ErrInvalid) {
			t.Errorf("retries %d after %s: submit says %v", bad.n, bad.after, err)
		}
	}

	s := spec("flaky", 0)
	s.Retries, s.RetryAfter = 2, time.Second
	e.submit(d, s)
	for n := 1; n <= 3; n++ {
		call := e.waitCall(attempt("flaky", n))
		if n > 1 && (call.attempt.Wake == nil || call.attempt.Wake.Event != nil || call.attempt.Wake.Wait.Type != dispatch.TypeRetry ||
			call.attempt.Wake.Wait.Subject != "flaky") {
			t.Errorf("attempt %d was told %+v", n, call.attempt.Wake)
		}
		e.waitEvent(d, tid(dispatch.TypeStarted, "flaky", attempt("flaky", n)), react)
		e.finish(d, attempt("flaky", n), dispatch.OutcomeFailed, nil)
		if n == 3 {
			break
		}
		r := e.waitEvent(d, tid(dispatch.TypeRetrying, "flaky", attempt("flaky", n)), react)
		st := e.waitState(d, "flaky", dispatch.Waiting)
		if st.Reason.Kind != dispatch.ReasonWaiting || st.Reason.Wait == nil || st.Reason.Wait.Type != dispatch.TypeRetry {
			t.Errorf("a task to be tried again: %+v", st)
		}
		next := e.waitEvent(d, tid(dispatch.TypeStarted, "flaky", attempt("flaky", n+1)), react)
		if gap := next.Time.Sub(r.Time); gap < time.Second-clockSkew {
			t.Errorf("attempt %d started %s after attempt %d failed, before RetryAfter", n+1, gap, n)
		}
	}
	e.waitState(d, "flaky", dispatch.Failed)
	e.wantTransitions(d, "flaky", dispatch.TypeSubmitted,
		dispatch.TypeStarted+" flaky#1", dispatch.TypeRetrying+" flaky#1", dispatch.TypeWoken+" flaky#1",
		dispatch.TypeStarted+" flaky#2", dispatch.TypeRetrying+" flaky#2", dispatch.TypeWoken+" flaky#2",
		dispatch.TypeStarted+" flaky#3", dispatch.TypeFailed+" flaky#3")
	time.Sleep(1500 * time.Millisecond)
	e.expectNoCall(attempt("flaky", 4), 0)

	// One that succeeds on its second attempt is done.
	s = spec("again", 0)
	s.Retries, s.RetryAfter = 3, time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeStarted, "again", attempt("again", 1)), react)
	e.finish(d, attempt("again", 1), dispatch.OutcomeFailed, nil)
	e.waitEvent(d, tid(dispatch.TypeStarted, "again", attempt("again", 2)), react)
	e.finish(d, attempt("again", 2), dispatch.OutcomeDone, nil)
	e.waitState(d, "again", dispatch.Done)

	// One whose wait doubles (a notice, ADR 0152) waits
	// RetryAfter before its second attempt and twice that before its third.
	s = spec("doubling", 0)
	s.Retries, s.RetryAfter, s.RetryDoubles = 2, time.Second, true
	e.submit(d, s)
	for n := 1; n <= 2; n++ {
		e.waitEvent(d, tid(dispatch.TypeStarted, "doubling", attempt("doubling", n)), react)
		e.finish(d, attempt("doubling", n), dispatch.OutcomeFailed, nil)
		r := e.waitEvent(d, tid(dispatch.TypeRetrying, "doubling", attempt("doubling", n)), react)
		var tr dispatch.Transition
		if err := json.Unmarshal(r.Data, &tr); err != nil || tr.Wait == nil {
			t.Fatalf("task.retrying %s: %s", attempt("doubling", n), r.Data)
		}
		want := time.Duration(n) * time.Second
		if got := tr.Wait.Deadline.Sub(r.Time); got < want-clockSkew || got > want+clockSkew {
			t.Errorf("retry %d waits %s, want %s", n, got, want)
		}
		next := e.waitEvent(d, tid(dispatch.TypeStarted, "doubling", attempt("doubling", n+1)), react)
		if gap := next.Time.Sub(r.Time); gap < want-clockSkew {
			t.Errorf("attempt %d started %s after attempt %d failed, before its doubled wait %s", n+1, gap, n, want)
		}
	}
	e.finish(d, attempt("doubling", 3), dispatch.OutcomeDone, nil)
	e.waitState(d, "doubling", dispatch.Done)

	// A failed attempt whose work may be done all the same (its command
	// exited 0 past its Job's deadline: a notice that went out) is not
	// tried again, whatever retries are left.
	s = spec("sent", 0)
	s.Retries, s.RetryAfter = 3, time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeStarted, "sent", attempt("sent", 1)), react)
	ev := finishedEvent(attempt("sent", 1), dispatch.OutcomeFailed, nil)
	ev.Data, _ = json.Marshal(dispatch.Finished{Attempt: attempt("sent", 1), Outcome: dispatch.OutcomeFailed, MayHaveWorked: true})
	e.emit(d, ev)
	e.waitState(d, "sent", dispatch.Failed)
	e.wantTransitions(d, "sent", dispatch.TypeSubmitted, dispatch.TypeStarted+" sent#1", dispatch.TypeFailed+" sent#1")
	time.Sleep(1500 * time.Millisecond)
	e.expectNoCall(attempt("sent", 2), 0)

	// Nor is one whose command refused what it was given (a notice past
	// the installation's bound): it would be refused the same again.
	s = spec("refused", 0)
	s.Retries, s.RetryAfter = 3, time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeStarted, "refused", attempt("refused", 1)), react)
	ev = finishedEvent(attempt("refused", 1), dispatch.OutcomeFailed, nil)
	ev.Data, _ = json.Marshal(dispatch.Finished{Attempt: attempt("refused", 1), Outcome: dispatch.OutcomeFailed, Refused: true})
	e.emit(d, ev)
	e.waitState(d, "refused", dispatch.Failed)
	e.wantTransitions(d, "refused", dispatch.TypeSubmitted, dispatch.TypeStarted+" refused#1", dispatch.TypeFailed+" refused#1")
	time.Sleep(1500 * time.Millisecond)
	e.expectNoCall(attempt("refused", 2), 0)

	// An overrun's work may still be running: it is not tried again.
	s = spec("slow", 0)
	s.AttemptTimeout, s.Retries, s.RetryAfter = time.Second, 1, time.Second
	e.submit(d, s)
	e.waitEvent(d, tid(dispatch.TypeOverran, "slow", attempt("slow", 1)), react)
	e.waitState(d, "slow", dispatch.Failed)
	time.Sleep(1500 * time.Millisecond)
	e.expectNoCall(attempt("slow", 2), 0)
	e.check(d)
}
