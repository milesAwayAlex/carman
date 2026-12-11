package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/slots"
)

// oom is the reviving harness with the dispatcher's log of Jobs' ends and
// build slots, as the runner reads them for a pod's end (ADR new-oom-told).
type oom struct {
	*reviving
	jobs  []kube.JobEnded
	slots []dispatch.Event
}

func newOOM(t *testing.T) *oom {
	h := &oom{reviving: newReviving(t)}
	h.runner.JobEnds = func(context.Context) ([]kube.JobEnded, error) { return h.jobs, nil }
	h.runner.SlotRecords = func(_ context.Context, since time.Time) ([]dispatch.Event, error) {
		var out []dispatch.Event
		for _, e := range h.slots {
			if !e.Time.Before(since) {
				out = append(out, e)
			}
		}
		return out, nil
	}
	return h
}

// slot puts a build slot's event of a pod in the log.
func (h *oom) slot(typ, lease, pod, what string) {
	b, _ := json.Marshal(slots.Record{Lease: lease, Pod: pod, What: what})
	h.slots = append(h.slots, dispatch.Event{ID: typ + "/" + lease, Type: typ, Subject: lease, Time: h.now, Data: b})
}

// killed is the Job's end of a pod killed for memory at 8Gi, now.
func (h *oom) killed(pod string) {
	start := h.now.Add(-5 * time.Minute)
	h.jobs = append(h.jobs, kube.JobEnded{Job: "job-" + pod, Template: "agent-builder", By: "dispatcher", Outcome: "failed", Reason: "BackoffLimitExceeded",
		Started: &start, Ended: h.now, Why: &kube.Why{Pod: pod, Termination: "OOMKilled", Killed: "memory", MemoryLimit: "8Gi"}})
}

// working starts a pod for a session and a turn in it.
func (h *oom) working(t *testing.T, pod, sid string, first bool) {
	t.Helper()
	h.pod(pod, sid)
	lc := Woken
	if first {
		lc = Start
	}
	h.report(t, pod, Report{Session: sid, Kind: KindPod, Lifecycle: lc, Harness: "2.1.332"})
	h.report(t, pod, Report{Session: sid, Kind: KindTurn})
}

