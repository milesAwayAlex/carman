package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/supervisor"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// Standing sessions on Codex (ADR 0148, slice C2): which harness agent-open
// starts, the hook at a terminal, the watcher's knowledge of the process,
// the prompt and a cut turn, and the reopening at a pod's start.

const c2Tiers = `{"work":{"model":"claude-opus-5-5","effort":"high"},"scoped":{"model":"claude-sonnet-5-5","effort":"low"},` +
	`"work-codex":{"model":"gpt-6.3-astra","effort":"ultra","harness":"codex"}}`

const c2Conv = "01a278a3-2c17-7832-895c-d397e7d7de26"

// c2Homes lays a home with Codex's conversation c2Conv (the one recorded in
// the seam's tests) and a first harness's conversation c-1.
func c2Homes(t *testing.T) (home, codexHome string) {
	t.Helper()
	home = t.TempDir()
	codexHome = filepath.Join(home, ".codex")
	dir := filepath.Join(codexHome, "sessions", "2026", "12", "15")
	os.MkdirAll(dir, 0o700)
	b, err := os.ReadFile("../../internal/harness/testdata/codex-cut-turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "rollout-2026-12-15T07-38-09-"+c2Conv+".jsonl"), b, 0o600)
	projects := filepath.Join(home, ".claude", "projects", "-work-other")
	os.MkdirAll(projects, 0o700)
	os.WriteFile(filepath.Join(projects, "c-1.jsonl"), []byte(`{"type":"assistant","cwd":"/work/other","message":{"model":"claude-opus-5-5"}}`+"\n"), 0o600)
	t.Setenv("DISPATCHER_PROJECTS_DIR", filepath.Join(home, ".claude", "projects"))
	return home, codexHome
}

// M8: which harness a standing session starts on is the seam's
// (`dispatcher harness session`, which agent-open --run asks): a tier
// gives the harness, the model and the effort, the entry's own tier and a
// model named directly the entry's effort, as the first harness has always
// been started, and a model named directly the first harness; with a
// conversation's id, the harness whose home holds it, a plain model then
// run on Codex; on Codex with an id neither home has, refused; on Codex
// with no id, the conversation the pod keeps for the name where it was
// held in the start's directory; and Codex refused as decision 9 says for
// the pod.
func TestM8AStandingSessionsHarnessIsTheSeams(t *testing.T) {
	home, codexHome := c2Homes(t)
	base := map[string]string{"AGENT_TIERS": c2Tiers, "HOME": home, "CODEX_HOME": codexHome,
		"AGENT_EFFECTIVE_MODE": "bypassPermissions", "AGENT_INTERACTIVE": "1", "AGENT_EFFORT": "xhigh"}
	env := func(more ...string) func(string) string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(more); i += 2 {
			m[more[i]] = more[i+1]
		}
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name, word, id string
		env            []string
		want           sessionAt
		refused        string
	}{
		{"no word: the harness's own", "", "", nil, sessionAt{Kind: "claude", Effort: "xhigh"}, ""},
		{"a model named directly", "claude-haiku-5-5", "", nil, sessionAt{Kind: "claude", Model: "claude-haiku-5-5", Effort: "xhigh"}, ""},
		{"another tier of the first harness", "scoped", "", []string{"AGENT_TIER", "work"}, sessionAt{Kind: "claude", Model: "claude-sonnet-5-5", Effort: "low"}, ""},
		{"the entry's own tier", "work", "", []string{"AGENT_TIER", "work"}, sessionAt{Kind: "claude", Model: "claude-opus-5-5", Effort: "xhigh"}, ""},
		{"a Codex tier, from a pod in bypass", "work-codex", "", nil, sessionAt{Kind: "codex", Model: "gpt-6.3-astra", Effort: "ultra"}, ""},
		{"a Codex tier, in auto not released", "work-codex", "", []string{"AGENT_EFFECTIVE_MODE", "auto"}, sessionAt{}, "auto mode needs Codex's sandbox"},
		{"a Codex tier, in auto released", "work-codex", "", []string{"AGENT_EFFECTIVE_MODE", "auto", "AGENT_MODE_RELEASED", "work-codex"},
			sessionAt{Kind: "codex", Model: "gpt-6.3-astra", Effort: "ultra"}, ""},
		{"a Codex tier, under a deny rule: held by the managed hook (B5)", "work-codex", "", []string{"AGENT_DENIED_TOOLS", "WebFetch"}, sessionAt{Kind: "codex", Model: "gpt-6.3-astra", Effort: "ultra"}, ""},
		{"a Codex tier, from a pod that says no mode", "work-codex", "", []string{"AGENT_EFFECTIVE_MODE", ""}, sessionAt{}, "does not say its entry's effective mode"},
		{"Codex's conversation, on the model it last started on, the entry's tier Codex's", "gpt-6.3-astra", c2Conv, []string{"AGENT_TIER", "work-codex", "AGENT_EFFORT", "ultra"},
			sessionAt{Kind: "codex", Model: "gpt-6.3-astra", Effort: "ultra", ID: c2Conv}, ""},
		{"Codex's conversation, the entry's tier the first harness's", "gpt-6.3-astra", c2Conv, []string{"AGENT_TIER", "work"},
			sessionAt{Kind: "codex", Model: "gpt-6.3-astra", ID: c2Conv}, ""},
		{"Codex's conversation, in auto not released", "gpt-6.3-astra", c2Conv, []string{"AGENT_TIER", "work", "AGENT_EFFECTIVE_MODE", "auto"}, sessionAt{}, "auto mode"},
		{"the first harness's conversation, a Codex tier asked", "work-codex", "c-1", nil, sessionAt{Kind: "claude", Effort: "xhigh", ID: "c-1"}, ""},
		{"a conversation in neither home", "claude-opus-5-5", "c-none", nil, sessionAt{Kind: "claude", Model: "claude-opus-5-5", Effort: "xhigh", ID: "c-none"}, ""},
		{"a conversation in neither home, on Codex", "work-codex", "c-none", nil, sessionAt{}, "no conversation c-none in this home"},
		{"tiers that do not read", "work", "", []string{"AGENT_TIERS", "{"}, sessionAt{}, "no session starts while the tiers cannot be read"},
	}
	for _, c := range cases {
		got, err := sessionStart(c.word, "notes", c.id, "/work/project", env(c.env...))
		if c.refused != "" {
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: not refused with %q: %+v %v", c.name, c.refused, got, err)
			}
			continue
		}
		got.File = ""
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, err, c.want)
		}
	}
	// On Codex with no id: the conversation the pod keeps for the name.
	os.MkdirAll(filepath.Join(home, ".config", "agent", "codex-sessions"), 0o700)
	os.WriteFile(filepath.Join(home, ".config", "agent", "codex-sessions", "notes"), []byte(c2Conv+"\n"), 0o600)
	got, err := sessionStart("work-codex", "notes", "", "/work/project", env())
	if err != nil || got.ID != c2Conv || !strings.HasSuffix(got.File, "-"+c2Conv+".jsonl") {
		t.Errorf("the named session's conversation: %+v %v", got, err)
	}
	if got, _ := sessionStart("work-codex", "other", "", "/work/project", env()); got.ID != "" || got.File != "" {
		t.Errorf("another name's: %+v", got)
	}
	// The name opened in another directory: a new conversation, not the
	// one it had there (held in /work/project).
	if got, err := sessionStart("work-codex", "notes", "", "/work/elsewhere", env()); err != nil || got.ID != "" || got.File != "" {
		t.Errorf("the name's conversation of another directory: %+v %v", got, err)
	}
	// An id given that no home has is refused, not the name's in its place.
	if got, err := sessionStart("work-codex", "notes", "01a278a3-0000-0000-0000-000000000000", "/work/project", env()); err == nil {
		t.Errorf("an id no home has, on Codex: %+v", got)
	}
	// What shell reads: one value a line; refused, exit 2 and the reason.
	var out, errs bytes.Buffer
	if err := harnessCmd([]string{"session", "work-codex", "--name", "notes", "--dir", "/work/project"}, env(), nil, &out, &errs); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(out.String(), "\n"); len(lines) != 6 || lines[0] != "codex" || lines[1] != "gpt-6.3-astra" || lines[2] != "ultra" || lines[3] != c2Conv || !strings.HasSuffix(lines[4], ".jsonl") {
		t.Errorf("printed %q", out.String())
	}
	out.Reset()
	harnessCmd([]string{"session", "", "--name", "notes"}, env(), nil, &out, &errs)
	if out.String() != "claude\n\nxhigh\n\n\n" {
		t.Errorf("no word printed %q", out.String())
	}
	err = harnessCmd([]string{"session", "work-codex"}, env("AGENT_EFFECTIVE_MODE", "auto"), nil, &out, &errs)
	var x *exitError
	if !errors.As(err, &x) || x.code != 2 {
		t.Errorf("refused with %v", err)
	}
	out.Reset()
	err = harnessCmd([]string{"session", "work-codex", "--name", "notes", "--id", "c-none", "--dir", "/work/project"}, env(), nil, &out, &errs)
	if !errors.As(err, &x) || x.code != 2 || !strings.Contains(err.Error(), "no conversation c-none") || out.Len() != 0 {
		t.Errorf("an id no home has, on Codex: %q %v", out.String(), err)
	}
}

