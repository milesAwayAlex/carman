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
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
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

// TestM8ARunOnACodexTierIsRefused (ADR 0148, decision 1): a run asked
// for on a Codex tier, by its message or item or by its entry, is refused
// with the seam's reason, a restricted one too; one on the first
// harness's tier or a model is not; a run's record says its harness.
func TestM8ARunOnACodexTierIsRefused(t *testing.T) {
	tiers := `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"high","harness":"codex"}}`
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"AGENT_TIER": "work", "CMEM_ROUTINE_TOOLS": "all"}, ""},
		{map[string]string{"TASK_TIER": "work-codex", "AGENT_TIER": "work", "CMEM_ROUTINE_TOOLS": "all"}, "harness codex: jobs' runs, message runs and ladders' rungs are not built yet"},
		{map[string]string{"AGENT_TIER": "work-codex", "CMEM_ROUTINE_TOOLS": "all"}, "harness codex: jobs'"},
		{map[string]string{"AGENT_TIER": "work-codex", "TASK_MODEL": "claude-opus-5-5", "CMEM_ROUTINE_TOOLS": "all"}, ""},
		{map[string]string{"AGENT_TIER": "work-codex"}, "harness codex: jobs'"},
		{map[string]string{"AGENT_TIER": "work-codex", "AGENT_TIERS": ""}, ""},
		{map[string]string{"AGENT_TIER": "work", "AGENT_TIERS": "{bad"}, "no run starts while the tiers cannot be read"},
	} {
		if _, ok := c.env["AGENT_TIERS"]; !ok {
			c.env["AGENT_TIERS"] = tiers
		}
		cmd := &command{getenv: func(k string) string { return c.env[k] }}
		err := cmd.harnessRefused()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%v: %v, want %q", c.env, err, c.want)
		}
	}
}

// TestM8ARoutineOnACodexTierStartsNoHarness (ADR 0148, decision 1): a
// routine's run asked for on a Codex tier starts no attempt on the first
// harness: it ends, not finished, with the seam's reason, in its record.
func TestM8ARoutineOnACodexTierStartsNoHarness(t *testing.T) {
	var got []runUsage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		var u runUsage
		if json.Unmarshal(e.Data, &u) == nil && u.Outcome != "" {
			got = append(got, u)
		}
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	started := 0
	realRunHarness := runHarness
	defer func() { runHarness = realRunHarness }()
	runHarness = func(c *command, model, p string) attempt {
		started++
		return attempt{report: "done"}
	}
	file := filepath.Join(t.TempDir(), "r.md")
	os.WriteFile(file, []byte("Do it."), 0o600)
	env := map[string]string{"DISPATCHER_URL": srv.URL, "DISPATCHER_TOKEN": "agent-token", "AGENT_NAME": "review", "CMEM_ROUTINE_TOOLS": "all",
		"AGENT_TIERS": `{"work":{"model":"claude-opus-5-5"},"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`, "AGENT_TIER": "work-codex"}
	_, stderr, code := (shell{t, env}).run("", "routine", "--models", "gpt-6.3-astra", file)
	if code == 0 || started != 0 || !strings.Contains(stderr, "harness codex: jobs' runs") {
		t.Fatalf("exit %d, %d attempts: %s", code, started, stderr)
	}
	if len(got) != 1 || got[0].Outcome != "not finished" || !strings.Contains(got[0].Error, "harness codex") || got[0].HarnessName != "claude" {
		t.Fatalf("the run's record: %+v", got)
	}
	env["AGENT_TIER"] = "work"
	// (Memory is not set up here, so the run ends after its attempt.)
	if _, stderr, _ := (shell{t, env}).run("", "routine", "--models", "claude-opus-5-5", file); started != 1 || strings.Contains(stderr, "harness codex") {
		t.Fatalf("on the first harness's tier: %d attempts: %s", started, stderr)
	}
}
