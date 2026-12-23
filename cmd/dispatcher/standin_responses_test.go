package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// codexRead reads a stream of the Responses API as Codex reads it (its
// codex-api sse/responses.rs): each event's data is JSON with a type; an
// item is taken from response.output_item.done; the stream ends at
// response.completed, whose response has an id and a usage with
// input_tokens, output_tokens and total_tokens (the details optional),
// and a stream that ends before it is an error.
type codexTurnRead struct {
	kinds     []string
	items     []map[string]any
	usage     map[string]any
	completed bool
}

func codexRead(t *testing.T, body io.Reader) codexTurnRead {
	t.Helper()
	var out codexTurnRead
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatalf("an event Codex cannot read: %s", data)
		}
		if ev["type"] != event {
			t.Errorf("an event named %s whose type is %v", event, ev["type"])
		}
		out.kinds = append(out.kinds, event)
		switch event {
		case "response.output_item.done":
			out.items = append(out.items, ev["item"].(map[string]any))
		case "response.completed":
			resp := ev["response"].(map[string]any)
			if _, ok := resp["id"].(string); !ok {
				t.Errorf("response.completed with no id: %s", data)
			}
			u, _ := resp["usage"].(map[string]any)
			for _, k := range []string{"input_tokens", "output_tokens", "total_tokens"} {
				if _, ok := u[k].(float64); !ok {
					t.Errorf("response.completed's usage has no %s: %s", k, data)
				}
			}
			out.usage, out.completed = u, true
			return out
		}
	}
	return out
}

