package meter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// What a review of the bindings found (2026-12-03), each with the probe
// that showed it.

func twoHeld(t *testing.T, held string) *Accounts {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	accounts.Seed(Logged{Held: held, HeldAt: time.Now().Add(-time.Hour)})
	return accounts
}

// meterOf is a meter in front of an API that answers as api does; ask
// sends it a message of a session.
func meterOf(t *testing.T, accounts *Accounts, bindings *Bindings, api http.HandlerFunc) (p *Proxy, ask func(session, body string) int) {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	up, _ := url.Parse(srv.URL)
	p = &Proxy{Upstream: up, Transport: srv.Client().Transport, Accounts: accounts, Bindings: bindings, CallerHeader: "X-Egress-Caller",
		Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour},
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "desk", Pod: "desk-0", PodUID: "u"}, true
		}}
	front := httptest.NewServer(p)
	t.Cleanup(func() { front.Close(); srv.Close() })
	ask = func(session, body string) int {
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
	return p, ask
}

const aMessage = `{"model":"claude-fable-5-2","max_tokens":32000,"messages":[{"role":"user","content":"go on"}]}`

func answering(wentOut *[]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		*wentOut = append(*wentOut, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-"))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	}
}

// TestR10ARestEndsWhenTheAccountShowsTheLimitAllowed: a rest lasts until
// the reset the refusal named unless the account itself says otherwise.
// The log's own case, 2026-12-01: account a refused one model for its own
// limit at 07:29:46, naming 12-04 18:00, and answered the same model
// allowed at 07:37:17, its week at nothing (its owner had reset the
// limits). The rest ends at that answer, and is said to have. So does a
// rest at a reading of the account, newer than the refusal, that shows
// the limit with room; not at an answer of another model, which says
// nothing of that model's own limit, and not at a reading older than the
// refusal.
func TestR10ARestEndsWhenTheAccountShowsTheLimitAllowed(t *testing.T) {
	const model = "claude-fable-5-2"
	allowed := info(t, `{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.01,"resetsAt":1796128200,"status":"allowed"},"seven_day":{"utilization":0,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0,"resetsAt":1796407200,"status":"allowed"}}}`)
	other := info(t, `{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.01,"resetsAt":1796128200,"status":"allowed"},"seven_day":{"utilization":0.57,"resetsAt":1796407200,"status":"allowed"}}}`)
	s := newShadow("a", "b")
	s.Order = []string{"a"}
	s.now = time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC)
	s.Answered(Answered{Session: "s1", Agent: "desk", Model: model, Actual: "a", Status: 429, Info: info(t, ownLimitRefused), Said: true})
	s.kinds()
	// An answer of another model says nothing of this one's own limit.
	s.now = time.Date(2026, 12, 1, 7, 33, 0, 0, time.UTC)
	s.Answered(Answered{Session: "s2", Agent: "desk", Model: "claude-haiku-5-5", Actual: "a", Status: 200, Info: other, Said: true, Sent: s.Sent()})
	if got := s.main("meanwhile", model, "a"); got != "b" {
		t.Errorf("while it rests: %s", got)
	}
	s.kinds()
	s.now = time.Date(2026, 12, 1, 7, 37, 17, 0, time.UTC)
	s.Answered(Answered{Session: "s1", Agent: "desk", Model: model, Actual: "a", Status: 200, Info: allowed, Said: true, Sent: s.Sent()})
	if len(s.told) != 1 || s.told[0].Kind != "woke" || s.told[0].From != "a" || s.told[0].Limit != "own/"+model || s.told[0].Until != 1796407200 {
		t.Fatalf("at the answer that shows the limit allowed: %+v", s.told)
	}
	s.kinds()
	s.now = s.now.Add(24 * time.Hour)
	if got := s.main("new", model, "a"); got != "a" {
		table, _ := s.Table()
		t.Errorf("a day after account a answered %s allowed again, a new session of it is placed on %s: a still rests until %s", model, got,
			time.Unix(table.Rests["a"]["own/"+model], 0).UTC().Format("01-02 15:04 UTC"))
	}

	// The five-hour window, by a reading of the log's: one older than the
	// refusal changes nothing, one newer that shows room ends the rest.
	s = newShadow("a", "b")
	s.now = time.Date(2026, 12, 2, 20, 37, 51, 0, time.UTC)
	s.Answered(Answered{Session: "s1", Model: model, Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true})
	s.kinds()
	reading := func(at time.Time, five float64) Logged {
		return Logged{Accounts: map[string]LoggedAccount{"a": {Stood: Stood{FiveHour: Window{Utilization: five, ResetsAt: 1796256000}, SevenDay: Window{Utilization: 0.3, ResetsAt: 1796407200}, At: at}}}}
	}
	s.Bindings.stand["a"].At = time.Time{} // (as a meter that has only the log's word of a)
	s.Seed(reading(s.now.Add(-time.Minute), 0.2))
	s.Seed(reading(s.now.Add(time.Minute), 1))
	if got := s.kinds(); got != "" {
		t.Errorf("a reading older than the refusal, or one that shows it full, ended the rest: %s", got)
	}
	s.now = s.now.Add(10 * time.Minute)
	s.Seed(reading(s.now, 0.05))
	if got := s.kinds(); got != "woke  a>" {
		t.Errorf("a newer reading that shows room: %s", got)
	}
}

