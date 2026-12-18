package meter

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestR10M8CodexRefusalOfTheSignIn (ADR 0155):
// which answers of the plan's host are its refusal of the sign-in. A 401
// always (Codex itself renews on it); a 403 only when it says so the way
// the host says a credential's error (the identity headers Codex reads, or
// a token's code); a 403 for a policy, Cloudflare's page or one that says
// nothing is not; the code said is plain lowercase words, else none.
func TestR10M8CodexRefusalOfTheSignIn(t *testing.T) {
	xerr := func(code string) string {
		return base64.StdEncoding.EncodeToString([]byte(`{"error":{"code":"` + code + `"}}`))
	}
	for _, c := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		signIn bool
		code   string
	}{
		{"a 401 that says nothing", 401, nil, ``, true, ""},
		{"the stand-in's 401", 401, nil, `{"error":{"type":"token_invalid","code":"token_invalid","message":"the stand-in does not know this credential"}}`, true, "token_invalid"},
		{"a 401 with its code in the identity header", 401, map[string]string{"X-Error-Json": xerr("token_expired")}, `{"detail":"Unauthorized"}`, true, "token_expired"},
		{"a 401 whose code is a token's shape", 401, nil, `{"error":{"code":"eyJhbGciOiJIUzI1NiJ9"}}`, true, ""},
		{"a 403 the identity header calls an authorization error", 403, map[string]string{"X-Openai-Authorization-Error": "missing_authorization_header"}, `{"error":{"message":"no"}}`, true, ""},
		{"a 403 with a token's code", 403, nil, `{"error":{"message":"Your authentication token has been invalidated.","code":"token_invalidated"}}`, true, "token_invalidated"},
		{"a 403 with a token's code in detail", 403, nil, `{"detail":{"code":"token_revoked"}}`, true, "token_revoked"},
		{"a 403 with a token's code in the identity header", 403, map[string]string{"X-Error-Json": xerr("token_expired")}, `{}`, true, "token_expired"},
		{"the meter's own final refusal, passed on by a meter for trials", 403, nil, `{"error":{"type":"inference_hook_denied","code":"inference_hook_denied","message":"refused"}}`, false, "inference_hook_denied"},
		{"a workspace denied", 403, map[string]string{"X-Openai-Authorization-Error": "x"}, `{"detail":{"code":"codex_workspace_access_denied"}}`, false, "codex_workspace_access_denied"},
		{"a program not enabled", 403, nil, `{"error":{"code":"access_program_not_enabled"}}`, false, "access_program_not_enabled"},
		{"Cloudflare's page", 403, map[string]string{"Cf-Mitigated": "challenge"}, `<html>Sorry, you have been blocked. Cloudflare</html>`, false, ""},
		{"a 403 that says nothing", 403, nil, ``, false, ""},
		{"the plan's limit", 429, map[string]string{"X-Error-Json": xerr("token_expired")}, `{"error":{"type":"usage_limit_reached"}}`, false, ""},
		{"a 500", 500, nil, `{"error":{"code":"token_expired"}}`, false, ""},
	} {
		h := http.Header{}
		for k, v := range c.header {
			h.Set(k, v)
		}
		signIn, code := codexCredentialRefused(c.status, h, []byte(c.body))
		if signIn != c.signIn || (c.signIn && code != c.code) {
			t.Errorf("%s: the sign-in's refusal %v, code %q; want %v, %q", c.name, signIn, code, c.signIn, c.code)
		}
	}
	// What passes to the pod of a 403 that is the sign-in's is the meter's
	// own final refusal, as for a 401: nothing of the host's words.
	resp := &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"token_invalidated","message":"for someone@example.com"}}`))}
	ref, signIn, code := codexCleanError(resp, resp.Header.Clone())
	b, _ := io.ReadAll(resp.Body)
	if ref != nil || !signIn || code != "token_invalidated" || resp.StatusCode != 403 || !strings.Contains(string(b), CodexRefusalCode) ||
		!strings.Contains(string(b), "refused the egress proxy's sign-in") || strings.Contains(string(b), "example.com") {
		t.Errorf("a 403 of the sign-in passed as %d %s (%v %v %q)", resp.StatusCode, b, ref, signIn, code)
	}
}

// renewFake is the plan's host for these tests: it takes the tokens in
// good and refuses the rest with refuse (a status and a body).
type renewFake struct {
	mu     sync.Mutex
	good   map[string]bool
	open   bool // the model list passes whatever the token
	status int
	body   string
	asked  int
}

func (f *renewFake) server(t *testing.T) *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.asked++
		if f.open && r.URL.Path == CodexModelsPath {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"models":[]}`)
			return
		}
		if !f.good[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.status)
			io.WriteString(w, f.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, codexStream)
	}))
}

