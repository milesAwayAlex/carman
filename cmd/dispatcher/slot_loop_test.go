package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/slots"
)

// A command that asks for a slot for itself, as scripts/test.sh does
// (ADR 0133, section 3: `dispatcher slot run --always`, unless
// BUILD_SLOT_PID names a live holder), is run by the wrapper once, on
// every path: held, or run without a slot. Before, a heavy command run
// without a slot where the pod had no dispatcher's client, where slots
// were off, or where the mode was not on, was exec'ed with its
// environment as it was, and scripts/test.sh handed itself to the
// wrapper again without end.

// testShHead is scripts/test.sh's own lines up to the end of its build
// slot's block: what makes it ask for a slot for itself.
func testShHead(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../scripts/test.sh")
	if err != nil {
		t.Fatal(err)
	}
	var head []string
	for _, line := range strings.Split(string(b), "\n") {
		head = append(head, line)
		if line == "esac" {
			break
		}
	}
	text := strings.Join(head, "\n")
	if !strings.Contains(text, "dispatcher slot run") || !strings.Contains(text, "--always") {
		t.Fatalf("scripts/test.sh no longer asks for its slot in its first block:\n%s", text)
	}
	return text + "\n"
}

// TestR6_ACommandThatAsksForItsOwnSlotIsRunOnce: scripts/test.sh's own
// first block, and a command that asks again whatever the slots are,
// each run through `dispatcher slot run` on each of its paths: no
// dispatcher's client (the mode on heard, or none), the slots off in the
// pod, mode off heard a moment ago, a dispatcher that keeps none or has
// them off, a dispatcher not there or hung where on was not heard, one
// not asked after a silence, and, as before, on heard with a dispatcher
// not there, a slot held in mode record and in mode on. Each runs its
// command once, marked (BUILD_SLOT none, or its lease), and ends; and
// scripts/test.sh asks once under a wrapper of an older image too, which
// marks nothing; and a gone holder's mark left in the environment is
// replaced by the wrapper's.
func TestR6_ACommandThatAsksForItsOwnSlotIsRunOnce(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// The pod's `dispatcher` is this program, which counts its starts and
	// refuses past a few, so that a command that asks again without end
	// fails here at once.
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	shim := fmt.Sprintf(`#!/bin/sh
n=$(cat "$STARTS" 2>/dev/null || echo 0)
n=$((n + 1))
echo "$n" > "$STARTS"
if [ "$n" -gt 3 ]; then
    echo "dispatcher started $n times" >&2
    exit 99
fi
if [ -n "${OLD_WRAPPER:-}" ]; then
    # A wrapper of an older image: the command exec'ed, nothing marked.
    while [ "$1" != "--" ]; do shift; done
    shift
    exec "$@"
fi
DISPATCHER_TEST_AS_MAIN=1 exec %q "$@"
`, self)
	if err := os.WriteFile(filepath.Join(bin, "dispatcher"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	ran := "echo \"ran ${BUILD_SLOT:-unmarked} ${BUILD_SLOT_PID:-} $$\" >> \"$OUT\"\n"
	testSh := filepath.Join(dir, "test.sh")
	os.WriteFile(testSh, []byte(testShHead(t)+ran), 0o755)
	// One that asks whether or not the pod keeps slots.
	always := filepath.Join(dir, "always.sh")
	os.WriteFile(always, []byte(`#!/bin/sh
if ! { [ -n "${BUILD_SLOT_PID:-}" ] && kill -0 "$BUILD_SLOT_PID" 2>/dev/null; }; then
    exec dispatcher slot run --as always --always -- "$0" "$@"
fi
`+ran), 0o755)

	_, svc, url := slotDispatcher(t, 2)
	_, _, none := slotDispatcher(t, 0)
	_, offSvc, offURL := slotDispatcher(t, 2)
	offSvc.SetMode(context.Background(), slots.ModeOff, "owner")
	gone := closedPort(t)
	hung, _ := countingHung(t)
	for _, tc := range []struct {
		name, url, slots, mode string
		pod                    podMode
		marked                 string
		old                    bool
		env                    []string
	}{
		{name: "no dispatcher's client, on heard", slots: "2", pod: podMode{Mode: slots.ModeOn}, marked: "none"},
		{name: "no dispatcher's client, nothing heard", slots: "2", marked: "none"},
		{name: "slots off in the pod", url: url, slots: "off", marked: "none"},
		{name: "mode off heard a moment ago", url: gone, slots: "2", pod: podMode{Mode: slots.ModeOff, Heard: time.Now()}, marked: "none"},
		{name: "a dispatcher that keeps no slots", url: none, slots: "2", marked: "none"},
		{name: "a dispatcher with slots off", url: offURL, slots: "2", marked: "none"},
		{name: "a dispatcher not there, on not heard", url: gone, slots: "2", pod: podMode{Mode: slots.ModeRecord}, marked: "none"},
		{name: "a hung dispatcher, on not heard", url: hung, slots: "2", marked: "none"},
		{name: "not asked after a silence, on not heard", url: url, slots: "2", pod: podMode{Mode: slots.ModeRecord, Silent: time.Now()}, marked: "none"},
		{name: "on heard, a dispatcher not there", url: gone, slots: "2", pod: podMode{Mode: slots.ModeOn}, marked: "none"},
		{name: "held in mode record", url: url, slots: "2", mode: slots.ModeRecord, marked: "slot-"},
		{name: "held in mode on", url: url, slots: "2", mode: slots.ModeOn, marked: "slot-"},
		// scripts/test.sh keeps its own ask (the same process, exec'ed
		// again), where the pod's wrapper is older and marks nothing.
		{name: "an older wrapper", url: url, slots: "2", marked: "unmarked", old: true},
		// What a command left behind by a finished one carries: its
		// holder's mark, the holder gone. The wrapper's mark is the one
		// read.
		{name: "a gone holder's mark, no dispatcher's client", slots: "2", marked: "none",
			env: []string{"BUILD_SLOT=slot-gone", "BUILD_SLOT_PID=" + strconv.Itoa(gonePid(t))}},
		{name: "a gone holder's mark, held in mode record", url: url, slots: "2", mode: slots.ModeRecord, marked: "slot-",
			env: []string{"BUILD_SLOT=slot-gone", "BUILD_SLOT_PID=" + strconv.Itoa(gonePid(t))}},
	} {
		if tc.mode != "" {
			svc.SetMode(context.Background(), tc.mode, "owner")
		}
		for _, script := range []string{testSh, always} {
			if script == testSh && tc.slots == "off" || script == always && tc.old {
				// scripts/test.sh asks for no slot where the pod keeps
				// none; only it keeps its own ask.
				continue
			}
			name := tc.name + ", " + filepath.Base(script)
			run := t.TempDir()
			modeFile := filepath.Join(run, "mode")
			if tc.pod.Mode != "" {
				slotRun{ModeFile: modeFile}.keep(tc.pod)
			}
			out, starts := filepath.Join(run, "out"), filepath.Join(run, "starts")
			env := []string{"PATH=" + bin + ":/usr/bin:/bin", "AGENT_BUILD_SLOTS=" + tc.slots, "BUILD_SLOT_MODE_FILE=" + modeFile,
				"DISPATCHER_IDENTITY=" + filepath.Join(run, "none"), "OUT=" + out, "STARTS=" + starts}
			if tc.url != "" {
				env = append(env, "DISPATCHER_URL="+tc.url, "DISPATCHER_TOKEN=pod-a.pod.token")
			}
			if tc.old {
				env = append(env, "OLD_WRAPPER=1")
			}
			env = append(env, tc.env...)
			ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
			c := exec.CommandContext(ctx, script)
			c.Env = env
			said, err := c.CombinedOutput()
			done()
			if err != nil {
				t.Errorf("%s: %v: %s", name, err, said)
				continue
			}
			b, _ := os.ReadFile(out)
			got := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
			if len(got) != 1 || !strings.HasPrefix(got[0], "ran "+tc.marked) || strings.HasPrefix(got[0], "ran slot-gone") {
				t.Errorf("%s: ran %q, want once, marked %s", name, got, tc.marked)
			} else if f := strings.Fields(got[0]); tc.marked == "none" && (len(f) != 4 || f[2] != f[3]) {
				// Run without a slot, exec'ed: the mark names the
				// command's own process.
				t.Errorf("%s: ran %q, want BUILD_SLOT_PID its own pid", name, got)
			}
			if n, _ := os.ReadFile(starts); strings.TrimSpace(string(n)) != "1" {
				t.Errorf("%s: dispatcher started %s times", name, strings.TrimSpace(string(n)))
			}
		}
	}
}

// gonePid is the pid of a process that has ended.
func gonePid(t *testing.T) int {
	t.Helper()
	c := exec.Command("/bin/true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}
