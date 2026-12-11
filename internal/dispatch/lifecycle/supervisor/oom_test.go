package supervisor

import (
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/memwatch"
)

func aKill(at time.Time, kills int64) memwatch.Kill {
	return memwatch.Kill{At: at, Kills: kills, Events: memwatch.Events{OOM: kills, Kill: kills},
		Memory: memwatch.Memory{Limit: 8 << 30, Peak: 8 << 30}, SampledAt: at.Add(-5 * time.Second),
		Largest: []memwatch.Process{
			{PID: 312, RSS: 7900 << 20, Cmd: "node tsc -p tsconfig.json", Gone: true},
			{PID: 20, RSS: 212 << 20, Cmd: "claude --resume x"},
		}}
}

func (d *fakeD) told() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, m := range d.queue {
		out = append(out, m.Body)
	}
	return out
}

// TestR10_AKillForMemoryIsRecordedAndToldToTheSession: the watcher's find
// is reported (lifecycle.session.oom: the limit, the peak, the largest
// processes, the one gone) and the session is told, as a message to
// itself, which process was killed for memory and what to do instead of
// running it again (ADR new-oom-contain).
func TestR10_AKillForMemoryIsRecordedAndToldToTheSession(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Woken)
	s.oomReady()
	at := time.Date(2026, 12, 10, 8, 45, 28, 0, time.UTC)
	s.MemoryKilled(aKill(at, 1))
	s.settle(5 * time.Second)
	waitTold(t, d, 1)
	var oom *runner.OOM
	for _, r := range d.reports {
		if r.Kind == runner.KindOOM {
			oom = r.OOM
		}
	}
	if oom == nil || oom.Kills != 1 || oom.Total != 1 || oom.Limit != 8<<30 || oom.Peak != 8<<30 ||
		len(oom.Largest) != 2 || !oom.Largest[0].Gone || oom.Largest[0].Cmd != "node tsc -p tsconfig.json" || oom.InTurn {
		t.Fatalf("reported: %+v", oom)
	}
	body := d.told()[0]
	for _, want := range []string{
		"killed a process of this pod for memory at 08:45:28 UTC",
		"memory limit of 8.0 GiB (its peak so far 8.0 GiB)",
		"Killed: most likely `node tsc -p tsconfig.json` (pid 312, 7.7 GiB resident at 08:45:23 UTC)",
		"- `claude --resume x` (pid 20): 212 MiB\n",
		"\"Killed\" (signal 9, exit 137, or its package manager's failure)",
		"narrow it", "bound it (a smaller heap, such as NODE_OPTIONS=--max-old-space-size=4096;", "leave the whole-repository check to CI",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the session was not told %q:\n%s", want, body)
		}
	}
}

