package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
)

// renewedFile writes a token where the renewal writes it for the meter,
// in renew-credential's form.
func renewedFile(t *testing.T, path, value string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"resources": []any{map[string]any{"generic_secret": map[string]any{"secret": map[string]any{"inline_string": value}}}}})
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// renewStage is the meter's second provider in front of the stand-in, as
// an installation has it in front of the plan's host: the sign-in read
// from the renewal's file, the renewal asked by a file beside it, each
// step recorded.
type renewStage struct {
	stand        *standIn
	front        *httptest.Server
	hostToken    string // the stand-in's token file
	cred, ask    string
	mu           sync.Mutex
	steps        []string
	lastAskTaken string
	now          time.Time
}

// later moves the stage's clock.
func (s *renewStage) later(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
}

func newRenewStage(t *testing.T, renewed, host string) *renewStage {
	dir := t.TempDir()
	s := &renewStage{now: time.Date(2026, 12, 15, 15, 20, 0, 0, time.UTC), hostToken: filepath.Join(dir, "host-token"), cred: filepath.Join(dir, "codex.yaml"), ask: filepath.Join(dir, "ask", "refresh")}
	os.MkdirAll(filepath.Dir(s.ask), 0o755)
	os.WriteFile(s.hostToken, []byte(host+"\n"), 0o600)
	renewedFile(t, s.cred, "Bearer "+renewed)
	s.stand = newStandIn(s.hostToken)
	srv := httptest.NewServer(s.stand)
	t.Cleanup(srv.Close)
	up, _ := url.Parse(srv.URL)
	cred := &meter.CodexCredential{TokenFile: s.cred}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := &meter.Codex{Upstream: up, Transport: http.DefaultTransport, Credential: cred.Get, CallerHeader: "X-Egress-Caller",
		Identify: func(_ context.Context, ip string) (message.Caller, bool) {
			return message.Caller{Agent: "worker", Pod: "worker-1", PodUID: "u1"}, ip == "10.0.0.1"
		},
		Ledger: &meter.Ledger{Idle: time.Minute, Longest: time.Hour}, Log: quiet, Sessions: &meter.CodexSessions{},
		Renew: &meter.CodexRenew{AskFile: s.ask, Every: 30 * time.Minute, Log: quiet,
			Now: func() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.now },
			Emit: func(typ, _ string, _ time.Time, r meter.CodexRefusal) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.steps = append(s.steps, typ+":"+r.Step)
			}}}
	s.front = httptest.NewServer(c)
	t.Cleanup(s.front.Close)
	return s
}

func (s *renewStage) turn(t *testing.T) (int, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"model": "gpt-test", "stream": true, "input": []any{codexUser("hello")}})
	req, _ := http.NewRequest(http.MethodPost, s.front.URL+"/backend-api/codex/responses", strings.NewReader(string(b)))
	req.Header.Set("X-Egress-Caller", "10.0.0.1")
	req.Header.Set("Authorization", "Bearer held-by-the-egress-proxy")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// renewal is the renewal's part, as codex-credential does it: a new ask
// (by its bytes) renews, giving the token named.
func (s *renewStage) renewal(t *testing.T, next string) bool {
	t.Helper()
	b, err := os.ReadFile(s.ask)
	if err != nil || string(b) == s.lastAskTaken {
		return false
	}
	s.lastAskTaken = string(b)
	renewedFile(t, s.cred, "Bearer "+next)
	return true
}

func (s *renewStage) seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.steps, " ")
}

// TestR10M8TheStandInRefusesAndTheRenewalCures (ADR 0155):
// the meter in front of the stand-in, which takes only the token
// the host would now take: the stand-in's 401 (token_invalid) reaches the
// pod as the meter's final refusal and asks the renewal once, however many
// refusals follow within the bound; the renewal's new token passes, the
// row recorded as passed and nobody told. Where the stand-in refuses the
// renewed token too, the owner is told once, and asked of no more.
func TestR10M8TheStandInRefusesAndTheRenewalCures(t *testing.T) {
	s := newRenewStage(t, "tok-1", "tok-22")
	for i := 0; i < 3; i++ {
		if code, body := s.turn(t); code != 403 || !strings.Contains(body, "inference_hook_denied") || !strings.Contains(body, "refused the egress proxy's sign-in") {
			t.Fatalf("the stand-in's refusal reached the pod as %d %s", code, body)
		}
	}
	if got := s.seen(); got != "model.codex.refresh:asked" {
		t.Fatalf("three refusals: %q", got)
	}
	ask, _ := os.ReadFile(s.ask)
	if !strings.Contains(string(ask), `"said":"status 401 token_invalid"`) || strings.Contains(string(ask), "tok-") {
		t.Fatalf("the ask: %s", ask)
	}
	if !s.renewal(t, "tok-22") || s.renewal(t, "tok-22") {
		t.Fatal("the renewal did not see one ask")
	}
	code, body := s.turn(t)
	if code != 200 || !strings.Contains(body, "response.completed") {
		t.Fatalf("the renewed token: %d %s", code, body)
	}
	if got := s.seen(); got != "model.codex.refresh:asked model.codex.refresh:passed" {
		t.Fatalf("after the renewal: %q", got)
	}
	s.stand.mu.Lock()
	denied := s.stand.denied
	s.stand.mu.Unlock()
	if denied != 3 {
		t.Errorf("the stand-in refused %d, not 3", denied)
	}

	// The host refuses the renewed token too: told once, asked no more.
	s = newRenewStage(t, "tok-1", "tok-99")
	s.turn(t)
	s.renewal(t, "tok-33")
	for i := 0; i < 3; i++ {
		s.later(20 * time.Second)
		s.turn(t)
	}
	if got := s.seen(); got != "model.codex.refresh:asked model.codex.refused:refused" {
		t.Fatalf("a renewed token refused: %q", got)
	}
	if s.renewal(t, "tok-44") {
		t.Error("the renewal was asked again after the owner was told")
	}
}

