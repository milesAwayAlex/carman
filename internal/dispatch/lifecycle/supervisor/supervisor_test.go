package supervisor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

const sid = "0123abcd-0000-4000-8000-000000000001"

// fakeD is the dispatcher as a session's pod sees it.
type fakeD struct {
	mu       sync.Mutex
	queue    []message.Message
	arrived  chan struct{}
	reports  []runner.Report
	presence []string
	answers  []string
	failed   []string // the answers given as failed, by message
	reply    runner.PodReply
	// slow is how long each report but the pod's, and each tell, takes.
	slow time.Duration
	// yield: what an idle pod waiting for a wake is asked (ADR 0118).
	yield string
}

func newD() *fakeD {
	return &fakeD{arrived: make(chan struct{}, 100), reply: runner.PodReply{Session: sid,
		Profile: runner.Profile{Model: "claude-opus-5-5", Harness: "2.1.332", Flags: []string{"--permission-mode", "bypassPermissions"}},
		Task:    runner.Task{ID: "t1", Title: "A change", Brief: "Change the thing.", Done: "it is merged", Creator: "owner"}}}
}

func (d *fakeD) send(m message.Message) {
	d.mu.Lock()
	if m.Sent.IsZero() {
		m.Sent = time.Now()
	}
	d.queue = append(d.queue, m)
	d.mu.Unlock()
	d.arrived <- struct{}{}
}

func (d *fakeD) Report(_ context.Context, r runner.Report) (runner.PodReply, error) {
	if r.Kind != runner.KindPod {
		time.Sleep(d.slow)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reports = append(d.reports, r)
	if r.Finish != "" {
		// As the runner does: the routine's task finished, its session ends.
		d.reply.Ended = "its task finished " + r.Finish
	}
	return d.reply, nil
}

func (d *fakeD) Present(_ context.Context, state string) error {
	d.mu.Lock()
	d.presence = append(d.presence, state)
	d.mu.Unlock()
	return nil
}

func (d *fakeD) Take(ctx context.Context, how string, ids []string, wait time.Duration) (message.Taken, error) {
	deadline := time.After(wait)
	for {
		d.mu.Lock()
		if len(d.queue) > 0 {
			t := message.Taken{Messages: d.queue}
			var words []string
			for _, m := range d.queue {
				words = append(words, fmt.Sprintf("<message from=%q>%s</message>", m.From, m.Body))
			}
			t.Text = strings.Join(words, "\n")
			d.queue = nil
			d.mu.Unlock()
			return t, nil
		}
		yield := d.yield
		d.mu.Unlock()
		if how == "wake" && yield != "" {
			return message.Taken{Yield: yield}, nil
		}
		if wait <= 0 {
			return message.Taken{}, nil
		}
		select {
		case <-ctx.Done():
			return message.Taken{}, nil
		case <-deadline:
			return message.Taken{}, nil
		case <-d.arrived:
		}
	}
}

func (d *fakeD) Answer(_ context.Context, id, body string, failed bool) error {
	d.mu.Lock()
	d.answers = append(d.answers, id+": "+body)
	if failed {
		d.failed = append(d.failed, id)
	}
	d.mu.Unlock()
	return nil
}

func (d *fakeD) Tell(_ context.Context, body string) error {
	time.Sleep(d.slow)
	d.send(message.Message{ID: "self-" + fmt.Sprint(time.Now().UnixNano()), From: message.SessionAddress(sid), Body: body})
	return nil
}

func (d *fakeD) kinds() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.reports {
		out = append(out, r.Kind)
	}
	return out
}

// fakeHarness writes a transcript as a harness would, and records turns.
type fakeHarness struct {
	dir   string
	mu    sync.Mutex
	turns []Turn
	// during runs inside a turn; withCtx too, given the turn's context.
	during  func(Turn)
	withCtx func(context.Context, Turn)
	// fail: the turns end failed, as an error of the model's API.
	fail bool
	// refuse: the turns do not run, the harness failing to start.
	refuse error
	// missing: what set-up says it could not install.
	missing []string
}

func (h *fakeHarness) Setup(context.Context) (SetUp, error) {
	return SetUp{Version: "2.1.332", Flags: []string{"--permission-mode", "bypassPermissions"}, Missing: h.missing}, nil
}

