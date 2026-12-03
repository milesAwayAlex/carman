package meter

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the installation showed on 2026-12-03, its bindings deciding: an
// account past a limit of its plan was not refused. The API answered every
// request, each answer saying "rejected", on extra usage; nothing was a
// 429, so nothing rested and no session moved, for twenty minutes on the
// five-hour window and then for one model's weekly allowance.

// The standing of account a's answers then, as the log has it.
const (
	// 18:40:03 UTC, claude-fable-5-2, answered: the five-hour window at 100%.
	fiveHourOver = `{"status":"rejected","resetsAt":1796324400,"rateLimitType":"five_hour","utilization":1,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796324400,"status":"rejected"},"seven_day":{"utilization":0.48,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0.77,"resetsAt":1796407200,"status":"allowed_warning"}}}`
	// 18:41:19, claude-opus-5-5, the same window.
	fiveHourOverOpus = `{"status":"rejected","resetsAt":1796324400,"rateLimitType":"five_hour","utilization":1,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796324400,"status":"rejected"},"seven_day":{"utilization":0.48,"resetsAt":1796407200,"status":"allowed"}}}`
	// 19:00:06, claude-fable-5-2: the window new.
	fiveHourNew = `{"status":"allowed_warning","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","unifiedWindows":{"five_hour":{"utilization":0,"resetsAt":1796342400,"status":"allowed"},"seven_day":{"utilization":0.48,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0.77,"resetsAt":1796407200,"status":"allowed_warning"}}}`
	// 20:01:20, claude-fable-5-2, answered: the model's own weekly allowance used up.
	ownOver = `{"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","utilization":1,"unifiedWindows":{"five_hour":{"utilization":0.72,"resetsAt":1796342400,"status":"allowed"},"seven_day":{"utilization":0.6,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796407200,"status":"rejected"}}}`
	// Account a before: 17:29, its five-hour window at 11%.
	roomBefore = `{"status":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.11,"resetsAt":1796324400,"status":"allowed"},"seven_day":{"utilization":0.33,"resetsAt":1796407200,"status":"allowed"}}}`
	// Account b then: no five-hour window, its week at 18%.
	otherRoom = `{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.18,"resetsAt":1796580000,"status":"allowed"},"seven_day_overage_included":{"utilization":0.33,"resetsAt":1796580000,"status":"allowed"}}}`
)

