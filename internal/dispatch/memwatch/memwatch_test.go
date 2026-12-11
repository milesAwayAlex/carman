package memwatch

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func events(t *testing.T, dir string, kill, group int) {
	write(t, filepath.Join(dir, "memory.events"),
		"low 0\nhigh 0\nmax 3\noom "+strconv.Itoa(kill)+"\noom_kill "+strconv.Itoa(kill)+"\noom_group_kill "+strconv.Itoa(group)+"\n")
}

// proc makes a process under root with rss MiB resident and a command line.
func proc(t *testing.T, root string, pid int, rssMiB int64, args ...string) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	pages := rssMiB << 20 / pageSize
	write(t, filepath.Join(dir, "statm"), "999999 "+strconv.FormatInt(pages, 10)+" 10 1 0 100 0\n")
	cmd := ""
	for _, a := range args {
		cmd += a + "\x00"
	}
	write(t, filepath.Join(dir, "cmdline"), cmd)
	write(t, filepath.Join(dir, "comm"), "kworker\n")
}

func TestR10_EventsAreReadFromMemoryEvents(t *testing.T) {
	dir := t.TempDir()
	events(t, dir, 2, 1)
	e, err := ReadEvents(dir)
	if err != nil || e.Kill != 2 || e.GroupKill != 1 || e.OOM != 2 {
		t.Fatalf("ReadEvents = %+v, %v", e, err)
	}
	// A kernel before oom_group_kill: none counted.
	write(t, filepath.Join(dir, "memory.events"), "oom 1\noom_kill 1\n")
	if e, err := ReadEvents(dir); err != nil || e.Kill != 1 || e.GroupKill != 0 {
		t.Fatalf("ReadEvents without oom_group_kill = %+v, %v", e, err)
	}
	// Not a cgroup v2 memory controller: an error, not a zero.
	if _, err := ReadEvents(t.TempDir()); err == nil {
		t.Fatal("ReadEvents of a directory without memory.events: no error")
	}
	write(t, filepath.Join(dir, "memory.events"), "low 0\n")
	if _, err := ReadEvents(dir); err == nil {
		t.Fatal("ReadEvents without oom_kill: no error")
	}
}

func TestR10_MemoryIsTheLimitPeakAndGroup(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "memory.max"), "8589934592\n")
	write(t, filepath.Join(dir, "memory.peak"), "8589000000\n")
	write(t, filepath.Join(dir, "memory.current"), "1000\n")
	write(t, filepath.Join(dir, "memory.oom.group"), "1\n")
	m := ReadMemory(dir)
	if m.Limit != 8<<30 || m.Peak != 8589000000 || m.Current != 1000 || !m.Group {
		t.Fatalf("ReadMemory = %+v", m)
	}
	// No limit, no peak (an older kernel), not grouped.
	write(t, filepath.Join(dir, "memory.max"), "max\n")
	os.Remove(filepath.Join(dir, "memory.peak"))
	write(t, filepath.Join(dir, "memory.oom.group"), "0\n")
	if m := ReadMemory(dir); m.Limit != 0 || m.Peak != 0 || m.Group {
		t.Fatalf("ReadMemory without a limit = %+v", m)
	}
	if Size(8<<30) != "8.0 GiB" || Size(256<<20) != "256 MiB" || Size(0) != "unknown" {
		t.Fatalf("Size: %s, %s, %s", Size(8<<30), Size(256<<20), Size(0))
	}
}

func TestR10_LargestAreTheMostResidentWithTheirCommands(t *testing.T) {
	root := t.TempDir()
	proc(t, root, 1, 10, "dispatcher", "supervise")
	proc(t, root, 20, 200, "claude", "--resume", "x")
	proc(t, root, 31, 7000, "node", "tsc", "-p", "tsconfig.json")
	proc(t, root, 32, 300, "node", "eslint")
	write(t, filepath.Join(root, "2", "statm"), "0 0 0 0 0 0 0\n") // a kernel thread
	write(t, filepath.Join(root, "self", "statm"), "1 1 1 1 1 1 1\n")
	proc(t, root, 40, 50) // no command line: its name
	got := Largest(root, 3)
	if len(got) != 3 || got[0].PID != 31 || got[1].PID != 32 || got[2].PID != 20 {
		t.Fatalf("Largest = %+v", got)
	}
	if got[0].Cmd != "node tsc -p tsconfig.json" || got[0].RSS != 7000<<20 {
		t.Fatalf("the largest: %+v", got[0])
	}
	all := Largest(root, 10)
	if len(all) != 5 || all[3].Cmd != "[kworker]" {
		t.Fatalf("Largest(10) = %+v", all)
	}
	// Ended between its statm and its command line: dropped.
	write(t, filepath.Join(root, "60", "statm"), "1 25600 1 1 0 1 0\n")
	// A credential on the line: the program only.
	proc(t, root, 61, 20000, "curl", "-H", "Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123", "https://x")
	top := Largest(root, 7)
	if top[0].PID != 61 || top[0].Cmd != "curl (its arguments withheld: they hold what looks like a bearer token)" ||
		slices.ContainsFunc(top, func(p Process) bool { return p.PID == 60 }) {
		t.Fatalf("Largest with a credential and one ended: %+v", top)
	}
	os.RemoveAll(filepath.Join(root, "61"))
	for _, args := range [][]string{
		{"psql", "--password", "hunter2"},
		{"cli", "--token=abc"},
		{"curl", "-u", "me:hunter2", "https://x"},
	} {
		proc(t, root, 62, 30000, args...)
		if c := Largest(root, 1)[0].Cmd; !strings.HasPrefix(c, args[0]+" (its arguments withheld: they hold what looks like a") {
			t.Errorf("%v kept as %q", args, c)
		}
	}
	proc(t, root, 62, 30000, "node", "tsc", "-p", "tsconfig.json", "--user-config")
	if c := Largest(root, 1)[0].Cmd; c != "node tsc -p tsconfig.json --user-config" {
		t.Errorf("a line with no credential withheld: %q", c)
	}
	os.RemoveAll(filepath.Join(root, "62"))
	long := make([]string, 100)
	for i := range long {
		long[i] = "argument"
	}
	proc(t, root, 50, 9000, long...)
	if c := Largest(root, 1)[0].Cmd; len([]rune(c)) != cmdMax {
		t.Fatalf("a long command line is kept whole: %d runes", len([]rune(c)))
	}
}