func (h *fakeHarness) Turn(ctx context.Context, t Turn) (TurnResult, error) {
	h.mu.Lock()
	h.turns = append(h.turns, t)
	h.mu.Unlock()
	if h.refuse != nil {
		return TurnResult{}, h.refuse
	}
	if h.during != nil {
		h.during(t)
	}
	if h.withCtx != nil {
		h.withCtx(ctx, t)
	}
	p := filepath.Join(h.dir, "projects", "-session-work", t.Session+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	f, _ := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	fmt.Fprintf(f, "{\"turn\":%q}\n", t.Prompt)
	f.Close()
	if h.fail {
		return TurnResult{Result: "API Error: 529 overloaded", Failed: true}, nil
	}
	return TurnResult{Result: fmt.Sprintf("done (turn %d)", len(h.turns))}, nil
}

func (h *fakeHarness) all() []Turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Turn(nil), h.turns...)
}

func newSupervisor(t *testing.T, lifecycle string) (*Supervisor, *fakeD, *fakeHarness) {
	dir := t.TempDir()
	d, h := newD(), &fakeHarness{dir: dir}
	s := &Supervisor{Config: Config{Session: sid, Dir: dir, Grace: 300 * time.Millisecond, Lifecycle: lifecycle,
		Gather: 400 * time.Millisecond, Quiet: 100 * time.Millisecond, Socket: filepath.Join(dir, "s.sock")},
		D: d, Harness: h}
	return s, d, h
}

func run(t *testing.T, s *Supervisor) chan error {
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	return done
}

func wait(t *testing.T, done chan error, within time.Duration) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(within):
		t.Fatal("the pod did not end")
	}
}

// M-lifecycle: a session's first pod begins the conversation with its
// task, answers what woke it, waits out the grace and ends, hot.
func TestR6_FirstPodBeginsAndEndsAfterTheGrace(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	d.reply.Answer = []string{"m0"}
	start := time.Now()
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || turns[0].Resume || !strings.Contains(turns[0].Prompt, "Change the thing.") ||
		!strings.Contains(turns[0].Prompt, "dispatcher run --detach") || turns[0].Model != "claude-opus-5-5" || turns[0].Name != "t1" {
		t.Fatalf("turns = %+v", turns)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Errorf("the pod ended before the grace")
	}
	if got := strings.Join(d.kinds(), ","); got != "pod,turn,idle,hot" {
		t.Errorf("reports %s; want pod,turn,idle,hot", got)
	}
	if len(d.answers) != 1 || !strings.HasPrefix(d.answers[0], "m0: done") {
		t.Errorf("answers %v", d.answers)
	}
	if last := d.presence[len(d.presence)-1]; last != message.Ended {
		t.Errorf("presence ends %q", last)
	}
	for _, sub := range []string{"projects", "work", "commands"} {
		if _, err := os.Stat(filepath.Join(s.Dir, sub)); err != nil {
			t.Errorf("no %s on the volume", sub)
		}
	}
}

// A wake resumes the conversation with the messages that woke it; one that
// comes within the grace is a turn in the same pod; messages close
// together go to one turn.
func TestR2_WakeResumesAndTakesWhatComesWithinTheGrace(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.send(message.Message{ID: "m1", From: "owner", Body: "first"})
	done := run(t, s)
	time.Sleep(150 * time.Millisecond)
	d.send(message.Message{ID: "m2", From: "agent/x", Body: "second"})
	time.Sleep(50 * time.Millisecond)
	d.send(message.Message{ID: "m3", From: "agent/x", Body: "third"})
	wait(t, done, 5*time.Second)
	turns := h.all()
	if len(turns) != 2 || !turns[0].Resume || !strings.Contains(turns[0].Prompt, "first") || strings.Contains(turns[0].Prompt, "Change the thing.") {
		t.Fatalf("turns = %+v", turns)
	}
	if !strings.Contains(turns[1].Prompt, "second") || !strings.Contains(turns[1].Prompt, "third") {
		t.Errorf("the second turn = %q; want both later messages, given together", turns[1].Prompt)
	}
	if len(d.answers) != 3 {
		t.Errorf("answers %v; want m1, m2, m3", d.answers)
	}
}

