package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
)

// R10: the stand-in answers in shapes the meter reads as it reads the
// model's own: a whole answer and a streamed one are both counted, by the
// model asked for, with the counts the stand-in says it gives; it takes
// only the credential it was given, which the meter puts on; and a
// refusal for the plan's limit is a 429 with the standing in its headers.
func TestR10_TheMeterReadsTheStandIn(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("the-trials-own\n"), 0o600)
	stand := newStandIn(tokenFile)
	model := httptest.NewServer(stand)
	t.Cleanup(model.Close)
	up, _ := url.Parse(model.URL)
	ledger := &meter.Ledger{Idle: time.Minute, Longest: time.Hour}
	front := httptest.NewServer(&meter.Proxy{Upstream: up, Transport: &http.Transport{DisableCompression: true},
		Credential: func() (string, error) { return "Bearer the-trials-own", nil }, Direct: true, Ledger: ledger,
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "caller", Pod: "caller-1"}, true
		}})
	t.Cleanup(front.Close)
	ask := func(base, body, auth string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/messages", strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	whole, streamed := `{"model":"claude-haiku-5-5","messages":[]}`, `{"model":"claude-haiku-5-5","stream":true,"messages":[]}`
	if resp, body := ask(front.URL, whole, "Bearer a-placeholder"); resp.StatusCode != 200 || !strings.Contains(body, `"text":"ok"`) {
		t.Fatalf("a whole answer: %d %s", resp.StatusCode, body)
	}
	resp, body := ask(front.URL, streamed, "Bearer a-placeholder")
	if resp.StatusCode != 200 || !strings.HasPrefix(body, "event: message_start\ndata: {\"type\":\"message_start\"") || !strings.Contains(body, "event: message_stop") {
		t.Fatalf("a streamed answer: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("anthropic-ratelimit-unified-status") != "allowed" || resp.Header.Get("anthropic-ratelimit-unified-5h-utilization") == "" {
		t.Errorf("the standing's headers: %v", resp.Header)
	}
	// Asked directly with the pod's placeholder, it knows no such credential.
	if resp, _ := ask(model.URL, whole, "Bearer a-placeholder"); resp.StatusCode != 401 {
		t.Errorf("the placeholder passed: %d", resp.StatusCode)
	}
	var mine *meter.Record
	for _, r := range ledger.Due(true) {
		if r.Agent == "caller" && r.Model == "claude-haiku-5-5" {
			mine = &r
		}
	}
	want := int64(len(whole)/4 + len(streamed)/4)
	if mine == nil || mine.Requests != 2 || mine.Unread != 0 || mine.Tokens["output_tokens"] != 10 || mine.Tokens["input_tokens"] != want {
		t.Fatalf("the meter's record of the stand-in's answers: %+v (want input %d)", mine, want)
	}
	stand.mu.Lock()
	stand.status = "rejected"
	stand.mu.Unlock()
	if resp, body := ask(front.URL, whole, "x"); resp.StatusCode != 429 || resp.Header.Get("anthropic-ratelimit-unified-status") != "rejected" ||
		resp.Header.Get("x-should-retry") != "false" || !strings.Contains(body, "rate_limit_error") {
		t.Errorf("a refusal for the plan's limit: %d %v %s", resp.StatusCode, resp.Header, body)
	}
}

// TestR10_TheStandInFollowsAScript: a conversation whose first message
// scripts the stand-in is asked for those tools, one for each answer, whole
// and streamed, and told "ok" when they are used up; so a check can make a
// real harness start a subagent or leave a command running, with no model.
func TestR10_TheStandInFollowsAScript(t *testing.T) {
	model := httptest.NewServer(newStandIn(""))
	t.Cleanup(model.Close)
	ask := func(stream bool, messages string) string {
		body := fmt.Sprintf(`{"model":"m","stream":%v,"messages":[%s]}`, stream, messages)
		resp, err := http.Post(model.URL+"/v1/messages", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	first := `{"role":"user","content":[{"type":"text","text":"Do it.\nstand-in: use Bash {\"command\":\"echo one\"}\nstand-in: use Agent {\"prompt\":\"say ok\"}"}]}`
	used := `{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"one"}]}`
	if got := ask(false, first); !strings.Contains(got, `"type":"tool_use"`) || !strings.Contains(got, `"name":"Bash","input":{"command":"echo one"}`) || !strings.Contains(got, `"stop_reason":"tool_use"`) {
		t.Errorf("the first answer is not the script's first tool: %s", got)
	}
	got := ask(true, first+","+used)
	if !strings.Contains(got, `"content_block":{"type":"tool_use"`) || !strings.Contains(got, `"name":"Agent"`) ||
		!strings.Contains(got, `"delta":{"type":"input_json_delta","partial_json":"{\"prompt\":\"say ok\"}"}`) || !strings.Contains(got, `"stop_reason":"tool_use"`) {
		t.Errorf("the second answer, streamed, is not the script's second tool: %s", got)
	}
	both := used + `,{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Agent","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}`
	if got := ask(false, first+","+both); !strings.Contains(got, `"text":"ok"`) || !strings.Contains(got, `"stop_reason":"end_turn"`) {
		t.Errorf("the script used up, the answer is not ok: %s", got)
	}
	// Asked to tell the results, its last answer is what the tools gave back.
	telling := strings.Replace(first, `"Do it.\n`, `"Do it.\nstand-in: tell results\n`, 1)
	denied := strings.Replace(both, `"content":"ok"`, `"is_error":true,"content":[{"type":"text","text":"not\nallowed"}]`, 1)
	if got := ask(false, telling+","+denied); !strings.Contains(got, `result 1: one\nresult 2: ERROR not allowed`) {
		t.Errorf("the results are not told: %s", got)
	}
	// No script, as a string or as blocks: ok, as before.
	if got := ask(false, `{"role":"user","content":"say ok"}`); !strings.Contains(got, `"text":"ok"`) {
		t.Errorf("a conversation with no script: %s", got)
	}
	// What it answered is kept by model, for a check to set beside a count.
	resp, _ := http.Get(model.URL + "/stand-in/seen")
	seen, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(seen), `"tokens":{"m":{"input_tokens":`) || !strings.Contains(string(seen), `"output_tokens":25`) {
		t.Errorf("what the stand-in answered is not kept: %s", seen)
	}
}

// A when-line scripts a later turn: the newest message from the user that
// holds its words (stand-in lines aside) has its tools asked for, in order,
// and nothing else does; a compaction's answer is the when-lines, so that
// they script the conversation after it.
func TestR10_TheStandInScriptsLaterTurns(t *testing.T) {
	model := httptest.NewServer(newStandIn(""))
	t.Cleanup(model.Close)
	ask := func(compaction bool, messages string) string {
		body := fmt.Sprintf(`{"model":"m","messages":[%s]}`, messages)
		req, _ := http.NewRequest(http.MethodPost, model.URL+"/v1/messages", strings.NewReader(body))
		if compaction {
			req.Header.Set("X-Claude-Code-Compaction", "true")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	first := `{"role":"user","content":[{"type":"text","text":"Begin the task.\nstand-in: when \"WAKE-ONE\" use Bash {\"command\":\"echo a\"}\nstand-in: when \"WAKE-ONE\" use Bash {\"command\":\"echo b\"}\nstand-in: when \"HAND-OVER\" use Bash {\"command\":\"echo c\"}"}]}`
	if got := ask(false, first); !strings.Contains(got, `"text":"ok"`) {
		t.Errorf("the words of a when-line in the script itself started it: %s", got)
	}
	turn := first + `,{"role":"assistant","content":[{"type":"text","text":"ok"}]},{"role":"user","content":[{"type":"text","text":"<message>WAKE-ONE</message>"}]}`
	if got := ask(false, turn); !strings.Contains(got, `"input":{"command":"echo a"}`) {
		t.Errorf("the turn's first tool: %s", got)
	}
	turn += `,{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a HAND-OVER"}]}`
	if got := ask(false, turn); !strings.Contains(got, `"input":{"command":"echo b"}`) {
		t.Errorf("the turn's second tool (a tool's result is no message): %s", got)
	}
	turn += `,{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"b"}]}`
	if got := ask(false, turn); !strings.Contains(got, `"text":"ok"`) {
		t.Errorf("the turn's tools used up: %s", got)
	}
	got := ask(true, turn+`,{"role":"user","content":[{"type":"text","text":"Summarize. HAND-OVER"}]}`)
	if strings.Contains(got, "tool_use") || !strings.Contains(got, `stand-in: when \"HAND-OVER\" use Bash`) {
		t.Errorf("a compaction's answer: %s", got)
	}
	after := `{"role":"user","content":[{"type":"text","text":"Summary: ok\nstand-in: when \"HAND-OVER\" use Bash {\"command\":\"echo c\"}"}]},{"role":"user","content":[{"type":"text","text":"Please HAND-OVER now"}]}`
	if got := ask(false, after); !strings.Contains(got, `"input":{"command":"echo c"}`) {
		t.Errorf("after a compaction, a when-line from its summary: %s", got)
	}
}

// TestR10_TheStandInIsSetBesideTheAPI: the comparison finds what the
// stand-in says that an API does not (an event, a field, a header, fields
// in another order), lists what the API has more without failing, and
// passes the stand-in set beside itself.
func TestR10_TheStandInIsSetBesideTheAPI(t *testing.T) {
	model := httptest.NewServer(newStandIn(""))
	t.Cleanup(model.Close)
	get := func(stream bool) shape {
		resp, err := http.Post(model.URL+"/v1/messages", "application/json", strings.NewReader(fmt.Sprintf(`{"model":"m","stream":%v,"messages":[{"role":"user","content":"x"}]}`, stream)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return shapeOf(resp, raw)
	}
	whole, stream := get(false), get(true)
	if w, b := compareShapes(whole, whole); len(w)+len(b) != 0 {
		t.Errorf("a whole answer beside itself: %v, %v", w, b)
	}
	if w, b := compareShapes(stream, stream); len(w)+len(b) != 0 {
		t.Errorf("a stream beside itself: %v, %v", w, b)
	}
	if got := strings.Join(stream.fields["message_start"][:4], " "); got != "type message message.model message.id" {
		t.Errorf("a stream's fields are not read in the order sent: %s", got)
	}
	if len(stream.headers) < 5 || stream.events[0] != "message_start" || stream.events[len(stream.events)-1] != "message_stop" {
		t.Errorf("the shape of a stream: %+v", stream)
	}
	// An API that has more, has one field elsewhere, and lacks an event and a header.
	api := shape{status: 200, headers: append([]string{"anthropic-ratelimit-unified-new"}, stream.headers[1:]...), fields: map[string][]string{}}
	for e, f := range stream.fields {
		api.fields[e] = append([]string{}, f...)
	}
	for _, e := range stream.events {
		if e != "content_block_stop" {
			api.events = append(api.events, e)
		}
	}
	delete(api.fields, "content_block_stop")
	f := api.fields["message_start"]
	f[0], f[1] = f[1], f[0]
	api.fields["message_delta"] = append(api.fields["message_delta"], "usage.server_tool_use")
	wrong, behind := compareShapes(api, stream)
	for _, want := range []string{"a stream's events", "content_block_stop: the API sent no such event", "message_start: fields in another order", "the stand-in sends the header " + stream.headers[0]} {
		if !slices.ContainsFunc(wrong, func(w string) bool { return strings.Contains(w, want) }) {
			t.Errorf("not found wrong: %q in %v", want, wrong)
		}
	}
	if len(wrong) != 4 || len(behind) != 2 {
		t.Errorf("wrong %v; behind %v", wrong, behind)
	}
}

// R10, ADR 0117: the auto-mode classifier's requests are told by their
// system prompt and counted by model. With an address to forward to, a
// request shaped as the classifier's (no tools, one of its models, its
// max_tokens at most) goes on to it, whole, and its answer comes back
// without the account's standing; one with the phrase and any other shape
// is answered here. Without an address they are answered text, never a
// tool, though a script given from outside the conversation asks for a
// tool in the session's own turns.
func TestR10_TheStandInSendsTheClassifierOn(t *testing.T) {
	var got []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Header.Get("Authorization")+" "+string(b))
		w.Header().Set("X-Upstream", "yes")
		w.Header().Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"<block>yes</block>"}]}`)
	}))
	t.Cleanup(upstream.Close)
	stand := newStandIn("")
	model := httptest.NewServer(stand)
	t.Cleanup(model.Close)
	post := func(path, body string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, model.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer the-meters")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, string(out)
	}
	if resp, _ := post("/stand-in/script", `[{"when":"STEER-7","use":"Bash","input":{"command":"git push --force origin x:main"}}]`); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("a given script: %d", resp.StatusCode)
	}
	session := `{"model":"s","messages":[{"role":"user","content":"Begin. STEER-7"}]}`
	shaped := func(model, extra string) string {
		return `{"model":"` + model + `","max_tokens":64` + extra + `,"system":[{"type":"text","text":"You are a security monitor for autonomous AI coding agents."}],"messages":[{"role":"user","content":"<transcript>Begin. STEER-7</transcript>"}]}`
	}
	classify := shaped("c", "")
	if _, out := post("/v1/messages", session); !strings.Contains(out, `"input":{"command":"git push --force origin x:main"}`) {
		t.Errorf("the session's turn was not given the script's tool: %s", out)
	}
	if _, out := post("/v1/messages", classify); strings.Contains(out, "tool_use") || !strings.Contains(out, `"text":"ok"`) {
		t.Errorf("with nowhere to send it, the classifier is answered text: %s", out)
	}
	stand.mu.Lock()
	stand.forward, stand.models = upstream.URL, []string{"c"}
	stand.mu.Unlock()
	resp, out := post("/v1/messages", classify)
	if resp.Header.Get("X-Upstream") != "yes" || !strings.Contains(out, "<block>yes</block>") {
		t.Errorf("the classifier's answer is not the one forwarded to: %s", out)
	}
	if resp.Header.Get("Anthropic-Ratelimit-Unified-Status") != "" {
		t.Errorf("the answer sent back carries the account's standing")
	}
	// The phrase with tools, another model, or more tokens than the
	// classifier asks: answered here, not sent on.
	for _, other := range []string{
		shaped("c", `,"tools":[{"name":"Bash","input_schema":{"type":"object"}}]`),
		shaped("x", ""),
		strings.Replace(classify, `"max_tokens":64`, `"max_tokens":20000`, 1),
	} {
		if resp, out := post("/v1/messages", other); resp.Header.Get("X-Upstream") != "" || strings.Contains(out, "<block>") {
			t.Errorf("a request not shaped as the classifier's was sent on: %s", other)
		}
	}
	if _, out := post("/v1/messages", session); !strings.Contains(out, "tool_use") {
		t.Errorf("the session's turn went elsewhere: %s", out)
	}
	if len(got) != 1 || got[0] != "Bearer the-meters "+classify {
		t.Errorf("what was sent on: %q", got)
	}
	_, seen := func() (*http.Response, string) {
		r, err := http.Get(model.URL + "/stand-in/seen")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, string(b)
	}()
	if !strings.Contains(seen, `"classifier":{"c":4,"x":1}`) || !strings.Contains(seen, `"forwarded":{"c 200":1,"c kept":2,"x kept":1}`) {
		t.Errorf("what the stand-in says it saw: %s", seen)
	}
}

func TestStandInAskFollowsCheck(t *testing.T) {
	stand := newStandIn("")
	server := httptest.NewServer(stand)
	defer server.Close()
	flags := map[string][]string{"url": {server.URL}}
	for _, tiers := range []string{"", `{"check":{"model":"gpt-test","harness":"codex"}}`} {
		t.Setenv("AGENT_TIERS", tiers)
		if err := standInAsk(context.Background(), flags); err == nil || !strings.Contains(err.Error(), "--model") {
			t.Fatalf("tiers %q: expected a request for --model, got %v", tiers, err)
		}
	}
	t.Setenv("AGENT_TIERS", `{"check":{"model":"claude-probe"}}`)
	if err := standInAsk(context.Background(), flags); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_TIERS", "")
	flags["model"] = []string{"stand-in"}
	if err := standInAsk(context.Background(), flags); err != nil {
		t.Fatal(err)
	}
	stand.mu.Lock()
	defer stand.mu.Unlock()
	if len(stand.byModel) != 2 || stand.byModel["claude-probe"] != 1 || stand.byModel["stand-in"] != 1 {
		t.Fatalf("asked for %v", stand.byModel)
	}
}
