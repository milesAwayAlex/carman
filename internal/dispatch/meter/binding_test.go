package meter

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// What the API's answers said at three moments of the installation's own
// log, as the meter recorded them (usage.observed): the five-hour window
// of an account refused; one model's own limit refused, the shared windows
// allowed; and an ordinary answer.
const (
	fiveHourRefused = `{"status":"rejected","resetsAt":1796256000,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796256000,"status":"rejected"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0.45,"resetsAt":1796407200,"status":"allowed"}}}`
	ownLimitRefused = `{"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","unifiedWindows":{"five_hour":{"utilization":0.21,"resetsAt":1796126400,"status":"allowed"},"seven_day":{"utilization":0.57,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796407200,"status":"rejected"}}}`
)

func info(t *testing.T, raw string) LimitInfo {
	t.Helper()
	var li LimitInfo
	if err := json.Unmarshal([]byte(raw), &li); err != nil {
		t.Fatal(err)
	}
	return li
}

func standingOf(five, week float64, weekEnds time.Time, fiveWindow bool, own map[string]float64) LimitInfo {
	li := LimitInfo{Status: "allowed", Windows: map[string]Window{"seven_day": {Utilization: week, ResetsAt: weekEnds.Unix(), Status: "allowed"}}}
	if fiveWindow {
		li.Windows["five_hour"] = Window{Utilization: five, ResetsAt: weekEnds.Add(-time.Hour).Unix(), Status: "allowed"}
	}
	for n, u := range own {
		li.Windows[n] = Window{Utilization: u, ResetsAt: weekEnds.Unix(), Status: "allowed"}
	}
	return li
}

type shadow struct {
	*Bindings
	now  time.Time
	told []Would
}

func newShadow(accounts ...string) *shadow {
	s := &shadow{now: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}
	s.Bindings = &Bindings{Names: func() []string { return accounts }, Now: func() time.Time { return s.now }, Told: func(w Would) { s.told = append(s.told, w) }}
	return s
}

// read gives an account a reading, as an answer of it would.
func (s *shadow) read(account string, li LimitInfo) {
	s.Answered(Answered{Model: "any", Actual: account, Status: 200, Info: li, Said: true})
}

// main is a main thread's message of a session.
func (s *shadow) main(session, model, actual string) string {
	return s.Ask(Asked{Session: session, Agent: "desk", Model: model, Message: true, Hour: true, Actual: actual})
}

func (s *shadow) kinds() string {
	var out []string
	for _, w := range s.told {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s>%s", w.Kind, w.Session, w.From, w.To)))
	}
	s.told = nil
	return strings.Join(out, "; ")
}

// TestR10ARefusalIsToldFromWhatIsNotOne: only the API's refusal of an
// account for a window of the plan's moves a binding. The log's own two
// refusals are read as what they were; a 429 that says nothing (the
// harness's check of its quota is answered so), a limit by the minute,
// overage alone, and any other status are not refusals.
func TestR10ARefusalIsToldFromWhatIsNotOne(t *testing.T) {
	now := time.Date(2026, 12, 2, 20, 37, 51, 0, time.UTC)
	got, _ := Classify(429, info(t, fiveHourRefused), true, now)
	if len(got) != 1 || got[0] != (Refused{Limit: "five_hour", Until: 1796256000, Named: true}) {
		t.Errorf("the five-hour window refused: %+v", got)
	}
	got, _ = Classify(429, info(t, ownLimitRefused), true, time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC))
	if len(got) != 1 || got[0] != (Refused{Limit: "seven_day_overage_included", Own: true, Until: 1796407200, Named: true}) {
		t.Errorf("a model's own limit refused: %+v", got)
	}
	allowed := standingOf(0.5, 0.5, now.Add(48*time.Hour), true, nil)
	overage := LimitInfo{Status: "rejected", RateLimitType: "overage", Windows: allowed.Windows}
	for name, c := range map[string]struct {
		status int
		li     LimitInfo
		said   bool
		why    string
	}{
		"the quota check's bare 429": {429, LimitInfo{}, false, "says nothing of the account's standing"},
		"a limit by the minute":      {429, allowed, true, "a limit by the minute"},
		"overage alone":              {429, overage, true, "overage alone"},
		"the API overloaded":         {529, allowed, true, "not a refusal for a limit"},
		"an error of the API's":      {500, LimitInfo{}, false, "not a refusal for a limit"},
		"an answer":                  {200, info(t, fiveHourRefused), true, "not a refusal for a limit"},
	} {
		if got, why := Classify(c.status, c.li, c.said, now); len(got) != 0 || !strings.Contains(why, c.why) {
			t.Errorf("%s: %+v, %q", name, got, why)
		}
	}
	// A window refused that names no reset: the account rests a little.
	li := LimitInfo{Status: "rejected", RateLimitType: "five_hour", Windows: map[string]Window{"five_hour": {Status: "rejected", Utilization: 1}}}
	if got, _ := Classify(429, li, true, now); len(got) != 1 || got[0].Until != now.Add(noReset).Unix() || got[0].Named {
		t.Errorf("no reset named: %+v", got)
	}
}

