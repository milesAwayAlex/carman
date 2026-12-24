package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// codexDispatcher is a made-up dispatcher for the hook on Codex: it keeps
// every call, and hands one message at the first take of each how named.
type codexDispatcher struct {
	mu    sync.Mutex
	calls []hookCall
	hand  map[string]string // how: the message's body
}

type hookCall struct {
	Path string
	Body map[string]any
}

func (d *codexDispatcher) serve(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, hookCall{Path: r.URL.Path, Body: body})
		if r.URL.Path != "/v1/inbox/take" {
			w.Write([]byte(`{}`))
			return
		}
		how, _ := body["how"].(string)
		word, ok := d.hand[how]
		if !ok {
			w.Write([]byte(`{"messages":[]}`))
			return
		}
		delete(d.hand, how)
		m := message.Message{ID: "m-" + word, From: "owner", To: "session/" + body["session"].(string), Body: word}
		json.NewEncoder(w).Encode(message.Taken{Messages: []message.Message{m}, Text: message.Format([]message.Message{m})})
	}))
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("t"), 0o600)
	t.Setenv("DISPATCHER_URL", srv.URL)
	t.Setenv("DISPATCHER_IDENTITY", token)
	for _, k := range []string{"CMEM_HOOK", "DISPATCHER_HOOK", "DISPATCHER_PLACE", "DISPATCHER_SESSION_KIND", "DISPATCHER_SUPERVISED",
		"CODEX_THREAD_ID", "TASK_ID", "TASK_ATTEMPT", "AGENT_INTERACTIVE", "CLAUDE_CODE_ENTRYPOINT"} {
		t.Setenv(k, "")
	}
	t.Setenv("AGENT_NAME", "worker")
	t.Setenv("DISPATCHER_HARNESS_DIR", t.TempDir())
	t.Setenv("DISPATCHER_SESSION_NAME", "")
}

// since is what was called from the nth call on.
func (d *codexDispatcher) since(n int) []hookCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]hookCall(nil), d.calls[n:]...)
}

func (d *codexDispatcher) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

// codexTurn is a turn's hook inputs as Codex 0.177.4 handed them (recorded
// from a `codex exec` turn against the stand-in, its paths made general):
// SessionStart, UserPromptSubmit, PostToolUse (a shell command), Stop,
// Stop again after the blocked one (stop_hook_active), SessionEnd.
func codexTurn(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open("testdata/codex-hook-turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines [][]byte
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		lines = append(lines, append([]byte(nil), s.Bytes()...))
	}
	return lines
}

