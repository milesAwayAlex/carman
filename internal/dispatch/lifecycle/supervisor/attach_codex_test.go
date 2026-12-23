package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	wm      sync.Mutex
	woken   []string // line, then what a person was told
	code    int
	queued  []string // conversation, then line
	noQueue error
}

func (h *codexTerm) Queue(_ context.Context, conversation, line string) error {
	h.wm.Lock()
	defer h.wm.Unlock()
	h.queued = append(h.queued, conversation+" | "+line)
	return h.noQueue
}

func (h *codexTerm) queues() []string {
	h.wm.Lock()
	defer h.wm.Unlock()
	return append([]string(nil), h.queued...)
}

func (h *codexTerm) set4(code int, noQueue error) {
	h.wm.Lock()
	defer h.wm.Unlock()
	h.code, h.noQueue = code, noQueue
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
	waiting []string // the messages that wait, each from agent/ID
	cuts    []string
	idles   []string // the model and whether resumed, of each PresentIdle
	since   time.Time
	noIdle  int // so many of them fail first
}

func (d *codexD) PresentIdle(_ context.Context, model string, resumed bool, since time.Time) error {
	d.cm.Lock()
	defer d.cm.Unlock()
	if d.noIdle > 0 {
		d.noIdle--
		return errors.New("no dispatcher")
	}
	d.idles = append(d.idles, fmt.Sprintf("%s %v", model, resumed))
	d.since = since
	return nil
}

func (d *codexD) idled() []string {
	d.cm.Lock()
	defer d.cm.Unlock()
	return append([]string(nil), d.idles...)
}

func (d *codexD) Unheard(context.Context) (message.Unheard, error) {
	d.cm.Lock()
	defer d.cm.Unlock()
	u := message.Unheard{Messages: append([]string(nil), d.waiting...)}
	for _, m := range d.waiting {
		u.From = append(u.From, "lead/"+m)
	}
	return u, nil
}

