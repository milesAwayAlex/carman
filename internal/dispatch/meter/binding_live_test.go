package meter

import (
	"context"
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

// TestR10LiveBindingsDecideWhereARequestGoes: where bindings decide, a
// session at work when they began stays on the account held and is not
// moved; a new session is placed, accounts with a five-hour window first,
// and its requests really go out there; a request with no session, the
// quota check, and an agent an account is held for go as before. The
// API's refusal of a session's account moves it, and the refused request
// is sent again on the account it moves to: the caller sees the answer.
// A request too long to keep is not sent again. A person's word on which
// account to hold brings every session to it.
func TestR10LiveBindingsDecideWhereARequestGoes(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	accounts.Seed(Logged{Held: "b", HeldAt: began, For: map[string]string{"job": "a"}})
	type sent struct{ cred, session string }
	var wentOut []sent
	refuse := map[string]bool{}
	reset := time.Now().Add(3 * time.Hour).Unix()
	week := time.Now().Add(48 * time.Hour).Unix()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
		wentOut = append(wentOut, sent{cred, r.Header.Get("X-Claude-Code-Session-Id")})
		if !strings.Contains(string(body), `"messages":[{"role":"user","content":"go on`) {
			t.Errorf("the request did not arrive whole: %d bytes", len(body))
		}
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.3")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", itoa(week))
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		if cred == "a" { // account a has a five-hour window, b has none
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", itoa(reset))
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.2")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		}
		if refuse[cred] {
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", itoa(reset))
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)
			return
		}
		h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":9000}}`)
	}))
	defer api.Close()
	up, _ := url.Parse(api.URL)
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Live: true, Told: func(w Would) { told = append(told, w) }}
	accounts.Told = bindings.Gather
	// What the log holds of the accounts: a has a five-hour window.
	bindings.Seed(Logged{Accounts: map[string]LoggedAccount{
		"a": {Stood: Stood{FiveHour: Window{Utilization: 0.2, ResetsAt: reset}, SevenDay: Window{Utilization: 0.3, ResetsAt: week}, At: time.Now()}},
		"b": {Stood: Stood{SevenDay: Window{Utilization: 0.1, ResetsAt: week + 86400}, At: time.Now()}, NoFiveHour: true}}})
	// Bindings begin to decide: the session at work stays where it is.
	bindings.Adopt(map[string]Adopted{"at-work": {Last: time.Now().Add(-10 * time.Minute), Account: accounts.Held()}, "long-silent": {Last: time.Now().Add(-3 * time.Hour), Account: accounts.Held()}})
	p := &Proxy{Upstream: up, Transport: api.Client().Transport, Accounts: accounts, Bindings: bindings, CallerHeader: "X-Egress-Caller",
		Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour},
		Identify: func(_ context.Context, ip string) (message.Caller, bool) {
			return message.Caller{Agent: map[string]string{"10.0.0.1": "desk", "10.0.0.2": "job"}[ip], Pod: "pod-" + ip, PodUID: ip}, true
		}}
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func(from, session string, more ...string) int {
		body := `{"model":"claude-fable-5-2","max_tokens":32000,"messages":[{"role":"user","content":"go on` + strings.Join(more, "") + `"}]}`
		if session == "quota" {
			body = `{"model":"claude-haiku-5-5","max_tokens":1,"messages":[{"role":"user","content":"go on"}]}`
		}
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(body))
		req.Header.Set("X-Egress-Caller", from)
		if session != "" {
			req.Header.Set("X-Claude-Code-Session-Id", session)
		}
		req.Header.Set("Anthropic-Beta", "extended-cache-ttl-2025-04-11")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	on := func() string {
		var out []string
		for _, s := range wentOut {
			out = append(out, s.cred)
		}
		wentOut = nil
		return strings.Join(out, " ")
	}
	if len(told) != 1 || told[0].Kind != "adopted" || told[0].To != "b" || told[0].Requests != 1 || !told[0].Live {
		t.Fatalf("at the start: %+v", told)
	}
	ask("10.0.0.1", "at-work")
	ask("10.0.0.1", "new")
	ask("10.0.0.1", "")
	ask("10.0.0.1", "quota")
	ask("10.0.0.2", "of-a-held-agent")
	if got := on(); got != "b a b b a" {
		t.Errorf("a session at work, a new one, none, the quota check, a held agent's went out on: %s", got)
	}
	if b, _ := bindings.Bound("new"); b.Account != "a" || told[len(told)-1].Kind != "placed" || !told[len(told)-1].Live {
		t.Errorf("the new session: %+v, %+v", b, told[len(told)-1])
	}
	if _, ok := bindings.Bound("quota"); ok {
		t.Error("the quota check bound a session")
	}
	if _, ok := bindings.Bound("of-a-held-agent"); ok {
		t.Error("a held agent's session was bound")
	}
	// The API refuses account a: the request is sent again on b, and the
	// caller sees the answer; the next goes straight to b.
	refuse["a"] = true
	if code := ask("10.0.0.1", "new"); code != 200 {
		t.Errorf("a request refused for a limit was not answered by the other account: %d", code)
	}
	if got := on(); got != "a b" {
		t.Errorf("the refused request went out on: %s", got)
	}
	if b, _ := bindings.Bound("new"); b.Account != "b" {
		t.Errorf("after the refusal: %+v", b)
	}
	ask("10.0.0.1", "new")
	ask("10.0.0.1", "newer") // a rests: not placed there
	if got := on(); got != "b b" {
		t.Errorf("after the move, and a session new meanwhile: %s", got)
	}
	// A held agent's request refused is refused: none goes elsewhere.
	if code := ask("10.0.0.2", "of-a-held-agent"); code != 429 || on() != "a" {
		t.Errorf("a held agent's request refused: %d", code)
	}
	// A person tells the proxy to hold a (which answers again): every
	// session comes to it, and its rest is forgotten.
	refuse["a"] = false
	accounts.Seed(Logged{Held: "a", HeldAt: began.Add(time.Minute), For: map[string]string{"job": "a"}})
	ask("10.0.0.1", "new")
	ask("10.0.0.1", "at-work")
	ask("10.0.0.1", "")
	if got := on(); got != "a a a" {
		t.Errorf("after a hold: %s", got)
	}
	if w := told[len(told)-1]; w.Kind != "held" || w.To != "a" || w.Requests != 3 {
		t.Errorf("the hold: %+v", w)
	}
	// Told the same again, with sessions elsewhere: they come again.
	refuse["a"] = true
	ask("10.0.0.1", "new")
	refuse["a"] = false
	on()
	accounts.Seed(Logged{Held: "a", HeldAt: began.Add(2 * time.Minute)})
	if ask("10.0.0.1", "new"); on() != "a" {
		t.Error("told to hold the account held already, the session elsewhere did not come to it")
	}
	// A request too long to keep is not sent again: the refusal reaches
	// the caller, and the session has moved for its next request.
	p.MostKept = 256
	refuse["a"] = true
	if code := ask("10.0.0.1", "new", strings.Repeat(" and on", 100)); code != 429 || on() != "a" {
		t.Errorf("a long request refused: %d", code)
	}
	if ask("10.0.0.1", "new"); on() != "b" {
		t.Error("the session did not move after a refusal that could not be sent again")
	}
	for _, w := range told {
		if !w.Live {
			t.Errorf("told as if in shadow: %+v", w)
		}
	}
	// The room is given back as each request's handler ends, a moment
	// after its caller has the answer.
	for i := 0; i < 200 && p.kept.Load() != 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if p.kept.Load() != 0 {
		t.Errorf("%d bytes of requests still kept", p.kept.Load())
	}
}
