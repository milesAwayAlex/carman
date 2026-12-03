package meter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// TestR10ShadowChangesNothingThatGoesOut: with the bindings in shadow,
// every request goes out on the account held, as without them, and gets
// the API's own answer, a refusal too; what the meter records beside it is
// what it would have done: the harness's quota check binds nothing, the
// session's first message places it, and the API's refusal of its account
// moves it, the requests after still going out as held.
func TestR10ShadowChangesNothingThatGoesOut(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	accounts.Seed(Logged{Held: "a"})
	var wentOut []string
	refuse := false
	reset := time.Now().Add(3 * time.Hour).Unix()
	week := time.Now().Add(48 * time.Hour).Unix()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		wentOut = append(wentOut, r.Header.Get("Authorization"))
		if strings.Contains(string(body), `"max_tokens":1,`) {
			// The quota check: refused with nothing of the standing.
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Error"}}`)
			return
		}
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.3")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", itoa(week))
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", itoa(reset))
		if refuse {
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)
			return
		}
		h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
		h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":9000}}`)
	}))
	defer api.Close()
	up, _ := url.Parse(api.URL)
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Told: func(w Would) { told = append(told, w) }}
	p := &Proxy{Upstream: up, Transport: api.Client().Transport, Accounts: accounts, Bindings: bindings, CallerHeader: "X-Egress-Caller",
		Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour},
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "desk", Pod: "desk-0", PodUID: "u"}, true
		}}
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func(session, body string) int {
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(body))
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		req.Header.Set("X-Claude-Code-Session-Id", session)
		req.Header.Set("Anthropic-Beta", "oauth-2025-04-20,extended-cache-ttl-2025-04-11")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	message := `{"model":"claude-fable-5-2","max_tokens":32000,"messages":[{"role":"user","content":"go on"}]}`
	if code := ask("throwaway", `{"model":"claude-haiku-5-5","max_tokens":1,"messages":[{"role":"user","content":"quota"}]}`); code != 429 {
		t.Errorf("the quota check: %d", code)
	}
	if _, ok := bindings.Bound("throwaway"); ok || len(told) != 0 {
		t.Errorf("the quota check bound a session, or its bare 429 was taken for a refusal: %+v", told)
	}
	if code := ask("s1", message); code != 200 {
		t.Fatalf("a message: %d", code)
	}
	if b, ok := bindings.Bound("s1"); !ok || b.Account != "a" || b.Model != "claude-fable-5-2" || b.Prefix != 9000 || len(told) != 1 || told[0].Kind != "placed" || told[0].Actual != "a" {
		t.Fatalf("placed: %+v, %+v", b, told)
	}
	refuse = true
	if code := ask("s1", message); code != 429 {
		t.Errorf("the API's refusal did not reach the caller as it was: %d", code)
	}
	if b, _ := bindings.Bound("s1"); b.Account != "b" || len(told) != 3 || told[1].Kind != "rested" || told[2].Kind != "moved" || told[2].Limit != "five_hour" || told[2].Until != reset || told[2].CacheTokens != 9000 || told[2].Live {
		t.Fatalf("moved: %+v, %+v", b, told)
	}
	refuse = false
	if code := ask("s1", message); code != 200 {
		t.Errorf("the next message: %d", code)
	}
	for i, cred := range wentOut {
		if cred != "Bearer cred-a" {
			t.Errorf("request %d went out on %q: the shadow changed where a request goes", i, cred)
		}
	}
	if len(wentOut) != 4 {
		t.Errorf("%d requests reached the API", len(wentOut))
	}
	// What went where, against where it would have gone.
	got := map[string]int64{}
	for _, row := range bindings.TakeTally() {
		got[row.Would+">"+row.Actual] += row.Requests
	}
	if got["a>a"] != 1 || got["b>a"] != 1 || len(got) != 2 {
		t.Errorf("the tally: %v", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