func (f *renewFake) take(tokens ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.good = map[string]bool{}
	for _, t := range tokens {
		f.good[t] = true
	}
}

type renewSeen struct {
	typ, id string
	rec     CodexRefusal
}

// renewRig is a Codex in front of the fake host with a CodexRenew whose
// clock the test moves, the token it puts on the test's to change (as the
// renewal does), and each step recorded.
type renewRig struct {
	front *httptest.Server
	r     *CodexRenew
	now   time.Time
	token string
	mu    sync.Mutex
	steps []renewSeen
}

func newRenewRig(t *testing.T, host *httptest.Server, dir string) *renewRig {
	g := &renewRig{now: time.Date(2026, 12, 15, 15, 20, 0, 0, time.UTC), token: "tok-1"}
	g.r = &CodexRenew{AskFile: filepath.Join(dir, "refresh"), Every: 30 * time.Minute,
		Now: func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now },
		Emit: func(typ, id string, _ time.Time, rec CodexRefusal) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.steps = append(g.steps, renewSeen{typ, id, rec})
		}}
	g.front = codexFor(t, host, &Ledger{Idle: time.Minute, Longest: time.Hour}, func(c *Codex) {
		c.Credential = func() (string, string, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			return "Bearer " + g.token, "acct-1", nil
		}
		c.Renew = g.r
	})
	return g
}

func (g *renewRig) turn(t *testing.T) (int, string) {
	t.Helper()
	code, _, body := codexAsk(t, g.front, http.MethodPost, CodexTurnPath, "10.0.0.1", nil, codexTurnJSON)
	return code, body
}

func (g *renewRig) set(token string, later time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if token != "" {
		g.token = token
	}
	g.now = g.now.Add(later)
}

func (g *renewRig) seen() []renewSeen {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]renewSeen(nil), g.steps...)
}

func steps(s []renewSeen) string {
	var out []string
	for _, x := range s {
		out = append(out, x.typ+":"+x.rec.Step)
	}
	return strings.Join(out, " ")
}

// TestR10M8ARefusedSignInIsRenewedOnce (ADR 0155):
// the plan's host refuses the sign-in (the stand-in's 401): the meter asks
// the renewal once, by a file that holds no token, and not again for
// refusals within the bound, however many; the renewal's new token passes,
// which ends the row, recorded and told to nobody.
func TestR10M8ARefusedSignInIsRenewedOnce(t *testing.T) {
	f := &renewFake{status: 401, body: `{"error":{"type":"token_invalid","code":"token_invalid","message":"the stand-in does not know this credential"}}`}
	f.take("tok-2")
	host := f.server(t)
	defer host.Close()
	dir := t.TempDir()
	g := newRenewRig(t, host, dir)
	for i := 0; i < 5; i++ {
		if code, body := g.turn(t); code != 403 || !strings.Contains(body, "refused the egress proxy's sign-in") {
			t.Fatalf("a refused sign-in reached the pod as %d %s", code, body)
		}
		g.set("", time.Minute)
	}
	if got := steps(g.seen()); got != "model.codex.refresh:asked" {
		t.Fatalf("five refusals within the bound gave %q, not one ask", got)
	}
	ask, err := os.ReadFile(filepath.Join(dir, "refresh"))
	var a map[string]string
	if err != nil || json.Unmarshal(ask, &a) != nil || a["said"] != "status 401 token_invalid" || a["asked"] != "2026-12-15T15:20:00Z" || len(a) != 2 || strings.Contains(string(ask), "tok-") {
		t.Fatalf("the ask: %v %s", err, ask)
	}
	rec := g.seen()[0].rec
	if rec.Status != 401 || rec.Code != "token_invalid" || rec.Path != CodexTurnPath || !rec.Since.Equal(rec.Asked) || rec.Unasked != "" {
		t.Errorf("the ask's record: %+v", rec)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("the ask was not written in one step: %v", left)
	}
	// The renewal renews: its token passes, and the row ends, recorded.
	g.set("tok-2", time.Minute)
	if code, body := g.turn(t); code != 200 {
		t.Fatalf("the renewed token: %d %s", code, body)
	}
	g.turn(t)
	s := g.seen()
	if steps(s) != "model.codex.refresh:asked model.codex.refresh:passed" || !s[1].rec.Renewed || !s[1].rec.Asked.Equal(s[0].rec.Asked) {
		t.Fatalf("after the renewal: %q %+v", steps(s), s)
	}
	for _, x := range s {
		if x.typ == TypeCodexRefused {
			t.Errorf("the owner was told of a refusal a renewal cured")
		}
	}
	// A new row within the bound of the last ask asks nothing; once the
	// bound is over, it asks again.
	f.take("tok-3")
	g.set("", 10*time.Minute)
	g.turn(t)
	if got := steps(g.seen()); got != "model.codex.refresh:asked model.codex.refresh:passed" {
		t.Fatalf("a refusal within the bound of the last ask: %q", got)
	}
	g.set("", 20*time.Minute)
	g.turn(t)
	if got := steps(g.seen()); got != "model.codex.refresh:asked model.codex.refresh:passed model.codex.refresh:asked" {
		t.Fatalf("a refusal past the bound: %q", got)
	}
}