// TestR10_KillsInAMinuteAreToldTogether: a kill within tellGap of the
// last told is held and told with the others then, as one message with
// their count; each is on record at once; one held as the pod ends is told
// before it goes.
func TestR10_KillsInAMinuteAreToldTogether(t *testing.T) {
	old := tellGap
	tellGap = 300 * time.Millisecond
	t.Cleanup(func() { tellGap = old })
	s, d, _ := newSupervisor(t, runner.Woken)
	s.oomReady()
	at := time.Now()
	s.MemoryKilled(aKill(at, 1))
	waitTold(t, d, 1)
	s.MemoryKilled(aKill(at.Add(time.Second), 1))
	s.MemoryKilled(aKill(at.Add(2*time.Second), 2))
	s.settle(5 * time.Second)
	if n := countKind(d, runner.KindOOM); n != 3 {
		t.Fatalf("on record: %d oom reports, want 3", n)
	}
	if n := len(d.told()); n != 1 {
		t.Fatalf("told %d within the gap, want 1", n)
	}
	waitTold(t, d, 2)
	if b := d.told()[1]; !strings.Contains(b, "killed 3 processes of this pod") {
		t.Fatalf("the held kills: %s", b)
	}
	// Held as the pod ends: told then.
	s.MemoryKilled(aKill(at.Add(3*time.Second), 1))
	if n := len(d.told()); n != 2 {
		t.Fatalf("told %d, the last held", n)
	}
	s.flushKills(time.Now().Add(time.Second))
	if n := len(d.told()); n != 3 {
		t.Fatalf("told %d after the flush, want 3", n)
	}
	// Found after the pod's end began: on record, not told.
	s.MemoryKilled(aKill(at.Add(4*time.Second), 1))
	s.settle(5 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n, r := len(d.told()), countKind(d, runner.KindOOM); n != 3 || r != 5 {
		t.Fatalf("after the end: told %d, recorded %d", n, r)
	}
	// Nothing seen by the watcher: said so.
	k := aKill(at, 1)
	k.Largest = nil
	if w := KillWords(k); !strings.Contains(w, "not one the watcher had seen") {
		t.Fatalf("no sample: %s", w)
	}
}

// TestR10_AFlushAsTheGapsTimerFiresTellsTheHeldKillOnce: the pod's end
// and the gap's timer at about the same moment tell the held kill once,
// whichever comes first.
func TestR10_AFlushAsTheGapsTimerFiresTellsTheHeldKillOnce(t *testing.T) {
	old := tellGap
	t.Cleanup(func() { tellGap = old })
	for i := range 40 {
		tellGap = time.Duration(1+i%5) * time.Millisecond
		s, d, _ := newSupervisor(t, runner.Woken)
		s.oomReady()
		s.MemoryKilled(aKill(time.Now(), 1))
		waitTold(t, d, 1)
		s.MemoryKilled(aKill(time.Now(), 1)) // held for the gap
		time.Sleep(time.Duration(i%7) * 500 * time.Microsecond)
		s.flushKills(time.Now().Add(2 * time.Second))
		time.Sleep(10 * time.Millisecond) // a timer that fired late finds nothing
		if n := len(d.told()); n != 2 {
			t.Fatalf("try %d: told %d, want 2", i, n)
		}
	}
}

// TestR10_ASetUpThatFailedSaysTheKillsDuringIt: kills held for the pod's
// report, which a failed set-up never makes, are said in the failure.
func TestR10_ASetUpThatFailedSaysTheKillsDuringIt(t *testing.T) {
	s, _, _ := newSupervisor(t, runner.Woken)
	if w := s.earlyKillWords(); w != "" {
		t.Fatalf("no kill: %q", w)
	}
	s.MemoryKilled(aKill(time.Date(2026, 12, 10, 8, 45, 28, 0, time.UTC), 2))
	if w := s.earlyKillWords(); !strings.Contains(w, "the kernel killed 2 process(es) for memory during it (the pod reached its memory limit of 8.0 GiB") ||
		!strings.Contains(w, "most likely `node tsc -p tsconfig.json`") {
		t.Fatalf("held kills: %q", w)
	}
}

func countKind(d *fakeD, kind string) int {
	n := 0
	for _, k := range d.kinds() {
		if k == kind {
			n++
		}
	}
	return n
}

func waitTold(t *testing.T, d *fakeD, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(d.told()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("told %d, want %d", len(d.told()), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestR10_AKillBeforeThePodsReportWaitsForIt: a kill the watcher finds
// before the pod's own report (its set-up, a plugin's install) is reported
// and told only once that report has been taken: one before it would be
// refused as another pod's (ADR new-oom-contain).
func TestR10_AKillBeforeThePodsReportWaitsForIt(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	s.MemoryKilled(aKill(time.Now(), 1))
	time.Sleep(50 * time.Millisecond)
	if n := countKind(d, runner.KindOOM); n != 0 || len(d.told()) != 0 {
		t.Fatalf("reported %d, told %d before the pod's report", n, len(d.told()))
	}
	wait(t, run(t, s), 5*time.Second)
	if k := d.kinds(); len(k) < 2 || k[0] != runner.KindPod || !slices.Contains(k, runner.KindOOM) {
		t.Fatalf("reports: %v", k)
	}
	// Told: a message to itself, which a turn was given.
	turns := h.all()
	if len(turns) == 0 || !strings.Contains(turns[len(turns)-1].Prompt, "killed a process of this pod for memory") {
		t.Fatalf("turns: %+v", turns)
	}
}

// TestR10_ThePodsEndWaitsForATellUnderWay: a tell still being sent as the
// pod ends is waited for, until the end's deadline.
func TestR10_ThePodsEndWaitsForATellUnderWay(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Woken)
	s.oomReady()
	d.slow = 300 * time.Millisecond
	s.MemoryKilled(aKill(time.Now(), 1))
	start := time.Now()
	s.flushKills(time.Now().Add(5 * time.Second))
	if len(d.told()) != 1 || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("told %d after %s", len(d.told()), time.Since(start))
	}
	// A deadline passed: not waited for longer.
	s2, d2, _ := newSupervisor(t, runner.Woken)
	s2.oomReady()
	d2.slow = 2 * time.Second
	s2.MemoryKilled(aKill(time.Now(), 1))
	start = time.Now()
	s2.flushKills(time.Now().Add(100 * time.Millisecond))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the end waited %s past its deadline", took)
	}
}

// TestR10_TheCauseAndTheAdviceFollowTheMemory: a pod far below its limit
// is told the node ran out of memory; the heap advised is half the
// limit, none where it is unknown; a small process gone since is said
// possibly to have ended on its own.
func TestR10_TheCauseAndTheAdviceFollowTheMemory(t *testing.T) {
	k := aKill(time.Now(), 1)
	k.Memory = memwatch.Memory{Limit: 3 << 30, Peak: 1 << 30}
	w := KillWords(k)
	if !strings.Contains(w, "the node ran out of memory, not the pod: its peak so far 1.0 GiB is below its limit of 3.0 GiB") ||
		!strings.Contains(w, "--max-old-space-size=1536") {
		t.Fatalf("node: %s", w)
	}
	k.Memory = memwatch.Memory{}
	if w := KillWords(k); !strings.Contains(w, "bound it (a smaller heap; one workspace") || !strings.Contains(w, "the node ran out of memory (this pod has no limit)") {
		t.Fatalf("no limit: %s", w)
	}
	k.Memory = memwatch.Memory{Limit: 8 << 30, Peak: 8 << 30}
	k.Largest[0].RSS = 100 << 20
	if w := KillWords(k); !strings.Contains(w, "though it may have ended on its own") {
		t.Fatalf("small and gone: %s", w)
	}
}
