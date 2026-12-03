package meter

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the second review of the bindings found for before they decide
// (2026-12-03), each with the probe that showed it.

// TestR10AnAnswerUnderWayAtTheRefusalEndsNoRest: only an answer to a
// request sent after a rest began ends it. A long prompt's first byte
// takes seconds and a refusal none, so an answer let in before the limit
// arrives after the refusal, still showing the window allowed (the log's
// own, 2026-12-02: 97% and allowed, four seconds before the refusal). It
// is not the account's word on the limit: the rest stands, and is told
// once.
func TestR10AnAnswerUnderWayAtTheRefusalEndsNoRest(t *testing.T) {
	const model = "claude-fable-5-2"
	before := info(t, `{"status":"allowed_warning","unifiedWindows":{"five_hour":{"utilization":0.97,"resetsAt":1796256000,"status":"allowed_warning"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"}}}`)
	s := newShadow("a", "b")
	s.now = time.Date(2026, 12, 2, 20, 37, 47, 0, time.UTC)
	sent := s.Sent() // a request goes out, and takes its time
	s.now = s.now.Add(4 * time.Second)
	s.Answered(Answered{Session: "s1", Agent: "desk", Model: model, Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true, Sent: s.Sent()})
	s.now = s.now.Add(2 * time.Second)
	s.Answered(Answered{Session: "s2", Agent: "desk", Model: model, Actual: "a", Status: 200, Info: before, Said: true, Sent: sent})
	// And one that does not say when it was sent.
	s.Answered(Answered{Session: "s2", Agent: "desk", Model: model, Actual: "a", Status: 200, Info: before, Said: true})
	s.now = s.now.Add(6 * time.Second)
	s.Answered(Answered{Session: "s3", Agent: "desk", Model: "claude-haiku-5-5", Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true, Sent: s.Sent()})
	if got := s.kinds(); got != "rested  a>" {
		t.Errorf("a refusal, an answer that was under way, and the next refusal: %s", got)
	}
	// A request sent after the rest began, answered allowed: the account's word.
	sent = s.Sent()
	s.now = s.now.Add(3 * time.Second)
	s.Answered(Answered{Session: "s4", Agent: "desk", Model: model, Actual: "a", Status: 200, Info: before, Said: true, Sent: sent})
	if got := s.kinds(); got != "woke  a>" {
		t.Errorf("an answer to a request sent after the rest began: %s", got)
	}

	// Through the meter: an answer held back while another request is refused.
	accounts := twoHeld(t, "a")
	var mu sync.Mutex
	var told []string
	bindings := &Bindings{Names: accounts.Names, Told: func(w Would) { mu.Lock(); told = append(told, w.Kind); mu.Unlock() }}
	arrived, release := make(chan struct{}), make(chan struct{})
	reset, week := itoa(time.Now().Add(3*time.Hour).Unix()), itoa(time.Now().Add(48*time.Hour).Unix())
	_, ask := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.3")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", week)
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
		switch r.Header.Get("X-Claude-Code-Session-Id") {
		case "refused":
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
			h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)
			return
		case "long":
			close(arrived)
			<-release
		}
		h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.97")
		h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed_warning")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	kinds := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(told, " ")
		told = nil
		return out
	}
	done := make(chan int)
	go func() { done <- ask("long", aMessage) }()
	<-arrived
	if code := ask("refused", aMessage); code != http.StatusTooManyRequests {
		t.Fatalf("the refusal: %d", code)
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("the answer that was under way: %d", code)
	}
	if got := kinds(); got != "placed placed rested moved" {
		t.Errorf("through the meter, an answer under way at the refusal: %s", got)
	}
	if code := ask("after", aMessage); code != http.StatusOK {
		t.Fatalf("a request after: %d", code)
	}
	if got := kinds(); !strings.Contains(got, "woke") {
		t.Errorf("through the meter, an answer to a request sent after the refusal: %s", got)
	}
}