// TestR10M8ARenewedSignInRefusedIsToldOnce (ADR 0155):
// the renewal's new token is refused too: the owner is told,
// once in the row (model.codex.refused), and the renewal is asked no more;
// a refused renewal leaves the token as it was, which asks again only past
// the bound (the renewal does not offer a refused refresh token again) and
// tells nothing (the renewal's own alarm does). A 403 for a policy asks
// nothing.
func TestR10M8ARenewedSignInRefusedIsToldOnce(t *testing.T) {
	f := &renewFake{status: 401, body: `{}`}
	host := f.server(t)
	defer host.Close()
	g := newRenewRig(t, host, t.TempDir())
	g.turn(t)
	g.set("tok-2", time.Minute) // renewed
	// Its first refusal, and one at the same moment (made before the swap
	// was taken everywhere), tell nothing; one past the grace tells.
	g.turn(t)
	g.set("", 10*time.Second)
	g.turn(t)
	if got := steps(g.seen()); got != "model.codex.refresh:asked" {
		t.Fatalf("a renewed token refused within the grace: %q", got)
	}
	for i := 0; i < 3; i++ {
		g.set("", 20*time.Second)
		g.turn(t)
	}
	g.set("tok-3", time.Hour) // renewed again (a person's ask), past the bound
	g.turn(t)
	s := g.seen()
	if steps(s) != "model.codex.refresh:asked model.codex.refused:refused" {
		t.Fatalf("a renewed token refused: %q", steps(s))
	}
	if r := s[1].rec; r.Status != 401 || !r.Asked.Equal(s[0].rec.Asked) || !r.Since.Equal(s[0].rec.Since) || !strings.HasPrefix(s[1].id, "codex/refused/") {
		t.Errorf("the refusal told: %s %+v", s[1].id, r)
	}
	// It passes again: the row ends; a later row may tell again.
	f.take("tok-3")
	g.turn(t)
	if got := steps(g.seen()); got != "model.codex.refresh:asked model.codex.refused:refused model.codex.refresh:passed" {
		t.Fatalf("passing again: %q", got)
	}

	// A refused renewal: the token stays; nothing more within the bound,
	// one ask past it, and nothing told.
	f2 := &renewFake{status: 401, body: `{}`}
	host2 := f2.server(t)
	defer host2.Close()
	g2 := newRenewRig(t, host2, t.TempDir())
	for i := 0; i < 4; i++ {
		g2.turn(t)
		g2.set("", 10*time.Minute)
	}
	if got := steps(g2.seen()); got != "model.codex.refresh:asked model.codex.refresh:asked" {
		t.Fatalf("a refused renewal: %q", got)
	}

	// A policy's 403 asks nothing; the pod has the host's words, cut.
	f3 := &renewFake{status: 403, body: `{"detail":{"code":"codex_workspace_access_denied","message":"not here"}}`}
	host3 := f3.server(t)
	defer host3.Close()
	g3 := newRenewRig(t, host3, t.TempDir())
	if code, body := g3.turn(t); code != 403 || strings.Contains(body, "sign-in") || len(g3.seen()) != 0 {
		t.Fatalf("a policy's 403: %d %s %q", code, body, steps(g3.seen()))
	}
}