// TestR10ARestingAccountIsAskedOnceInAWhile: live, nothing goes out on an
// account that rests, so nothing would find out that it rests no more.
// The first message of a new session that can be sent again elsewhere is
// sent to an account that has rested an hour, once an hour; refused, the
// caller sees the other account's answer, the rest stands and is not told
// again; allowed, the rest is over and the session stays.
func TestR10ARestingAccountIsAskedOnceInAWhile(t *testing.T) {
	accounts := twoHeld(t, "b")
	now := time.Now()
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Live: true, Order: []string{"a"}, Now: func() time.Time { return now }, Told: func(w Would) { told = append(told, w) }}
	var wentOut []string
	refuse := true
	reset := now.Add(72 * time.Hour).Unix()
	_, ask := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
		wentOut = append(wentOut, cred)
		h := w.Header()
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", itoa(now.Add(time.Hour).Unix()))
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.1")
		h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", itoa(reset))
		if cred == "a" && refuse {
			h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "seven_day")
			h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "1")
			h.Set("Anthropic-Ratelimit-Unified-7d-Status", "rejected")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.2")
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	count := func(kind string) (n int) {
		for _, w := range told {
			if w.Kind == kind {
				n++
			}
		}
		return n
	}
	// Refused: a rests for its week, three days.
	if code := ask("s1", aMessage); code != 200 || strings.Join(wentOut, " ") != "a b" || count("rested") != 1 {
		t.Fatalf("the refusal: %d, went out on %v, %+v", code, wentOut, told)
	}
	// Within the hour nothing goes to a.
	wentOut = nil
	now = now.Add(30 * time.Minute)
	ask("s2", aMessage)
	if strings.Join(wentOut, " ") != "b" {
		t.Errorf("a new session half an hour into the rest went out on %v", wentOut)
	}
	// An hour in, a new session's message is sent to a once; refused, it
	// is answered by b, and the next new session is not tried.
	wentOut = nil
	now = now.Add(40 * time.Minute)
	if code := ask("s3", aMessage); code != 200 || strings.Join(wentOut, " ") != "a b" {
		t.Errorf("an hour into the rest: %d, went out on %v", code, wentOut)
	}
	ask("s4", aMessage)
	if strings.Join(wentOut, " ") != "a b b" || count("rested") != 1 || count("woke") != 0 {
		t.Errorf("after the try was refused: went out on %v, rested told %d times", wentOut, count("rested"))
	}
	if b, _ := bindings.Bound("s3"); b.Account != "b" {
		t.Errorf("the session whose message was the try: %+v", b)
	}
	// Another hour on, a answers again: the rest is over, and the session stays.
	wentOut, refuse = nil, false
	now = now.Add(61 * time.Minute)
	if code := ask("s5", aMessage); code != 200 || strings.Join(wentOut, " ") != "a" || count("woke") != 1 {
		t.Errorf("the try that was answered: %d, went out on %v, woke told %d times", code, wentOut, count("woke"))
	}
	ask("s6", aMessage)
	if strings.Join(wentOut, " ") != "a a" {
		t.Errorf("after the rest ended: %v", wentOut)
	}
}