// gone takes a pod away without its supervisor's word, and runs the
// reconciler a while later.
func (h *oom) gone(t *testing.T, pod string, after time.Duration) int {
	t.Helper()
	delete(h.api.pods, pod)
	h.now = h.now.Add(after)
	list, _ := h.records.Sessions(context.Background(), records.SessionFilter{})
	n, err := h.runner.Reconcile(context.Background(), list)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// asked puts on the session's record that it asked the model now, as
// the meter's records do.
func (h *oom) asked(t *testing.T, sid string) {
	t.Helper()
	if _, err := h.records.SessionEvent(context.Background(), sid, "meter", nil, func(x *records.Session) error { x.LastRequest = h.now; return nil }); err != nil {
		t.Fatal(err)
	}
}

func has(t *testing.T, what, text string, words ...string) {
	t.Helper()
	for _, w := range words {
		if !strings.Contains(text, w) {
			t.Errorf("%s does not say %q: %s", what, w, text)
		}
	}
}

// A session whose pod was killed for memory is woken told so: at what
// limit and when, the how-manyeth in its task, the heavy commands its pod
// held build slots for, what is kept and what not, and not to run it
// again as it was but narrow it, bound it or leave it to CI, or escalate.
func TestOOM_AMemoryKillIsToldWithItsLimitCountAndHeavyCommands(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.working(t, "p1", sid, true)
	h.slot(slots.TypeTaken, "l1", "p1", "pnpm run typecheck")
	h.slot(slots.TypeTaken, "l2", "p1", "go build ./...")
	h.slot(slots.TypeGiven, "l2", "p1", "go build ./...")
	h.slot(slots.TypeTaken, "l3", "p-other", "pnpm test")
	h.killed("p1")
	if n := h.gone(t, "p1", 2*time.Minute); n != 1 {
		t.Fatalf("reconciled %d", n)
	}
	s, _, _ := h.records.Session(ctx, sid)
	end, ok := records.PodEndOf(s, s.TurnPod)
	if s.TurnFailed.IsZero() || s.TurnPod != "p1" || !ok || end.Cause != records.EndMemory || end.Limit != "8Gi" || end.Nth != 1 ||
		len(end.Heavy) != 1 || end.Heavy[0].What != "pnpm run typecheck" {
		t.Fatalf("the kill is not on the session's turn: %+v", s)
	}
	h.revive(t, RetryWait(0))
	if len(h.told) != 1 {
		t.Fatalf("not woken: %v", h.told)
	}
	has(t, "the wake", h.told[0], "killed for memory at 08:", "its memory limit of 8Gi", "the 1st memory kill in your task "+task.ID,
		"the 3rd escalates it to the owner", "`pnpm run typecheck` (since", "Kept: /session", "this conversation", "timed messages", "child tasks",
		"Not kept: the turn", "Do not run it again as it was", "narrow it", "bound it", "leave a whole-repository check to CI",
		"dispatcher task state "+task.ID+" escalated 'WHY'", "(try 1 of 3)")
	if strings.Contains(h.told[0], "go build") || strings.Contains(h.told[0], "pnpm test") {
		t.Errorf("a slot given back, or another pod's, is told: %s", h.told[0])
	}
}

// The reconciler waits a little for the Job's end of a pod found gone
// (it ends seconds after its pod), and past PodEndWait goes on without
// it: the session is woken as before, told only that its pod ended.
func TestOOM_TheReconcilerWaitsForTheJobsEndThenGoesOn(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.working(t, "p1", sid, true)
	h.now = h.now.Add(time.Hour) // a long turn: its record unchanged since (review 5)
	if n := h.gone(t, "p1", time.Minute); n != 0 {
		t.Fatalf("reconciled before the Job's end came or the wait passed: %d", n)
	}
	if n := h.gone(t, "p1", PodEndWait-time.Second); n != 0 {
		t.Fatalf("reconciled before the wait passed: %d", n)
	}
	if n := h.gone(t, "p1", time.Second); n != 1 {
		t.Fatalf("not reconciled after the wait: %d", n)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.TurnFailed.IsZero() || len(s.PodEnds) != 0 {
		t.Fatalf("%+v", s)
	}
	h.revive(t, RetryWait(0))
	if len(h.told) != 1 || !strings.Contains(h.told[0], "its pod ended during the turn") || strings.Contains(h.told[0], "memory") {
		t.Fatalf("told %v", h.told)
	}
}

// An eviction is said as such: the kubelet's words, the node's shortage
// and not the pod's limit; it is no kill for memory, and is not counted.
// Its supervisor said the pod was ending (the eviction's grace): Revive
// finds the end the reconciler never saw.
func TestOOM_AnEvictionIsSaidAsSuch(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.working(t, "p1", sid, true)
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	h.jobs = append(h.jobs, kube.JobEnded{Job: "job-p1", Outcome: "failed", Ended: h.now, Why: &kube.Why{Pod: "p1", PodReason: "Evicted",
		PodMessage: "The node was low on resource: memory. Threshold quantity: 100Mi, available: 81Mi.", MemoryLimit: "8Gi"}})
	h.revive(t, RetryWait(0))
	if len(h.told) != 1 {
		t.Fatalf("not woken: %v", h.told)
	}
	has(t, "the wake", h.told[0], "evicted from its node at", "The node was low on resource: memory", "did not reach its own memory limit (8Gi)",
		"the node as a whole ran short", "Kept: /session", "If your last turn ran a heavy command, do not run it again as it was", "(try 1 of 3)")
	if strings.Contains(h.told[0], "memory kill") || strings.Contains(h.told[0], "killed for memory") {
		t.Errorf("an eviction is told as a kill for memory: %s", h.told[0])
	}
	s, _, _ := h.records.Session(ctx, sid)
	if e, ok := records.PodEndOf(s, "p1"); !ok || e.Cause != records.EndEvicted || e.Nth != 0 {
		t.Fatalf("the eviction on record: %+v", s.PodEnds)
	}
}

// The defect of 12-09 and 12-10: Revive sent "try 2" and "try 3" to a
// session already working again, as the failed-turn mark clears only
// when the next turn ends well. While the revived session is in a turn,
// no further try is sent and the task is not escalated; once a turn of
// it fails again, the tries go on.
func TestOOM_NoFurtherTryWhileTheRevivedSessionIsInATurn(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.working(t, "p1", sid, true)
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "API Error: 529 overloaded"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	h.revive(t, RetryWait(0))
	if len(h.told) != 1 || !strings.Contains(h.told[0], "try 1 of 3") {
		t.Fatalf("try 1: %v", h.told)
	}
	h.working(t, "p2", sid, false) // woken by it, and working: a long turn, asking the model
	for i := range 8 {
		h.asked(t, sid)
		if n := h.revive(t, 25*time.Minute); n != 0 {
			t.Fatalf("acted on a session in a turn %d minutes on", (i+1)*25)
		}
	}
	if len(h.told) != 1 || len(h.escalated) != 0 {
		t.Fatalf("a working session was sent a try, or its task escalated: told %v, escalated %v", h.told, h.escalated)
	}
	if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Open {
		t.Fatalf("the task: %s", got.State)
	}
	h.report(t, "p2", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "API Error: 529 overloaded"})
	h.revive(t, RetryWait(1))
	if len(h.told) != 2 || !strings.Contains(h.told[1], "try 2 of 3") {
		t.Fatalf("try 2 after the next failure: %v", h.told)
	}
}

// The five-kills loop of 12-09 and 12-10 (session a43e16d5, task
// t1209-2203-cc903ffe): a session killed for memory, woken, working again
// on the same heavy command, killed again; a turn that ended well between
// two kills gave it its tries again, so nothing stopped it. Now each wake
// says which kill it is, the second that the next escalates, and the
// third escalates the task with the facts instead of waking the session.
// No further try comes while a woken session works, and nothing wakes it
// after the escalation until the owner sets the task open.
func TestOOM_TheFiveKillsLoopEndsAtTheThird(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.working(t, "p1", sid, true)
	h.slot(slots.TypeTaken, "l1", "p1", "scripts/typecheck.sh")
	h.killed("p1")
	h.gone(t, "p1", time.Minute)
	h.revive(t, RetryWait(0))
	if len(h.told) != 1 {
		t.Fatalf("kill 1 not woken: %v", h.told)
	}
	has(t, "wake 1", h.told[0], "the 1st memory kill", "`scripts/typecheck.sh`", "(try 1 of 3)")

	// Woken, it works, and its turn ends well: its tries start again.
	h.working(t, "p2", sid, false)
	h.revive(t, RetryWait(1))
	h.report(t, "p2", Report{Session: sid, Kind: KindIdle})
	// The next turn runs the same command, and is killed.
	h.report(t, "p2", Report{Session: sid, Kind: KindTurn})
	h.slot(slots.TypeTaken, "l2", "p2", "scripts/typecheck.sh")
	h.killed("p2")
	h.gone(t, "p2", time.Minute)
	h.revive(t, RetryWait(0))
	if len(h.told) != 2 {
		t.Fatalf("kill 2 not woken once: %v", h.told)
	}
	has(t, "wake 2", h.told[1], "the 2nd memory kill in your task "+task.ID, "the next one escalates it to the owner instead of waking you", "(try 1 of 3)")

	// Woken again, it is killed a third time in its turn.
	h.working(t, "p3", sid, false)
	h.slot(slots.TypeTaken, "l3", "p3", "scripts/typecheck.sh")
	h.killed("p3")
	h.gone(t, "p3", time.Minute)
	if n := h.revive(t, 0); n != 1 || len(h.escalated) != 1 || len(h.told) != 2 {
		t.Fatalf("kill 3: acted %d, escalated %v, told %d", n, h.escalated, len(h.told))
	}
	has(t, "the escalation", h.escalated[0], "killed for memory at its limit of 8Gi", "the 3rd memory kill in this task", "scripts/typecheck.sh",
		"It is not woken again blind", "Setting the task open wakes it", "leave the whole-repository check to CI")
	got, _, _ := h.records.Task(ctx, task.ID)
	if got.State != records.Escalated || !strings.Contains(got.Waits, "3rd memory kill") {
		t.Fatalf("the task: %s %q", got.State, got.Waits)
	}
	for range 4 {
		h.revive(t, time.Hour)
	}
	if len(h.told) != 2 || len(h.escalated) != 1 {
		t.Fatalf("woken or escalated again after the third kill: told %v, escalated %v", h.told, h.escalated)
	}

	// The owner sets it open: it is woken, told of the third kill, not
	// escalated again for it; a fourth escalates again.
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Open, ""); err != nil {
		t.Fatal(err)
	}
	h.revive(t, RetryWait(0))
	if len(h.told) != 3 || len(h.escalated) != 1 {
		t.Fatalf("set open: told %v, escalated %v", h.told, h.escalated)
	}
	has(t, "the wake after the owner", h.told[2], "the 3rd memory kill in your task")
	h.working(t, "p4", sid, false)
	h.killed("p4")
	h.gone(t, "p4", time.Minute)
	if h.revive(t, 0); len(h.escalated) != 2 || !strings.Contains(h.escalated[1], "4th memory kill") {
		t.Fatalf("kill 4: escalated %v", h.escalated)
	}
}

