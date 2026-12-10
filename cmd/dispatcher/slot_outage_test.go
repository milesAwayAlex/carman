package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/slots"
)

// flaky is a dispatcher in front of which the test sets how it answers:
// as it is, not at all (503, as a restart behind a proxy), too many
// requests (429), or slowly.
type flaky struct {
	h    http.Handler
	mode atomic.Value // "", "down", "busy", "slow"
}

func (f *flaky) set(m string) { f.mode.Store(m) }

func (f *flaky) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m, _ := f.mode.Load().(string)
	switch m {
	case "down":
		http.Error(w, "the dispatcher restarts", http.StatusServiceUnavailable)
		return
	case "busy":
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	case "slow":
		time.Sleep(300 * time.Millisecond)
	}
	f.h.ServeHTTP(w, r)
}

// flakyDispatcher is slotDispatcher behind a flaky front.
func flakyDispatcher(t *testing.T, n int) (*slots.Memory, *slots.Service, string, *flaky) {
	t.Helper()
	mem := slots.NewMemory()
	svc := &slots.Service{Store: mem, Config: slots.Config{Slots: n}}
	s := &api.Server{
		Store:  emptyLog{},
		Tokens: map[string]api.Role{"o": api.RoleOwner},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			if p, ok := strings.CutSuffix(tok, ".pod.token"); ok {
				return message.Caller{Agent: "lead", Pod: p}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Slots: svc,
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	f := &flaky{h: s.Handler()}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return mem, svc, srv.URL, f
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// TestR6_AWaiterKeepsItsPlaceThroughTheDispatchersOutage: a heavy command
// that has its place in the line does not run without a slot when the
// dispatcher stops answering for longer than a first ask is waited for
// (it restarts: 503), is too busy (429), or answers slowly: it waits on,
// and runs when its slot is given.
func TestR6_AWaiterKeepsItsPlaceThroughTheDispatchersOutage(t *testing.T) {
	mem, svc, url, f := flakyDispatcher(t, 1)
	other := slots.Holder{Agent: "lead", Pod: "pod-b"}
	held, err := svc.Take(context.Background(), other, slots.Ask{What: "go test ./..."})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	r, out := wrapper(url, "pod-a", "BUILD_SLOT_UNREACHABLE=200ms", "BUILD_SLOT_OUTAGE=1m")
	r.Request = time.Second
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", `touch "$0"`, ran}
	done := make(chan int)
	go func() { done <- r.run(context.Background()) }()
	waitFor(t, "said to wait", func() bool { return strings.Contains(out.String(), "waits for one of the node's 1 slots") })
	for _, m := range []string{"down", "busy", "slow"} {
		f.set(m)
		time.Sleep(time.Second)
		if exists(ran) {
			t.Fatalf("it ran without its slot while the dispatcher was %s: %q", m, out.String())
		}
	}
	f.set("")
	if !strings.Contains(out.String(), "keeps its place and waits") {
		t.Errorf("not said: %q", out.String())
	}
	if err := svc.Give(context.Background(), other, held.ID, slots.Giving{}); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || !exists(ran) {
			t.Fatalf("exit %d, ran %v", code, exists(ran))
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("it did not run once its slot was free: %q", out.String())
	}
	if got := kinds(mem); got != "slot.taken slot.given slot.taken slot.given" {
		t.Fatalf("recorded: %s", got)
	}
}

// TestR6_AfterALongOutageWaitersRunOneAtATime: when the dispatcher has
// not answered for BUILD_SLOT_OUTAGE, the commands that waited run
// without a slot, but not at once: by their places in the line, a
// spacing apart.
func TestR6_AfterALongOutageWaitersRunOneAtATime(t *testing.T) {
	_, svc, url, f := flakyDispatcher(t, 1)
	if _, err := svc.Take(context.Background(), slots.Holder{Agent: "lead", Pod: "pod-b"}, slots.Ask{What: "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	ranAt := map[int]time.Time{}
	var wg sync.WaitGroup
	for i := range 3 {
		r, out := wrapper(url, "pod-"+strconv.Itoa(i), "BUILD_SLOT_UNREACHABLE=100ms", "BUILD_SLOT_OUTAGE=300ms", "BUILD_SLOT_SPACING=600ms")
		r.Request = 200 * time.Millisecond
		r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 0"}
		wg.Go(func() {
			if code := r.run(context.Background()); code != 0 {
				t.Errorf("%d: exit %d", i, code)
			}
			mu.Lock()
			ranAt[i] = time.Now()
			mu.Unlock()
		})
		waitFor(t, "in line", func() bool { return strings.Contains(out.String(), "waits for one") })
	}
	f.set("down")
	wg.Wait()
	for i := 1; i < 3; i++ {
		if gap := ranAt[i].Sub(ranAt[i-1]); gap < 250*time.Millisecond {
			t.Errorf("place %d ran %s after place %d: not one at a time", i, gap, i-1)
		}
	}
}

// gone: the process has ended (or is a zombie nobody reaped yet).
func gone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(f) > 0 && (f[0] == "Z" || f[0] == "X")
}

func pidIn(t *testing.T, p string) int {
	t.Helper()
	b, _ := os.ReadFile(p)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("%s: %q", p, b)
	}
	return pid
}

// TestR6_AKilledWrappersCommandEndsWithIt: a wrapper killed with SIGKILL
// (a harness's, or timeout -s KILL) cannot pass the signal on; its
// command, and what that command started, end with it all the same, and
// the slot is given back at once, recorded.
func TestR6_AKilledWrappersCommandEndsWithIt(t *testing.T) {
	mem, _, url := slotDispatcher(t, 1)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	shPid, sleepPid := filepath.Join(dir, "sh"), filepath.Join(dir, "sleep")
	w := exec.Command(self, "slot", "run", "--always", "--as", "scripts/test.sh", "--", "/bin/sh", "-c",
		`sleep 300 & echo $! > "$1"; echo $$ > "$0"; wait`, shPid, sleepPid)
	w.Env = []string{"DISPATCHER_TEST_AS_MAIN=1", "DISPATCHER_URL=" + url, "DISPATCHER_TOKEN=pod-a.pod.token",
		"DISPATCHER_IDENTITY=" + filepath.Join(dir, "none"), "AGENT_BUILD_SLOTS=1", "PATH=" + os.Getenv("PATH")}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "started", func() bool { return exists(shPid) && exists(sleepPid) })
	sh, sl := pidIn(t, shPid), pidIn(t, sleepPid)
	if got := kinds(mem); got != "slot.taken" {
		t.Fatalf("recorded: %s", got)
	}
	if err := w.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	w.Wait()
	waitFor(t, "ended with its wrapper", func() bool { return gone(sh) && gone(sl) })
	waitFor(t, "given back", func() bool { return kinds(mem) == "slot.taken slot.given" })
	if ev := mem.Events(); !strings.Contains(string(ev[1].Data), "its wrapper was killed") {
		t.Fatalf("the give: %s", ev[1].Data)
	}
}

// TestR6_AStoppedWaiterIsToldHowToWaitAndKeepsItsPlace: a waiter is told
// at once that it may wait longer than a tool call lasts, and how to wait
// (in the background); stopped (the harness's call timed out), it is
// told its place is kept, and the same command run again from the same
// session has it back, ahead of one that asked meanwhile.
func TestR6_AStoppedWaiterIsToldHowToWaitAndKeepsItsPlace(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	other := slots.Holder{Agent: "lead", Pod: "pod-b"}
	held, _ := svc.Take(context.Background(), other, slots.Ask{What: "go test ./..."})
	r, out := wrapper(url, "pod-a", "DISPATCHER_SESSION=s-1")
	r.As, r.Path, r.Args = "pnpm", "/bin/true", []string{"run", "typecheck"}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- r.run(ctx) }()
	waitFor(t, "said to wait", func() bool { return strings.Contains(out.String(), "waits for one") })
	if !strings.Contains(out.String(), "run the command in the background") {
		t.Errorf("not told how to wait: %q", out.String())
	}
	stop()
	if code := <-done; code != 130 {
		t.Fatalf("stopped: exit %d", code)
	}
	if !strings.Contains(out.String(), "Its place in the line is kept for 1m0s: run the same command again") {
		t.Errorf("not told its place is kept: %q", out.String())
	}
	later, _ := svc.Take(context.Background(), slots.Holder{Agent: "lead", Pod: "pod-c"}, slots.Ask{What: "tsc"})
	r2, out2 := wrapper(url, "pod-a", "DISPATCHER_SESSION=s-1")
	r2.As, r2.Path, r2.Args = "pnpm", "/bin/true", []string{"run", "typecheck"}
	done = make(chan int)
	go func() { done <- r2.run(context.Background()) }()
	waitFor(t, "back in its place", func() bool { return strings.Contains(out2.String(), "in the place it had kept (0 ahead of it") })
	svc.Give(context.Background(), other, held.ID, slots.Giving{})
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	var takers []string
	for _, e := range mem.Events() {
		if e.Type == slots.TypeTaken {
			takers = append(takers, string(e.Data))
		}
	}
	if len(takers) < 2 || !strings.Contains(takers[1], `"pod":"pod-a"`) {
		t.Fatalf("the slot went to %v, not the waiter back in its place", takers)
	}
	if v, _ := svc.View(context.Background()); !slices.ContainsFunc(v.Leases, func(l slots.Lease) bool { return l.ID == later.ID }) {
		t.Fatalf("the later waiter: %+v", v.Leases)
	}
}

// TestR6_ModeRecordRunsAtOnce: in mode record the wrapper runs a heavy
// command at once, in a slot of the count, with nothing said, and its
// end is recorded with the wait it would have had.
func TestR6_ModeRecordRunsAtOnce(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	svc.Config.Mode = slots.ModeRecord
	other := slots.Holder{Agent: "lead", Pod: "pod-b"}
	if _, err := svc.Take(context.Background(), other, slots.Ask{What: "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	r, out := wrapper(url, "pod-a")
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 5"}
	start := time.Now()
	if code := r.run(context.Background()); code != 5 || time.Since(start) > 3*time.Second {
		t.Fatalf("exit %d after %s", code, time.Since(start))
	}
	if out.String() != "" {
		t.Fatalf("said: %q", out.String())
	}
	ev := mem.Events()
	last := ev[len(ev)-1]
	var d slots.Record
	if err := json.Unmarshal(last.Data, &d); err != nil || last.Type != slots.TypeGiven || d.Mode != slots.ModeRecord || d.WouldWaitMS == nil || !d.AtLeast {
		t.Fatalf("recorded: %s %s", last.Type, last.Data)
	}
}
