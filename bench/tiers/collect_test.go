package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carman/internal/dispatch/limits"
)

// M8 (ADR 0148, E2): a run's record from the trial: the meter's use of its
// sessions and its agent, priced by the table (the second provider's
// models by the prices given), the protocol it followed, its time.
func TestM8CollectRun(t *testing.T) {
	dir := t.TempDir()
	task := `{"id": "t-run", "agent": "bench", "state": "done", "usage": 900, "tree_usage": 1200,
	 "created": "2030-01-01T10:00:00Z", "finished": "2030-01-01T10:30:00Z", "sessions": [{"id": "s-1", "agent": "bench", "tier": "hot"}],
	 "result": {"first": "done", "report": "it is so"},
	 "children": [{"id": "t-child", "agent": "bench", "sessions": ["s-2"]}]}`
	lines := []string{
		`1 2030-01-01T10:01:00Z lifecycle.session.turn s-1 dispatcher {"task":"t-run"}`,
		`2 2030-01-01T10:02:00Z lifecycle.session.turn s-2 dispatcher {"task":"t-child"}`,
		`3 2030-01-01T10:03:00Z session.cut s-1 dispatcher {}`,
		`4 2030-01-01T10:04:00Z lifecycle.task.progress t-run dispatcher {"text":"half"}`,
		`5 2030-01-01T10:05:00Z lifecycle.task.handover t-child dispatcher {}`,
		// The first harness: its records name the dispatcher's sessions.
		`6 2030-01-01T10:10:00Z model.usage bench meter {"agent":"bench","model":"claude-opus-5-5","sessions":["s-1"],"tokens":{"input_tokens":1000000,"output_tokens":100000},"server_tool_use":{"web_search_requests":2,"web_fetch_requests":0}}`,
		// The second: its own conversation's id, the agent's name.
		`7 2030-01-01T10:11:00Z model.usage bench meter {"agent":"bench","provider":"codex","model":"made-up-codex-1","sessions":["c0ffee"],"tokens":{"input_tokens":1000000,"cache_read_input_tokens":1000000,"output_tokens":1000000}}`,
		// Another agent of the trial: not the run's.
		`8 2030-01-01T10:12:00Z model.usage memory meter {"agent":"memory","model":"claude-haiku-5-5","tokens":{"input_tokens":5000000}}`,
		`9 2030-01-01T10:29:00Z lifecycle.task.finished t-run dispatcher {"by":"agent/bench"}`,
	}
	os.WriteFile(filepath.Join(dir, "task.json"), []byte(task), 0o644)
	os.WriteFile(filepath.Join(dir, "log.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	prices := map[string]limits.Price{"made-up-codex-1": {Input: 1, Output: 10, Read: 0.1}}
	r, err := collectRun(Arm{Name: "cx", Harness: "codex", Model: "made-up-codex-1"}, RunCase{ID: "c1"},
		filepath.Join(dir, "task.json"), filepath.Join(dir, "log.txt"), "", 0, 0, prices)
	if err != nil {
		t.Fatal(err)
	}
	opus := limits.Dollars("claude-opus-5-5", map[string]int64{"input_tokens": 1000000, "output_tokens": 100000}, nil)
	if want := opus + 1 + 10 + 0.1; math.Abs(r.Dollars-want) > 1e-9 {
		t.Errorf("dollars %v, want %v (the second provider's by its own price, no other agent's)", r.Dollars, want)
	}
	if r.Tokens["made-up-codex-1"]["output_tokens"] != 1000000 || r.Tokens["claude-haiku-5-5"] != nil {
		t.Errorf("tokens: %v", r.Tokens)
	}
	if r.PriceNote != "" {
		t.Errorf("a price given was noted as missing: %s", r.PriceNote)
	}
	// A model that is not the arm's, and the provider's server tools, are
	// said in the record (review S8, S10).
	if len(r.OtherModels) != 1 || r.OtherModels[0] != "claude-opus-5-5" || r.ServerTools["web_search_requests"] != 2 || len(r.ServerTools) != 1 {
		t.Errorf("other models %v, server tools %v", r.OtherModels, r.ServerTools)
	}
	// Codex's hosted search, which the meter does not count, from the
	// conversation kept (re-review 2).
	conv := filepath.Join(dir, "transcripts", "s-1", ".codex", "sessions")
	os.MkdirAll(conv, 0o755)
	os.WriteFile(filepath.Join(conv, "rollout.jsonl"), []byte(`{"type":"response_item","payload":{"type":"web_search_call","status":"completed"}}`+"\n"+`{"type":"response_item","payload":{"type":"message"}}`+"\n"), 0o644)
	cx, _ := collectRun(Arm{Name: "cx", Harness: "codex", Model: "made-up-codex-1"}, RunCase{ID: "c1"},
		filepath.Join(dir, "task.json"), filepath.Join(dir, "log.txt"), filepath.Join(dir, "transcripts"), 0, 0, prices)
	if cx.ServerTools["web_search_call (conversation)"] != 1 {
		t.Errorf("Codex's hosted search in its conversation not seen: %v", cx.ServerTools)
	}
	own, _ := collectRun(Arm{Name: "cx", Model: "made-up-codex-1", Models: []string{"claude-opus-5-5"}}, RunCase{ID: "c1"},
		filepath.Join(dir, "task.json"), filepath.Join(dir, "log.txt"), "", 0, 0, prices)
	if len(own.OtherModels) != 0 {
		t.Errorf("the arm's own models (a dated name too) were called other: %v", own.OtherModels)
	}
	if a := (Arm{Model: "made-up-2"}); !a.ownModel("made-up-2-20300101") || a.ownModel("made-up-2-codex") {
		t.Error("a dated name is the model's own, a longer name another's")
	}
	if r.Weighted != 1200 || r.Turns != 2 || r.Cuts != 1 || r.Progress != 1 || r.Handovers != 1 || r.FinishedBy != "session" || !r.Protocol() {
		t.Errorf("the record: %+v", r)
	}
	if r.WallSeconds != 30*60 {
		t.Errorf("wall %v", r.WallSeconds)
	}
	// No price given for a second provider's model: said so.
	r, _ = collectRun(Arm{Name: "cx"}, RunCase{ID: "c1"}, filepath.Join(dir, "task.json"), filepath.Join(dir, "log.txt"), "", 0, 0, nil)
	if !strings.Contains(r.PriceNote, "made-up-codex-1") {
		t.Errorf("an unpriced model was not noted: %+v", r)
	}
}

// M8: a case's words reach the run whatever the length of the records its
// brief names; records that would take the brief over the dispatcher's
// limit are given as a file the brief names, the same for every arm.
func TestM8PromptRecordsBeyondTheBriefLimit(t *testing.T) {
	c := RunCase{ID: "t2030-0101-00000001", Repository: "example.com/o/r", Brief: "Do the thing named in t2030-0101-00000002.",
		Records: []Record{{ID: "t2030-0101-00000002", Title: "the thing", Brief: "short", Result: "done"}}}
	text, recs := prompt(c, "http://m/repo", "http://m:8001/records/x.md")
	if recs != "" || !strings.Contains(text, "Result:\n\ndone") || strings.Contains(text, "http://m:8001") {
		t.Fatalf("records that fit are not in the brief:\n%s\n--\n%s", text, recs)
	}

	c.Records[0].Result = strings.Repeat("a long result. ", 3000)
	text, recs = prompt(c, "http://m/repo", "http://m:8001/records/x.md")
	if len(text) > briefLimit {
		t.Fatalf("the brief is %d bytes, over the dispatcher's %d", len(text), briefLimit)
	}
	if !strings.Contains(text, "http://m:8001/records/x.md") || !strings.Contains(text, "t2030-0101-00000002") || strings.Contains(text, "a long result") {
		t.Fatalf("the brief does not name the records' file:\n%s", text)
	}
	if !strings.Contains(recs, "### t2030-0101-00000002: the thing") || !strings.Contains(recs, "a long result") {
		t.Fatalf("the records' file lacks the record:\n%.300s", recs)
	}

	// A brief that is over the limit with the frame, records or not, is
	// refused here, at the dry run, not by the trial's dispatcher.
	c.Brief = strings.Repeat("b", briefLimit-100)
	dir := t.TempDir()
	path := filepath.Join(dir, "case.json")
	if err := writeJSON(path, c); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"prompt", "--case", path, "--mirror", "http://m/repo", "--records-url", "http://m:8001/records/x.md", "--records-out", filepath.Join(dir, "records.md")})
	if err == nil || !strings.Contains(err.Error(), "over the dispatcher's") {
		t.Fatalf("a brief over the limit was given: %v", err)
	}
}