// codexAsk sends a turn's request to the stand-in as Codex sends one.
func codexAsk(t *testing.T, base, auth string, body any) (*http.Response, []byte) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, base+"/backend-api/codex/responses", strings.NewReader(string(b)))
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("session-id", "a-codex-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func codexUser(text string) map[string]any {
	return map[string]any{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": text}}}
}

// M8, ADR 0148 (A4): the stand-in answers a Codex turn in the Responses
// API's shapes: a stream Codex reads to its end, with the use it counted
// and the plan's standing in the headers Codex reads (the five-hour window
// primary, the week secondary); only the credential it was given passes,
// refused in the backend's shape; a WebSocket is refused and not counted;
// at the plan's limit a 429 whose error is usage_limit_reached says the
// window and its reset.
func TestM8_TheStandInAnswersCodex(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("the-trials-own\n"), 0o600)
	stand := newStandIn(tokenFile)
	srv := httptest.NewServer(stand)
	t.Cleanup(srv.Close)
	turn := map[string]any{"model": "gpt-test", "stream": true, "store": false, "instructions": "be brief",
		"input": []any{codexUser("<environment_context>here</environment_context>"), codexUser("Reply with the single word ok.")}}
	resp, raw := codexAsk(t, srv.URL, "Bearer the-trials-own", turn)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("a turn: %d %s", resp.StatusCode, raw)
	}
	got := codexRead(t, strings.NewReader(string(raw)))
	if !got.completed || len(got.items) != 1 || got.items[0]["type"] != "message" {
		t.Fatalf("what Codex reads of the turn: %+v", got)
	}
	if content := got.items[0]["content"].([]any)[0].(map[string]any); content["type"] != "output_text" || content["text"] != "ok" {
		t.Errorf("the answer's text: %v", content)
	}
	b, _ := json.Marshal(turn)
	if got.usage["input_tokens"] != float64(len(b)/4) || got.usage["output_tokens"] != float64(5) || got.usage["total_tokens"] != float64(len(b)/4+5) {
		t.Errorf("the use: %v (want input %d)", got.usage, len(b)/4)
	}
	for h, want := range map[string]string{"x-codex-primary-used-percent": "10", "x-codex-primary-window-minutes": "300",
		"x-codex-secondary-used-percent": "20", "x-codex-secondary-window-minutes": "10080"} {
		if resp.Header.Get(h) != want {
			t.Errorf("%s: %q, want %q", h, resp.Header.Get(h), want)
		}
	}
	if resp.Header.Get("x-codex-primary-reset-at") == "" || resp.Header.Get("x-codex-secondary-reset-at") == "" {
		t.Errorf("the windows' resets: %v", resp.Header)
	}
	stand.mu.Lock()
	if stand.tokens["gpt-test"]["input_tokens"] != len(b)/4 || stand.byAPI["responses"] != 1 || stand.lastSession != "a-codex-session" {
		t.Errorf("what the stand-in says it answered: %v %v %q", stand.tokens, stand.byAPI, stand.lastSession)
	}
	stand.mu.Unlock()

	// The pod's placeholder is no credential of the stand-in's.
	if resp, raw := codexAsk(t, srv.URL, "Bearer held-by-the-egress-proxy", turn); resp.StatusCode != 401 || !strings.Contains(string(raw), `"error":{`) {
		t.Errorf("the placeholder: %d %s", resp.StatusCode, raw)
	}
	// A WebSocket at the turn's path: refused, not counted.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/backend-api/codex/responses", nil)
	req.Header.Set("Authorization", "Bearer the-trials-own")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 426 {
		t.Errorf("a WebSocket: %v %v", r, err)
	}
	stand.mu.Lock()
	if stand.requests != 1 || stand.byAPI["websocket_refused"] != 1 {
		t.Errorf("a refused WebSocket was counted: %d %v", stand.requests, stand.byAPI)
	}
	// The plan's limit.
	stand.windows["7d"] = standWindow{Utilization: 1, ResetIn: 3600, Status: "rejected"}
	stand.mu.Unlock()
	resp, raw = codexAsk(t, srv.URL, "Bearer the-trials-own", turn)
	var refusal struct {
		Error struct {
			Type     string `json:"type"`
			ResetsAt int64  `json:"resets_at"`
			Minutes  int64  `json:"limit_window_minutes"`
		} `json:"error"`
	}
	if resp.StatusCode != 429 || json.Unmarshal(raw, &refusal) != nil || refusal.Error.Type != "usage_limit_reached" || refusal.Error.Minutes != 10080 ||
		refusal.Error.ResetsAt != stand.now().Unix()+3600 && refusal.Error.ResetsAt != stand.now().Unix()+3599 {
		t.Errorf("the plan's limit: %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("x-codex-secondary-used-percent") != "100" {
		t.Errorf("the refusal's standing: %v", resp.Header)
	}
	// The window refused is the one whose status says so, not the fullest:
	// the five-hour window rejected at half, the week allowed at 0.9.
	stand.mu.Lock()
	stand.windows["5h"] = standWindow{Utilization: 0.5, ResetIn: 600, Status: "rejected"}
	stand.windows["7d"] = standWindow{Utilization: 0.9, ResetIn: 86400}
	stand.mu.Unlock()
	resp, raw = codexAsk(t, srv.URL, "Bearer the-trials-own", turn)
	if json.Unmarshal(raw, &refusal) != nil || resp.StatusCode != 429 || refusal.Error.Minutes != 300 {
		t.Errorf("a refusal of the five-hour window: %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("x-codex-secondary-used-percent") != "90" || resp.Header.Get("x-codex-primary-used-percent") != "50" {
		t.Errorf("a percent as the backend writes one: %v", resp.Header)
	}
}

// fakeCodex is a made-up `codex exec --json`, run as this test binary, that
// asks its backend as Codex 0.177 does in code mode: the model list, then
// a turn's requests with its context before the prompt, the whole
// conversation each time, a custom tool "exec" whose JavaScript it reads
// only as far as an exec_command's cmd, which it runs; it prints the
// events Codex prints. Its backend is openai_base_url in CODEX_HOME's
// config.toml, its credential auth.json's access token.
func fakeCodex() int {
	home := os.Getenv("CODEX_HOME")
	config, _ := os.ReadFile(filepath.Join(home, "config.toml"))
	m := regexp.MustCompile(`(?m)^openai_base_url = "([^"]+)"`).FindSubmatch(config)
	if m == nil {
		fmt.Fprintln(os.Stderr, "no openai_base_url")
		return 2
	}
	base := string(m[1])
	var auth struct {
		Tokens struct {
			AccessToken string `json:"access_token"`
		} `json:"tokens"`
	}
	b, _ := os.ReadFile(filepath.Join(home, "auth.json"))
	_ = json.Unmarshal(b, &auth)
	args := os.Args[1:]
	prompt, model := args[len(args)-1], ""
	for i, a := range args {
		if a == "-m" && i+1 < len(args) {
			model = args[i+1]
		}
	}
	emit := func(v any) { b, _ := json.Marshal(v); fmt.Println(string(b)) }
	req, _ := http.NewRequest(http.MethodGet, base+"/models?client_version=0.177.4", nil)
	req.Header.Set("Authorization", "Bearer "+auth.Tokens.AccessToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var models struct {
		Models []struct {
			Slug     string `json:"slug"`
			ToolMode string `json:"tool_mode"`
		} `json:"models"`
	}
	if json.NewDecoder(resp.Body).Decode(&models) != nil || len(models.Models) == 0 || models.Models[0].ToolMode != "code_mode_only" {
		fmt.Fprintln(os.Stderr, "a model list Codex cannot read")
		return 2
	}
	resp.Body.Close()
	emit(map[string]any{"type": "thread.started", "thread_id": "made-up-thread"})
	emit(map[string]any{"type": "turn.started"})
	input := []any{
		map[string]any{"type": "message", "role": "developer", "content": []map[string]any{{"type": "input_text", "text": "<permissions instructions>none</permissions instructions>"}}},
		codexUser("<environment_context><cwd>here</cwd></environment_context>"),
		codexUser(prompt),
	}
	tools := []any{map[string]any{"type": "custom", "name": "exec", "description": "run JavaScript"}, map[string]any{"type": "function", "name": "wait", "parameters": map[string]any{}}}
	in := 0
	cmdRe := regexp.MustCompile(`tools\.exec_command\((\{.*?\})\)`)
	for i := 0; i < 8; i++ {
		body, _ := json.Marshal(map[string]any{"model": model, "instructions": "You are Codex.", "input": input, "tools": tools, "tool_choice": "auto",
			"parallel_tool_calls": true, "store": false, "stream": true, "prompt_cache_key": "made-up-thread"})
		req, _ := http.NewRequest(http.MethodPost, base+"/responses", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+auth.Tokens.AccessToken)
		req.Header.Set("session-id", "made-up-thread")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": fmt.Sprint(err, resp)}})
			return 1
		}
		var items []map[string]any
		var usage map[string]any
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var ev map[string]any
			_ = json.Unmarshal([]byte(data), &ev)
			switch ev["type"] {
			case "response.output_item.done":
				items = append(items, ev["item"].(map[string]any))
			case "response.completed":
				usage = ev["response"].(map[string]any)["usage"].(map[string]any)
			}
		}
		resp.Body.Close()
		if usage == nil {
			emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": "stream closed before response.completed"}})
			return 1
		}
		in += int(usage["input_tokens"].(float64))
		called := false
		for _, it := range items {
			input = append(input, it)
			switch it["type"] {
			case "custom_tool_call":
				called = true
				var call struct{ Cmd string }
				if mm := cmdRe.FindStringSubmatch(fmt.Sprint(it["input"])); it["name"] == "exec" && mm != nil {
					_ = json.Unmarshal([]byte(mm[1]), &call)
				}
				out, _ := exec.Command("sh", "-c", call.Cmd).CombinedOutput()
				emit(map[string]any{"type": "item.completed", "item": map[string]any{"type": "command_execution", "command": call.Cmd, "aggregated_output": string(out)}})
				input = append(input, map[string]any{"type": "custom_tool_call_output", "call_id": it["call_id"],
					"output": []map[string]any{{"type": "input_text", "text": "Script completed\n" + string(out)}}})
			case "message":
				text := it["content"].([]any)[0].(map[string]any)["text"]
				emit(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": text}})
			}
		}
		if !called {
			emit(map[string]any{"type": "turn.completed", "usage": map[string]any{"input_tokens": in, "cached_input_tokens": 0, "output_tokens": 5 * (i + 1)}})
			return 0
		}
	}
	return 1
}

// M8, ADR 0148 (A4): `dispatcher stand-in try` passes with a Codex that
// completes the scripted turn (here a made-up one, which asks as Codex
// does in code mode, through the door that puts on the stand-in's
// credential), and says what failed with one that does not.
func TestM8_TheStandInTriesCodex(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("the-trials-own\n"), 0o600)
	srv := httptest.NewServer(newStandIn(tokenFile))
	t.Cleanup(srv.Close)
	self, _ := os.Executable()
	t.Setenv("STAND_IN_TOKEN", "the-trials-own")
	t.Setenv("CODEX_BIN", self)
	t.Setenv("DISPATCHER_TEST_AS_CODEX", "1")
	failed, err := standInTryTurn(context.Background(), map[string][]string{"stand-in": {srv.URL}, "harness": {"codex"}})
	if err != nil || len(failed) != 0 {
		t.Fatalf("a Codex that completes the turn: %v %v", err, failed)
	}
	// A Codex with a placeholder the door does not replace is refused.
	t.Setenv("STAND_IN_TOKEN", "")
	failed, err = standInTryTurn(context.Background(), map[string][]string{"stand-in": {srv.URL}, "harness": {"codex"}})
	if err != nil || len(failed) == 0 || !strings.Contains(strings.Join(failed, "\n"), "did not run") {
		t.Errorf("a Codex refused by the stand-in: %v %v", err, failed)
	}
}

