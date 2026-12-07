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

// TestR7RecordSaysTheAccount: a pod's answers are recorded per account
// they went out on (ADR new-limits-per-account), so that what a point of
// each account costs can be measured; with one credential the record names
// none, as before.
func TestR7RecordSaysTheAccount(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	accounts.Seed(Logged{Held: "a"})
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	}))
	defer api.Close()
	up, _ := url.Parse(api.URL)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	p := &Proxy{Upstream: up, Transport: api.Client().Transport, Accounts: accounts, CallerHeader: "X-Egress-Caller", Ledger: ledger,
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "desk", Pod: "desk-0", PodUID: "u"}, true
		}}
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func() {
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","max_tokens":100,"messages":[]}`))
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	ask()
	accounts.Seed(Logged{Held: "b"})
	ask()
	ask()
	recs := ledger.Due(true)
	by := map[string]Record{}
	ids := map[string]bool{}
	for _, r := range recs {
		by[r.Account] = r
		ids[EventID(r)] = true
	}
	if len(recs) != 2 || by["a"].Requests != 1 || by["b"].Requests != 2 || by["b"].Tokens["output_tokens"] != 6 || len(ids) != 2 {
		t.Fatalf("records: %+v", recs)
	}
	if !strings.Contains(by["b"].String(), "account=b") {
		t.Errorf("the meter's own line: %s", by["b"].String())
	}
}