// TestR10M8TheMetersAskIsSetUp: the meter asks the renewal only where
// METER_CODEX_REFRESH_ASK names a file in a directory that is there, with
// a bound of a minute or more; and looks at the sign-in it holds for the
// ask's answer (ADR 0169).
func TestR10M8TheMetersAskIsSetUp(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	if r, err := codexRenew(ctx, nil, nil, quiet); r != nil || err != nil {
		t.Errorf("no file named: %v %v", r, err)
	}
	dir := t.TempDir()
	t.Setenv("METER_CODEX_REFRESH_ASK", filepath.Join(dir, "refresh"))
	if r, err := codexRenew(ctx, nil, nil, quiet); err != nil || r.Every != meter.CodexRefreshEvery || r.Emit != nil {
		t.Errorf("as shipped: %+v %v", r, err)
	}
	t.Setenv("METER_CODEX_REFRESH_EVERY", "10m")
	held := func() (string, string, error) { return "Bearer tok-1", "acct", nil }
	if r, err := codexRenew(ctx, func() (*api.Client, error) { return nil, os.ErrNotExist }, held, quiet); err != nil || r.Every != 10*time.Minute || r.Emit == nil ||
		r.Token == nil || r.Token() != "Bearer tok-1" {
		t.Errorf("ten minutes: %+v %v", r, err)
	}
	for _, bad := range []string{"10s", "soon"} {
		t.Setenv("METER_CODEX_REFRESH_EVERY", bad)
		if _, err := codexRenew(ctx, nil, nil, quiet); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	t.Setenv("METER_CODEX_REFRESH_EVERY", "")
	t.Setenv("METER_CODEX_REFRESH_ASK", filepath.Join(dir, "gone", "refresh"))
	if _, err := codexRenew(ctx, nil, nil, quiet); err == nil {
		t.Error("a directory that is not there was taken")
	}
}

// The renewal can succeed while every Codex item waits. A restart or
// rereading the same sign-in must not report recovery.
func TestR7CodexRenewalWithoutATurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex.yaml")
	renewedFile(t, path, "Bearer old")
	t.Setenv("METER_CODEX", "on")
	t.Setenv("METER_CODEX_CREDENTIAL", path)
	t.Setenv("METER_CODEX_ACCOUNT_ID", filepath.Join(t.TempDir(), "account.yaml"))
	c, err := codexProvider(&meter.Proxy{}, nil, nil, nil, nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	// The chart still supplies the renewal's files when the owner
	// turns off refreshOnRefusal. Observe scheduled renewals then too.
	c.Renew, err = codexRenew(t.Context(), nil, c.Credential, slog.Default())
	if err != nil || c.Renew == nil {
		t.Fatalf("scheduled renewal without asks: %v, %v", c.Renew, err)
	}
	steps := make(chan string, 4)
	c.Renew.Emit = func(typ, _ string, _ time.Time, rec meter.CodexRefusal) {
		steps <- typ + ":" + rec.Step
	}
	c.Renew.Refused("Bearer old", 401, "", meter.CodexTurnPath)
	renewedFile(t, path, "Bearer old")
	c.Renew.Token()
	select {
	case step := <-steps:
		t.Fatalf("unchanged sign-in: %s", step)
	default:
	}
	renewedFile(t, path, "Bearer replacement")
	go c.Renew.WatchRenewals(t.Context(), time.Millisecond)
	select {
	case step := <-steps:
		if step != "model.codex.refresh:renewed" {
			t.Fatal(step)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement not reported")
	}
}