// M8: what an empty prompt looks like is asked of the seam, by the
// harness's process (agent-wake gives the process recorded and the line
// its cursor is on, with its escapes); of either harness's where the
// process is no harness's.
func TestM8TheSeamSaysWhatAnEmptyPromptIs(t *testing.T) {
	procRoot = filepath.Join(t.TempDir(), "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	fakeProc(t, procRoot, 300, 1, "1", "codex --dangerously-bypass-approvals-and-sandbox -m gpt-6.3-astra resume 01a2")
	fakeProc(t, procRoot, 301, 1, "1", "/usr/local/bin/claude --name notes")
	fakeProc(t, procRoot, 302, 1, "1", "sleep 300")
	codexEmpty := "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n"
	for _, c := range []struct {
		pid, line string
		empty     bool
	}{
		{"300", codexEmpty, true},
		{"300", "\x1b[1m›\x1b[0m half typed\n", false},
		{"300", "❯\n", false},
		{"301", "❯\n", true},
		{"301", codexEmpty, false},
		{"302", "❯\n", true},
		{"302", codexEmpty, true},
		{"302", "$ \n", false},
	} {
		err := harnessCmd([]string{"empty-prompt", c.pid}, os.Getenv, strings.NewReader(c.line), &bytes.Buffer{}, &bytes.Buffer{})
		var x *exitError
		if c.empty && err != nil || !c.empty && (!errors.As(err, &x) || x.code != 1) {
			t.Errorf("%s %q: %v", c.pid, c.line, err)
		}
	}
}

// M8: either harness's conversation is read through the seam (`dispatcher
// harness conversation ID`), for the checks: its harness, its file, its
// directory, the model of its last turn, its name; Codex's compressed, said.
func TestM8TheSeamReadsAConversation(t *testing.T) {
	home, codexHome := c2Homes(t)
	os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), []byte(`{"id":"`+c2Conv+`","thread_name":"Cut this turn.","updated_at":"2026-12-15T07:38:15Z"}`+"\n"), 0o600)
	env := func(k string) string { return map[string]string{"HOME": home, "CODEX_HOME": codexHome}[k] }
	var out bytes.Buffer
	if err := harnessCmd([]string{"conversation", c2Conv}, env, nil, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	l := strings.Split(out.String(), "\n")
	if len(l) != 6 || l[0] != "codex" || !strings.HasSuffix(l[1], c2Conv+".jsonl") || l[2] != "/work/project" || l[3] != "gpt-5.6-luna" || l[4] != "Cut this turn." {
		t.Errorf("Codex's: %q", out.String())
	}
	out.Reset()
	if err := harnessCmd([]string{"conversation", "c-1"}, env, nil, &out, &bytes.Buffer{}); err != nil || !strings.HasPrefix(out.String(), "claude\n") || !strings.Contains(out.String(), "\n/work/other\nclaude-opus-5-5\n") {
		t.Errorf("the first harness's: %q %v", out.String(), err)
	}
	var x *exitError
	if err := harnessCmd([]string{"conversation", "none"}, env, nil, &out, &bytes.Buffer{}); !errors.As(err, &x) || x.code != 1 {
		t.Errorf("none: %v", err)
	}
	// One compressed after a week: found, and said to be compressed, its
	// directory and model not read.
	old := filepath.Join(codexHome, "sessions", "2026", "12", "01")
	os.MkdirAll(old, 0o700)
	os.WriteFile(filepath.Join(old, "rollout-2026-12-01T00-00-00-old-1.jsonl.zst"), []byte{0x28, 0xb5}, 0o600)
	out.Reset()
	var said bytes.Buffer
	if err := harnessCmd([]string{"conversation", "old-1"}, env, nil, &out, &said); err != nil || !strings.HasPrefix(out.String(), "codex\n") ||
		!strings.Contains(said.String(), "is compressed (.jsonl.zst)") {
		t.Errorf("a compressed one: %q %q %v", out.String(), said.String(), err)
	}
}