// A pod killed for memory while its session was between turns, a
// registered command running: the note of what ended with it says why
// it went; at the task's third kill it is not sent, and the task is
// escalated instead.
func TestOOM_ANoteOfCommandsEndedWithAKilledPodSaysWhy(t *testing.T) {
	h := newOOM(t)
	task := h.task("a change")
	sid := task.Sessions[0]
	kill := func(pod string) {
		h.working(t, pod, sid, pod == "p1")
		h.report(t, pod, Report{Session: sid, Kind: KindRegistered, Command: &Command{ID: pod, Cmd: "pnpm -r run build", Started: h.now}})
		h.report(t, pod, Report{Session: sid, Kind: KindIdle})
		h.report(t, pod, Report{Session: sid, Kind: KindHeld})
		h.killed(pod)
		h.gone(t, pod, time.Minute)
	}
	kill("p1")
	if len(h.told) != 1 {
		t.Fatalf("not told: %v", h.told)
	}
	has(t, "the note", h.told[0], "`pnpm -r run build`", "killed for memory", "8Gi", "the 1st memory kill", "Do not run it again as it was")
	kill("p2")
	kill("p3")
	h.revive(t, 0)
	if len(h.told) != 2 || len(h.escalated) != 1 || !strings.Contains(h.escalated[0], "3rd memory kill") {
		t.Fatalf("the third kill: told %v, escalated %v", h.told, h.escalated)
	}
	if n := h.revive(t, time.Hour); n != 0 || len(h.told) != 2 {
		t.Fatalf("woken after its task was escalated: %v", h.told)
	}
	// The owner sets it open: the session is woken, told of the kill
	// (review 1), and the task is not escalated again for it.
	if _, err := h.records.SetStateAs(context.Background(), "owner", task.ID, records.Open, ""); err != nil {
		t.Fatal(err)
	}
	h.revive(t, RetryWait(0))
	if len(h.told) != 3 || len(h.escalated) != 1 {
		t.Fatalf("set open: told %v, escalated %v", h.told, h.escalated)
	}
	has(t, "the wake after the owner", h.told[2], "killed for memory", "the 3rd memory kill in your task", "Do not run it again as it was")
}

