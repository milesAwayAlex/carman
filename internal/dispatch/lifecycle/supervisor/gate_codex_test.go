package supervisor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// The gate on a session on Codex (ADR 0148, decision 7; slice B3b).

// M8: the processes as /proc had them at a Codex turn's Stop (recorded on
// Codex 0.177.4 against the stand-in, the environments cut to Codex's and
// the dispatcher's variables): codex (66397) under its parent (66396, here
// the supervisor), its code-mode host, the Stop hook running, and the
// command it left running (`sleep 600`, an exec_command that yielded).
// The command is the one shell, known by CODEX_TOOL_CALL_ID, not by a
// command line; the hook and the host are not; the first harness's mark
// finds none of them. A subagent the conversation's file says began and
// not ended is in flight.
func TestM8TheGateFindsWhatACodexTurnLeftRunning(t *testing.T) {
	old := procRoot
	procRoot = "testdata/codex-proc"
	t.Cleanup(func() { procRoot = old })
	procs := Procs()
	if len(procs) != 5 || procs[66397].PPID != 66396 {
		t.Fatalf("the recorded /proc reads as %+v", procs)
	}
	running := "../../../harness/testdata/codex-gate/rollout-subagent-running.jsonl"
	r := whatRuns(procs, 66396, 66397, nil, running, harness.Codex)
	if len(r.Shells) != 1 || r.Shells[0].PID != 66528 || r.Shells[0].Cmd != "sleep 600" {
		t.Errorf("shells %+v; want the command left running, 66528", r.Shells)
	}
	if len(r.Strays) != 0 {
		t.Errorf("strays %+v; codex is the harness", r.Strays)
	}
	if len(r.Subagents) != 1 || !strings.Contains(r.Subagents[0], "stand-in: slow 40") {
		t.Errorf("subagents %v; want the one spawned", r.Subagents)
	}
	if w := r.words(); len(w) != 2 || !strings.Contains(w[0], "a background shell of yours (pid 66528): sleep 600") {
		t.Errorf("words %v", w)
	}
	ended := "../../../harness/testdata/codex-gate/rollout-subagent-ended.jsonl"
	if r := whatRuns(procs, 66396, 66397, nil, ended, harness.Codex); len(r.Subagents) != 0 {
		t.Errorf("a subagent whose end was told: %v", r.Subagents)
	}
	if r := whatRuns(procs, 66396, 66397, nil, "", ""); len(r.Shells) != 0 {
		t.Errorf("the first harness's mark took %+v for its shells", r.Shells)
	}
}

// M8: on a session on Codex the gate refuses the turn's end once for a
// command Codex left running and a subagent in flight, then ends the
// command (its group) at the second, on record (gate.refused, gate.ended),
// saying that the subagents end with `codex exec`.
func TestM8TheGateOnCodexRefusesThenEnds(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Start)
	s.reply.Profile.HarnessName = string(harness.Codex)
	s.cmds = newCommands(t.TempDir(), nil)
	shell := startStray(t)
	const codex = 4242
	s.harness = codex
	root := t.TempDir()
	dir := filepath.Join(root, strconv.Itoa(shell.Process.Pid))
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "environ"), []byte("CODEX_THREAD_ID=t1\x00CODEX_TOOL_CALL_ID=exec-1\x00"), 0o644)
	old := procRoot
	procRoot = root
	listProcs = func() map[int]Proc {
		return map[int]Proc{
			codex:             {PID: codex, PPID: os.Getpid(), PGID: codex, Cmd: "codex exec --json -"},
			shell.Process.Pid: {PID: shell.Process.Pid, PPID: codex, PGID: shell.Process.Pid, Cmd: "sleep 600"},
		}
	}
	t.Cleanup(func() { listProcs, procRoot = Procs, old })
	transcript := "../../../harness/testdata/codex-gate/rollout-subagent-running.jsonl"
	first := s.Handle(Request{Op: "gate", Session: sid, Transcript: transcript})
	if !first.Block || !strings.Contains(first.Reason, "sleep 600") || !strings.Contains(first.Reason, "a subagent still working") ||
		!strings.Contains(first.Reason, "dispatcher run --detach") {
		t.Fatalf("first = %+v", first)
	}
	second := s.Handle(Request{Op: "gate", Session: sid, Transcript: transcript})
	if second.Block || !strings.Contains(second.Reason, "Ended") || !strings.Contains(second.Reason, "codex exec") {
		t.Fatalf("second = %+v", second)
	}
	waited := make(chan struct{})
	go func() { shell.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not ended")
	}
	s.settle(5 * time.Second)
	if got := strings.Join(d.kinds(), ","); got != "gate.refused,gate.ended" {
		t.Errorf("reports %s", got)
	}
}

// M8: when a process started is read from /proc (testdata, made up: up at
// 1798000000, codex started 100.5 seconds after), given two seconds early;
// what cannot be told is no time, which the gate takes for not known. The
// test's own process started in the last hour, and not after now.
func TestM8WhenTheHarnessStartedIsReadFromProc(t *testing.T) {
	old := procRoot
	t.Cleanup(func() { procRoot = old })
	root := t.TempDir()
	procRoot = root
	os.MkdirAll(filepath.Join(root, "42"), 0o755)
	os.WriteFile(filepath.Join(root, "42", "stat"), []byte("42 (a (b) c) S 1 42 42 0 -1 4194304 1 2 3 4 5 6 7 8 20 0 9 0 10050 1 2 3"), 0o644)
	if got := procStarted(42); !got.IsZero() {
		t.Errorf("with no /proc/stat: %v", got)
	}
	os.WriteFile(filepath.Join(root, "stat"), []byte("cpu 1 2 3\nbtime 1798000000\nprocesses 9\n"), 0o644)
	if got, want := procStarted(42), time.Unix(1798000098, 500e6); !got.Equal(want) {
		t.Errorf("started %v; want %v", got, want)
	}
	for _, pid := range []int{0, -1, 43} {
		if got := procStarted(pid); !got.IsZero() {
			t.Errorf("process %d started %v", pid, got)
		}
	}
	procRoot = old
	if got := procStarted(os.Getpid()); got.After(time.Now()) || time.Since(got) > time.Hour {
		t.Errorf("this process started %v", got)
	}
}
