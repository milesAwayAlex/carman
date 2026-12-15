package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"carman/internal/dispatch/api"
)

const turnTiers = `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"xhigh","harness":"codex"}}`

// TestM8AMessageRunsHarnessIsItsTiersOrItsConversations (ADR 0148,
// decisions 1 and 11): a run for a message is on the tier's harness it
// was asked for (a queue item's); on the first harness where it names a
// model; else on its conversation's, where one is kept; else on its
// entry's tier's. On Codex it is held as a job's run is: refused, with
// the reason, under a deny rule, for a restricted agent, in auto not
// released.
func TestM8AMessageRunsHarnessIsItsTiersOrItsConversations(t *testing.T) {
	kept := t.TempDir()
	os.MkdirAll(filepath.Join(kept, "codex"), 0o755)
	os.MkdirAll(filepath.Join(kept, "-work"), 0o755)
	codexSession, claudeSession := "11111111-0000-4000-8000-000000000000", "22222222-0000-4000-8000-000000000000"
	os.WriteFile(filepath.Join(kept, "codex", codexSession+".thread"), []byte("01a2784c-1e6a-7dc0-8351-3607ab0fadef\n"), 0o644)
	os.WriteFile(filepath.Join(kept, "-work", claudeSession+".jsonl"), []byte("{}\n"), 0o644)
	base := map[string]string{"AGENT_TIERS": turnTiers, "AGENT_CONVERSATIONS": kept, "CMEM_ROUTINE_TOOLS": "all", "AGENT_EFFECTIVE_MODE": "bypassPermissions"}
	for _, c := range []struct {
		session string
		env     map[string]string
		want    string
		why     string
	}{
		{"", map[string]string{"AGENT_TIER": "work"}, "claude", ""},
		{"", map[string]string{"AGENT_TIER": "work-codex"}, "codex", ""},
		{"", map[string]string{"AGENT_TIER": "work", "TASK_TIER": "work-codex"}, "codex", ""},
		{"", map[string]string{"AGENT_TIER": "work-codex", "TASK_MODEL": "claude-opus-5-5"}, "claude", ""},
		{codexSession, map[string]string{"AGENT_TIER": "work"}, "codex", ""},
		{claudeSession, map[string]string{"AGENT_TIER": "work-codex"}, "claude", ""},
		{claudeSession, map[string]string{"TASK_TIER": "work-codex"}, "codex", ""},
		{"", map[string]string{"AGENT_TIER": "work-codex", "AGENT_DENIED_TOOLS": "WebFetch"}, "refused", "under a deny rule that Codex cannot be held to"},
		// A restricted agent (slice C4): held by the managed hook, where
		// root's file of the pod's rules says what it may do; here there is
		// none.
		{"", map[string]string{"AGENT_TIER": "work-codex", "CMEM_ROUTINE_TOOLS": "memory", "AGENT_EFFECTIVE_MODE": "dontAsk"}, "refused", "held to what its tools name"},
		{"", map[string]string{"AGENT_TIER": "work-codex", "AGENT_EFFECTIVE_MODE": "auto"}, "refused", "auto mode needs"},
		{"", map[string]string{"AGENT_TIER": "work-codex", "AGENT_TIERS": ""}, "claude", ""},
	} {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for k, v := range c.env {
			env[k] = v
		}
		args := []string{"turn", "--which"}
		if c.session != "" {
			args = append(args, "--session", c.session)
		}
		out, stderr, code := (shell{t, env}).run("", args...)
		if code != 0 || strings.TrimSpace(out) != c.want || !strings.Contains(stderr, c.why) {
			t.Errorf("%s %v: exit %d, %q (%s), want %s", c.session, c.env, code, out, stderr, c.want)
		}
	}
}

