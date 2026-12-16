package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"carman/internal/dispatch/lifecycle/runner"
)

// runClaudeHook runs `dispatcher hook` on one input, as the first
// harness runs it, and gives what it said.
func runClaudeHook(t *testing.T, input string) string {
	t.Helper()
	r, w, _ := os.Pipe()
	w.WriteString(input)
	w.Close()
	out, ow, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, ow
	err := hook(context.Background(), map[string][]string{})
	os.Stdin, os.Stdout = oldIn, oldOut
	ow.Close()
	b, _ := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestR2_APodOnlyToCompactTakesNothingForItsSession: in a session's pod
// woken only to compact (ADR 0099; TASK_LIFECYCLE=compact under the
// supervisor), the hooks of either harness register the session as at any
// start but take none of what waits for it, at no event of its one turn:
// nothing of that turn would read it, and the pod ends after it, so a
// message taken there was lost (check-session-life.sh on the first
// harness: the child's end, sent as the compaction began, was marked
// delivered to that pod and never answered, and the wake after it had
// nothing). What waits stays for the session's next pod. In a pod woken
// for work the same start takes and hands it.
func TestR2_APodOnlyToCompactTakesNothingForItsSession(t *testing.T) {
	d := &codexDispatcher{}
	d.serve(t)
	t.Setenv("DISPATCHER_SUPERVISED", "1")
	t.Setenv("DISPATCHER_SESSION_KIND", "headless")
	t.Setenv("SESSION_SUPERVISOR", "")
	t.Setenv(runner.EnvLifecycle, runner.Compact)
	takes := func(n int) int {
		k := 0
		for _, c := range d.since(n) {
			if c.Path == "/v1/inbox/take" {
				k++
			}
		}
		return k
	}
	all := map[string]string{"start": "CHILD-FINISHED", "prompt": "SAID-AT-PROMPT", "tool": "SAID-AT-TOOL", "stop": "SAID-AT-STOP"}
	d.hand = map[string]string{}
	for k, v := range all {
		d.hand[k] = v
	}
	n := d.count()
	var said strings.Builder
	for _, in := range []string{
		`{"session_id":"s1","hook_event_name":"SessionStart","source":"resume","cwd":"/session/work"}`,
		`{"session_id":"s1","hook_event_name":"UserPromptSubmit","prompt":"/compact","cwd":"/session/work"}`,
		`{"session_id":"s1","hook_event_name":"PostToolBatch","cwd":"/session/work"}`,
		`{"session_id":"s1","hook_event_name":"Stop","cwd":"/session/work"}`,
	} {
		said.WriteString(runClaudeHook(t, in))
	}
	if k := takes(n); k != 0 {
		t.Errorf("the first harness's hooks in a pod only to compact took messages %d times: %+v", k, d.since(n))
	}
	for _, w := range all {
		if strings.Contains(said.String(), w) {
			t.Errorf("the first harness was handed %q in a pod only to compact: %s", w, said.String())
		}
	}
	if calls := d.since(n); len(calls) == 0 || calls[0].Path != "/v1/sessions" || calls[0].Body["session"] != "s1" {
		t.Errorf("the session was not registered at its start: %+v", calls)
	}

	// Codex's hook, at the start of its turn, the same.
	t.Setenv(codexHookSession, "sess-1")
	n = d.count()
	if out := runCodexHook(t, codexTurn(t)[0]); strings.Contains(out, "CHILD-FINISHED") {
		t.Errorf("Codex was handed the message in a pod only to compact: %s", out)
	}
	if k := takes(n); k != 0 {
		t.Errorf("Codex's hook in a pod only to compact took messages %d times: %+v", k, d.since(n))
	}

	// Woken for work: the start takes what waits, and hands it.
	t.Setenv(runner.EnvLifecycle, runner.Woken)
	n = d.count()
	out := runClaudeHook(t, `{"session_id":"s1","hook_event_name":"SessionStart","source":"resume","cwd":"/session/work"}`)
	if takes(n) != 1 || !strings.Contains(out, "CHILD-FINISHED") {
		t.Errorf("a pod woken for work: took %d times, said %s", takes(n), out)
	}
}
