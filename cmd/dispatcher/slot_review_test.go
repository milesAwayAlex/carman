package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/slots"
)

// The final review of the build slots (ADR new-build-slots, section 8):
// signals the caller left ignored, and a dispatcher that does not answer.

// callerMask is SigIgn's bits of the signals a caller may leave ignored:
// HUP, INT, QUIT, PIPE and TERM.
const callerMask = 1<<0 | 1<<1 | 1<<2 | 1<<12 | 1<<14

// sigIgn is the SigIgn mask in a /proc/PID/status a command printed.
func sigIgn(t *testing.T, status string) uint64 {
	t.Helper()
	for _, line := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(line, "SigIgn:"); ok {
			m, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			if err != nil {
				t.Fatalf("SigIgn: %q", v)
			}
			return m
		}
	}
	t.Fatalf("no SigIgn in %q", status)
	return 0
}

// TestR8_SignalsTheCallerIgnoredStayIgnored: a command run through the
// image's wrapper (deploy/agent/build-slot, then `dispatcher slot run`)
// has HUP, INT, QUIT, PIPE and TERM ignored exactly where its caller left
// them ignored (nohup, a shell's job in the background), on every path:
// a light command, mode record, off and on, a dispatcher not there, one
// not asked after a silence; and with bash as the wrapper's shell.
func TestR8_SignalsTheCallerIgnoredStayIgnored(t *testing.T) {
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("no /proc")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	slotBin, realBin, dispBin := filepath.Join(dir, "slot"), filepath.Join(dir, "real"), filepath.Join(dir, "disp")
	for _, d := range []string{slotBin, realBin, dispBin} {
		os.MkdirAll(d, 0o755)
	}
	os.Symlink(filepath.Join(root, "deploy/agent/build-slot"), filepath.Join(slotBin, "tsc"))
	os.Symlink(self, filepath.Join(dispBin, "dispatcher"))
	tsc := filepath.Join(realBin, "tsc")
	os.WriteFile(tsc, []byte("#!/bin/sh\nexec cat /proc/self/status\n"), 0o755)

	_, svc, url := slotDispatcher(t, 2)
	gone := closedPort(t)
	// run runs argv from a shell that leaves the caller's signals ignored
	// (trap ''), or not, and returns the SigIgn the command printed.
	run := func(trap bool, env []string, argv ...string) uint64 {
		t.Helper()
		script := `exec "$@"`
		if trap {
			script = `trap '' HUP INT QUIT PIPE TERM; exec "$@"`
		}
		c := exec.Command("/bin/sh", append([]string{"-c", script, "sh"}, argv...)...)
		c.Env = env
		var stderr strings.Builder
		c.Stderr = &stderr
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%v: %v: %s", argv, err, stderr.String())
		}
		return sigIgn(t, string(out))
	}
	for _, tc := range []struct {
		name, mode, url string
		args            []string
		quiet           bool
	}{
		{"light", slots.ModeRecord, url, []string{"--version"}, false},
		{"record", slots.ModeRecord, url, nil, false},
		{"off", slots.ModeOff, url, nil, false},
		{"on", slots.ModeOn, url, nil, false},
		{"no dispatcher", "", gone, nil, false},
		{"not asked after a silence", "", url, nil, true},
	} {
		if tc.mode != "" {
			svc.SetMode(context.Background(), tc.mode, "owner")
		}
		for _, trap := range []bool{false, true} {
			for _, shell := range []string{"", "bash"} {
				if _, err := exec.LookPath("bash"); shell == "bash" && err != nil {
					continue
				}
				modeFile := filepath.Join(t.TempDir(), "mode")
				if tc.quiet {
					slotRun{ModeFile: modeFile}.keep(podMode{Mode: slots.ModeOn, Silent: time.Now()})
				}
				env := []string{"DISPATCHER_TEST_AS_MAIN=1", "DISPATCHER_URL=" + tc.url, "DISPATCHER_TOKEN=pod-a.pod.token",
					"DISPATCHER_IDENTITY=" + filepath.Join(dir, "none"), "AGENT_BUILD_SLOTS=2", "BUILD_SLOT_MODE_FILE=" + modeFile,
					"PATH=" + slotBin + ":" + dispBin + ":" + realBin + ":/usr/bin:/bin"}
				argv := append([]string{filepath.Join(slotBin, "tsc")}, tc.args...)
				if shell != "" {
					argv = append([]string{shell}, argv...)
				}
				direct := run(trap, env, append([]string{tsc}, tc.args...)...) & callerMask
				wrapped := run(trap, env, argv...) & callerMask
				name := tc.name + " " + shell
				if wrapped != direct {
					t.Errorf("%s, trapped %v: ignored through the wrapper %#x, directly %#x", name, trap, wrapped, direct)
				}
				if trap && wrapped != callerMask {
					t.Errorf("%s: the caller's ignored signals, through the wrapper: %#x, not %#x", name, wrapped, uint64(callerMask))
				}
			}
		}
	}
}