// R10: a rise of oom_kill is found with the limit, the peak and the
// largest processes of the sample before it, the one gone marked.
func TestR10_ARiseOfOOMKillIsFoundWithTheLastSample(t *testing.T) {
	cg, root := t.TempDir(), t.TempDir()
	events(t, cg, 0, 0)
	write(t, filepath.Join(cg, "memory.max"), "8589934592\n")
	write(t, filepath.Join(cg, "memory.peak"), "8589934592\n")
	proc(t, root, 1, 10, "dispatcher", "supervise")
	proc(t, root, 20, 200, "claude")
	now := time.Date(2026, 12, 10, 8, 45, 0, 0, time.UTC)
	var found []Kill
	w := &Watcher{Cgroup: cg, Proc: root, Top: 2, Found: func(k Kill) { found = append(found, k) }, Now: func() time.Time { return now }}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	// Nothing rose: nothing found.
	proc(t, root, 31, 7000, "node", "tsc")
	now = now.Add(Every)
	if _, rose := w.Check(); rose || len(found) != 0 {
		t.Fatalf("found with no rise: %+v", found)
	}
	// tsc is killed between two reads.
	os.RemoveAll(filepath.Join(root, "31"))
	events(t, cg, 1, 0)
	now = now.Add(Every)
	k, rose := w.Check()
	if !rose || len(found) != 1 || k.Kills != 1 || k.Events.Kill != 1 {
		t.Fatalf("Check = %+v, %v; found %d", k, rose, len(found))
	}
	if k.Memory.Limit != 8<<30 || k.Memory.Peak != 8<<30 || !k.At.Equal(now) || !k.SampledAt.Equal(now.Add(-Every)) {
		t.Fatalf("the kill's memory and times: %+v", k)
	}
	killed, ok := k.Killed()
	if !ok || killed.PID != 31 || killed.Cmd != "node tsc" || len(k.Largest) != 2 || k.Largest[1].Gone {
		t.Fatalf("killed %+v (%v) of %+v", killed, ok, k.Largest)
	}
	// The next read compares with this one: no second find.
	now = now.Add(Every)
	if _, rose := w.Check(); rose || len(found) != 1 {
		t.Fatal("the same kill found twice")
	}
	// Two at once are one find of two.
	events(t, cg, 3, 0)
	if k, rose := w.Check(); !rose || k.Kills != 2 {
		t.Fatalf("two kills: %+v", k)
	}
	if _, ok := (Kill{Largest: []Process{{PID: 1}}}).Killed(); ok {
		t.Fatal("a kill whose sample has nothing gone names one killed")
	}
}

func TestR10_NoCgroupIsNothingToWatch(t *testing.T) {
	w := &Watcher{Cgroup: t.TempDir(), Proc: t.TempDir()}
	if err := w.Run(t.Context()); err == nil {
		t.Fatal("Run with no memory.events: no error")
	}
}

// The watcher's cost at each read, on this machine's own /proc (the
// capacity note of ADR new-oom-contain).
func BenchmarkCheck(b *testing.B) {
	if _, err := ReadEvents(Cgroup); err != nil {
		b.Skip("no cgroup v2 here")
	}
	w := &Watcher{}
	if err := w.Start(); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		w.Check()
	}
}

// R10: the cause said is the pod's limit where the pod came near it, the
// node where it did not (the global OOM killer, which oom_kill counts too)
// or has no limit, and either where the peak is unknown.
func TestR10_TheCauseIsThePodsLimitOrTheNode(t *testing.T) {
	for _, tc := range []struct {
		m    Memory
		want string
	}{
		{Memory{Limit: 8 << 30, Peak: 8 << 30}, "the pod reached its memory limit of 8.0 GiB (its peak so far 8.0 GiB)"},
		{Memory{Limit: 8 << 30, Peak: 2 << 30}, "the node ran out of memory, not the pod: its peak so far 2.0 GiB is below its limit of 8.0 GiB"},
		{Memory{Limit: 8 << 30}, "the pod reached its memory limit of 8.0 GiB, or the node ran out of memory"},
		{Memory{Peak: 2 << 30}, "the node ran out of memory (this pod has no limit; its peak so far 2.0 GiB)"},
		{Memory{}, "the node ran out of memory (this pod has no limit)"},
	} {
		if got := tc.m.Cause(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.m, got, tc.want)
		}
	}
}
