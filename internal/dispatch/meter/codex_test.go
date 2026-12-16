package meter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// codexStream is a turn's answer as the plan's backend streams it, in the
// shapes Codex 0.177.4 reads (codex-api sse/responses.rs).
const codexStream = "event: response.created\n" +
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-5.5","output":[],"usage":null}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"m1","output_index":0,"content_index":0,"delta":"ok \"usage\" response.completed"}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.5","output":[],"usage":{"input_tokens":1200,"input_tokens_details":{"cached_tokens":1000},"output_tokens":40,"output_tokens_details":{"reasoning_tokens":30},"total_tokens":1240}}}` + "\n\n"

type codexSeen struct {
	auth, account, caller, path, query, session, encoding string
}

// plan is a fake of the plan's backend.
func plan(t *testing.T, got chan<- codexSeen) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			return // as the backend: no whole request, no answer
		}
		got <- codexSeen{r.Header.Get("Authorization"), r.Header.Get("ChatGPT-Account-ID"), r.Header.Get("X-Egress-Caller"), r.URL.Path, r.URL.RawQuery, r.Header.Get("Session-Id"), r.Header.Get("Accept-Encoding")}
		h := w.Header()
		h.Set("X-Codex-Primary-Used-Percent", "12.5")
		h.Set("X-Codex-Primary-Window-Minutes", "300")
		h.Set("X-Codex-Primary-Reset-At", "1765000000")
		h.Set("X-Codex-Secondary-Used-Percent", "40")
		h.Set("X-Codex-Secondary-Window-Minutes", "10080")
		h.Set("X-Codex-Secondary-Reset-At", "1765500000")
		h.Set("X-Codex-Plan-Type", "plus")
		switch {
		case r.URL.Path == "/backend-api/codex/responses" && strings.Contains(r.Header.Get("X-Test"), "limit"):
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus","resets_at":1765500000,"limit_window_minutes":10080}}`)
		case r.URL.Path == "/backend-api/codex/responses":
			h.Set("Content-Type", "text/event-stream")
			io.WriteString(w, codexStream)
		case r.URL.Path == "/backend-api/wham/usage":
			h.Set("Content-Type", "application/json")
			io.WriteString(w, `{"plan_type":"plus","email":"someone@example.com","user_id":"user-1","account_id":"acct-1","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":12,"limit_window_seconds":18000,"reset_after_seconds":60,"reset_at":1765000000}}}`)
		default:
			h.Set("Content-Type", "application/json")
			io.WriteString(w, `{"models":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func codexFor(t *testing.T, srv *httptest.Server, ledger *Ledger, set func(*Codex)) *httptest.Server {
	up, _ := url.Parse(srv.URL)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DisableCompression = true
	c := &Codex{
		Upstream:   up,
		Transport:  tr,
		Credential: func() (string, string, error) { return "Bearer the-sign-in", "acct-1", nil },
		Account:    "plan",
		Identify: func(_ context.Context, ip string) (message.Caller, bool) {
			switch ip {
			case "10.0.0.1":
				return message.Caller{Agent: "worker", Pod: "worker-1", PodUID: "u1", Session: "0193b0a0-0000-7000-8000-000000000001"}, true
			case "10.0.0.2":
				return message.Caller{Agent: "other", Pod: "other-1", PodUID: "u2"}, true
			case "10.0.0.3":
				return message.Caller{Agent: "usage-reading", Pod: "reading-1", PodUID: "u3"}, true
			}
			return message.Caller{}, false
		},
		CallerHeader: "X-Egress-Caller",
		Ledger:       ledger,
		Sessions:     &CodexSessions{},
	}
	if set != nil {
		set(c)
	}
	front := httptest.NewServer(c)
	t.Cleanup(front.Close)
	return front
}

func codexAsk(t *testing.T, front *httptest.Server, method, path, from string, h map[string]string, body string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, front.URL+path, strings.NewReader(body))
	req.Header.Set("X-Egress-Caller", from)
	req.Header.Set("Authorization", "Bearer held-by-the-egress-proxy")
	req.Header.Set("ChatGPT-Account-ID", "what-the-pod-said")
	req.Header.Set("Accept-Encoding", "gzip")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

const codexTurnJSON = `{"model":"gpt-5.5","stream":true,"input":[]}`

// TestR10M8CodexTurn: a turn through the meter's second provider (ADR
// 0148, decision 3): the backend sees the sign-in and the account's id the
// meter holds, never what the pod sent; the pod gets the stream unchanged
// and no header that says the plan's kind; the use is recorded with the
// provider, in the first provider's names (input not cached, cached,
// output with its reasoning), under the model that answered, with the
// session the request named; the plan's standing is a reading of the
// provider's own.
func TestR10M8CodexTurn(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	obs := &Observer{Every: time.Hour}
	budget := &Budget{}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) { c.Observer, c.Budget = obs, budget })
	code, h, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Session-Id": "0193b0a0-0000-7000-8000-000000000001"}, codexTurnJSON)
	if code != 200 || body != codexStream {
		t.Fatalf("the turn: %d %q", code, body)
	}
	if h.Get("X-Codex-Plan-Type") != "" || h.Get("X-Codex-Primary-Used-Percent") != "12.5" {
		t.Errorf("the pod's headers: %v", h)
	}
	s := <-got
	if s.auth != "Bearer the-sign-in" || s.account != "acct-1" || s.caller != "" || s.encoding != "" || s.path != "/backend-api/codex/responses" {
		t.Errorf("the backend saw %+v", s)
	}
	var mine *Record
	for _, r := range ledger.Due(true) {
		if r.Agent == "worker" && r.Model == "gpt-5.5" {
			mine = &r
		}
	}
	if mine == nil || mine.Provider != ProviderCodex || mine.Account != "plan" || mine.Requests != 1 ||
		mine.Tokens["input_tokens"] != 200 || mine.Tokens["cache_read_input_tokens"] != 1000 || mine.Tokens["output_tokens"] != 40 ||
		mine.Tokens["output_tokens_details.reasoning_tokens"] != 30 || len(mine.Sessions) != 1 {
		t.Fatalf("the record: %+v", mine)
	}
	if w := Weighted(mine.Tokens); w != 200+100+200 {
		t.Errorf("weighted %d, want 500: input 1, cached 0.1, output 5", w)
	}
	if seen := mine.Seen["0193b0a0-0000-7000-8000-000000000001"]; seen == nil || seen.Prompt != 1200 || seen.Weighted != 500 {
		t.Errorf("the session's seen: %+v", seen)
	}
	if !strings.Contains(EventID(*mine), "/codex:gpt-5.5@plan/") {
		t.Errorf("the event's id %s does not say its provider", EventID(*mine))
	}
	rs := obs.Take()
	if len(rs) != 1 || rs[0].Provider != ProviderCodex || rs[0].Account != "plan" || rs[0].Model != "gpt-5.5" ||
		rs[0].Info.Windows["five_hour"].Utilization != 0.125 || rs[0].Info.Windows["seven_day"].ResetsAt != 1765500000 || rs[0].Info.RateLimitType != "seven_day" {
		t.Errorf("the reading: %+v", rs)
	}
}

// TestR10M8CodexTurnSaysItsConversation (ADR 0148, decision 8): a Codex
// session's requests name Codex's own ids, never the dispatcher's
// session: Session-Id the root thread's, which its subagents' requests
// name too, and Thread-Id each thread's own. The record counts their use
// to the pod's session and says, by thread (by Session-Id where a request
// names no thread), each one's last answer and prompt, its main one's and
// a subagent's apart, and none as the session's own main answer.
func TestR10M8CodexTurnSaysItsConversation(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	front := codexFor(t, plan(t, got), ledger, nil)
	const main, sub, other = "019b2c3d-0000-7000-8000-0000000000aa", "019b2c3d-0000-7000-8000-0000000000bb", "019b2c3d-0000-7000-8000-0000000000cc"
	for _, h := range []map[string]string{
		{"Session-Id": main, "Thread-Id": main},
		{"Session-Id": main, "Thread-Id": sub, "X-Openai-Subagent": "collab_spawn"},
		{"Session-Id": other},
	} {
		if code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", h, codexTurnJSON); code != 200 {
			t.Fatalf("the turn: %d %s", code, body)
		}
		<-got
	}
	var mine *Record
	for _, r := range ledger.Due(true) {
		if r.Agent == "worker" && r.Model == "gpt-5.5" {
			mine = &r
		}
	}
	if mine == nil {
		t.Fatal("no record")
	}
	seen := mine.Seen["0193b0a0-0000-7000-8000-000000000001"]
	if seen == nil || !seen.Last.IsZero() || seen.Weighted != 1500 || len(seen.Conversations) != 3 {
		t.Fatalf("the session's seen: %+v", seen)
	}
	for _, conv := range []string{main, sub, other} {
		if c := seen.Conversations[conv]; c == nil || c.Last.IsZero() || c.Prompt != 1200 {
			t.Errorf("%s: %+v", conv, c)
		}
	}
	// The record as the log carries it.
	b, _ := json.Marshal(mine)
	if !strings.Contains(string(b), `"conversations":{"`+main) && !strings.Contains(string(b), `"conversations":{"`+sub) {
		t.Errorf("the record's JSON: %s", b)
	}
}

// TestR10M8CodexRefusals: what the meter refuses at the plan's host, each
// with a 403 whose code Codex takes as final and whose message it shows:
// a pod that is no agent's, a path not passed (and a path's other
// spellings), a compressed turn, an agent over its budget, a pod that
// names another agent's session; an upgrade to a WebSocket refused with
// 426, on which Codex asks over HTTP; none reaches the backend.
func TestR10M8CodexRefusals(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	budget := &Budget{}
	budget.Set(Standing{Day: Day(time.Now()), Agents: map[string]AgentStanding{"other": {Limit: Limit{Day: 10}, Used: 11}}})
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) { c.Budget = budget })
	final := func(what string, code int, body string) {
		t.Helper()
		var e struct {
			Error struct{ Code, Message string }
		}
		if code != 403 || json.Unmarshal([]byte(body), &e) != nil || e.Error.Code != CodexRefusalCode || !strings.HasPrefix(e.Error.Message, refusalPrefix) {
			t.Errorf("%s: %d %s", what, code, body)
		}
	}
	code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.9", nil, codexTurnJSON)
	final("no agent's pod", code, body)
	for _, p := range []string{"/backend-api/wham/accounts/check", "/backend-api/codex/models/../../wham/usage", "/backend-api//codex/responses", "/backend-api/ps/plugins", "/v1/messages"} {
		code, _, body = codexAsk(t, front, http.MethodGet, p, "10.0.0.1", nil, "")
		final(p, code, body)
	}
	code, _, body = codexAsk(t, front, http.MethodDelete, "/backend-api/codex/models", "10.0.0.1", nil, "")
	final("another method", code, body)
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Content-Encoding": "zstd"}, codexTurnJSON)
	final("compressed", code, body)
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.2", nil, codexTurnJSON)
	final("over its budget", code, body)
	if !strings.Contains(body, "agent other has used") {
		t.Errorf("the budget's words: %s", body)
	}
	code, _, body = codexAsk(t, front, http.MethodGet, "/backend-api/wham/usage", "10.0.0.1", nil, "")
	final("the plan's standing, asked by a pod not the reading job's", code, body)
	code, _, body = codexAsk(t, front, http.MethodGet, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, "")
	if code != http.StatusUpgradeRequired {
		t.Errorf("an upgrade: %d %s", code, body)
	}
	select {
	case s := <-got:
		t.Fatalf("a refused request reached the backend: %+v", s)
	default:
	}
	// A session is the agent's that named it first.
	if code, _, _ := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Session-Id": "s-shared"}, codexTurnJSON); code != 200 {
		t.Fatalf("the first to name a session: %d", code)
	}
	<-got
	budget.Set(Standing{})
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.2", map[string]string{"Session-Id": "s-shared"}, codexTurnJSON)
	final("another agent's session", code, body)
	select {
	case s := <-got:
		t.Fatalf("a request naming another agent's session reached the backend: %+v", s)
	default:
	}
	var refused, unpassed int64
	for _, r := range ledger.Due(true) {
		refused += r.Refused
		unpassed += r.Unpassed
		if r.Agent != "" && r.Provider != ProviderCodex {
			t.Errorf("a record without its provider: %+v", r)
		}
	}
	if refused != 1 || unpassed != 7 {
		t.Errorf("refused %d, unpassed %d", refused, unpassed)
	}
}

// TestR10M8CodexOpenPaths: the model list passes with the sign-in, its
// query kept; the account's settings are answered by the meter itself,
// the backend not asked; the plan's standing passes to the reading job's
// pod alone, cut to its windows.
func TestR10M8CodexOpenPaths(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) {
		c.ReadingAgent = "usage-reading"
		c.Sure = func(ctx context.Context, ip string) (message.Caller, bool) { return c.Identify(ctx, ip) }
	})
	code, _, _ := codexAsk(t, front, http.MethodGet, "/backend-api/codex/models?client_version=0.177.4", "10.0.0.1", nil, "")
	if s := <-got; code != 200 || s.query != "client_version=0.177.4" || s.auth != "Bearer the-sign-in" {
		t.Errorf("the model list: %d %+v", code, s)
	}
	code, _, body := codexAsk(t, front, http.MethodGet, "/backend-api/wham/settings/user", "10.0.0.1", nil, "")
	if code != 200 || strings.TrimSpace(body) != "{}" {
		t.Errorf("the account's settings: %d %s", code, body)
	}
	select {
	case s := <-got:
		t.Errorf("the account's settings were asked of the backend: %+v", s)
	default:
	}
	code, _, body = codexAsk(t, front, http.MethodGet, "/backend-api/wham/usage", "10.0.0.3", nil, "")
	<-got
	if code != 200 || strings.Contains(body, "someone@") || strings.Contains(body, "plan_type") || strings.Contains(body, "acct-1") || !strings.Contains(body, `"primary_window"`) {
		t.Errorf("the plan's standing for the reading job: %d %s", code, body)
	}
}

// TestR10M8CodexPlanLimit: the plan's own refusal passes to the pod as the
// backend said it, but for the plan's kind, and is a reading that says
// the window that refused and its reset.
func TestR10M8CodexPlanLimit(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	obs := &Observer{Every: time.Hour}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) { c.Observer = obs })
	code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"X-Test": "limit"}, codexTurnJSON)
	<-got
	if code != 429 || !strings.Contains(body, `"usage_limit_reached"`) || strings.Contains(body, "plan_type") || !strings.Contains(body, `"resets_at":1765500000`) {
		t.Errorf("the plan's refusal: %d %s", code, body)
	}
	rs := obs.Take()
	if len(rs) != 1 || rs[0].Refused == nil || rs[0].Refused.Limit != "seven_day" || rs[0].Refused.ResetsAt != 1765500000 || rs[0].Info.Status != "rejected" || rs[0].Provider != ProviderCodex {
		t.Errorf("the reading: %+v", rs)
	}
	recs := ledger.Due(true)
	if len(recs) != 1 || recs[0].Errors != 1 || recs[0].Model != "gpt-5.5" {
		t.Errorf("the record: %+v", recs)
	}
}

// TestR10M8CodexCut: an answer cut before its use is said is counted from
// what came, as for the first provider; a whole answer's use is read.
func TestR10M8CodexCut(t *testing.T) {
	var got answer
	r := &responsesReading{body: io.NopCloser(strings.NewReader(strings.SplitAfter(codexStream, "\n\n")[0] + strings.SplitAfter(codexStream, "\n\n")[1])), sse: true, done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if !got.cut || got.tokens["output_tokens"] != 10 || got.model != "gpt-5.5" || got.tokens["input_tokens"] != 0 {
		t.Errorf("cut: %+v", got)
	}
	// Cut before its use was said, the input is counted from the
	// request's body (review of slice A5: a cut stream counted none), the
	// part the session's turn before sent as cached.
	rq := &codexRequest{body: &codexBody{}, before: 2000}
	rq.body.sent.Store(3000)
	if in, cached := rq.cutInput(); in != 250 || cached != 500 {
		t.Errorf("cutInput: %d %d", in, cached)
	}
	r = &responsesReading{body: io.NopCloser(strings.NewReader(strings.SplitAfter(codexStream, "\n\n")[0])), sse: true, cutInput: rq.cutInput, done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if !got.cut || got.tokens["input_tokens"] != 250 || got.tokens["cache_read_input_tokens"] != 500 {
		t.Errorf("cut, the input: %+v", got)
	}
	// A turn the backend ended as failed, with no use, counts no input
	// (hard-tier review: a failed try counted the whole request).
	r = &responsesReading{body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-5.5\"}}\n\ndata: {\"type\":\"response.failed\",\"response\":{\"usage\":null}}\n\n")), sse: true, cutInput: rq.cutInput, done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if got.cut || !got.failed || got.tokens["input_tokens"] != 0 {
		t.Errorf("failed: %+v", got)
	}
	r = &responsesReading{body: io.NopCloser(strings.NewReader(`{"id":"r","model":"gpt-5.5","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`)), done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if got.cut || !got.read || got.tokens["input_tokens"] != 10 || got.tokens["output_tokens"] != 2 {
		t.Errorf("whole: %+v", got)
	}
}

// TestR10M8CodexStanding: windows named by their length, another length by
// its minutes; no headers, no standing.
func TestR10M8CodexStanding(t *testing.T) {
	h := http.Header{}
	if _, ok := CodexStanding(h); ok {
		t.Error("a standing from no headers")
	}
	h.Set("X-Codex-Primary-Used-Percent", "101")
	h.Set("X-Codex-Primary-Window-Minutes", "60")
	h.Set("X-Codex-Primary-Reset-At", "5")
	li, ok := CodexStanding(h)
	if !ok || li.Windows["60_minutes"].Utilization != 1.01 || li.RateLimitType != "60_minutes" || li.Status != "allowed" {
		t.Errorf("%+v", li)
	}
}

// TestR10M8CodexCredential: the sign-in read where the renewal writes it,
// again when it changes; the renewal's placeholder is none.
func TestR10M8CodexCredential(t *testing.T) {
	dir := t.TempDir()
	tok, acct := filepath.Join(dir, "codex.yaml"), filepath.Join(dir, "codex-account.yaml")
	write := func(p, v string) {
		b, _ := json.Marshal(map[string]any{"resources": []any{map[string]any{"name": "x", "generic_secret": map[string]any{"secret": map[string]string{"inline_string": v}}}}})
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(tok, "Bearer not-renewed-yet")
	c := &CodexCredential{TokenFile: tok, AccountFile: acct}
	if _, _, err := c.Get(); err == nil {
		t.Error("the renewal's placeholder taken for a sign-in")
	}
	write(tok, "Bearer t1")
	write(acct, "acct-1")
	if v, a, err := c.Get(); err != nil || v != "Bearer t1" || a != "acct-1" {
		t.Errorf("%q %q %v", v, a, err)
	}
	time.Sleep(10 * time.Millisecond)
	write(tok, "Bearer t2-longer")
	if v, _, _ := c.Get(); v != "Bearer t2-longer" {
		t.Errorf("the renewed one not taken up: %q", v)
	}
	plain := filepath.Join(dir, "token")
	os.WriteFile(plain, []byte("stand-in\n"), 0o600)
	if v, a, err := (&CodexCredential{TokenFile: plain}).Get(); err != nil || v != "stand-in" || a != "" {
		t.Errorf("a plain file: %q %q %v", v, a, err)
	}
}

// TestR10M8CodexTrials: the trials' listener hands /backend-api/ to the
// second provider, held to the trials' models and count, and everything
// else to the first, as before.
func TestR10M8CodexTrials(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	limits := &TrialLimits{Models: []string{"gpt-5.5"}, Requests: 1}
	srv := plan(t, got)
	up, _ := url.Parse(srv.URL)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	c := &Codex{Upstream: up, Transport: tr, Credential: func() (string, string, error) { return "the-sign-in", "", nil },
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "trial/t1/a", Pod: "t1-a"}, true
		}, Direct: true, Admit: limits.Admit, Spent: limits.Spent, Ledger: ledger}
	first := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "first") })
	front := httptest.NewServer(Trials(first, c))
	t.Cleanup(front.Close)
	if code, _, body := codexAsk(t, front, http.MethodPost, "/v1/messages", "", nil, "{}"); code != 200 || body != "first" {
		t.Errorf("the first provider's path: %d %s", code, body)
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "", nil, `{"model":"gpt-6-sol"}`); code != 403 || !strings.Contains(body, "a trial may use gpt-5.5, not gpt-6-sol") {
		t.Errorf("a model trials may not use: %d %s", code, body)
	}
	if code, _, _ := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "", nil, codexTurnJSON); code != 200 {
		t.Errorf("a trial's turn: %d", code)
	}
	if s := <-got; s.auth != "Bearer the-sign-in" {
		t.Errorf("the backend saw %+v", s)
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "", nil, codexTurnJSON); code != 403 || !strings.Contains(body, "their 1 requests") {
		t.Errorf("past the trials' count: %d %s", code, body)
	}
}

