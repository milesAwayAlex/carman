package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// deadline is the Job's end of a session's pod that its deadline ended,
// now, after 12 hours, naming no pod (its pods deleted), as the watcher
// recorded 2026-12-11's.
func (h *oom) deadline(job, sid string) {
	start := h.now.Add(-12 * time.Hour)
	h.jobs = append(h.jobs, kube.JobEnded{Job: job, Template: "agent-builder", By: "dispatcher", Outcome: "failed", Reason: "DeadlineExceeded",
		Started: &start, Ended: h.now, Session: sid, Why: &kube.Why{Message: "Job was active longer than specified deadline", Killed: "deadline"}})
}

// deadlineEnds are the lifecycle.session.pod.deadline records.
func (h *oom) deadlineEnds(t *testing.T) []DeadlineEnd {
	t.Helper()
	var out []DeadlineEnd
	for _, e := range h.mem.Events() {
		if e.Type != records.SessionPrefix+"pod.deadline" {
			continue
		}
		var d struct{ Detail DeadlineEnd }
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d.Detail)
	}
	return out
}

func (h *oom) deadlines(t *testing.T, after time.Duration) int {
	t.Helper()
	h.now = h.now.Add(after)
	n, err := h.runner.PodDeadlines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// R6, R10 (ADR 0146): a held session's pod that its
// deadline ended (2026-12-11 09:03: idle, two watchers registered) is put
// on record once its supervisor's last reports are in, with no turn cut,
// the commands that ran, and what wakes it; the owner is not told. Not
// before its record has taken the end, and not twice.
func TestR10_AHeldPodAtItsDeadlineIsOnRecordNotTold(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a lead's watch")
	sid := task.Sessions[0]
	pod := "lifecycle-start-x-1-abcde"
	h.working(t, pod, sid, true)
	for i, cmd := range []string{"scripts/watch_merges.sh", "scripts/watch_cpu.sh"} {
		h.report(t, pod, Report{Session: sid, Kind: KindRegistered, Command: &Command{ID: string(rune('a' + i)), Cmd: cmd, Started: h.now}})
	}
	h.report(t, pod, Report{Session: sid, Kind: KindIdle})
	h.report(t, pod, Report{Session: sid, Kind: KindHeld})
	h.now = h.now.Add(12 * time.Hour)
	h.deadline("lifecycle-start-x-1", sid)
	// The Job's end is in before the pod's last reports: not yet.
	if n := h.deadlines(t, time.Second); n != 0 {
		t.Fatalf("put on record before the session's record took the end: %d", n)
	}
	for i, cmd := range []string{"scripts/watch_merges.sh", "scripts/watch_cpu.sh"} {
		ended, code := h.now, 143
		h.report(t, pod, Report{Session: sid, Kind: KindExited, Command: &Command{ID: string(rune('a' + i)), Cmd: cmd, Started: h.now.Add(-12 * time.Hour), Exited: &ended, Code: &code}})
	}
	h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	if n := h.deadlines(t, time.Second); n != 1 {
		t.Fatalf("put on record %d", n)
	}
	ends := h.deadlineEnds(t)
	if len(ends) != 1 {
		t.Fatalf("on record: %+v", ends)
	}
	e := ends[0]
	if e.InTurn || len(e.Commands) != 2 || !e.TakenUp || e.Told || e.Ran != 12*time.Hour || e.Job != "lifecycle-start-x-1" ||
		!strings.Contains(e.Woken, "commands' ends") {
		t.Errorf("on record: %+v", e)
	}
	if len(h.told) != 0 {
		t.Errorf("told: %v", h.told)
	}
	s, _, _ := h.records.Session(ctx, sid)
	// Its record no longer names the pod (hot): the end is on record by
	// its Job's name.
	if end, ok := records.PodEndOf(s, "lifecycle-start-x-1"); !ok || end.Cause != records.EndDeadline || !end.Noted {
		t.Errorf("the pod's end on the session's record: %+v", s.PodEnds)
	}
	if n := h.deadlines(t, time.Minute); n != 0 || len(h.deadlineEnds(t)) != 1 {
		t.Errorf("put on record again: %d", n)
	}
}

// R6, R10: a turn its pod's deadline cut, of an open task, is on record
// as such and taken up by Revive (told nothing); of a task waiting on
// something of its own, which Revive does not take up, the owner is told
// so plainly, once.
func TestR10_ACutTurnAtTheDeadlineIsToldOnlyWhenNothingTakesItUp(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		h := newOOM(t)
		ctx := context.Background()
		task := h.task("a change")
		sid := task.Sessions[0]
		pod := "message-m1-x1-1-abcde"
		h.working(t, pod, sid, true)
		if waiting {
			if _, err := h.records.SetStateAs(ctx, "dispatcher", task.ID, records.Waiting, "a child"); err != nil {
				t.Fatal(err)
			}
		}
		h.now = h.now.Add(12 * time.Hour)
		h.deadline("message-m1-x1-1", sid)
		h.report(t, pod, Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
		h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
		if n := h.deadlines(t, time.Second); n != 1 {
			t.Fatalf("waiting %v: put on record %d", waiting, n)
		}
		e := h.deadlineEnds(t)[0]
		if !e.InTurn || e.TakenUp == waiting || e.Told != waiting {
			t.Errorf("waiting %v: on record %+v", waiting, e)
		}
		toOwner := 0
		for _, m := range h.told {
			if strings.HasPrefix(m, message.Owner+": ") {
				toOwner++
				has(t, "the owner's message", m, "reached its Job's deadline", "during a turn, which was cut", "Nothing wakes it again by itself",
					"is waiting", "dispatcher send session/"+sid, "after 12h0m0s")
			}
		}
		if (toOwner == 1) != waiting {
			t.Errorf("waiting %v: told the owner %d times: %v", waiting, toOwner, h.told)
		}
		if !waiting && !strings.Contains(e.Woken, "Revive") {
			t.Errorf("an open task's cut turn: %q", e.Woken)
		}
		if !waiting {
			// Revive wakes it, told its pod's deadline ended the turn.
			h.revive(t, RetryWait(0))
			if n := len(h.told); n != 1 || !strings.Contains(h.told[0], "Your pod ran past its deadline") || !strings.Contains(h.told[0], "(try 1 of 3)") {
				t.Errorf("the cut turn's wake: %v", h.told)
			}
		}
		h.deadlines(t, time.Minute)
		if len(h.deadlineEnds(t)) != 1 {
			t.Errorf("waiting %v: put on record again", waiting)
		}
	}
}

// R10: the owner's conversation, idle at its pod's 24-hour deadline with
// nothing running (2026-12-11 19:22), is on record as waiting for the next
// message; nobody is told. An end its record never takes (no report, no
// reconciler) is put on record as it is after a while.
func TestR10_AnIdlePodAtItsDeadlineWaitsForTheNextMessage(t *testing.T) {
	h := newOOM(t)
	task := h.task("main")
	sid := task.Sessions[0]
	pod := "lifecycle-attach-y-1-abcde"
	h.working(t, pod, sid, true)
	h.report(t, pod, Report{Session: sid, Kind: KindIdle})
	h.now = h.now.Add(24 * time.Hour)
	h.deadline("lifecycle-attach-y-1", sid)
	if n := h.deadlines(t, deadlineSettle-time.Second); n != 0 {
		t.Fatalf("put on record while its record may still take the end: %d", n)
	}
	if n := h.deadlines(t, time.Second); n != 1 {
		t.Fatalf("not put on record after the wait: %d", n)
	}
	e := h.deadlineEnds(t)[0]
	if e.InTurn || len(e.Commands) != 0 || !e.TakenUp || e.Told || !strings.Contains(e.Woken, "the next message to it wakes it") {
		t.Errorf("on record: %+v", e)
	}
	if len(h.told) != 0 {
		t.Errorf("told: %v", h.told)
	}
}

// R6 (ADR 0140, ADR 0146): a pod its deadline ended
// that the reconciler finds gone has its end read from its Job's, which
// names no pod (its pods were deleted), by the Job's name: the cut turn
// is on record as its deadline's, and then the end as such.
func TestR6_TheReconcilerReadsADeadlineJobsEndThatNamesNoPod(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	pod := "message-m2-x2-1-fghij"
	h.working(t, pod, sid, true)
	h.now = h.now.Add(12 * time.Hour)
	h.deadline("message-m2-x2-1", sid)
	h.deadline("message-m2-x2-10", sid) // another Job whose name begins the same
	h.jobs[1].Session = "another"
	if n := h.gone(t, pod, 2*time.Minute); n != 1 {
		t.Fatalf("reconciled %d", n)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if end, ok := records.PodEndOf(s, pod); s.TurnPod != pod || !ok || end.Cause != records.EndDeadline {
		t.Fatalf("the reconciler's: turn pod %q, ends %+v", s.TurnPod, s.PodEnds)
	}
	if n := h.deadlines(t, time.Second); n != 1 {
		t.Fatalf("put on record %d", n)
	}
	if e := h.deadlineEnds(t)[0]; !e.InTurn || e.Pod != pod || !e.TakenUp {
		t.Errorf("on record: %+v", e)
	}
	s, _, _ = h.records.Session(ctx, sid)
	if len(s.PodEnds) != 1 || !s.PodEnds[0].Noted || s.PodEnds[0].Job != "message-m2-x2-1" {
		t.Errorf("the session's ends: %+v", s.PodEnds)
	}
}

// R10 (review of ADR 0146, 2): the end is on record
// before the owner is told; a tell that fails is tried at the next pass
// from the record, and once it went, it is on record and not told again.
func TestR10_ATellThatFailedIsToldAtTheNextPassOnce(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	pod := "message-m3-x3-1-abcde"
	h.working(t, pod, sid, true)
	if _, err := h.records.SetStateAs(ctx, "dispatcher", task.ID, records.Escalated, "stuck"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(12 * time.Hour)
	h.deadline("message-m3-x3-1", sid)
	h.report(t, pod, Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	tell := h.runner.Tell
	tries := 0
	h.runner.Tell = func(ctx context.Context, to, body string) error {
		tries++
		if tries == 1 {
			return errors.New("the dispatcher is away")
		}
		return tell(ctx, to, body)
	}
	h.now = h.now.Add(time.Second)
	if n, err := h.runner.PodDeadlines(ctx); n != 1 || err == nil {
		t.Fatalf("the first pass: %d, %v", n, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); len(s.PodEnds) != 1 || !s.PodEnds[0].Noted || s.PodEnds[0].Untold == "" {
		t.Fatalf("on record before the owner is told: %+v", s.PodEnds)
	}
	for range 3 {
		if n := h.deadlines(t, time.Minute); n != 0 {
			t.Errorf("put on record again: %d", n)
		}
	}
	if tries != 2 || len(h.told) != 1 || !strings.Contains(h.told[0], "is escalated") {
		t.Errorf("tries %d, told %v", tries, h.told)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.PodEnds[0].Untold != "" {
		t.Errorf("still to be told: %+v", s.PodEnds)
	}
	if ends := h.deadlineEnds(t); len(ends) != 1 || !ends[0].Told || ends[0].TakenUp {
		t.Errorf("on record: %+v", ends)
	}
}

// R10 (second review of ADR 0146, A): a tell taken on record by another
// pass or dispatcher is not told again while its lease runs; one whose
// teller stopped before telling is told once the lease has passed.
func TestR10_ATellTakenByAnotherIsNotToldTwice(t *testing.T) {
	h := newOOM(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	pod := "message-m4-x4-1-abcde"
	h.working(t, pod, sid, true)
	if _, err := h.records.SetStateAs(ctx, "dispatcher", task.ID, records.Escalated, "stuck"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(12 * time.Hour)
	h.deadline("message-m4-x4-1", sid)
	h.report(t, pod, Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, pod, Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	// Another took the tell, and stopped: on record, its lease from now.
	tell := h.runner.Tell
	h.runner.Tell = func(context.Context, string, string) error { return errors.New("stopped") }
	h.now = h.now.Add(time.Second)
	h.runner.PodDeadlines(ctx)
	h.runner.Tell = tell
	if s, _, _ := h.records.Session(ctx, sid); len(s.PodEnds) != 1 || s.PodEnds[0].Telling.IsZero() || s.PodEnds[0].Untold == "" {
		t.Fatalf("the tell is not taken on record: %+v", s.PodEnds)
	}
	h.deadlines(t, tellLease-time.Second)
	if len(h.told) != 0 {
		t.Fatalf("told while another's lease ran: %v", h.told)
	}
	h.deadlines(t, time.Second)
	h.deadlines(t, time.Minute)
	if len(h.told) != 1 {
		t.Errorf("told %d times after the lease: %v", len(h.told), h.told)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.PodEnds[0].Untold != "" || !s.PodEnds[0].Telling.IsZero() {
		t.Errorf("not on record as told: %+v", s.PodEnds)
	}
}
