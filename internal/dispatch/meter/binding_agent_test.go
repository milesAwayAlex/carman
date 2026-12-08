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

// TestR10ASessionsBindingIsItsAgentsOnly (security review L7): a binding
// is acted on only by the agent whose session it is. Another agent's pod
// that names the session's id goes out as if it named none: not on the
// session's account, and its answers count for no binding; after the
// binding lapses too.
func TestR10ASessionsBindingIsItsAgentsOnly(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	accounts.Seed(Logged{Held: "b", HeldAt: time.Now()})
	reset := time.Now().Add(3 * time.Hour).Unix()
	week := time.Now().Add(48 * time.Hour).Unix()
	var wentOut []string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		wentOut = append(wentOut, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-"))
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":9000}}`)
	}))
	defer api.Close()
	up, _ := url.Parse(api.URL)
	now := time.Now()
	bindings := &Bindings{Names: accounts.Names, Live: true, Now: func() time.Time { return now }}
	accounts.Told = bindings.Gather
	bindings.Seed(Logged{Accounts: map[string]LoggedAccount{
		"a": {Stood: Stood{FiveHour: Window{Utilization: 0.2, ResetsAt: reset}, SevenDay: Window{Utilization: 0.3, ResetsAt: week}, At: time.Now()}},
		"b": {Stood: Stood{SevenDay: Window{Utilization: 0.1, ResetsAt: week + 86400}, At: time.Now()}, NoFiveHour: true}}})
	p := &Proxy{Upstream: up, Transport: api.Client().Transport, Accounts: accounts, Bindings: bindings, CallerHeader: "X-Egress-Caller",
		Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour},
		Identify: func(_ context.Context, ip string) (message.Caller, bool) {
			return message.Caller{Agent: map[string]string{"10.0.0.1": "desk", "10.0.0.3": "other"}[ip], Pod: "pod-" + ip, PodUID: ip}, true
		}}
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func(from, session string) {
		body := `{"model":"claude-fable-5-2","max_tokens":32000,"messages":[{"role":"user","content":"go on"}]}`
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(body))
		req.Header.Set("X-Egress-Caller", from)
		req.Header.Set("X-Claude-Code-Session-Id", session)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	ask("10.0.0.1", "s1")
	before, ok := bindings.Bound("s1")
	if !ok || before.Account != "a" || before.Agent != "desk" {
		t.Fatalf("the session was not placed on a for desk: %+v %v", before, ok)
	}
	ask("10.0.0.3", "s1")
	if got := strings.Join(wentOut, " "); got != "a b" {
		t.Errorf("the session's request, then another agent's naming it, went out on: %s; want a b", got)
	}
	after, _ := bindings.Bound("s1")
	if after.Agent != "desk" || after.Account != "a" || after.requests != before.requests {
		t.Errorf("another agent's request counted for the session's binding: %+v, before %+v", after, before)
	}
	// Its binding lapses: the id is still the session's agent's, and
	// another agent naming it binds nothing.
	now = now.Add(2 * time.Hour)
	bindings.Sweep()
	wentOut = nil
	ask("10.0.0.3", "s1")
	if got, ok := bindings.Bound("s1"); ok {
		t.Errorf("another agent took a lapsed session's id: %+v", got)
	}
	ask("10.0.0.1", "s1")
	if got, ok := bindings.Bound("s1"); !ok || got.Agent != "desk" {
		t.Errorf("the session's own agent, after its lapse: %+v %v", got, ok)
	}
}