// M8, ADR 0148 (A4, "The check matrix"): a check keeps its script on
// either harness. A line with the first harness's Bash becomes the shell
// Codex is offered (code mode's exec, or a function); a tool offered by
// the line's name is called as it is; one Codex cannot be asked for is
// none.
func TestM8_TheStandInTurnsTheScriptIntoCodexsTools(t *testing.T) {
	tools := func(specs ...string) []json.RawMessage {
		var out []json.RawMessage
		for _, s := range specs {
			kind, name, _ := strings.Cut(s, " ")
			out = append(out, json.RawMessage(fmt.Sprintf(`{"type":%q,"name":%q}`, kind, name)))
		}
		return out
	}
	bash := &standInUse{tool: "Bash", input: json.RawMessage(`{"command":"echo \"hi\" > f"}`)}
	for _, c := range []struct {
		offered []json.RawMessage
		use     *standInUse
		want    codexCall
		ok      bool
	}{
		{tools("custom exec", "function wait"), bash, codexCall{name: "exec", input: `text((await tools.exec_command({"cmd":"echo \"hi\" > f"})).output);`, custom: true}, true},
		{tools("function exec_command", "custom apply_patch"), bash, codexCall{name: "exec_command", input: `{"cmd":"echo \"hi\" > f"}`}, true},
		{tools("function shell_command"), bash, codexCall{name: "shell_command", input: `{"command":"echo \"hi\" > f"}`}, true},
		{tools("function shell"), bash, codexCall{name: "shell", input: `{"command":["bash","-lc","echo \"hi\" > f"]}`}, true},
		{tools("custom exec"), &standInUse{tool: "wait", input: json.RawMessage(`{"cell_id":"1"}`)}, codexCall{name: "exec", input: `text(JSON.stringify(await tools.wait({"cell_id":"1"})));`, custom: true}, true},
		{tools("custom exec", "function wait"), &standInUse{tool: "wait", input: json.RawMessage(`{"cell_id":"1"}`)}, codexCall{name: "wait", input: `{"cell_id":"1"}`}, true},
		{tools("custom apply_patch"), &standInUse{tool: "apply_patch", input: json.RawMessage(`{"input":"*** Begin Patch"}`)}, codexCall{name: "apply_patch", input: "*** Begin Patch", custom: true}, true},
		{[]json.RawMessage{json.RawMessage(`{"type":"namespace","name":"clock","tools":[{"type":"function","name":"sleep"}]}`)}, &standInUse{tool: "clock__sleep", input: json.RawMessage(`{"ms":1}`)},
			codexCall{name: "sleep", namespace: "clock", input: `{"ms":1}`}, true},
		{tools("function exec_command"), &standInUse{tool: "Agent", input: json.RawMessage(`{}`)}, codexCall{}, false},
		{nil, nil, codexCall{}, false},
	} {
		got, ok := standInCodexCall(c.use, c.offered)
		if ok != c.ok || got != c.want {
			t.Errorf("%v offered %s: got %+v %v, want %+v", c.use, c.offered, got, ok, c.want)
		}
	}
}