// TestR10M8CodexCredentialHalfWritten: a sign-in file that is JSON but not
// the renewal's form, or the renewal's half written, or a value of more
// than one line, is no sign-in: the one read before is kept, and nothing
// of the file goes to the backend as a token. The account's placeholder
// is no account.
func TestR10M8CodexCredentialHalfWritten(t *testing.T) {
	for _, b := range []string{`{"resources":[{"generic_secret":{"secret":{"inline_string":"Bearer t`, `{"other":"shape"}`, `[]`, `"quoted"`, "Bearer a\nBearer b", `{"resources":[]}`} {
		if v := RenewedValue([]byte(b)); v != "" {
			t.Errorf("RenewedValue(%q) = %q, want none", b, v)
		}
	}
	dir := t.TempDir()
	tok, acct := filepath.Join(dir, "codex.yaml"), filepath.Join(dir, "codex-account.yaml")
	os.WriteFile(tok, []byte(`{"resources":[{"generic_secret":{"secret":{"inline_string":"Bearer t1"}}}]}`), 0o600)
	os.WriteFile(acct, []byte(`{"resources":[{"generic_secret":{"secret":{"inline_string":"Bearer not-renewed-yet"}}}]}`), 0o600)
	c := &CodexCredential{TokenFile: tok, AccountFile: acct}
	if v, a, err := c.Get(); err != nil || v != "Bearer t1" || a != "" {
		t.Errorf("%q %q %v", v, a, err)
	}
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(tok, []byte(`{"resources":[{"generic_secret":{"secret":{"inline_str`), 0o600)
	if v, _, err := c.Get(); err != nil || v != "Bearer t1" {
		t.Errorf("a half-written file: %q %v", v, err)
	}
}