// TestR10TheLogsRefusalsReplayed: the two refusals the installation's log
// holds, put through the bindings as they came. 12-02: the five-hour
// window of account a refused; every session bound there moves once, to
// b, its own request refused or not, and none comes back at the reset.
// 12-01: one model's own limit refused on a; sessions of that model move,
// the others stay, and a side request on that model from a session that
// stays goes to b alone.
func TestR10TheLogsRefusalsReplayed(t *testing.T) {
	s := newShadow("a", "b")
	s.now = time.Date(2026, 12, 2, 20, 30, 0, 0, time.UTC)
	s.read("a", standingOf(0.94, 0.29, time.Unix(1796407200, 0), true, nil))
	s.read("b", standingOf(0.01, 0.02, time.Unix(1796580000, 0), true, nil))
	// Readings only place: a at 94% of its five-hour window takes no new
	// session, and loses none it has.
	s.Bindings.byID = map[string]*Bound{}
	for _, id := range []string{"fable-1", "haiku-1"} {
		s.byID[id] = &Bound{Session: id, Account: "a", Agent: "desk", Model: map[string]string{"fable-1": "claude-fable-5-2", "haiku-1": "claude-haiku-5-5"}[id], Last: s.now, by: map[string]int64{}}
	}
	if got := s.main("fable-1", "claude-fable-5-2", "a"); got != "a" || s.kinds() != "" {
		t.Fatalf("a binding moved by a reading: %s", got)
	}
	if got := s.main("new", "claude-fable-5-2", "a"); got != "b" {
		t.Errorf("a new session at 94%% of a's five-hour window: %s", got)
	}
	s.kinds()
	s.now = time.Date(2026, 12, 2, 20, 37, 51, 0, time.UTC)
	refused := Answered{Session: "fable-1", Agent: "desk", Model: "claude-fable-5-2", Would: "a", Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true}
	s.Answered(refused)
	if got := s.kinds(); got != "rested  a>; moved fable-1 a>b" {
		t.Errorf("at the refusal: %s", got)
	}
	// The same refusal again, of this session and of others: nothing more.
	s.Answered(refused)
	s.Answered(Answered{Session: "elsewhere", Model: "claude-haiku-5-5", Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true})
	if got := s.kinds(); got != "" {
		t.Errorf("refused again: %s", got)
	}
	// The other session bound to a moves at its next request, once.
	if got := s.main("haiku-1", "claude-haiku-5-5", "a"); got != "b" || s.kinds() != "moved haiku-1 a>b" {
		t.Errorf("the other session bound there: %s", got)
	}
	if got := s.main("haiku-1", "claude-haiku-5-5", "a"); got != "b" || s.kinds() != "" {
		t.Errorf("and again: %s", got)
	}
	// A new session meanwhile is not placed on the account that rests.
	if got := s.main("meanwhile", "claude-opus-5-5", "a"); got != "b" {
		t.Errorf("placed on an account that rests: %s", got)
	}
	// At the reset nothing comes back; a session new after it may be
	// placed there again.
	for s.now.Before(time.Unix(1796256000, 0)) {
		s.now = s.now.Add(30 * time.Minute) // the session goes on working meanwhile
		s.main("fable-1", "claude-fable-5-2", "a")
	}
	s.now = time.Unix(1796256000, 0).Add(time.Minute)
	s.read("a", standingOf(0.02, 0.3, time.Unix(1796407200, 0), true, nil))
	s.kinds()
	if got := s.main("fable-1", "claude-fable-5-2", "a"); got != "b" || s.kinds() != "" {
		t.Errorf("after the reset: %s", got)
	}
	if got := s.main("after", "claude-fable-5-2", "a"); got != "a" {
		t.Errorf("a new session after the reset: %s", got)
	}

	// 12-01: Fable's own limit on a.
	s = newShadow("a", "b")
	s.now = time.Date(2026, 12, 1, 7, 29, 0, 0, time.UTC)
	s.read("a", standingOf(0.21, 0.57, time.Unix(1796407200, 0), true, nil))
	s.read("b", standingOf(0.3, 0.2, time.Unix(1796580000, 0), true, nil))
	for _, c := range []struct{ id, model string }{{"fable-1", "claude-fable-5-2"}, {"fable-2", "claude-fable-5-2"}, {"haiku-1", "claude-haiku-5-5"}} {
		if got := s.main(c.id, c.model, "a"); got != "a" {
			t.Fatalf("%s placed on %s", c.id, got)
		}
	}
	s.kinds()
	s.now = time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC)
	s.Answered(Answered{Session: "fable-1", Model: "claude-fable-5-2", Actual: "a", Status: 429, Info: info(t, ownLimitRefused), Said: true})
	if got := s.kinds(); got != "rested  a>; moved fable-1 a>b" {
		t.Errorf("the model's own limit refused: %s", got)
	}
	if got := s.main("fable-2", "claude-fable-5-2", "a"); got != "b" || s.kinds() != "moved fable-2 a>b" {
		t.Errorf("the other session of that model: %s", got)
	}
	if got := s.main("haiku-1", "claude-haiku-5-5", "a"); got != "a" || s.kinds() != "" {
		t.Errorf("a session of another model moved: %s", got)
	}
	// Its side request on the refused model goes to b alone; told once.
	side := Asked{Session: "haiku-1", Agent: "desk", Model: "claude-fable-5-2", Message: true, Actual: "a"}
	if got := s.Ask(side); got != "b" || s.kinds() != "diverted haiku-1 a>b" {
		t.Errorf("a side request on the refused model: %s", got)
	}
	if got := s.Ask(side); got != "b" || s.kinds() != "" {
		t.Errorf("the next one: %s", got)
	}
	if b, _ := s.Bound("haiku-1"); b.Account != "a" || b.Model != "claude-haiku-5-5" {
		t.Errorf("its binding: %+v", b)
	}
}

