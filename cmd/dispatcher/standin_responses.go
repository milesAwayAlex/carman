package main

// The stand-in's second API (ADR 0148, decision 3; slice A4): the backend a
// ChatGPT plan's Codex asks, in its shapes, so that the meter, the proxy
// and a real Codex can be tried with no model and no sign-in. Its paths are
// the backend's own, so that a proxy that sends the plan's host here needs
// no rewriting:
//
//	POST /backend-api/codex/responses    a turn's request: a stream of the Responses API's
//	                                     events, its use in response.completed, the standing
//	                                     in x-codex-* headers on every answer
//	GET  /backend-api/codex/responses    with Upgrade (a WebSocket): refused, 426, uncounted,
//	                                     so Codex asks over HTTP at once
//	GET  /backend-api/codex/models       the model list
//	GET  /backend-api/wham/settings/user the account's settings: the least Codex takes
//	GET  /backend-api/wham/usage         the plan's standing, as a reading asks it
//
// The script is the first API's (standin.go): the lines of the
// conversation's first message from the user, `stand-in: use TOOL {...}`
// with the first harness's tools, which the stand-in turns into a call of
// a tool the request offers (standInCodexCall), `tell results`, `when`,
// `slow` and `cut`; and `stand-in: fail`, this API's alone, refuses the
// conversation's every request, a turn (a subagent's, say) that fails. A
// tool of a namespace is named NAMESPACE__TOOL. Its standing is the same windows, its accounts the same
// credentials: 5h is the primary window (300 minutes), 7d the secondary
// (10080), a utilization of 0.4 a used percent of 40.

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// standInCodexPlan is the plan's kind the stand-in's answers name, as the
// backend's do (x-codex-plan-type); made up. The meter in front of it takes
// the header off (ADR 0148, A5), which check-trial-proxy.sh holds.
const standInCodexPlan = "plus"

// codexWindows are the windows of the first API's names as the backend
// sends them: the slot of the headers and the window's length in minutes.
var codexWindows = []struct {
	name, slot string
	minutes    int64
}{{"5h", "primary", 300}, {"7d", "secondary", 10080}}

// codexHeaders put the plan's standing on an answer as the backend sends it
// on every one, and say whether the request is refused for the plan's
// limit, and by which window (its minutes and reset): a window whose own
// status is rejected (the fullest, where several are), or, with the
// account's status rejected and no window's, the fullest window (the
// five-hour one where there is none).
func (s *standIn) codexHeaders(h http.Header, account string) (refused bool, minutes, reset int64) {
	now := s.now()
	status, windows := s.status, s.windows
	if s.codexWindows != nil {
		status, windows = s.codexStatus, s.codexWindows
	} else if account != "" {
		a := s.account(account)
		status, windows = a.status, a.windows
	}
	own, any := -1.0, -1.0 // the fullest rejected window, the fullest window
	var ownMin, ownAt, anyMin, anyAt int64
	for _, cw := range codexWindows {
		w, ok := windows[cw.name]
		if !ok {
			continue
		}
		at := now.Unix() + w.ResetIn
		// Two places at most, as a person writes a percent.
		h.Set("x-codex-"+cw.slot+"-used-percent", strconv.FormatFloat(math.Round(w.Utilization*10000)/100, 'f', -1, 64))
		h.Set("x-codex-"+cw.slot+"-window-minutes", strconv.FormatInt(cw.minutes, 10))
		h.Set("x-codex-"+cw.slot+"-reset-at", strconv.FormatInt(at, 10))
		if w.Status == "rejected" && w.Utilization > own {
			own, ownMin, ownAt = w.Utilization, cw.minutes, at
		}
		if w.Utilization > any {
			any, anyMin, anyAt = w.Utilization, cw.minutes, at
		}
	}
	h.Set("x-codex-plan-type", standInCodexPlan)
	switch {
	case own >= 0:
		return true, ownMin, ownAt
	case status != "rejected":
		return false, 0, 0
	case any >= 0:
		return true, anyMin, anyAt
	}
	return true, 300, now.Unix() + 3*3600
}