// fakeDispatcher puts a made-up `dispatcher` first on PATH: `take` prints
// the message's text, `answer` keeps what it was given; every call is
// kept in DIR/calls with the session it was made as.
func fakeDispatcher(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "text"), []byte(text), 0o644)
	script := `#!/bin/sh
d="` + dir + `"
echo "$DISPATCHER_SESSION $*" >> "$d/calls"
case "$1" in
take) cat "$d/text" ;;
answer) cat > "$d/answer.$2" ;;
esac
`
	os.WriteFile(filepath.Join(dir, "dispatcher"), []byte(script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

// TestM8AMessageRunOnCodex (ADR 0148, decision 11): a run for a message on
// Codex takes the message as its session, runs a turn of `codex exec` on
// it with the session named to the hook (DISPATCHER_HOOK_SESSION), keeps
// the conversation Codex made for that session, records its use (the
// harness codex, the tier) and sends its last words as the answer; the
// next message to the session goes on in that conversation, its use the
// conversation's growth alone, in the conversation's directory and with
// its scope; one refused, or whose start cannot be made, is answered with
// why and starts nothing; and a session whose conversation is open
// elsewhere is left to it.
func TestM8AMessageRunOnCodex(t *testing.T) {
	turnWait = 0
	var emitted []runUsage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		var u runUsage
		if e.Type == "run.usage" && json.Unmarshal(e.Data, &u) == nil {
			emitted = append(emitted, u)
		}
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	codex := fakeCodex(t)
	disp := fakeDispatcher(t, "Look at the build.\n")
	kept, home, work := t.TempDir(), t.TempDir(), t.TempDir()
	// What codex is started with is the process's environment.
	t.Setenv("CODEX_HOME", home)
	thread := "01a2784c-1e6a-7dc0-8351-3607ab0fadef"
	os.WriteFile(filepath.Join(codex, "stream.1"), codexStream(t, "plain"), 0o644)
	rollout := `{"type":"session_meta","payload":{"id":"` + thread + `","cwd":"` + work + `"}}
{"type":"turn_context","payload":{"model":"gpt-6.3-astra"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":8011,"cached_input_tokens":0,"output_tokens":5}}}}
`
	os.WriteFile(filepath.Join(codex, "rollout.1"), []byte(rollout), 0o644)
	os.WriteFile(filepath.Join(codex, "rollout.1.name"), []byte("rollout-2026-12-15T06-03-04-"+thread+".jsonl"), 0o644)
	os.WriteFile(filepath.Join(codex, "stream.2"), codexStream(t, "res"), 0o644)
	env := map[string]string{"AGENT_TIERS": turnTiers, "AGENT_TIER": "work-codex", "AGENT_CONVERSATIONS": kept, "CODEX_HOME": home, "AGENT_NAME": "builder",
		"CMEM_ROUTINE_TOOLS": "all", "AGENT_EFFECTIVE_MODE": "bypassPermissions", "DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token",
		"TASK_SCOPE": "repo:github.com/acme/web", "TASK_KIND": "review"}
	session := "33333333-0000-4000-8000-000000000000"
	out, stderr, code := (shell{t, env}).run("", "turn", "--message", "m1", "--session", session)
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	args, _ := os.ReadFile(filepath.Join(codex, "args"))
	seen, _ := os.ReadFile(filepath.Join(codex, "env"))
	stdin, _ := os.ReadFile(filepath.Join(codex, "stdin"))
	if !strings.HasPrefix(string(args), "exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox -m gpt-6.3-astra -c model_reasoning_effort=\"xhigh\" -\n") ||
		!strings.Contains(string(seen), "TZ=UTC hook="+session+" session="+session+" scope=repo:github.com/acme/web") ||
		!strings.Contains(string(stdin), "Look at the build.") || !strings.Contains(string(stdin), "not here: this installation keeps its jobs' conversations and this one was not found") {
		t.Fatalf("codex: %q %q %q", args, seen, stdin)
	}
	if b, _ := os.ReadFile(filepath.Join(kept, "codex", session+".thread")); strings.TrimSpace(string(b)) != thread {
		t.Fatalf("the conversation kept for the session: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(kept, "codex", session+".scope")); strings.TrimSpace(string(b)) != "repo:github.com/acme/web" {
		t.Fatalf("its scope: %q", b)
	}
	calls, _ := os.ReadFile(filepath.Join(disp, "calls"))
	answer, _ := os.ReadFile(filepath.Join(disp, "answer.m1"))
	if !strings.Contains(string(calls), session+" take --message m1 --how start") || !strings.Contains(string(calls), session+" answer m1 -\n") ||
		!strings.HasPrefix(string(answer), "ok") || !strings.Contains(string(answer), "Written without the conversation") {
		t.Fatalf("the dispatcher: %q, answered %q", calls, answer)
	}
	if len(emitted) != 1 || emitted[0].HarnessName != "codex" || emitted[0].Routine != "message" || emitted[0].Message != "m1" || emitted[0].Kind != "review" ||
		emitted[0].Tokens["input_tokens"] != 8011 || emitted[0].TierAsked != "work-codex" || emitted[0].TierAnswered != "work-codex" || emitted[0].Outcome != "done" {
		t.Fatalf("the run's record: %+v", emitted)
	}

	// The next message: the same conversation, its directory and scope,
	// the use since.
	emitted = nil
	delete(env, "TASK_SCOPE")
	if out, stderr, code := (shell{t, env}).run("", "turn", "--message", "m2", "--session", session); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	args, _ = os.ReadFile(filepath.Join(codex, "args"))
	seen, _ = os.ReadFile(filepath.Join(codex, "env"))
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	envs := strings.Split(strings.TrimSpace(string(seen)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[1], "resume "+thread+" -") || !strings.Contains(envs[1], "scope=repo:github.com/acme/web pwd="+work) {
		t.Fatalf("the next message: %q %q", lines, envs)
	}
	if len(emitted) != 1 || emitted[0].Tokens["input_tokens"] != 16169-8011 || emitted[0].Tokens["output_tokens"] != 5 {
		t.Fatalf("the next run's record: %+v", emitted)
	}

	// Refused: answered with why, nothing started.
	env["AGENT_DENIED_TOOLS"] = "WebFetch"
	_, _, code = (shell{t, env}).run("", "turn", "--message", "m3")
	answer, _ = os.ReadFile(filepath.Join(disp, "answer.m3"))
	calls, _ = os.ReadFile(filepath.Join(disp, "calls"))
	if c, _ := os.ReadFile(filepath.Join(codex, "calls")); code == 0 || strings.TrimSpace(string(c)) != "2" ||
		!strings.Contains(string(answer), "under a deny rule that Codex cannot be held to") || !strings.Contains(string(calls), "answer m3 - --failed") {
		t.Fatalf("refused: exit %d, %s codex calls, answered %q", code, c, answer)
	}
	delete(env, "AGENT_DENIED_TOOLS")

	// A start that cannot be made (an effort Codex does not take) is
	// answered as refused, not left taken with no answer.
	env["TASK_EFFORT"] = "maximal"
	_, _, code = (shell{t, env}).run("", "turn", "--message", "m5")
	answer, _ = os.ReadFile(filepath.Join(disp, "answer.m5"))
	calls, _ = os.ReadFile(filepath.Join(disp, "calls"))
	if c, _ := os.ReadFile(filepath.Join(codex, "calls")); code == 0 || strings.TrimSpace(string(c)) != "2" ||
		!strings.Contains(string(answer), "could not be made") || !strings.Contains(string(calls), "answer m5 - --failed") {
		t.Fatalf("a start not made: exit %d, %s codex calls, answered %q", code, c, answer)
	}
	delete(env, "TASK_EFFORT")

	// Open elsewhere: left to it, the message not taken.
	lock, err := os.OpenFile(filepath.Join(kept, "codex", session+".lock"), os.O_RDWR, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = (shell{t, env}).run("", "turn", "--message", "m4", "--session", session)
	calls, _ = os.ReadFile(filepath.Join(disp, "calls"))
	if code != 3 || !strings.Contains(stderr, "is open already") || strings.Contains(string(calls), "m4") {
		t.Fatalf("open elsewhere: exit %d %s %q", code, stderr, calls)
	}
}
