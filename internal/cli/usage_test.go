package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/harness"
)

// TestR7HarnessResultFromAStream: the result and the last reading of the
// plan's limits are read from the harness's stream, and a single result
// object is read as before.
func TestR7HarnessResultFromAStream(t *testing.T) {
	stream := `{"type":"system","subtype":"init"}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.1}}}}
{"type":"assistant","message":{}}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.2,"resetsAt":1764000000}}}}
{"type":"result","result":"ok","total_cost_usd":0.25,"is_error":false,"usage":{"input_tokens":10,"output_tokens":3}}
`
	r, rl, ok := harnessResult([]byte(stream))
	if !ok || r.Result != "ok" || r.Cost != 0.25 || !strings.Contains(string(rl), `"utilization":0.2`) || !strings.Contains(string(r.Usage), "input_tokens") {
		t.Errorf("read %+v, %s, %v", r, rl, ok)
	}
	r, rl, ok = harnessResult([]byte(`{"result":"done","total_cost_usd":1}`))
	if !ok || r.Result != "done" || rl != nil {
		t.Errorf("read %+v, %s, %v", r, rl, ok)
	}
	if _, _, ok := harnessResult([]byte("plain words")); ok {
		t.Error("plain words read as a result")
	}
}

// TestR7ARunsCountIsTheWholeRuns: what a run says it used is every call
// its process made (ADR 0050: it is set against the proxy's record of the
// pod). A harness that went on after its result, when a subagent or a
// command it left running ended, printed a result for each part: the count
// is the last one's count by model, not the last part's own. With no count
// by model the parts are added up; with no result, or a part cut short
// after one, the stream's answers are, once each, and the count says so.
func TestR7ARunsCountIsTheWholeRuns(t *testing.T) {
	count := func(out string) (map[string]int64, string, bool) {
		r, _, ok := harnessResult([]byte(out))
		got := map[string]int64{}
		_ = json.Unmarshal(r.Usage, &got)
		return got, r.Basis, ok
	}
	// As the harness printed it for a run that started a subagent (its
	// answer has a parent) and went on after its result.
	stream := `{"type":"system","subtype":"init","model":"m"}
{"type":"assistant","message":{"id":"a","usage":{"input_tokens":100,"output_tokens":1,"cache_read_input_tokens":7}}}
{"type":"assistant","message":{"id":"a","usage":{"input_tokens":100,"output_tokens":1,"cache_read_input_tokens":7}}}
{"type":"assistant","parent_tool_use_id":"t","message":{"id":"b","usage":{"input_tokens":60,"output_tokens":1}}}
{"type":"assistant","message":{"id":"c","usage":{"input_tokens":120,"output_tokens":1}}}
{"type":"result","result":"first","total_cost_usd":0.1,"usage":{"input_tokens":220,"output_tokens":10,"cache_read_input_tokens":7},"modelUsage":{"m":{"inputTokens":220,"outputTokens":10,"cacheReadInputTokens":7},"small":{"inputTokens":60,"outputTokens":5,"cacheCreationInputTokens":3}}}
{"type":"assistant","message":{"id":"d","usage":{"input_tokens":130,"output_tokens":1}}}
{"type":"result","result":"last","total_cost_usd":0.2,"usage":{"input_tokens":130,"output_tokens":5},"modelUsage":{"m":{"inputTokens":350,"outputTokens":15,"cacheReadInputTokens":7},"small":{"inputTokens":60,"outputTokens":5,"cacheCreationInputTokens":3}}}
`
	got, basis, ok := count(stream)
	if !ok || basis != "whole" || got["input_tokens"] != 410 || got["output_tokens"] != 20 || got["cache_read_input_tokens"] != 7 || got["cache_creation_input_tokens"] != 3 {
		t.Errorf("the whole run: %v, %q, %v", got, basis, ok)
	}
	// A harness with no count by model: its parts, added up.
	parts := strings.ReplaceAll(stream, `"modelUsage"`, `"other"`)
	if got, basis, _ := count(parts); basis != "results" || got["input_tokens"] != 350 || got["output_tokens"] != 15 {
		t.Errorf("the parts added up: %v, %q", got, basis)
	}
	// Cut short before any result: the answers the stream showed, once each.
	lines := strings.SplitAfter(stream, "\n")
	if got, basis, ok := count(strings.Join(lines[:5], "")); ok || basis != "stream" || got["input_tokens"] != 280 || got["output_tokens"] != 3 {
		t.Errorf("cut short before a result: %v, %q, %v", got, basis, ok)
	}
	// Cut short in a later part: the result before it, and the answers since.
	if got, basis, ok := count(strings.Join(lines[:7], "")); !ok || basis != "stream" || got["input_tokens"] != 410 || got["output_tokens"] != 16 {
		t.Errorf("cut short after a result: %v, %q, %v", got, basis, ok)
	}
	// One result object, as a harness asked for no stream prints it.
	if got, basis, _ := count(`{"result":"done","usage":{"input_tokens":5,"output_tokens":2}}`); basis != "results" || got["input_tokens"] != 5 {
		t.Errorf("one object: %v, %q", got, basis)
	}
	// Nothing was counted: nothing is said, and not zeros.
	if r, _, _ := harnessResult([]byte(`{"type":"system","subtype":"init"}` + "\n")); r.Usage != nil || r.Basis != "" {
		t.Errorf("nothing counted: %s, %q", r.Usage, r.Basis)
	}
}

// TestR7RunUsageEmitted: a run's usage goes to the dispatcher as the agent
// role; a dispatcher that is absent or refuses is one line, not a failure.
func TestR7RunUsageEmitted(t *testing.T) {
	var got api.EmitRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer agent-token" {
			http.Error(w, `{"error":"no"}`, http.StatusForbidden)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	env := map[string]string{"DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token"}
	var out, errs bytes.Buffer
	c := &command{ctx: context.Background(), getenv: func(k string) string { return env[k] }, stdout: &out, stderr: &errs}
	u := runUsage{Agent: "price-review", Routine: "review", Started: time.Now(), Tokens: map[string]int64{}}
	u.add("claude-sonnet-5-5", attempt{cost: 0.5, usage: json.RawMessage(`{"input_tokens":100,"output_tokens":20,"service_tier":"standard"}`),
		rateLimit: json.RawMessage(`{"unifiedWindows":{}}`)})
	u.Cost, u.Outcome = 0.5, "done"
	c.emitUsage(u)
	var data runUsage
	json.Unmarshal(got.Data, &data)
	if got.Type != "run.usage" || got.Subject != "price-review" || data.Cost != 0.5 || data.Tokens["input_tokens"] != 100 ||
		len(data.Models) != 1 || data.RateLimit == nil || errs.Len() != 0 {
		t.Errorf("emitted %+v (%+v); stderr %q", got, data, errs.String())
	}
	env["DISPATCHER_TOKEN"] = "wrong"
	c.emitUsage(u)
	delete(env, "DISPATCHER_URL")
	c.emitUsage(u)
	if n := strings.Count(errs.String(), "usage is not recorded"); n != 2 {
		t.Errorf("a refusal and an absent dispatcher gave %d lines: %q", n, errs.String())
	}
}