func runCodexHook(t *testing.T, input []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := hookCodex(context.Background(), bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// TestR2TheCodexHookCarriesMessagesThroughATurn: `dispatcher hook codex`
// on the inputs of a real Codex turn (ADR 0148, decision 7, slice B2). The
// session is the one its start names (DISPATCHER_HOOK_SESSION), not
// Codex's own id; it is registered at SessionStart (busy, headless, the
// model Codex says) and told how messages reach it; busy at
// UserPromptSubmit; a message that came during the turn is handed after a
// tool call as context in Codex's shape; one waiting at the end of the
// turn is handed as a blocked Stop, whose reason is the message, and the
// session is not idle then; the Stop after it, with nothing waiting, makes
// it idle; SessionEnd ends it.
func TestR2TheCodexHookCarriesMessagesThroughATurn(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{"tool": "MID-TURN-word", "stop": "AT-THE-END-word"}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	turn := codexTurn(t)
	events := []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "Stop", "Stop", "SessionEnd"}
	if len(turn) != len(events) {
		t.Fatalf("the recorded turn has %d inputs, not %d", len(turn), len(events))
	}
	var codexID string
	for i, line := range turn {
		var in codexHookInput
		if err := json.Unmarshal(line, &in); err != nil || in.Event != events[i] {
			t.Fatalf("input %d: %v, event %q, not %s", i, err, in.Event, events[i])
		}
		codexID = in.SessionID
	}
	if codexID == "" || codexID == "sess-1" {
		t.Fatalf("the recorded turn's own id is %q: the test proves nothing", codexID)
	}

	// SessionStart.
	n := d.count()
	out := runCodexHook(t, turn[0])
	calls := d.since(n)
	if len(calls) != 2 || calls[0].Path != "/v1/sessions" || calls[1].Path != "/v1/inbox/take" {
		t.Fatalf("SessionStart called %v", calls)
	}
	reg := calls[0].Body
	if reg["session"] != "sess-1" || reg["state"] != message.Busy || reg["kind"] != "headless" || reg["model"] != "gpt-5.6-luna" || reg["resumed"] == true {
		t.Errorf("registered as %v", reg)
	}
	if calls[1].Body["how"] != "start" {
		t.Errorf("at the start took %v", calls[1].Body)
	}
	said := harness.Codex.HookText("SessionStart", []byte(out))
	if !strings.Contains(said, "You are session/sess-1, of agent worker") || !strings.Contains(said, "dispatcher send") ||
		!strings.Contains(said, "clone or enter a repository") {
		t.Errorf("SessionStart said: %s", out)
	}
	if strings.Contains(out, codexID) {
		t.Errorf("the session was told Codex's own id: %s", out)
	}

	// UserPromptSubmit: busy, and nothing waits.
	n = d.count()
	out = runCodexHook(t, turn[1])
	calls = d.since(n)
	if len(calls) != 2 || calls[0].Body["how"] != "prompt" || calls[1].Body["state"] != message.Busy {
		t.Errorf("UserPromptSubmit called %v", calls)
	}
	if out != "" {
		t.Errorf("UserPromptSubmit with nothing waiting said %q", out)
	}

	// PostToolUse: what came during the turn.
	n = d.count()
	out = runCodexHook(t, turn[2])
	calls = d.since(n)
	if len(calls) != 1 || calls[0].Body["how"] != "tool" || calls[0].Body["session"] != "sess-1" {
		t.Errorf("PostToolUse called %v", calls)
	}
	var shape struct {
		Out struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(out), &shape) != nil || shape.Out.Event != "PostToolUse" || !strings.Contains(shape.Out.Context, "MID-TURN-word") {
		t.Errorf("PostToolUse said %q, not the message as added context", out)
	}

	// Stop: what waits at the end, as a blocked Stop; not idle.
	n = d.count()
	out = runCodexHook(t, turn[3])
	calls = d.since(n)
	if len(calls) != 1 || calls[0].Body["how"] != "stop" {
		t.Errorf("the first Stop called %v (it must not say idle: the turn goes on)", calls)
	}
	var block struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if json.Unmarshal([]byte(out), &block) != nil || block.Decision != "block" || !strings.Contains(block.Reason, "AT-THE-END-word") {
		t.Errorf("the first Stop said %q, not a block whose reason is the message", out)
	}

	// The Stop after it (stop_hook_active): nothing waits; idle.
	n = d.count()
	out = runCodexHook(t, turn[4])
	calls = d.since(n)
	if len(calls) != 2 || calls[0].Body["how"] != "stop" || calls[1].Path != "/v1/sessions" || calls[1].Body["state"] != message.Idle {
		t.Errorf("the second Stop called %v", calls)
	}
	if out != "" {
		t.Errorf("the second Stop, with nothing waiting, said %q: Codex would go on", out)
	}

	// SessionEnd.
	n = d.count()
	out = runCodexHook(t, turn[5])
	calls = d.since(n)
	if len(calls) != 1 || calls[0].Body["state"] != message.Ended || calls[0].Body["session"] != "sess-1" || out != "" {
		t.Errorf("SessionEnd called %v, said %q", calls, out)
	}
}

// TestR2TheCodexHookSessionIsTheStartsAndNoParentsOfANestedCodex: the
// session is the one the start names; Codex's own id where it names none
// (a Codex someone started by hand, as the first harness's own id is
// then); and a Codex started by a command of a session on Codex, which
// carries its parent's CODEX_THREAD_ID and not its own, is never its
// parent's session, whatever it inherited.
func TestR2TheCodexHookSessionIsTheStartsAndNoParentsOfANestedCodex(t *testing.T) {
	for _, c := range []struct {
		given, thread, want string
	}{
		{"sess-1", "", "sess-1"},
		{" sess-1\n", "", "sess-1"},
		{"sess-1", "codex-own", "sess-1"},
		{"sess-1", "codex-parent", "codex-own"},
		{"", "", "codex-own"},
		{"", "codex-parent", "codex-own"},
	} {
		env := map[string]string{codexHookSession: c.given, "CODEX_THREAD_ID": c.thread}
		if got, _ := codexSession("codex-own", func(k string) string { return env[k] }); got != c.want {
			t.Errorf("given %q, CODEX_THREAD_ID %q: session %q, not %q", c.given, c.thread, got, c.want)
		}
	}
	// End to end: a nested Codex's hook takes nothing of its parent's.
	d := &codexDispatcher{hand: map[string]string{"tool": "FOR-THE-PARENT"}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-parent")
	t.Setenv("CODEX_THREAD_ID", "the-parents-codex-id")
	runCodexHook(t, codexTurn(t)[2])
	calls := d.since(0)
	if len(calls) == 0 {
		t.Fatal("the nested Codex's hook called nothing: the test proves nothing")
	}
	for _, c := range calls {
		if c.Body["session"] == "sess-parent" {
			t.Errorf("a nested Codex's hook asked as its parent's session: %v", c)
		}
	}
}

// TestR2TheCodexHookLeavesASubagentsCallAlone: Codex's own subagents share
// the session's id and come to UserPromptSubmit and PostToolUse with an
// agent_id; what waits is not handed into their conversation, which is not
// the session's, nor is the session said busy for them.
func TestR2TheCodexHookLeavesASubagentsCallAlone(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{"tool": "FOR-THE-SESSION", "prompt": "FOR-THE-SESSION"}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	for _, i := range []int{1, 2} {
		var in map[string]any
		json.Unmarshal(codexTurn(t)[i], &in)
		in["agent_id"] = "agent-7"
		in["agent_type"] = "worker"
		b, _ := json.Marshal(in)
		if out := runCodexHook(t, b); out != "" || d.count() != 0 {
			t.Errorf("a subagent's %v: said %q, called %v", in["hook_event_name"], out, d.since(0))
		}
	}
	// The session's own next call takes it.
	if out := runCodexHook(t, codexTurn(t)[2]); !strings.Contains(out, "FOR-THE-SESSION") {
		t.Errorf("the session's own call after it said %q", out)
	}
}

// TestR2TheCodexHookIsQuietWhereThereIsNoSessionToMessage: with
// CMEM_HOOK=off (a Codex child-harness starts) or DISPATCHER_HOOK=off, or
// in a pod with no token of its own, it calls nothing and says nothing; a
// supervised session's end is idle, not ended (its pod goes on); a
// dispatcher that refuses every call fails nothing and blocks no Stop.
func TestR2TheCodexHookIsQuietWhereThereIsNoSessionToMessage(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	turn := codexTurn(t)
	for _, off := range []string{"CMEM_HOOK", "DISPATCHER_HOOK"} {
		t.Setenv(off, "off")
		for _, line := range turn {
			if out := runCodexHook(t, line); out != "" {
				t.Errorf("%s=off: said %q", off, out)
			}
		}
		t.Setenv(off, "")
	}
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(t.TempDir(), "none"))
	for _, line := range turn {
		runCodexHook(t, line)
	}
	if n := d.count(); n != 0 {
		t.Errorf("called the dispatcher %d times where there is no session to message: %v", n, d.since(0))
	}

	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	t.Setenv("DISPATCHER_SUPERVISED", "1")
	runCodexHook(t, turn[5])
	if calls := d.since(0); len(calls) != 1 || calls[0].Body["state"] != message.Idle {
		t.Errorf("a supervised session's end: %v", calls)
	}

	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		http.Error(w, `{"error":"no"}`, http.StatusForbidden)
	}))
	defer refusing.Close()
	t.Setenv("DISPATCHER_URL", refusing.URL)
	t.Setenv("DISPATCHER_SUPERVISED", "")
	for _, line := range turn {
		if out := runCodexHook(t, line); out != "" {
			t.Errorf("against a dispatcher that refuses: said %q", out)
		}
	}
}

