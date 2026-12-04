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
// past one model's weekly allowance, answered on extra usage: with the
// resets of that day, or those given (the five-hour window's, the week's).
func overHeaders(resets ...string) http.Header {
	five, week := "1796342400", "1796407200"
	if len(resets) == 2 {
		five, week = resets[0], resets[1]
	}
	h := http.Header{}
	for k, v := range map[string]string{
		"Anthropic-Ratelimit-Unified-Status":               "rejected",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "seven_day_overage_included",
		"Anthropic-Ratelimit-Unified-Reset":                week,
		"Anthropic-Ratelimit-Unified-5h-Utilization":       "0.72",
		"Anthropic-Ratelimit-Unified-5h-Reset":             five,
		"Anthropic-Ratelimit-Unified-5h-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization":       "0.6",
		"Anthropic-Ratelimit-Unified-7d-Reset":             week,
		"Anthropic-Ratelimit-Unified-7d-Status":            "allowed",
		"Anthropic-Ratelimit-Unified-7d_oi-Utilization":    "1",
		"Anthropic-Ratelimit-Unified-7d_oi-Reset":          week,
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
			five, week := itoa(time.Now().Add(3*time.Hour).Unix()), itoa(time.Now().Add(48*time.Hour).Unix())
			if past {
				for k, v := range overHeaders(five, week) {
					h[k] = v
				}
			} else {
				h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
				h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
				h.Set("Anthropic-Ratelimit-Unified-5h-Reset", five)
				h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
				h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
				h.Set("Anthropic-Ratelimit-Unified-7d-Reset", week)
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

// TestR10AnAccountsLimitIsEveryModels: what a review of the compaction
// found. A limit that is the account's (its five-hour window, its week)
// is said by every model's answers: the answer to a title's or a
// helper's request on another model than the session's own moves the
// session as its main thread's would, and is withheld the same, so that
// a session about to leave is not told by a side request what the rule
// keeps from its main thread. A model's own limit, told by another
// session's model, moves nobody else. Through the meter: the caller of
// the side request is shown allowed, and the reading taken when an
// answer ends, of a request whose model was not read at its start, is
// what the API said and not what was passed on.
func TestR10AnAccountsLimitIsEveryModels(t *testing.T) {
	const fable, haiku = "claude-fable-5-2", "claude-haiku-5-5"
	s := newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	s.main("s", fable, "b")
	s.main("opus", "claude-opus-5-5", "b")
	s.kinds()
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	// A title on the small model, answered past the account's five-hour window.
	s.Answered(Answered{Session: "s", Agent: "desk", Model: haiku, Actual: "a", Status: 200, Info: info(t, fiveHourOverOpus), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "rested  a>; moved s a>b" {
		t.Errorf("a side request's answer past the account's limit: %s", got)
	}
	if !s.Withholds("s", "a") {
		t.Error("that answer is not withheld from the session that leaves on it")
	}
	// A model's own limit, told by a session of that model: a session of another model stays.
	s = newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 19, 30, 0, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	s.main("opus", "claude-opus-5-5", "b")
	s.kinds()
	s.now = time.Date(2026, 12, 3, 20, 1, 20, 0, time.UTC)
	s.Answered(Answered{Session: "opus", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, ownOver), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "rested  a>" {
		t.Errorf("a side request's answer past that model's own limit: %s", got)
	}
	if got, _ := s.Bound("opus"); got.Account != "a" || s.Withholds("opus", "a") {
		t.Errorf("a session of another model: %+v", got)
	}
	// Its helper's requests on that model go elsewhere from the next, as
	// before; its own go on where it is. The helper's answer past the
	// model's limit was passed on as it was: a harness reads its
	// standing from its main thread's answers.
	if to := s.Ask(Asked{Session: "opus", Agent: "desk", Model: fable, Message: true, Actual: "b"}); to != "b" {
		t.Errorf("its helper's next request on the model past its limit goes out on %s", to)
	}
	if to := s.main("opus", "claude-opus-5-5", "b"); to != "a" {
		t.Errorf("its own next request goes out on %s", to)
	}
	// The mirror: its own model past its own limit, a helper on another
	// model answered allowed in between: nothing follows from the helper's.
	s = newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 19, 30, 0, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	s.main("s", fable, "b")
	s.kinds()
	s.now = time.Date(2026, 12, 3, 20, 1, 20, 0, time.UTC)
	s.Answered(Answered{Session: "s", Agent: "desk", Model: haiku, Actual: "a", Status: 200, Info: info(t, roomBefore), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "" || s.Withholds("s", "a") {
		t.Errorf("a helper's answer that says allowed: %s", got)
	}
	s.Answered(Answered{Session: "s", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, ownOver), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "rested  a>; moved s a>b" || !s.Withholds("s", "a") {
		t.Errorf("its own model's answer past that model's limit: %s", got)
	}

	// Through the meter.
	accounts := twoHeld(t, "b")
	var mu sync.Mutex
	var told []string
	bindings := &Bindings{Names: accounts.Names, Order: []string{"a"}, Live: true,
		Told: func(w Would) { mu.Lock(); told = append(told, w.Kind+" "+w.Session+" "+w.From+">"+w.To); mu.Unlock() }}
	over := false
	reset := itoa(time.Now().Add(3 * time.Hour).Unix())
	p, _ := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		past := over && strings.HasSuffix(r.Header.Get("Authorization"), "cred-a")
		mu.Unlock()
		h := w.Header()
		if past {
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
			h.Set("Anthropic-Ratelimit-Unified-Reset", reset)
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
		} else {
			h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.3")
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		}
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", itoa(time.Now().Add(48*time.Hour).Unix()))
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	observer := &Observer{Every: time.Nanosecond}
	p.Observer = observer
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func(session, body string) string {
		t.Helper()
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
		return resp.Header.Get("Anthropic-Ratelimit-Unified-Status") + " " + resp.Header.Get("Anthropic-Ratelimit-Unified-5h-Utilization")
	}
	const side = `{"model":"claude-haiku-5-5","max_tokens":2000,"messages":[{"role":"user","content":"a title"}]}`
	ask("s", aMessage)
	ask("late", aMessage)
	mu.Lock()
	over = true
	mu.Unlock()
	if saw := ask("s", side); saw != "allowed 0.99" {
		t.Errorf("the caller of a side request answered past the account's limit was shown %q", saw)
	}
	if got, _ := bindings.Bound("s"); got.Account != "b" {
		t.Errorf("the session is bound to %s after it: %v", got.Account, told)
	}
	// A request that names its model beyond what the meter reads at its
	// start: its reading is taken when the answer ends, from what the API said.
	observer.Take()
	late := `{"messages":[{"role":"user","content":"` + strings.Repeat("x", 70<<10) + `"}],"max_tokens":32000,"model":"claude-fable-5-2"}`
	if saw := ask("late", late); saw != "allowed 0.99" {
		t.Errorf("the caller of the session that leaves was shown %q", saw)
	}
	for i := 0; i < 100 && len(observer.pending) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	rds := observer.Take()
	if len(rds) == 0 {
		t.Fatal("no reading was taken of the answer")
	}
	for _, rd := range rds {
		if rd.Account == "a" && (rd.Info.Status != "rejected" || rd.Info.Windows["five_hour"].Utilization != 1 || !rd.Over) {
			t.Errorf("the meter's reading of an answer it passed on withheld is not what the API said: %+v", rd)
		}
	}
}
