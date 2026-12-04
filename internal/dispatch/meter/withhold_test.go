package meter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// overHeaders are an answer's headers as the API sent them on 2026-12-03
// past one model's weekly allowance, answered on extra usage.
func overHeaders() http.Header {
	h := http.Header{}
	for k, v := range map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "rejected",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "seven_day_overage_included",
		"Anthropic-Ratelimit-Unified-Reset":                "1796407200",
		"Anthropic-Ratelimit-Unified-5h-Utilization":       "0.72",
		"Anthropic-Ratelimit-Unified-5h-Reset":             "1796342400",
		"Anthropic-Ratelimit-Unified-5h-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization":       "0.6",
		"Anthropic-Ratelimit-Unified-7d-Reset":             "1796407200",
		"Anthropic-Ratelimit-Unified-7d-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d_oi-Utilization":    "1",
		"Anthropic-Ratelimit-Unified-7d_oi-Reset":          "1796407200",
		"Anthropic-Ratelimit-Unified-7d_oi-Status":         "rejected",
		"Anthropic-Ratelimit-Unified-Overage-Status":       "allowed",
		"Anthropic-Ratelimit-Unified-Overage-Reset":        "1798761600",
		"Request-Id":   "req_1",
		"Content-Type": "application/json",
	} {
		h.Set(k, v)
	}
	return h
}

// TestR10WhatIsWithheldOfAnAnswersStanding: exactly these headers change
// when a rejected standing is withheld, and no other: the answer's own
// status and each rejected window's status say allowed, and the limit the
// answer names and its reset are those of the fullest window that was not
// rejected. Utilizations, the overage headers and everything else are as
// the API sent them. What the harness would read of it is no refusal and
// no limit passed.
func TestR10WhatIsWithheldOfAnAnswersStanding(t *testing.T) {
	was, h := overHeaders(), overHeaders()
	if !saysRejected(h) {
		t.Fatal("the answer does not say rejected")
	}
	withhold(h)
	changed := map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "allowed",
		"Anthropic-Ratelimit-Unified-7d_oi-Status":         "allowed",
		"Anthropic-Ratelimit-Unified-7d_oi-Utilization":    "0.99",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour",
		"Anthropic-Ratelimit-Unified-Reset":                "1796342400",
	}
	for k := range was {
		want, is := changed[k]
		if !is {
			want = was.Get(k)
		}
		if got := h.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	if len(h) != len(was) {
		t.Errorf("headers added or taken off: %v", h)
	}
	li, ok := ReadHeaders(h)
	if got, _ := Classify(200, li, ok, time.Unix(1796300000, 0)); len(got) != 0 || li.Status != "allowed" || li.RateLimitType != "five_hour" || li.OverageStatus != "allowed" {
		t.Errorf("what is read of it after: %+v, %+v", li, got)
	}
	if saysRejected(h) {
		t.Error("it still says rejected")
	}
	// Every window rejected: no limit is named.
	h = http.Header{}
	h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
	h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
	h.Set("Anthropic-Ratelimit-Unified-Reset", "1796342400")
	h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
	h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
	withhold(h)
	if h.Get("Anthropic-Ratelimit-Unified-Status") != "allowed" || h.Get("Anthropic-Ratelimit-Unified-5h-Status") != "allowed" ||
		h.Get("Anthropic-Ratelimit-Unified-Representative-Claim") != "" || h.Get("Anthropic-Ratelimit-Unified-Reset") != "" || h.Get("Anthropic-Ratelimit-Unified-5h-Utilization") != "0.99" {
		t.Errorf("every window rejected: %v", h)
	}
}

