// Package memwatch reads a container's memory from its cgroup (v2) and its
// processes from /proc, and watches for the kernel killing one of them for
// memory (ADR new-oom-contain).
//
// In a container with its own cgroup namespace (a pod's, with cgroup v2),
// /sys/fs/cgroup is the container's cgroup: memory.events counts the OOM
// kills of its processes (oom_kill, charged to the victim's cgroup) and
// the group kills (oom_group_kill), memory.max is its limit, memory.peak
// the most it has used. Its oom and max count only where this cgroup is
// the one that reached its limit: with the pod's limit equal to the
// container's, the pod's cgroup (which holds the pause container too)
// reaches it first, and the container's oom stays 0 while oom_kill rises;
// so oom_kill is what is read. Where the node kills the
// whole container at its limit (memory.oom.group 1, the kubelet's default
// until singleProcessOOMKill), nothing in it is left to watch: the
// watcher sees a kill only where the node kills the one process.
package memwatch

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/secret"
)

// Cgroup is where a container's own cgroup is, and Proc its processes.
const (
	Cgroup = "/sys/fs/cgroup"
	Proc   = "/proc"
)

// Events is what memory.events counts.
type Events struct {
	OOM       int64 // this cgroup reached its limit and the OOM killer ran (not its parent's)
	Kill      int64 // processes killed by it
	GroupKill int64 // times the whole cgroup was killed (memory.oom.group)
}

// ReadEvents reads dir/memory.events.
func ReadEvents(dir string) (Events, error) {
	b, err := os.ReadFile(filepath.Join(dir, "memory.events"))
	if err != nil {
		return Events{}, err
	}
	var e Events
	found := false
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "oom":
			e.OOM = n
		case "oom_kill":
			e.Kill, found = n, true
		case "oom_group_kill":
			e.GroupKill = n
		}
	}
	if !found {
		return Events{}, fmt.Errorf("%s/memory.events has no oom_kill", dir)
	}
	return e, nil
}

// readBytes reads a file of one number of bytes; "max" (no limit), an
// empty or missing file is 0.
func readBytes(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// Memory is the container's memory, in bytes; 0 where unread (no limit, or
// a kernel without memory.peak).
type Memory struct {
	Limit, Peak, Current int64
	// Group: memory.oom.group is 1, so a kill takes the whole container.
	Group bool
}

// Cause says why the kernel killed for memory, from the container's limit
// and peak: the pod at its limit, or the node out of memory (the global OOM
// killer, which oom_kill counts too) where the pod never came near it.
func (m Memory) Cause() string {
	switch {
	case m.Limit <= 0 && m.Peak > 0:
		return fmt.Sprintf("the node ran out of memory (this pod has no limit; its peak so far %s)", Size(m.Peak))
	case m.Limit <= 0:
		return "the node ran out of memory (this pod has no limit)"
	case m.Peak <= 0:
		return fmt.Sprintf("the pod reached its memory limit of %s, or the node ran out of memory", Size(m.Limit))
	case m.Peak*10 < m.Limit*9:
		return fmt.Sprintf("the node ran out of memory, not the pod: its peak so far %s is below its limit of %s", Size(m.Peak), Size(m.Limit))
	}
	return fmt.Sprintf("the pod reached its memory limit of %s (its peak so far %s)", Size(m.Limit), Size(m.Peak))
}

// ReadMemory reads dir's memory.max, memory.peak, memory.current and
// memory.oom.group.
func ReadMemory(dir string) Memory {
	g, _ := os.ReadFile(filepath.Join(dir, "memory.oom.group"))
	return Memory{
		Limit:   readBytes(filepath.Join(dir, "memory.max")),
		Peak:    readBytes(filepath.Join(dir, "memory.peak")),
		Current: readBytes(filepath.Join(dir, "memory.current")),
		Group:   strings.TrimSpace(string(g)) == "1",
	}
}

// Process is one process as sampled: its resident memory and command line.
type Process struct {
	PID int    `json:"pid"`
	RSS int64  `json:"rss"`
	Cmd string `json:"cmd"`
	// Gone: not there at the read after the kill, so possibly the one
	// killed.
	Gone bool `json:"gone,omitempty"`
}

// pageSize is the size of the pages statm counts in.
var pageSize = int64(os.Getpagesize())

// cmdMax bounds a command line as kept.
const cmdMax = 200

// Largest is the n processes under root (a /proc) with the most resident
// memory, the most first. Only those n have their command line read.
func Largest(root string, n int) []Process {
	entries, err := os.ReadDir(root)
	if err != nil || n <= 0 {
		return nil
	}
	var all []Process
	buf := make([]byte, 128)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		rss, ok := residentOf(filepath.Join(root, e.Name(), "statm"), buf)
		if !ok || rss == 0 {
			continue // ended meanwhile, or a kernel thread
		}
		all = append(all, Process{PID: pid, RSS: rss})
	}
	slices.SortFunc(all, func(a, b Process) int {
		if c := cmp.Compare(b.RSS, a.RSS); c != 0 {
			return c
		}
		return cmp.Compare(a.PID, b.PID)
	})
	if len(all) > n {
		all = all[:n]
	}
	kept := all[:0]
	for _, p := range all {
		var ok bool
		if p.Cmd, ok = cmdline(root, p.PID); ok {
			kept = append(kept, p) // not one that ended since its statm was read
		}
	}
	return kept
}

// residentOf reads the resident pages of a statm file (its second field)
// into bytes, with buf for the read.
func residentOf(path string, buf []byte) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	n, _ := f.Read(buf)
	f.Close()
	fields := bytes.Fields(buf[:n])
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(string(fields[1]), 10, 64)
	if err != nil {
		return 0, false
	}
	return pages * pageSize, true
}

