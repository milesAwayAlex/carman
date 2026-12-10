package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/slots"
)

// slotDispatcher is a dispatcher keeping n build slots, which knows the
// tokens "pod-a.pod.token" and "pod-b.pod.token" as two agents' pods.
func slotDispatcher(t *testing.T, n int) (*slots.Memory, *slots.Service, string) {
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
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return mem, svc, srv.URL
}

// syncBuffer is a writer read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func wrapper(url, pod string, env ...string) (slotRun, *syncBuffer) {
	out := &syncBuffer{}
	return slotRun{
		Env:    append([]string{"AGENT_BUILD_SLOTS=2", "PATH=" + os.Getenv("PATH")}, env...),
		Client: &api.Client{URL: url, Token: pod + ".pod.token", HTTP: &http.Client{Timeout: 2 * time.Second}},
		Stderr: out,
		Exec: func(string, []string, []string) error {
			return errors.New("exec is not for this test")
		},
		Poll: 20 * time.Millisecond,
	}, out
}

func kinds(m *slots.Memory) string {
	var ks []string
	for _, e := range m.Events() {
		ks = append(ks, e.Type)
	}
	return strings.Join(ks, " ")
}

// TestR6_TheWrapperRunsAHeavyCommandInASlot: a heavy command takes a slot,
// runs with the bounds and the slot in its environment, and gives the
// slot back with its exit code; a light one is run at once, as is one
// inside a command that holds a slot.
func TestR6_TheWrapperRunsAHeavyCommandInASlot(t *testing.T) {
	mem, _, url := slotDispatcher(t, 2)
	dir := t.TempDir()
	r, _ := wrapper(url, "pod-a", "NODE_OPTIONS=--max-old-space-size=8192")
	r.As, r.Path = "tsc", "/bin/sh"
	r.Args = []string{"-c", `env > "$0"; exit 3`, filepath.Join(dir, "env")}
	if code := r.run(context.Background()); code != 3 {
		t.Fatalf("exit %d, want the command's 3", code)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "env"))
	env := strings.Split(string(b), "\n")
	for _, want := range []string{"NODE_OPTIONS=--max-old-space-size=3072", "npm_config_workspace_concurrency=1", "BUILD_SLOT_PID=" + strconv.Itoa(os.Getpid())} {
		if !slices.Contains(env, want) {
			t.Errorf("the command's environment has no %s", want)
		}
	}
	if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "BUILD_SLOT=slot-") }) {
		t.Errorf("the command is not told its slot: %v", env)
	}
	if got := kinds(mem); got != "slot.taken slot.given" {
		t.Fatalf("recorded: %s", got)
	}
	given := mem.Events()[1]
	if !strings.Contains(string(given.Data), `"exit":3`) || !strings.Contains(string(given.Data), `"what":"tsc"`) {
		t.Fatalf("the give: %s", given.Data)
	}
	// A light command, and a heavy one inside a slot, are handed on.
	for _, tc := range []struct {
		as   string
		args []string
		env  []string
	}{
		{"pnpm", []string{"install"}, nil},
		{"go", []string{"version"}, nil},
		{"tsc", []string{"--noEmit"}, []string{"BUILD_SLOT_PID=" + strconv.Itoa(os.Getpid())}},
	} {
		r, _ := wrapper(url, "pod-a", tc.env...)
		r.As, r.Path, r.Args = tc.as, "/usr/bin/"+tc.as, tc.args
		var execd []string
		r.Exec = func(path string, argv, _ []string) error {
			execd = append([]string{path}, argv...)
			return errors.New("stop here")
		}
		r.run(context.Background())
		if want := append([]string{"/usr/bin/" + tc.as, tc.as}, tc.args...); !slices.Equal(execd, want) {
			t.Errorf("%s %v: exec %v, want %v", tc.as, tc.args, execd, want)
		}
	}
	if got := kinds(mem); got != "slot.taken slot.given" {
		t.Fatalf("a slot was taken for a command handed on: %s", got)
	}
}

