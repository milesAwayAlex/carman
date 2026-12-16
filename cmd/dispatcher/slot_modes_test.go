package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/slots"
)

// The wrapper in each mode (ADR 0133, section 6): only in mode
// on does it stand between a command and its caller; in record and off,
// and with no dispatcher, the command is run as it is.

// wrapperProcess is this program as a pod's `dispatcher slot run`, the
// pod's last mode kept in modeFile.
func wrapperProcess(t *testing.T, url, modeFile string, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self, append([]string{"slot", "run"}, args...)...)
	c.Env = []string{"DISPATCHER_TEST_AS_MAIN=1", "DISPATCHER_URL=" + url, "DISPATCHER_TOKEN=pod-a.pod.token",
		"DISPATCHER_IDENTITY=" + filepath.Join(t.TempDir(), "none"), "AGENT_BUILD_SLOTS=1", "PATH=" + os.Getenv("PATH"),
		"BUILD_SLOT_MODE_FILE=" + modeFile}
	return c
}

// hungDispatcher answers the first ask for a slot with a slot held in
// mode (none: not even that), and never answers anything else.
func hungDispatcher(t *testing.T, mode string) string {
	stop := make(chan struct{})
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode != "" && r.URL.Path == "/v1/slots" && asked.Add(1) == 1 {
			json.NewEncoder(w).Encode(slots.Answer{ID: "slot-1", State: slots.Held, Mode: mode, Slots: 1, AgainMS: 50, LeaseMS: 90000})
			return
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	return srv.URL
}

// closedPort is a dispatcher's address where nothing listens.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + l.Addr().String()
	l.Close()
	return gone
}

// lines are a file's lines.
func lines(t *testing.T, p string) []string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func bounded(env []string) bool {
	return slices.ContainsFunc(env, func(e string) bool {
		return strings.HasPrefix(e, "NODE_OPTIONS=") || strings.HasPrefix(e, "npm_config_workspace_concurrency=") ||
			strings.HasPrefix(e, "pnpm_config_workspace_concurrency=")
	})
}

// TestR7_OnlyModeOnBoundsOrStandsBetween: a heavy turbo build in mode
// record and off is run as it is: its own process (exec'ed, the
// wrapper's pid), its line and its environment untouched but for the
// slot's mark (no heap, no workspace or task concurrency set); in mode
// on it runs under the wrapper, within the bounds.
func TestR7_OnlyModeOnBoundsOrStandsBetween(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	dir := t.TempDir()
	script := filepath.Join(dir, "turbo")
	os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$OUT/args\"\nenv > \"$OUT/env\"\necho $$ > \"$OUT/pid\"\nexit 7\n"), 0o755)
	for _, mode := range []string{slots.ModeRecord, slots.ModeOff, slots.ModeOn} {
		svc.SetMode(context.Background(), mode, "owner")
		out := filepath.Join(dir, mode)
		os.MkdirAll(out, 0o755)
		// A mode file of its own: a pod that heard off a moment ago does
		// not ask again (offTime).
		c := wrapperProcess(t, url, filepath.Join(dir, "mode-"+mode), "--as", "turbo", "--", script, "run", "build")
		c.Env = append(c.Env, "OUT="+out)
		var stderr bytes.Buffer
		c.Stderr = &stderr
		err := c.Run()
		if code := c.ProcessState.ExitCode(); code != 7 {
			t.Fatalf("%s: exit %d (%v): %s", mode, code, err, stderr.String())
		}
		args, env := lines(t, filepath.Join(out, "args")), lines(t, filepath.Join(out, "env"))
		pid, _ := strconv.Atoi(lines(t, filepath.Join(out, "pid"))[0])
		if mode == slots.ModeOn {
			if !slices.Contains(args, "--concurrency=1") || !bounded(env) || pid == c.Process.Pid {
				t.Errorf("on: args %v, bounded %v, its own process %v", args, bounded(env), pid == c.Process.Pid)
			}
			continue
		}
		if !slices.Equal(args, []string{"run", "build"}) || bounded(env) || pid != c.Process.Pid || stderr.Len() > 0 {
			t.Errorf("%s: args %v, bounded %v, run by exec %v, said %q", mode, args, bounded(env), pid == c.Process.Pid, stderr.String())
		}
	}
	// Record's and on's slots given back (record's by the helper once its
	// command ended, whenever that is seen); none taken in mode off.
	waitFor(t, "given back", func() bool { return strings.Count(kinds(mem), "slot.given") == 2 })
	if got := strings.Count(kinds(mem), "slot.taken"); got != 2 {
		t.Fatalf("recorded: %s", kinds(mem))
	}
}