// TestR10WhereASessionIsPlaced: among the accounts a session may use, not
// resting for its model, the first in the order that has room by its last
// reading. The order: accounts whose answers carry a five-hour window
// before those whose do not, then the week that ends soonest; the
// installation's own order above that. One never read is tried only when
// no known one has room; when every one rests, the one free soonest.
func TestR10WhereASessionIsPlaced(t *testing.T) {
	week := func(days int) time.Time { return time.Date(2026, 12, 4+days, 18, 0, 0, 0, time.UTC) }
	s := newShadow("a", "b", "c")
	n := 0
	place := func(model string) string { n++; return s.main(fmt.Sprintf("s%d", n), model, "a") }
	if got := place("m"); got != "a" || !strings.Contains(s.told[0].Why, "not known") {
		t.Errorf("nothing read: %s, %v", got, s.told)
	}
	s.read("a", standingOf(0, 0.5, week(0), false, nil)) // its week ends first, but it has no five-hour window
	s.read("b", standingOf(0.2, 0.5, week(2), true, nil))
	s.read("c", standingOf(0.2, 0.5, week(1), true, nil))
	if got := place("m"); got != "c" {
		t.Errorf("five-hour accounts first, then the week that ends soonest: %s", got)
	}
	s.read("c", standingOf(0.86, 0.5, week(1), true, nil))
	if got := place("m"); got != "b" {
		t.Errorf("c's five-hour window at its ceiling: %s", got)
	}
	s.read("b", standingOf(0.2, 0.99, week(2), true, nil))
	if got := place("m"); got != "a" {
		t.Errorf("b's week full: %s", got)
	}
	// A model's own limit binds for that model only.
	s.read("b", standingOf(0.2, 0.5, week(2), true, nil))
	s.Answered(Answered{Model: "big", Actual: "b", Status: 200, Info: standingOf(0.2, 0.5, week(2), true, map[string]float64{"seven_day_big": 0.98}), Said: true})
	if got, other := place("big"), place("small"); got != "a" || other != "b" {
		t.Errorf("a model's own limit at 98%% on b: big on %s, small on %s", got, other)
	}
	// The installation's order is above the learned one.
	s.Order = []string{"a", "b"}
	if got := place("small"); got != "a" {
		t.Errorf("with an order: %s", got)
	}
	s.Order = nil
	// The seam: the accounts a session may use.
	s.May = func(session, agent string) []string { return []string{"a", "c"} }
	if got := place("small"); got != "a" {
		t.Errorf("a session that may not use b: %s", got)
	}
	s.May = nil
	// Taking turns, beside it, goes a, b, c whatever they read.
	turns := ""
	for _, w := range s.told {
		if w.Kind == "placed" {
			turns += w.Turns
		}
	}
	if !strings.HasPrefix(turns, "abcabc") {
		t.Errorf("taking turns: %s", turns)
	}
	if w := s.told[1]; len(w.Readings) != 3 || !w.Readings["b"].FiveHourWindow || w.Readings["a"].FiveHourWindow {
		t.Errorf("a placement's readings: %+v", w.Readings)
	}
	// Every account rests for the model: the one free soonest.
	for i, acct := range []string{"a", "b", "c"} {
		li := LimitInfo{Status: "rejected", RateLimitType: "seven_day", Windows: map[string]Window{"seven_day": {Status: "rejected", Utilization: 1, ResetsAt: s.now.Add(time.Duration(3-i) * time.Hour).Unix()}}}
		s.Answered(Answered{Model: "m", Actual: acct, Status: 429, Info: li, Said: true})
	}
	if got := place("m"); got != "c" {
		t.Errorf("every account resting: %s", got)
	}
}