// TestR10M8CodexSessionsBounded: sessions are kept a day from when they
// were last named and at most Most of them, the least lately named
// forgotten first; an id not in Codex's form is passed but not kept.
func TestR10M8CodexSessionsBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	s := &CodexSessions{Most: 3, Keep: time.Hour, Now: func() time.Time { return now }}
	a, b := message.Caller{Agent: "a"}, message.Caller{Agent: "b"}
	for _, id := range []string{"s1", "s2", "s3"} {
		if !s.Name(id, a) {
			t.Fatal(id)
		}
	}
	now = now.Add(time.Minute)
	s.Name("s1", a) // s2 is now the least lately named
	if !s.Name("s4", a) || s.Name("s1", b) || s.Name("s3", b) {
		t.Error("a kept session given to another agent")
	}
	if !s.Name("s2", b) {
		t.Error("the least lately named was not forgotten")
	}
	now = now.Add(2 * time.Hour)
	if !s.Name("s1", b) || len(s.seen) != 1 {
		t.Errorf("expired sessions kept: %d", len(s.seen))
	}
	if codexSessionID(strings.Repeat("x", 129)) || codexSessionID("a b") || !codexSessionID("0193b0a0-0000-7000-8000-000000000001") {
		t.Error("codexSessionID")
	}
}

