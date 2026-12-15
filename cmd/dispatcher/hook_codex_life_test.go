package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carman/internal/dispatch/lifecycle/supervisor"
)

// The hook on Codex in a session's life (ADR 0148, decision 7; slice B3b):
// compaction counted, and the gate on background work at Stop.

// TestR6_TheCodexHookCountsACompaction: on the inputs Codex 0.177.4 handed
// its hooks (recorded against the stand-in: PostCompact after a compaction
// asked of `codex app-server`, PostCompact after an automatic one in a
// `codex exec` turn, and the SessionStart with source compact that
// followed it), PostCompact says the compaction with its trigger for the
// session the start named (DISPATCHER_HOOK_SESSION, the dispatcher's, not
// Codex's id), changing no state: the record counts it (runner.Compacted,
// from the presence the API is posted). The SessionStart after it says
// CompactStart, which is not counted. A subagent's PostCompact (its
// agent_id; made up from the recorded one) says nothing.
func TestR6_TheCodexHookCountsACompaction(t *testing.T) {
	d := &codexDispatcher{}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	raw, err := os.ReadFile("testdata/codex-hook-compact.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d recorded inputs", len(lines))
	}
	presence := func(line string, alone bool) map[string]any {
		t.Helper()
		n := d.count()
		if out := runCodexHook(t, []byte(line)); alone && out != "" {
			t.Errorf("the hook said %q", out)
		}
		calls := d.since(n)
		if len(calls) == 0 || calls[0].Path != "/v1/sessions" || (alone && len(calls) != 1) {
			t.Fatalf("calls %+v; want a presence first", calls)
		}
		return calls[0].Body
	}
	for i, want := range []string{"manual", "auto"} {
		p := presence(lines[i], true)
		if p["session"] != "sess-1" || p["compacted"] != want || p["state"] != "" {
			t.Errorf("PostCompact (%s) said %v", want, p)
		}
	}
	// It goes on to say how messages reach the session, as at any start.
	if p := presence(lines[2], false); p["session"] != "sess-1" || p["compacted"] != "compact" || p["state"] != "" {
		t.Errorf("the SessionStart after a compaction said %v; want CompactStart, no state", p)
	}
	var sub map[string]any
	json.Unmarshal([]byte(lines[1]), &sub)
	sub["agent_id"] = "01a279cb-f90f-71f2-9820-3952219e8776"
	b, _ := json.Marshal(sub)
	n := d.count()
	if out := runCodexHook(t, b); out != "" || len(d.since(n)) != 0 {
		t.Errorf("a subagent's PostCompact: said %q, called %+v", out, d.since(n))
	}
}

// fakeGate answers the Stop hook's questions as a session's supervisor,
// one answer each, keeping what it was asked.
func fakeGate(t *testing.T, answers ...supervisor.Response) chan supervisor.Request {
	t.Helper()
	dir, err := os.MkdirTemp("", "gate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv("SESSION_SUPERVISOR", sock)
	asked := make(chan supervisor.Request, len(answers)+4)
	go func() {
		for _, a := range answers {
			c, err := l.Accept()
			if err != nil {
				return
			}
			var req supervisor.Request
			json.NewDecoder(c).Decode(&req)
			asked <- req
			json.NewEncoder(c).Encode(a)
			c.Close()
		}
	}()
	return asked
}

// TestR6_TheCodexHookAsksTheGateAtStop: on the Stops of a recorded Codex
// turn that left a command running (Stop, then Stop again after the
// blocked one), with nothing waiting, the hook asks the session's
// supervisor for the dispatcher's session and the conversation's file
// Codex named; the supervisor's refusal is a blocked Stop in Codex's shape,
// its reason the supervisor's, and the session is not said idle; at the
// second, which the supervisor answers by ending what ran, the session is
// idle and the turn ends. A message waiting at Stop is handed before any
// gate is asked.
func TestR6_TheCodexHookAsksTheGateAtStop(t *testing.T) {
	d := &codexDispatcher{hand: map[string]string{}}
	d.serve(t)
	t.Setenv(codexHookSession, "sess-1")
	raw, err := os.ReadFile("testdata/codex-hook-gate.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	stops := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var first struct {
		Event      string `json:"hook_event_name"`
		Transcript string `json:"transcript_path"`
	}
	json.Unmarshal([]byte(stops[0]), &first)
	if len(stops) != 3 || first.Event != "Stop" || first.Transcript == "" {
		t.Fatalf("recorded stops: %d, %+v", len(stops), first)
	}
	asked := fakeGate(t,
		supervisor.Response{Block: true, Reason: "This turn cannot end yet: a background shell of yours (pid 66528): sleep 600"},
		supervisor.Response{Reason: "Ended at the second refusal: a background shell of yours (pid 66528): sleep 600."})
	n := d.count()
	out := runCodexHook(t, []byte(stops[0]))
	var said struct{ Decision, Reason string }
	if json.Unmarshal([]byte(out), &said); said.Decision != "block" || !strings.Contains(said.Reason, "sleep 600") {
		t.Fatalf("the first Stop said %q; want a blocked Stop with the supervisor's reason", out)
	}
	if req := <-asked; req.Op != "gate" || req.Session != "sess-1" || req.Transcript != first.Transcript {
		t.Errorf("the supervisor was asked %+v", req)
	}
	for _, c := range d.since(n) {
		if c.Path == "/v1/sessions" {
			t.Errorf("a refused Stop said %v", c.Body)
		}
	}
	n = d.count()
	if out := runCodexHook(t, []byte(stops[1])); out != "" {
		t.Errorf("the second Stop said %q; want the turn to end", out)
	}
	<-asked
	idle := false
	for _, c := range d.since(n) {
		idle = idle || (c.Path == "/v1/sessions" && c.Body["state"] == "idle")
	}
	if !idle {
		t.Errorf("the session was not said idle at the Stop that ended the turn: %+v", d.since(n))
	}
	// A message waiting: handed, and no gate asked.
	d.mu.Lock()
	d.hand["stop"] = "WAITING-word"
	d.mu.Unlock()
	if out := runCodexHook(t, []byte(stops[2])); !strings.Contains(out, "WAITING-word") {
		t.Errorf("a waiting message at Stop: %q", out)
	}
	select {
	case req := <-asked:
		t.Errorf("the gate was asked with a message to hand: %+v", req)
	default:
	}
}