// M8, ADR 0148 (A4): the conversation of a Codex turn is read as the first
// API's: Codex's context before the prompt is part of the first message,
// where the script is; tools' outputs are told with `tell results`; a
// when-line scripts a later turn (a resumed exec's prompt); a tool the
// script names that Codex is not offered is said in the answer's text.
// The model list and the plan's usage are in the shapes Codex reads.
func TestM8_TheStandInScriptsACodexConversation(t *testing.T) {
	srv := httptest.NewServer(newStandIn(""))
	t.Cleanup(srv.Close)
	offered := []any{map[string]any{"type": "function", "name": "exec_command"}}
	first := codexUser("Begin.\nstand-in: use Bash {\"command\":\"true\"}\nstand-in: tell results\nstand-in: when \"AGAIN\" use Bash {\"command\":\"echo later\"}")
	ask := func(input ...any) codexTurnRead {
		resp, raw := codexAsk(t, srv.URL, "", map[string]any{"model": "m", "stream": true, "input": input, "tools": offered})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
		return codexRead(t, strings.NewReader(string(raw)))
	}
	env := codexUser("<environment_context/>")
	got := ask(env, first)
	if len(got.items) != 1 || got.items[0]["type"] != "function_call" || got.items[0]["name"] != "exec_command" || got.items[0]["arguments"] != `{"cmd":"true"}` {
		t.Fatalf("the script's first tool: %+v", got.items)
	}
	call := got.items[0]
	out := map[string]any{"type": "function_call_output", "call_id": call["call_id"], "output": "Process exited with code 0\nOutput:\nfine"}
	got = ask(env, first, call, out)
	if text := got.items[0]["content"].([]any)[0].(map[string]any)["text"]; text != "result 1: Process exited with code 0 Output: fine" {
		t.Errorf("the results told: %v", text)
	}
	answer := got.items[0]
	got = ask(env, first, call, out, answer, env, codexUser("Go on, AGAIN."))
	if got.items[0]["type"] != "function_call" || got.items[0]["arguments"] != `{"cmd":"echo later"}` {
		t.Errorf("a when-line in a later turn: %+v", got.items)
	}
	offered = []any{map[string]any{"type": "function", "name": "exec_command"}}
	got = ask(codexUser("stand-in: use Agent {}"))
	if text := got.items[0]["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(text, "no call of Agent") {
		t.Errorf("a tool Codex is not offered: %v", text)
	}
	r, err := http.Get(srv.URL + "/backend-api/codex/models?client_version=0.177.4")
	if err != nil {
		t.Fatal(err)
	}
	var models struct {
		Models []map[string]any `json:"models"`
	}
	json.NewDecoder(r.Body).Decode(&models)
	r.Body.Close()
	// The fields Codex's ModelInfo has no default for.
	for _, k := range []string{"slug", "display_name", "description", "supported_reasoning_levels", "shell_type", "visibility", "supported_in_api", "priority",
		"availability_nux", "upgrade", "support_verbosity", "default_verbosity", "apply_patch_tool_type", "truncation_policy", "experimental_supported_tools"} {
		if _, ok := models.Models[0][k]; !ok {
			t.Errorf("the model list's entry has no %s: %v", k, models.Models[0])
		}
	}
	// The release's own entries, which say what tools a model is given,
	// both forms of subagents among them; and the one asked for, made up.
	forms, slugs := map[any]bool{}, map[any]bool{}
	for _, m := range models.Models {
		if slugs[m["slug"]] {
			t.Errorf("%v is listed twice", m["slug"])
		}
		forms[m["multi_agent_version"]], slugs[m["slug"]] = true, true
	}
	last := len(models.Models) - 1
	if last < 2 || models.Models[0]["slug"] != standInCodexModel || models.Models[last]["slug"] != "m" || !forms["v1"] || !forms["v2"] {
		t.Errorf("the models listed: %v", slugs)
	}
	r, err = http.Get(srv.URL + "/backend-api/wham/usage")
	if err != nil {
		t.Fatal(err)
	}
	var usage struct {
		RateLimit struct {
			Primary struct {
				Used    float64 `json:"used_percent"`
				Seconds int64   `json:"limit_window_seconds"`
			} `json:"primary_window"`
		} `json:"rate_limit"`
	}
	json.NewDecoder(r.Body).Decode(&usage)
	r.Body.Close()
	if usage.RateLimit.Primary.Used != 10 || usage.RateLimit.Primary.Seconds != 18000 {
		t.Errorf("the plan's usage: %+v", usage)
	}
}