// TestR10M8CodexTurnBody: a turn whose body names its model twice, or no
// model, or is not one JSON object, or is larger than the meter reads, is
// refused before it reaches the backend; what passes keeps its length.
func TestR10M8CodexTurnBody(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) {
		c.Admit = func(_ message.Caller, model string, _ bool) error {
			if model != "gpt-5.5" {
				return codexError("not a trial's model")
			}
			return nil
		}
	})
	for _, body := range []string{`{"model":"gpt-5.5","model":"o-dear"}`, `{"input":[]}`, `[{"model":"gpt-5.5"}]`, `{"model":"gpt-5.5"} {"model":"x"}`, `{"model":"gpt-5.5"`} {
		code, _, b := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, body)
		if code != http.StatusForbidden || !strings.Contains(b, CodexRefusalCode) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	select {
	case s := <-got:
		t.Errorf("a refused turn reached the backend: %+v", s)
	default:
	}
	_, b, err := codexTurnBody(io.NopCloser(io.MultiReader(strings.NewReader(`{"model":"m","input":"`), io.LimitReader(zeros{}, codexMostTurn))), -1, &CodexHeads{}, "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, b); err != errTooLarge {
		t.Errorf("a body larger than the meter passes: %v", err)
	}
	// A body that names its model again at its end is cut there: the
	// backend never has it whole.
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, `{"model":"gpt-5.5","input":"`+strings.Repeat("x", 200<<10)+`","model":"o"}`); code != http.StatusForbidden || !strings.Contains(body, "twice") {
		t.Errorf("a second model at the end: %d %s", code, body)
	}
	select {
	case s := <-got:
		t.Errorf("a body cut on its way was answered by the backend: %+v", s)
	default:
	}
	if code, _, _ := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON); code != http.StatusOK {
		t.Errorf("a turn: %d", code)
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = '0'
	}
	return len(b), nil
}