// The same pod's end read again (the reconciler after Revive, review 3)
// keeps its place among the kills and its escalation.
func TestOOM_AnEndReadAgainKeepsItsEscalation(t *testing.T) {
	var s records.Session
	records.AddPodEnd(&s, PodEnd{Pod: "p3", Cause: records.EndMemory, Nth: 3, Escalated: true})
	records.AddPodEnd(&s, PodEnd{Pod: "p3", Cause: records.EndMemory, Nth: 4})
	if e, _ := records.PodEndOf(s, "p3"); len(s.PodEnds) != 1 || !e.Escalated || e.Nth != 3 || escalates(e) {
		t.Fatalf("%+v", s.PodEnds)
	}
}

// A third kill for memory of a task waiting on something of its own
// escalates it too (review 4): nothing else would wake it.
func TestOOM_AWaitingTasksThirdKillEscalatesIt(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	for i, pod := range []string{"p1", "p2", "p3"} {
		h.working(t, pod, sid, i == 0)
		if i == 2 {
			if _, err := h.records.SetStateAs(ctx, "dispatcher", task.ID, records.Waiting, "a child"); err != nil {
				t.Fatal(err)
			}
		}
		h.killed(pod)
		h.gone(t, pod, time.Minute)
		h.revive(t, RetryWait(0))
	}
	if len(h.escalated) != 1 || !strings.Contains(h.escalated[0], "3rd memory kill") {
		t.Fatalf("escalated %v", h.escalated)
	}
	told := len(h.told)
	if h.revive(t, time.Hour); len(h.told) != told || len(h.escalated) != 1 {
		t.Fatalf("acted on after the escalation: told %v, escalated %v", h.told, h.escalated)
	}
}

