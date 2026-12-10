package meter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// compacting is bindings that decide, with extra usage put to the use of
// compacting: account a first, b with room, sessions of desk can be asked.
func compacting(t *testing.T) *shadow {
	t.Helper()
	s := newShadow("a", "b")
	s.Order, s.Live, s.Compact = []string{"a"}, true, true
	s.CanCompact = func(_, agent string) bool { return agent == "desk" }
	s.now = time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	return s
}

// asks is a session's main thread asking, and its answer with a prompt of
// so many tokens.
func (s *shadow) asks(session, agent, model string, prompt int64) string {
	to := s.Ask(Asked{Session: session, Agent: agent, Model: model, Message: true, Hour: true, Actual: "b"})
	s.Counted(session, model, to, to, map[string]int64{"input_tokens": 300, "cache_read_input_tokens": prompt - 2300, "cache_creation_input_tokens": 2000, "output_tokens": 1300})
	return to
}

// over is account a's answer past its five-hour window, to a session.
func (s *shadow) over(t *testing.T, session, agent, model string) {
	s.Answered(Answered{Session: session, Agent: agent, Model: model, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
}

// TestR10ALargeSessionStaysToBeCompacted: with extra usage put to
// compacting, a session whose prompt is large, on an account past a limit
// and answered all the same, is not moved at once. It stays, its harness
// is to be asked to compact (told as leaving), and it moves when that is
// done, so that the other account writes a small prompt. A small session,
// and one of an agent that cannot be asked, move at once; a new session is
// placed elsewhere. It is asked once for a rest.
func TestR10ALargeSessionStaysToBeCompacted(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	for _, c := range []struct {
		id, agent string
		prompt    int64
	}{{"large", "desk", 221000}, {"small", "desk", 60000}, {"job", "dreamer", 221000}} {
		if to := s.asks(c.id, c.agent, fable, c.prompt); to != "a" {
			t.Fatalf("%s placed on %s", c.id, to)
		}
	}
	s.kinds()
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	if len(s.told) != 2 || s.told[0].Kind != "rested" || s.told[1].Kind != "leaving" || s.told[1].Session != "large" || s.told[1].CacheTokens != 221000 ||
		!strings.Contains(s.told[1].Why, "the session's prompt is 221k tokens, so it stays to be compacted") {
		t.Fatalf("a large session's answer past the limit: %+v", s.told)
	}
	s.kinds()
	// Its turn goes on, on that account; the others move as they ask.
	if to := s.asks("large", "desk", fable, 222000); to != "a" {
		t.Errorf("while it is to be compacted its request goes out on %s", to)
	}
	if to := s.asks("small", "desk", fable, 61000); to != "b" {
		t.Errorf("a small session goes out on %s", to)
	}
	if to := s.asks("job", "dreamer", fable, 222000); to != "b" {
		t.Errorf("a session that cannot be asked goes out on %s", to)
	}
	if to := s.asks("new", "desk", fable, 20000); to != "b" {
		t.Errorf("a new session is placed on %s", to)
	}
	if got := s.kinds(); got != "moved small a>b; moved job a>b; placed new >b" {
		t.Errorf("told: %s", got)
	}
	// Its harness has compacted: it moves, and says so.
	s.now = s.now.Add(40 * time.Second)
	s.Compacted("large", "done")
	if len(s.told) != 1 || s.told[0].Kind != "moved" || s.told[0].To != "b" || s.told[0].Requests != 1 ||
		!strings.Contains(s.told[0].Compacted, "compacted first: its prompt was 221k tokens") || !strings.Contains(s.told[0].Why, "compacted first") {
		t.Fatalf("compacted: %+v", s.told)
	}
	s.kinds()
	if to := s.asks("large", "desk", fable, 25000); to != "b" {
		t.Errorf("after compacting it goes out on %s", to)
	}
	// Once for a rest: back on a (by a hold), large again, it moves at once.
	s.Gather("a", s.now)
	s.kinds()
	s.asks("large", "desk", fable, 230000)
	s.over(t, "large", "desk", fable)
	if got := s.kinds(); !strings.Contains(got, "moved large a>b") || strings.Contains(got, "leaving") {
		t.Errorf("past the same limit again, asked already: %s", got)
	}
	// Told again of a session that is not leaving: nothing.
	s.Compacted("large", "done")
	s.Compacted("nobody", "done")
	if got := s.kinds(); got != "" {
		t.Errorf("told: %s", got)
	}
}

// TestR10TheBoundsOfStayingToBeCompacted: what is sent on past the limit
// is paid for apart from the plan, so the stay is bounded. The session
// leaves as it is when its turn goes on for more than so many requests,
// when so long has passed, when it cannot be asked, when a person at its
// window was told and went on, and when the API refuses the account. With
// nowhere to go it stays, compacted or not, and is not asked again.
func TestR10TheBoundsOfStayingToBeCompacted(t *testing.T) {
	const fable = "claude-fable-5-2"
	begin := func() *shadow {
		s := compacting(t)
		s.asks("large", "desk", fable, 221000)
		s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
		s.over(t, "large", "desk", fable)
		if got := s.kinds(); !strings.HasSuffix(got, "leaving large a>") {
			t.Fatalf("not leaving: %s", got)
		}
		return s
	}
	moved := func(s *shadow, why string) {
		t.Helper()
		if len(s.told) != 1 || s.told[0].Kind != "moved" || s.told[0].To != "b" || !strings.Contains(s.told[0].Compacted, why) {
			t.Errorf("want moved, %q: %+v", why, s.told)
		}
		s.kinds()
	}
	// Twelve requests more, and the thirteenth goes out elsewhere.
	s := begin()
	for i := 0; i < 12; i++ {
		s.now = s.now.Add(6 * time.Second)
		if to := s.asks("large", "desk", fable, 222000); to != "a" {
			t.Fatalf("request %d past the limit went out on %s: %s", i+1, to, s.kinds())
		}
	}
	if to := s.asks("large", "desk", fable, 222000); to != "b" {
		t.Errorf("the thirteenth went out on %s", to)
	}
	moved(s, "not compacted: its turn went on for 12 requests past the limit without ending")
	// Ten minutes.
	s = begin()
	s.now = s.now.Add(11 * time.Minute)
	if to := s.asks("large", "desk", fable, 222000); to != "b" {
		t.Errorf("eleven minutes on it went out on %s", to)
	}
	moved(s, "not compacted: 11m0s past the limit")
	// It cannot be asked: at once.
	s = begin()
	s.Compacted("large", "cannot")
	moved(s, "not compacted")
	// A person at its window, told: its next request as it is; compacted before that, compacted.
	s = begin()
	s.Compacted("large", "told")
	if got := s.kinds(); got != "" {
		t.Errorf("told of a person at the window: %s", got)
	}
	if to := s.asks("large", "desk", fable, 222000); to != "a" {
		t.Errorf("the request that was on its way went out on %s", to)
	}
	if to := s.asks("large", "desk", fable, 222000); to != "b" {
		t.Errorf("the person went on, and the next request went out on %s", to)
	}
	moved(s, "not compacted: a person is at its window and went on")
	s = begin()
	s.Compacted("large", "told")
	s.Compacted("large", "done")
	moved(s, "compacted first")
	// The API refuses the account (its extra usage is spent).
	s = begin()
	s.asks("large", "desk", fable, 222000)
	s.now = s.now.Add(time.Minute)
	s.Answered(Answered{Session: "large", Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	moved(s, "not compacted: the API refuses the account now, after 1 requests past the limit")

	// Nowhere to go: it stays, is asked all the same, and once.
	s = compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.Answered(Answered{Session: "x", Model: fable, Actual: "b", Status: 429, Said: true, Sent: s.now,
		Info: info(t, `{"status":"rejected","resetsAt":1796342400,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796342400,"status":"rejected"},"seven_day":{"utilization":0.3,"resetsAt":1796580000,"status":"allowed"}}}`)})
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	if got := s.kinds(); !strings.HasSuffix(got, "leaving large a>") {
		t.Fatalf("with nowhere to go it is not asked to compact: %s", got)
	}
	s.Compacted("large", "done")
	if len(s.told) != 1 || s.told[0].Kind != "stays" || !strings.Contains(s.told[0].Why, "compacted first") || !strings.Contains(s.told[0].Why, "it stays on account a") {
		t.Errorf("compacted, with nowhere to go: %+v", s.told)
	}
	s.kinds()
	if to := s.asks("large", "desk", fable, 230000); to != "a" {
		t.Errorf("it goes out on %s", to)
	}
	if got := s.kinds(); got != "" {
		t.Errorf("asked again for the same rest: %s", got)
	}
}

// TestR10TheHarnessSaysItCompacts: where the harness marks its requests
// (a header on the compaction's own request, another on the first of the
// main thread after it), the meter keeps the compaction's request on the
// old account, where the prompt is cached, even when a bound has just run
// out, and moves the session with the first request after: before any
// hook is heard. A session that is not leaving is not touched by either.
func TestR10TheHarnessSaysItCompacts(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.asks("other", "desk", fable, 30000)
	s.asks("again", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	s.kinds()
	for i := 0; i < 12; i++ { // the bound runs out as the turn ends
		s.asks("large", "desk", fable, 222000)
	}
	if to := s.Ask(Asked{Session: "large", Agent: "desk", Model: fable, Message: true, Actual: "b", Compacting: true}); to != "a" {
		t.Errorf("the compaction's own request, the bound having run out, goes out on %s", to)
	}
	if got := s.kinds(); got != "" {
		t.Errorf("told at the compaction's request: %s", got)
	}
	if to := s.Ask(Asked{Session: "large", Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b", Compacted: true}); to != "b" {
		t.Errorf("the first request after the compaction goes out on %s", to)
	}
	if len(s.told) != 1 || s.told[0].Kind != "moved" || !strings.Contains(s.told[0].Compacted, "compacted first") {
		t.Errorf("told: %+v", s.told)
	}
	s.kinds()
	// The hook's word, after: nothing more.
	s.Compacted("large", "done")
	// Where the harness does not mark the request after: the compaction's
	// own request answered is enough, and whatever it asks next goes out
	// elsewhere.
	if to := s.asks("again", "desk", fable, 221000); to != "a" { // bound there before the limit: it stays, at its next request
		t.Fatalf("a large session bound there goes out on %s: %s", to, s.kinds())
	}
	s.kinds()
	s.Ask(Asked{Session: "again", Agent: "desk", Model: fable, Message: true, Actual: "b", Compacting: true})
	s.Answered(Answered{Session: "again", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now, Compacting: true})
	if got := s.kinds(); got != "" {
		t.Errorf("told at the compaction's answer: %s", got)
	}
	if to := s.asks("again", "desk", fable, 20000); to != "b" {
		t.Errorf("after its compaction was answered its next request goes out on %s", to)
	}
	if got := s.kinds(); !strings.HasPrefix(got, "moved again a>b") {
		t.Errorf("told: %s", got)
	}
	// A session not held to compact that compacts by itself: as any request.
	if to := s.Ask(Asked{Session: "other", Agent: "desk", Model: fable, Message: true, Actual: "b", Compacting: true}); to != "b" {
		t.Errorf("a compaction of a session that is not leaving goes out on %s", to)
	}
	if got := s.kinds(); got != "moved other a>b" {
		t.Errorf("told: %s", got)
	}
}

// TestR10ACompactionIsAskedForWhileThePromptIsCached: past a limit the
// harness asks for the five-minute cache only, so a compaction asked for
// late would pay for the session's whole prompt as input. The stay says
// until when to ask: four minutes for a session answered past the limit;
// for one that was quiet when the limit came, what is left of the hour
// its last request before wrote its prompt for. One whose hour is nearly
// over is not held at all.
func TestR10ACompactionIsAskedForWhileThePromptIsCached(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.now = time.Date(2026, 12, 3, 18, 20, 0, 0, time.UTC)
	s.asks("active", "desk", fable, 221000)
	s.asks("quiet", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 17, 50, 0, 0, time.UTC)
	s.asks("long-quiet", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "active", "desk", fable)
	askBy := func(session string) time.Time {
		for _, w := range s.told {
			if w.Kind == "leaving" && w.Session == session && w.AskBy != nil {
				return *w.AskBy
			}
		}
		return time.Time{}
	}
	if got := askBy("active"); !got.Equal(s.now.Add(4 * time.Minute)) {
		t.Errorf("a session answered past the limit is to be asked by %s", got)
	}
	s.kinds()
	// The quiet one asks again five minutes on: its prompt was written for the hour at 18:20.
	s.now = s.now.Add(5 * time.Minute)
	if to := s.asks("quiet", "desk", fable, 221000); to != "a" {
		t.Errorf("a quiet session's next request goes out on %s", to)
	}
	if got := askBy("quiet"); !got.Equal(time.Date(2026, 12, 3, 19, 15, 0, 0, time.UTC)) {
		t.Errorf("a session quiet since 18:20 is to be asked by %s", got)
	}
	s.kinds()
	// The one quiet since 17:50: its hour is over; it moves as it is.
	if to := s.asks("long-quiet", "desk", fable, 221000); to != "b" {
		t.Errorf("a session whose cached prompt has gone goes out on %s", to)
	}
	if got := s.kinds(); got != "moved long-quiet a>b" {
		t.Errorf("told: %s", got)
	}
}

// TestR10AStayToBeCompactedSurvivesTheMeter: the stay, and that the
// session was asked for this rest, are in the table a meter keeps. The
// meter that follows goes on with the stay (its count of requests, its
// bounds, the compaction when it is told of it) and does not ask again:
// not for a session that is leaving, and not for one that has left.
func TestR10AStayToBeCompactedSurvivesTheMeter(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.asks("left", "desk", fable, 230000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	s.asks("left", "desk", fable, 231000) // leaving too, at its next request
	s.asks("large", "desk", fable, 222000)
	s.Compacted("left", "cannot") // it has left, as it was
	s.kinds()
	table, _ := s.Table()
	var kept *Bound
	for i := range table.Bindings {
		if table.Bindings[i].Session == "large" {
			kept = &table.Bindings[i]
		}
	}
	if kept == nil || kept.Leaving == nil || kept.Leaving.Requests != 1 || kept.Asked["a five_hour"] != 1796324400 {
		t.Fatalf("the table kept: %+v", kept)
	}
	var told []Would
	next := &Bindings{Names: s.Names, Order: []string{"a"}, Live: true, Compact: true, CanCompact: s.CanCompact, Now: s.Bindings.Now,
		Told: func(w Would) { told = append(told, w) }}
	next.Restore(&table, nil)
	ask := func(session string) string {
		return next.Ask(Asked{Session: session, Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b"})
	}
	if to := ask("large"); to != "a" || len(told) != 0 {
		t.Errorf("after the restart the leaving session goes out on %s, told %+v", to, told)
	}
	if got, _ := next.Bound("large"); got.Leaving == nil || got.Leaving.Requests != 2 {
		t.Errorf("its stay after the restart: %+v", got.Leaving)
	}
	next.Compacted("large", "done")
	if len(told) != 1 || told[0].Kind != "moved" || !strings.Contains(told[0].Compacted, "compacted first") {
		t.Errorf("compacted after the restart: %+v", told)
	}
	// The one that left is on b; brought back to a (a hold), it is not asked again for this rest.
	told = nil
	next.Gather("a", s.now)
	told = nil
	next.Counted("left", fable, "a", "a", map[string]int64{"cache_read_input_tokens": 240000})
	next.Answered(Answered{Session: "left", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	for _, w := range told {
		if w.Kind == "leaving" {
			t.Errorf("asked to compact again for the same rest, after a restart: %+v", w)
		}
	}
}

// TestR10ACompactedSessionIsSmall: after it has compacted and moved, a
// session's prompt is small, so a limit on its new account moves it at
// once: the size rule is what keeps a compaction from following a
// compaction.
func TestR10ACompactedSessionIsSmall(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	s.Compacted("large", "done")
	s.kinds()
	if to := s.asks("large", "desk", fable, 26000); to != "b" {
		t.Fatalf("after compacting it goes out on %s", to)
	}
	// Account b past a limit in its turn, a's rest over: it moves at once.
	s.now = time.Date(2026, 12, 3, 19, 30, 0, 0, time.UTC)
	s.read("a", info(t, fiveHourNew))
	s.Answered(Answered{Session: "large", Agent: "desk", Model: fable, Actual: "b", Status: 200, Said: true, Sent: s.now.Add(-time.Second),
		Info: info(t, `{"status":"rejected","resetsAt":1796580000,"rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":1,"resetsAt":1796580000,"status":"rejected"}}}`)})
	if got := s.kinds(); got != "rested  b>; moved large b>a" {
		t.Errorf("a compacted session past a limit on its new account: %s", got)
	}
}

// TestR10CompactedThenMovedThroughTheMeter: through the meter, with the
// bindings deciding. A large session's answer says its account is past
// its limit: it stays. The compaction's own request goes out on that
// account, the first request after it on the other, and every request
// goes out on exactly one account, once.
func TestR10CompactedThenMovedThroughTheMeter(t *testing.T) {
	accounts := twoHeld(t, "b")
	var mu sync.Mutex
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Order: []string{"a"}, Live: true, Compact: true,
		CanCompact: func(session, _ string) bool { return session == "large" },
		Told:       func(w Would) { mu.Lock(); told = append(told, w); mu.Unlock() }}
	var wentOut []string
	over := false
	reset, week := itoa(time.Now().Add(20*time.Minute).Unix()), itoa(time.Now().Add(48*time.Hour).Unix())
	p, _ := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
		mu.Lock()
		wentOut = append(wentOut, cred+":"+r.Header.Get("X-Request"))
		past := over && cred == "a"
		mu.Unlock()
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", week)
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
		if past {
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
		} else {
			h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		}
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":300,"cache_read_input_tokens":220000,"cache_creation_input_tokens":2000,"output_tokens":1300}}`)
	})
	front := httptest.NewServer(p)
	defer front.Close()
	n := 0
	ask := func(session string, headers ...string) string {
		t.Helper()
		n++
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(aMessage))
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		req.Header.Set("X-Claude-Code-Session-Id", session)
		req.Header.Set("Anthropic-Beta", "oauth-2025-04-20,extended-cache-ttl-2025-04-11")
		req.Header.Set("X-Request", itoa(int64(n)))
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: status %d", n, resp.StatusCode)
		}
		mu.Lock()
		defer mu.Unlock()
		var on []string
		for _, w := range wentOut {
			if strings.HasSuffix(w, ":"+itoa(int64(n))) {
				on = append(on, strings.TrimSuffix(w, ":"+itoa(int64(n))))
			}
		}
		return strings.Join(on, "+")
	}
	kinds := func() string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for _, w := range told {
			out = append(out, w.Kind)
		}
		told = nil
		return strings.Join(out, " ")
	}
	if on := ask("large"); on != "a" {
		t.Fatalf("placed, and went out on %s", on)
	}
	kinds()
	mu.Lock()
	over = true
	mu.Unlock()
	if on := ask("large"); on != "a" {
		t.Fatalf("the answer past the limit came from %s", on)
	}
	if got := kinds(); got != "rested leaving" {
		t.Fatalf("a large session's answer past the limit: %s", got)
	}
	if on := ask("large"); on != "a" { // its turn goes on
		t.Errorf("its turn went on, on %s", on)
	}
	if on := ask("large", "X-Claude-Code-Request-Class", "compaction", "X-Claude-Code-Compaction", "manual"); on != "a" {
		t.Errorf("the compaction's own request went out on %s", on)
	}
	if on := ask("large", "X-Claude-Code-Context-Compacted", "manual"); on != "b" {
		t.Errorf("the first request after the compaction went out on %s", on)
	}
	if got := kinds(); got != "moved" {
		t.Errorf("told: %s", got)
	}
	if on := ask("large"); on != "b" {
		t.Errorf("and the next on %s", on)
	}
}

// TestR10TheKeptTableIsItsOwn: the table given out to be kept is a copy:
// what the meter goes on writing of a session's stay (its count of
// requests, what it was asked for) is not written into a table that is
// being sent off meanwhile.
func TestR10TheKeptTableIsItsOwn(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	table, _ := s.Table()
	kept := table.Bindings[0]
	if kept.Leaving == nil || kept.Leaving.Requests != 0 || len(kept.Asked) != 1 {
		t.Fatalf("the table kept: %+v", kept)
	}
	s.asks("large", "desk", fable, 222000)
	s.asks("large", "desk", fable, 222000)
	s.Bindings.mu.Lock()
	s.Bindings.byID["large"].Asked["seven_day"] = 1
	s.Bindings.mu.Unlock()
	if kept.Leaving.Requests != 0 || len(kept.Asked) != 1 {
		t.Errorf("the table given out changed after it was given: %+v, asked %v", kept.Leaving, kept.Asked)
	}
}

// TestR10RequestsThatSayTheyAreTheCompactionAreBounded: a request that
// says it is the session's compaction is kept on the account it leaves
// whatever bound of requests has run out, also after a first was answered
// (the harness was seen to make two for one compaction). That is the
// caller's own word, and each such request is paid for: so many are kept
// there and no more, and none once the stay's time is over.
func TestR10RequestsThatSayTheyAreTheCompactionAreBounded(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	s.kinds()
	compaction := Asked{Session: "large", Agent: "desk", Model: fable, Message: true, Actual: "b", Compacting: true, Class: "compaction"}
	on := map[string]int{}
	for i := 0; i < 30; i++ {
		to := s.Ask(compaction)
		on[to]++
		if i == 0 { // the first is answered
			s.Answered(Answered{Session: "large", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now, Compacting: true})
		}
	}
	if on["a"] != mostCompactions || on["b"] != 30-mostCompactions {
		t.Errorf("thirty requests that say they are the compaction went out on %v", on)
	}
	if got := s.kinds(); !strings.HasPrefix(got, "moved large a>b") {
		t.Errorf("told: %s", got)
	}
	// One compaction answered, and half a minute on: a request that says
	// it is the compaction goes as any request.
	s = compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	if to := s.Ask(compaction); to != "a" {
		t.Fatalf("the compaction went out on %s", to)
	}
	s.Answered(Answered{Session: "large", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now, Compacting: true})
	if to := s.Ask(compaction); to != "a" { // what follows at once, as the harness was seen to send
		t.Errorf("a second at once after the first was answered went out on %s", to)
	}
	s.now = s.now.Add(31 * time.Second)
	if to := s.Ask(compaction); to != "b" {
		t.Errorf("half a minute after a compaction was answered, a request that says it is one went out on %s", to)
	}
	// Past the stay's time, none.
	s = compacting(t)
	s.asks("large", "desk", fable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", fable)
	s.now = s.now.Add(11 * time.Minute)
	if to := s.Ask(compaction); to != "b" {
		t.Errorf("eleven minutes into the stay a request that says it is the compaction went out on %s", to)
	}
}

// TestR10TheTableIsWrittenOutWhileStaysBegin: the table is given out and
// written out (as the meter's loop does, with no lock) while requests
// begin stays and go on, each writing its session's stay and what it was
// asked for. The copy given out is not written to: under the race
// detector this is quiet, and without it the program is not ended by a
// map read while it is written.
func TestR10TheTableIsWrittenOutWhileStaysBegin(t *testing.T) {
	const fable = "claude-fable-5-2"
	now := time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
	var clock sync.Mutex
	b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Order: []string{"a"}, Live: true, Compact: true,
		CanCompact: func(string, string) bool { return true },
		Now:        func() time.Time { clock.Lock(); defer clock.Unlock(); return now }}
	b.Answered(Answered{Model: "any", Actual: "a", Status: 200, Info: info(t, roomBefore), Said: true})
	b.Answered(Answered{Model: "any", Actual: "b", Status: 200, Info: info(t, otherRoom), Said: true})
	const sessions = 40
	for i := 0; i < sessions; i++ {
		id := "s" + itoa(int64(i))
		b.Ask(Asked{Session: id, Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b"})
		b.Counted(id, fable, "a", "a", map[string]int64{"cache_read_input_tokens": 221000})
	}
	clock.Lock()
	now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	clock.Unlock()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the loop that keeps the table
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			table, _ := b.Table()
			if _, err := json.Marshal(table); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for round := 0; round < 50; round++ { // requests: stays begin, go on, are asked for another limit
		for i := 0; i < sessions; i++ {
			id := "s" + itoa(int64(i))
			b.Answered(Answered{Session: id, Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: now})
			b.Ask(Asked{Session: id, Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b"})
			b.mu.Lock()
			if s := b.byID[id]; s != nil && s.Asked != nil {
				s.Asked["own/"+fable+itoa(int64(round))] = int64(round)
			}
			b.mu.Unlock()
		}
	}
	close(stop)
	wg.Wait()
}