// TestR10M8CodexStripHeaders: what an answer says of the plan's credits,
// offers, kind or account does not reach the pod; its standing does.
func TestR10M8CodexStripHeaders(t *testing.T) {
	h := http.Header{}
	for _, n := range []string{"X-Codex-Credits-Balance", "X-Codex-Credits-Has-Credits", "X-Codex-Promo-Message", "X-Codex-Plan-Type", "X-Openai-Account-Id", "Openai-Organization", "Set-Cookie"} {
		h.Set(n, "x")
	}
	h.Set("X-Codex-Primary-Used-Percent", "1")
	h.Set("Openai-Model", "gpt-5.5")
	codexStripHeaders(h)
	if len(h) != 2 || h.Get("X-Codex-Primary-Used-Percent") == "" || h.Get("Openai-Model") == "" {
		t.Errorf("%v", h)
	}
}

// TestR10M8LastOfFirst: the second provider's records do not push the
// first provider's out of the last n looked back over; with none of them,
// one read of n, as before.
func TestR10M8LastOfFirst(t *testing.T) {
	var log [][]byte
	for i := 0; i < 40; i++ {
		if i%4 == 0 {
			log = append(log, []byte(`{"model":"m"}`))
		} else {
			log = append(log, []byte(`{"model":"m","provider":"codex"}`))
		}
	}
	var asked []int
	fetch := func(n int) ([][]byte, error) {
		asked = append(asked, n)
		return log[max(0, len(log)-n):], nil
	}
	rs, err := LastOfFirst(5, fetch, func(b []byte) []byte { return b })
	if err != nil || len(rs) != 5 || OfProvider(rs[0]) != "" || fmt.Sprint(asked) != "[5 10 20]" {
		t.Errorf("%d %v %v", len(rs), asked, err)
	}
	log, asked = log[:0:0], nil
	for i := 0; i < 40; i++ {
		log = append(log, []byte(`{"model":"m"}`))
	}
	if rs, _ := LastOfFirst(5, fetch, func(b []byte) []byte { return b }); len(rs) != 5 || fmt.Sprint(asked) != "[5]" {
		t.Errorf("first only: %d %v", len(rs), asked)
	}
}