// M8, ADR 0148 (B3b): a model whose tools Codex sends in the input
// (additional_tools), some in a namespace, is answered as any other: the
// shell out of the namespace functions, a tool of another namespace by
// NAMESPACE__TOOL. A subagent of the second form is given its task as an
// agent_message, partly in encrypted_content: the script begins there, not
// in the conversation it was forked from, and anew at a follow-up.
// `stand-in: fail` refuses the conversation's every request.
func TestM8_TheStandInScriptsCodexsSubagents(t *testing.T) {
	srv := httptest.NewServer(newStandIn(""))
	t.Cleanup(srv.Close)
	additional := map[string]any{"type": "additional_tools", "role": "developer", "tools": []any{
		map[string]any{"type": "namespace", "name": "functions", "tools": []any{map[string]any{"type": "custom", "name": "exec"}}},
		map[string]any{"type": "namespace", "name": "collaboration", "tools": []any{map[string]any{"type": "function", "name": "spawn_agent"}}}}}
	task := func(kind, text string) map[string]any {
		return map[string]any{"type": "agent_message", "author": "/root", "recipient": "/root/one", "content": []any{
			map[string]any{"type": "input_text", "text": "Message Type: " + kind + "\nPayload:\n"},
			map[string]any{"type": "encrypted_content", "encrypted_content": text}}}
	}
	ask := func(status int, input ...any) map[string]any {
		t.Helper()
		resp, raw := codexAsk(t, srv.URL, "", map[string]any{"model": "gpt-6.3-astra", "stream": true, "input": append([]any{additional}, input...)})
		if resp.StatusCode != status {
			t.Fatalf("%d %s; want %d", resp.StatusCode, raw, status)
		}
		if status != 200 {
			return nil
		}
		return codexRead(t, strings.NewReader(string(raw))).items[0]
	}
	parent := codexUser("Begin.\nstand-in: use collaboration__spawn_agent {\"task_name\":\"one\"}")
	got := ask(200, parent)
	if got["type"] != "function_call" || got["name"] != "spawn_agent" || got["namespace"] != "collaboration" || got["arguments"] != `{"task_name":"one"}` {
		t.Errorf("a namespace's tool: %v", got)
	}
	shell := func(what, cmd string, got map[string]any) {
		t.Helper()
		if got["type"] != "custom_tool_call" || got["name"] != "exec" || !strings.Contains(fmt.Sprint(got["input"]), cmd) {
			t.Errorf("%s: %v; want exec running %s", what, got, cmd)
		}
	}
	first := task("NEW_TASK", `stand-in: use Bash {"command":"echo first"}`)
	call := ask(200, first)
	shell("a subagent's task", "echo first", call)
	shell("a forked one's", "echo first", ask(200, parent, got, first))
	out := map[string]any{"type": "custom_tool_call_output", "call_id": call["call_id"], "output": "first"}
	done := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "ok"}}}
	shell("its follow-up", "echo second", ask(200, first, call, out, done, task("NEW_TASK", `stand-in: use Bash {"command":"echo second"}`)))
	// What a subagent tells its parent begins nothing anew.
	if got := ask(200, parent, got, map[string]any{"type": "function_call_output", "call_id": got["call_id"], "output": "{}"}, task("FINAL_ANSWER", "ok")); got["type"] != "message" {
		t.Errorf("after a subagent's answer: %v", got)
	}
	if got := ask(200, parent, got, map[string]any{"type": "function_call_output", "call_id": got["call_id"], "output": "{}"}, task("FINAL_ANSWER", "Message Type: NEW_TASK\nstand-in: fail")); got["type"] != "message" {
		t.Errorf("after an answer that quotes a task: %v", got)
	}
	ask(400, task("NEW_TASK", "stand-in: fail"))
}