// TestR10NothingIsDecidedBeforeWhatWasKeptIsTakenUp: a meter that waits
// for what the one before it kept sends every request out as held until
// it has it. Going live, a session at work that asks before then is not
// placed elsewhere and is adopted where it is; at a restart, a session the
// table binds goes out on the account held for that one request, not on
// an account the order would give a new session.
func TestR10NothingIsDecidedBeforeWhatWasKeptIsTakenUp(t *testing.T) {
	accounts := twoHeld(t, "b")
	var wentOut []string
	bindings := &Bindings{Names: accounts.Names, Live: true, Wait: true, Order: []string{"a"}}
	_, ask := meterOf(t, accounts, bindings, answering(&wentOut))
	ask("at-work", aMessage)
	bindings.Adopt(map[string]Adopted{"at-work": {Last: time.Now().Add(-time.Minute), Account: "b"}})
	ask("at-work", aMessage)
	ask("new", aMessage)
	if b, _ := bindings.Bound("at-work"); strings.Join(wentOut, " ") != "b b a" || b.Account != "b" {
		t.Errorf("a session at work on b when bindings began to decide, and a new one after, went out on %v; it is bound to %q", wentOut, b.Account)
	}

	accounts = twoHeld(t, "a")
	wentOut = nil
	bindings = &Bindings{Names: accounts.Names, Live: true, Wait: true, Order: []string{"a"}}
	_, ask = meterOf(t, accounts, bindings, answering(&wentOut))
	kept := &BindingTable{At: time.Now().Add(-time.Minute), Live: true, Bindings: []Bound{{Session: "s", Account: "b", Model: "claude-fable-5-2", Placed: time.Now().Add(-10 * time.Minute), Last: time.Now().Add(-time.Minute)}}}
	ask("s", aMessage) // before the table: as held, and nothing bound
	if _, ok := bindings.Bound("s"); ok {
		t.Error("a session was bound before the table was taken up")
	}
	bindings.Restore(kept, nil)
	ask("s", aMessage)
	if strings.Join(wentOut, " ") != "a b" {
		t.Errorf("across the meter's restart the session went out on %v", wentOut)
	}
}