// TestR2DispatcherHookCodexIsCodexsAndTheRestTheFirstHarnesss: `dispatcher
// hook codex` runs the hook on Codex; `dispatcher hook claude-code`, as the
// first harness's settings name it, runs that harness's, unchanged.
func TestR2DispatcherHookCodexIsCodexsAndTheRestTheFirstHarnesss(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{"tool": "A-MESSAGE"}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	call := func(word string) string {
		r, w, _ := os.Pipe()
		w.Write(codexTurn(t)[2])
		w.Close()
		outR, outW, _ := os.Pipe()
		oldIn, oldOut := os.Stdin, os.Stdout
		os.Stdin, os.Stdout = r, outW
		err := run(context.Background(), []string{"hook", word})
		os.Stdin, os.Stdout = oldIn, oldOut
		outW.Close()
		b, _ := io.ReadAll(outR)
		if err != nil {
			t.Fatalf("dispatcher hook %s: %v", word, err)
		}
		return string(b)
	}
	out := call("codex")
	if calls := d.since(0); len(calls) != 1 || calls[0].Body["session"] != "sess-1" || !strings.Contains(out, "A-MESSAGE") {
		t.Errorf("dispatcher hook codex: called %v, said %q", calls, out)
	}
	// The first harness's hook knows nothing of the start's variable: its
	// session is its harness's own id.
	d.hand["tool"] = "ANOTHER"
	n := d.count()
	call("claude-code")
	calls := d.since(n)
	if len(calls) == 0 || calls[len(calls)-1].Body["session"] == "sess-1" {
		t.Errorf("dispatcher hook claude-code: called %v", calls)
	}
}