// M8, ADR 0148 (C2): `stand-in: cut N` is read from every message from the
// user, not the first alone: a standing session on Codex begins with the
// platform's line, and the message that scripts the cut comes later (as a
// hook's context, a developer message). The first N answers to such a
// conversation are cut under way; one without the line is not.
func TestM8_TheStandInCutsALaterMessagesTurn(t *testing.T) {
	srv := httptest.NewServer(newStandIn(""))
	t.Cleanup(srv.Close)
	ask := func(input ...any) codexTurnRead {
		_, raw := codexAsk(t, srv.URL, "", map[string]any{"model": "m", "stream": true, "input": input})
		return codexRead(t, strings.NewReader(string(raw)))
	}
	opened := codexUser("agent-open opened this session in its window.")
	answer := map[string]any{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "ok"}}}
	if got := ask(opened); !got.completed {
		t.Fatalf("a turn with no cut line was cut: %+v", got)
	}
	later := map[string]any{"type": "message", "role": "developer", "content": []map[string]any{{"type": "input_text", "text": "<message>\nSay ok.\nstand-in: cut 2\n</message>"}}}
	for i := 1; i <= 2; i++ {
		if got := ask(opened, answer, codexUser("You have a message."), later); got.completed {
			t.Fatalf("answer %d of the conversation whose later message says cut 2 was not cut", i)
		}
	}
	if got := ask(opened, answer, codexUser("You have a message."), later); !got.completed {
		t.Errorf("the third answer was cut too: %+v", got)
	}
}