// TestR10AHoldToldJustBeforeTheMeterEnded: a meter keeps its last table
// as it ends, after a word on which account to hold that it has not heard
// (it asks the log every quarter minute). The table says when the last
// word it followed was said, and the meter that takes it up follows any
// later one: not the table's own time, which is after the word.
func TestR10AHoldToldJustBeforeTheMeterEnded(t *testing.T) {
	const model = "claude-fable-5-2"
	at := time.Now().Add(-10 * time.Minute)
	clock := func() time.Time { return at }
	first := at.Add(-time.Hour) // the word the meter that ends had followed
	old := &Bindings{Names: func() []string { return []string{"a", "b"} }, Order: []string{"a"}, Live: true, Now: clock}
	old.Gather("b", first)
	if to := old.Ask(Asked{Session: "s", Agent: "desk", Model: model, Message: true, Hour: true, Actual: "b"}); to != "a" {
		t.Fatalf("placed on %s", to)
	}
	said := at.Add(time.Minute) // hold b, told again
	at = said.Add(5 * time.Second)
	table, _ := old.Table() // as it ends, not having asked the log since
	if !table.Held.Equal(first) || !table.At.After(said) {
		t.Fatalf("the table kept: the last word followed %s, kept %s", table.Held, table.At)
	}

	accounts := twoHeld(t, "a")
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Live: true, Wait: true, Now: clock, Told: func(w Would) { told = append(told, w) }}
	accounts.Told = bindings.Gather
	at = at.Add(20 * time.Second)
	accounts.Seed(Logged{Held: "b", HeldAt: said})
	bindings.Restore(&table, nil)
	if b, _ := bindings.Bound("s"); b.Account != "b" || len(told) != 1 || told[0].Kind != "held" || told[0].Said == nil || !told[0].Said.Equal(said) {
		t.Errorf("told to hold b five seconds before the meter ended: the session is bound to %s (%+v)", b.Account, told)
	}
	// The table it keeps knows the word, and the next meter leaves it be.
	next, _ := bindings.Table()
	if !next.Held.Equal(said) {
		t.Errorf("the table kept after following the word says the last followed was said %s", next.Held)
	}
	told = nil
	again := &Bindings{Names: accounts.Names, Live: true, Wait: true, Now: clock, Told: func(w Would) { told = append(told, w) }}
	again.Gather("b", said)
	again.Restore(&next, nil)
	if len(told) != 0 {
		t.Errorf("a word the table had followed is followed again: %+v", told)
	}

	// A table that says no word was followed (one kept before tables said
	// it): the log's word is followed.
	told = nil
	bindings = &Bindings{Names: accounts.Names, Live: true, Wait: true, Now: clock, Told: func(w Would) { told = append(told, w) }}
	bindings.Gather("b", said)
	bindings.Restore(&BindingTable{At: said.Add(5 * time.Second), Live: true, Bindings: []Bound{{Session: "s", Account: "a", Model: model, Placed: first, Last: said}}}, nil)
	if b, _ := bindings.Bound("s"); b.Account != "b" {
		t.Errorf("a table with no word followed, kept after the word: the session is bound to %s", b.Account)
	}

	// The record of a hold says when the word was said, which is before it
	// was followed: a word said between the two is followed by the meter
	// that takes the record up.
	followed := said.Add(10 * time.Second)
	later := said.Add(5 * time.Second)
	record := Would{Kind: "held", To: "b", At: followed, Said: &said}
	told = nil
	bindings = &Bindings{Names: accounts.Names, Live: true, Wait: true, Now: clock, Told: func(w Would) { told = append(told, w) }}
	bindings.Gather("a", later)
	bindings.Restore(&table, []Would{record})
	if b, _ := bindings.Bound("s"); b.Account != "a" || len(told) != 1 {
		t.Errorf("a word said after the one a record followed, before the record: the session is bound to %s (%+v)", b.Account, told)
	}

	// Bindings that begin to decide: the sessions adopted are where the
	// word heard till then said. That word is not followed again; one said
	// just before, and heard after, is.
	bindings = &Bindings{Names: accounts.Names, Live: true, Wait: true, Now: clock, Told: func(w Would) { told = append(told, w) }}
	bindings.Gather("a", first)
	bindings.Adopt(map[string]Adopted{"s": {Last: at, Account: "a", Agent: "desk", Model: model}})
	told = nil
	bindings.Gather("a", first)
	if len(told) != 0 {
		t.Errorf("the word the adopted sessions were on is followed again: %+v", told)
	}
	bindings.Gather("b", at.Add(-time.Second))
	if b, _ := bindings.Bound("s"); b.Account != "b" || len(told) != 1 {
		t.Errorf("a word said a second before bindings began to decide, heard after: the session is bound to %s (%+v)", b.Account, told)
	}
}