// TestR10TheTableIsKeptWhileSessionsGoOnAsking: the table is kept again
// when something was done to a binding, and also, a quarter of a
// binding's life after it was last kept, when sessions only went on
// asking: a meter that is killed takes up times fresh enough that the
// bindings of sessions at work are not dropped. The meter's own records
// of use bring them up to the minute.
func TestR10TheTableIsKeptWhileSessionsGoOnAsking(t *testing.T) {
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Now: func() time.Time { return now }}
	q := Asked{Session: "s", Agent: "desk", Model: "claude-fable-5-2", Message: true, Hour: true, Actual: "a"}
	b.Ask(q)
	latest, changed := b.Table()
	if !changed {
		t.Fatal("the first table was not to be kept")
	}
	rekept := 0
	for i := 0; i < 13; i++ { // it asks every five minutes for 65 minutes more
		now = now.Add(5 * time.Minute)
		b.Ask(q)
		if t, changed := b.Table(); changed {
			rekept, latest = rekept+1, t
		}
	}
	if rekept < 3 || rekept > 5 {
		t.Errorf("kept again %d times in 65 minutes of asking", rekept)
	}
	// A meter that takes it up keeps it once, as its own (what the log
	// holds is the table of the meter before it); with nobody asking it is
	// not kept again.
	now = now.Add(time.Hour)
	idle := &Bindings{Names: b.Names, Now: b.Now}
	idle.Restore(&latest, nil)
	if _, changed := idle.Table(); !changed {
		t.Error("the table taken up was not kept as this meter's")
	}
	now = now.Add(time.Hour)
	if _, changed := idle.Table(); changed {
		t.Error("kept again with nothing asked")
	}
	now = now.Add(-time.Hour)
	now = now.Add(-time.Hour + time.Minute) // the meter is killed a minute after the last request, and another starts
	after := &Bindings{Names: b.Names, Now: b.Now}
	after.Restore(&latest, nil)
	got, ok := after.Bound("s")
	if !ok {
		t.Fatalf("a session that asked a minute ago is not bound after the meter was killed: the table kept says it last asked %s", latest.Bindings[0].Last.Format("15:04"))
	}
	after.Touch(map[string]time.Time{"s": now.Add(-time.Minute), "unknown": now})
	if fresh, _ := after.Bound("s"); !fresh.Last.After(got.Last) || !fresh.Last.Equal(now.Add(-time.Minute)) {
		t.Errorf("when it last asked, by the records of use: %s, the table's %s", fresh.Last.Format("15:04"), got.Last.Format("15:04"))
	}
}

// TestR10ARestIsToldOnce: a refusal that names no reset rests the account
// a little from now, each later than the last; "rested" is told when the
// rest begins and not at every refusal while it lasts.
func TestR10ARestIsToldOnce(t *testing.T) {
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	rested := 0
	b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Now: func() time.Time { return now },
		Told: func(w Would) {
			if w.Kind == "rested" {
				rested++
			}
		}}
	refusal := LimitInfo{Status: "rejected", RateLimitType: "five_hour", Windows: map[string]Window{
		"five_hour": {Utilization: 1, Status: "rejected"}, "seven_day": {Utilization: 0.3, ResetsAt: now.Add(48 * time.Hour).Unix(), Status: "allowed"}}}
	for i := 0; i < 10; i++ {
		b.Answered(Answered{Session: "s", Agent: "desk", Model: "claude-fable-5-2", Actual: "a", Status: 429, Info: refusal, Said: true})
		now = now.Add(2 * time.Second)
	}
	if rested != 1 {
		t.Errorf("ten refusals of one limit in twenty seconds told \"rested\" %d times", rested)
	}
	// Over, and refused again: a new rest, told.
	now = now.Add(10 * time.Minute)
	b.Answered(Answered{Session: "s", Agent: "desk", Model: "claude-fable-5-2", Actual: "a", Status: 429, Info: refusal, Said: true})
	if rested != 2 {
		t.Errorf("a new rest after the first was over: told %d times", rested)
	}
}

// TestR10WhatIsKeptOfRequestsIsBounded: room for a request kept to be sent
// again is taken before it is read, so requests that come together cannot
// all be kept beyond the most.
func TestR10WhatIsKeptOfRequestsIsBounded(t *testing.T) {
	accounts := twoHeld(t, "b")
	bindings := &Bindings{Names: accounts.Names, Live: true}
	release := make(chan struct{})
	var arrived atomic.Int64
	p, _ := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		arrived.Add(1)
		<-release
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	p.MostKeptAll = 16 << 20
	front := httptest.NewServer(p)
	defer front.Close()
	const n = 12
	body := `{"model":"claude-fable-5-2","max_tokens":32000,"messages":[{"role":"user","content":"` + strings.Repeat("x", 3<<20) + `"}]}`
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(body))
			req.Header.Set("X-Egress-Caller", "10.0.0.1")
			req.Header.Set("X-Claude-Code-Session-Id", fmt.Sprintf("s%d", i))
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}(i)
	}
	for arrived.Load() < n {
		time.Sleep(10 * time.Millisecond)
	}
	kept := p.kept.Load()
	close(release)
	wg.Wait()
	if kept > 16<<20 || kept < 9<<20 {
		t.Errorf("%d requests of 3 MiB under way together: %d MiB kept, the most being 16 MiB", n, kept>>20)
	}
	// The room is given back as each request's handler ends, which is a
	// moment after its caller has the answer.
	for i := 0; i < 200 && p.kept.Load() != 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if left := p.kept.Load(); left != 0 {
		t.Errorf("%d bytes still counted as kept when all are answered", left)
	}
}