// TestR10AnAccountAnsweringPastItsLimitRests: an answer that says its own
// status rejected, with a window rejected, is taken as the refusal it
// would have been without extra usage: the account rests for that limit
// until its reset, the session whose answer it was moves for its next
// request, the others bound there move as they ask, and a new session is
// placed elsewhere. It is said to be extra usage, and told once. Nothing
// is sent to such an account to find out whether it still rests: it would
// be answered, and paid for. Where no other account has room the sessions
// stay: the account answers.
func TestR10AnAccountAnsweringPastItsLimitRests(t *testing.T) {
	const fable, opus = "claude-fable-5-2", "claude-opus-5-5"
	got, why := Classify(200, info(t, fiveHourOver), true, time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC))
	if len(got) != 1 || got[0] != (Refused{Limit: "five_hour", Until: 1796324400, Named: true, Over: true}) {
		t.Fatalf("the five-hour window passed, answered: %+v %q", got, why)
	}
	got, _ = Classify(200, info(t, ownOver), true, time.Date(2026, 12, 3, 20, 1, 20, 0, time.UTC))
	if len(got) != 1 || got[0] != (Refused{Limit: "seven_day_overage_included", Own: true, Until: 1796407200, Named: true, Over: true}) {
		t.Fatalf("a model's own allowance used up, answered: %+v", got)
	}
	if got, _ := Classify(200, info(t, fiveHourNew), true, time.Now()); len(got) != 0 {
		t.Fatalf("an answer with a warning: %+v", got)
	}

	s := newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	for _, id := range []string{"desk-1", "desk-2", "director"} {
		if to := s.main(id, fable, "b"); to != "a" {
			t.Fatalf("%s placed on %s", id, to)
		}
	}
	s.Ask(Asked{Session: "dreamer", Agent: "dreamer", Model: opus, Message: true, Hour: true, Actual: "b"})
	s.kinds()

	// 18:40:03: the desk's answer, past the five-hour window.
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-4 * time.Second)})
	if len(s.told) != 2 || s.told[0].Kind != "rested" || !s.told[0].Over || s.told[0].Limit != "five_hour" || s.told[0].Until != 1796324400 ||
		!strings.Contains(s.told[0].Why, "answers it on extra usage") || s.told[1].Kind != "moved" || !s.told[1].Over || s.told[1].To != "b" {
		t.Fatalf("an answer past the five-hour window: %+v", s.told)
	}
	s.kinds()
	// The others bound there move as they ask, once each; a new one goes elsewhere.
	s.now = s.now.Add(time.Minute)
	s.Answered(Answered{Session: "dreamer", Agent: "dreamer", Model: opus, Actual: "a", Status: 200, Info: info(t, fiveHourOverOpus), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "moved dreamer a>b" {
		t.Errorf("the next answer past the limit, of another session: %s", got)
	}
	if to := s.main("desk-2", fable, "b"); to != "b" {
		t.Errorf("a session bound there goes out on %s at its next request", to)
	}
	if to := s.main("director", fable, "b"); to != "b" {
		t.Errorf("a session bound there goes out on %s at its next request", to)
	}
	if to := s.main("new", fable, "b"); to != "b" {
		t.Errorf("a new session is placed on %s", to)
	}
	if got := s.kinds(); got != "moved desk-2 a>b; moved director a>b; placed new >b" {
		t.Errorf("told: %s", got)
	}
	// Nothing is sent to it to find out: it would be answered, and paid for.
	s.TryAfter = time.Minute
	s.now = s.now.Add(10 * time.Minute)
	if to := s.Ask(Asked{Session: "later", Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b", Kept: true}); to != "b" {
		t.Errorf("ten minutes into the rest a new session's first message is sent to %s", to)
	}
	// A meter that follows takes the rest up as one the account answers through.
	table, _ := s.Table()
	if !table.Over["a"]["five_hour"] {
		t.Errorf("the table kept does not say the rest is on extra usage: %+v", table.Over)
	}
	next := &Bindings{Names: s.Names, Order: []string{"a"}, Live: true, TryAfter: time.Minute, Now: s.Bindings.Now}
	next.Restore(&table, nil)
	if to := next.Ask(Asked{Session: "after", Agent: "desk", Model: fable, Message: true, Hour: true, Actual: "b", Kept: true}); to != "b" {
		t.Errorf("after a restart a new session's first message is sent to %s", to)
	}
	// 19:00:06: the window is new, and the rest is over: a new session goes there.
	s.kinds()
	s.now = time.Date(2026, 12, 3, 19, 0, 6, 0, time.UTC)
	s.Answered(Answered{Session: "read", Agent: "usage", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourNew), Said: true, Sent: s.now.Add(-time.Second), Reading: true})
	if to := s.main("fresh", fable, "b"); to != "a" {
		t.Errorf("after the reset a new session is placed on %s: %s", to, s.kinds())
	}

	// 20:01:20: one model's own allowance, answered. Its sessions move;
	// another model's stay, and their side requests on it go elsewhere.
	s = newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 19, 30, 0, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	s.main("desk-1", fable, "b")
	s.Ask(Asked{Session: "opus", Agent: "desk", Model: opus, Message: true, Hour: true, Actual: "b"})
	s.kinds()
	s.now = time.Date(2026, 12, 3, 20, 1, 20, 0, time.UTC)
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, ownOver), Said: true, Sent: s.now.Add(-time.Second)})
	if len(s.told) != 2 || s.told[0].Kind != "rested" || s.told[0].Limit != "own/"+fable || !s.told[0].Over || s.told[1].Kind != "moved" || s.told[1].To != "b" {
		t.Fatalf("an answer past the model's own allowance: %+v", s.told)
	}
	s.kinds()
	if to := s.Ask(Asked{Session: "opus", Agent: "desk", Model: opus, Message: true, Hour: true, Actual: "b"}); to != "a" {
		t.Errorf("a session of another model goes out on %s", to)
	}
	if to := s.Ask(Asked{Session: "opus", Agent: "desk", Model: fable, Message: true, Actual: "b"}); to != "b" {
		t.Errorf("its side request on the model past its allowance goes out on %s", to)
	}

	// No other account has room: the sessions stay where they are answered.
	s = newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	s.read("a", info(t, roomBefore))
	s.main("desk-1", fable, "b")
	s.Answered(Answered{Session: "elsewhere", Model: fable, Actual: "b", Status: 429, Said: true, Sent: s.now,
		Info: info(t, `{"status":"rejected","resetsAt":1796342400,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796342400,"status":"rejected"},"seven_day":{"utilization":0.3,"resetsAt":1796580000,"status":"allowed"}}}`)})
	s.kinds()
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "rested  a>" {
		t.Errorf("past its limit, the other account refused: %s", got)
	}
	if to := s.main("desk-1", fable, "b"); to != "a" {
		t.Errorf("with no other account to go to, the session goes out on %s", to)
	}
	// Refused in the end (its extra usage spent too): a rest as any other.
	s.now = s.now.Add(time.Minute)
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	if table, _ := s.Table(); table.Over["a"]["five_hour"] {
		t.Error("an account that refuses now is still taken to answer on extra usage")
	}
}