// A registered command holds the pod past the grace, and its exit wakes
// the session with its code and output, which is not answered.
func TestR2_RegisteredCommandHoldsAndWakes(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	h.during = func(tn Turn) {
		if len(h.all()) == 1 {
			resp, err := Ask(s.Socket, Request{Op: "run", Argv: []string{"sleep 0.6; echo built; exit 3"}, Timeout: "1m", Cwd: s.Dir, Env: os.Environ()})
			if err != nil || resp.Command == nil || resp.Command.ID != "1" {
				t.Errorf("run = %+v, %v", resp, err)
			}
			list, _ := Ask(s.Socket, Request{Op: "list"})
			if len(list.Commands) != 1 {
				t.Errorf("list = %+v", list)
			}
		}
	}
	wait(t, run(t, s), 10*time.Second)
	turns := h.all()
	if len(turns) != 2 || !strings.Contains(turns[1].Prompt, "Registered command 1") || !strings.Contains(turns[1].Prompt, "code 3") ||
		!strings.Contains(turns[1].Prompt, "built") {
		t.Fatalf("turns = %+v", turns)
	}
	kinds := strings.Join(d.kinds(), ",")
	if !strings.Contains(kinds, "command.registered") || !strings.Contains(kinds, "held") || !strings.Contains(kinds, "command.exited") {
		t.Errorf("reports %s", kinds)
	}
	if len(d.answers) != 0 {
		t.Errorf("the command's exit was answered: %v", d.answers)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "commands", "1.exit"))
	if err != nil || !strings.Contains(string(b), `"code":3`) {
		t.Errorf("1.exit = %s, %v", b, err)
	}
	// A second pod on the volume numbers on.
	c := newCommands(filepath.Join(s.Dir, "commands"), nil)
	if c.next != 1 {
		t.Errorf("next = %d; want 1", c.next)
	}
}

// TestR6_ASlowDispatcherHoldsNothingUp: with every report and tell slower
// than the grace, a command is registered at once and its exit still
// wakes the session before the pod ends (found in review: the socket
// timed out, and the pod went hot before the exit was told).
func TestR6_ASlowDispatcherHoldsNothingUp(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	d.slow = 700 * time.Millisecond
	h.during = func(tn Turn) {
		if len(h.all()) == 1 {
			began := time.Now()
			resp, err := Ask(s.Socket, Request{Op: "run", Argv: []string{"exit 0"}, Timeout: "1m", Cwd: s.Dir, Env: os.Environ()})
			if err != nil || resp.Command == nil {
				t.Errorf("run = %+v, %v", resp, err)
			}
			if took := time.Since(began); took > 300*time.Millisecond {
				t.Errorf("the registration waited %s on the dispatcher", took)
			}
		}
	}
	wait(t, run(t, s), 30*time.Second)
	if turns := h.all(); len(turns) != 2 || !strings.Contains(turns[1].Prompt, "Registered command 1") {
		t.Fatalf("turns = %+v; want the command's exit to wake a second", turns)
	}
	if kinds := strings.Join(d.kinds(), ","); !strings.Contains(kinds, "command.exited") || !strings.HasSuffix(kinds, "hot") {
		t.Errorf("reports %s; want all sent, hot last", kinds)
	}
}