// codexError is an error in the shape the backend answers with and Codex
// reads (its api_bridge): {"error": {"type", "code", "message", ...}}.
func codexError(w http.ResponseWriter, code int, kind, msg string, extra map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	e := map[string]any{"type": kind, "code": kind, "message": msg}
	for k, v := range extra {
		e[k] = v
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": e})
}

// serveCodex answers the second API's paths, the credential taken.
func (s *standIn) serveCodex(w http.ResponseWriter, r *http.Request, account string) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case path == "/backend-api/codex/responses" && r.Header.Get("Upgrade") != "":
		// A WebSocket: refused and not counted, with 426, on which Codex
		// asks over HTTP at once (on another refusal it tries five times,
		// some seven seconds, first).
		s.mu.Lock()
		s.count("websocket_refused")
		s.mu.Unlock()
		codexError(w, http.StatusUpgradeRequired, "websocket_refused", "the stand-in answers over HTTP only", nil)
	case path == "/backend-api/codex/responses" && r.Method == http.MethodPost:
		s.codexTurn(w, r, account)
	case path == "/backend-api/codex/models" && r.Method == http.MethodGet:
		s.codexModels(w, r)
	case path == "/backend-api/wham/settings/user" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}\n")
	case path == "/backend-api/wham/usage" && r.Method == http.MethodGet:
		s.codexUsage(w, account)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"detail":"Not Found"}`+"\n")
	}
}

// count adds one to a count of what the second API was asked; s.mu held.
func (s *standIn) count(what string) {
	if s.byAPI == nil {
		s.byAPI = map[string]int{}
	}
	s.byAPI[what]++
}

// codexItem is an item of a Responses request's input, as far as the
// stand-in reads it.
type codexItem struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Output  json.RawMessage `json:"output"`
	// Of a compaction (the summary a conversation goes on from, which
	// Codex sends back as the stand-in gave it).
	Encrypted string `json:"encrypted_content"`
	// Of additional_tools: the tools of a request to a model Codex sends
	// them so, in its input and not beside it.
	Tools []json.RawMessage `json:"tools"`
}

// codexConversation reads a request's input as the first API's messages:
// everything from the user before the model's first answer is the first
// message (Codex sends its context, as messages from the user and the
// developer, before the prompt, and the script is in the prompt); each
// call of a tool is a use of the model's, each output a result.
func codexConversation(input []codexItem) []standInMsg {
	var msgs []standInMsg
	add := func(role string) *standInMsg {
		if n := len(msgs); n > 0 && (msgs[n-1].role == role) {
			return &msgs[n-1]
		}
		msgs = append(msgs, standInMsg{role: role})
		return &msgs[len(msgs)-1]
	}
	for _, it := range input {
		switch it.Type {
		case "message", "":
			role := it.Role
			if role == "developer" || role == "system" {
				role = "user"
			}
			if role != "user" && role != "assistant" {
				continue
			}
			m := add(role)
			m.text += codexText(it.Content)
		case "agent_message":
			// Between a conversation and its subagents (multi_agent v2),
			// its text partly in encrypted_content, which the stand-in
			// wrote in the clear. A task given to a subagent (its header says
			// so, not what is quoted after it) begins its
			// script anew: a fork carries the conversation it was made
			// from, script and all, and a follow-up comes after one done.
			var parts []struct {
				Text      string `json:"text"`
				Encrypted string `json:"encrypted_content"`
			}
			_ = json.Unmarshal(it.Content, &parts)
			var text string
			for _, p := range parts {
				text += p.Text + p.Encrypted + "\n"
			}
			if strings.HasPrefix(text, "Message Type: NEW_TASK\n") {
				msgs = nil
			}
			add("user").text += text
		case "function_call", "custom_tool_call", "local_shell_call", "tool_search_call":
			add("assistant").uses++
		case "function_call_output", "custom_tool_call_output", "tool_search_output":
			m := add("user")
			m.results = append(m.results, codexResult(it.Output))
		case "compaction", "compaction_summary":
			// The stand-in's own summary (codexSummary), after the
			// messages Codex keeps (the first among them, with its script):
			// the tools the script has had and their results, so that a
			// turn compacted in its middle goes on with the script's next
			// line, and the when-lines, which script the conversation
			// after it too.
			var text []string
			var results []string
			uses := 0
			for _, line := range strings.Split(it.Encrypted, "\n") {
				if m := standInAskedLine.FindStringSubmatch(line); m != nil {
					uses, _ = strconv.Atoi(m[1])
				} else if r, ok := strings.CutPrefix(line, standInResultPrefix); ok {
					results = append(results, r)
				} else {
					text = append(text, line)
				}
			}
			if uses > 0 {
				add("assistant").uses += uses
			}
			m := add("user")
			m.results = append(m.results, results...)
			m.text += strings.Join(text, "\n") + "\n"
		}
	}
	return msgs
}

// codexAdditionalTools are the tools a request offers in its input, those
// of the namespace functions (which is no part of their names) taken out
// of it.
func codexAdditionalTools(input []codexItem) []json.RawMessage {
	var out []json.RawMessage
	for _, it := range input {
		if it.Type != "additional_tools" {
			continue
		}
		for _, raw := range it.Tools {
			var ns struct {
				Type, Name string
				Tools      []json.RawMessage
			}
			if json.Unmarshal(raw, &ns) == nil && ns.Type == "namespace" && ns.Name == "functions" {
				out = append(out, ns.Tools...)
			} else {
				out = append(out, raw)
			}
		}
	}
	return out
}

// codexSkillLine is a skill as Codex lists it for the model, in its
// skills' instructions (0.177.4): "- NAME: (file: ROOT/PATH/SKILL.md)",
// or with the skill's description before the file.
var codexSkillLine = regexp.MustCompile(`^- ([^\s:][^\s]*?): .*\(file: [^)]*SKILL\.md\)\s*$`)

// codexSkills are the skills a request's context lists for the model, by
// name, from Codex's <skills_instructions> (ADR 0148, slice C5: a plugin's
// skill on Codex is told the model).
func codexSkills(input []codexItem) []string {
	var out []string
	for _, it := range input {
		if it.Type != "message" && it.Type != "" {
			continue
		}
		in := false
		for _, line := range strings.Split(codexText(it.Content), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.Contains(line, "<skills_instructions>"):
				in = true
			case strings.Contains(line, "</skills_instructions>"):
				in = false
			}
			if m := codexSkillLine.FindStringSubmatch(line); in && m != nil {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// codexText is the text of a message's content: a string, or parts with a
// text each.
func codexText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text + "\n"
	}
	var parts []struct{ Text string }
	_ = json.Unmarshal(raw, &parts)
	for _, p := range parts {
		text += p.Text + "\n"
	}
	return text
}

// codexResult is what a tool gave back, on one line of at most 300
// characters: an output is a string, or parts with a text each.
func codexResult(raw json.RawMessage) string {
	text := codexText(raw)
	var wrapped struct{ Content json.RawMessage }
	if strings.TrimSpace(text) == "" && json.Unmarshal(raw, &wrapped) == nil && wrapped.Content != nil {
		text = codexText(wrapped.Content)
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

// codexTurn answers a turn's request: a stream of the Responses API's
// events, text or a call of a tool, its use in response.completed.
func (s *standIn) codexTurn(w http.ResponseWriter, r *http.Request, account string) {
	if enc := r.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		// Codex compresses a turn's request with zstd for the plan's
		// backend unless its feature enable_request_compression is off;
		// the stand-in reads only plain requests, and says so.
		codexError(w, http.StatusUnsupportedMediaType, "invalid_request_error",
			"the stand-in reads no request in "+enc+": give Codex [features] enable_request_compression = false", nil)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	var req struct {
		Model  string            `json:"model"`
		Stream *bool             `json:"stream"`
		Input  []codexItem       `json:"input"`
		Tools  []json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(body, &req) != nil || req.Model == "" {
		codexError(w, http.StatusBadRequest, "invalid_request_error", "a request names its model", nil)
		return
	}
	req.Tools = append(req.Tools, codexAdditionalTools(req.Input)...)
	stream := req.Stream == nil || *req.Stream
	s.mu.Lock()
	s.requests++
	s.byModel[req.Model]++
	s.count("responses")
	s.lastUA = r.Header.Get("User-Agent")
	session := r.Header.Get("Session-Id")
	if session != "" {
		s.lastSession = session
	}
	// A compaction's request (Codex's remote compaction, core's
	// compact_remote_v2): its input ends with the trigger, and its answer
	// must carry a compaction item, the summary the conversation goes on
	// from.
	compaction := len(req.Input) > 0 && req.Input[len(req.Input)-1].Type == "compaction_trigger"
	if compaction {
		s.count("compaction")
		if s.compactions == nil {
			s.compactions = map[string]int{}
		}
		s.compactions[account]++
	}
	refused, minutes, reset := s.codexHeaders(w.Header(), account)
	if account != "" {
		if s.byAccount == nil {
			s.byAccount = map[string]int{}
		}
		s.byAccount[account]++
		if s.byAccountModel == nil {
			s.byAccountModel = map[string]int{}
		}
		s.byAccountModel[account+"/"+req.Model]++
	}
	s.mu.Unlock()
	if refused {
		// The plan's limit, as the backend refuses for it: Codex does not
		// ask again, and says when the window resets.
		codexError(w, http.StatusTooManyRequests, "usage_limit_reached", "The usage limit has been reached", map[string]any{
			"plan_type": standInCodexPlan, "resets_at": reset, "limit_window_minutes": minutes})
		return
	}
	in := len(body) / 4
	s.mu.Lock()
	if s.tokens[req.Model] == nil {
		s.tokens[req.Model] = map[string]int{}
	}
	s.tokens[req.Model]["input_tokens"] += in
	s.tokens[req.Model]["output_tokens"] += 5
	if session != "" {
		// By the session the request names, so that a check counts its
		// own requests alone on a stand-in others ask too.
		if s.bySession == nil {
			s.bySession = map[string]int{}
		}
		s.bySession[session] += in
	}
	if s.skills == nil {
		s.skills = map[string]int{}
	}
	for _, name := range codexSkills(req.Input) {
		s.skills[name]++
	}
	given := s.given
	s.mu.Unlock()
	msgs := codexConversation(req.Input)
	first := standInFirst(msgs)
	if standInFail.MatchString(first) {
		codexError(w, http.StatusBadRequest, "invalid_request_error", "refused, as the conversation's script says", nil)
		return
	}
	said, use := standInNext(msgs, given, compaction, compaction)
	stamp := strconv.FormatInt(s.now().UnixNano(), 36)
	id := "resp_standin_" + stamp
	var item string // the item answered, done
	var events [][2]string
	ev := func(kind, data string) { events = append(events, [2]string{kind, data}) }
	if compaction {
		// The summary in the clear: the stand-in reads it back.
		item = fmt.Sprintf(`{"type":"compaction","id":"cmp_standin_%s","encrypted_content":%s}`, stamp, jsonString(codexSummary(msgs, given)))
		ev("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":`+item+`}`)
	} else if call, ok := standInCodexCall(use, req.Tools); ok {
		callID := "call_standin_" + stamp
		if call.custom {
			item = fmt.Sprintf(`{"type":"custom_tool_call","id":"ctc_standin_%s","status":"completed","call_id":%q,"name":%q,"input":%s}`, stamp, callID, call.name, jsonString(call.input))
			ev("response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","id":"ctc_standin_%s","status":"in_progress","call_id":%q,"name":%q,"input":""}}`, stamp, callID, call.name))
			ev("response.custom_tool_call_input.delta", fmt.Sprintf(`{"type":"response.custom_tool_call_input.delta","output_index":0,"item_id":"ctc_standin_%s","delta":%s}`, stamp, jsonString(call.input)))
			ev("response.custom_tool_call_input.done", fmt.Sprintf(`{"type":"response.custom_tool_call_input.done","output_index":0,"item_id":"ctc_standin_%s","input":%s}`, stamp, jsonString(call.input)))
		} else {
			item = fmt.Sprintf(`{"type":"function_call","id":"fc_standin_%s","status":"completed","arguments":%s,"call_id":%q,"name":%q%s}`, stamp, jsonString(call.input), callID, call.name, call.inNamespace())
			ev("response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_standin_%s","status":"in_progress","arguments":"","call_id":%q,"name":%q%s}}`, stamp, callID, call.name, call.inNamespace()))
			ev("response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_standin_%s","delta":%s}`, stamp, jsonString(call.input)))
			ev("response.function_call_arguments.done", fmt.Sprintf(`{"type":"response.function_call_arguments.done","output_index":0,"item_id":"fc_standin_%s","arguments":%s}`, stamp, jsonString(call.input)))
		}
	} else {
		if use != nil {
			said = fmt.Sprintf("the stand-in has no call of %s for the tools this request offers", use.tool)
		}
		msgID := "msg_standin_" + stamp
		text := jsonString(said)
		// The fields in the backend's order (compared by check-stand-in.sh).
		part := `{"type":"output_text","text":` + text + `,"annotations":[]}`
		item = fmt.Sprintf(`{"type":"message","id":%q,"role":"assistant","status":"completed","content":[%s]}`, msgID, part)
		ev("response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":%q,"role":"assistant","status":"in_progress","content":[]}}`, msgID))
		ev("response.content_part.added", fmt.Sprintf(`{"type":"response.content_part.added","item_id":%q,"output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`, msgID))
		ev("response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","item_id":%q,"output_index":0,"content_index":0,"delta":%s}`, msgID, text))
		// The backend says its moderation's notes after a text (field names
		// as the comparison saw them, 2026-12-16; their values are not
		// compared, and Codex reads none of them).
		ev("response.metadata", fmt.Sprintf(`{"type":"response.metadata","response_id":%q,"metadata":{"openai_chatgpt_moderation_metadata":{"prompt":null,"generation":null,"tool_call":null,"tool_response":null}}}`, id))
		ev("response.output_text.done", fmt.Sprintf(`{"type":"response.output_text.done","item_id":%q,"output_index":0,"content_index":0,"text":%s}`, msgID, text))
		ev("response.content_part.done", fmt.Sprintf(`{"type":"response.content_part.done","item_id":%q,"output_index":0,"content_index":0,"part":%s}`, msgID, part))
	}
	ev("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`)
	usage := fmt.Sprintf(`{"input_tokens":%d,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":%d}`, in, in+5)
	created := s.now().Unix()
	response := func(status, output, usage string) string {
		return fmt.Sprintf(`{"id":%q,"object":"response","created_at":%d,"status":%q,"model":%q,"output":[%s],"usage":%s}`, id, created, status, req.Model, output, usage)
	}
	cut := false
	if m := standInCut.FindStringSubmatch(standInFromUser(msgs)); m != nil {
		n, _ := strconv.Atoi(m[1])
		s.mu.Lock()
		s.cuts++
		cut = s.cuts <= n
		s.mu.Unlock()
	}
	if !stream {
		if cut {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response("completed", item, usage)+"\n")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	seq := 0
	send := func(kind, data string) {
		// Every event carries its place in the stream, after its type,
		// but a text's delta, which the backend sends without it (as the
		// comparison of check-stand-in.sh saw, 2026-12-16). The delta
		// still takes a place: whether the backend's next number skips it
		// is not known (the comparison reads names, not values), and Codex
		// reads no number.
		if kind != "response.output_text.delta" {
			data = strings.Replace(data, `{"type":"`+kind+`",`, fmt.Sprintf(`{"type":%q,"sequence_number":%d,`, kind, seq), 1)
		}
		seq++
		sse(w, kind, data)
	}
	send("response.created", `{"type":"response.created","response":`+response("in_progress", "", "null")+`}`)
	send("response.in_progress", `{"type":"response.in_progress","response":`+response("in_progress", "", "null")+`}`)
	time.Sleep(50 * time.Millisecond) // a stream comes in pieces
	if m := standInSlow.FindStringSubmatch(first); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 0 && n <= 120 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Duration(n) * time.Second):
			}
		}
	}
	for i, e := range events {
		send(e[0], e[1])
		if cut && i == 0 {
			// Dropped with the answer under way, as a proxy that restarts
			// drops it.
			panic(http.ErrAbortHandler)
		}
	}
	send("response.completed", `{"type":"response.completed","response":`+response("completed", item, usage)+`}`)
}

