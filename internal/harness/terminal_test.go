package harness

import (
	"strings"
	"testing"
)

// M8: which harness a process is, and whether it runs at a terminal, is
// read from its command line: Codex's TUI (no subcommand, resume, fork, a
// prompt) at a terminal, `codex exec` and its other programs headless,
// whatever options come first; the first harness as the watcher has always
// known it; anything else no harness.
func TestM8WhichHarnessACommandLineIs(t *testing.T) {
	cases := []struct {
		line     string
		k        Kind
		terminal bool
		ok       bool
	}{
		{"/usr/local/bin/claude --name vpn", Claude, true, true},
		{"/opt/claude/versions/2.1.300", Claude, true, true},
		{"/usr/bin/node /opt/claude-code/cli.js --name vpn", Claude, true, true},
		{"codex --dangerously-bypass-approvals-and-sandbox -C /w -m gpt-x resume 01a2-b3 a\x01note", Codex, true, true},
		{"/usr/local/bin/codex -c model_reasoning_effort=\"high\" -m gpt-x the first prompt", Codex, true, true},
		{"codex", Codex, true, true},
		{"codex fork 01a2", Codex, true, true},
		{"codex exec --json --skip-git-repo-check -m gpt-x -- a prompt", Codex, false, true},
		{"codex -c exec=1 -m exec e resume", Codex, false, true},
		{"codex -m gpt-x exec resume 01a2 -", Codex, false, true},
		{"codex app-server --listen unix:///tmp/x", Codex, false, true},
		{"/usr/bin/node /usr/lib/node_modules/@openai/codex/bin/codex.js exec hi", Codex, false, true},
		{"/usr/bin/node /usr/lib/node_modules/@openai/codex/bin/codex.js", Codex, true, true},
		{"dispatcher hook codex", "", false, false},
		{"/bin/sh -c dispatcher hook codex", "", false, false},
		{"bash -l", "", false, false},
		{"", "", false, false},
	}
	for _, c := range cases {
		args := strings.Split(c.line, " ")
		for i, a := range args {
			args[i] = strings.ReplaceAll(a, "\x01", " ")
		}
		k, terminal, ok := Process(args)
		if k != c.k || terminal != c.terminal || ok != c.ok {
			t.Errorf("%q: %q terminal=%v ok=%v", c.line, k, terminal, ok)
		}
	}
}

// M8: what an empty prompt looks like is the harness's (decision 4, "The
// terminal"). The lines are as tmux captures them with their escapes
// (capture-pane -e) from Codex 0.177.4's TUI: its bold › with the dim
// placeholder is empty, with typed text (not dim) it is not, whatever
// colours are about; the first harness's is ❯ alone, as agent-wake has
// always read it, a no-break space and trailing space aside.
func TestM8AnEmptyPromptIsTheHarnesss(t *testing.T) {
	cases := []struct {
		k     Kind
		line  string
		empty bool
	}{
		// Seen: the composer at rest, and after a turn.
		{Codex, "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m", true},
		{Codex, "\x1b[1m\x1b[39m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m", true},
		{Codex, "\x1b[1m›\x1b[0m", true},
		{Codex, "\x1b[1m›\x1b[0m   ", true},
		// Seen: half a line typed and left.
		{Codex, "\x1b[1m›\x1b[0m half typed", false},
		// A colour whose index is 2 is no dim.
		{Codex, "\x1b[1m›\x1b[0m \x1b[38;5;2mgreen text\x1b[0m", false},
		{Codex, "\x1b[1m›\x1b[0m \x1b[2mdim\x1b[22m bright", false},
		// A submitted prompt, as the history shows it; a menu; the first
		// harness's prompt.
		{Codex, "\x1b[1;2m› \x1b[0m\x1b[38;5;255m\x1b[48;5;238mDo what the stand-in asks.", false},
		{Codex, "› 1. Trust and continue", false},
		{Codex, "❯", false},
		{Claude, "❯", true},
		{Claude, "❯\u00a0", true},
		{Claude, "\x1b[1m❯\x1b[0m ", true},
		{Claude, "❯ half", false},
		{Claude, "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m", false},
		// OSC (a link, a title), ended by BEL or by ESC \, is no text.
		{Claude, "\x1b]8;;file:///w\x07❯\x1b]8;;\x07 ", true},
		{Claude, "\x1b]0;notes\x1b\\❯", true},
		{Codex, "\x1b]8;;https://example.com/\x1b\\\x1b[1m›\x1b[0m\x1b]8;;\x1b\\ \x1b[2mAsk Codex to do anything\x1b[0m", true},
		{Claude, "\x1b]8;;file:///w\x07❯ half\x1b]8;;\x07", false},
		{Codex, "\x1b[1m›\x1b[0m \x1b]8;;https://example.com/\x07link\x1b]8;;\x07", false},
		{"", "❯", false},
	}
	for _, c := range cases {
		if got := c.k.EmptyPrompt(c.line); got != c.empty {
			t.Errorf("%s %q: %v", c.k, c.line, got)
		}
	}
}

// M8 (ADR 0148, slice C3): Codex's TUI for a person at a session's
// terminal: in bypass, its directory given and trusted on the command
// line, the tier's model and effort, the conversation resumed by its id;
// no prompt. A model that reads as a flag, an effort Codex does not take,
// an id that is not Codex's and a directory not from / are refused.
func TestM8CodexsTUIForAPerson(t *testing.T) {
	const id = "01a278b9-90d1-7f72-981f-c6d44f599056"
	args, err := CodexTUI{Model: "gpt-5.6-luna", Effort: "xhigh", Dir: `/session/work/a "b"`, Resume: id}.Args()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--dangerously-bypass-approvals-and-sandbox", "-C", `/session/work/a "b"`,
		"-c", `projects={"/session/work/a \"b\""={trust_level="trusted"}}`, "-m", "gpt-5.6-luna",
		"-c", `model_reasoning_effort="xhigh"`, "resume", id}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args %q", args)
	}
	if k, terminal, ok := Process(append([]string{"/usr/local/bin/codex"}, args...)); !ok || k != Codex || !terminal {
		t.Fatalf("the start is not Codex's TUI to the watcher: %s %v %v", k, terminal, ok)
	}
	args, err = CodexTUI{Dir: "/session/work"}.Args()
	if err != nil || len(args) != 5 || args[len(args)-1] == "resume" {
		t.Fatalf("a new conversation, Codex's own model: %q %v", args, err)
	}
	for _, bad := range []CodexTUI{{Dir: "work"}, {Dir: "/w", Model: "-x"}, {Dir: "/w", Effort: "huge"}, {Dir: "/w", Resume: "../x"}} {
		if _, err := bad.Args(); err == nil {
			t.Fatalf("%+v taken", bad)
		}
	}
}