// TestR6_AnEndedPodRecordsItsCommands: a pod ended from outside while a
// command runs ends the command, writes its exit and reports it.
func TestR6_AnEndedPodRecordsItsCommands(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	ctx, cancel := context.WithCancel(context.Background())
	h.during = func(tn Turn) {
		if _, err := Ask(s.Socket, Request{Op: "run", Argv: []string{"sleep", "30"}, Timeout: "1m", Cwd: s.Dir, Env: os.Environ()}); err != nil {
			t.Error(err)
		}
		time.AfterFunc(500*time.Millisecond, cancel)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	wait(t, done, 30*time.Second)
	if b, err := os.ReadFile(filepath.Join(s.Dir, "commands", "1.exit")); err != nil || !strings.Contains(string(b), `"code"`) {
		t.Errorf("1.exit = %s, %v", b, err)
	}
	if kinds := strings.Join(d.kinds(), ","); !strings.Contains(kinds, "command.exited") || !strings.HasSuffix(kinds, "hot") {
		t.Errorf("reports %s", kinds)
	}
}

// A command ended at its timeout is recorded so.
func TestR6_RegisteredCommandTimeout(t *testing.T) {
	dir := t.TempDir()
	got := make(chan runner.Command, 1)
	c := newCommands(dir, func(cmd runner.Command, _ string) { got <- cmd })
	if _, err := c.start([]string{"sleep", "30"}, 0, dir, nil); err == nil {
		t.Error("a command with no timeout was taken")
	}
	if _, err := c.start([]string{"sleep", "30"}, 200*time.Millisecond, dir, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case cmd := <-got:
		if cmd.Code == nil || *cmd.Code != codeTimedOut {
			t.Errorf("code %v; want %d", cmd.Code, codeTimedOut)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the command was not ended at its timeout")
	}
}

// A pod only to compact runs that one turn and ends at once.
func TestR6_CompactionPod(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Compact)
	s.Grace = time.Hour
	s.Input = "/compact"
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || turns[0].Prompt != "/compact" {
		t.Fatalf("turns = %+v", turns)
	}
	d.mu.Lock()
	last := d.reports[len(d.reports)-1]
	d.mu.Unlock()
	if last.Kind != runner.KindHot || last.Reason != "compacted" {
		t.Errorf("last report %+v", last)
	}
}

// The gate: what a turn left running, from the processes and the
// conversation's record.
func TestR6_WhatRuns(t *testing.T) {
	procs := map[int]Proc{
		1:  {PID: 1, PPID: 0, PGID: 1, Cmd: "dispatcher supervise"},
		10: {PID: 10, PPID: 1, PGID: 10, Cmd: "claude -p --resume x"},
		11: {PID: 11, PPID: 10, PGID: 11, Cmd: "node mcp-server.js"},
		12: {PID: 12, PPID: 10, PGID: 12, Cmd: "/bin/bash -c source /home/agent/.claude/shell-snapshots/snapshot-bash-1.sh 2>/dev/null || true && eval 'go test ./...' < /dev/null && pwd -P >| /tmp/claude-1-cwd"},
		13: {PID: 13, PPID: 12, PGID: 12, Cmd: "go test ./..."},
		14: {PID: 14, PPID: 10, PGID: 14, Cmd: "/bin/sh -c dispatcher hook claude-code"},
		20: {PID: 20, PPID: 1, PGID: 20, Cmd: "sleep 600"},
		30: {PID: 30, PPID: 1, PGID: 30, Cmd: "make build"},
	}
	transcript := filepath.Join(t.TempDir(), "x.jsonl")
	os.WriteFile(transcript, []byte(strings.Join([]string{
		`{"type":"user","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a1","description":"Review the change"}}`,
		`{"type":"user","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a2","description":"Search the logs"}}`,
		`{"type":"user","message":{"content":"<task-notification>\n<task-id>a1</task-id>\n<status>completed</status>"}}`,
	}, "\n")+"\n"), 0o640)
	r := whatRuns(procs, 1, 10, map[int]bool{30: true}, transcript, "", Running{})
	if len(r.Shells) != 1 || r.Shells[0].PID != 12 {
		t.Errorf("shells %+v; want the background shell 12", r.Shells)
	}
	if len(r.Strays) != 1 || r.Strays[0].PID != 20 {
		t.Errorf("strays %+v; want 20 (30 is registered)", r.Strays)
	}
	if len(r.Subagents) != 1 || !strings.Contains(r.Subagents[0], "Search the logs") {
		t.Errorf("subagents %v; want a2 only", r.Subagents)
	}
	if w := r.words(); len(w) != 3 || !strings.Contains(w[0], "go test ./...") {
		t.Errorf("words %v", w)
	}
}

// The gate refuses once, then ends what runs, on record.
func TestR6_GateRefusesThenEnds(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Start)
	s.cmds = newCommands(t.TempDir(), nil)
	stray := startStray(t)
	listProcs = func() map[int]Proc {
		return map[int]Proc{stray.Process.Pid: {PID: stray.Process.Pid, PPID: os.Getpid(), PGID: stray.Process.Pid, Cmd: "sleep 600"}}
	}
	t.Cleanup(func() { listProcs = Procs })
	if r := s.Handle(Request{Op: "gate", Session: "a-harness-inside"}); r.Block {
		t.Errorf("another harness's stop was refused: %+v", r)
	}
	first := s.Handle(Request{Op: "gate"})
	if !first.Block || !strings.Contains(first.Reason, "sleep 600") || !strings.Contains(first.Reason, "dispatcher run") {
		t.Fatalf("first = %+v", first)
	}
	second := s.Handle(Request{Op: "gate"})
	if second.Block || !strings.Contains(second.Reason, "Ended") {
		t.Fatalf("second = %+v", second)
	}
	waited := make(chan struct{})
	go func() { stray.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the stray was not ended")
	}
	s.settle(5 * time.Second)
	if got := strings.Join(d.kinds(), ","); got != "gate.refused,gate.ended" {
		t.Errorf("reports %s", got)
	}
	listProcs = func() map[int]Proc { return nil }
	if r := s.Handle(Request{Op: "gate"}); r.Block {
		t.Errorf("with nothing running: %+v", r)
	}
}