// No try is sent while a wake of the session is on its way (the note of
// its commands, waiting for room or a place: review 6); the dispatcher's
// log not read, the session is woken as before (review 7).
func TestOOM_NoTryWhileAWakeIsOnItsWayAndALogNotReadWakesAsBefore(t *testing.T) {
	h := newOOM(t)
	sid := h.task("a change").Sessions[0]
	open := true
	h.records.Waits = func(context.Context, string) (message.SessionWaits, error) {
		return message.SessionWaits{Open: open}, nil
	}
	h.runner.JobEnds = func(context.Context) ([]kube.JobEnded, error) { return nil, errors.New("the log is away") }
	h.working(t, "p1", sid, true)
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	if n := h.revive(t, 30*time.Minute); n != 0 || len(h.told) != 0 {
		t.Fatalf("a try with a wake on its way: %v", h.told)
	}
	open = false
	h.revive(t, time.Minute)
	if len(h.told) != 1 || !strings.Contains(h.told[0], "its pod was ended during the turn") || !strings.Contains(h.told[0], "try 1 of 3") {
		t.Fatalf("told %v", h.told)
	}
}

// The review of slice/oom-told, 2: a session killed in a turn (p1), woken,
// whose new pod (p2) is killed before a turn began in it, is told of p2's
// end, not p1's again; and p2's kill, its task's third, escalates it.
func TestOOM_AWakesPodKilledBeforeATurnIsTheOneTold(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.working(t, "p1", sid, true)
	h.killed("p1")
	h.gone(t, "p1", time.Minute)
	h.revive(t, RetryWait(0))
	has(t, "wake 1", h.told[0], "the 1st memory kill", "(try 1 of 3)")
	// Woken in p2, killed before its harness began a turn.
	h.pod("p2", sid)
	h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "2.1.332"})
	h.now = h.now.Add(3 * time.Minute)
	h.killed("p2")
	h.gone(t, "p2", time.Minute)
	if s, _, _ := h.records.Session(ctx, sid); s.TurnPod != "p2" {
		t.Fatalf("the failed turn's pod: %q", s.TurnPod)
	}
	h.revive(t, RetryWait(1))
	if len(h.told) != 2 {
		t.Fatalf("not woken after p2: %v", h.told)
	}
	has(t, "wake 2", h.told[1], "the 2nd memory kill", "the next one escalates it", "(try 2 of 3)")
	// And again: the third kill escalates, though no turn began in p3.
	h.pod("p3", sid)
	h.report(t, "p3", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "2.1.332"})
	h.now = h.now.Add(3 * time.Minute)
	h.killed("p3")
	h.gone(t, "p3", time.Minute)
	h.revive(t, 0)
	if len(h.told) != 2 || len(h.escalated) != 1 || !strings.Contains(h.escalated[0], "3rd memory kill") {
		t.Fatalf("p3: told %v, escalated %v", h.told, h.escalated)
	}
}