// cmdline is a process's command line, its arguments joined by spaces and
// clipped; its name (comm) where it has none; false where the process has
// gone. A line that holds what looks like a credential is kept as its
// program only: it goes to the dispatcher's log and the session.
func cmdline(root string, pid int) (string, bool) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	b, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	s := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
	if err != nil || s == "" {
		c, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil {
			return "", false
		}
		s = "[" + strings.TrimSpace(string(c)) + "]"
	}
	kind, found := secret.Find(s)
	if !found {
		kind, found = credentialArg(strings.Fields(s))
	}
	if found {
		prog, _, _ := strings.Cut(s, " ")
		if _, again := secret.Find(prog); again {
			prog = "a command"
		}
		s = prog + " (its arguments withheld: they hold what looks like " + kind + ")"
	}
	if r := []rune(s); len(r) > cmdMax {
		s = string(r[:cmdMax-1]) + "…"
	}
	return s, true
}

// credentialFlags take a credential as their value, the next argument or
// after "=".
var credentialFlags = []string{"--password", "--passwd", "--pass", "--token", "--secret", "--api-key", "--apikey", "--auth", "--client-secret"}

// credentialArg says whether a command line passes a credential as an
// argument, in the forms secret.Find does not see: a flag of
// credentialFlags with its value, and curl's -u USER:PASSWORD.
func credentialArg(args []string) (string, bool) {
	for i, a := range args {
		name, value, eq := strings.Cut(strings.ToLower(a), "=")
		if slices.Contains(credentialFlags, name) && (eq && value != "" || !eq && i+1 < len(args)) {
			return "a credential passed as " + name, true
		}
		if (a == "-u" || a == "--user") && i+1 < len(args) && strings.Contains(args[i+1], ":") {
			return "a user's password", true
		}
	}
	return "", false
}

// alive says whether pid is still under root.
func alive(root string, pid int) bool {
	_, err := os.Stat(filepath.Join(root, strconv.Itoa(pid)))
	return err == nil
}

// Kill is what the watcher saw of a rise of oom_kill.
type Kill struct {
	At time.Time
	// Kills is how many processes were killed since the last read; Events
	// the counts after.
	Kills  int64
	Events Events
	Memory Memory
	// Largest is the last sample before the kill, the most first, each
	// marked Gone if it is not there now.
	Largest []Process
	// SampledAt is when that sample was taken.
	SampledAt time.Time
}

// Killed is the process most likely killed: the largest of the last
// sample that is gone (the kernel kills the one with the most memory),
// if one is.
func (k Kill) Killed() (Process, bool) {
	for _, p := range k.Largest {
		if p.Gone {
			return p, true
		}
	}
	return Process{}, false
}

// Watcher reads memory.events every so often and samples the largest
// processes with it; when oom_kill rises it calls Found.
type Watcher struct {
	Cgroup string        // Cgroup unless set
	Proc   string        // Proc unless set
	Every  time.Duration // Every unless set
	Top    int           // Top unless set
	Found  func(Kill)
	Now    func() time.Time

	last    Events
	sample  []Process
	sampled time.Time
}

// Every is how often the watcher reads, and Top how many processes it keeps
// of each sample (the capacity note of ADR new-oom-contain).
const (
	Every = 5 * time.Second
	Top   = 5
)

// ErrNoCgroup is the watcher's start where there is no memory.events to read.
var ErrNoCgroup = errors.New("no cgroup v2 memory.events to read")

func (w *Watcher) cgroup() string { return or(w.Cgroup, Cgroup) }
func (w *Watcher) proc() string   { return or(w.Proc, Proc) }

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (w *Watcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Start reads the counts as they are, which later reads are compared
// with, and the first sample.
func (w *Watcher) Start() error {
	e, err := ReadEvents(w.cgroup())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoCgroup, err)
	}
	w.last = e
	w.take()
	return nil
}

func (w *Watcher) take() {
	top := w.Top
	if top <= 0 {
		top = Top
	}
	w.sample, w.sampled = Largest(w.proc(), top), w.now()
}

// Check reads once: a rise of oom_kill is found (Found told, and
// returned); then a new sample is taken.
func (w *Watcher) Check() (Kill, bool) {
	e, err := ReadEvents(w.cgroup())
	if err != nil {
		return Kill{}, false
	}
	var k Kill
	rose := e.Kill > w.last.Kill
	if rose {
		k = Kill{At: w.now(), Kills: e.Kill - w.last.Kill, Events: e, Memory: ReadMemory(w.cgroup()), SampledAt: w.sampled}
		for _, p := range w.sample {
			p.Gone = !alive(w.proc(), p.PID)
			k.Largest = append(k.Largest, p)
		}
	}
	w.last = e
	w.take()
	if rose && w.Found != nil {
		w.Found(k)
	}
	return k, rose
}

// Run reads every Every until ctx ends. It returns ErrNoCgroup where there
// is nothing to watch.
func (w *Watcher) Run(ctx context.Context) error {
	if err := w.Start(); err != nil {
		return err
	}
	every := w.Every
	if every <= 0 {
		every = Every
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			w.Check()
		}
	}
}

// Size says bytes in GiB or MiB, as a person reads it.
func Size(n int64) string {
	switch {
	case n <= 0:
		return "unknown"
	case n >= 1<<30:
		return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + " GiB"
	default:
		return strconv.FormatInt(n>>20, 10) + " MiB"
	}
}