// TestR10M8ARowIsTheRefusedPathsAndItsTime (ADR 0155,
// the review's S2 and S3): another path passing (the model list)
// does not end a row of refused turns, so a renewed token refused is still
// told; a row with no ask in it ends recorded by nobody; and a token
// refused long after the ask (twice the bound) is no answer to it: it
// asks anew and tells nothing.
func TestR10M8ARowIsTheRefusedPathsAndItsTime(t *testing.T) {
	f := &renewFake{status: 401, body: `{}`, open: true}
	host := f.server(t)
	defer host.Close()
	g := newRenewRig(t, host, t.TempDir())
	models := func() int {
		code, _, _ := codexAsk(t, g.front, http.MethodGet, CodexModelsPath, "10.0.0.1", nil, "")
		return code
	}
	g.turn(t)
	if models() != 200 {
		t.Fatal("the model list did not pass")
	}
	g.set("tok-2", time.Minute)
	g.turn(t)
	models()
	g.set("", time.Minute)
	g.turn(t)
	if got := steps(g.seen()); got != "model.codex.refresh:asked model.codex.refused:refused" {
		t.Fatalf("refused turns beside a model list that passes: %q", got)
	}

	// A token refused long after the ask, the row open with no request
	// between: asked anew, not told.
	f2 := &renewFake{status: 401, body: `{}`}
	host2 := f2.server(t)
	defer host2.Close()
	g2 := newRenewRig(t, host2, t.TempDir())
	g2.turn(t)
	g2.set("tok-2", 3*time.Hour)
	g2.turn(t)
	g2.set("", time.Minute)
	g2.turn(t)
	if got := steps(g2.seen()); got != "model.codex.refresh:asked model.codex.refresh:asked" {
		t.Fatalf("a token refused hours after the ask: %q", got)
	}

	// A row with no ask in it (within the bound of the last) ends with
	// nothing recorded.
	f3 := &renewFake{status: 401, body: `{}`}
	f3.take("tok-2")
	host3 := f3.server(t)
	defer host3.Close()
	g3 := newRenewRig(t, host3, t.TempDir())
	g3.turn(t)
	g3.set("tok-2", time.Minute)
	g3.turn(t)
	f3.take("tok-3")
	g3.set("", time.Minute)
	g3.turn(t)
	f3.take("tok-2")
	g3.turn(t)
	if got := steps(g3.seen()); got != "model.codex.refresh:asked model.codex.refresh:passed" {
		t.Fatalf("a row with no ask: %q", got)
	}
}

// TestR10M8AnAskNotWrittenIsSaid: an ask that cannot be written is
// recorded with why, and the bound holds all the same.
func TestR10M8AnAskNotWrittenIsSaid(t *testing.T) {
	f := &renewFake{status: 401, body: `{}`}
	host := f.server(t)
	defer host.Close()
	g := newRenewRig(t, host, filepath.Join(t.TempDir(), "gone"))
	g.turn(t)
	g.turn(t)
	s := g.seen()
	if steps(s) != "model.codex.refresh:asked" || !strings.HasPrefix(s[0].rec.Unasked, "the ask could not be written: ") {
		t.Fatalf("an ask not written: %+v", s)
	}
	// A nil CodexRenew (no renewal keeps the credential) asks nothing.
	var none *CodexRenew
	none.Refused("t", 401, "", CodexTurnPath)
	none.Passed("t", CodexTurnPath)
}