// TestR10AnAnswerPastTheLimitThroughTheMeter: the same through the meter,
// with the API answering 200 and saying rejected. In shadow nothing
// changes where a request goes, and what would be done is recorded; live,
// the caller has its answer, the session's next request goes out on the
// other account, and the reading says what the answer was.
func TestR10AnAnswerPastTheLimitThroughTheMeter(t *testing.T) {
	for _, live := range []bool{false, true} {
		accounts := twoHeld(t, "b")
		var mu sync.Mutex
		var told []Would
		bindings := &Bindings{Names: accounts.Names, Order: []string{"a"}, Live: live,
			Told: func(w Would) { mu.Lock(); told = append(told, w); mu.Unlock() }}
		var wentOut []string
		over := false
		reset, week := itoa(time.Now().Add(20*time.Minute).Unix()), itoa(time.Now().Add(48*time.Hour).Unix())
		p, ask := meterOf(t, accounts, bindings, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cred-")
			mu.Lock()
			wentOut = append(wentOut, cred)
			past := over && cred == map[bool]string{false: "b", true: "a"}[live]
			mu.Unlock()
			h := w.Header()
			h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
			h.Set("Anthropic-Ratelimit-Unified-7d-Reset", week)
			h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
			h.Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			if past {
				// As the API answered on 2026-12-03: 200, and rejected.
				h.Set("Anthropic-Ratelimit-Unified-Status", "rejected")
				h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
				h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
				h.Set("Anthropic-Ratelimit-Unified-5h-Status", "rejected")
				h.Set("Anthropic-Ratelimit-Unified-Overage-Status", "allowed")
			} else {
				h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
				h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
				h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
			}
			h.Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
		})
		observer := &Observer{Every: time.Hour}
		p.Observer = observer
		last := func() string { mu.Lock(); defer mu.Unlock(); return wentOut[len(wentOut)-1] }
		kinds := func() string {
			mu.Lock()
			defer mu.Unlock()
			var out []string
			for _, w := range told {
				k := w.Kind
				if w.Over {
					k += "(over)"
				}
				out = append(out, k)
			}
			told = nil
			return strings.Join(out, " ")
		}
		on := map[bool]string{false: "b", true: "a"}[live] // where its requests go: as held, or as bound
		if code := ask("s", aMessage); code != 200 || last() != on {
			t.Fatalf("live=%v: %d on %s", live, code, last())
		}
		kinds()
		observer.Take()
		mu.Lock()
		over = true
		mu.Unlock()
		if code := ask("s", aMessage); code != 200 || last() != on {
			t.Fatalf("live=%v: the answer past the limit: %d on %s", live, code, last())
		}
		if live {
			if got := kinds(); got != "rested(over) moved(over)" {
				t.Errorf("live: an answer past the limit: %s", got)
			}
			if code := ask("s", aMessage); code != 200 || last() != "b" {
				t.Errorf("live: the session's next request: %d on %s", code, last())
			}
		} else {
			// In shadow the answers are the held account's (b), on which the
			// session is not bound: b would rest, and nothing goes elsewhere.
			if got := kinds(); got != "rested(over)" {
				t.Errorf("shadow: an answer past the limit on the account held: %s", got)
			}
			if code := ask("s", aMessage); code != 200 || last() != "b" {
				t.Errorf("shadow: the session's next request: %d on %s", code, last())
			}
		}
		rds := observer.Take()
		if len(rds) == 0 || rds[0].Code != 200 || !rds[0].Over || rds[0].Refused != nil || rds[0].Account != on || rds[0].Info.OverageStatus != "allowed" {
			t.Errorf("live=%v: the reading of the answer past the limit: %+v", live, rds)
		}
	}
}