// TestR7MessageRunUsageEmitted: a run the dispatcher started for a message
// (agent-resume --message) records its usage through the same code as a
// routine's: the agent, the message, the model the stream says ran, the
// cost, the tokens and the last reading of the plan's limits. Recording
// never fails the command, even with nothing to read.
func TestR7MessageRunUsageEmitted(t *testing.T) {
	var got []api.EmitRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		got = append(got, e)
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	stream := dir + "/out"
	os.WriteFile(stream, []byte(`{"type":"system","subtype":"init","model":"claude-haiku-5-5"}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.4}}}}
{"type":"result","result":"answered","total_cost_usd":0.07,"is_error":false,"usage":{"input_tokens":50,"output_tokens":9}}
`), 0o600)
	env := map[string]string{"DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token", "AGENT_NAME": "review",
		"TASK_ID": "message/m-1", "CMEM_ROUTINE_MODELS": "claude-sonnet-5-5,claude-opus-5-5"}
	getenv := func(k string) string { return env[k] }
	var out, errs strings.Builder
	since := "2026-11-25T08:00:00Z"
	if code := Run(context.Background(), []string{"routine", "--usage-of", stream, "--message", "m-1", "--since", since}, getenv, nil, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	if code := Run(context.Background(), []string{"routine", "--usage-of", dir + "/none", "--message", "m-2", "--failed"}, getenv, nil, &out, &errs); code != 0 {
		t.Fatalf("a run with no output to read: exit %d: %s", code, errs.String())
	}
	if len(got) != 2 {
		t.Fatalf("emitted %d events, want 2", len(got))
	}
	var first, second runUsage
	json.Unmarshal(got[0].Data, &first)
	json.Unmarshal(got[1].Data, &second)
	if got[0].Type != "run.usage" || got[0].Subject != "review" || first.Routine != "message" || first.Message != "m-1" ||
		first.Task != "message/m-1" || !slices.Equal(first.Models, []string{"claude-haiku-5-5"}) || first.Cost != 0.07 ||
		first.Tokens["output_tokens"] != 9 || !strings.Contains(string(first.RateLimit), "0.4") || first.Outcome != "done" ||
		!first.Started.Equal(time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("the run's usage: %+v (%+v)", got[0], first)
	}
	if second.Message != "m-2" || second.Outcome != "not finished" || !slices.Equal(second.Models, []string{"claude-sonnet-5-5"}) {
		t.Errorf("a run that left nothing to read: %+v", second)
	}
	// No dispatcher: one line, and still no failure.
	delete(env, "DISPATCHER_URL")
	errs.Reset()
	if code := Run(context.Background(), []string{"routine", "--usage-of", stream, "--message", "m-3"}, getenv, nil, &out, &errs); code != 0 ||
		!strings.Contains(errs.String(), "usage is not recorded") {
		t.Errorf("no dispatcher: exit %d, %q", code, errs.String())
	}
}

// TestR7ARoutineRecordsWhatItHadNoToolFor: the part of a routine's report
// the improvement loop reads (what it had no tool for, its questions for
// the owner) is recorded as routine.report, bounded, marked as an agent's
// words; a report without either records nothing.
func TestR7ARoutineRecordsWhatItHadNoToolFor(t *testing.T) {
	report := `Run 20261127-0300.

- Retired two entries about the old proxy.
- I checked the chart with the read-only kubectl prefix: it agrees.
- I would have checked the tracker for the ticket an entry names, and had no tool for it.

Questions for the owner
- Is the backup's store meant to be kept a year?

Left alone: three scoped entries.

To undo: cmem consolidate revert 20261127-0300 'REASON'`
	part := reportPart(report)
	for _, want := range []string{"tracker", "Is the backup's store meant to be kept a year?"} {
		if !strings.Contains(part, want) {
			t.Errorf("the part lacks %q:\n%s", want, part)
		}
	}
	for _, not := range []string{"Retired", "chart", "Left alone", "revert"} {
		if strings.Contains(part, not) {
			t.Errorf("the part has %q:\n%s", not, part)
		}
	}
	if reportPart("Done: two entries merged.") != "" {
		t.Error("a report with nothing for the loop gave a part")
	}
	if long := reportPart("I had no tool for " + strings.Repeat("x", 5000)); len([]rune(long)) > reportMax+1 {
		t.Errorf("the part is %d long", len([]rune(long)))
	}

	var got api.EmitRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	env := map[string]string{"DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token"}
	var out, errs bytes.Buffer
	c := &command{ctx: context.Background(), getenv: func(k string) string { return env[k] }, stdout: &out, stderr: &errs}
	c.emitReport(runUsage{Agent: "dreamer", Routine: "consolidate", Started: time.Now()}, report)
	var data map[string]string
	json.Unmarshal(got.Data, &data)
	if got.Type != TypeRoutineReport || got.Subject != "dreamer" || data["written_by"] != "agent" || !strings.Contains(data["report"], "tracker") {
		t.Errorf("emitted %+v (%v); stderr %q", got, data, errs.String())
	}
}

// TestR2ARoutinesHarnessIsStartedWithTheAgentsEffort: a routine's run
// passes the harness the effort the installation's definition gives the
// agent (AGENT_EFFORT; ADR 0082), and
// with none says nothing of effort.
func TestR2ARoutinesHarnessIsStartedWithTheAgentsEffort(t *testing.T) {
	var errs bytes.Buffer
	args := func(env map[string]string) string {
		c := &command{ctx: context.Background(), getenv: func(k string) string { return env[k] }, stderr: &errs}
		return strings.Join(c.harnessArgs("a-model", "the prompt"), " ")
	}
	if got := args(map[string]string{"AGENT_EFFORT": "high"}); !strings.HasPrefix(got, "-p the prompt --model a-model ") || !strings.HasSuffix(got, " --effort high") {
		t.Errorf("with an effort: %s", got)
	}
	if got := args(nil); strings.Contains(got, "--effort") {
		t.Errorf("with none: %s", got)
	}
}

// TestR7ARunRecordsItsEffortAndKind: a run's record says the effort its
// harness was started with (the dispatcher's for this run, else the
// agent's, else unknown) and its kind (a message's run: what the message
// carried, else unknown; never a guess).
func TestR7ARunRecordsItsEffortAndKind(t *testing.T) {
	for _, c := range []struct {
		env          map[string]string
		effort, kind string
	}{
		{map[string]string{"TASK_EFFORT": "max", "AGENT_EFFORT": "low", "TASK_KIND": "review"}, "max", "review"},
		{map[string]string{"AGENT_EFFORT": "low"}, "low", "unknown"},
		{map[string]string{"TASK_KIND": "Not A Word"}, "unknown", "unknown"},
		{nil, "unknown", "unknown"},
	} {
		cmd := &command{getenv: func(k string) string { return c.env[k] }}
		if e, k := cmd.runEffort(), runKind(c.env["TASK_KIND"]); e != c.effort || k != c.kind {
			t.Errorf("%v: effort %q, kind %q", c.env, e, k)
		}
	}
	// On the record: both are written, also when unknown.
	b, _ := json.Marshal(runUsage{Routine: "message", Effort: Unknown, Kind: Unknown})
	if !strings.Contains(string(b), `"effort":"unknown","kind":"unknown"`) {
		t.Errorf("the record: %s", b)
	}
}

// TestR7ARunRecordsTheTierAskedAndAnswered (ADR 0106): a run's
// record says the tier it was asked for (its message's or item's, else its
// agent's; none for a model named directly) and the tier whose model and
// effort answered its last attempt; nothing where there are no tiers.
func TestR7ARunRecordsTheTierAskedAndAnswered(t *testing.T) {
	tiers := `{"work":{"model":"claude-opus-5-5","effort":"high"},"hard":{"model":"claude-fable-5-2","effort":"high"}}`
	for _, c := range []struct {
		env             map[string]string
		ran             []string
		asked, answered string
	}{
		{map[string]string{"AGENT_TIER": "work", "AGENT_EFFORT": "high"}, []string{"claude-opus-5-5"}, "work", "work"},
		{map[string]string{"AGENT_TIER": "work", "AGENT_EFFORT": "high"}, []string{"claude-opus-5-5", "claude-fable-5-2"}, "work", "hard"},
		{map[string]string{"TASK_TIER_ASKED": "work", "TASK_TIER": "hard", "TASK_EFFORT": "high"}, []string{"claude-fable-5-2"}, "work", "hard"},
		{map[string]string{"AGENT_TIER": "work", "TASK_TIER": "hard", "TASK_EFFORT": "high"}, []string{"claude-fable-5-2"}, "hard", "hard"},
		{map[string]string{"AGENT_TIER": "work", "TASK_MODEL": "claude-opus-5-5", "TASK_EFFORT": "high"}, []string{"claude-opus-5-5"}, "none", "work"},
		{map[string]string{"AGENT_EFFORT": "medium"}, []string{"claude-opus-5-5"}, "none", "none"},
		{map[string]string{}, []string{"claude-opus-5-5"}, "none", "none"},
	} {
		c.env["AGENT_TIERS"] = tiers
		cmd := &command{getenv: func(k string) string { return c.env[k] }}
		u := runUsage{Effort: cmd.runEffort(), Tokens: map[string]int64{}}
		for _, m := range c.ran {
			u.add(m, attempt{ran: []string{m}})
		}
		cmd.runTiers(&u)
		if u.TierAsked != c.asked || u.TierAnswered != c.answered {
			t.Errorf("%v, ran %v: asked %q, answered %q; want %q, %q", c.env, c.ran, u.TierAsked, u.TierAnswered, c.asked, c.answered)
		}
	}
	cmd := &command{getenv: func(k string) string { return map[string]string{"AGENT_TIER": "work"}[k] }}
	u := runUsage{Effort: "high"}
	u.add("claude-opus-5-5", attempt{})
	cmd.runTiers(&u)
	if b, _ := json.Marshal(u); strings.Contains(string(b), "tier") {
		t.Errorf("no tiers, yet: %s", b)
	}
}

// TestR7AMessageRunRecordsTheTierThatAnswered (ADR 0106): a run for a
// message records as the tier that answered that of the model that
// answered its main conversation last, read from the stream, not the
// model it was asked for or the one that first answered.
func TestR7AMessageRunRecordsTheTierThatAnswered(t *testing.T) {
	var got []runUsage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		var u runUsage
		json.Unmarshal(e.Data, &u)
		got = append(got, u)
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	env := map[string]string{"DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token", "AGENT_NAME": "review",
		"TASK_TIER": "work", "TASK_EFFORT": "high", "CMEM_ROUTINE_MODELS": "claude-opus-5-5"}
	env["AGENT_TIERS"] = `{"work":{"model":"claude-opus-5-5","effort":"high"},"scoped":{"model":"claude-sonnet-5-5","effort":"high"}}`
	getenv := func(k string) string { return env[k] }
	dir := t.TempDir()
	for i, c := range []struct {
		answers  []string
		answered string
	}{
		{[]string{"claude-opus-5-5", "claude-sonnet-5-5"}, "scoped"},
		{[]string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-5"}, "work"},
	} {
		stream := `{"type":"system","subtype":"init","model":"claude-opus-5-5"}` + "\n"
		for _, m := range c.answers {
			stream += `{"type":"assistant","message":{"model":"` + m + `","content":[]}}` + "\n"
		}
		stream += `{"type":"result","result":"done","total_cost_usd":0.1,"is_error":false}` + "\n"
		file := filepath.Join(dir, fmt.Sprint(i))
		os.WriteFile(file, []byte(stream), 0o600)
		got = nil
		var out, errs strings.Builder
		if code := Run(context.Background(), []string{"routine", "--usage-of", file, "--message", "m-1"}, getenv, nil, &out, &errs); code != 0 || len(got) != 1 {
			t.Fatalf("exit %d, %d records: %s", code, len(got), errs.String())
		}
		if u := got[0]; u.TierAsked != "work" || u.TierAnswered != c.answered || len(u.Switched) != 1 {
			t.Errorf("answered by %v: asked %q, answered %q, switched %v; want work, %s", c.answers, u.TierAsked, u.TierAnswered, u.Switched, c.answered)
		}
		if u := got[0]; u.HarnessName != "claude" {
			t.Errorf("a message run's record says harness %q, not claude (ADR 0148, M8)", u.HarnessName)
		}
	}
}

// TestR7ARunSaysWhichModelAnswered (ADR 0090): a
// run's record names the attempts whose main conversation was answered by
// another model than the one asked for, read from the harness's stream; a
// subagent's model, the model's name with a date, and a short name are no
// change. Where the harness would have changed the model and was told not
// to, the attempt ends there, is recorded as that, and the ladder's next
// model is taken openly.
func TestR7ARunSaysWhichModelAnswered(t *testing.T) {
	stream := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"assistant","message":{"model":"claude-strong-5","content":[]}}
{"type":"assistant","parent_tool_use_id":"t1","message":{"model":"claude-small-5","content":[]}}
{"type":"assistant","message":{"model":"<synthetic>","content":[]}}
{"type":"assistant","message":{"model":"claude-middle-5","content":[]}}
{"type":"assistant","message":{"model":"claude-middle-5","content":[]}}
{"type":"result","result":"done","is_error":false}
`
	if got := mainModels([]byte(stream)); strings.Join(got, ",") != "claude-strong-5,claude-middle-5" {
		t.Errorf("the models that answered the main conversation: %v", got)
	}
	// The last is the model that answered last, though it answered first too.
	back := stream + `{"type":"assistant","message":{"model":"claude-strong-5","content":[]}}` + "\n"
	if got := mainModels([]byte(back)); strings.Join(got, ",") != "claude-middle-5,claude-strong-5" {
		t.Errorf("the models that answered, the first back last: %v", got)
	}
	for _, c := range []struct {
		asked string
		ran   []string
		want  string
	}{
		{"claude-strong-5", []string{"claude-strong-5"}, ""},
		{"claude-strong-5", []string{"claude-strong-5-20261101"}, ""},
		{"claude-strong-5[1m]", []string{"claude-strong-5"}, ""},
		{"strong", []string{"claude-strong-5"}, ""},
		{"claude-strong-5", nil, ""},
		{"claude-strong-5", []string{"claude-strong-5", "claude-middle-5"}, "asked for claude-strong-5, answered by claude-middle-5"},
		{"claude-strong-5", []string{"claude-middle-5", "claude-small-5"}, "asked for claude-strong-5, answered by claude-middle-5 and claude-small-5"},
	} {
		if got := switched(c.asked, c.ran); got != c.want {
			t.Errorf("asked %s, ran %v: %q, want %q", c.asked, c.ran, got, c.want)
		}
	}

	// Through a routine's run: the record and the job's log say it.
	_, _, dreamer := newService(t)
	file := filepath.Join(t.TempDir(), "tidy.md")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	defer func(h func(*command, string, string) attempt) { runHarness = h }(runHarness)
	var emitted []runUsage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		if e.Type == "run.usage" {
			var u runUsage
			json.Unmarshal(e.Data, &u)
			emitted = append(emitted, u)
		}
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	dreamer.env["DISPATCHER_URL"], dreamer.env["DISPATCHER_TOKEN"] = srv.URL, "agent-token"
	var models []string
	runHarness = func(_ *command, model, _ string) attempt {
		models = append(models, model)
		return attempt{report: "done", cost: 1, ran: []string{"claude-strong-5", "claude-middle-5"}}
	}
	out := dreamer.ok("", "routine", "--models", "claude-strong-5", file)
	expectContains(t, out, "The harness changed the model by itself: this attempt asked for claude-strong-5, answered by claude-middle-5.")
	if len(emitted) != 1 || len(emitted[0].Switched) != 1 || emitted[0].Switched[0] != "asked for claude-strong-5, answered by claude-middle-5" || len(emitted[0].Held) != 0 {
		t.Errorf("the run's record: %+v", emitted)
	}

	// The harness is told not to change the model: it ends on that, and
	// the next model of the ladder is taken, said in the log and recorded.
	models, emitted = nil, nil
	runHarness = func(_ *command, model, _ string) attempt {
		models = append(models, model)
		if model == "claude-strong-5" {
			return attempt{report: "CLAUDE_CODE_NO_MODEL_FALLBACK forbids model substitution", failed: true, held: true}
		}
		return attempt{report: "done", cost: 1, ran: []string{model}}
	}
	out = dreamer.ok("", "routine", "--models", "claude-strong-5,claude-middle-5", file)
	if strings.Join(models, ",") != "claude-strong-5,claude-middle-5" {
		t.Errorf("the ladder after a refused switch: %v\n%s", models, out)
	}
	expectContains(t, out, "the harness would have changed the model from claude-strong-5 by itself and is not allowed to (agent.noModelFallback); the ladder's next model, claude-middle-5, is taken",
		"Done in 2 attempt(s)")
	if len(emitted) != 1 || strings.Join(emitted[0].Held, ",") != "claude-strong-5" || len(emitted[0].Switched) != 0 || strings.Join(emitted[0].Models, ",") != "claude-strong-5,claude-middle-5" {
		t.Errorf("the run's record after a refused switch: %+v", emitted)
	}
	// With no model after it the run ends as not finished, and says why,
	// in the log and in the run's own error, which a notice carries.
	models, emitted = nil, nil
	if stdout, _, code := dreamer.run("", "routine", "--models", "claude-strong-5", file); code == 0 || !strings.Contains(stdout, "the ladder has no model after it") {
		t.Errorf("a refused switch on the ladder's last model: exit %d\n%s", code, stdout)
	}
	if len(emitted) != 1 || !strings.Contains(emitted[0].Error, "would have changed the model from claude-strong-5 by itself and is not allowed to (agent.noModelFallback); the ladder has no model after it") {
		t.Errorf("the run's error after a refused switch on the last model: %+v", emitted)
	}
}

// TestR7OnlyTheHarnessOwnWordIsARefusedSwitch (ADR
// 0090): that the harness would have changed the
// model is taken from the harness's own word alone: its result, a line of
// its own in the stream, its standard error. A conversation that merely
// holds the words (it read the record of this decision, or this code) and
// ends on another error is an attempt that failed, as on main.
func TestR7OnlyTheHarnessOwnWordIsARefusedSwitch(t *testing.T) {
	reads := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"assistant","message":{"model":"claude-strong-5","content":[{"type":"text","text":"The record says CLAUDE_CODE_NO_MODEL_FALLBACK forbids model substitution."},{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"docs/adr/no-silent-model-switch.md"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"... the harness's error model_substitution_disabled is taken as ... forbids model substitution ..."}]}}
`
	other := reads + `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 500 Internal server error","total_cost_usd":0.1}
`
	// The model's last words hold it and the result is no error: the
	// process failing afterwards does not make it one.
	said := reads + `{"type":"result","subtype":"success","is_error":false,"result":"I read that it forbids model substitution.","total_cost_usd":0.1}
`
	refused := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"result","subtype":"error_during_execution","is_error":true,"result":"CLAUDE_CODE_NO_MODEL_FALLBACK forbids model substitution: claude-strong-5 would have been answered by another model","total_cost_usd":0}
`
	own := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error"}]},"error":"model_substitution_disabled"}
{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error","total_cost_usd":0}
`
	kind := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error","api_error":"model_substitution_disabled","total_cost_usd":0}
`
	sub := `{"type":"system","subtype":"init","model":"claude-strong-5"}
{"type":"assistant","parent_tool_use_id":"t9","message":{"model":"<synthetic>","content":[{"type":"text","text":"forbids model substitution"}]},"error":"model_substitution_disabled"}
{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 500","total_cost_usd":0}
`
	for name, c := range map[string]struct {
		stream, stderr string
		want           bool
	}{
		"a conversation that read the words, ended on another error": {other, "", false},
		"the model's own last words, the process failing after":      {said, "", false},
		"the harness's result says it":                               {refused, "", true},
		"a line of the harness's own in the stream says it":          {own, "", true},
		"the harness's result names the kind of the error":           {kind, "", true},
		"a subagent's line": {sub, "", false},
		"the harness's standard error says it, with nothing printed": {"", "Error: CLAUDE_CODE_NO_MODEL_FALLBACK forbids model substitution", true},
		"standard error of another failure":                          {other, "Error: something else", false},
	} {
		result, _, ok := harnessResult([]byte(c.stream))
		if got := switchRefused([]byte(c.stream), ok && result.IsError, result.Result, c.stderr); got != c.want {
			t.Errorf("%s: refused switch %v, want %v", name, got, c.want)
		}
	}

	// Through a real run of the harness's command: a stand-in program that
	// prints such a stream and fails.
	harness := func(stream string) {
		t.Helper()
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\ncat <<'STREAM'\n"+stream+"STREAM\nexit 1\n"), 0o755)
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	}
	_, _, dreamer := newService(t)
	file := filepath.Join(t.TempDir(), "tidy.md")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	harness(other)
	stdout, stderr, code := dreamer.run("", "routine", "--models", "claude-strong-5", file)
	if code == 0 || strings.Contains(stdout+stderr, "would have changed the model") || !strings.Contains(stdout, "Not finished: the attempt ended in an error.") {
		t.Errorf("a conversation that read the words and ended on another error: exit %d\n%s\n%s", code, stdout, stderr)
	}
	harness(refused)
	stdout, stderr, code = dreamer.run("", "routine", "--models", "claude-strong-5", file)
	if code == 0 || !strings.Contains(stdout, "Not finished: the harness would have changed the model from claude-strong-5 by itself and is not allowed to (agent.noModelFallback); the ladder has no model after it.") ||
		!strings.Contains(stderr, "is not allowed to (agent.noModelFallback); the ladder has no model after it") {
		t.Errorf("the harness's own refusal: exit %d\n%s\n%s", code, stdout, stderr)
	}

	// A date is eight digits and nothing else.
	for _, c := range []struct {
		asked, ran string
		same       bool
	}{
		{"claude-strong-5", "claude-strong-5-5", false},
		{"claude-strong-5-5", "claude-strong-5", false},
		{"claude-strong-5", "claude-strong-5-20261101", true},
		{"claude-strong-5-20261101", "claude-strong-5", true},
		{"claude-strong-5", "claude-strong-5-2026110", false},
		{"claude-strong-5[1m]", "claude-strong-5-20261101", true},
	} {
		if got := sameModel(c.asked, c.ran); got != c.same {
			t.Errorf("asked %s, answered %s: the same %v, want %v", c.asked, c.ran, got, c.same)
		}
	}
}

// TestM8ARungOnCodexIsAskedOfTheSeamFirst (ADR 0148, decisions 1, 9 and
// 11): every rung of a routine's ladder on a Codex tier is asked of the
// seam before any attempt starts: from a job in bypass it runs; under a
// deny rule or restricted where the platform's hook has no file of the
// pod's rules (as here: B5 and C4 hold one that has; a restricted
// routine whose file says what it may do runs, C7), a job in auto not
// releasing the tier (A7) the run is refused with the reason, naming the
// rung; a ladder of the first harness's alone is not; tiers that do not
// read start nothing.
func TestM8ARungOnCodexIsAskedOfTheSeamFirst(t *testing.T) {
	tiers := `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"high","harness":"codex"}}`
	base := map[string]string{"AGENT_TIERS": tiers, "CMEM_ROUTINE_TOOLS": "all", "AGENT_EFFECTIVE_MODE": "bypassPermissions"}
	for _, c := range []struct {
		models string
		env    map[string]string
		want   string
	}{
		{"work-codex,work", nil, ""},
		{"work,claude-opus-5-5", nil, ""},
		{"work,work-codex", map[string]string{"AGENT_DENIED_TOOLS": "WebFetch"}, "work-codex: harness codex: this pod is under a deny rule that Codex cannot be held to"},
		{"work,work-codex", map[string]string{"AGENT_DENIED_TOOLS": "WebFetch", "AGENT_TIERS": `{"work":{"model":"claude-opus-5-5"}}`}, ""},
		{"work-codex", map[string]string{"CMEM_ROUTINE_TOOLS": "memory", "AGENT_EFFECTIVE_MODE": "dontAsk"}, "work-codex: harness codex: this pod's entry is held to what its tools name, and Codex cannot be held to its rules"},
		{"work-codex", map[string]string{"CMEM_ROUTINE_TOOLS": "memory", "AGENT_EFFECTIVE_MODE": "dontAsk", "rules": `{"restricted":{"memory":true}}`}, ""},
		{"work-codex", map[string]string{"CMEM_ROUTINE_TOOLS": "memory", "AGENT_EFFECTIVE_MODE": "dontAsk", "rules": `{"deny":[]}`}, "do not say what that is"},
		{"work-codex", map[string]string{"AGENT_EFFECTIVE_MODE": "auto"}, "harness codex: auto mode needs Codex's sandbox"},
		{"work-codex", map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "work-codex"}, ""},
		{"work-codex", map[string]string{"CMEM_ROUTINE_SESSION": "3f2b8c1a-0000-4000-8000-000000000000"}, ""},
		{"work", map[string]string{"AGENT_TIERS": "{bad"}, "no run starts while the tiers cannot be read"},
	} {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for k, v := range c.env {
			env[k] = v
		}
		// The pod's rules for Codex, root's file in a pod (harness.PermitFile).
		if rules, ok := env["rules"]; ok {
			file := filepath.Join(t.TempDir(), "permit.json")
			if err := os.WriteFile(file, []byte(rules), 0o600); err != nil {
				t.Fatal(err)
			}
			was := harness.PermitFile
			harness.PermitFile = file
			t.Cleanup(func() { harness.PermitFile = was })
		}
		cmd := &command{getenv: func(k string) string { return env[k] }}
		ladder, err := cmd.rungs(c.models, true)
		if err == nil {
			err = cmd.harnessRefused(ladder)
		}
		harness.NoPermitFileInTests()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s %v: %v, want %q", c.models, c.env, err, c.want)
		}
	}
}

// TestM8ALadderIsReadAsItsEntryWroteIt (ADR 0148, decision 1): the
// ladder's rungs keep their tiers (CMEM_ROUTINE_LADDER, where it is the
// models' own): a rung on a Codex tier is Codex with its tier's model
// and effort, one on the first harness's tier or a model the first
// harness with the run's effort; with the models alone, the first rung is
// its entry's tier where that tier's model is the rung's.
func TestM8ALadderIsReadAsItsEntryWroteIt(t *testing.T) {
	env := map[string]string{"AGENT_TIERS": `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"xhigh","harness":"codex"}}`,
		"CMEM_ROUTINE_MODELS": "gpt-6.3-astra,claude-opus-5-5,claude-haiku-5-5", "CMEM_ROUTINE_LADDER": "work-codex,work,claude-haiku-5-5", "AGENT_EFFORT": "medium"}
	cmd := &command{getenv: func(k string) string { return env[k] }}
	got, err := cmd.rungs(env["CMEM_ROUTINE_MODELS"], false)
	want := []rung{{name: "work-codex", model: "gpt-6.3-astra", effort: "xhigh", tier: "work-codex", kind: harness.Codex},
		{name: "work", model: "claude-opus-5-5", effort: "medium", tier: "work", kind: harness.Claude},
		{name: "claude-haiku-5-5", model: "claude-haiku-5-5", effort: "medium", kind: harness.Claude}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	// A ladder written otherwise than the models (an older render) is not
	// taken; the first rung is its entry's tier.
	env["CMEM_ROUTINE_LADDER"], env["AGENT_TIER"] = "", "work-codex"
	got, _ = cmd.rungs(env["CMEM_ROUTINE_MODELS"], false)
	if got[0].kind != harness.Codex || got[0].effort != "xhigh" || got[1].kind != harness.Claude || got[1].tier != "" {
		t.Fatalf("with the models alone: %+v", got)
	}
	// Names given (--models) are taken as they are.
	got, _ = cmd.rungs("claude-opus-5-5", true)
	if len(got) != 1 || got[0].kind != harness.Claude {
		t.Fatalf("given: %+v", got)
	}
}

// fakeCodex puts a made-up `codex` first on PATH: it keeps its arguments
// and its standard input in DIR/args and DIR/stdin (one line each, added
// to), prints the stream in DIR/stream.N (N its call, from 1; the last
// one there for any after), writes DIR/rollout.N into its home's sessions
// where there is one, and exits with DIR/exit.N's code (0 where none).
func fakeCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
d="` + dir + `"
n=$(( $(cat "$d/calls" 2>/dev/null || echo 0) + 1 )); echo $n > "$d/calls"
echo "$*" >> "$d/args"
echo "TZ=$TZ hook=${DISPATCHER_HOOK_SESSION:-} session=${DISPATCHER_SESSION:-} scope=${CMEM_SCOPE:-} pwd=$(pwd)" >> "$d/env"
cat >> "$d/stdin"; echo >> "$d/stdin"
s="$d/stream.$n"; [ -f "$s" ] || s="$(ls "$d"/stream.* | sort | tail -1)"
[ ! -f "$d/rollout.$n" ] || { mkdir -p "$CODEX_HOME/sessions/2026/12/15"; cp "$d/rollout.$n" "$CODEX_HOME/sessions/2026/12/15/$(cat "$d/rollout.$n.name")"; }
cat "$s"
exit $(cat "$d/exit.$n" 2>/dev/null || echo 0)
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func codexStream(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "harness", "testdata", "codex-exec", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestM8ARoutineRungOnCodexRunsCodex (ADR 0148, decision 11): a routine's
// rung on a Codex tier is an attempt on Codex: `codex exec` in bypass with
// the tier's model and effort, the prompt on standard input, in UTC; its
// last answer is the attempt's report, its use the conversation's in the
// records' kinds, and a turn Codex refused fails the rung, the ladder going
// on to the next (here the first harness's); the run's record says the
// harness of the attempt that answered, every model tried and their use.
func TestM8ARoutineRungOnCodexRunsCodex(t *testing.T) {
	_, _, dreamer := newService(t)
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
	os.WriteFile(filepath.Join(codex, "stream.1"), codexStream(t, "plain"), 0o644)
	file := filepath.Join(t.TempDir(), "tidy.md")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	env := dreamer.env
	env["DISPATCHER_URL"], env["DISPATCHER_TOKEN"] = srv.URL, "agent-token"
	env["AGENT_TIERS"] = `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"xhigh","harness":"codex"}}`
	env["CMEM_ROUTINE_MODELS"], env["CMEM_ROUTINE_LADDER"] = "gpt-6.3-astra,claude-opus-5-5", "work-codex,work"
	env["CMEM_ROUTINE_TOOLS"], env["AGENT_EFFECTIVE_MODE"], env["AGENT_TIER"] = "all", "bypassPermissions", "work-codex"
	env["CODEX_HOME"] = t.TempDir()
	out := dreamer.ok("", "routine", file)
	args, _ := os.ReadFile(filepath.Join(codex, "args"))
	stdin, _ := os.ReadFile(filepath.Join(codex, "stdin"))
	seen, _ := os.ReadFile(filepath.Join(codex, "env"))
	if string(args) != "exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox -m gpt-6.3-astra -c model_reasoning_effort=\"xhigh\" -\n" ||
		!strings.Contains(string(stdin), "Tidy the memory.") || !strings.HasPrefix(string(seen), "TZ=UTC ") {
		t.Fatalf("codex was started with %q, given %q, in %q", args, stdin, seen)
	}
	expectContains(t, out, "== attempt 1 of at most 2, gpt-6.3-astra ==", "Done in 1 attempt(s)")
	if len(emitted) != 1 || emitted[0].HarnessName != "codex" || emitted[0].Effort != "xhigh" || emitted[0].Tokens["input_tokens"] != 8011 ||
		emitted[0].Tokens["output_tokens"] != 5 || emitted[0].Basis != basisWhole || emitted[0].TierAnswered != "work-codex" {
		t.Fatalf("the run's record: %+v", emitted)
	}

	// Refused by the backend: the rung fails, the first harness's rung is
	// taken, and the record says the harness that answered last.
	emitted = nil
	os.WriteFile(filepath.Join(codex, "stream.2"), codexStream(t, "refused"), 0o644)
	os.WriteFile(filepath.Join(codex, "exit.2"), []byte("1"), 0o644)
	defer func(h func(*command, string, string) attempt) { runHarness = h }(runHarness)
	real := runHarness
	var models []string
	runHarness = func(c *command, model, p string) attempt {
		models = append(models, model+"/"+string(c.rung.kind))
		if c.rung.kind == harness.Codex {
			return real(c, model, p)
		}
		return attempt{report: "done", ran: []string{model}, usage: json.RawMessage(`{"input_tokens":7,"output_tokens":3}`), basis: basisWhole}
	}
	out = dreamer.ok("", "routine", file)
	if strings.Join(models, ",") != "gpt-6.3-astra/codex,claude-opus-5-5/claude" {
		t.Fatalf("the ladder: %v\n%s", models, out)
	}
	expectContains(t, out, "unexpected status 415", "Not finished: the attempt ended in an error", "Done in 2 attempt(s)")
	if len(emitted) != 1 || emitted[0].HarnessName != "claude" || strings.Join(emitted[0].Models, ",") != "gpt-6.3-astra,claude-opus-5-5" || emitted[0].Tokens["input_tokens"] != 7 {
		t.Fatalf("the run's record after a refused rung: %+v", emitted)
	}
}

// TestM8ARoutineOnCodexWaitsForThePlansLimitByItsWords (ADR 0148,
// decisions 8 and 11): Codex's refusal for the plan's usage limit, which
// its stream says only in words, is a limit and not a failure of the
// rung: the run waits for the reset Codex names where it may, and stops
// saying so where it may not; no next rung is taken.
func TestM8ARoutineOnCodexWaitsForThePlansLimitByItsWords(t *testing.T) {
	_, _, dreamer := newService(t)
	codex := fakeCodex(t)
	os.WriteFile(filepath.Join(codex, "stream.1"), codexStream(t, "limit2"), 0o644)
	os.WriteFile(filepath.Join(codex, "exit.1"), []byte("1"), 0o644)
	file := filepath.Join(t.TempDir(), "tidy.md")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	env := dreamer.env
	env["AGENT_TIERS"] = `{"work":{"model":"claude-opus-5-5"},"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`
	env["CMEM_ROUTINE_TOOLS"], env["AGENT_EFFECTIVE_MODE"], env["CODEX_HOME"] = "all", "bypassPermissions", t.TempDir()
	_, stderr, code := dreamer.run("", "routine", "--models", "work-codex,work", file)
	calls, _ := os.ReadFile(filepath.Join(codex, "calls"))
	if code == 0 || !strings.Contains(stderr, "the plan's usage limit is reached and resets in about") || strings.TrimSpace(string(calls)) != "1" {
		t.Fatalf("exit %d, %s calls: %s", code, calls, stderr)
	}
}