// TestR6_TheWrapperWaitsForAFreeSlot: with the node's slot held, a heavy
// command waits, says for what and behind whom, and runs once the slot
// is given back.
func TestR6_TheWrapperWaitsForAFreeSlot(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	other := slots.Holder{Agent: "lead", Pod: "pod-b"}
	held, err := svc.Take(context.Background(), other, slots.Ask{What: "go test ./..."})
	if err != nil || held.State != slots.Held {
		t.Fatal(held, err)
	}
	dir := t.TempDir()
	r, out := wrapper(url, "pod-a")
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", `touch "$0"`, filepath.Join(dir, "ran")}
	done := make(chan int)
	go func() { done <- r.run(context.Background()) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "waits for one of the node's 1 slots") {
		if time.Now().After(deadline) {
			t.Fatalf("not said to wait: %q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("it ran without its slot")
	}
	if !strings.Contains(out.String(), "pod pod-b) go test ./...") {
		t.Errorf("not said behind whom: %q", out.String())
	}
	if err := svc.Give(context.Background(), other, held.ID, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it did not run once the slot was free")
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err != nil {
		t.Fatal("it did not run")
	}
	if got := kinds(mem); got != "slot.taken slot.given slot.taken slot.given" {
		t.Fatalf("recorded: %s", got)
	}
}

// TestR6_TheWrapperRunsUnslottedWhenTheDispatcherIsGone: with no answer
// from the dispatcher for BUILD_SLOT_UNREACHABLE, the command runs without
// a slot and says so; a dispatcher that keeps no slots is not waited for.
func TestR6_TheWrapperRunsUnslottedWhenTheDispatcherIsGone(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + l.Addr().String()
	l.Close()
	r, out := wrapper(gone, "pod-a", "BUILD_SLOT_UNREACHABLE=300ms")
	dir := t.TempDir()
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", `env > "$0"; exit 4`, filepath.Join(dir, "env")}
	start := time.Now()
	if code := r.run(context.Background()); code != 4 {
		t.Fatalf("exit %d", code)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("waited %s for a dispatcher that is gone", took)
	}
	if !strings.Contains(out.String(), "the dispatcher did not answer for 300ms") || !strings.Contains(out.String(), "tsc runs without a slot") {
		t.Fatalf("not said: %q", out.String())
	}
	// What it runs inside is part of it, and asks for no slot of its own
	// (scripts/test.sh, run so, does not start itself again).
	b, _ := os.ReadFile(filepath.Join(dir, "env"))
	if env := strings.Split(string(b), "\n"); !slices.Contains(env, "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid())) || !slices.Contains(env, "BUILD_SLOT=none") {
		t.Fatalf("an unslotted command is not marked: %v", env)
	}
	_, svc, url := slotDispatcher(t, 1)
	svc.Config.Slots = 0
	r, out = wrapper(url, "pod-a")
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 0"}
	start = time.Now()
	if code := r.run(context.Background()); code != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("exit %d after %s", code, time.Since(start))
	}
	if !strings.Contains(out.String(), "the dispatcher gives no slot") {
		t.Fatalf("not said: %q", out.String())
	}
}

// TestR6_ACommandInsideASlottedOneUsesItsSlot: a script that holds the
// node's only slot runs the wrapper again for tsc inside it; the inner run
// is part of the outer one's slot, and nothing waits on itself.
func TestR6_ACommandInsideASlottedOneUsesItsSlot(t *testing.T) {
	mem, _, url := slotDispatcher(t, 1)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, _ := wrapper(url, "pod-a", "DISPATCHER_TEST_AS_MAIN=1", "DISPATCHER_URL="+url, "DISPATCHER_TOKEN=pod-a.pod.token",
		"DISPATCHER_IDENTITY="+filepath.Join(dir, "none"))
	r.As, r.Always, r.Path = "scripts/test.sh", true, "/bin/sh"
	inner := `"$0" slot run --as tsc -- /bin/sh -c 'echo inner > "$0"' "$1"`
	r.Args = []string{"-c", inner, self, filepath.Join(dir, "inner")}
	done := make(chan int)
	go func() { done <- r.run(context.Background()) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the inner command waited for the slot its outer command holds")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "inner")); string(b) != "inner\n" {
		t.Fatalf("the inner command did not run: %q", b)
	}
	if got := kinds(mem); got != "slot.taken slot.given" {
		t.Fatalf("recorded: %s", got)
	}
}

// TestR6_TheImagesWrapperHandsOnOrSlots: deploy/agent/build-slot, linked
// by a command's name first on PATH, runs the next command of that name
// when slots are off or inside a slotted command, and hands it to
// `dispatcher slot run` otherwise; agent-env puts the links first on PATH
// only where slots are kept.
func TestR6_TheImagesWrapperHandsOnOrSlots(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	slotBin, realBin, fake := filepath.Join(dir, "slot"), filepath.Join(dir, "real"), filepath.Join(dir, "fake")
	for _, d := range []string{slotBin, realBin, fake} {
		os.MkdirAll(d, 0o755)
	}
	os.Symlink(filepath.Join(root, "deploy/agent/build-slot"), filepath.Join(dir, "build-slot"))
	for _, n := range slots.Names {
		os.Symlink("../build-slot", filepath.Join(slotBin, n))
	}
	os.WriteFile(filepath.Join(realBin, "tsc"), []byte("#!/bin/sh\necho real tsc \"$@\"\n"), 0o755)
	os.WriteFile(filepath.Join(fake, "dispatcher"), []byte("#!/bin/sh\necho dispatcher \"$@\"\n"), 0o755)
	run := func(env ...string) string {
		c := exec.Command(filepath.Join(slotBin, "tsc"), "--noEmit")
		c.Env = append([]string{"PATH=" + slotBin + ":" + fake + ":" + realBin + ":/usr/bin:/bin"}, env...)
		b, _ := c.CombinedOutput()
		return strings.TrimSpace(string(b))
	}
	if got := run(); got != "real tsc --noEmit" {
		t.Errorf("slots off: %q", got)
	}
	if got, want := run("AGENT_BUILD_SLOTS=2"), "dispatcher slot run --as tsc -- "+realBin+"/tsc --noEmit"; got != want {
		t.Errorf("slots on: %q, want %q", got, want)
	}
	if got := run("AGENT_BUILD_SLOTS=2", "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid())); got != "real tsc --noEmit" {
		t.Errorf("inside a slot: %q", got)
	}
	if got := run("AGENT_BUILD_SLOTS=2", "BUILD_SLOT_PID=999999999"); !strings.HasPrefix(got, "dispatcher slot run") {
		t.Errorf("a slot whose holder is gone: %q", got)
	}
	// The tool cache's wrapper of the same name, after this one on PATH,
	// with no current version: each hands on past the other, to the
	// image's command, and not back and forth.
	toolBin := filepath.Join(dir, "tools")
	os.MkdirAll(toolBin, 0o755)
	os.Symlink(filepath.Join(root, "deploy/agent/agent-tool"), filepath.Join(toolBin, "tsc"))
	for _, slotsOn := range []string{"", "2"} {
		ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
		c := exec.CommandContext(ctx, filepath.Join(slotBin, "tsc"), "--noEmit")
		c.Env = []string{"PATH=" + slotBin + ":" + toolBin + ":" + fake + ":" + realBin + ":/usr/bin:/bin", "AGENT_TOOLS_DIR=" + filepath.Join(dir, "none"),
			"AGENT_BUILD_SLOTS=" + slotsOn}
		b, _ := c.CombinedOutput()
		done()
		got := strings.TrimSpace(string(b))
		want := "real tsc --noEmit"
		if slotsOn != "" {
			want = "dispatcher slot run --as tsc -- " + toolBin + "/tsc --noEmit"
		}
		if got != want {
			t.Errorf("with the tool cache's wrapper, slots %q: %q, want %q", slotsOn, got, want)
		}
	}
	// And the tool cache's wrapper, as a slot's command, goes on to the
	// image's, past the slots' wrapper.
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	c := exec.CommandContext(ctx, filepath.Join(toolBin, "tsc"), "--noEmit")
	c.Env = []string{"PATH=" + slotBin + ":" + toolBin + ":" + realBin + ":/usr/bin:/bin", "AGENT_TOOLS_DIR=" + filepath.Join(dir, "none")}
	if b, _ := c.CombinedOutput(); strings.TrimSpace(string(b)) != "real tsc --noEmit" {
		t.Errorf("the tool cache's wrapper: %q", b)
	}
	os.Remove(filepath.Join(realBin, "tsc"))
	c = exec.Command(filepath.Join(slotBin, "tsc"))
	c.Env = []string{"PATH=" + slotBin + ":" + realBin + ":/usr/bin:/bin", "AGENT_BUILD_SLOTS=2"}
	if err := c.Run(); c.ProcessState.ExitCode() != 127 {
		t.Errorf("no command beyond the wrapper: %v", err)
	}
	// agent-env, sourced: the links first on PATH where slots are kept,
	// once however often it is sourced, and nowhere otherwise.
	env := func(slotsOn string) string {
		c := exec.Command("sh", "-c", `. "$0"; . "$0"; echo "$PATH"`, filepath.Join(root, "deploy/agent/agent-env"))
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "AGENT_SLOT_BIN=" + slotBin, "AGENT_BUILD_SLOTS=" + slotsOn, "CGO_ENABLED=0"}
		b, err := c.Output()
		if err != nil {
			t.Fatalf("agent-env: %v", err)
		}
		return strings.TrimSpace(string(b))
	}
	if got := env("2"); !strings.HasPrefix(got, slotBin+":") || strings.Count(got, slotBin) != 1 {
		t.Errorf("slots kept: PATH %q", got)
	}
	if got := env("off"); strings.Contains(got, slotBin) {
		t.Errorf("slots off: PATH %q", got)
	}
}

// TestR6_TheDispatchersSlotsByItsEnvironment: none unless a count is
// given; a lease too short to renew, or words that are not durations,
// refused.
func TestR6_TheDispatchersSlotsByItsEnvironment(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := slotConfig(get(nil)); err != nil || c.Slots != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	c, err := slotConfig(get(map[string]string{"DISPATCHER_BUILD_SLOTS": "2", "DISPATCHER_BUILD_SLOT_LEASE": "45s", "DISPATCHER_BUILD_SLOT_MAX_HOLD": "2h"}))
	if err != nil || c.Slots != 2 || c.Lease != 45*time.Second || c.MaxHold != 2*time.Hour {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []map[string]string{
		{"DISPATCHER_BUILD_SLOTS": "two"},
		{"DISPATCHER_BUILD_SLOTS": "2", "DISPATCHER_BUILD_SLOT_LEASE": "1s"},
		{"DISPATCHER_BUILD_SLOTS": "2", "DISPATCHER_BUILD_SLOT_MAX_HOLD": "long"},
	} {
		if _, err := slotConfig(get(bad)); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// TestR10_SlotsAreShownWithWhoAndHowLong: dispatcher slots says how many,
// who holds and who waits, for what and for how long.
func TestR10_SlotsAreShownWithWhoAndHowLong(t *testing.T) {
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	printSlots(&out, slots.View{Slots: 2, LeaseMS: 45000, MaxHoldMS: 7200000, Now: now, Leases: []slots.Lease{
		{State: slots.Held, Agent: "lead", Session: "s-1", Pod: "p1", What: "pnpm run build", Node: "n1", Taken: now.Add(-3 * time.Minute)},
		{State: slots.Waiting, Agent: "desk", Pod: "agent-desk-0", What: "tsc", Asked: now.Add(-40 * time.Second)},
	}})
	want := `build slots: 2 on each node; 1 held, 1 waiting (a lease lapses 45s unrenewed, the longest hold 2h0m0s)
  held    lead/s-1 (pod p1) pnpm run build on n1, for 3m0s
  waiting desk (pod agent-desk-0) tsc, for 40s
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
}
