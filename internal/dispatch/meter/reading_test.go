package meter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// TestR10EveryAccountIsReadByName: the job that reads the accounts'
// standing asks for each account by name, in a header, and the meter sends
// its request out on that account: for that agent alone, as the meter
// knows the pod to be, and never for another, whose request goes as it
// would have. The header is sent on to nobody. Such a request binds no
// session and is placed nowhere, in shadow and live; its answer says how
// the account stands, under that account's name, a resting account's too:
// allowed, the rest ends; refused, the rest stands and the account has
// been asked, so that no session's first message is sent to it to find
// out.
func TestR10EveryAccountIsReadByName(t *testing.T) {
	for _, live := range []bool{false, true} {
		accounts := twoHeld(t, "b")
		var mu sync.Mutex
		var told []Would
		bindings := &Bindings{Names: accounts.Names, Order: []string{"a"}, Live: live, TryAfter: time.Millisecond,
			Told: func(w Would) { mu.Lock(); told = append(told, w); mu.Unlock() }}
		kinds := func() string {
			mu.Lock()
			defer mu.Unlock()
			var out []string
			for _, w := range told {
				out = append(out, strings.TrimSpace(w.Kind+" "+w.Session+" "+w.From+">"+w.To))
			}
			told = nil
			return strings.Join(out, "; ")
		}
		type sent struct{ cred, session, named string }
		var wentOut []sent
		refuse := map[string]bool{}
		reset, week := itoa(time.Now().Add(3*time.Hour).Unix()), itoa(time.Now().Add(48*time.Hour).Unix())
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
			mu.Lock()
			wentOut = append(wentOut, sent{cred, r.Header.Get("X-Claude-Code-Session-Id"), r.Header.Get("X-Egress-Account")})
			refused := refuse[cred]
			mu.Unlock()
			h := w.Header()
			h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.3")
			h.Set("Anthropic-Ratelimit-Unified-7d-Reset", week)
			h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			if refused {
				h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
				h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
				h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
				h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)
				return
			}
			h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.2")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
			h.Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"m","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
		}))
		up, _ := url.Parse(srv.URL)
		observer := &Observer{Every: time.Hour}
		p := &Proxy{Upstream: up, Transport: srv.Client().Transport, Accounts: accounts, Bindings: bindings, CallerHeader: "X-Egress-Caller",
			Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour}, Observer: observer, ReadingAgent: "usage"}
		// The table of pods as the meter has it, and as the cluster says
		// now: 10.0.0.8 was a reading pod's address, and is another pod's
		// since; of 10.0.0.9 the cluster cannot be asked.
		p.Identify = func(_ context.Context, ip string) (message.Caller, bool) {
			agent := map[string]string{"10.0.0.1": "desk", "10.0.0.7": "usage", "10.0.0.8": "usage", "10.0.0.9": "usage"}[ip]
			return message.Caller{Agent: agent, Pod: agent + "-0", PodUID: agent + ip}, agent != ""
		}
		p.Sure = func(_ context.Context, ip string) (message.Caller, bool) {
			agent := map[string]string{"10.0.0.1": "desk", "10.0.0.7": "usage", "10.0.0.8": "desk"}[ip]
			return message.Caller{Agent: agent, Pod: agent + "-0", PodUID: agent + ip}, agent != ""
		}
		front := httptest.NewServer(p)
		ask := func(from, session, account string) (int, string) {
			req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(`{"model":"claude-haiku-5-5","max_tokens":32000,"messages":[{"role":"user","content":"Reply with the single word ok."}]}`))
			req.Header.Set("X-Egress-Caller", from)
			req.Header.Set("X-Claude-Code-Session-Id", session)
			req.Header.Set("Anthropic-Beta", "oauth-2025-04-20,extended-cache-ttl-2025-04-11")
			if account != "" {
				req.Header.Set("X-Egress-Account", account)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return resp.StatusCode, string(body)
		}
		last := func() sent {
			mu.Lock()
			defer mu.Unlock()
			return wentOut[len(wentOut)-1]
		}
		readings := func() string {
			var out []string
			for _, rd := range observer.Take() {
				out = append(out, rd.Account+"/"+rd.Agent)
			}
			return strings.Join(out, " ")
		}

		// The reading agent, naming each account: each goes out there,
		// and nothing is bound or placed.
		for _, account := range []string{"a", "b"} {
			if code, _ := ask("10.0.0.7", "read-"+account, account); code != 200 || last().cred != account || last().named != "" {
				t.Fatalf("live=%v: a reading of %s: %d, went out %+v", live, account, code, last())
			}
			if _, bound := bindings.Bound("read-" + account); bound {
				t.Errorf("live=%v: a reading bound its session", live)
			}
		}
		if got := kinds(); got != "" {
			t.Errorf("live=%v: readings were told of: %s", live, got)
		}
		if got := readings(); got != "a/usage b/usage" {
			t.Errorf("live=%v: the readings recorded: %q", live, got)
		}
		if rows := bindings.TakeTally(); len(rows) != 0 {
			t.Errorf("live=%v: readings are in the tally of what went where: %+v", live, rows)
		}
		// Without a name its request goes as any session's.
		ask("10.0.0.7", "plain", "")
		if want := map[bool]string{false: "b", true: "a"}[live]; last().cred != want {
			t.Errorf("live=%v: the reading agent's request that names no account went out on %s", live, last().cred)
		}
		kinds()
		// Another agent's request that names an account goes as it would
		// have, and the name is sent on to nobody.
		ask("10.0.0.1", "s1", "b")
		if want := map[bool]string{false: "b", true: "a"}[live]; last().cred != want || last().named != "" {
			t.Errorf("live=%v: another agent named account b: went out %+v", live, last())
		}
		if !strings.Contains(kinds(), "placed s1 >a") {
			t.Errorf("live=%v: another agent's request was not placed as any is", live)
		}
		// A pod the table still takes for the reading agent's, which the
		// cluster says is another's now, or cannot say: its word on the
		// account is not followed, and the request goes as any other.
		for _, from := range []string{"10.0.0.8", "10.0.0.9"} {
			ask(from, "stale-"+from, "b")
			if want := map[bool]string{false: "b", true: "a"}[live]; last().cred != want || last().named != "" {
				t.Errorf("live=%v: a pod not surely the reading agent's (%s) named account b: went out %+v", live, from, last())
			}
		}
		kinds()
		// An account the meter has not: refused, and nothing goes out.
		mu.Lock()
		n := len(wentOut)
		mu.Unlock()
		if code, body := ask("10.0.0.7", "read-c", "c"); code != http.StatusBadRequest || !strings.Contains(body, "no account") || len(wentOut) != n {
			t.Errorf("live=%v: a reading of an account the meter has not: %d %s", live, code, body)
		}

		// An account that rests is read all the same. Refused: the rest
		// stands, told once; and it has been asked, so a new session's
		// first message is not sent to it to find out.
		mu.Lock()
		refuse["a"] = true
		mu.Unlock()
		observer.Take()
		if code, _ := ask("10.0.0.7", "read-a2", "a"); code != http.StatusTooManyRequests || last().cred != "a" {
			t.Fatalf("live=%v: a reading of a at its limit: %d on %s", live, code, last().cred)
		}
		if got := kinds(); !strings.HasPrefix(got, "rested  a>") {
			t.Errorf("live=%v: a reading refused for a limit: %s", live, got)
		}
		if got := readings(); got != "a/usage" {
			t.Errorf("live=%v: the refused reading recorded: %q", live, got)
		}
		time.Sleep(5 * time.Millisecond) // longer than TryAfter here
		if code, _ := ask("10.0.0.7", "read-a3", "a"); code != http.StatusTooManyRequests || last().cred != "a" {
			t.Fatalf("live=%v: a resting account read again: %d on %s", live, code, last().cred)
		}
		if got := kinds(); got != "" {
			t.Errorf("live=%v: refused again while it rests: %s", live, got)
		}
		bindings.TryAfter = time.Hour // the reading asked a moment ago
		bindings.mu.Lock()
		bindings.since["a"]["five_hour"] = time.Now().Add(-2 * time.Hour)
		bindings.mu.Unlock()
		if code, _ := ask("10.0.0.1", "new", ""); code != 200 || last().cred != "b" {
			t.Errorf("live=%v: a new session after a refused reading: %d on %s", live, code, last().cred)
		}
		if got := kinds(); got != "placed new >b" {
			t.Errorf("live=%v: a new session while a rests, the reading having asked: %s", live, got)
		}
		// Allowed again: the reading ends the rest.
		mu.Lock()
		refuse["a"] = false
		mu.Unlock()
		if code, _ := ask("10.0.0.7", "read-a4", "a"); code != 200 || last().cred != "a" {
			t.Fatalf("live=%v: a reading of a after its limit: %d on %s", live, code, last().cred)
		}
		if got := kinds(); got != "woke  a>" {
			t.Errorf("live=%v: a reading that shows the limit allowed again: %s", live, got)
		}
		front.Close()
		srv.Close()
	}

	// With no agent named to it, the meter follows nobody's word on the
	// account, and with one credential there is none to name.
	accounts := twoHeld(t, "b")
	var wentOut []string
	p, _ := meterOf(t, accounts, nil, answering(&wentOut))
	front := httptest.NewServer(p)
	defer front.Close()
	req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages", strings.NewReader(aMessage))
	req.Header.Set("X-Egress-Caller", "10.0.0.1")
	req.Header.Set("X-Egress-Account", "a")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(wentOut) != 1 || wentOut[0] != "b" {
		t.Errorf("no reading agent named: a request that names account a went out on %v", wentOut)
	}
}