// TestR10AnAnswerPastAWindowAlreadyOverRestsNothing: an answer given just
// before a window's reset arrives after it, and says rejected for a
// window whose reset has passed. Nothing was refused and that window is
// over: no rest, nothing told. A 429 that names no reset to come rests the
// account a little, as before.
func TestR10AnAnswerPastAWindowAlreadyOverRestsNothing(t *testing.T) {
	after := time.Date(2026, 12, 3, 19, 0, 2, 0, time.UTC) // the 18:55 answer's window reset at 19:00:00
	if got, why := Classify(200, info(t, fiveHourOver), true, after); len(got) != 0 || !strings.Contains(why, "whose reset has passed") {
		t.Errorf("an answer past a window that is over: %+v, %q", got, why)
	}
	if got, _ := Classify(429, info(t, fiveHourOver), true, after); len(got) != 1 || got[0].Named || got[0].Over || got[0].Until != after.Add(noReset).Unix() {
		t.Errorf("a refusal that names a reset already past: %+v", got)
	}
	s := newShadow("a", "b")
	s.Live = true
	s.now = after
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: "claude-fable-5-2", Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: after.Add(-9 * time.Second)})
	if got := s.kinds(); got != "" {
		t.Errorf("told: %s", got)
	}
	if table, _ := s.Table(); len(table.Rests) != 0 {
		t.Errorf("it rests: %+v", table.Rests)
	}
}