// TestR7_ModeRecordRunsAtOnceCounted: in mode record a heavy command runs
// at once with nothing said, its lease renewed beside it while it runs,
// and its end recorded with the wait it would have had.
func TestR7_ModeRecordRunsAtOnceCounted(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	svc.Config.Mode, svc.Config.Lease = slots.ModeRecord, 600*time.Millisecond
	other, err := svc.Take(context.Background(), slots.Holder{Agent: "lead", Pod: "pod-b"}, slots.Ask{What: "go test ./..."})
	if err != nil {
		t.Fatal(err)
	}
	stopOther := make(chan struct{})
	defer close(stopOther)
	go func() {
		for {
			select {
			case <-stopOther:
				return
			case <-time.After(50 * time.Millisecond):
				svc.Take(context.Background(), slots.Holder{Agent: "lead", Pod: "pod-b"}, slots.Ask{ID: other.ID})
			}
		}
	}()
	c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--as", "tsc", "--", "/bin/sh", "-c", "sleep 1.5; exit 5")
	var stderr bytes.Buffer
	c.Stderr = &stderr
	start := time.Now()
	c.Run()
	if code := c.ProcessState.ExitCode(); code != 5 || time.Since(start) > 3*time.Second || stderr.Len() > 0 {
		t.Fatalf("exit %d after %s, said %q", code, time.Since(start), stderr.String())
	}
	waitFor(t, "given back", func() bool { return kinds(mem) == "slot.taken slot.taken slot.given" })
	last := mem.Events()[2]
	var d slots.Record
	if err := json.Unmarshal(last.Data, &d); err != nil || d.Mode != slots.ModeRecord || d.WouldWaitMS == nil || !d.AtLeast ||
		d.What != "tsc" || d.HeldMS < 1400 {
		t.Fatalf("recorded: %s", last.Data)
	}
}

// TestR7_TheWrapperEndsWithItsCommandWhateverTheDispatcherDoes: with a
// dispatcher that gave the slot and then hangs on every call (renewals,
// the give), the wrapper ends as soon as its command does, in mode on
// as in record; and nothing it leaves behind holds the caller's stderr.
func TestR7_TheWrapperEndsWithItsCommandWhateverTheDispatcherDoes(t *testing.T) {
	for _, mode := range []string{slots.ModeOn, slots.ModeRecord} {
		url := hungDispatcher(t, mode)
		c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--always", "--as", "scripts/test.sh", "--",
			"/bin/sh", "-c", "sleep 0.5; exit 3")
		var stderr bytes.Buffer
		c.Stderr = &stderr
		start := time.Now()
		c.Run()
		took := time.Since(start)
		if code := c.ProcessState.ExitCode(); code != 3 || took > 2*time.Second {
			t.Fatalf("%s: exit %d after %s (the command took 0.5s): %q", mode, code, took, stderr.String())
		}
	}
}