// TestR10ATimeIsBroughtUpBeforeALapseIsJudged: a binding whose time in
// the kept table is older than a binding's life, of a session the records
// of use say asked a minute ago, is taken up on its own account: not
// dropped and then adopted on the account held.
func TestR10ATimeIsBroughtUpBeforeALapseIsJudged(t *testing.T) {
	const model = "claude-fable-5-2"
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	for _, live := range []bool{false, true} {
		b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Live: live, Wait: true}
		table := &BindingTable{At: old, Live: live, Bindings: []Bound{
			{Session: "at-work", Account: "a", Model: model, Placed: old, Last: old},
			{Session: "gone", Account: "a", Model: model, Placed: old, Last: old},
		}}
		since := []Would{{Kind: "placed", Session: "placed-since", To: "a", Model: model, At: old.Add(time.Minute)}}
		last := map[string]time.Time{"at-work": now.Add(-time.Minute), "placed-since": now.Add(-2 * time.Minute), "ahead": now.Add(time.Hour)}
		var atWork map[string]Adopted
		if live {
			atWork = map[string]Adopted{}
			for id, at := range last {
				atWork[id] = Adopted{Last: at, Account: "b", Model: model}
			}
		}
		b.Resume(table, since, last, atWork)
		for _, id := range []string{"at-work", "placed-since"} {
			if s, _ := b.Bound(id); s.Account != "a" || now.Sub(s.Last) > 3*time.Minute {
				t.Errorf("live=%v: %s, which asked minutes ago by the records, is bound to %q (last %s)", live, id, s.Account, s.Last.Format("15:04"))
			}
		}
		if _, bound := b.Bound("gone"); bound {
			t.Errorf("live=%v: a binding nobody asked on for two hours is taken up", live)
		}
		// One the table does not bind is adopted where it is, live only.
		if s, bound := b.Bound("ahead"); bound != live || (live && s.Account != "b") {
			t.Errorf("live=%v: a session at work that the table does not bind: bound=%v on %q", live, bound, s.Account)
		}
	}
}