// TestM8ARoutineOnCodexInASessionIsTheSessionsConversation (ADR 0148,
// decision 8; ADR 0103): a routine run as a lifecycle session's first
// turn on Codex is one conversation, the session's, as on the first
// harness: the first attempt begins it and marks it the session's under
// the session's CODEX_HOME once its file is there, the next goes on in it
// on its own model, told only what is left, its use what it added; each
// names the session to the dispatcher's hook. A rung on another harness
// than the session's is refused before any attempt.
func TestM8ARoutineOnCodexInASessionIsTheSessionsConversation(t *testing.T) {
	_, _, dreamer := newService(t)
	codex := fakeCodex(t)
	const thread = "01a2784c-1e6a-7dc0-8351-3607ab0fadef"
	const session = "0123abcd-0000-4000-8000-0000000000aa"
	rollout, err := os.ReadFile(filepath.Join("..", "harness", "testdata", "codex-exec", "rollout-2026-12-14T23-03-04-"+thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(codex, "stream.1"), codexStream(t, "plain"), 0o644)
	os.WriteFile(filepath.Join(codex, "exit.1"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(codex, "rollout.1"), rollout, 0o644)
	os.WriteFile(filepath.Join(codex, "rollout.1.name"), []byte("rollout-2026-12-14T23-03-04-"+thread+".jsonl"), 0o644)
	os.WriteFile(filepath.Join(codex, "stream.2"), codexStream(t, "plain"), 0o644)
	dir := t.TempDir()
	file := filepath.Join(dir, "tidy.md")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	home := filepath.Join(dir, "codex")
	env := dreamer.env
	env["AGENT_TIERS"] = `{"work-codex":{"model":"gpt-6.3-astra","effort":"high","harness":"codex"},"hard-codex":{"model":"gpt-6.3-astra-pro","harness":"codex"},"work":{"model":"claude-opus-5-5"}}`
	env["CMEM_ROUTINE_TOOLS"], env["AGENT_EFFECTIVE_MODE"], env["CODEX_HOME"] = "all", "bypassPermissions", home
	env["CMEM_ROUTINE_SESSION"], env["CMEM_ROUTINE_SESSION_HARNESS"] = session, "codex"
	env["CMEM_ROUTINE_REPORT"] = filepath.Join(dir, "report.md")
	// The session's supervisor says its harness, which the dispatcher let
	// it start on: the list is not asked again in its pod.
	out := dreamer.ok("", "routine", "--models", "work-codex,hard-codex", file)
	args, _ := os.ReadFile(filepath.Join(codex, "args"))
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if len(lines) != 2 || strings.Contains(lines[0], "resume") || !strings.HasSuffix(lines[1], "-m gpt-6.3-astra-pro resume "+thread+" -") {
		t.Fatalf("codex was started with:\n%s\n%s", args, out)
	}
	stdin, _ := os.ReadFile(filepath.Join(codex, "stdin"))
	parts := strings.SplitN(string(stdin), "\n", 2)
	if !strings.Contains(parts[0], "Tidy the memory.") || strings.Contains(parts[1], "Tidy the memory.") || !strings.Contains(parts[1], "From an earlier attempt tonight") {
		t.Errorf("the attempts were given %q", stdin)
	}
	if got := harness.CodexMarks(home)[session]; got != thread {
		t.Fatalf("the mark: %q\n%s", got, out)
	}
	seen, _ := os.ReadFile(filepath.Join(codex, "env"))
	if strings.Count(string(seen), "hook="+session+" session="+session) != 2 {
		t.Errorf("the hook was not told the session: %s", seen)
	}
	expectContains(t, out, "The attempt's conversation "+thread+" is the session's", "Done in 2 attempt(s)")

	// Where the supervisor does not say the session's harness, the list
	// is asked, and a task's session on Codex is built (B3b): not refused.
	delete(env, "CMEM_ROUTINE_SESSION_HARNESS")
	os.Remove(filepath.Join(codex, "calls"))
	if _, stderr, _ := dreamer.run("", "routine", "--models", "work-codex", file); strings.Contains(stderr, "not built") {
		t.Fatalf("with the list asked, refused: %s", stderr)
	}
	env["CMEM_ROUTINE_SESSION_HARNESS"] = "codex"

	// A rung on another harness than the session's: refused, no attempt.
	os.Remove(filepath.Join(codex, "calls"))
	_, stderr, code := dreamer.run("", "routine", "--models", "work-codex,work", file)
	if calls, _ := os.ReadFile(filepath.Join(codex, "calls")); code == 0 || len(calls) != 0 || !strings.Contains(stderr, "work: a rung on claude, and this routine runs as the first turn of a session on codex") {
		t.Fatalf("exit %d, calls %q: %s", code, calls, stderr)
	}
}

func TestRoutineDefaultFollowsScoped(t *testing.T) {
	for _, tt := range []struct {
		tiers string
		want  rung
	}{
		{`{"scoped":{"model":"claude-moved","effort":"medium"}}`, rung{name: "scoped", model: "claude-moved", tier: "scoped", kind: harness.Claude}},
		{`{"scoped":{"model":"gpt-moved","effort":"high","harness":"codex"}}`, rung{name: "scoped", model: "gpt-moved", tier: "scoped", effort: "high", kind: harness.Codex}},
		{"", rung{name: "sonnet", model: "sonnet", kind: harness.Claude}},
	} {
		env := map[string]string{"AGENT_TIERS": tt.tiers}
		cmd := &command{getenv: func(k string) string { return env[k] }}
		got, err := cmd.rungs("", false)
		if err != nil || len(got) != 1 || got[0] != tt.want {
			t.Errorf("tiers %s: got %+v, %v, want %+v", tt.tiers, got, err, tt.want)
		}
	}
}

// TestR7ARoutineWhoseFirstRequestFillsTheWindowSaysSo: where the first
// request of a run's conversation already takes most of the window its
// harness compacts at, a failed run says that, first, in what a notice is
// made of, and not only the harness's words about compacting; the attempt
// that goes on in the conversation keeps it. The record says the size and
// the window of every run. The stream is as Claude Code 2.1.356 printed it.
func TestR7ARoutineWhoseFirstRequestFillsTheWindowSaysSo(t *testing.T) {
	const thrash = "Autocompact is thrashing: the context refilled to the limit within 3 turns of the previous compact, 3 times in a row."
	stream := func(cached int) string {
		return fmt.Sprintf(`{"type":"system","subtype":"init"}
{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m0","model":"<synthetic>","usage":{"input_tokens":0}}}
{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"id":"m1","model":"a","usage":{"input_tokens":9}}}
{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m2","model":"a","usage":{"input_tokens":7000,"cache_creation_input_tokens":2000,"cache_read_input_tokens":%d}}}
{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m3","model":"a","usage":{"input_tokens":900000}}}
{"type":"result","is_error":true,"result":%q}
`, cached, thrash)
	}
	if got := firstPrompt([]byte(stream(428000))); got != 437000 {
		t.Errorf("the first request held %d tokens, not 437000", got)
	}
	if got := firstPrompt([]byte("plain words")); got != 0 {
		t.Errorf("plain words read as a request of %d tokens", got)
	}
	for _, c := range []struct {
		first, window int64
		full          bool
	}{{437000, 400000, true}, {300000, 400000, true}, {299999, 400000, false}, {437000, 0, false}, {0, 400000, false}} {
		if got := fullAtStart(c.first, c.window); (got != "") != c.full {
			t.Errorf("%d of %d: %q", c.first, c.window, got)
		}
	}

	_, _, dreamer := newService(t)
	defer func(h func(*command, string, string) attempt) { runHarness = h }(runHarness)
	dir := t.TempDir()
	file, report := filepath.Join(dir, "tidy.md"), filepath.Join(dir, "report")
	os.WriteFile(file, []byte("Tidy the memory."), 0o644)
	var recorded runUsage
	dispatcher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type string   `json:"type"`
			Data runUsage `json:"data"`
		}
		if json.NewDecoder(r.Body).Decode(&req); req.Type == "run.usage" {
			recorded = req.Data
		}
		w.Write([]byte("{}"))
	}))
	defer dispatcher.Close()
	dreamer.env["DISPATCHER_URL"], dreamer.env["DISPATCHER_TOKEN"] = dispatcher.URL, "agent-token"
	run := func(first int64, window string) (string, string) {
		t.Helper()
		// The harness keeps the session's conversation: the second attempt
		// goes on in it, its first request what the first left.
		home := t.TempDir()
		dreamer.env["CLAUDE_CONFIG_DIR"] = home
		dreamer.env["CMEM_ROUTINE_SESSION"] = "s-1"
		dreamer.env["CMEM_ROUTINE_REPORT"] = report
		dreamer.env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = window
		runHarness = func(c *command, model, prompt string) attempt {
			a := attempt{report: thrash, cost: 1, failed: true, first: first}
			if c.resume {
				a.first = 5
			}
			os.MkdirAll(filepath.Join(home, "projects", "p"), 0o755)
			os.WriteFile(filepath.Join(home, "projects", "p", "s-1.jsonl"), nil, 0o644)
			return a
		}
		_, stderr, code := dreamer.run("", "routine", "--models", "small,large", file)
		if code == 0 {
			t.Fatal("a run whose attempts failed ended well")
		}
		b, _ := os.ReadFile(report)
		return string(b), stderr
	}
	said, stderr := run(437000, "400000")
	if !strings.HasPrefix(said, "Its first request already held 437k tokens of a window of 400k, before it had read anything") {
		t.Errorf("the report begins: %s", said)
	}
	expectContains(t, said, thrash)
	expectContains(t, stderr, "its first request already held 437k tokens of a window of 400k")
	// Recorded as the attempt that began the conversation had it, not the
	// one that went on in it.
	if recorded.FirstPrompt != 437000 || recorded.Window != 400000 {
		t.Errorf("recorded a first request of %d, a window of %d", recorded.FirstPrompt, recorded.Window)
	}
	for _, c := range []struct {
		first  int64
		window string
	}{{40000, "400000"}, {437000, ""}} {
		if said, stderr := run(c.first, c.window); !strings.HasPrefix(said, thrash) || strings.Contains(said+stderr, "first request") {
			t.Errorf("%d of %q: %s\n%s", c.first, c.window, said, stderr)
		}
	}

	// Each attempt of a job begins a conversation: what is said is the last
	// one's, not an earlier one's.
	delete(dreamer.env, "CMEM_ROUTINE_SESSION")
	dreamer.env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = "400000"
	runHarness = func(c *command, model, prompt string) attempt {
		if model == "small" {
			return attempt{report: thrash, failed: true, first: 437000}
		}
		return attempt{report: "network down", failed: true, first: 30000}
	}
	_, stderr, _ = dreamer.run("", "routine", "--models", "small,large", file)
	if b, _ := os.ReadFile(report); !strings.HasPrefix(string(b), "network down") || strings.Contains(string(b)+stderr, "first request") || recorded.FirstPrompt != 30000 {
		t.Errorf("after a later attempt with room: %s\n%s\n%+v", b, stderr, recorded)
	}
}