// TestR10TheStandingIsWithheldThroughTheMeter: through the meter. The
// caller of a session kept on its account to be compacted is shown
// allowed on the answer that begins the stay and on those after; the
// caller of one that moves at once, on the answer that set off the move.
// The meter's reading, the bindings and the record have what the API
// said. In shadow every answer is as the API sent it.
func TestR10TheStandingIsWithheldThroughTheMeter(t *testing.T) {
	for _, c := range []struct {
		name          string
		live, compact bool
		withheld      bool
	}{{"compact, live", true, true, true}, {"compact, shadow", false, true, false}, {"avoid, live", true, false, true}, {"avoid, shadow", false, false, false}} {
		accounts := twoHeld(t, "b")
		var mu sync.Mutex
		var told []Would
		bindings := &Bindings{Names: accounts.Names, Order: []string{"a"}, Live: c.live, Compact: c.compact,
			CanCompact: func(session, _ string) bool { return session != "job" },
			Told:       func(w Would) { mu.Lock(); told = append(told, w); mu.Unlock() }}
		over := false
		// Where requests go: live as bound (a), in shadow as held (b).
		on := map[bool]string{true: "a", false: "b"}[c.live]
		p, _ := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
			mu.Lock()
			past := over && cred == on
			mu.Unlock()
			h := w.Header()
			if past {
				for k, v := range overHeaders() {
					h[k] = v
				}
			} else {
				h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
				h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
				h.Set("Anthropic-Ratelimit-Unified-5h-Reset", "1796342400")
				h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
				h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
				h.Set("Anthropic-Ratelimit-Unified-7d-Reset", "1796407200")
				h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
			}
			h.Set("Content-Type", "application/json")
			size := "220000"
			if r.Header.Get("X-Claude-Code-Session-Id") == "small" {
				size = "20000"
			}
			io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":300,"cache_read_input_tokens":`+size+`,"output_tokens":1300}}`)
		})
		observer := &Observer{Every: time.Nanosecond}
		p.Observer = observer
		front := httptest.NewServer(p)
		ask := func(session string) (int, http.Header) {
			t.Helper()
			req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(aMessage))
			req.Header.Set("X-Egress-Caller", "10.0.0.1")
			req.Header.Set("X-Claude-Code-Session-Id", session)
			req.Header.Set("Anthropic-Beta", "oauth-2025-04-20,extended-cache-ttl-2025-04-11")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return resp.StatusCode, resp.Header
		}
		for _, s := range []string{"large", "small", "job"} {
			ask(s)
		}
		observer.Take()
		mu.Lock()
		over = true
		mu.Unlock()
		// The answer that begins the stay, and one after.
		for i := 0; i < 2; i++ {
			code, h := ask("large")
			status, claim := h.Get("Anthropic-Ratelimit-Unified-Status"), h.Get("Anthropic-Ratelimit-Unified-Representative-Claim")
			// Kept to compact, both answers come from the account past its
			// limit; moved at once (avoid), the first does, and the second
			// is the other account's own.
			if c.withheld && (c.compact || i == 0) && (code != 200 || status != "allowed" || claim != "five_hour" || h.Get("Anthropic-Ratelimit-Unified-7d_oi-Status") != "allowed" || h.Get("Anthropic-Ratelimit-Unified-7d_oi-Utilization") != "0.99") {
				t.Errorf("%s: answer %d to the session that leaves shows status %q, claim %q", c.name, i+1, status, claim)
			}
			// Not kept: the answer past the limit is as the API sent it
			// (live, the session has moved by its second, which another
			// account answers).
			if !c.withheld && (i == 0 || !c.live) && (status != "rejected" || claim != "seven_day_overage_included") {
				t.Errorf("%s: answer %d is not as the API sent it: status %q, claim %q", c.name, i+1, status, claim)
			}
		}
		// What the meter read of them is what the API said.
		rds := observer.Take()
		if len(rds) == 0 || !rds[0].Over || rds[0].Info.Status != "rejected" || rds[0].Info.RateLimitType != "seven_day_overage_included" {
			t.Errorf("%s: the meter's reading of an answer it passed on: %+v", c.name, rds)
		}
		if c.withheld && c.compact {
			if got, _ := bindings.Bound("large"); got.Leaving == nil || got.Leaving.Withheld != 2 {
				t.Errorf("%s: the answers passed on so are not counted: %+v", c.name, got.Leaving)
			}
		}
		front.Close()
	}
}

// TestR10TheStandingIsWithheldFromASessionThatLeaves: a session the
// bindings move off an account past its limit is not told that account's
// trouble: the answer that set off the move is one to withhold, and any
// still on its way from the account it left. An answer of the account it
// moved to is not, nor one to a session that stays where it is, having
// nowhere to go: it is on usage credits, and its harness says so. In
// shadow nothing is withheld.
func TestR10TheStandingIsWithheldFromASessionThatLeaves(t *testing.T) {
	const fable = "claude-fable-5-2"
	for _, live := range []bool{true, false} {
		s := newShadow("a", "b")
		s.Order, s.Live = []string{"a"}, live
		s.now = time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
		s.read("b", info(t, otherRoom))
		s.read("a", info(t, roomBefore))
		s.main("moves", fable, "b")
		s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
		s.Answered(Answered{Session: "moves", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
		if got, _ := s.Bound("moves"); got.Account != "b" {
			t.Fatalf("not moved: %+v", got)
		}
		if got := s.Withholds("moves", "a"); got != live {
			t.Errorf("live=%v: the answer that set off the move is withheld: %v", live, got)
		}
		if s.Withholds("moves", "b") || s.Withholds("nobody", "a") || s.Withholds("", "a") {
			t.Errorf("live=%v: withheld from an answer of the account it moved to, or of nobody", live)
		}
		// Brought back to a by a hold, it is there to stay: the true standing.
		s.Gather("a", s.now)
		if s.Withholds("moves", "a") {
			t.Errorf("live=%v: withheld from a session held to that account", live)
		}
	}
	// Nowhere to go: it stays, and is shown what the API says.
	s := newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	s.read("a", info(t, roomBefore))
	s.main("stays", fable, "b")
	s.Answered(Answered{Session: "x", Model: fable, Actual: "b", Status: 429, Said: true, Sent: s.now,
		Info: info(t, `{"status":"rejected","resetsAt":1796342400,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796342400,"status":"rejected"},"seven_day":{"utilization":0.3,"resetsAt":1796580000,"status":"allowed"}}}`)})
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.Answered(Answered{Session: "stays", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	if s.Withholds("stays", "a") {
		t.Error("a session that stays on extra usage is not shown the true standing")
	}
}