// TestR10ABindingLivesAsLongAsItsCache: a binding lapses an hour and a
// margin after the session's last request, of whatever kind, and the
// session is placed anew at its next message. Ids nobody uses again (the
// quota check of a resume), requests with no session and requests of an
// agent an account is held for bind nothing and take no turn. The
// session's own model is its main thread's, not that of a title asked
// first on a small one.
func TestR10ABindingLivesAsLongAsItsCache(t *testing.T) {
	s := newShadow("a", "b")
	s.read("a", standingOf(0.1, 0.1, s.now.Add(24*time.Hour), true, nil))
	s.read("b", standingOf(0.1, 0.1, s.now.Add(48*time.Hour), true, nil))
	quota := Asked{Session: "throwaway", Agent: "desk", Model: "claude-haiku-5-5", Actual: "a"}
	if got := s.Ask(quota); got != Unbound {
		t.Errorf("the quota check: %s", got)
	}
	if got := s.Ask(Asked{Agent: "desk", Model: "m", Message: true, Actual: "a"}); got != Unbound {
		t.Errorf("no session: %s", got)
	}
	if got := s.Ask(Asked{Session: "held", Agent: "job", Model: "m", Message: true, Actual: "b", Held: true}); got != Unbound {
		t.Errorf("an agent an account is held for: %s", got)
	}
	if _, ok := s.Bound("throwaway"); ok || len(s.byID) != 0 || s.turn != "" || len(s.told) != 0 {
		t.Errorf("something was bound: %v, turn %q, %v", s.byID, s.turn, s.told)
	}
	// A title on a small model, then the main thread.
	s.Ask(Asked{Session: "one", Agent: "desk", Model: "claude-haiku-5-5", Message: true, Actual: "a"})
	s.main("one", "claude-fable-5-2", "a")
	if b, _ := s.Bound("one"); b.Model != "claude-fable-5-2" || b.Account != "a" {
		t.Errorf("its own model: %+v", b)
	}
	s.kinds()
	// Fifty minutes on, a request that is no message keeps it; an hour
	// and four minutes after that it still lives; at an hour and six it
	// has lapsed.
	s.now = s.now.Add(50 * time.Minute)
	if got := s.Ask(Asked{Session: "one", Agent: "desk", Actual: "a"}); got != "a" {
		t.Errorf("a request that is no message: %s", got)
	}
	s.now = s.now.Add(64 * time.Minute)
	s.Sweep()
	if _, ok := s.Bound("one"); !ok || s.kinds() != "" {
		t.Error("lapsed within the hour and its margin")
	}
	s.now = s.now.Add(66 * time.Minute)
	s.Sweep()
	if _, ok := s.Bound("one"); ok || s.kinds() != "lapsed one a>" {
		t.Error("not lapsed")
	}
	s.read("a", standingOf(0.9, 0.1, s.now.Add(24*time.Hour), true, nil))
	if got := s.main("one", "claude-fable-5-2", "a"); got != "b" || s.kinds() != "placed one >b" {
		t.Errorf("placed anew: %s", got)
	}
	// A hold above a binding: nothing is moved or placed, and it is kept.
	if got := s.Ask(Asked{Session: "one", Agent: "desk", Model: "claude-fable-5-2", Message: true, Hour: true, Actual: "a", Held: true}); got != Unbound {
		t.Errorf("held: %s", got)
	}
	if b, ok := s.Bound("one"); !ok || b.Account != "b" {
		t.Errorf("the binding under a hold: %+v, %v", b, ok)
	}
	// Bounded: the one longest silent goes.
	s.Most = 3
	for i := 0; i < 6; i++ {
		s.now = s.now.Add(time.Second)
		s.main(fmt.Sprintf("many-%d", i), "m", "a")
	}
	if _, ok := s.Bound("many-5"); !ok || len(s.byID) != 3 {
		t.Errorf("%d bindings kept", len(s.byID))
	}
}