// What a routine is allowed and its server does not list is said, from what
// the harness's stream says it began with; of a server that is not
// connected, or whose listing failed, nothing.
func TestAToolItsServerDoesNotListIsRecorded(t *testing.T) {
	const began = `{"type":"system","subtype":"init","tools":["Read","mcp__the_tracker__get_issue","mcp__docs__read"],` +
		`"mcp_servers":[{"name":"the tracker","status":"connected"},{"name":"docs","status":"failed"},{"name":"other","status":"connected"}]}`
	stream := began + "\n" + `{"type":"result","result":"Done.","total_cost_usd":1}`
	allowed := "mcp__the_tracker__get_issue,mcp__the_tracker__list_issues,mcp__docs__fetch,mcp__other__x"
	env := map[string]string{"CMEM_ROUTINE_HARNESS_CMD": "cat >/dev/null; printf '%s\n' '" + stream + "'", "CMEM_ROUTINE_MCP_TOOLS": allowed}
	c := &command{ctx: context.Background(), getenv: func(k string) string { return env[k] }, stdout: io.Discard, stderr: io.Discard}
	u := runUsage{Tokens: map[string]int64{}}
	u.add("m", runHarness(c, "m", "x"))
	if strings.Join(u.ToolsListed, ",") != "mcp__the_tracker__get_issue" || strings.Join(u.ToolsUnlisted, ",") != "mcp__the_tracker__list_issues" {
		t.Errorf("listed %v, not listed %v", u.ToolsListed, u.ToolsUnlisted)
	}
	// One server's name begins another's: a tool of the longer one's does
	// not make the shorter one list anything, and a name that may be either's
	// is not said to be missing.
	begun := `{"type":"system","subtype":"init","tools":["mcp__a__b__read"],"mcp_servers":[{"name":"a","status":"connected"},{"name":"a__b","status":"connected"}]}`
	if l, un := listedTools([]byte(begun), []string{"mcp__a__write", "mcp__a__b__read", "mcp__a__b__gone"}); strings.Join(l, ",") != "mcp__a__b__read" || un != nil {
		t.Errorf("of servers whose names overlap: listed %v, not listed %v", l, un)
	}
	if l, un := listedTools([]byte(`{"type":"result"}`), []string{"mcp__docs__read"}); l != nil || un != nil {
		t.Errorf("a stream that does not say: %v, %v", l, un)
	}
}
