package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// compactingCodex is Codex as a compaction pod drives it: no turn, a
// compaction of the conversation (its app-server's).
type compactingCodex struct {
	fakeCodex
	mu2      sync.Mutex
	compacts []Turn
	fail     error
}

func (h *compactingCodex) Compact(_ context.Context, t Turn) error {
	h.mu2.Lock()
	defer h.mu2.Unlock()
	h.compacts = append(h.compacts, t)
	return h.fail
}

// M8: a pod only to compact, for a session on Codex (ADR 0148, decision
// 8; slice B3b), runs no turn: it compacts the session's conversation
// (Codex's app-server), named by the id on the session's record, for the
// session (whose hook counts it), and ends saying so; one whose
// conversation has not begun has nothing to compact; one that fails ends
// saying why; one no longer asked for (Skip) does nothing.
func TestM8ACompactionPodOnCodexCompactsWithoutATurn(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	s, d, _ := newCodexSupervisor(t, runner.Compact)
	h := &compactingCodex{fakeCodex: fakeCodex{name: conv}}
	s.Harness = h
	d.reply.HarnessConversation = conv
	wait(t, run(t, s), 5*time.Second)
	if len(h.all()) != 0 {
		t.Fatalf("a turn ran: %+v", h.all())
	}
	if len(h.compacts) != 1 || h.compacts[0].Conversation != conv || h.compacts[0].Session != sid || h.compacts[0].Harness != harness.Codex {
		t.Fatalf("compactions %+v", h.compacts)
	}
	if hot := d.reportsOf(runner.KindHot); len(hot) != 1 || hot[0].Reason != "compacted" {
		t.Fatalf("hot: %+v", hot)
	}

	for _, c := range []struct {
		name, conversation, skip string
		fail                     error
		want                     string
		compacted                int
	}{
		{"not begun", "", "", nil, "nothing to compact: the session's conversation on Codex has not begun", 0},
		{"failed", conv, "", errors.New("codex app-server: no answer to the compaction's end in time"), "the compaction failed: codex app-server: no answer", 1},
		{"no longer asked", conv, "done", nil, "nothing to compact: done", 0},
	} {
		s, d, _ := newCodexSupervisor(t, runner.Compact)
		h := &compactingCodex{fakeCodex: fakeCodex{name: conv}, fail: c.fail}
		s.Harness = h
		d.reply.HarnessConversation, d.reply.Skip = c.conversation, c.skip
		done := run(t, s)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the pod did not end", c.name)
		}
		hot := d.reportsOf(runner.KindHot)
		if len(hot) != 1 || !strings.Contains(hot[0].Reason, c.want) || len(h.compacts) != c.compacted || len(h.all()) != 0 {
			t.Errorf("%s: hot %+v, compactions %d, turns %d", c.name, hot, len(h.compacts), len(h.all()))
		}
	}
}

// M8: Exec's compaction on Codex, against a made-up codex that answers as
// Codex 0.177.4's app-server did (the recorded exchange) and keeps what it
// was given: `codex app-server` in the session's directory, CODEX_HOME,
// and the session named to the hook (DISPATCHER_HOOK_SESSION) and the
// commands, so that its PostCompact counts the compaction for the session;
// the four messages of a compaction; its input closed at the end, on which
// it ends. A conversation not under CODEX_HOME is not compacted.
func TestM8ACodexCompactionAgainstAMadeUpAppServer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	bin, home, work, steps := filepath.Join(dir, "bin"), filepath.Join(dir, "codex"), filepath.Join(dir, "work"), filepath.Join(dir, "steps")
	for _, d := range []string{bin, home, work, steps} {
		os.MkdirAll(d, 0o750)
	}
	raw, err := os.ReadFile("../../../harness/testdata/codex-compact/app-server.log")
	if err != nil {
		t.Fatal(err)
	}
	var thread string
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, ">> ") {
			n++
			if i := strings.Index(line, `"thread/compact/start", "params": {"threadId": "`); i >= 0 {
				thread = line[i+48 : i+48+36]
			}
			continue
		}
		f, _ := os.OpenFile(filepath.Join(steps, strconv.Itoa(n)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		f.WriteString(strings.TrimPrefix(line, "<< ") + "\n")
		f.Close()
	}
	if n != 4 || len(thread) != 36 {
		t.Fatalf("the recording: %d messages, thread %q", n, thread)
	}
	fake := `#!/bin/sh
printf '%s\n' "$@" > "` + dir + `/args"
pwd > "` + dir + `/cwd"
env > "` + dir + `/env"
n=0
while IFS= read -r line; do
  n=$((n+1))
  printf '%s\n' "$line" >> "` + dir + `/sent"
  [ ! -f "` + steps + `/$n" ] || cat "` + steps + `/$n"
done
echo closed > "` + dir + `/closed"
`
	os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0o755)
	env := filepath.Join(dir, "agent-env")
	os.WriteFile(env, []byte("export PATH=\""+bin+":$PATH\"\n"), 0o644)
	t.Setenv("CODEX_HOME", home)
	e := &Exec{AgentEnv: env, Dir: dir, Kind: harness.Codex, CompactWithin: 20 * time.Second}
	turn := Turn{Session: sid, Harness: harness.Codex, Conversation: thread, Cwd: work, Name: "t1"}

	if err := e.Compact(context.Background(), turn); err == nil || !strings.Contains(err.Error(), "is not under its CODEX_HOME") {
		t.Fatalf("a conversation not on the volume: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Fatal("codex was started for a conversation not on the volume")
	}
	day := filepath.Join(home, "sessions", "2026", "12", "15")
	os.MkdirAll(day, 0o750)
	os.WriteFile(filepath.Join(day, "rollout-2026-12-15T13-04-56-"+thread+".jsonl"), nil, 0o640)
	if err := e.Compact(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(dir, name)); return string(b) }
	if got := strings.TrimSpace(read("args")); got != "app-server" {
		t.Errorf("arguments %q", got)
	}
	if got := strings.TrimSpace(read("cwd")); got != work {
		t.Errorf("directory %q", got)
	}
	for _, want := range []string{"CODEX_HOME=" + home, "DISPATCHER_HOOK_SESSION=" + sid, "DISPATCHER_SESSION=" + sid, "DISPATCHER_SESSION_NAME=t1", "TZ=UTC"} {
		if !strings.Contains(read("env"), want+"\n") {
			t.Errorf("its environment lacks %s", want)
		}
	}
	sent := strings.Split(strings.TrimSpace(read("sent")), "\n")
	if len(sent) != 4 || !strings.Contains(sent[0], `"initialize"`) || !strings.Contains(sent[3], `"thread/compact/start"`) || !strings.Contains(sent[3], thread) {
		t.Errorf("sent %q", sent)
	}
	if read("closed") == "" {
		t.Error("its input was not closed")
	}
}