// countingHung is a dispatcher that never answers, and counts the asks.
func countingHung(t *testing.T) (string, *atomic.Int32) {
	var asks atomic.Int32
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	return srv.URL, &asks
}

// timed runs the wrapper and says how long it took; its command exits 4.
func timed(t *testing.T, r slotRun) time.Duration {
	t.Helper()
	start := time.Now()
	if code := r.run(context.Background()); code != 4 {
		t.Fatalf("exit %d", code)
	}
	return time.Since(start)
}

// TestR8_AHungDispatcherIsWaitedForOncePerPod: where the pod has not
// heard the mode is on, a dispatcher that does not answer is waited for
// half a second (BUILD_SLOT_ASK's default), once: the pod's next commands
// are not asked for, and run at once, until silentTime has passed; then
// one ask again, as short.
func TestR8_AHungDispatcherIsWaitedForOncePerPod(t *testing.T) {
	for _, known := range []string{"", slots.ModeRecord} {
		url, asks := countingHung(t)
		r, out := wrapper(t, url, "pod-a")
		r.remember(known)
		r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 4"}
		if took := timed(t, r); took < 400*time.Millisecond || took > 1500*time.Millisecond || asks.Load() != 1 {
			t.Fatalf("%q: the first: %s, %d asks", known, took, asks.Load())
		}
		if r.pod().Silent.IsZero() {
			t.Fatalf("%q: the silence not kept", known)
		}
		for range 3 {
			if took := timed(t, r); took > 300*time.Millisecond {
				t.Errorf("%q: a command after the silence took %s", known, took)
			}
		}
		if asks.Load() != 1 || out.String() != "" {
			t.Fatalf("%q: %d asks; said %q", known, asks.Load(), out.String())
		}
		r.keep(podMode{Mode: known, Silent: time.Now().Add(-silentTime - time.Second)})
		if took := timed(t, r); took < 400*time.Millisecond || took > 1500*time.Millisecond || asks.Load() != 2 {
			t.Fatalf("%q: after silentTime: %s, %d asks", known, took, asks.Load())
		}
	}
}

// TestR8_ModeOffHeardIsNotAsked: a pod that heard mode off less than
// offTime ago does not ask (whatever the dispatcher does): its command is
// exec'ed at once; after that, it asks again.
func TestR8_ModeOffHeardIsNotAsked(t *testing.T) {
	url, asks := countingHung(t)
	r, out := wrapper(t, url, "pod-a")
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 4"}
	r.remember(slots.ModeOff)
	for range 3 {
		if took := timed(t, r); took > 300*time.Millisecond {
			t.Errorf("mode off heard: %s", took)
		}
	}
	if asks.Load() != 0 || out.String() != "" {
		t.Fatalf("mode off heard: %d asks; said %q", asks.Load(), out.String())
	}
	r.keep(podMode{Mode: slots.ModeOff, Heard: time.Now().Add(-offTime - time.Second)})
	timed(t, r)
	if asks.Load() != 1 {
		t.Fatalf("mode off heard long ago: %d asks", asks.Load())
	}
}