// TestR2ACommandOfACodexSessionKnowsItsSession: a command run by Codex
// names the session its start gave (DISPATCHER_SESSION), else Codex's own
// id, which Codex gives its commands (CODEX_THREAD_ID) and the hook
// registered; the first harness's variables come first, as before.
func TestR2ACommandOfACodexSessionKnowsItsSession(t *testing.T) {
	t.Setenv("DISPATCHER_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "codex-own")
	if got := session(map[string][]string{}); got != "codex-own" {
		t.Errorf("with only Codex's variable: %q", got)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "from-harness")
	if got := session(map[string][]string{}); got != "from-harness" {
		t.Errorf("with the first harness's variable too: %q", got)
	}
	t.Setenv("DISPATCHER_SESSION", "from-start")
	if got := session(map[string][]string{}); got != "from-start" {
		t.Errorf("with the start's variable: %q", got)
	}
}

// TestR2TheImageRunsTheDispatchersHookOnCodex: the image's managed hooks
// (deploy/agent/codex-hooks.json) run `dispatcher hook codex` at the six
// events it answers (PostCompact since slice B3b): after every tool call (no matcher), with nothing it
// adds cut (additionalContextLimit 0: a message is never shortened), and
// at SessionEnd within the three seconds Codex allows there; and the
// image's managed settings keep the start's variable out of the commands
// Codex runs.
func TestR2TheImageRunsTheDispatchersHookOnCodex(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/agent/codex-hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher *string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
				Limit   *int   `json:"additionalContextLimit"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for event, groups := range doc.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Command != "dispatcher hook codex" {
					continue
				}
				found[event] = true
				if g.Matcher != nil {
					t.Errorf("%s: the dispatcher's hook has a matcher %q: it must run after every tool", event, *g.Matcher)
				}
				if h.Type != "command" || h.Timeout <= 0 {
					t.Errorf("%s: %+v", event, h)
				}
				if event == "SessionEnd" && h.Timeout > 3 {
					t.Errorf("SessionEnd: a timeout of %ds, above the three Codex allows", h.Timeout)
				}
				// The hook keeps within 4 seconds (2 at SessionEnd), and Codex
				// kills it at its timeout: it must leave the process's start
				// a second.
				if limit := map[bool]int{true: 3, false: 5}[event == "SessionEnd"]; h.Timeout < limit {
					t.Errorf("%s: a timeout of %ds, under the %ds the hook's own deadline needs", event, h.Timeout, limit)
				}
				if event != "Stop" && event != "SessionEnd" && event != "PostCompact" && (h.Limit == nil || *h.Limit != 0) {
					t.Errorf("%s: what the hook adds may be cut (additionalContextLimit not 0)", event)
				}
			}
		}
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "Stop", "PostCompact", "SessionEnd"} {
		if !found[event] {
			t.Errorf("the image's hooks do not run the dispatcher's at %s", event)
		}
	}
	managed, err := os.ReadFile("../../deploy/agent/codex-managed-config.toml")
	if err != nil {
		t.Fatal(err)
	}
	policy := regexp.MustCompile(`(?m)^\[shell_environment_policy\]\n(?:#.*\n|\s*\n)*exclude = \["` + codexHookSession + `"\]$`)
	if !policy.Match(managed) {
		t.Errorf("the managed settings do not keep %s out of Codex's commands ([shell_environment_policy] exclude)", codexHookSession)
	}
}

// TestR2ALongMessageAtCodexsStopSaysWhereItIsWhole: Codex gives a blocked
// Stop's reason past about 2,500 tokens as its head and tail; a long one
// ends saying how each message is read whole, which the tail keeps.
func TestR2ALongMessageAtCodexsStopSaysWhereItIsWhole(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{"stop": strings.Repeat("long ", 3000)}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	var block struct {
		Reason string `json:"reason"`
	}
	json.Unmarshal([]byte(runCodexHook(t, codexTurn(t)[3])), &block)
	if !strings.HasSuffix(block.Reason, "`dispatcher message ID --body` gives each whole: m-"+strings.Repeat("long ", 3000)+".)") {
		t.Errorf("a long reason ends %q", block.Reason[max(0, len(block.Reason)-200):])
	}
	d.hand["stop"] = "short"
	json.Unmarshal([]byte(runCodexHook(t, codexTurn(t)[3])), &block)
	if strings.Contains(block.Reason, "--body") {
		t.Errorf("a short reason says how to read it whole: %q", block.Reason)
	}
}

// TestR2ACodexTurnThatGoesOnAfterStopIsBusyAgain: Codex runs every Stop
// hook at once and goes on if any blocks; when the memory's blocks and the
// dispatcher's had nothing, the session was said idle, and its first tool
// call after says busy again (once). A turn's prompt starts afresh.
func TestR2ACodexTurnThatGoesOnAfterStopIsBusyAgain(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	turn := codexTurn(t)
	states := func(from int) (out []any) {
		for _, c := range d.since(from) {
			if c.Path == "/v1/sessions" {
				out = append(out, c.Body["state"])
			}
		}
		return out
	}
	runCodexHook(t, turn[4]) // Stop, nothing waiting: idle
	n := d.count()
	runCodexHook(t, turn[2]) // the turn goes on: a tool call
	runCodexHook(t, turn[2])
	if got := states(n); len(got) != 1 || got[0] != message.Busy {
		t.Errorf("the tool calls after an idle Stop said %v, not busy once", got)
	}
	runCodexHook(t, turn[4])
	runCodexHook(t, turn[1]) // a new turn
	n = d.count()
	runCodexHook(t, turn[2])
	if got := states(n); len(got) != 0 {
		t.Errorf("a tool call of a turn its prompt began said %v", got)
	}
}

// TestR2ACodexSessionStartAfterACompactionKeepsItsState: Codex's
// SessionStart after a compaction tells the dispatcher it compacted and
// leaves its state as it was, as the first harness's does (counting it is
// slice B3b's).
func TestR2ACodexSessionStartAfterACompactionKeepsItsState(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	var in map[string]any
	json.Unmarshal(codexTurn(t)[0], &in)
	in["source"] = "compact"
	b, _ := json.Marshal(in)
	runCodexHook(t, b)
	reg := d.since(0)[0].Body
	if _, has := reg["state"]; (has && reg["state"] != "") || reg["compacted"] != message.CompactStart {
		t.Errorf("after a compaction registered %v", reg)
	}
}

// TestR2ACodexHookKeepsWithinItsTime: a dispatcher that answers after the
// hook's deadline costs the hook no more than it (under Codex's 5 seconds),
// and it says nothing; a busy it could not say at the prompt is said at
// the first tool call.
func TestR2ACodexHookKeepsWithinItsTime(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	var mu sync.Mutex
	var states []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		wasSlow := slow.Load()
		switch {
		case r.URL.Path == "/v1/sessions" && wasSlow:
			time.Sleep(time.Second)
		case r.URL.Path == "/v1/sessions":
			mu.Lock()
			states = append(states, body["state"])
			mu.Unlock()
		case wasSlow:
			time.Sleep(3500 * time.Millisecond)
		}
		w.Write([]byte(`{"messages":[]}`))
	}))
	defer srv.Close()
	(&codexDispatcher{}).serve(t)
	t.Setenv("DISPATCHER_URL", srv.URL)
	t.Setenv(codexHookSession, "sess-1")
	turn := codexTurn(t)
	began := time.Now()
	if out := runCodexHook(t, turn[1]); out != "" {
		t.Errorf("said %q", out)
	}
	if took := time.Since(began); took > 4500*time.Millisecond {
		t.Errorf("the hook took %s against a slow dispatcher", took)
	}
	slow.Store(false)
	runCodexHook(t, turn[2])
	runCodexHook(t, turn[2])
	mu.Lock()
	defer mu.Unlock()
	if len(states) != 1 || states[0] != message.Busy {
		t.Errorf("after a busy not said at the prompt, the tool calls said %v", states)
	}
}