func (d *codexD) wait(ids ...string) {
	d.cm.Lock()
	defer d.cm.Unlock()
	d.waiting = ids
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

// quickQueue has the supervisor look, and give up on a queued line, in no
// time.
func quickQueue(t *testing.T, queued time.Duration) {
	t.Helper()
	look, q := codexLook, codexQueued
	codexLook, codexQueued = 10*time.Millisecond, queued
	t.Cleanup(func() { codexLook, codexQueued = look, q })
}

const abortedLine = `{"timestamp":"2026-12-15T08:00:05.000Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t-x","reason":"interrupted"}}`

// M8, R2 (slice C3; ADR 0181): no hook of Codex's waits for a message, so
// an idle Codex at the terminal that messages wait for is given a turn by a
// line queued in it, once, a person at its window or not, whose they are in
// it; nothing is typed and nobody is told anything while Codex may still
// start it. Nothing is queued while a turn runs, or with nothing waiting;
// once the messages are taken, another is queued for afresh.
func TestM8AMessageStartsATurnOfCodexAtTheTerminal(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, time.Minute)
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	h.set4(4, nil) // a person is at its window
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	time.Sleep(100 * time.Millisecond)
	if q := h.queues(); len(q) != 0 {
		t.Fatalf("queued with nothing waiting: %v", q)
	}
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	d.wait("m1")
	time.Sleep(100 * time.Millisecond)
	if q := h.queues(); len(q) != 0 {
		t.Fatalf("queued in a turn: %v", q)
	}
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	until(t, "queued", 3*time.Second, func() bool { return len(h.queues()) > 0 })
	time.Sleep(200 * time.Millisecond)
	if q := h.queues(); len(q) != 1 || q[0] != conv+" | "+message.WakeLine([]string{"lead/m1"}) {
		t.Fatalf("queued %q", q)
	}
	// Its turn takes the message; the next is queued for at once.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	d.wait()
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	time.Sleep(100 * time.Millisecond)
	d.wait("m2")
	until(t, "queued again", 3*time.Second, func() bool { return len(h.queues()) == 2 })
	if w := h.wakes(); len(w) != 0 {
		t.Fatalf("typed, or a person told, for a line that was queued: %v", w)
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8, R2 (ADR 0181 and 0182 together): a session at a person's terminal
// whose turn ended over a subagent still at work (the gate's second Stop
// left it) is idle: idle is of the session's own conversation. A message
// then starts a turn at once, by a line queued in the session's
// conversation and not the subagent's, and waits for no subagent; nothing
// is typed and nobody told. That turn's end is held once for the subagent
// as any turn's, and the one after the subagent ended is not. The files
// are of a real Codex (multi_agent v2), the subagent's cut while it works.
func TestM8AMessageStartsATurnWhileASubagentWorks(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, time.Minute)
	listProcs = func() map[int]Proc { return nil }
	t.Cleanup(func() { listProcs = Procs })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	s.cmds = newCommands(t.TempDir(), nil)
	const root, sub = "01a2a152-5abb-7373-a157-4fae9b568fbb", "01a2a152-74b5-7183-909b-8c591ee54ad3"
	const day = "codex-gate-v2/slow2/sessions/2026/12/23/rollout-2026-12-23T05-14-"
	d.reply.HarnessConversation = root
	transcript := putRollout(t, s, day+"18-"+root+".jsonl", root)
	works := putRollout(t, s, day+"25-"+sub+".jsonl", sub)
	whole, err := os.ReadFile(works)
	if err != nil {
		t.Fatal(err)
	}
	before, _, cut := strings.Cut(string(whole), `"type":"turn_aborted"`)
	if !cut {
		t.Fatal("the recorded subagent's end is not where it was")
	}
	if err := os.WriteFile(works, []byte(before[:strings.LastIndex(before, "\n")+1]), 0o640); err != nil {
		t.Fatal(err)
	}
	h.set4(4, nil) // a person is at its window
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	// The process at work is the one that was recorded.
	s.gate.mu.Lock()
	s.gate.since = time.Date(2026, 12, 23, 5, 14, 0, 0, time.UTC)
	s.gate.mu.Unlock()
	turn := func(state string) {
		t.Helper()
		if r, err := Ask(s.Socket, Request{Op: "turn", Session: sid, State: state, Conversation: root}); err != nil || r.Error != "" {
			t.Fatalf("%s: %v %s", state, err, r.Error)
		}
	}
	stop := func() Response { return s.Handle(Request{Op: "gate", Session: sid, Transcript: transcript}) }
	heldOnce := func(what string) {
		t.Helper()
		if first := stop(); !first.Block || !strings.Contains(first.Reason, "a subagent still working: /root/probe") {
			t.Fatalf("%s: the first Stop = %+v", what, first)
		}
		if second := stop(); second.Block || !strings.Contains(second.Reason, "Left at work in this session") {
			t.Fatalf("%s: the second Stop = %+v", what, second)
		}
	}
	turn(message.Busy)
	heldOnce("the turn that made it")
	turn(message.Idle)
	d.wait("m1")
	until(t, "queued while the subagent works", 3*time.Second, func() bool { return len(h.queues()) > 0 })
	turn(message.Busy)
	d.wait()
	heldOnce("the message's turn")
	turn(message.Idle)
	if q := h.queues(); len(q) != 1 || q[0] != root+" | "+message.WakeLine([]string{"lead/m1"}) {
		t.Fatalf("queued %q", q)
	}
	if w := h.wakes(); len(w) != 0 {
		t.Fatalf("typed, or a person told: %v", w)
	}
	// The subagent ends; the next message's turn ends at its first Stop.
	appendLine(t, works, `{"timestamp":"2026-12-23T05:14:40.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"01a2a152-74b8-7990-8cf7-a40cd4227ee0"}}`)
	time.Sleep(50 * time.Millisecond) // a look with nothing waiting
	d.wait("m2")
	until(t, "queued once it ended", 3*time.Second, func() bool { return len(h.queues()) == 2 })
	turn(message.Busy)
	d.wait()
	if r := stop(); r.Block || r.Reason != "" {
		t.Fatalf("held for a subagent that ended: %+v", r)
	}
	turn(message.Idle)
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8, R2 (ADR 0181): where Codex starts no turn of its queue, it is as
// before: a line is typed where nobody is at the window, and a person there
// is told once for each message, whose it is and that their next line
// brings it. So after a turn they interrupted (nothing is queued then),
// where the queue fails, where the line queued is not started in time, and
// where the session's conversation is not known yet.
func TestM8WhereCodexStartsNoTurnAPersonIsToldOnce(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, 80*time.Millisecond)
	for _, c := range []struct {
		what    string
		prepare func(p string, d *codexD, h *codexTerm)
		queued  int
	}{
		{"interrupted", func(p string, _ *codexD, _ *codexTerm) { appendLine(t, p, abortedLine) }, 0},
		{"the queue fails", func(_ string, _ *codexD, h *codexTerm) { h.set4(4, errors.New("no such command")) }, 1},
		{"not started", func(string, *codexD, *codexTerm) {}, 1},
		{"no conversation", func(_ string, d *codexD, _ *codexTerm) { d.reply.HarnessConversation = "" }, 0},
	} {
		s, d, h := codexTermSupervisor(t, runner.Attach)
		if c.what != "no conversation" {
			d.reply.HarnessConversation = conv
		}
		p := putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
		if c.what == "no conversation" {
			os.Remove(p)
		}
		h.set4(4, nil)
		c.prepare(p, d, h)
		d.wait("m1")
		done := run(t, s)
		askUntilOpen(t, s)
		h.set(1, true)
		until(t, c.what+": told", 3*time.Second, func() bool { return len(h.wakes()) >= 4 })
		d.wait("m1", "m2")
		until(t, c.what+": told of the second", 3*time.Second, func() bool {
			return slices.ContainsFunc(h.wakes(), func(w string) bool { return strings.Contains(w, " | A message from lead/m2 waits") })
		})
		time.Sleep(100 * time.Millisecond)
		var told []string
		for _, w := range h.wakes() {
			if _, tell, _ := strings.Cut(w, " | "); tell != "" {
				told = append(told, tell)
			}
		}
		if len(told) != 2 || told[0] != "A message from lead/m1 waits for this session. It comes with the next line you send." {
			t.Errorf("%s: a person is told %q", c.what, told)
		}
		if q := h.queues(); len(q) != c.queued {
			t.Errorf("%s: queued %d times: %v", c.what, len(q), q)
		}
		s.sessionEnded("test")
		wait(t, done, 5*time.Second)
	}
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

// M8 (ADR 0181, review): a turn begun with a line that did not take the
// message (its hook out of time) is not begun again at every look: once a
// codexTell, and less often each time.
func TestM8ATurnThatTakesNothingIsNotBegunAtEveryLook(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, time.Minute)
	tell := codexTell
	codexTell = 300 * time.Millisecond
	t.Cleanup(func() { codexTell = tell })
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	d.wait("m1")
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	begun, end := 0, time.Now().Add(time.Second)
	for time.Now().Before(end) {
		if n := len(h.queues()); n > begun {
			begun = n
			Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
			Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
		}
		time.Sleep(5 * time.Millisecond)
	}
	if begun < 2 || begun > 3 {
		t.Fatalf("%d turns begun in a second, of a message none took", begun)
	}
	// Another message is not held for it, which still waits.
	d.wait("m1", "m2")
	until(t, "queued for the next", 200*time.Millisecond, func() bool { return len(h.queues()) > begun })
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8, R2 (ADR 0181): the dispatcher lists what waits for a session it has
// as idle at a terminal, and Codex calls no hook when it is opened (its
// first comes with the first turn) nor for a turn a person interrupts: the
// supervisor says it in both, again until it was heard, and once.
func TestM8AnIdleCodexAtTheTerminalIsTold(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, time.Minute)
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	p := putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	d.noIdle = 2
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	until(t, "told at its opening", 3*time.Second, func() bool { return len(d.idled()) == 1 })
	time.Sleep(100 * time.Millisecond)
	if got := d.idled(); len(got) != 1 || got[0] != "gpt-5.6-luna true" {
		t.Fatalf("told %q", got)
	}
	// A turn with its Stop: its hooks say both.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle, Conversation: conv})
	time.Sleep(100 * time.Millisecond)
	if got := d.idled(); len(got) != 1 {
		t.Fatalf("told after a turn its hooks ended: %q", got)
	}
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	appendLine(t, p, abortedLine)
	until(t, "told after the interrupted turn", 3*time.Second, func() bool { return len(d.idled()) == 2 })
	d.cm.Lock()
	since := d.since
	d.cm.Unlock()
	if want := time.Date(2026, 12, 15, 8, 0, 5, 0, time.UTC); !since.Equal(want) {
		t.Fatalf("told as of %s, not of the turn's end", since)
	}
	// A command that outlived the turn ends, and its hook says busy; no
	// turn begins: idle again after codexStale, as of when it was seen.
	stale := codexStale
	codexStale = 200 * time.Millisecond
	t.Cleanup(func() { codexStale = stale })
	at := time.Now()
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: conv})
	time.Sleep(80 * time.Millisecond)
	if !s.isBusy() {
		t.Fatal("idle at once: a turn's record may not be written yet")
	}
	until(t, "told after a busy with no turn", 3*time.Second, func() bool { return !s.isBusy() && len(d.idled()) == 3 })
	d.cm.Lock()
	since = d.since
	d.cm.Unlock()
	if since.Before(at) {
		t.Fatalf("told as of %s, before the word it corrects", since)
	}
	// A turn stopped before its hook had told the supervisor it began.
	appendLine(t, p, strings.ReplaceAll(abortedLine, "t-x", "t-y"))
	until(t, "told after a turn no hook told of", 3*time.Second, func() bool { return len(d.idled()) == 4 })
	// Not while another conversation of the window is in a turn, which a
	// refused line's end here would end on record.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy, Conversation: cutConv})
	appendLine(t, p, strings.ReplaceAll(abortedLine, "t-x", "t-z"))
	time.Sleep(100 * time.Millisecond)
	if got := d.idled(); len(got) != 4 {
		t.Fatalf("told idle while another conversation of the window is in a turn: %q", got)
	}
	s.sessionEnded("test")
	wait(t, done, 5*time.Second)
}

// M8 (slice C3, review): a line typed for a message that waits, whose turn
// did not take it, is not typed again at every look: once a codexTell.
func TestM8ALineIsTypedForAWaitingMessageOnceAWhile(t *testing.T) {
	quickAttach(t, time.Second, 5*time.Second)
	quickQueue(t, 50*time.Millisecond)
	s, d, h := codexTermSupervisor(t, runner.Attach)
	d.reply.HarnessConversation = conv
	putRollout(t, s, "codex-session-rollout-two-turns.jsonl", conv)
	d.wait("m1")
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