// standInAskedLine and standInResultPrefix are a compaction's summary's
// lines for the tools the script has had and each one's result.
var standInAskedLine = regexp.MustCompile(`^stand-in: asked ([0-9]+)$`)

const standInResultPrefix = "stand-in: result "

// codexSummary is the stand-in's answer to a compaction's request: "ok",
// how many tools the conversation has had and their results (which Codex
// drops with the turns it compacts, while it keeps the messages from the
// user, the script among them), and the when-lines, each on a line.
func codexSummary(msgs []standInMsg, given []standInWhen) string {
	asked := 0
	out := []string{"ok"}
	var results []string
	for _, m := range msgs {
		if m.role == "assistant" {
			asked += m.uses
		}
		for _, r := range m.results {
			results = append(results, standInResultPrefix+r)
		}
	}
	out = append(out, fmt.Sprintf("stand-in: asked %d", asked))
	out = append(out, results...)
	whens, _ := standInWhens(msgs, given)
	for _, w := range whens {
		if w.line != "" { // a given line is the stand-in's, not the conversation's
			out = append(out, w.line)
		}
	}
	return strings.Join(out, "\n")
}

// jsonPlain is a value as JSON as a person would write it (no escapes of
// <, > and &), as a model writes a tool's arguments.
func jsonPlain(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonString is a string as JSON.
func jsonString(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// sse writes one event of a stream.
func sse(w io.Writer, kind, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// codexCall is a call of a tool the request offers: a function's (its
// arguments, JSON) or a custom tool's (its input, free text).
type codexCall struct {
	name, input string
	custom      bool
	// namespace is the one a function is of, where it is of one.
	namespace string
}

// inNamespace is the call's namespace as a field of its item.
func (c codexCall) inNamespace() string {
	if c.namespace == "" {
		return ""
	}
	return `,"namespace":` + jsonString(c.namespace)
}

// standInCodexCall turns a line of the script, written with the first
// harness's tools, into a call of a tool the request offers Codex, so that
// a check keeps its script on either harness (ADR 0148, "The check
// matrix"). A tool the request offers by the line's name is called as it
// is: a function with the line's input as its arguments, a custom tool with
// the input's "input" (or the whole input); one of a namespace is named
// NAMESPACE__TOOL (collaboration__spawn_agent). Bash {"command": C} becomes C
// run by the shell tool Codex has: in code mode (a custom tool "exec",
// which runs JavaScript that calls the other tools, as the models of
// Codex's own catalogue have it) a script that runs exec_command and gives
// back its output; otherwise exec_command {"cmd": C}, shell_command
// {"command": C} or shell {"command": ["bash", "-lc", C]}, the first of
// those offered. Any other tool, in code mode, is called through exec,
// with the input's "input" alone where that is all it has and is text.
func standInCodexCall(use *standInUse, tools []json.RawMessage) (codexCall, bool) {
	if use == nil {
		return codexCall{}, false
	}
	offered := map[string]string{} // name: function or custom
	for _, raw := range tools {
		var t struct {
			Type, Name string
			Tools      []struct{ Name string }
		}
		if json.Unmarshal(raw, &t) != nil || t.Name == "" {
			continue
		}
		if t.Type != "namespace" {
			offered[t.Name] = t.Type
			continue
		}
		for _, in := range t.Tools {
			if use.tool == t.Name+"__"+in.Name {
				return codexCall{name: in.Name, namespace: t.Name, input: string(use.input)}, true
			}
		}
	}
	codeMode := offered["exec"] == "custom"
	if kind, ok := offered[use.tool]; ok {
		if kind == "custom" {
			var in struct {
				Input *string `json:"input"`
			}
			if json.Unmarshal(use.input, &in) == nil && in.Input != nil {
				return codexCall{name: use.tool, input: *in.Input, custom: true}, true
			}
			return codexCall{name: use.tool, input: string(use.input), custom: true}, true
		}
		return codexCall{name: use.tool, input: string(use.input)}, true
	}
	if use.tool == "Bash" {
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(use.input, &in)
		switch {
		case codeMode:
			args := jsonPlain(map[string]string{"cmd": in.Command})
			return codexCall{name: "exec", input: "text((await tools.exec_command(" + args + ")).output);", custom: true}, true
		case offered["exec_command"] == "function":
			args := jsonPlain(map[string]string{"cmd": in.Command})
			return codexCall{name: "exec_command", input: args}, true
		case offered["shell_command"] == "function":
			args := jsonPlain(map[string]string{"command": in.Command})
			return codexCall{name: "shell_command", input: args}, true
		case offered["shell"] == "function":
			args := jsonPlain(map[string][]string{"command": {"bash", "-lc", in.Command}})
			return codexCall{name: "shell", input: args}, true
		}
		return codexCall{}, false
	}
	if codeMode && standInToolName.MatchString(use.tool) {
		// A tool that takes text (the patch tool): {"input": TEXT} is its
		// text, as for a custom tool offered by name.
		var in map[string]json.RawMessage
		var text string
		if json.Unmarshal(use.input, &in) == nil && len(in) == 1 && json.Unmarshal(in["input"], &text) == nil && in["input"] != nil {
			return codexCall{name: "exec", input: "text(JSON.stringify(await tools." + use.tool + "(" + jsonString(text) + ")));", custom: true}, true
		}
		return codexCall{name: "exec", input: "text(JSON.stringify(await tools." + use.tool + "(" + string(use.input) + ")));", custom: true}, true
	}
	return codexCall{}, false
}

// standInToolName is a tool's name that can stand in JavaScript as a
// member's.
var standInToolName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// standInCodexModel is the model a Codex the stand-in answers is asked
// for unless said: one of Codex's own catalogue, in code mode. Only the
// stand-in hears it; what asks a real model names the model it may use
// (stand-in compare --model).
const standInCodexModel = "gpt-5.6-luna"

// codexReleaseModels is the pinned release's own model list, the models it
// lists, without their texts (harness.CodexModelsRecord): what each entry
// says decides which tools Codex offers that model (multi_agent v1 or v2,
// what else it is given, where in the request they are), so that a list
// the stand-in made up showed the tools of no model a tier names.
// scripts/test.sh holds it to the release.
//
//go:embed codex-release-models.json
var codexReleaseModels []byte

// codexModels is the model list as the backend gives it to Codex
// (ModelsResponse of Codex's protocol): the release's own, the one the
// stand-in names unless said first, and any other the stand-in has been
// asked for as an entry made up, in code mode with the shell and patch
// tools of Codex's own catalogue.
func (s *standIn) codexModels(w http.ResponseWriter, r *http.Request) {
	const about, instructions = "a model of the stand-in's; it answers ok", "You are Codex, answered by a stand-in that knows nothing."
	var models []map[string]any
	if err := json.Unmarshal(codexReleaseModels, &models); err != nil {
		codexError(w, http.StatusInternalServerError, "server_error", "the stand-in's record of the release's models does not read: "+err.Error(), nil)
		return
	}
	sort.SliceStable(models, func(i, j int) bool {
		return models[i]["slug"] == standInCodexModel && models[j]["slug"] != standInCodexModel
	})
	known := map[string]bool{}
	for _, m := range models {
		m["description"], m["base_instructions"] = about, instructions
		if slug, ok := m["slug"].(string); ok {
			known[slug] = true
		}
	}
	s.mu.Lock()
	s.count("models")
	var slugs []string
	for m := range s.byModel {
		if !strings.HasPrefix(m, "claude-") && !known[m] {
			slugs = append(slugs, m)
		}
	}
	s.mu.Unlock()
	sort.Strings(slugs)
	for _, slug := range slugs {
		models = append(models, map[string]any{
			"slug": slug, "display_name": slug, "description": about,
			"default_reasoning_level": "low",
			"supported_reasoning_levels": []map[string]string{{"effort": "low", "description": "low"}, {"effort": "medium", "description": "medium"},
				{"effort": "high", "description": "high"}, {"effort": "xhigh", "description": "xhigh"}},
			"shell_type": "shell_command", "visibility": "list", "supported_in_api": true, "priority": len(models) + 1,
			"availability_nux": nil, "upgrade": nil, "support_verbosity": false, "default_verbosity": nil,
			"apply_patch_tool_type": "freeform", "truncation_policy": map[string]any{"mode": "tokens", "limit": 10000},
			"context_window": 272000, "experimental_supported_tools": []string{}, "tool_mode": "code_mode_only",
			"base_instructions": instructions,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
}

// codexUsage is the plan's standing as the usage path gives it, from the
// same windows as the headers.
func (s *standIn) codexUsage(w http.ResponseWriter, account string) {
	s.mu.Lock()
	s.count("usage")
	h := http.Header{}
	refused, _, _ := s.codexHeaders(h, account)
	s.mu.Unlock()
	window := func(slot string) any {
		used, err := strconv.ParseFloat(h.Get("x-codex-"+slot+"-used-percent"), 64)
		if err != nil {
			return nil
		}
		mins, _ := strconv.ParseInt(h.Get("x-codex-"+slot+"-window-minutes"), 10, 64)
		at, _ := strconv.ParseInt(h.Get("x-codex-"+slot+"-reset-at"), 10, 64)
		// Whole numbers all: Codex reads them as such.
		return map[string]any{"used_percent": int64(used + 0.5), "limit_window_seconds": mins * 60, "reset_after_seconds": max(at-s.now().Unix(), 0), "reset_at": at}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"plan_type": standInCodexPlan,
		"rate_limit": map[string]any{"allowed": !refused, "limit_reached": refused, "primary_window": window("primary"), "secondary_window": window("secondary")}})
}

// codexHomeFor writes a CODEX_HOME for a Codex that asks the backend at
// base (the plan's backend's paths under it) with a placeholder sign-in:
// nothing but that backend asked, no update check, no analytics.
func codexHomeFor(home, base, model string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	base = strings.TrimRight(base, "/")
	config := fmt.Sprintf(`# Codex asking a stand-in for the plan's backend (dispatcher stand-in).
model = %q
model_reasoning_effort = "low"
openai_base_url = %q
chatgpt_base_url = %q
check_for_update_on_startup = false
cli_auth_credentials_store = "file"

[features]
# A turn's request in plain JSON, which the stand-in reads (Codex sends
# the plan's backend zstd otherwise); none of the backend's apps and
# plugins asked for.
enable_request_compression = false
apps = false
plugins = false

[analytics]
enabled = false

[feedback]
enabled = false
`, model, base+"/backend-api/codex", base+"/backend-api")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, "auth.json"), codexPlaceholder(), 0o600)
}

// codexExecArgs are the arguments of a headless turn of Codex's on a
// prompt: its events as JSON, approvals and sandbox bypassed (a pod is
// the boundary, ADR 0147), in any directory.
func codexExecArgs(model, prompt string) []string {
	return []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-m", model, prompt}
}