// TestR10M8AnUnansweredAskIsToldOnce (ADR new-unanswered-codex-ask):
// a while after an ask (CodexUnansweredAfter, never longer than the
// bound) the meter looks at the token it holds: still the one refused, in
// the same row, the renewal did not answer, and the owner is told once in
// the row (model.codex.unanswered), the asks going on as before; another
// token, or a request passing, is an answer and tells nothing; an ask
// that could not be written is told too, saying so.
func TestR10M8AnUnansweredAskIsToldOnce(t *testing.T) {
	f := &renewFake{status: 401, body: `{"error":{"code":"token_invalidated"}}`}
	host := f.server(t)
	defer host.Close()
	type timer struct {
		d time.Duration
		f func()
	}
	rig := func(dir string) (*renewRig, func() []timer) {
		g := newRenewRig(t, host, dir)
		var mu sync.Mutex
		var timers []timer
		g.r.Token = func() string { g.mu.Lock(); defer g.mu.Unlock(); return "Bearer " + g.token }
		g.r.After = func(d time.Duration, f func()) { mu.Lock(); defer mu.Unlock(); timers = append(timers, timer{d, f}) }
		return g, func() []timer { mu.Lock(); defer mu.Unlock(); out := timers; timers = nil; return out }
	}

	// The renewal never reads the ask: the token stays; told once, after
	// ten minutes; asked again past the bound, told no more.
	g, due := rig(t.TempDir())
	g.turn(t)
	ts := due()
	if len(ts) != 1 || ts[0].d != CodexUnansweredAfter {
		t.Fatalf("the ask's look: %+v", ts)
	}
	g.set("", 10*time.Minute)
	ts[0].f()
	s := g.seen()
	if steps(s) != "model.codex.refresh:asked model.codex.unanswered:unanswered" {
		t.Fatalf("an unanswered ask: %q", steps(s))
	}
	if r := s[1].rec; r.Status != 401 || r.Code != "token_invalidated" || r.Path != CodexTurnPath || !r.Asked.Equal(s[0].rec.Asked) || !r.Since.Equal(s[0].rec.Since) ||
		r.Waited != "10m0s" || r.Unasked != "" || s[1].id != "codex/unanswered/"+r.Since.UTC().Format(time.RFC3339Nano) {
		t.Errorf("the unanswered ask told: %s %+v", s[1].id, r)
	}
	g.set("", 30*time.Minute)
	g.turn(t)
	for _, x := range due() {
		x.f()
	}
	if got := steps(g.seen()); got != "model.codex.refresh:asked model.codex.unanswered:unanswered model.codex.refresh:asked" {
		t.Fatalf("a second unanswered ask in the row: %q", got)
	}
	// A request passes: the row ends; the next row may tell again.
	f.take("tok-1")
	g.turn(t)
	f.take()
	g.set("", time.Hour)
	g.turn(t)
	g.set("", 10*time.Minute)
	for _, x := range due() {
		x.f()
	}
	if got := steps(g.seen()); !strings.HasSuffix(got, "model.codex.refresh:passed model.codex.refresh:asked model.codex.unanswered:unanswered") {
		t.Fatalf("a later row's unanswered ask: %q", got)
	}

	// The renewal answers with another token, refused or not: nothing of
	// this; a request passing before the look: nothing.
	g2, due2 := rig(t.TempDir())
	g2.turn(t)
	g2.set("tok-2", 2*time.Minute)
	for _, x := range due2() {
		x.f()
	}
	if got := steps(g2.seen()); got != "model.codex.refresh:asked" {
		t.Fatalf("an ask answered by another token: %q", got)
	}
	f4 := &renewFake{status: 401, body: `{}`}
	host4 := f4.server(t)
	defer host4.Close()
	g3 := newRenewRig(t, host4, t.TempDir())
	var looks []func()
	g3.r.Token = func() string { return "Bearer tok-1" }
	g3.r.After = func(_ time.Duration, f func()) { looks = append(looks, f) }
	g3.turn(t)
	f4.take("tok-1")
	g3.turn(t)
	for _, x := range looks {
		x()
	}
	if got := steps(g3.seen()); got != "model.codex.refresh:asked model.codex.refresh:passed" {
		t.Fatalf("an ask whose row ended before the look: %q", got)
	}

	// The ask cannot be written: told all the same, saying so; with a
	// bound of five minutes the look is at five.
	g4, due4 := rig(filepath.Join(t.TempDir(), "gone"))
	g4.r.Every = 5 * time.Minute
	g4.turn(t)
	ts = due4()
	if len(ts) != 1 || ts[0].d != 5*time.Minute {
		t.Fatalf("the look under a bound of five minutes: %+v", ts)
	}
	ts[0].f()
	s = g4.seen()
	if steps(s) != "model.codex.refresh:asked model.codex.unanswered:unanswered" || !strings.HasPrefix(s[1].rec.Unasked, "the ask could not be written") {
		t.Fatalf("an ask not written: %q %+v", steps(s), s)
	}
}