// TestR10BindingsSurviveTheMeter: the table, the rests and what was told
// since are taken up by a meter that starts; what has lapsed or is over
// by then is not. What went where is tallied by where it would have gone.
func TestR10BindingsSurviveTheMeter(t *testing.T) {
	s := newShadow("a", "b")
	s.read("a", standingOf(0.1, 0.1, s.now.Add(24*time.Hour), true, nil))
	s.read("b", standingOf(0.1, 0.1, s.now.Add(48*time.Hour), true, nil))
	s.main("old", "m", "a")
	s.now = s.now.Add(30 * time.Minute)
	s.main("one", "m", "a")
	s.Counted("one", "m", "a", "a", map[string]int64{"input_tokens": 10, "cache_read_input_tokens": 20000, "output_tokens": 5})
	s.Counted("one", "m", "a", "a", map[string]int64{"input_tokens": 10, "cache_creation_input_tokens": 500, "cache_read_input_tokens": 20000})
	s.Counted("", "m", Unbound, "a", map[string]int64{"input_tokens": 7})
	table, changed := s.Table()
	if !changed || len(table.Bindings) != 2 || table.Bindings[1].Prefix != 20500 {
		t.Fatalf("the table: %+v", table)
	}
	if _, again := s.Table(); again {
		t.Error("changed with nothing done")
	}
	tally := s.TakeTally()
	if len(tally) != 2 || tally[0].Would != Unbound || tally[0].Requests != 1 || tally[1].Would != "a" || tally[1].Actual != "a" || tally[1].Requests != 2 ||
		tally[1].Tokens["cache_read_input_tokens"] != 40000 || len(s.TakeTally()) != 0 {
		t.Errorf("the tally: %+v", tally)
	}
	// Since the table was kept: a refusal moved one, and a session came.
	s.kinds()
	s.Answered(Answered{Session: "one", Model: "m", Actual: "a", Status: 429, Info: info(t, fiveHourRefused), Said: true})
	s.main("late", "m", "a")
	since := append([]Would(nil), s.told...)
	if len(since) != 3 || since[0].Kind != "rested" || since[0].From != "a" || since[1].Kind != "moved" || since[1].CacheTokens != 20500 || since[1].Standing == nil {
		t.Fatalf("told since: %+v", since)
	}
	b, _ := json.Marshal(table)
	var kept BindingTable
	if err := json.Unmarshal(b, &kept); err != nil {
		t.Fatal(err)
	}
	next := newShadow("a", "b")
	next.now = s.now.Add(40 * time.Minute) // "old" has lapsed by now, the others not
	next.Restore(&kept, since)
	if _, ok := next.Bound("old"); ok {
		t.Error("a binding that had lapsed was taken up")
	}
	for id, account := range map[string]string{"one": "b", "late": "b"} {
		if b, ok := next.Bound(id); !ok || b.Account != account {
			t.Errorf("%s: %+v, %v", id, b, ok)
		}
	}
	// The rest is taken up too: a is not placed on until its reset.
	next.read("b", standingOf(0.1, 0.1, next.now.Add(48*time.Hour), true, nil))
	if got := next.main("new", "m", "a"); got != "b" {
		t.Errorf("placed on the account that rests: %s", got)
	}
	if got := next.main("one", "m", "a"); got != "b" || next.kinds() != "placed new >b" {
		t.Errorf("the binding taken up: %s", got)
	}
}