// TestR10M8CodexBodyNotHeld: a turn's body is not held by the meter (the
// hard-tier review of slice A5: bodies held whole could take the meter,
// and the first provider with it, out of memory): what is read before it
// passes is its head, up to the model; a head too large for the room held
// for heads is asked again later (503), and the room comes back.
func TestR10M8CodexBodyNotHeld(t *testing.T) {
	big := `{"model":"gpt-5.5","input":"` + strings.Repeat("x", 8<<20) + `"}`
	held := &CodexHeads{}
	model, b, err := codexTurnBody(io.NopCloser(strings.NewReader(big)), -1, held, "p")
	if err != nil || model != "gpt-5.5" || len(b.head) > 32<<10 {
		t.Fatalf("%q %v head=%d", model, err, len(b.head))
	}
	n, err := io.Copy(io.Discard, b)
	if err != nil || n != int64(len(big)) || b.sent.Load() != n || held.held() != 0 {
		t.Errorf("passed %d of %d, %v, held %d", n, len(big), err, held.held())
	}
	late := `{"input":"` + strings.Repeat("x", 64<<10) + `","model":"gpt-5.5"}`
	small := &CodexHeads{Most: 48 << 10}
	if _, _, err := codexTurnBody(io.NopCloser(strings.NewReader(late)), -1, small, "p"); err != errNoRoom || small.held() != 0 {
		t.Errorf("a head beyond the room: %v, held %d", err, small.held())
	}
	whole := `{"model":"gpt-5.5"}`
	if _, b, err := codexTurnBody(io.NopCloser(strings.NewReader(whole)), -1, held, "p"); err != nil {
		t.Error(err)
	} else if got, _ := io.ReadAll(b); string(got) != whole || held.held() != 0 {
		t.Errorf("%q held %d", got, held.held())
	}
}

// TestR10M8CodexUnavailable: what passes in a moment is answered with a
// 503, which Codex asks again: no sign-in yet, a backend not reached.
func TestR10M8CodexUnavailable(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) {
		c.Credential = func() (string, string, error) { return "", "", errNoSignIn }
	})
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON); code != http.StatusServiceUnavailable || !strings.Contains(body, CodexUnavailableCode) {
		t.Errorf("no sign-in: %d %s", code, body)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	front = codexFor(t, dead, ledger, nil)
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON); code != http.StatusServiceUnavailable || !strings.Contains(body, "could not reach") {
		t.Errorf("no backend: %d %s", code, body)
	}
}

// TestR10M8CodexErrorBodies: an error the backend answers passes cut to
// what Codex reads of it; a refused sign-in is the meter's final refusal.
func TestR10M8CodexErrorBodies(t *testing.T) {
	answer := func(code int, body string) (*http.Response, *Refusal, string) {
		resp := &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		ref, _, _ := codexCleanError(resp, resp.Header.Clone())
		b, _ := io.ReadAll(resp.Body)
		return resp, ref, string(b)
	}
	_, _, b := answer(400, `{"error":{"type":"invalid_request_error","message":"no such model","param":"model","account_id":"acct-1","email":"someone@example.com"}}`)
	if strings.Contains(b, "acct-1") || strings.Contains(b, "example.com") || !strings.Contains(b, "no such model") {
		t.Errorf("400: %s", b)
	}
	_, _, b = answer(500, `<html>workspace of someone</html>`)
	if strings.Contains(b, "someone") || !strings.Contains(b, "answered 500") {
		t.Errorf("500: %s", b)
	}
	resp, _, b := answer(401, `{"error":{"message":"token expired for someone@example.com"}}`)
	if resp.StatusCode != 403 || strings.Contains(b, "example.com") || !strings.Contains(b, CodexRefusalCode) {
		t.Errorf("401: %d %s", resp.StatusCode, b)
	}
	_, ref, b := answer(429, `{"error":{"type":"usage_limit_reached","plan_type":"plus","resets_at":5,"limit_window_minutes":300}}`)
	if ref == nil || ref.Limit != "five_hour" || ref.ResetsAt != 5 || strings.Contains(b, "plus") {
		t.Errorf("429: %+v %s", ref, b)
	}
}