// TestR10ARefusalIsTheAnswersOwnWord: a 429 whose own status is allowed is
// no refusal for a limit of the plan's, whatever a window of it is marked.
func TestR10ARefusalIsTheAnswersOwnWord(t *testing.T) {
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	li := LimitInfo{Status: "allowed", RateLimitType: "five_hour", Windows: map[string]Window{
		"five_hour": {Utilization: 1, ResetsAt: now.Add(3 * time.Hour).Unix(), Status: "rejected"},
		"seven_day": {Utilization: 0.3, ResetsAt: now.Add(48 * time.Hour).Unix(), Status: "allowed"}}}
	if got, why := Classify(429, li, true, now); len(got) != 0 || !strings.Contains(why, "own status") {
		t.Errorf("a 429 whose own status is allowed is taken for a refusal of %+v (%s)", got, why)
	}
	// An answer that says no status of its own is judged by its windows.
	li.Status = ""
	if got, _ := Classify(429, li, true, now); len(got) != 1 || got[0].Limit != "five_hour" {
		t.Errorf("with no status of its own: %+v", got)
	}
}

// TestR10AHoldToldWhileNoMeterListened: told to hold an account while no
// meter listens (as one ends, or while it is down), the meter that starts
// follows the word once it has taken up the table, if the word is newer
// than the last one the table says was followed and than any hold a meter
// recorded; a word the table already knew is not followed again.
func TestR10AHoldToldWhileNoMeterListened(t *testing.T) {
	accounts := twoHeld(t, "b")
	var told []Would
	bindings := &Bindings{Names: accounts.Names, Live: true, Wait: true, Told: func(w Would) { told = append(told, w) }}
	accounts.Told = bindings.Gather
	keptAt := time.Now().Add(-2 * time.Minute)
	// The log's word when the meter starts: hold a, said a minute after
	// the table was kept. It comes before the table is taken up.
	accounts.Seed(Logged{Held: "a", HeldAt: keptAt.Add(time.Minute)})
	if len(told) != 0 {
		t.Fatalf("a hold was followed before the table was taken up: %+v", told)
	}
	bindings.Restore(&BindingTable{At: keptAt, Held: keptAt.Add(-time.Hour), Live: true, Bindings: []Bound{{Session: "s", Account: "b", Model: "claude-fable-5-2", Placed: keptAt, Last: keptAt}}}, nil)
	if b, _ := bindings.Bound("s"); b.Account != "a" || len(told) != 1 || told[0].Kind != "held" {
		t.Errorf("the proxy was told to hold a after the table was kept; the session is bound to %s (%+v)", b.Account, told)
	}
	accounts.Seed(Logged{Held: "a", HeldAt: keptAt.Add(time.Minute)})
	if len(told) != 1 {
		t.Errorf("the same word was followed twice: %+v", told)
	}

	// A hold the meter before followed, as its table says, is not
	// followed again: sessions placed since stay where they are.
	accounts = twoHeld(t, "b")
	told = nil
	bindings = &Bindings{Names: accounts.Names, Live: true, Wait: true, Told: func(w Would) { told = append(told, w) }}
	accounts.Told = bindings.Gather
	accounts.Seed(Logged{Held: "a", HeldAt: keptAt.Add(-time.Minute)})
	bindings.Restore(&BindingTable{At: keptAt, Held: keptAt.Add(-time.Minute), Live: true, Bindings: []Bound{{Session: "s", Account: "b", Last: keptAt}}}, nil)
	if b, _ := bindings.Bound("s"); b.Account != "b" || len(told) != 0 {
		t.Errorf("a hold the table had followed moved the session to %s (%+v)", b.Account, told)
	}
}

