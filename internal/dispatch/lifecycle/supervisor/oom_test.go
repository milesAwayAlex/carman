package supervisor

import (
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
		"\"Killed\" (signal 9, exit 137)",
		"narrow it", "bound it", "leave the whole-repository check to CI",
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
	s.flushKills(time.Second)
	if n := len(d.told()); n != 3 {
		t.Fatalf("told %d after the flush, want 3", n)
	}
	// Nothing seen by the watcher: said so.
	k := aKill(at, 1)
	k.Largest = nil
	if w := KillWords(k); !strings.Contains(w, "not one the watcher had seen") {
		t.Fatalf("no sample: %s", w)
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