// TestR6_GateEndsWhatIsBelow: a background shell is ended with what it
// started, though that is in another group: left, it would be taken in by
// the subreaper and refused again as a process nothing registered.
func TestR6_GateEndsWhatIsBelow(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Start)
	s.cmds = newCommands(t.TempDir(), nil)
	shell, child := startStray(t), startStray(t)
	s.harness = 1
	listProcs = func() map[int]Proc {
		return map[int]Proc{
			shell.Process.Pid: {PID: shell.Process.Pid, PPID: 1, PGID: shell.Process.Pid, Cmd: "/bin/bash -c source /home/agent/.claude/shell-snapshots/x.sh && eval 'sleep 600' < /dev/null"},
			child.Process.Pid: {PID: child.Process.Pid, PPID: shell.Process.Pid, PGID: child.Process.Pid, Cmd: "sleep 600"},
		}
	}
	t.Cleanup(func() { listProcs = Procs })
	if r := s.Handle(Request{Op: "gate"}); !r.Block {
		t.Fatalf("first = %+v", r)
	}
	if r := s.Handle(Request{Op: "gate"}); r.Block {
		t.Fatalf("second = %+v", r)
	}
	for _, c := range []*exec.Cmd{shell, child} {
		waited := make(chan struct{})
		go func() { c.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(10 * time.Second):
			t.Fatalf("pid %d was not ended", c.Process.Pid)
		}
	}
	s.settle(5 * time.Second)
	if got := strings.Join(d.kinds(), ","); got != "gate.refused,gate.ended" {
		t.Errorf("reports %s", got)
	}
}

func TestTurnArgs(t *testing.T) {
	a := strings.Join(Turn{Session: sid, Resume: true, Model: "m", Effort: "high", Budget: "2", Flags: []string{"--x", "y z"}}.Args(), "|")
	if a != "-p|--resume|"+sid+"|--model|m|--effort|high|--max-budget-usd|2|--output-format|stream-json|--verbose|--x|y z" {
		t.Errorf("args %s", a)
	}
	if a := (Turn{Session: sid}).Args(); a[1] != "--session-id" {
		t.Errorf("a new conversation: %v", a)
	}
}

func TestLastResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(p, []byte(`{"type":"system"}`+"\n"+`{"type":"result","result":"All done.","is_error":false}`+"\n"), 0o640)
	if r := lastResult(p); r.Result != "All done." || r.Failed || r.Cut {
		t.Errorf("result %+v", r)
	}
	// M8: an error the first harness says began at the model's API is a
	// cut turn (ADR 0148, slice C8); another failure is not.
	os.WriteFile(p, []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 529 overloaded"}`+"\n"), 0o640)
	if r := lastResult(p); !r.Failed || !r.Cut {
		t.Errorf("an API error: %+v", r)
	}
	os.WriteFile(p, []byte(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached the maximum number of turns"}`+"\n"), 0o640)
	if r := lastResult(p); !r.Failed || r.Cut {
		t.Errorf("another failure: %+v", r)
	}
}

func startStray(t *testing.T) *exec.Cmd {
	t.Helper()
	c := exec.Command("sleep", "600")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill() })
	return c
}