// TestR10NotesOfTheReview: a meter given no way out of its own uses the
// usual one; a session taken up from the table, or adopted with the model
// the records name, keeps its own model when a helper asks on another; a
// session at work is adopted on the account it is on, which for an agent
// an account is held for is that one; and what is kept under names the
// caller chooses is bounded.
func TestR10NotesOfTheReview(t *testing.T) {
	// No transport given.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer api.Close()
	up, _ := url.Parse(api.URL)
	p := &Proxy{Upstream: up, Credential: func() (string, error) { return "Bearer x", nil }, CallerHeader: "X-Egress-Caller", Ledger: &Ledger{Idle: time.Minute, Longest: time.Hour},
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "desk", Pod: "p"}, true
		}}
	front := httptest.NewServer(p)
	defer front.Close()
	req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages", strings.NewReader(aMessage))
	req.Header.Set("X-Egress-Caller", "10.0.0.1")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Errorf("a meter with no transport of its own: %v, %v", resp, err)
	}

	// A helper's model does not become a restored or adopted session's own.
	s := newShadow("a", "b")
	s.Restore(&BindingTable{At: s.now, Bindings: []Bound{{Session: "kept", Account: "a", Model: "claude-fable-5-2", Last: s.now}}}, nil)
	s.Adopt(map[string]Adopted{"adopted": {Last: s.now, Account: "a", Model: "claude-fable-5-2"}, "of-a-held-agent": {Last: s.now, Account: "b", Agent: "job"}})
	for _, id := range []string{"kept", "adopted"} {
		s.Ask(Asked{Session: id, Agent: "desk", Model: "claude-haiku-5-5", Message: true, Actual: "a"})
		if b, _ := s.Bound(id); b.Model != "claude-fable-5-2" {
			t.Errorf("%s: a helper's request made %s its own model", id, b.Model)
		}
	}
	if b, _ := s.Bound("of-a-held-agent"); b.Account != "b" || b.Agent != "job" {
		t.Errorf("a session at work on the account held for its agent: %+v", b)
	}

	// Bounded: models sent elsewhere for a session, and an account's
	// limits and rests by model.
	s = newShadow("a", "b")
	s.read("a", standingOf(0.1, 0.1, s.now.Add(24*time.Hour), true, nil))
	s.read("b", standingOf(0.1, 0.1, s.now.Add(48*time.Hour), true, nil))
	s.main("one", "main-model", "a")
	for i := 0; i < 500; i++ {
		m := fmt.Sprintf("model-%d", i)
		own := LimitInfo{Status: "rejected", RateLimitType: "seven_day_x", Windows: map[string]Window{
			"five_hour": {Utilization: 0.1, ResetsAt: s.now.Add(time.Hour).Unix(), Status: "allowed"}, "seven_day": {Utilization: 0.1, ResetsAt: s.now.Add(24 * time.Hour).Unix(), Status: "allowed"},
			"seven_day_x": {Utilization: 1, ResetsAt: s.now.Add(24 * time.Hour).Unix(), Status: "rejected"}}}
		s.Answered(Answered{Session: "other", Model: m, Actual: "a", Status: 429, Info: own, Said: true})
		s.Ask(Asked{Session: "one", Agent: "desk", Model: m, Message: true, Actual: "a"})
	}
	b, _ := s.Bound("one")
	if len(b.aside) > mostModels || len(s.stand["a"].Own) > mostModels || len(s.stand["a"].Rests) > mostModels+2 || len(b.by) > 16 {
		t.Errorf("kept under names the caller chose: %d models sent elsewhere, %d limits, %d rests, %d counts", len(b.aside), len(s.stand["a"].Own), len(s.stand["a"].Rests), len(b.by))
	}
}
