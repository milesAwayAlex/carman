package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// The cut turn's conversation (internal/harness/testdata/codex-cut-turn.jsonl,
// recorded from Codex 0.177.4's TUI).
const cutConv = "01a278a3-2c17-7832-895c-d397e7d7de26"

// putRollout lays a recorded conversation under the session's CODEX_HOME
// (the volume's codex), as Codex names its file.
func putRollout(t *testing.T, s *Supervisor, file, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Dir, "codex", "sessions", "2026", "12", "15", "rollout-2026-12-15T07-38-09-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

// codexTerm is a Codex at a person's terminal: it types a line where
// nobody is at its window (Waker), and the dispatcher's look says what
// waits (Unheard) and takes a cut (CutTeller).
type codexTerm struct {
	*termHarness
	wm    sync.Mutex
	woken []string // line, then what a person was told
	code  int
}

func (h *codexTerm) Wake(line, tell string) (int, string) {
	h.wm.Lock()
	defer h.wm.Unlock()
	h.woken = append(h.woken, line+" | "+tell)
	return h.code, "said"
}

func (h *codexTerm) wakes() []string {
	h.wm.Lock()
	defer h.wm.Unlock()
	return append([]string(nil), h.woken...)
}

type codexD struct {
	*fakeD
	cm      sync.Mutex
	waiting bool
	cuts    []string
}

func (d *codexD) Unheard(context.Context) (bool, error) {
	d.cm.Lock()
	defer d.cm.Unlock()
	return d.waiting, nil
}

func (d *codexD) PresentCut(_ context.Context, words string) error {
	d.cm.Lock()
	defer d.cm.Unlock()
	d.cuts = append(d.cuts, words)
	return nil
}

func (d *codexD) said() []string {
	d.cm.Lock()
	defer d.cm.Unlock()
	return append([]string(nil), d.cuts...)
}

func codexTermSupervisor(t *testing.T, lifecycle string) (*Supervisor, *codexD, *codexTerm) {
	s, d, h := newCodexSupervisor(t, lifecycle)
	th := &codexTerm{termHarness: &termHarness{fakeHarness: &fakeHarness{}}}
	_ = h
	s.Harness = th
	cd := &codexD{fakeD: d}
	s.D = cd
	t.Setenv("CODEX_HOME", "")
	return s, cd, th
}

// M8, R6 (ADR 0148, slice C3): a person goes into a session on Codex. It
// is no longer refused: Codex's TUI is opened at his terminal on the
// conversation on record, in the session's mode (bypass), on its model;
// a turn there (the hook's busy, then idle) holds his leaving off as on
// the first harness; once he has gone, it is closed and the session is
// headless again.
func TestM8R6APersonGoesIntoASessionOnCodex(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 5*time.Second)
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	done := run(t, s)
	askUntilOpen(t, s)
	h.tm.Lock()
	opened := h.opened[0]
	h.tm.Unlock()
	h.set(1, true) // he is there
	time.Sleep(60 * time.Millisecond)
	if opened.Harness != harness.Codex || opened.Conversation != conv || opened.Mode != harness.Bypass || opened.Model != "gpt-5.6-luna" || !opened.Resume {
		t.Fatalf("opened as %+v", opened)
	}
	if r, _ := Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv}); r.Error != "" {
		t.Fatal(r.Error)
	}
	h.set(0, true) // he has gone; its turn runs
	time.Sleep(300 * time.Millisecond)
	if _, closed := h.state(); closed != 0 {
		t.Fatal("closed while its turn runs")
	}
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	until(t, "closed once its turn ended and he had gone", 3*time.Second, func() bool { _, c := h.state(); return c == 1 })
	until(t, "left", 3*time.Second, func() bool { return len(d.reportsOf(runner.KindLeft)) == 1 })
	if len(d.reportsOf(runner.KindConversation)) != 0 {
		t.Fatal("the conversation on record was reported again")
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8 (slice C3): a conversation begun at his terminal (an attended
// conversation's first line, or a session whose conversation was not
// kept): Codex chooses its id at that line, and its hook says it with the
// turn; the supervisor keeps it, once its file is under the session's
// CODEX_HOME, marked on the volume and reported, as a headless turn's. A
// conversation whose file is not there is not kept. One the hooks did not
// say is found again as a pod's start finds it, once the harness is
// closed.
func TestM8ACodexConversationBegunAtTheTerminalIsKept(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 5*time.Second)
	s, d, h := codexTermSupervisor(t, runner.Attach)
	done := run(t, s)
	askUntilOpen(t, s)
	h.tm.Lock()
	opened := h.opened[0]
	h.tm.Unlock()
	if opened.Conversation != "" || opened.Resume {
		t.Fatalf("a new conversation opened as %+v", opened)
	}
	h.set(1, true)
	time.Sleep(60 * time.Millisecond)
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	if s.begun() {
		t.Fatal("kept a conversation with no file")
	}
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	// Kept by the hook's idle or by the supervisor's look while the turn
	// ran (its file there now), whichever comes first: reported once.
	until(t, "the conversation reported", 3*time.Second, func() bool { return len(d.reportsOf(runner.KindConversation)) > 0 })
	if rs := d.reportsOf(runner.KindConversation); len(rs) != 1 || rs[0].Conversation != conv {
		t.Fatalf("reported %+v", rs)
	}
	if m := harness.CodexMarks(filepath.Join(s.Dir, "codex"))[sid]; m != conv {
		t.Fatalf("marked %q", m)
	}
	// Another session's turn (a Codex run inside it) says nothing of its.
	Ask(s.Socket, Request{Op: "turn", Session: "other", State: message.Idle, Conversation: cutConv})
	h.set(0, true)
	until(t, "closed", 3*time.Second, func() bool { _, c := h.state(); return c == 1 })
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)

	// None said: found once the harness is closed.
	s, d, h = codexTermSupervisor(t, runner.Attach)
	done = run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	time.Sleep(60 * time.Millisecond)
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	h.set(0, true)
	until(t, "closed", 3*time.Second, func() bool { _, c := h.state(); return c == 1 })
	until(t, "found again", 3*time.Second, func() bool { return len(d.reportsOf(runner.KindConversation)) == 1 })
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8, R2 (slice C3; ADR 0080): Codex at a person's terminal calls no hook
// for a turn an error cut. The supervisor reads the conversation while a
// turn runs: a turn whose end carries the error makes the session idle
// (his leaving is no longer held off) and is told to the dispatcher once,
// with Codex's words. A cut already at the conversation's end when it was
// opened is not this terminal's, and is not told.
func TestM8ACutTurnAtTheTerminalIsTold(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 5*time.Second)
	codexLook = 10 * time.Millisecond
	t.Cleanup(func() { codexLook = 5 * time.Second })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = cutConv
	putRollout(t, s, "codex-cut-turn.jsonl", cutConv)
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: cutConv})
	time.Sleep(200 * time.Millisecond)
	if len(d.said()) != 0 || !s.isBusy() {
		t.Fatalf("the cut there at its opening was told: %v", d.said())
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)

	s, d, h = codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	p := putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	done = run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	time.Sleep(100 * time.Millisecond)
	if len(d.said()) != 0 {
		t.Fatalf("a turn that ended well was told cut: %v", d.said())
	}
	// The turn at the terminal is cut: its end carries the error.
	cut, _ := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-cut-turn.jsonl"))
	ls := strings.Split(strings.TrimSpace(string(cut)), "\n")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(ls[len(ls)-1] + "\n")
	f.Close()
	until(t, "the cut told", 3*time.Second, func() bool { return len(d.said()) == 1 })
	if w := d.said()[0]; !strings.Contains(w, "stream disconnected before completion") {
		t.Fatalf("told %q", w)
	}
	if s.isBusy() {
		t.Fatal("busy after its turn was cut")
	}
	time.Sleep(100 * time.Millisecond)
	if len(d.said()) != 1 {
		t.Fatalf("told twice: %v", d.said())
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8, R2 (slice C3; ADR 0075): no hook of Codex's waits for a message, so
// an idle Codex at the terminal that a message waits for (the dispatcher's
// look) is given a turn by a line typed into its window, where nobody is
// at it (agent-wake); a person at it is told there instead, at most once
// a minute. Nothing is typed while its turn runs, or with nothing waiting.
func TestM8AMessageWaitsForCodexAtTheTerminal(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	codexLook = 10 * time.Millisecond
	t.Cleanup(func() { codexLook = 5 * time.Second })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	time.Sleep(100 * time.Millisecond)
	if w := h.wakes(); len(w) != 0 {
		t.Fatalf("woken with nothing waiting: %v", w)
	}
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	d.cm.Lock()
	d.waiting = true
	d.cm.Unlock()
	time.Sleep(100 * time.Millisecond)
	if w := h.wakes(); len(w) != 0 {
		t.Fatalf("woken in a turn: %v", w)
	}
	h.wm.Lock()
	h.code = 4 // a person is at its window
	h.wm.Unlock()
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	until(t, "asked to wake", 3*time.Second, func() bool { return len(h.wakes()) >= 3 })
	w := h.wakes()
	if !strings.HasPrefix(w[0], codexWakeLine+" | "+codexWakeTell) || !strings.HasSuffix(w[1], " | ") {
		t.Fatalf("a person at it told more than once a minute: %v", w)
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8 (slice C3): the script that opens Codex's TUI for a person: the
// image's set-up, what its hooks' shell would read first taken out, the
// session named to the hook and its commands as an interactive one, Codex
// in UTC, its home on the volume; the conversation on record resumed, in
// bypass, its directory trusted. Refused in another mode, and where the
// conversation on record is not under CODEX_HOME.
func TestM8TheCodexTerminalsScript(t *testing.T) {
	dir := t.TempDir()
	e := &Exec{AgentEnv: "/usr/local/lib/agent-env", Dir: dir, Kind: harness.Codex}
	t.Setenv("CODEX_HOME", "")
	tn := Turn{Session: sid, Name: "t1", Cwd: "/session/work", Model: "gpt-5.6-luna", Effort: "low", Mode: harness.Bypass, Conversation: conv, Harness: harness.Codex}
	var b strings.Builder
	if err := e.codexTerminal(&b, tn); err == nil || !strings.Contains(err.Error(), "is not under its CODEX_HOME") {
		t.Fatalf("a conversation not there: %v", err)
	}
	p := filepath.Join(dir, "codex", "sessions", "2026", "12", "14", "rollout-2026-12-14T23-06-29-"+conv+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	src, _ := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-session-rollout-two-turns.jsonl"))
	os.WriteFile(p, src, 0o640)
	b.Reset()
	if err := e.codexTerminal(&b, tn); err != nil {
		t.Fatal(err)
	}
	script := b.String()
	for _, w := range []string{". '/usr/local/lib/agent-env'\n", "unset BASH_ENV\n", "unset LD_PRELOAD\n",
		"export DISPATCHER_SESSION_KIND='interactive'\n", "export DISPATCHER_HOOK_SESSION='" + sid + "'\n",
		"export DISPATCHER_SESSION='" + sid + "'\n", "export DISPATCHER_SESSION_NAME='t1'\n",
		"export CODEX_HOME='" + filepath.Join(dir, "codex") + "'\n", "export TZ='UTC'\n",
		"exec codex '--dangerously-bypass-approvals-and-sandbox' '-C' '/session/work' '-c' 'projects={\"/session/work\"={trust_level=\"trusted\"}}' '-m' 'gpt-5.6-luna' '-c' 'model_reasoning_effort=\"low\"' 'resume' '" + conv + "'\n"} {
		if !strings.Contains(script, w) {
			t.Fatalf("the script has no %q:\n%s", w, script)
		}
	}
	if strings.Index(script, "unset BASH_ENV") < strings.Index(script, "agent-env") {
		t.Fatal("taken out before the set-up, which may set it again")
	}
	tn.Mode = harness.AutoMode
	if err := e.codexTerminal(&b, tn); err == nil || !strings.Contains(err.Error(), "bypass only") {
		t.Fatalf("auto: %v", err)
	}
}

// appendLine adds a record to a conversation's file, as Codex writes one.
func appendLine(t *testing.T, p, line string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(line + "\n")
	f.Close()
}

// M8, R6 (slice C3, review): a turn the person interrupts (Esc) ends with
// turn_aborted and no Stop hook: the supervisor reads its end and the
// session is idle (his leaving no longer held off), nothing told as cut.
// A turn in another conversation of Codex's (a /new at the terminal) is
// not the session's: it neither holds the pod nor ends its turn. A first
// turn whose file came after the hook that named it is learned while it
// runs.
func TestM8AnInterruptedTurnAtTheTerminalEnds(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 5*time.Second)
	codexLook = 10 * time.Millisecond
	t.Cleanup(func() { codexLook = 5 * time.Second })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	p := putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	appendLine(t, p, `{"timestamp":"2026-12-15T08:00:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t-new"}}`)
	until(t, "learned while busy", 3*time.Second, func() bool { return s.begun() })
	time.Sleep(50 * time.Millisecond)
	if !s.isBusy() {
		t.Fatal("idle while its turn runs")
	}
	// Another conversation's idle is not the session's.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: cutConv})
	if !s.isBusy() {
		t.Fatal("another conversation's Stop ended the session's turn")
	}
	appendLine(t, p, `{"timestamp":"2026-12-15T08:00:05.000Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`)
	until(t, "idle after the interrupt", 3*time.Second, func() bool { return !s.isBusy() })
	if len(d.said()) != 0 {
		t.Fatalf("an interrupt told as a cut: %v", d.said())
	}
	// A new turn: the interrupt before it does not end it.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	time.Sleep(100 * time.Millisecond)
	if !s.isBusy() {
		t.Fatal("the end of the turn before ended the new one")
	}
	h.set(0, true)
	time.Sleep(300 * time.Millisecond)
	if _, closed := h.state(); closed != 0 {
		t.Fatal("closed while its turn runs")
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8 (slice C3, review): a line typed for a message that waits, whose turn
// did not take it, is not typed again at every look: once a codexTell.
func TestM8ALineIsTypedForAWaitingMessageOnceAWhile(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	codexLook = 10 * time.Millisecond
	t.Cleanup(func() { codexLook = 5 * time.Second })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	d.waiting = true
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	until(t, "typed", 3*time.Second, func() bool { return len(h.wakes()) == 1 })
	time.Sleep(200 * time.Millisecond)
	if w := h.wakes(); len(w) != 1 {
		t.Fatalf("typed at every look: %v", w)
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}