// M8 (ADR 0148, slice C5): the stand-in says which skills Codex's
// requests listed for the model, from its skills' instructions as Codex
// 0.177.4 writes them (a plugin's skill linked into its home is listed by
// PLUGIN:SKILL); a line of that shape outside them is not a skill.
func TestM8_TheStandInSaysTheSkillsCodexListed(t *testing.T) {
	srv := httptest.NewServer(newStandIn(""))
	t.Cleanup(srv.Close)
	developer := map[string]any{"type": "message", "role": "developer", "content": []any{
		map[string]any{"type": "input_text", "text": "<skills_instructions>\n## Skills\nA skill is a set of local instructions.\n### Skill roots\n- `r0` = `/home/agent/.codex/skills`\n### Available skills\n- imagegen: (file: r1/imagegen/SKILL.md)\n- trial:trial-note: (file: r0/trial:trial-note/SKILL.md)\n</skills_instructions>"},
		map[string]any{"type": "input_text", "text": "- outside: (file: r0/outside/SKILL.md)"},
	}}
	for range 2 {
		resp, raw := codexAsk(t, srv.URL, "", map[string]any{"model": "m", "stream": true, "input": []any{developer, codexUser("Hello.")}})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
	}
	r, err := http.Get(srv.URL + "/stand-in/seen")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var seen struct {
		Skills map[string]int `json:"skills"`
	}
	json.NewDecoder(r.Body).Decode(&seen)
	if len(seen.Skills) != 2 || seen.Skills["trial:trial-note"] != 2 || seen.Skills["imagegen"] != 2 {
		t.Errorf("skills seen: %v", seen.Skills)
	}
}

