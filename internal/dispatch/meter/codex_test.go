package meter

import (
	"context"
	"encoding/json"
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

const codexTurnBody = `{"model":"gpt-5.5","stream":true,"input":[]}`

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
	code, h, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Session-Id": "0193b0a0-0000-7000-8000-000000000001"}, codexTurnBody)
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
	code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.9", nil, codexTurnBody)
	final("no agent's pod", code, body)
	for _, p := range []string{"/backend-api/wham/accounts/check", "/backend-api/codex/models/../../wham/usage", "/backend-api//codex/responses", "/backend-api/ps/plugins", "/v1/messages"} {
		code, _, body = codexAsk(t, front, http.MethodGet, p, "10.0.0.1", nil, "")
		final(p, code, body)
	}
	code, _, body = codexAsk(t, front, http.MethodDelete, "/backend-api/codex/models", "10.0.0.1", nil, "")
	final("another method", code, body)
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Content-Encoding": "zstd"}, codexTurnBody)
	final("compressed", code, body)
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.2", nil, codexTurnBody)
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
	if code, _, _ := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"Session-Id": "s-shared"}, codexTurnBody); code != 200 {
		t.Fatalf("the first to name a session: %d", code)
	}
	<-got
	budget.Set(Standing{})
	code, _, body = codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.2", map[string]string{"Session-Id": "s-shared"}, codexTurnBody)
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
	code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "10.0.0.1", map[string]string{"X-Test": "limit"}, codexTurnBody)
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
	if !got.cut || got.tokens["output_tokens"] != 10 || got.model != "gpt-5.5" {
		t.Errorf("cut: %+v", got)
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
	if code, _, _ := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "", nil, codexTurnBody); code != 200 {
		t.Errorf("a trial's turn: %d", code)
	}
	if s := <-got; s.auth != "Bearer the-sign-in" {
		t.Errorf("the backend saw %+v", s)
	}
	if code, _, body := codexAsk(t, front, http.MethodPost, "/backend-api/codex/responses", "", nil, codexTurnBody); code != 403 || !strings.Contains(body, "their 1 requests") {
		t.Errorf("past the trials' count: %d %s", code, body)
	}
}