// codexTUITurn is a turn's hook inputs as Codex 0.177.4's TUI handed them
// (recorded from `codex ... resume ID 'PROMPT'` against the stand-in, its
// paths made general): SessionStart (resume) at the first turn,
// UserPromptSubmit, Stop.
func codexTUITurn(t *testing.T) [][]byte {
	t.Helper()
	b, err := os.ReadFile("testdata/codex-tui-turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSpace(b), []byte("\n"))
}

// c2Harness makes the hook's harness the process given, in a fake /proc.
func c2Harness(t *testing.T, cmdline string) {
	t.Helper()
	procRoot = filepath.Join(t.TempDir(), "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	fakeProc(t, procRoot, os.Getppid(), 1, "900", cmdline)
}

const tuiID = "01a278b9-90d1-7f72-981f-c6d44f599056"

// R2: the dispatcher's hook on Codex at a terminal (slice C2): a standing
// session's TUI, as agent-open starts it (interactive, named, nothing
// naming its session for the hook) is registered under Codex's own id at
// its first turn's SessionStart, busy (Codex runs it at that turn), at a
// terminal as the first harness's TUI is, and takes nothing there; its
// harness's process is recorded for the watcher with its kind, in a form
// the watcher before this reads too, and the conversation its name is in
// is kept; busy at its prompt, idle at its Stop.
func TestR2TheCodexHookAtATerminal(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	t.Setenv("AGENT_INTERACTIVE", "1")
	t.Setenv(codexHookSession, "")
	c2Harness(t, "codex --dangerously-bypass-approvals-and-sandbox -C /work/project -m gpt-5.6-luna resume "+tuiID+" the note")
	turn := codexTUITurn(t)

	n := d.count()
	if out := runCodexHook(t, turn[0]); !strings.Contains(out, "You are session/"+tuiID+", of agent worker, called notes (worker/notes)") {
		t.Errorf("SessionStart said %q", out)
	}
	calls := d.since(n)
	if len(calls) != 1 || calls[0].Path != "/v1/sessions" {
		t.Fatalf("SessionStart at a terminal called %v (it takes nothing there)", calls)
	}
	reg := calls[0].Body
	if reg["session"] != tuiID || reg["state"] != message.Busy || reg["kind"] != "interactive" || reg["attended"] != true || reg["name"] != "notes" || reg["resumed"] != true {
		t.Errorf("registered as %v", reg)
	}
	rec, _ := os.ReadFile(filepath.Join(harnessDir(), tuiID))
	if string(rec) != itoa(os.Getppid())+" 900 codex\n" {
		t.Errorf("the harness's record: %q", rec)
	}
	if k := harnessKind(tuiID); k != "codex" {
		t.Errorf("the record's kind: %s", k)
	}
	if pid, alive := harnessPid(tuiID); pid != os.Getppid() || !alive {
		t.Errorf("the record read as before: %d %v", pid, alive)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); string(b) != tuiID+"\n" {
		t.Errorf("the named session's conversation is kept as %q", b)
	}

	n = d.count()
	runCodexHook(t, turn[1])
	calls = d.since(n)
	if len(calls) != 2 || calls[0].Body["how"] != "prompt" || calls[1].Body["state"] != message.Busy || calls[1].Body["attended"] != true {
		t.Errorf("UserPromptSubmit called %v", calls)
	}
	n = d.count()
	runCodexHook(t, turn[2])
	calls = d.since(n)
	if len(calls) != 2 || calls[0].Body["how"] != "stop" || calls[1].Body["state"] != message.Idle {
		t.Errorf("Stop called %v", calls)
	}
}

// R2: in a standing session's window, a `codex exec` typed in its shell,
// or a Codex its commands start (nested), has the window's environment
// and is not that session: headless, with no name, no record of a
// harness at a terminal, and the named session's conversation left as it
// was. A headless start of the platform's that names its session keeps
// its name, as slice B2 has it.
func TestR2ACodexInAStandingWindowThatIsNotItsSession(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	t.Setenv("AGENT_INTERACTIVE", "1")
	for _, c := range []struct {
		what, cmdline, thread, given, name string
	}{
		{"codex exec typed in the window", "codex exec --skip-git-repo-check -m gpt-5.6-luna hello", "", "", ""},
		{"a nested Codex's TUI", "codex -m gpt-5.6-luna", "01parent-0000", "", ""},
		{"a headless start that names its session", "codex exec --json -m gpt-5.6-luna resume x -", "", "sess-9", "notes"},
	} {
		t.Setenv("CODEX_THREAD_ID", c.thread)
		t.Setenv(codexHookSession, c.given)
		c2Harness(t, c.cmdline)
		t.Setenv("DISPATCHER_HARNESS_DIR", t.TempDir())
		n := d.count()
		runCodexHook(t, codexTUITurn(t)[0])
		calls := d.since(n)
		if len(calls) != 2 || calls[1].Body["how"] != "start" {
			t.Errorf("%s: SessionStart called %v (a headless start takes at once)", c.what, calls)
			continue
		}
		reg := calls[0].Body
		if reg["kind"] != "headless" || reg["attended"] == true || (reg["name"] != nil && reg["name"] != c.name) || c.name != "" && reg["name"] != c.name {
			t.Errorf("%s: registered as %v", c.what, reg)
		}
		if entries, _ := os.ReadDir(harnessDir()); len(entries) != 0 {
			t.Errorf("%s: a record of a harness at a terminal: %v", c.what, entries)
		}
		if _, err := os.Stat(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); err == nil {
			t.Errorf("%s: kept as the named session's conversation", c.what)
		}
	}
}

// R2: the pod's watcher and a session on Codex (by its record's kind): a
// line of the watcher's is its only wake (no hook of Codex's can listen),
// so it is queued in Codex (ADR 0181) at the first look, not held back for
// a listener away for a moment; and a turn cut by an error, which Codex says to no hook, is
// read from its conversation and told the dispatcher once, as the first
// harness's StopFailure tells it (idle, with the error), even by a watcher
// started again in a new pod, the mark of what it told being in the home.
func TestR2TheWatcherAndACodexSession(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	home, codexHome := c2Homes(t)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	fakeProc(t, procRoot, 200, 1, "777", "codex --dangerously-bypass-approvals-and-sandbox -m gpt-5.6-luna resume "+c2Conv)
	os.WriteFile(filepath.Join(harnessDir(), c2Conv), []byte("200 777 codex\n"), 0o600)
	wake, calls, _ := fakeWake(t, dir)
	queued, _ := fakeQueue(t)
	f := &fakeAttend{attend: message.Attend{Running: []message.Session{{ID: c2Conv, Name: "notes"}},
		Unheard: []message.Unheard{{Session: c2Conv, Name: "notes", Messages: []string{"m1"}, From: []string{"aide/plan"}}}}}
	now := time.Now()
	a := newAttender(t, f, []string{"true"}, filepath.Join(dir, "attend.json"), &now)
	a.wake = wake
	if err := a.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q := queued(); len(q) != 1 || q[0] != c2Conv+" "+codexHome+" --message="+message.WakeLine([]string{"aide/plan"}) || len(calls()) != 0 {
		t.Errorf("a Codex session is not given its line at the first look: queued %q, typed %v", q, calls())
	}
	f.mu.Lock()
	ps := append([]message.Presence(nil), f.presences...)
	f.mu.Unlock()
	if len(ps) != 1 || ps[0].Session != c2Conv || ps[0].State != message.Idle ||
		ps[0].Cut != "stream disconnected before completion: Transport error: network error: error decoding response body (other)" || ps[0].Kind != "" || ps[0].Name != "" {
		t.Fatalf("the cut turn is told as %+v", ps)
	}
	a.pass(context.Background())
	// The pod started again: its /tmp (the harnesses' records) new, its
	// home kept, the conversation resumed with its old cut last.
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness-2"))
	os.MkdirAll(harnessDir(), 0o700)
	os.WriteFile(filepath.Join(harnessDir(), c2Conv), []byte("200 777 codex\n"), 0o600)
	b := newAttender(t, f, []string{"true"}, filepath.Join(dir, "attend-2.json"), &now)
	b.wake = wake
	b.pass(context.Background())
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.presences) != 1 {
		t.Errorf("the cut is told again: %+v", f.presences)
	}
}

// fakeQueue is a codex that keeps what is queued with it (the
// conversation, its CODEX_HOME, the message) and fails where told to.
func fakeQueue(t *testing.T) (queued func() []string, fail func(bool)) {
	t.Helper()
	dir := t.TempDir()
	log, no := filepath.Join(dir, "log"), filepath.Join(dir, "no")
	os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\n[ \"$1 $2\" = 'queue --thread' ] || exit 9\necho \"$3 $CODEX_HOME $4\" >> "+log+"\n[ ! -e "+no+" ] || { echo refused; exit 1; }\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() []string {
			b, _ := os.ReadFile(log)
			if len(b) == 0 {
				return nil
			}
			return strings.Split(strings.TrimSpace(string(b)), "\n")
		}, func(on bool) {
			os.Remove(no)
			if on {
				os.WriteFile(no, nil, 0o600)
			}
		}
}

// R2 (ADR 0181): the watcher gives an idle session on Codex its messages
// by a line queued in Codex: once for them, with nothing typed and no
// person told while Codex may still start it, by a watcher started again
// too; afresh for messages that come once those are taken. Where Codex
// starts none (the line not started in time, the queue refusing it, the
// last turn interrupted), the window is as before: a person at it is told
// once for each message, whose it is, and the sender why.
func TestR2TheWatcherQueuesALineInCodex(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	home, codexHome := c2Homes(t)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	fakeProc(t, procRoot, 200, 1, "777", "codex --dangerously-bypass-approvals-and-sandbox resume "+c2Conv)
	os.WriteFile(filepath.Join(harnessDir(), c2Conv), []byte("200 777 codex\n"), 0o600)
	wake := filepath.Join(dir, "agent-wake")
	told := filepath.Join(dir, "told")
	os.WriteFile(wake, []byte("#!/bin/sh\necho \"${AGENT_WAKE_TELL_TEXT:-nothing}\" >> "+told+"\nexit 4\n"), 0o755)
	tells := func() []string {
		b, _ := os.ReadFile(told)
		os.Remove(told)
		if len(b) == 0 {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	queued, refuse := fakeQueue(t)
	f := &fakeAttend{}
	waits := func(ids ...string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.attend.Unheard = nil
		if len(ids) > 0 {
			u := message.Unheard{Session: c2Conv, Name: "notes", Messages: ids}
			for _, id := range ids {
				u.From = append(u.From, "lead/"+id)
			}
			f.attend.Unheard = []message.Unheard{u}
		}
	}
	now := time.Now()
	state := filepath.Join(dir, "attend.json")
	a := newAttender(t, f, []string{"true"}, state, &now)
	a.wake = []string{wake}
	pass := func() {
		t.Helper()
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	waits("m1")
	pass()
	a = newAttender(t, f, []string{"true"}, state, &now)
	a.wake = []string{wake}
	now = now.Add(10 * time.Second)
	pass()
	waits("m1", "m2")
	pass()
	if q := queued(); len(q) != 1 || !strings.HasSuffix(q[0], message.WakeLine([]string{"lead/m1"})) || len(tells()) != 0 || len(f.holdKeys()) != 0 {
		t.Fatalf("queued %q", q)
	}
	// Not started in time: a person there is told, once for each.
	now = now.Add(codexQueued)
	pass()
	pass()
	waits("m1", "m2", "m3")
	pass()
	pass()
	want := message.WakeTell([]string{"lead/m1", "lead/m2"}) + "|nothing|" + message.WakeTell([]string{"lead/m3"}) + "|nothing"
	if got := strings.Join(tells(), "|"); got != want {
		t.Errorf("a person is told\n%s\nwant\n%s", got, want)
	}
	if keys := strings.Join(f.holdKeys(), " "); !strings.HasPrefix(keys, "m1:wake-attended m2:wake-attended") {
		t.Errorf("the senders are told: %s", keys)
	}
	if q := queued(); len(q) != 1 {
		t.Errorf("queued again while one stands: %q", q)
	}
	// Taken, and another comes, seen in one look: afresh.
	waits("m4")
	pass()
	if q := queued(); len(q) != 2 || len(tells()) != 0 {
		t.Errorf("a message after those were taken: queued %q", q)
	}
	// The queue refuses it: the window at once.
	waits()
	pass()
	refuse(true)
	waits("m5")
	pass()
	pass()
	if q := queued(); len(q) != 3 || strings.Join(tells(), "|") != message.WakeTell([]string{"lead/m5"})+"|nothing" {
		t.Errorf("a queue that refuses: %q", q)
	}
	refuse(false)
	// The last turn interrupted: nothing is queued.
	waits()
	pass()
	waits("m7")
	f.attend.Running = []message.Session{{ID: c2Conv, Name: "notes", State: message.Idle}}
	turn := func() { // the session in a turn, then idle with m7 as before
		f.mu.Lock()
		f.attend.Running[0].State, f.attend.Unheard = message.Busy, nil
		f.mu.Unlock()
		pass()
		f.mu.Lock()
		f.attend.Running[0].State = message.Idle
		f.mu.Unlock()
		waits("m7")
	}
	// A turn begun with the line and not taking the message is not begun
	// again at every pass: after a while, longer each time.
	pass()
	for i := 0; i < 5; i++ {
		turn()
		pass()
	}
	if q := queued(); len(q) != 4 {
		t.Errorf("turns begun again and again: %q", q)
	}
	now = now.Add(firstBackoff)
	pass()
	if q := queued(); len(q) != 5 || len(tells()) != 0 {
		t.Errorf("not begun again after a while: %q", q)
	}
	turn()
	waits("m7", "m8") // a new one is not held back by one before it
	pass()
	if q := queued(); len(q) != 6 {
		t.Errorf("a new message is held back by one before it: %q", q)
	}
	waits()
	pass()
	appendTo(t, harness.CodexFile(codexHome, c2Conv), `{"timestamp":"2026-12-23T05:34:37.538Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t-x"}}`)
	waits("m6")
	pass()
	if q := queued(); len(q) != 6 || strings.Join(tells(), "|") != message.WakeTell([]string{"lead/m6"}) {
		t.Errorf("after an interrupted turn: %q", q)
	}
}

// R2 (ADR 0181): a turn a person stopped (Esc) at a standing session on
// Codex, which calls no hook then, is told as over by the watcher at its
// second look, once, so that a message that waits is not held for a turn
// that does not run; not where a turn has begun since, nor for a session
// not believed busy.
func TestR2AStoppedCodexTurnIsToldIdle(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	home, codexHome := c2Homes(t)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	fakeProc(t, procRoot, 200, 1, "777", "codex --dangerously-bypass-approvals-and-sandbox resume "+c2Conv)
	os.WriteFile(filepath.Join(harnessDir(), c2Conv), []byte("200 777 codex\n"), 0o600)
	file := harness.CodexFile(codexHome, c2Conv)
	event := func(kind, turn string) {
		appendTo(t, file, `{"timestamp":"2026-12-23T05:34:37.538Z","type":"event_msg","payload":{"type":"`+kind+`","turn_id":"`+turn+`"}}`)
	}
	event("turn_aborted", "t-1")
	f := &fakeAttend{attend: message.Attend{Running: []message.Session{{ID: c2Conv, Name: "notes", State: message.Busy}}}}
	now := time.Now()
	a := newAttender(t, f, []string{"true"}, "", &now)
	pass := func() int {
		t.Helper()
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.presences {
			if p.Session != c2Conv || p.State != message.Idle || p.Cut != "" {
				t.Fatalf("told %+v", p)
			}
		}
		return len(f.presences)
	}
	if n := pass(); n != 0 {
		t.Fatal("told at the first look")
	}
	if n := pass(); n != 1 {
		t.Fatalf("told %d times at the second look", n)
	}
	f.mu.Lock()
	f.attend.Running[0].State = message.Idle
	f.mu.Unlock()
	pass()
	pass()
	// Busy again, in a turn begun since; then that one stopped.
	event("task_started", "t-2")
	f.mu.Lock()
	f.attend.Running[0].State = message.Busy
	f.mu.Unlock()
	pass()
	if n := pass(); n != 1 {
		t.Fatalf("told %d times: a turn that runs is told as stopped", n)
	}
	event("turn_aborted", "t-2")
	seen := now
	pass()
	now = now.Add(10 * time.Second)
	if n := pass(); n != 2 {
		t.Fatalf("told %d times: the next stopped turn is not", n)
	}
	f.mu.Lock()
	if at := f.presences[1].AsOf; !at.Equal(seen) {
		t.Errorf("told as of %s, not of the first look %s", at, seen)
	}
	f.mu.Unlock()
	// Over by itself, and busy by the hook of a command that outlived it.
	event("task_started", "t-3")
	event("task_complete", "t-3")
	pass()
	if n := pass(); n != 3 {
		t.Fatalf("told %d times: a session busy with its turn over stays so", n)
	}
}

// appendTo adds a line to a conversation's file.
func appendTo(t *testing.T, file, line string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(file, []byte(strings.TrimRight(string(b), "\n")+"\n"+line+"\n"), 0o600)
}

// R2: a message that never waits (ADR 0117, a task's end told to the
// session that made it) is taken by an idle session's listener on the
// first harness, and nothing is typed for it there; a session on Codex
// never has a listener, so the watcher types its line for that message
// too, at the first look.
func TestR2ACodexSessionIsWokenForAMessageThatNeverWaits(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	_, codexHome := c2Homes(t)
	t.Setenv("CODEX_HOME", codexHome)
	fakeProc(t, procRoot, 200, 1, "777", "codex --dangerously-bypass-approvals-and-sandbox -m gpt-5.6-luna")
	os.WriteFile(filepath.Join(harnessDir(), "cx-told"), []byte("200 777 codex\n"), 0o600)
	fakeProc(t, procRoot, 300, 1, "888", "claude --name told")
	os.WriteFile(filepath.Join(harnessDir(), "cl-told"), []byte("300 888\n"), 0o600)
	wake, calls, _ := fakeWake(t, dir)
	f := &fakeAttend{attend: message.Attend{
		Running: []message.Session{{ID: "cx-told", Name: "told"}, {ID: "cl-told", Name: "other"}},
		IfRunning: []message.Unheard{
			{Session: "cx-told", Name: "told", Messages: []string{"m-ended"}},
			{Session: "cl-told", Name: "other", Messages: []string{"m-ended-2"}},
		}}}
	now := time.Now()
	a := newAttender(t, f, []string{"true"}, filepath.Join(dir, "attend.json"), &now)
	a.wake = wake
	for range 3 {
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "200 tell=1 ") {
		t.Errorf("a line is typed for a message that never waits into the Codex window only, once: %v", got)
	}
}

// R2: at the pod's start a session the dispatcher says was open on a
// Codex conversation is opened in the directory Codex's conversation says
// (its session_meta; no folder is named for it), on that conversation and
// the model it last started on, for agent-open --run to resume on Codex;
// one whose conversation says no directory (compressed after a week,
// which is not read) is opened in the directory remembered here, else the
// one last reported; with neither, it is not, and says why.
func TestR2ReopenOpensACodexConversation(t *testing.T) {
	look := fakeLook{
		dirs:  map[string]bool{"/w/project": true, "/w/kept": true},
		codex: map[string]string{"cx-1": "/w/project", "cx-2": "", "cx-3": "", "cx-4": ""},
	}
	from := &message.Reopen{Sessions: []message.ToReopen{
		{ID: "cx-1", Name: "notes", Cwd: "/w/elsewhere", Model: "gpt-6.3-astra", Was: message.Idle},
		{ID: "cx-2", Name: "odd", Was: message.Idle},
		{ID: "cx-3", Name: "packed", Cwd: "/w/elsewhere", Was: message.Idle},
		{ID: "cx-4", Name: "told", Cwd: "/w/project", Was: message.Idle},
	}}
	open, not := planReopen(from, []remembered{{Name: "notes", Dir: "/w/old", Model: "work-codex"}, {Name: "packed", Dir: "/w/kept"}}, look, "the pod's start")
	if len(open) != 3 || open[0].Name != "notes" || open[0].ID != "cx-1" || open[0].Dir != "/w/project" || open[0].Model != "work-codex" ||
		open[1].Name != "packed" || open[1].ID != "cx-3" || open[1].Dir != "/w/kept" ||
		open[2].Name != "told" || open[2].ID != "cx-4" || open[2].Dir != "/w/project" {
		t.Errorf("opened %+v", open)
	}
	if len(not) != 1 || not[0].Name != "odd" || !strings.Contains(not[0].Why, "does not say which directory") {
		t.Errorf("not opened %+v", not)
	}
}

// R2: a thread Codex's TUI runs for itself to make the session's title
// (its own id, no conversation file, so no transcript_path), whose hooks
// the image's managed settings keep on, is no session: the hook registers
// nothing, takes nothing for it, and neither records a harness nor keeps
// it as the named session's conversation.
func TestR2CodexsTitleThreadIsNoSession(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	t.Setenv("AGENT_INTERACTIVE", "1")
	t.Setenv(codexHookSession, "")
	t.Setenv("DISPATCHER_HARNESS_DIR", t.TempDir())
	c2Harness(t, "codex --dangerously-bypass-approvals-and-sandbox -C /work/project -m gpt-5.6-luna the first prompt")
	n := d.count()
	for _, line := range codexTUITurn(t) {
		var in map[string]any
		if err := json.Unmarshal(line, &in); err != nil {
			t.Fatal(err)
		}
		in["session_id"] = "01a278b9-9170-7aaa-8000-000000000001"
		in["transcript_path"] = nil
		b, _ := json.Marshal(in)
		runCodexHook(t, b)
	}
	if calls := d.since(n); len(calls) != 0 {
		t.Errorf("the title's thread called %v", calls)
	}
	if entries, _ := os.ReadDir(harnessDir()); len(entries) != 0 {
		t.Errorf("a record of a harness for the title's thread: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); err == nil {
		t.Errorf("the title's thread was kept as the named session's conversation")
	}
}

// R2: a thread Codex's TUI runs beside the session with a conversation of
// its own (Codex 0.177.4): a /review, a sub-agent's (whose prompt and tool
// calls carry the session's id and no agent_id), a thread of Codex's own,
// or a side chat kept beside the conversation (its own id and its own
// SessionStart), as the session_meta of its conversation says. None is the
// session: the hook registers nothing, takes nothing for it, and neither
// records a harness nor keeps it as the named session's conversation. A
// /fork, which the TUI goes on in, is the session's.
func TestR2ACodexThreadBesideTheSessionIsNoSession(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	t.Setenv("AGENT_INTERACTIVE", "1")
	t.Setenv(codexHookSession, "")
	c2Harness(t, "codex --dangerously-bypass-approvals-and-sandbox -C /work/project -m gpt-5.6-luna the first prompt")
	const id = "01a278b9-9170-7aaa-8000-000000000002"
	meta := func(fields string) string {
		f := filepath.Join(t.TempDir(), "rollout-2026-12-15T08-02-36-"+id+".jsonl")
		os.WriteFile(f, []byte(`{"timestamp":"2026-12-15T08:02:36.000Z","type":"session_meta","payload":{"session_id":"01a278b9-90d1-7f72-981f-c6d44f599056","id":"`+id+
			`","timestamp":"2026-12-15T08:02:36.000Z","cwd":"/work/project","originator":"codex-tui","cli_version":"0.177.4",`+fields+`,"base_instructions":{"text":"..."}}}`+"\n"), 0o600)
		return f
	}
	run := func(file string) []hookCall {
		t.Setenv("DISPATCHER_HARNESS_DIR", t.TempDir())
		os.RemoveAll(filepath.Join(home, ".config"))
		n := d.count()
		for _, line := range codexTUITurn(t) {
			var in map[string]any
			if err := json.Unmarshal(line, &in); err != nil {
				t.Fatal(err)
			}
			in["session_id"] = id
			in["transcript_path"] = file
			b, _ := json.Marshal(in)
			runCodexHook(t, b)
		}
		return d.since(n)
	}
	for what, fields := range map[string]string{
		"a review":                  `"source":{"subagent":"review"},"parent_thread_id":"01a278b9-90d1-7f72-981f-c6d44f599056"`,
		"a spawned sub-agent":       `"source":{"subagent":{"thread_spawn":{"parent_thread_id":"01a278b9-90d1-7f72-981f-c6d44f599056","depth":1}}}`,
		"Codex's memory's thread":   `"source":{"internal":"memory_consolidation"}`,
		"a side chat kept attached": `"source":"cli","forked_from_id":"01a278b9-90d1-7f72-981f-c6d44f599056","attached_thread":true,"thread_source":"tui_side_chat"`,
	} {
		if calls := run(meta(fields)); len(calls) != 0 {
			t.Errorf("%s: the hook called %v", what, calls)
		}
		if entries, _ := os.ReadDir(harnessDir()); len(entries) != 0 {
			t.Errorf("%s: a record of a harness: %v", what, entries)
		}
		if _, err := os.Stat(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); err == nil {
			t.Errorf("%s: kept as the named session's conversation", what)
		}
	}
	// A /fork the TUI goes on in, and the session itself, are the session.
	for what, fields := range map[string]string{
		"a fork":      `"source":"cli","forked_from_id":"01a278b9-90d1-7f72-981f-c6d44f599056"`,
		"the session": `"source":"cli"`,
	} {
		if calls := run(meta(fields)); len(calls) == 0 {
			t.Errorf("%s: the hook did nothing", what)
		}
		if b, _ := os.ReadFile(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); strings.TrimSpace(string(b)) != id {
			t.Errorf("%s: not kept as the named session's conversation: %q", what, b)
		}
	}
}

// R6, M8 (ADR 0148, slice C3): Codex's TUI opened at a person's terminal
// in a session's pod (the supervisor's script: interactive, the session
// named for the hook, supervised) is registered under the dispatcher's
// session, at a terminal; at the prompt it tells the pod's supervisor
// that a turn runs and which conversation Codex chose, and at its Stop the
// gate is asked first, then the supervisor told the turn has ended, as the
// first harness's hooks do there. Its SessionEnd leaves the session's
// state to the supervisor.
func TestR6TheCodexHookAtAPersonsTerminalInASessionsPod(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	t.Setenv("DISPATCHER_SESSION_NAME", "t1")
	t.Setenv("DISPATCHER_SUPERVISED", "1")
	t.Setenv("AGENT_INTERACTIVE", "")
	t.Setenv(codexHookSession, "sess-1")
	c2Harness(t, "codex --dangerously-bypass-approvals-and-sandbox -C /session/work -m gpt-5.6-luna resume "+tuiID)
	asked := fakeGate(t, supervisor.Response{}, supervisor.Response{}, supervisor.Response{})
	turn := codexTUITurn(t)

	n := d.count()
	runCodexHook(t, turn[0])
	calls := d.since(n)
	if len(calls) != 1 || calls[0].Body["session"] != "sess-1" || calls[0].Body["kind"] != "interactive" || calls[0].Body["attended"] != true {
		t.Fatalf("SessionStart registered %v", calls)
	}
	if _, err := os.Stat(filepath.Join(harnessDir(), "sess-1")); err == nil {
		t.Error("a session's pod has its harness recorded by its supervisor, not the hook")
	}
	runCodexHook(t, turn[1])
	if req := <-asked; req.Op != "turn" || req.Session != "sess-1" || req.State != message.Busy || req.Conversation != tuiID {
		t.Fatalf("at the prompt the supervisor was told %+v", req)
	}
	n = d.count()
	runCodexHook(t, turn[2])
	if req := <-asked; req.Op != "gate" || req.Session != "sess-1" {
		t.Fatalf("at Stop the supervisor was asked first %+v", req)
	}
	if req := <-asked; req.Op != "turn" || req.State != message.Idle || req.Conversation != tuiID {
		t.Fatalf("at Stop the supervisor was told %+v", req)
	}
	idle := false
	for _, c := range d.since(n) {
		idle = idle || c.Body["state"] == message.Idle
	}
	if !idle {
		t.Errorf("not said idle at Stop: %v", d.since(n))
	}
}

func TestM8StandingRefresh(t *testing.T) {
	home, cx := c2Homes(t)
	if err := harness.KeepCodexSession(home, "notes", c2Conv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", cx)
	t.Setenv("AGENT_TIERS", c2Tiers)
	t.Setenv("AGENT_TIER", "work-codex")
	t.Setenv("AGENT_EFFORT", "ultra")
	t.Setenv("AGENT_INTERACTIVE", "1")
	t.Setenv("AGENT_EFFECTIVE_MODE", "bypassPermissions")
	t.Setenv("DISPATCHER_TOKEN", "test")
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(home, "none"))
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	tiers, err := modeltier.Parse(`{"work-codex":{"model":"gpt-next","effort":"medium","harness":"codex"}}`)
	if err != nil {
		t.Fatal(err)
	}
	prev := modeltier.Start{Tier: "work-codex", Harness: "codex", Model: "gpt-old", Effort: "low"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/attend/settings" || r.URL.Query().Get("session") != c2Conv {
			t.Errorf("got %s", r.URL)
		}
		json.NewEncoder(w).Encode(message.Settings{Tiers: tiers, Previous: prev})
	}))
	defer server.Close()
	t.Setenv("DISPATCHER_URL", server.URL)
	for _, args := range [][]string{{"session", "gpt-old", "--id", c2Conv}, {"session", "work-codex"}} {
		var out bytes.Buffer
		if err := harnessCmd(append(args, "--name", "notes", "--dir", "/work/project"), os.Getenv, nil, &out, &out); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(out.String(), "\n")
		if len(lines) < 7 || lines[0] != "codex" || lines[1] != "gpt-next" || lines[2] != "medium" || lines[3] != c2Conv || lines[6] != "follow" {
			t.Fatal(out.String())
		}
		t.Setenv("AGENT_SESSION_SELECTION", lines[5])
		t.Setenv("AGENT_SELECTION_ID", c2Conv)
		if got := standingSelection("interactive", "notes", c2Conv, "resume"); got.Model != "gpt-next" || got.Tier != "work-codex" || !strings.Contains(got.Follow.Change, "gpt-old") {
			t.Fatal(got)
		}
	}
	t.Setenv("AGENT_EFFECTIVE_MODE", "auto")
	if _, _, err := standingStart("work-codex", "notes", c2Conv, "", os.Getenv); err == nil {
		t.Error("missing release was allowed")
	}
	server.Close()
	if _, _, err := standingStart("work-codex", "notes", c2Conv, "", os.Getenv); err == nil || !strings.Contains(err.Error(), "dispatcher") {
		t.Fatal(err)
	}
}

func TestR6StandingPinsAndLegacy(t *testing.T) {
	t.Setenv("AGENT_TIERS", c2Tiers)
	t.Setenv("AGENT_TIER", "work")
	t.Setenv("AGENT_EFFORT", "high")
	settings := message.Settings{Tiers: modeltier.Set{"work": {Model: "new", Effort: "medium"}}, Model: "claude-opus-5-5"}
	old := harness.Conversation{ID: "s", Harness: harness.Claude}
	for _, c := range []struct {
		source, word, want, tier string
		fresh                    bool
	}{
		{"entry", "work", "new", "work", true},
		{"entry", "work", "new", "work", false},
		{"entry", settings.Model, "new", "work", false},
		{"recovered", settings.Model, settings.Model, "", false},
		{"remembered", "work", "new", "work", false},
		{"remembered", settings.Model, settings.Model, "", false},
		{"select", "my-model", "my-model", "", false},
	} {
		t.Setenv("AGENT_SELECTION_SOURCE", c.source)
		conv := old
		if c.fresh {
			conv = harness.Conversation{}
		}
		a, err := resolveStanding(settings, c.word, c.source, conv, os.Getenv)
		if err != nil || a.Tier != c.tier || a.Model != c.want || a.Harness != "claude" || c.tier != "" && a.Effort != "medium" {
			t.Fatal(c, a, err)
		}
	}
	t.Setenv("AGENT_SELECTION_SOURCE", "recovered")
	settings.Previous = modeltier.Start{Harness: "claude", Model: "my-model"}
	if a, err := resolveStanding(settings, "work", "recovered", old, os.Getenv); err != nil || a != settings.Previous {
		t.Fatal(a, err)
	}
	settings.Previous = modeltier.Start{Harness: "claude", Model: "last", Tier: "work", Effort: "medium"}
	settings.Tiers["work"] = modeltier.Tier{Harness: "codex", Model: "different"}
	if a, err := resolveStanding(settings, "work", "recovered", old, os.Getenv); err != nil || !a.Follow.Missing || a.Model != "last" || a.Harness != "claude" {
		t.Fatal(a, err)
	}
}

// R6: the list is updated even when the window already exists.
func TestR6StandingChoiceAfterWindowReopens(t *testing.T) {
	t.Setenv("AGENT_TIERS", c2Tiers)
	t.Setenv("AGENT_TIER", "work")
	t.Setenv("AGENT_EFFORT", "high")
	t.Setenv("AGENT_SESSION_EFFORT_DEFAULT", "")
	t.Setenv("AGENT_SESSION_EFFORT_OVERRIDE", "")
	conv := harness.Conversation{ID: "s", Harness: harness.Claude}
	s := message.Settings{Model: "old", Tiers: modeltier.Set{
		"work":   {Model: "current", Effort: "medium"},
		"scoped": {Model: "other", Effort: "low"},
	}}
	launch := func(source, word, tier, model, effort string) {
		t.Helper()
		t.Setenv("AGENT_SELECTION_SOURCE", source)
		a, err := resolveStanding(s, word, source, conv, os.Getenv)
		if err != nil || a.Tier != tier || a.Model != model || a.Effort != effort {
			t.Fatalf("%s %s: %+v %v", source, word, a, err)
		}
		s.Previous, s.Model = a, a.Model
	}
	launch("entry", "old", "work", "current", "medium")
	s.Tiers["work"] = modeltier.Tier{Model: "next", Effort: "high"}
	launch("entry", "current", "work", "next", "high")
	launch("remembered", "scoped", "scoped", "other", "low")
	launch("remembered", "claude-pin", "", "claude-pin", "high")
	launch("entry", "claude-pin", "work", "next", "high")
	t.Setenv("AGENT_SESSION_EFFORT_OVERRIDE", "max")
	launch("entry", "next", "work", "next", "max")

	// An entry naming a concrete model still supplies it on every start.
	t.Setenv("AGENT_TIER", "")
	t.Setenv("AGENT_SESSION_MODEL", "entry-one")
	launch("reset", "entry-one", "", "entry-one", "high")
	t.Setenv("AGENT_SESSION_MODEL", "entry-two")
	t.Setenv("AGENT_EFFORT", "max")
	launch("entry", "entry-one", "", "entry-two", "max")
	t.Setenv("AGENT_SESSION_MODEL", "")
	s = message.Settings{}
	launch("entry", "", "", "", "max")
}

// M8: an explicit open by name may select another harness. A wake
// keeps the saved conversation even if the other home has its title.
func TestM8StandingNameOnBothHarnesses(t *testing.T) {
	home, cx := c2Homes(t)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", cx)
	t.Setenv("AGENT_TIERS", c2Tiers)
	t.Setenv("AGENT_CLAUDE_RESUME", "c-1")
	t.Setenv("AGENT_INTERACTIVE", "1")
	t.Setenv("AGENT_EFFECTIVE_MODE", "bypassPermissions")
	t.Setenv("DISPATCHER_TOKEN", "test")
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(home, "none"))
	tiers, err := modeltier.Parse(c2Tiers)
	if err != nil {
		t.Fatal(err)
	}
	first := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		settings := message.Settings{Tiers: tiers}
		if r.URL.Query().Get("session") == "c-1" {
			settings.Previous = modeltier.Start{Tier: "work", Harness: "claude", Model: "old"}
		}
		json.NewEncoder(w).Encode(settings)
	}))
	defer srv.Close()
	t.Setenv("DISPATCHER_URL", srv.URL)
	check := func(source, word, id string, k harness.Kind) {
		t.Helper()
		t.Setenv("AGENT_SELECTION_SOURCE", source)
		at, _, err := standingStart(word, "notes", "", "/work/project", os.Getenv)
		if err != nil || at.Kind != k || at.ID != id {
			t.Fatal(at, err)
		}
	}
	check("select", "work-codex", "", harness.Codex)
	check("remembered", "work-codex", "", harness.Codex)
	t.Setenv("AGENT_SELECTION_SOURCE", "remembered")
	if at, a, err := standingStart("work-codex", "notes", "c-1", "/work/project", os.Getenv); err != nil || at.ID != "c-1" || at.Kind != harness.Claude || a.Tier != "work" {
		t.Fatal(at, a, err)
	}
	if err := harness.KeepCodexSession(home, "notes", c2Conv); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(harness.ClaudeFile(projectsDir(), "c-1"), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	check("remembered", "work-codex", c2Conv, harness.Codex)
	check("select", "work", "c-1", harness.Claude)
	t.Setenv("AGENT_TIER", "work")
	check("reset", "work", "c-1", harness.Claude)
	t.Setenv("AGENT_SELECTION_ID", c2Conv)
	t.Setenv("AGENT_SESSION_SELECTION", `{"harness":"codex","tier":"work-codex"}`)
	t.Setenv("DISPATCHER_SESSION_NAME", "notes")
	if a := standingSelection("interactive", "notes", "other", "resume"); a.Harness != "" {
		t.Fatal(a)
	}
}