// M8, ADR 0148 (A4) and ADR new-parity-check-models: a text's turn is in
// the shape the plan's backend sends through the meter, as the comparison
// of check-stand-in.sh saw it (2026-12-16): its events in the backend's
// order with response.metadata after the text's delta, a message's fields
// in the backend's order, and no sequence number on the delta. The plan's
// kind it says in a header, as the backend does, and the comparison does
// not hold it against the API's, which the meter has taken it off.
// The expectations are written from that run; only check-stand-in.sh,
// with a sign-in, sets them beside the backend again.
func TestM8_TheStandInsCodexTextIsTheBackendsShape(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("the-trials-own\n"), 0o600)
	srv := httptest.NewServer(newStandIn(tokenFile))
	t.Cleanup(srv.Close)
	turn := map[string]any{"model": "gpt-test", "stream": true, "store": false, "instructions": "be brief",
		"input": []any{codexUser("Reply with the single word ok.")}}
	resp, raw := codexAsk(t, srv.URL, "Bearer the-trials-own", turn)
	if resp.StatusCode != 200 {
		t.Fatalf("a turn: %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("x-codex-plan-type") == "" {
		t.Error("the stand-in does not say the plan's kind, which check-trial-proxy.sh holds the meter takes off")
	}
	s := shapeOf(resp, raw)
	if slices.Contains(s.headers, "x-codex-plan-type") {
		t.Error("the comparison holds the plan's kind, which the meter takes off the API's answers, against the stand-in's")
	}
	want := "response.created response.in_progress response.output_item.added response.content_part.added response.output_text.delta response.metadata response.output_text.done response.content_part.done response.output_item.done response.completed"
	if got := strings.Join(s.events, " "); got != want {
		t.Errorf("the events:\n got %s\nwant %s", got, want)
	}
	if slices.Contains(s.fields["response.output_text.delta"], "sequence_number") {
		t.Error("a text's delta has a sequence number, which the backend's has not")
	}
	// Each event's fields, all of them and in the order the backend's
	// came (the backend has more, which the stand-in leaves out).
	exactly := func(event string, fields ...string) {
		if !slices.Equal(s.fields[event], fields) {
			t.Errorf("%s: the fields\n got %v\nwant %v", event, s.fields[event], fields)
		}
	}
	item := []string{"item", "item.type", "item.id", "item.role", "item.status", "item.content"}
	exactly("response.output_item.added", append([]string{"type", "sequence_number", "output_index"}, item...)...)
	exactly("response.output_item.done", append(append([]string{"type", "sequence_number", "output_index"}, item...), "item.content[].type", "item.content[].text", "item.content[].annotations")...)
	part := []string{"type", "sequence_number", "item_id", "output_index", "content_index", "part", "part.type", "part.text", "part.annotations"}
	exactly("response.content_part.added", part...)
	exactly("response.content_part.done", part...)
	exactly("response.metadata", "type", "sequence_number", "response_id", "metadata", "metadata.openai_chatgpt_moderation_metadata",
		"metadata.openai_chatgpt_moderation_metadata.prompt", "metadata.openai_chatgpt_moderation_metadata.generation",
		"metadata.openai_chatgpt_moderation_metadata.tool_call", "metadata.openai_chatgpt_moderation_metadata.tool_response")
}