// TestR2ANestedCodexClaimsNoTask: a Codex a command of another Codex's
// started inherits its parent's TASK_ID; its session is not that task's.
func TestR2ANestedCodexClaimsNoTask(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv("TASK_ID", "t1")
	t.Setenv("TASK_ATTEMPT", "2")
	t.Setenv(codexHookSession, "sess-1")
	runCodexHook(t, codexTurn(t)[0])
	if reg := d.since(0)[0].Body; reg["task"] != "t1" || reg["attempt"] != "2" {
		t.Errorf("a start's own task not said: %v", reg)
	}
	t.Setenv("CODEX_THREAD_ID", "the-parents-codex-id")
	n := d.count()
	runCodexHook(t, codexTurn(t)[0])
	if reg := d.since(n)[0].Body; reg["task"] != nil || reg["attempt"] != nil {
		t.Errorf("a nested Codex claimed its parent's task: %v", reg)
	}
}

// TestR2TheCodexHookAtThePlatformsLine: the line the platform queued or
// typed for a message that waits (ADR 0181) is not typing (ADR 0127): the
// hook takes what waits as a wake, then at the prompt as the harness's own,
// and the turn goes on with both. Where nothing waits any more (a turn
// before the line took the message) the line is refused, with why, and the
// session is not said busy. Where the dispatcher does not answer, the turn
// goes on. A person's words are taken as before.
func TestR2TheCodexHookAtThePlatformsLine(t *testing.T) {
	// A headless Codex running go test is not the fixture's harness.
	old := procRoot
	procRoot = t.TempDir()
	t.Cleanup(func() { procRoot = old })
	t.Setenv("SESSION_SUPERVISOR", "")
	var in map[string]any
	if err := json.Unmarshal(codexTurn(t)[1], &in); err != nil {
		t.Fatal(err)
	}
	at := func(prompt string) []byte {
		in["prompt"] = prompt
		b, _ := json.Marshal(in)
		return b
	}
	line := message.WakeLine([]string{"aide/plan"})
	hows := func(calls []hookCall) (out []string) {
		for _, c := range calls {
			if c.Path == "/v1/inbox/take" {
				out = append(out, c.Body["how"].(string))
			} else {
				out = append(out, "says "+c.Body["state"].(string))
			}
		}
		return out
	}
	d := &codexDispatcher{hand: map[string]string{"wake": "THE-MESSAGE", message.TakeHarness: "ONE-MORE"}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	out := runCodexHook(t, at(line))
	if text := harness.Codex.HookText("UserPromptSubmit", []byte(out)); !strings.Contains(text, "THE-MESSAGE") || !strings.Contains(text, "ONE-MORE") || strings.Contains(out, "block") {
		t.Errorf("the turn is given %q", out)
	}
	if got := strings.Join(hows(d.since(0)), ", "); got != "wake, harness, says busy" {
		t.Errorf("taken as: %s", got)
	}
	// Nothing waits any more; the session's Stop had said it idle.
	os.MkdirAll(harnessDir(), 0o700)
	os.WriteFile(codexIdleFile("sess-1"), nil, 0o600)
	n := d.count()
	out = runCodexHook(t, at(line))
	var said map[string]string
	if json.Unmarshal([]byte(out), &said) != nil || said["decision"] != "block" || said["reason"] != message.WakeTaken {
		t.Errorf("a line whose message was taken is not refused: %q", out)
	}
	if got := strings.Join(hows(d.since(n)), ", "); got != "wake" {
		t.Errorf("a refused line: %s", got)
	}
	// In a headless turn (a line left in the queue, come to as its Codex
	// ends) it is refused with nothing taken.
	n = d.count()
	t.Setenv("DISPATCHER_SESSION_KIND", "headless")
	out = runCodexHook(t, at(line))
	if json.Unmarshal([]byte(out), &said) != nil || said["decision"] != "block" || said["reason"] != message.WakeHeadless || d.count() != n {
		t.Errorf("in a headless turn: %q, asked %v", out, hows(d.since(n)))
	}
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	// A person's words, the same line within them too.
	n = d.count()
	if out = runCodexHook(t, at("what is this: "+line)); strings.Contains(out, "block") {
		t.Errorf("a person's words are refused: %q", out)
	}
	if got := strings.Join(hows(d.since(n)), ", "); got != "prompt, says busy" {
		t.Errorf("a person's words: %s", got)
	}
	// The dispatcher does not answer: the turn goes on, its Stop asks.
	t.Setenv("DISPATCHER_URL", "http://127.0.0.1:9")
	if out = runCodexHook(t, at(line)); strings.Contains(out, "block") {
		t.Errorf("with no dispatcher the line is refused: %q", out)
	}
}