// A session that takes its task over is started with the hand-over; one
// that hands over in a turn ends its pod when the turn does, with a long
// grace left and a message waiting, which is for the next session.
func TestR6_HandOverInAndOut(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	s.Grace = time.Hour
	d.reply.Task.Sessions = []string{"old-session", sid}
	d.reply.Task.Handovers = []records.Handover{{From: "old-session", To: sid, Why: records.ByCompactions, By: "agent/builder",
		Text: "Done: the parser. Left: the printer.", Volume: "session-old-session"}}
	h.during = func(Turn) {
		if r := s.Handle(Request{Op: "ended", Session: "another"}); r.Error == "" {
			t.Error("another session's hand-over was taken")
		}
		s.Handle(Request{Op: "ended", Session: sid})
		d.send(message.Message{ID: "late", From: "owner", Body: "for whoever has the task"})
	}
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("%d turns; want the first only", len(turns))
	}
	p := turns[0].Prompt
	for _, want := range []string{"continuing task t1 after the session before you handed it over", "Done: the parser. Left: the printer.",
		"you are session 2 of it", "Its volume is yours", "Change the thing."} {
		if !strings.Contains(p, want) {
			t.Errorf("the first prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "given a task by the dispatcher") {
		t.Error("a continuing session is told it was given the task anew")
	}
	if got := strings.Join(d.kinds(), ","); got != "pod,turn,idle,hot" {
		t.Errorf("reports %s; want pod,turn,idle,hot", got)
	}
	if len(d.answers) != 0 {
		t.Errorf("a message after the hand-over was answered by the old session: %v", d.answers)
	}
}

func (d *fakeD) setReply(f func(*runner.PodReply)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(&d.reply)
}

func (d *fakeD) lastReport() runner.Report {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reports[len(d.reports)-1]
}

// firstOf is the first report of a kind, nil for none.
func (d *fakeD) firstOf(kind string) *runner.Report {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.reports {
		if d.reports[i].Kind == kind {
			r := d.reports[i]
			return &r
		}
	}
	return nil
}

// S3: a session that finishes its own task in a turn has its pod end when
// the turn is over (the dispatcher says so in reply to the report), not
// after the grace; a pod that starts for an ended session runs no turn.
func TestS3_APodEndsWhenItsSessionEnds(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	s.Grace = time.Hour
	h.during = func(Turn) { d.setReply(func(r *runner.PodReply) { r.Ended = "its task is done" }) }
	wait(t, run(t, s), 5*time.Second)
	if got := strings.Join(d.kinds(), ","); got != "pod,turn,idle,hot" {
		t.Errorf("reports %s", got)
	}
	if last := d.lastReport(); !strings.Contains(last.Reason, "its task is done") {
		t.Errorf("the pod ended for %q", last.Reason)
	}

	s, d, h = newSupervisor(t, runner.Woken)
	d.reply.Ended = "its task is cancelled"
	d.send(message.Message{ID: "m1", From: "owner", Body: "still there?"})
	wait(t, run(t, s), 5*time.Second)
	if len(h.all()) != 0 {
		t.Errorf("an ended session's pod ran a turn: %+v", h.all())
	}
}

// S8: a pod to compact that is no longer asked for runs no turn.
func TestS8_ACompactionNoLongerAskedRunsNoTurn(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Compact)
	d.reply.Skip = "no longer asked for"
	wait(t, run(t, s), 5*time.Second)
	if len(h.all()) != 0 {
		t.Errorf("turns: %+v", h.all())
	}
	if last := d.lastReport(); last.Kind != runner.KindHot || !strings.Contains(last.Reason, "nothing to compact") {
		t.Errorf("last report %+v", last)
	}
}

// S1: a turn that ends failed is reported so (for the dispatcher to wake
// the session again); a compaction's that fails is not.
func TestS1_AFailedTurnIsReported(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	h.fail = true
	wait(t, run(t, s), 5*time.Second)
	var idle *runner.Report
	d.mu.Lock()
	for i := range d.reports {
		if d.reports[i].Kind == runner.KindIdle {
			idle = &d.reports[i]
			break
		}
	}
	d.mu.Unlock()
	if idle == nil || !idle.Failed || !strings.Contains(idle.Reason, "529") {
		t.Fatalf("the idle report after a failed turn: %+v", idle)
	}

	s, d, h = newSupervisor(t, runner.Compact)
	h.fail = true
	wait(t, run(t, s), 5*time.Second)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.reports {
		if r.Failed {
			t.Errorf("a compaction's failed turn is reported as a failed turn: %+v", r)
		}
	}
}

// S6: the first turn tells the session how to work with its task: its
// progress, its state, children, and that it must finish or escalate it.
func TestS6_TheFirstTurnSaysHowToFinish(t *testing.T) {
	s, _, h := newSupervisor(t, runner.Start)
	wait(t, run(t, s), 5*time.Second)
	p := h.all()[0].Prompt
	for _, want := range []string{"dispatcher task progress t1", "dispatcher task state t1 waiting", "dispatcher task create",
		"dispatcher task settle", "dispatcher task finish t1 done", "dispatcher task state t1 escalated", "must end your task"} {
		if !strings.Contains(p, want) {
			t.Errorf("the first prompt does not say %q", want)
		}
	}
}

// What a registered command's exit tells the session of its output is its
// last 20 lines at most, and of its command line 200 characters.
func TestACommandsExitTellsLittle(t *testing.T) {
	s, _, h := newSupervisor(t, runner.Start)
	long := "for i in $(seq 1 50); do echo line$i; done; : " + strings.Repeat("x", 300)
	h.during = func(tn Turn) {
		if len(h.all()) == 1 {
			if _, err := Ask(s.Socket, Request{Op: "run", Argv: []string{long}, Timeout: "1m", Cwd: s.Dir, Env: os.Environ()}); err != nil {
				t.Error(err)
			}
		}
	}
	wait(t, run(t, s), 10*time.Second)
	turns := h.all()
	if len(turns) != 2 {
		t.Fatalf("turns = %+v", turns)
	}
	p := turns[1].Prompt
	if strings.Contains(p, "line30\n") || !strings.Contains(p, "line31\n") || !strings.Contains(p, "line50") || strings.Count(p, "\nline") > 20 {
		t.Errorf("the exit told more than its last 20 lines: %q", p)
	}
	if strings.Contains(p, strings.Repeat("x", 250)) {
		t.Errorf("the exit told the whole command line")
	}
}