// TestR10WhenEveryAccountRestsExtraUsageIsAvoidedUnlessSaid: every
// account rests, one because it is past its limit and answered on extra
// usage, the other because the API refuses it. By default (avoid) a new
// session goes to the refused one and waits, whichever reset comes
// first: nothing new is paid for that the owner has not said he wants.
// With use, it goes to the one that answers. The sessions bound to the
// answering one stay either way. With none that answers, it is the one
// free again soonest, as before; with only ones that answer, the same.
func TestR10WhenEveryAccountRestsExtraUsageIsAvoidedUnlessSaid(t *testing.T) {
	const fable = "claude-fable-5-2"
	// Account b refused (429) until an hour from then; a past its limit until three hours on.
	const refusedSoon = `{"status":"rejected","resetsAt":1796326800,"rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":1,"resetsAt":1796326800,"status":"rejected"}}}`
	const overLong = `{"status":"rejected","resetsAt":1796334000,"rateLimitType":"five_hour","utilization":1,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796334000,"status":"rejected"},"seven_day":{"utilization":0.48,"resetsAt":1796407200,"status":"allowed"}}}`
	s := newShadow("a", "b")
	s.Live = true
	s.now = time.Date(2026, 12, 3, 18, 40, 0, 0, time.UTC)
	s.read("a", info(t, roomBefore))
	s.read("b", info(t, otherRoom))
	s.Answered(Answered{Session: "x", Model: fable, Actual: "b", Status: 429, Info: info(t, refusedSoon), Said: true, Sent: s.now})
	if to := s.main("on-b", fable, "b"); to != "a" {
		t.Fatalf("placed on %s", to)
	}
	s.Answered(Answered{Session: "y", Model: fable, Actual: "a", Status: 200, Info: info(t, overLong), Said: true, Sent: s.now})
	if last := s.told[len(s.told)-1]; last.Kind != "rested" || !last.Over || last.Extra != "avoid" {
		t.Errorf("the rest of the account past its limit: %+v", last)
	}
	s.kinds()
	// Avoid: the refused one, and it waits. Its reset is the sooner here; were
	// it the later, the same.
	if to := s.main("new", fable, "b"); to != "b" {
		t.Errorf("avoid: every account rests, a answers and b refuses: a new session is placed on %s", to)
	}
	if len(s.told) != 1 || !strings.Contains(s.told[0].Why, "account a, which answers still on extra usage, takes no new session") {
		t.Errorf("told: %+v", s.told)
	}
	if to, _ := s.Placing(); to != "b" {
		t.Errorf("avoid: what the queue is told: %s", to)
	}
	// The session bound to the answering one stays.
	if to := s.main("on-b", fable, "b"); to != "a" {
		t.Errorf("a session bound to the account that answers goes out on %s", to)
	}
	// Use: the one that answers.
	s.UseExtra = true
	s.kinds()
	if to := s.main("newer", fable, "b"); to != "a" {
		t.Errorf("use: every account rests, a answers and b refuses (b is free sooner): a new session is placed on %s", to)
	}
	if len(s.told) != 1 || !strings.Contains(s.told[0].Why, "answers still, on extra usage") {
		t.Errorf("told: %+v", s.told)
	}
	if to, _ := s.Placing(); to != "a" {
		t.Errorf("use: what the queue is told: %s", to)
	}
	// Only accounts that answer: there is nowhere else, avoid or not.
	s = newShadow("a", "b")
	s.Live = true
	s.now = time.Date(2026, 12, 3, 18, 40, 0, 0, time.UTC)
	s.Answered(Answered{Session: "x", Model: fable, Actual: "b", Status: 200, Info: info(t, refusedSoon), Said: true, Sent: s.now})
	s.Answered(Answered{Session: "y", Model: fable, Actual: "a", Status: 200, Info: info(t, overLong), Said: true, Sent: s.now})
	s.kinds()
	if to := s.main("new", fable, "b"); to != "b" {
		t.Errorf("every account answers past its limit: a new session is placed on %s, not the one free again soonest", to)
	}
	// Both refused: the one free again soonest.
	s = newShadow("a", "b")
	s.Live = true
	s.now = time.Date(2026, 12, 3, 18, 40, 0, 0, time.UTC)
	s.Answered(Answered{Session: "x", Model: fable, Actual: "b", Status: 429, Info: info(t, refusedSoon), Said: true, Sent: s.now})
	s.Answered(Answered{Session: "y", Model: fable, Actual: "a", Status: 429, Info: info(t, overLong), Said: true, Sent: s.now})
	s.kinds()
	if to := s.main("new", fable, "b"); to != "b" {
		t.Errorf("every account refused: a new session is placed on %s, not the one free again soonest", to)
	}
}
