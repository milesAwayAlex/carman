package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const queueConv = "01a2a15d-cf86-71a3-9e77-28a100d38356"

// M8 (ADR 0181): a line is queued for a conversation with Codex's own
// command, in the CODEX_HOME given and from it, the line one word whatever
// it begins with; what Codex says of a failure is given; an id that is not
// Codex's is not handed to it.
func TestM8ALineIsQueuedInCodex(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	log := filepath.Join(dir, "log")
	fake := "#!/bin/sh\nfor a in \"$@\"; do echo \"[$a]\"; done > " + log + "\necho \"home=$CODEX_HOME at=$(pwd) env=${BASH_ENV:-none}\" >> " + log + "\n[ ! -e " + dir + "/fail ] || { echo 'thread not found'; exit 1; }\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("CODEX_HOME", "/elsewhere")
	t.Setenv("BASH_ENV", "/nowhere")
	if err := CodexQueue(context.Background(), home, queueConv, "- a line; $(x)"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if want := "[queue]\n[--thread]\n[" + queueConv + "]\n[--message=- a line; $(x)]\nhome=" + home + " at=" + home + " env=none\n"; string(b) != want {
		t.Errorf("codex was run as\n%swant\n%s", b, want)
	}
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	if err := CodexQueue(context.Background(), home, queueConv, "x"); err == nil || !strings.Contains(err.Error(), "thread not found") {
		t.Errorf("a failure: %v", err)
	}
	os.Remove(log)
	if err := CodexQueue(context.Background(), home, "--last", "x"); err == nil {
		t.Error("an id that is not Codex's was taken")
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("codex was run for it")
	}
	if _, terminal, ok := Process([]string{"codex", "queue", "--thread", queueConv}); !ok || terminal {
		t.Error("codex queue is taken for Codex's TUI")
	}
}

// M8 (ADR 0181): a conversation whose last turn a person interrupted, and
// none since, is told from one whose turn ended, was cut or runs.
func TestM8AnInterruptedConversationIsTold(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(b), "\n") + "\n"
	}
	const (
		aborted = `{"timestamp":"2026-12-23T05:34:37.538Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t-2","reason":"interrupted"}}` + "\n"
		began   = `{"timestamp":"2026-12-23T05:34:40.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t-3"}}` + "\n"
		ended   = `{"timestamp":"2026-12-23T05:34:41.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t-3"}}` + "\n"
	)
	two := read("codex-session-rollout-two-turns.jsonl")
	for _, c := range []struct {
		what, file string
		want       bool
	}{
		{"ended", two, false},
		{"cut", read("codex-cut-turn.jsonl"), false},
		{"interrupted", two + aborted, true},
		{"a turn since runs", two + aborted + began, false},
		{"a turn since ended", two + aborted + began + ended, false},
	} {
		f := filepath.Join(t.TempDir(), "c.jsonl")
		os.WriteFile(f, []byte(c.file), 0o600)
		if got := CodexInterrupted(f); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
	if CodexInterrupted("/nowhere") {
		t.Error("no file")
	}
}