// N2: a turn cut by the pod's end (SIGTERM: a drain, the Job's deadline,
// the pod deleted) while the session goes on is reported failed, for the
// dispatcher to take it up again, whatever the killed harness said; one
// ended because the session ended, or a compaction's, is not.
func TestN2_ATurnCutByThePodsEndIsReportedFailed(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s, d, h := newSupervisor(t, runner.Start)
		d.reply.Answer = []string{"m0"}
		ctx, cancel := context.WithCancel(context.Background())
		h.fail = fail
		h.during = func(Turn) { cancel() }
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the pod did not end")
		}
		s.pending.Wait()
		idle := d.firstOf(runner.KindIdle)
		if idle == nil || !idle.Failed || !strings.Contains(idle.Reason, "ended during the turn") {
			t.Fatalf("harness failed %v: the idle report after a turn cut by the pod's end: %+v", fail, idle)
		}
		if last := d.lastReport(); last.Kind != runner.KindHot {
			t.Errorf("the last report: %+v", last)
		}
		// The message the turn was given is answered failed: the turn
		// did not finish, and is taken up again.
		d.mu.Lock()
		if len(d.failed) != 1 || d.failed[0] != "m0" || len(d.answers) != 1 || !strings.Contains(d.answers[0], "pod was ended during the turn") {
			t.Errorf("harness failed %v: answers %v, failed %v", fail, d.answers, d.failed)
		}
		d.mu.Unlock()
	}

	// Ended because the dispatcher said the session ended: not failed.
	s, d, h := newSupervisor(t, runner.Start)
	h.fail = true
	h.during = func(Turn) { s.sessionEnded("handed its task over") }
	wait(t, run(t, s), 5*time.Second)
	if idle := d.firstOf(runner.KindIdle); idle == nil || idle.Failed {
		t.Errorf("a turn ended with its session is reported failed: %+v", idle)
	}

	// A compaction's turn cut by the pod's end: not failed.
	s, d, h = newSupervisor(t, runner.Compact)
	ctx, cancel := context.WithCancel(context.Background())
	h.during = func(Turn) { cancel() }
	_ = s.Run(ctx)
	s.pending.Wait()
	if idle := d.firstOf(runner.KindIdle); idle == nil || idle.Failed {
		t.Errorf("a compaction cut by the pod's end is reported failed: %+v", idle)
	}
}

// R6 (review M6): a report whose reply says the session has ended (its own
// task finished in the turn that runs) does not end that turn: its answer
// is the turn's own, not failed, and the pod ends after it.
func TestR6_ATurnGoesOnPastItsSessionsOwnFinish(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	d.reply.Answer = []string{"m0"}
	var cut atomic.Bool
	h.withCtx = func(ctx context.Context, _ Turn) {
		d.setReply(func(r *runner.PodReply) { r.Ended = "its task is done" })
		s.report(ctx, runner.Report{Kind: runner.KindRefused, What: []string{"a command"}})
		select {
		case <-ctx.Done():
			cut.Store(true)
		case <-time.After(500 * time.Millisecond):
		}
	}
	wait(t, run(t, s), 5*time.Second)
	if cut.Load() {
		t.Fatal("the turn was ended by a report's reply after its session's own finish")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.answers) != 1 || !strings.Contains(d.answers[0], "done (turn 1)") || len(d.failed) != 0 {
		t.Fatalf("answers %v, failed %v", d.answers, d.failed)
	}
	if last := d.reports[len(d.reports)-1]; last.Kind != runner.KindHot || !strings.Contains(last.Reason, "has ended") {
		t.Fatalf("the pod did not end after the turn: %+v", last)
	}
}

// R6 (review M5): a pod that ends of itself waits for its queued reports
// past the time its client tries them again, not a minute and a half.
func TestR6_APodWaitsForItsReports(t *testing.T) {
	if got := (&Supervisor{}).settleWithin(); got <= ReportRetry || ReportRetry < 10*time.Minute {
		t.Fatalf("a pod waits %s for reports its client tries for %s", got, ReportRetry)
	}
}