// TestR8_APodThatHeardOnWaitsOnceThroughASilence: a pod that last heard
// the mode is on waits for a dispatcher that does not answer for
// BUILD_SLOT_UNREACHABLE once; its next commands run at once without a
// slot (said), not asked for, and after silentTime are asked for as any
// first ask (half a second), not BUILD_SLOT_UNREACHABLE. So the owner's
// switch to record during the dispatcher's incident is heard at the
// first answer, and the pod's commands then run as they are.
func TestR8_APodThatHeardOnWaitsOnceThroughASilence(t *testing.T) {
	mem, svc, url, f := flakyDispatcher(t, 1)
	svc.SetMode(context.Background(), slots.ModeOn, "owner")
	r, out := wrapper(t, url, "pod-a", "BUILD_SLOT_UNREACHABLE=1500ms")
	r.Client.HTTP = &http.Client{}
	r.As, r.Path, r.Args = "tsc", "/bin/sh", []string{"-c", "exit 4"}
	r.remember(slots.ModeOn)
	f.set("hang")
	svc.SetMode(context.Background(), slots.ModeRecord, "owner")
	if took := timed(t, r); took < 1400*time.Millisecond || took > 3*time.Second || !strings.Contains(out.String(), "tsc runs without a slot") {
		t.Fatalf("the first: %s, said %q", took, out.String())
	}
	asked := f.asks.Load()
	out.Reset()
	if took := timed(t, r); took > 300*time.Millisecond || f.asks.Load() != asked ||
		!strings.Contains(out.String(), "the dispatcher did not answer 0s ago (asked again 30s after): tsc runs without a slot") {
		t.Fatalf("the next: %s, %d asks more, said %q", took, f.asks.Load()-asked, out.String())
	}
	// After silentTime, still silent: asked as any first ask.
	backdate := func() {
		p := r.pod()
		p.Silent = time.Now().Add(-silentTime - time.Second)
		r.keep(p)
	}
	backdate()
	out.Reset()
	if took := timed(t, r); took < 400*time.Millisecond || took > 1200*time.Millisecond || !strings.Contains(out.String(), "tsc runs without a slot") {
		t.Fatalf("after silentTime: %s, said %q", took, out.String())
	}
	// It answers: the owner's switch is heard, and the command runs as it
	// is, counted.
	f.set("")
	backdate()
	out.Reset()
	if took := timed(t, r); took > 500*time.Millisecond || out.String() != "" {
		t.Fatalf("answered: %s, said %q", took, out.String())
	}
	if p := r.pod(); p.Mode != slots.ModeRecord || !p.Silent.IsZero() || time.Since(p.Heard) > time.Minute {
		t.Fatalf("the pod keeps %+v", p)
	}
	waitFor(t, "counted", func() bool { return strings.Contains(kinds(mem), "slot.taken") })
}

// TestR8_TheModeFile: the pod's mode file keeps the mode, when it was
// heard and when a silence began; a file of an earlier wrapper (the mode
// alone) is read; an answer of the same mode is not written each time.
func TestR8_TheModeFile(t *testing.T) {
	r := slotRun{ModeFile: filepath.Join(t.TempDir(), "mode")}
	os.WriteFile(r.ModeFile, []byte("on\n"), 0o644)
	if p := r.pod(); p.Mode != slots.ModeOn || !p.Heard.IsZero() || !p.Silent.IsZero() {
		t.Fatalf("an earlier file: %+v", p)
	}
	r.remember(slots.ModeRecord)
	r.silence()
	p := r.pod()
	if p.Mode != slots.ModeRecord || time.Since(p.Heard) > time.Minute || time.Since(p.Silent) > time.Minute {
		t.Fatalf("kept: %+v", p)
	}
	r.remember("")
	if p := r.pod(); p.Mode != slots.ModeRecord || !p.Silent.IsZero() {
		t.Fatalf("an answer without a mode: %+v", p)
	}
	st, _ := os.Stat(r.ModeFile)
	r.remember(slots.ModeRecord)
	if st2, _ := os.Stat(r.ModeFile); !os.SameFile(st, st2) {
		t.Fatalf("the same mode heard again was written")
	}
	os.WriteFile(r.ModeFile, []byte("sideways\nheard x\n"), 0o644)
	if p := r.pod(); p != (podMode{}) {
		t.Fatalf("a file of nothing: %+v", p)
	}
}