// TestR10BindingsThatDecideAgainAdoptTheSessionsAtWork: a table of
// bindings that decided is taken up as it is, and the sessions at work
// that it does not bind are bound to the accounts they are on. After
// bindings were off for a while those are all of them: the table's own
// have lapsed, and nobody is placed anew.
func TestR10BindingsThatDecideAgainAdoptTheSessionsAtWork(t *testing.T) {
	const model = "claude-fable-5-2"
	now := time.Now()
	then := now.Add(-6 * time.Hour)
	var told []Would
	b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Order: []string{"a"}, Live: true, Wait: true,
		Told: func(w Would) { told = append(told, w) }}
	table := &BindingTable{At: then, Live: true, Held: then.Add(-time.Hour), Bindings: []Bound{
		{Session: "then", Account: "a", Model: model, Placed: then, Last: then},
		{Session: "bound", Account: "a", Model: model, Placed: now.Add(-10 * time.Minute), Last: now.Add(-10 * time.Minute)},
	}}
	b.Resume(table, nil, map[string]time.Time{"bound": now.Add(-time.Minute)}, map[string]Adopted{
		"bound":   {Last: now.Add(-time.Minute), Account: "b", Agent: "desk", Model: model},
		"at-work": {Last: now.Add(-time.Minute), Account: "b", Agent: "desk", Model: model},
		"held":    {Last: now.Add(-2 * time.Minute), Account: "a", Agent: "job", Model: model},
		"silent":  {Last: now.Add(-2 * time.Hour), Account: "b", Agent: "desk", Model: model},
	})
	for session, want := range map[string]string{"bound": "a", "at-work": "b", "held": "a", "silent": "", "then": ""} {
		if got, _ := b.Bound(session); got.Account != want {
			t.Errorf("%s is bound to %q, not %q", session, got.Account, want)
		}
	}
	if got, _ := b.Bound("bound"); now.Sub(got.Last) > 90*time.Second {
		t.Errorf("a session the table binds last asked at %s by the records, and is taken at %s", now.Add(-time.Minute), got.Last)
	}
	adopted := map[string]int64{}
	for _, w := range told {
		if w.Kind != "adopted" {
			t.Errorf("told: %+v", w)
		}
		adopted[w.To] = w.Requests
	}
	if adopted["a"] != 1 || adopted["b"] != 1 || len(told) != 2 {
		t.Errorf("adopted: %v", adopted)
	}
	// Its next message goes out where it is, and a session new now is placed.
	if to := b.Ask(Asked{Session: "at-work", Agent: "desk", Model: model, Message: true, Hour: true, Actual: "b"}); to != "b" {
		t.Errorf("a session at work on b goes out on %s", to)
	}
	if to := b.Ask(Asked{Session: "new", Agent: "desk", Model: model, Message: true, Hour: true, Actual: "b"}); to != "a" {
		t.Errorf("a new session is placed on %s", to)
	}
	// A word on which account to hold said since the table's last is
	// followed still: the adoption is not one.
	told = nil
	b.Gather("b", then.Add(time.Hour))
	if got, _ := b.Bound("bound"); got.Account != "b" || len(told) != 1 || told[0].Kind != "held" {
		t.Errorf("a hold said while the bindings were off: %q, %+v", got.Account, told)
	}
}

// TestR10WhereANewSessionGoesIsSaidByModel: what the meter tells the
// dispatcher for the queue and the admission rule. Nothing before the kept
// table is taken up, when everything still goes as held; then the account
// a new session is placed on, and beside it the models whose session goes
// elsewhere because an account's limit for that model alone rests or is
// spent.
func TestR10WhereANewSessionGoesIsSaidByModel(t *testing.T) {
	const model = "claude-fable-5-2"
	s := newShadow("a", "b")
	s.Order, s.Live, s.Wait = []string{"a"}, true, true
	if to, of := s.Placing(); to != "" || of != nil {
		t.Errorf("before the kept table is taken up: %q, %v", to, of)
	}
	s.Restore(nil, nil)
	if to, of := s.Placing(); to != "a" || len(of) != 0 {
		t.Errorf("placing: %q, %v", to, of)
	}
	// Account a refuses one model for its own limit.
	s.now = time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC)
	s.Answered(Answered{Session: "s1", Agent: "desk", Model: model, Actual: "a", Status: 429, Info: info(t, ownLimitRefused), Said: true, Sent: s.Sent()})
	if to, of := s.Placing(); to != "a" || len(of) != 1 || of[model] != "b" {
		t.Errorf("while a rests for %s alone: %q, %v", model, to, of)
	}
	// And is spent, by a reading, for another; b has room for it.
	s.read("b", standingOf(0.1, 0.2, s.now.Add(48*time.Hour), false, nil))
	s.Answered(Answered{Model: "big", Actual: "a", Status: 200, Info: standingOf(0.2, 0.5, s.now.Add(72*time.Hour), true, map[string]float64{"seven_day_big": 0.98}), Said: true, Sent: s.Sent()})
	if to, of := s.Placing(); to != "a" || of["big"] != "b" || of[model] != "b" {
		t.Errorf("a's own limit for big at 98%%: %q, %v", to, of)
	}
}