// TestR7_ADispatcherNotThereIsNotWaitedFor: a refused connection runs the
// command at once in every mode the pod last heard (marked as run without
// a slot in each; said, and within the bounds, only where that is on); a
// dispatcher that does not answer is waited for BUILD_SLOT_ASK where the
// pod has not heard the mode is on, and BUILD_SLOT_UNREACHABLE where it
// has.
func TestR7_ADispatcherNotThereIsNotWaitedFor(t *testing.T) {
	gone, hung := closedPort(t), hungDispatcher(t, "")
	for _, tc := range []struct {
		url, known  string
		least, most time.Duration
		said        bool
	}{
		{gone, "", 0, time.Second, false},
		{gone, slots.ModeRecord, 0, time.Second, false},
		{gone, slots.ModeOff, 0, time.Second, false},
		{gone, slots.ModeOn, 0, time.Second, true},
		{hung, "", 300 * time.Millisecond, 2 * time.Second, false},
		{hung, slots.ModeRecord, 300 * time.Millisecond, 2 * time.Second, false},
		{hung, slots.ModeOn, 1500 * time.Millisecond, 4 * time.Second, true},
	} {
		dir := t.TempDir()
		r, out := wrapper(t, tc.url, "pod-a", "BUILD_SLOT_ASK=300ms", "BUILD_SLOT_UNREACHABLE=1500ms")
		r.remember(tc.known)
		r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", `env > "$0"; exit 4`, filepath.Join(dir, "env")}
		start := time.Now()
		code := r.run(context.Background())
		took := time.Since(start)
		name := tc.url + " " + tc.known
		if code != 4 || took < tc.least || took > tc.most {
			t.Errorf("%s: exit %d after %s", name, code, took)
		}
		env := lines(t, filepath.Join(dir, "env"))
		// Marked as run without a slot on every path (a command that asks
		// for a slot for itself does not ask again; slot_loop_test.go).
		if said := strings.Contains(out.String(), "tsc runs without a slot"); said != tc.said || bounded(env) != tc.said ||
			!slices.Contains(env, "BUILD_SLOT=none") {
			t.Errorf("%s: said %q, bounded %v, marked %v", name, out.String(), bounded(env), slices.Contains(env, "BUILD_SLOT=none"))
		}
	}
}

// TestR7_ACommandKilledByASignalEndsItsWrapperSo: in mode on (the wrapper
// and its guard between the command and its caller) as in record, a
// command killed by a signal is seen by its caller killed by that signal,
// and one that exits 128 and more by its code.
func TestR7_ACommandKilledByASignalEndsItsWrapperSo(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 2)
	for _, mode := range []string{slots.ModeOn, slots.ModeRecord} {
		svc.SetMode(context.Background(), mode, "owner")
		for _, tc := range []struct {
			script string
			sig    syscall.Signal
			code   int
		}{
			{"kill -TERM $$", syscall.SIGTERM, -1},
			{"kill -KILL $$", syscall.SIGKILL, -1},
			{"kill -SEGV $$", syscall.SIGSEGV, -1},
			{"kill -INT $$", syscall.SIGINT, -1},
			{"exit 143", 0, 143},
		} {
			c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--as", "tsc", "--", "/bin/sh", "-c", tc.script)
			c.Run()
			ws := c.ProcessState.Sys().(syscall.WaitStatus)
			switch {
			case tc.sig != 0 && (!ws.Signaled() || ws.Signal() != tc.sig):
				t.Errorf("%s, %q: %v, not killed by %v", mode, tc.script, c.ProcessState, tc.sig)
			case tc.sig == 0 && (ws.Signaled() || ws.ExitStatus() != tc.code):
				t.Errorf("%s, %q: %v, not exit %d", mode, tc.script, c.ProcessState, tc.code)
			}
		}
	}
	// Each given back (the helper), with the code the guard saw.
	waitFor(t, "given back", func() bool { return strings.Count(kinds(mem), "slot.given") == 10 })
	if !slices.ContainsFunc(mem.Events(), func(e dispatch.Event) bool { return strings.Contains(string(e.Data), `"exit":143`) }) {
		t.Errorf("no give says exit 143: %s", kinds(mem))
	}
}

// TestR7_AHolderIsToldTheSlotsWereTurnedOff: a holder whose renewal finds
// the slots turned off says so, not that its slot was lost.
func TestR7_AHolderIsToldTheSlotsWereTurnedOff(t *testing.T) {
	mem, svc, url := slotDispatcher(t, 1)
	r, out := wrapper(t, url, "pod-a")
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "sleep 1"}
	done := make(chan int)
	go func() { done <- r.run(context.Background()) }()
	waitFor(t, "taken", func() bool { return kinds(mem) == "slot.taken" })
	svc.SetMode(context.Background(), slots.ModeOff, "owner")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "the build slots were turned off (mode off): tsc goes on") || strings.Contains(out.String(), "lost") {
		t.Fatalf("said: %q", out.String())
	}
}