// The review of slice/oom-told, 3: Revive's holds are bounded. A revived
// turn that has asked nothing of the model for HoldLimit, or a wake of
// the session that has not come in HoldLimit, has its task escalated,
// once; not sooner.
func TestOOM_AHoldWithNothingHeardEscalatesAfterHoldLimit(t *testing.T) {
	t.Run("a turn that asks nothing", func(t *testing.T) {
		h := newOOM(t)
		ctx := context.Background()
		task := h.task("a change")
		sid := task.Sessions[0]
		h.working(t, "p1", sid, true)
		h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "API Error: 529 overloaded"})
		h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
		h.revive(t, RetryWait(0))
		h.working(t, "p2", sid, false)
		h.asked(t, sid)
		if n := h.revive(t, HoldLimit-time.Minute); n != 0 || len(h.escalated) != 0 {
			t.Fatalf("escalated before HoldLimit: %v", h.escalated)
		}
		if n := h.revive(t, time.Minute); n != 1 || len(h.escalated) != 1 || len(h.told) != 1 {
			t.Fatalf("a hung turn: acted %d, told %v, escalated %v", n, h.told, h.escalated)
		}
		has(t, "the escalation", h.escalated[0], "woken again (try 1 of 3)", "in a turn that has asked nothing of the model since")
		if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Escalated {
			t.Fatalf("the task: %s", got.State)
		}
		h.revive(t, 2*HoldLimit)
		if len(h.escalated) != 1 {
			t.Fatalf("escalated again: %v", h.escalated)
		}
	})
	t.Run("a wake that does not come", func(t *testing.T) {
		h := newOOM(t)
		sid := h.task("a change").Sessions[0]
		h.records.Waits = func(context.Context, string) (message.SessionWaits, error) {
			return message.SessionWaits{Open: true}, nil
		}
		h.working(t, "p1", sid, true)
		h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
		h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
		if n := h.revive(t, HoldLimit-time.Minute); n != 0 {
			t.Fatal("escalated before HoldLimit")
		}
		if n := h.revive(t, time.Minute); n != 1 || len(h.escalated) != 1 || len(h.told) != 0 {
			t.Fatalf("a wake that does not come: acted %d, told %v, escalated %v", n, h.told, h.escalated)
		}
		has(t, "the escalation", h.escalated[0], "a wake of it, on its way, has not come since")
	})
}

// The review of slice/oom-told, 4: a pod whose Job's end is in the log
// and says nothing of it (the Job succeeded) is put on record at once,
// not after PodEndWait; another session's Job of a like name is no
// such end.
func TestOOM_APodWhoseJobSucceededIsNotWaitedFor(t *testing.T) {
	h := newOOM(t)
	sid := h.task("a change").Sessions[0]
	h.working(t, "job7-abcde", sid, true)
	h.report(t, "job7-abcde", Report{Session: sid, Kind: KindIdle})
	h.jobs = append(h.jobs, kube.JobEnded{Job: "job7", Outcome: "succeeded", Ended: h.now, Session: "another"})
	if n := h.gone(t, "job7-abcde", time.Minute); n != 0 {
		t.Fatalf("another session's Job taken for this pod's: reconciled %d", n)
	}
	h.jobs = append(h.jobs, kube.JobEnded{Job: "job7", Outcome: "succeeded", Ended: h.now, Session: kube.LabelValue(sid)})
	if n := h.gone(t, "job7-abcde", time.Second); n != 1 {
		t.Fatalf("waited for a Job's end that is there: reconciled %d", n)
	}
}