// TestR10M8CodexScan: the scan reads the top level's model alone, as the
// backend's JSON does, whatever the body's nesting, strings and escapes.
func TestR10M8CodexScan(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"a","input":[{"model":"b"}]}`:             "a",
		`{"input":{"model":"x","y":["model"]},"model":"a"}`: "a",
		` { "stream" : true , "model" : "gpt-5.5" } `:       "gpt-5.5",
		`{"input":"\"model\":\"x\"","model":"a"}`:           "a",
		`{"mod\u0065l":"x","model":"a"}`:                    "", // "model" spelled another way
		`{"model":"a","model":"b"}`:                         "",
		`{"model":1}`:                                       "",
		`{"model":"a"}{"model":"b"}`:                        "",
		`["model","a"]`:                                     "",
		`{"model":"a"`:                                      "",
		`{"model":"a\"b"}`:                                  "",
	} {
		model, b, err := codexTurnBody(io.NopCloser(strings.NewReader(body)), -1, &CodexHeads{}, "p")
		if err == nil {
			_, err = io.Copy(io.Discard, b)
		}
		if got := map[bool]string{true: model, false: ""}[err == nil]; got != want {
			t.Errorf("%s: %q %v, want %q", body, model, err, want)
		}
	}
}

// TestR10M8CodexBodyEndBeforeSent: a body that only its end shows to be
// one the meter does not pass (an object not closed), or that names an
// empty model, never reaches the backend whole, whether the request
// declares its length (where the transport stops reading at that length
// and never asks for the end) or not (the hard-tier re-review of slice
// A5, R1).
func TestR10M8CodexBodyEndBeforeSent(t *testing.T) {
	big := strings.Repeat("x", 200<<10)
	bodies := map[string]string{
		"not closed, small":  `{"model":"gpt-5.5","input":[]`,
		"not closed, large":  `{"model":"gpt-5.5","input":"` + big + `"`,
		"empty model, small": `{"model":"","input":[]}`,
		"empty model, large": `{"model":"","input":"` + big + `"}`,
	}
	got := make(chan codexSeen, 8)
	front := codexFor(t, plan(t, got), &Ledger{Idle: time.Minute, Longest: time.Hour}, nil)
	for name, body := range bodies {
		for _, sized := range []bool{true, false} {
			var r io.Reader = strings.NewReader(body)
			if !sized {
				r = io.MultiReader(r) // no length known: sent chunked
			}
			req, _ := http.NewRequest(http.MethodPost, front.URL+CodexTurnPath, r)
			req.Header.Set("X-Egress-Caller", "10.0.0.1")
			if sized != (req.ContentLength == int64(len(body))) {
				t.Fatalf("%s: length %d", name, req.ContentLength)
			}
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s (length declared %v): %d %s", name, sized, resp.StatusCode, answer)
			}
			select {
			case s := <-got:
				t.Errorf("%s (length declared %v): the backend read the whole body: %+v", name, sized, s)
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	// A whole body still passes, declared or not, in its head or past it.
	for _, body := range []string{codexTurnJSON, `{"model":"gpt-5.5","input":"` + big + `"}`} {
		for _, sized := range []bool{true, false} {
			var r io.Reader = strings.NewReader(body)
			if !sized {
				r = io.MultiReader(r)
			}
			req, _ := http.NewRequest(http.MethodPost, front.URL+CodexTurnPath, r)
			req.Header.Set("X-Egress-Caller", "10.0.0.1")
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("a whole body of %d bytes (length declared %v): %d", len(body), sized, resp.StatusCode)
				continue
			}
			<-got
		}
	}
}

// TestR10M8CodexHeadRoomEach: one caller's heads take no more than its
// share of the room for heads, so that a pod holding heads it never
// finishes has its own turns asked again later and not another agent's
// (the hard-tier re-review of slice A5, R2); its room comes back when the
// heads go.
func TestR10M8CodexHeadRoomEach(t *testing.T) {
	h := &CodexHeads{}
	for i := 0; i < codexHeadRoomEach/(16<<10); i++ {
		if !h.take("a", 16<<10) {
			t.Fatalf("a's share ran out at %d", i)
		}
	}
	if h.take("a", 1) || !h.take("b", 16<<10) {
		t.Errorf("past a's share: a took more, or b none")
	}
	h.give("b", 16<<10)
	for i := 1; i < codexHeadRoom/codexHeadRoomEach; i++ {
		if !h.take(fmt.Sprint(i), codexHeadRoomEach) {
			t.Fatalf("the room ran out at %d callers", i)
		}
	}
	if h.take("b", 1) || h.held() != codexHeadRoom {
		t.Errorf("past the room: held %d", h.held())
	}

	got := make(chan codexSeen, 8)
	heads := &CodexHeads{Each: 64 << 10}
	front := codexFor(t, plan(t, got), &Ledger{Idle: time.Minute, Longest: time.Hour}, func(c *Codex) { c.Heads = heads })
	pr, pw := io.Pipe()
	stalled := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, front.URL+CodexTurnPath, pr)
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			stalled <- 0
			return
		}
		resp.Body.Close()
		stalled <- resp.StatusCode
	}()
	go func() {
		io.WriteString(pw, `{"input":"`+strings.Repeat("x", 40<<10))
	}()
	// The head's first 16 KiB taken before it is read, and what is read:
	// another 16 KiB is past the pod's share.
	deadline := time.Now().Add(10 * time.Second)
	for heads.held() < 56<<10 {
		if time.Now().After(deadline) {
			t.Fatalf("the stalled head holds %d", heads.held())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON); code != http.StatusServiceUnavailable || !strings.Contains(body, CodexUnavailableCode) {
		t.Errorf("the pod past its share: %d %s", code, body)
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.2", nil, codexTurnJSON); code != 200 {
		t.Errorf("another agent's turn: %d %s", code, body)
	} else {
		<-got
	}
	pw.CloseWithError(io.ErrUnexpectedEOF)
	<-stalled
	for deadline = time.Now().Add(10 * time.Second); heads.held() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the room after the stalled head went: %d", heads.held())
		}
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON); code != 200 {
		t.Errorf("the pod's turn after: %d %s", code, body)
	}
}

// TestR7M8CodexPlanUsageIsAReading: the plan's standing the reading job
// asks is recorded as a reading of the plan, of no model and of the
// account's label (ADR 0148, slice C6); a limit reached is a refusal of the
// plan's until the fullest window's reset; nothing is recorded of an
// answer that says no window.
func TestR7M8CodexPlanUsageIsAReading(t *testing.T) {
	got := make(chan codexSeen, 8)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	obs := &Observer{Every: time.Hour}
	front := codexFor(t, plan(t, got), ledger, func(c *Codex) {
		c.ReadingAgent = "usage-reading"
		c.Sure = func(ctx context.Context, ip string) (message.Caller, bool) { return c.Identify(ctx, ip) }
		c.Observer = obs
	})
	for i := 0; i < 2; i++ {
		code, _, _ := codexAsk(t, front, http.MethodGet, "/backend-api/wham/usage", "10.0.0.3", nil, "")
		<-got
		if code != 200 {
			t.Fatalf("the plan's standing: %d", code)
		}
	}
	rs := obs.Take()
	if len(rs) != 2 {
		t.Fatalf("each reading of the plan's standing is recorded: %+v", rs)
	}
	r := rs[0]
	if r.Model != "" || r.Provider != ProviderCodex || r.Account != "plan" || r.Agent != "usage-reading" || r.Refused != nil || r.Code != 0 ||
		r.Info.Status != "allowed" || r.Info.Windows["five_hour"].Utilization != 0.12 || r.Info.Windows["five_hour"].ResetsAt != 1765000000 {
		t.Errorf("the reading: %+v", r)
	}
	// Another pod is refused it, and nothing is read.
	code, _, _ := codexAsk(t, front, http.MethodGet, "/backend-api/wham/usage", "10.0.0.1", nil, "")
	if code != 403 || len(obs.Take()) != 0 {
		t.Errorf("another pod asked the plan's standing: %d", code)
	}

	li, refusal, ok := CodexUsageStanding(json.RawMessage(`{"allowed":false,"limit_reached":true,
		"primary_window":{"used_percent":100,"limit_window_seconds":18000,"reset_at":1765000000},
		"secondary_window":{"used_percent":64,"limit_window_seconds":604800,"reset_at":1765500000}}`))
	if !ok || li.Status != "rejected" || refusal == nil || refusal.Limit != "five_hour" || refusal.ResetsAt != 1765000000 ||
		li.Windows["seven_day"].Utilization != 0.64 {
		t.Errorf("a limit reached: %+v %+v", li, refusal)
	}
	// A week spent leaves its five hours full too: held until the later reset.
	li, refusal, ok = CodexUsageStanding(json.RawMessage(`{"allowed":false,"limit_reached":true,
		"primary_window":{"used_percent":100,"limit_window_seconds":18000,"reset_at":1765000000},
		"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":1765500000}}`))
	if !ok || refusal == nil || refusal.Limit != "seven_day" || refusal.ResetsAt != 1765500000 {
		t.Errorf("both windows full: %+v", refusal)
	}
	// A reset said only in seconds from now.
	at := time.Unix(1765000000, 0)
	li, _, _ = codexUsageStanding(json.RawMessage(`{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":5,"limit_window_seconds":18000,"reset_after_seconds":600}}`), func() time.Time { return at })
	if li.Windows["five_hour"].ResetsAt != 1765000600 {
		t.Errorf("a reset in seconds from now: %+v", li)
	}
	li, refusal, ok = CodexUsageStanding(json.RawMessage(`{"allowed":true,"limit_reached":false,"secondary_window":{"used_percent":7,"limit_window_seconds":2592000,"reset_at":1}}`))
	if !ok || refusal != nil || li.Windows["43200_minutes"].Utilization != 0.07 {
		t.Errorf("a window of another length: %+v", li)
	}
	if _, _, ok := CodexUsageStanding(json.RawMessage(`{"allowed":true,"limit_reached":false}`)); ok {
		t.Error("a standing with no window was taken")
	}
}