// R6 (review S4): a pod whose session the dispatcher said has ended waits
// for its reports as a pod ending of itself does, not the few seconds
// left to a pod being ended from outside.
func TestR6_APodWhoseSessionEndedWaitsForItsReports(t *testing.T) {
	defer func(w time.Duration) { cutWithin = w }(cutWithin)
	cutWithin = 50 * time.Millisecond
	s, d, h := newSupervisor(t, runner.Start)
	s.Grace, s.SettleWithin = time.Hour, 10*time.Second
	h.during = func(Turn) { d.setReply(func(r *runner.PodReply) { r.Ended = "its task is done" }) }
	d.slow = 300 * time.Millisecond
	wait(t, run(t, s), 10*time.Second)
	if got := strings.Join(d.kinds(), ","); got != "pod,turn,idle,hot" {
		t.Errorf("reports sent before the pod ended: %s", got)
	}
}

// TestR2TheFirstTurnSaysAnItemsGiver (ADR 0117): the task of a queue item
// an agent added is the owner's by its creator, and its first turn says it
// was given by that agent on the owner's behalf, not by the owner.
func TestR2TheFirstTurnSaysAnItemsGiver(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	d.reply.Task.AddedBy, d.reply.Task.AddedSession = "agent/desk", "sess-q"
	wait(t, run(t, s), 5*time.Second)
	p := h.all()[0].Prompt
	if !strings.Contains(p, "Given by: agent/desk on behalf of owner (an item it added to the owner's queue, from session sess-q)") || strings.Contains(p, "Given by: owner") {
		t.Errorf("the first turn of an item an agent added:\n%s", p)
	}
}

// TestAskTheMakerTheFirstTurnSaysWhomToAsk (ADR 0138): a
// task another session made says in its first turn to ask that session
// (a top-level task's maker, a child's parent task's session), and that
// a message to the owner goes there; the owner's task says nothing of it.
func TestAskTheMakerTheFirstTurnSaysWhomToAsk(t *testing.T) {
	for _, c := range []struct {
		creator, session, parent, want string
	}{
		{"agent/desk", "486d247a-0000", "", "\nQuestions: ask session/486d247a-0000 (agent/desk), which made this task"},
		{"agent/director", "689bc97c", "t1209-2124", "\nQuestions: ask the session of your parent task t1209-2124, which made this task"},
		{"owner", "", "", ""},
		{"agent/platform", "", "", ""},
	} {
		s, d, h := newSupervisor(t, runner.Start)
		d.reply.Task.Creator, d.reply.Task.CreatorSession, d.reply.Task.Parent = c.creator, c.session, c.parent
		wait(t, run(t, s), 5*time.Second)
		p := h.all()[0].Prompt
		if c.want == "" {
			if strings.Contains(p, "Questions:") {
				t.Errorf("%s: says whom to ask:\n%s", c.creator, p)
			}
			continue
		}
		if !strings.Contains(p, c.want) || !strings.Contains(p, "a message to the owner from here goes to it") {
			t.Errorf("want %q in:\n%s", c.want, p)
		}
	}
}

// TestR9TheFirstTurnSaysWhoseWordsItsTaskTracesTo (ADR 0127):
// beside who gave it, the first turn says whose words its task traces to,
// as the dispatcher recorded it, its root token first: the owner's typed
// turn, or a peer's message; a task with none recorded says unknown.
func TestR9TheFirstTurnSaysWhoseWordsItsTaskTracesTo(t *testing.T) {
	at := time.Date(2026, 1, 2, 22, 31, 0, 0, time.UTC)
	for _, c := range []struct {
		r    *message.Request
		want string
	}{
		{&message.Request{Root: message.RootOwner, Cause: message.CauseTyped, In: "director/main", At: at}, "\nRequest from: owner (typed in director/main, 2026-01-02 22:31 UTC)\n"},
		{&message.Request{Root: "message:agent/assistant", Cause: message.CauseMessage, From: "session/0123456789", In: "director/main", At: at},
			"\nRequest from: message:agent/assistant (a message from agent/assistant, sent by session/01234567 to director/main, 2026-01-02 22:31 UTC)\n"},
		{nil, "\nRequest from: unknown (its task was made before requests were recorded)\n"},
	} {
		s, d, h := newSupervisor(t, runner.Start)
		d.reply.Task.Creator, d.reply.Task.OnBehalf, d.reply.Task.Request = "agent/director", "owner", c.r
		wait(t, run(t, s), 5*time.Second)
		p := h.all()[0].Prompt
		if !strings.Contains(p, "Given by: agent/director on behalf of owner\n") {
			t.Errorf("who gave it:\n%s", p)
		}
		if !strings.Contains(p, c.want) {
			t.Errorf("want %q in:\n%s", c.want, p)
		}
	}
}
