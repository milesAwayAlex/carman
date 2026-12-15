package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M8, ADR 0148 (B3b): the stand-in answers Codex's remote compaction (core's
// compact_remote_v2: a responses request whose input ends with a
// compaction_trigger) with a compaction item, the summary the conversation
// goes on from, in the clear: how many tools the script has had and their
// results, and the when-lines. Codex keeps the messages from the user (the
// script among them) and puts the summary after them, so a turn compacted
// in its middle goes on with the script's next tool, and its results are
// told whole. Codex 0.177.4 completed both a compaction asked of its
// app-server and automatic ones in a `codex exec` turn against it, each
// with PostCompact.
func TestM8_TheStandInAnswersCodexsCompaction(t *testing.T) {
	stand := newStandIn("")
	srv := httptest.NewServer(stand)
	t.Cleanup(srv.Close)
	offered := []any{map[string]any{"type": "function", "name": "exec_command"}}
	ask := func(stream bool, input ...any) codexTurnRead {
		t.Helper()
		resp, raw := codexAsk(t, srv.URL, "", map[string]any{"model": "m", "stream": stream, "input": input, "tools": offered})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
		if !stream {
			var whole struct {
				Output []map[string]any `json:"output"`
			}
			if err := json.Unmarshal(raw, &whole); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			return codexTurnRead{items: whole.Output, completed: true}
		}
		return codexRead(t, strings.NewReader(string(raw)))
	}
	env := codexUser("<environment_context/>")
	first := codexUser("Begin.\nstand-in: use Bash {\"command\":\"echo one\"}\nstand-in: use Bash {\"command\":\"echo two\"}\nstand-in: tell results\nstand-in: when \"AGAIN\" use Bash {\"command\":\"echo later\"}")
	got := ask(true, env, first)
	call := got.items[0]
	out := map[string]any{"type": "function_call_output", "call_id": call["call_id"], "output": "Output:\none"}
	trigger := map[string]any{"type": "compaction_trigger"}
	for _, stream := range []bool{true, false} {
		got = ask(stream, env, first, call, out, trigger)
		if !got.completed || len(got.items) != 1 || got.items[0]["type"] != "compaction" {
			t.Fatalf("stream %v: a compaction's answer %+v", stream, got.items)
		}
	}
	summary, _ := got.items[0]["encrypted_content"].(string)
	for _, want := range []string{"stand-in: asked 1", "stand-in: result Output: one", `stand-in: when "AGAIN" use Bash {"command":"echo later"}`} {
		if !strings.Contains(summary, want+"\n") && !strings.HasSuffix(summary, want) {
			t.Errorf("the summary %q lacks %q", summary, want)
		}
	}
	// After it, as Codex sends it: its context, the messages from the user
	// it kept, the compaction.
	compacted := map[string]any{"type": "compaction", "encrypted_content": summary}
	got = ask(true, env, first, compacted)
	if len(got.items) != 1 || got.items[0]["type"] != "function_call" || got.items[0]["arguments"] != `{"cmd":"echo two"}` {
		t.Fatalf("after the compaction, the script's next tool: %+v", got.items)
	}
	call2 := got.items[0]
	out2 := map[string]any{"type": "function_call_output", "call_id": call2["call_id"], "output": "Output:\ntwo"}
	got = ask(true, env, first, compacted, call2, out2)
	if text := got.items[0]["content"].([]any)[0].(map[string]any)["text"]; text != "result 1: Output: one\nresult 2: Output: two" {
		t.Errorf("the results told after a compaction: %q", text)
	}
	got = ask(true, env, first, compacted, call2, out2, got.items[0], env, codexUser("Go on, AGAIN."))
	if got.items[0]["type"] != "function_call" || got.items[0]["arguments"] != `{"cmd":"echo later"}` {
		t.Errorf("a when-line after a compaction: %+v", got.items)
	}
	r, err := http.Get(srv.URL + "/stand-in/seen")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var seen struct {
		ByAPI       map[string]int `json:"by_api"`
		Compactions map[string]int `json:"compactions"`
	}
	json.NewDecoder(r.Body).Decode(&seen)
	if seen.ByAPI["compaction"] != 2 || seen.Compactions[""] != 2 {
		t.Errorf("seen %+v; want the two compactions counted", seen)
	}
}
