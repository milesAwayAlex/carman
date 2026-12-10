package meter

import (
	"strings"
	"testing"
	"time"
)

// Readings of account a near the end of its week: the week at its line
// (0.98), and, the week with room, a model's own weekly limit at its line
// (0.97). Neither is refused nor past a limit: every answer says allowed.
const (
	weekAtLine   = `{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":1796324400,"status":"allowed"},"seven_day":{"utilization":0.98,"resetsAt":1796407200,"status":"allowed_warning"}}}`
	weekBelow    = `{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":1796324400,"status":"allowed"},"seven_day":{"utilization":0.97,"resetsAt":1796407200,"status":"allowed_warning"}}}`
	ownAtLine    = `{"status":"allowed","rateLimitType":"seven_day_overage_included","unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":1796324400,"status":"allowed"},"seven_day":{"utilization":0.6,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0.97,"resetsAt":1796407200,"status":"allowed_warning"}}}`
	otherAtLine  = `{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.99,"resetsAt":1796580000,"status":"allowed_warning"}}}`
	lineFable    = "claude-fable-5-2"
	lineHaiku    = "claude-haiku-5-5"
	lineAnswerAt = 40 // minutes after the sessions were placed
)

// leavingFull is compacting (account a first, b with room, desk's sessions
// can be asked) with an account at its line used up for its sessions.
func leavingFull(t *testing.T) *shadow {
	t.Helper()
	s := compacting(t)
	s.LeaveFull = true
	return s
}

// at is account a's answer to a session, with the standing given.
func (s *shadow) at(t *testing.T, session, model, raw string) {
	s.Answered(Answered{Session: session, Agent: "desk", Model: model, Actual: "a", Status: 200, Info: info(t, raw), Said: true, Sent: s.now.Add(-time.Second)})
}

// TestR10AnAccountAtItsLineIsLeftAsOnePastALimit: with LeaveFull, a reading
// that shows an account's week at its line (Full, 0.98) makes it used up
// for the sessions bound to it as well as for new ones: they leave it as
// they leave an account past a limit and answered on extra usage. A large
// session that can be asked stays to be compacted (told as leaving, at the
// line) and moves when it has; a small one, and one that cannot be asked,
// move at once. The account is told once, with how many sessions it binds.
// Nothing rests: the API has refused nothing.
func TestR10AnAccountAtItsLineIsLeftAsOnePastALimit(t *testing.T) {
	s := leavingFull(t)
	for _, c := range []struct {
		id, agent string
		prompt    int64
	}{{"large", "desk", 221000}, {"small", "desk", 60000}, {"job", "dreamer", 221000}} {
		if to := s.asks(c.id, c.agent, lineFable, c.prompt); to != "a" {
			t.Fatalf("%s placed on %s", c.id, to)
		}
	}
	s.kinds()
	// Under the line: nothing.
	s.now = s.now.Add(10 * time.Minute)
	s.at(t, "large", lineFable, weekBelow)
	if got := s.kinds(); got != "" {
		t.Fatalf("a week under its line: %s", got)
	}
	s.now = time.Date(2026, 12, 3, 18, 9+lineAnswerAt, 3, 0, time.UTC)
	s.at(t, "large", lineFable, weekAtLine)
	if len(s.told) != 4 {
		t.Fatalf("at the line: %s", s.kinds())
	}
	full, leaving := s.told[0], s.told[2]
	if full.Kind != "full" || full.From != "a" || !full.Line || full.Limit != "seven_day" || full.Until != 1796407200 || full.Bound == nil || *full.Bound != 3 ||
		!strings.Contains(full.Why, "account a's week at 98%, its line 98%") {
		t.Errorf("the account at its line: %+v", full)
	}
	if leaving.Kind != "leaving" || leaving.Session != "large" || !leaving.Line || leaving.Over || leaving.AskBy == nil ||
		!strings.Contains(leaving.Why, "account a is at its line for claude-fable-5-2 (week at 98%, its line 98%); the session's prompt is 221k tokens, so it stays to be compacted") {
		t.Errorf("a large session at the line: %+v", leaving)
	}
	for _, w := range []Would{s.told[1], s.told[3]} {
		if w.Kind != "moved" || w.To != "b" || !w.Line || w.Over || !strings.Contains(w.Why, "account a is at its line for claude-fable-5-2 (week at 98%, its line 98%)") {
			t.Errorf("a session that cannot be compacted, or need not be: %+v", w)
		}
	}
	if got := s.kinds(); got != "full  a>; moved job a>b; leaving large a>; moved small a>b" {
		t.Errorf("told: %s", got)
	}
	if tab, _ := s.Table(); len(tab.Rests) != 0 || tab.Lines["a"]["seven_day"] != 1796407200 {
		t.Errorf("an account at its line rests (the API refused nothing), or the line is not kept: %+v %+v", tab.Rests, tab.Lines)
	}
	// Its turn goes on there; a new session goes elsewhere.
	if to := s.asks("large", "desk", lineFable, 222000); to != "a" {
		t.Errorf("while it is to be compacted its request goes out on %s", to)
	}
	if to := s.asks("new", "desk", lineFable, 20000); to != "b" {
		t.Errorf("a new session is placed on %s", to)
	}
	s.kinds()
	// Its harness has compacted: it moves, small.
	s.now = s.now.Add(40 * time.Second)
	s.Compacted("large", "done")
	if len(s.told) != 1 || s.told[0].Kind != "moved" || s.told[0].To != "b" || !s.told[0].Line || !strings.Contains(s.told[0].Compacted, "compacted first: its prompt was 221k tokens") {
		t.Fatalf("compacted at the line: %+v", s.told)
	}
	s.kinds()
	if to := s.asks("large", "desk", lineFable, 25000); to != "b" {
		t.Errorf("after compacting it goes out on %s", to)
	}
	// Told once: the next reading at the line says nothing more.
	s.at(t, "x", lineFable, weekAtLine)
	if got := s.kinds(); got != "" {
		t.Errorf("the same line again: %s", got)
	}
}

// TestR10AtTheLineWithNowhereToGoASessionStays: no other account has room
// by its reading (b's week is at its line too): the sessions stay, each is
// told once, and a large one is not asked to compact for nothing. When
// another account has room again they leave at the next reading.
func TestR10AtTheLineWithNowhereToGoASessionStays(t *testing.T) {
	s := leavingFull(t)
	s.asks("large", "desk", lineFable, 221000)
	s.asks("small", "desk", lineFable, 60000)
	s.read("b", info(t, otherAtLine))
	if got := s.kinds(); got != "placed large >a; placed small >a; full  b>" {
		t.Fatalf("b at its line, nobody on it: %s", got)
	}
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "large", lineFable, weekAtLine)
	if len(s.told) != 3 || s.told[1].Kind != "stays" || s.told[2].Kind != "stays" || !s.told[1].Line ||
		!strings.Contains(s.told[1].Why, "no other account has room for claude-fable-5-2 by its reading: it stays on account a, and leaves when one has") {
		t.Fatalf("nowhere to go: %+v", s.told)
	}
	if got := s.kinds(); got != "full  a>; stays large a>; stays small a>" {
		t.Errorf("told: %s", got)
	}
	// Its requests go out there, and nothing more is said.
	for i := 0; i < 3; i++ {
		if to := s.asks("large", "desk", lineFable, 222000); to != "a" {
			t.Errorf("with nowhere to go it goes out on %s", to)
		}
		s.Seed(Logged{})
	}
	if got := s.kinds(); got != "" {
		t.Errorf("told again: %s", got)
	}
	// b has room again (a reading of the log's): at the next look they leave.
	s.Seed(Logged{Accounts: map[string]LoggedAccount{"b": {Stood: Stood{At: s.now, SevenDay: Window{Utilization: 0.2, ResetsAt: 1796580000}}, NoFiveHour: true}}})
	if got := s.kinds(); got != "leaving large a>; moved small a>b" {
		t.Errorf("room again: %s", got)
	}
}

// TestR10AModelsOwnWeekAtItsLine: a model's own weekly limit at its line
// (OwnFull, 0.97) is used up for that model's sessions: they leave, and a
// session of another model stays. A new session of that model goes
// elsewhere, of another model there.
func TestR10AModelsOwnWeekAtItsLine(t *testing.T) {
	s := leavingFull(t)
	// b's own limit for the model is read: where a session leaves for it,
	// its room depends on that one.
	s.Answered(Answered{Model: lineFable, Actual: "b", Status: 200, Info: info(t, otherRoom), Said: true})
	s.asks("fable", "desk", lineFable, 50000)
	s.asks("haiku", "desk", lineHaiku, 50000)
	s.kinds()
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "fable", lineFable, ownAtLine)
	if len(s.told) != 2 || s.told[0].Kind != "full" || s.told[0].Limit != "own/"+lineFable || s.told[0].Model != lineFable || *s.told[0].Bound != 1 ||
		!strings.Contains(s.told[0].Why, "claude-fable-5-2's own weekly limit at 97%, its line 97%") {
		t.Fatalf("a model's own limit at its line: %+v", s.told)
	}
	if got := s.kinds(); got != "full  a>; moved fable a>b" {
		t.Errorf("told: %s", got)
	}
	if to := s.asks("haiku", "desk", lineHaiku, 51000); to != "a" {
		t.Errorf("a session of another model goes out on %s", to)
	}
	if to := s.asks("new-fable", "desk", lineFable, 1000); to != "b" {
		t.Errorf("a new session of the model is placed on %s", to)
	}
	if to := s.asks("new-haiku", "desk", lineHaiku, 1000); to != "a" {
		t.Errorf("a new session of another model is placed on %s", to)
	}
	if got := s.kinds(); got != "placed new-fable >b; placed new-haiku >a" {
		t.Errorf("told: %s", got)
	}
	// A session of an agent held to an account by name (above the
	// bindings) is not moved by a reading while the hold lasts.
	s.HeldFor = func(agent string) bool { return agent == "keeper" }
	s.asks("held", "keeper", lineFable, 50000)
	s.kinds()
	s.Ask(Asked{Session: "held", Agent: "keeper", Model: lineFable, Message: true, Held: true, Actual: "a"})
	s.Gather("a", s.now) // and everybody comes to a
	s.kinds()
	s.at(t, "x", lineFable, ownAtLine)
	if got := s.kinds(); got != "moved fable a>b; moved new-fable a>b" {
		t.Errorf("brought back to a by a hold, with one session held there: %s", got)
	}
}

// TestR10TheLinesAreTheInstallations: Full and OwnFull are values (0.98
// and 0.97 when not set): with the week's line at 0.99 a week at 98% is
// not at it, and with LeaveFull off an account at its line takes no new
// session and its sessions stay, as before.
func TestR10TheLinesAreTheInstallations(t *testing.T) {
	s := leavingFull(t)
	s.Full = 0.99
	s.asks("small", "desk", lineFable, 60000)
	s.kinds()
	s.at(t, "small", lineFable, weekAtLine)
	if got := s.kinds(); got != "" {
		t.Errorf("98%% with the line at 99%%: %s", got)
	}
	if to := s.asks("new", "desk", lineFable, 1000); to != "a" {
		t.Errorf("a new session under the line is placed on %s", to)
	}
	s = compacting(t)
	s.asks("small", "desk", lineFable, 60000)
	s.kinds()
	s.at(t, "small", lineFable, weekAtLine)
	if to := s.asks("small", "desk", lineFable, 61000); to != "a" {
		t.Errorf("without LeaveFull a session at the line goes out on %s", to)
	}
	if to := s.asks("new", "desk", lineFable, 1000); to != "b" {
		t.Errorf("without LeaveFull a new session is placed on %s", to)
	}
	if got := s.kinds(); got != "placed new >b" {
		t.Errorf("without LeaveFull: %s", got)
	}
}

// TestR10ALineEndsAtTheWeeksReset: a session kept at the line to be
// compacted stays, uncompacted, once the week has reset; and a meter that
// takes up the table after a move at the line makes no rest of it and
// does not tell the line again.
func TestR10ALineEndsAtTheWeeksReset(t *testing.T) {
	s := leavingFull(t)
	s.asks("large", "desk", lineFable, 221000)
	s.asks("small", "desk", lineFable, 60000)
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "large", lineFable, weekAtLine)
	var since []Would
	for _, w := range s.told {
		if w.Kind != "placed" {
			since = append(since, w)
		}
	}
	tab, _ := s.Table()
	s.kinds()
	// Another meter takes it up: the move at the line is no rest, and the
	// line is not told again.
	o := leavingFull(t)
	o.now = s.now
	o.Restore(&tab, since)
	o.at(t, "large", lineFable, weekAtLine)
	if got := o.kinds(); got != "" {
		t.Errorf("taken up, the line told again: %s", got)
	}
	if b, _ := o.Bound("small"); b.Account != "b" {
		t.Errorf("taken up, the small session is on %q", b.Account)
	}
	if b, _ := o.Bound("large"); b.Leaving == nil || !b.Leaving.Line {
		t.Errorf("taken up, the large session is not kept at the line: %+v", b.Leaving)
	}
	if o2, _ := o.Table(); len(o2.Rests) != 0 {
		t.Errorf("taken up, account a rests: %+v", o2.Rests)
	}
	// The week resets (a week that ends at 19:00): nothing to leave.
	s = leavingFull(t)
	s.asks("large", "desk", lineFable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 39, 0, 0, time.UTC)
	s.at(t, "large", lineFable, strings.ReplaceAll(weekAtLine, `"resetsAt":1796407200`, `"resetsAt":1796324400`))
	if got := s.kinds(); !strings.HasSuffix(got, "full  a>; leaving large a>") {
		t.Fatalf("not leaving: %s", got)
	}
	s.now = time.Date(2026, 12, 3, 18, 45, 0, 0, time.UTC)
	if to := s.asks("large", "desk", lineFable, 222000); to != "a" || s.kinds() != "" {
		t.Errorf("before the reset it goes out on %s", to)
	}
	s.now = time.Date(2026, 12, 3, 19, 0, 30, 0, time.UTC)
	if to := s.asks("large", "desk", lineFable, 222000); to != "a" {
		t.Errorf("after the reset it goes out on %s", to)
	}
	if len(s.told) != 1 || s.told[0].Kind != "stays" || !strings.Contains(s.told[0].Why, "account a is under its line again") || !strings.HasPrefix(s.told[0].Compacted, "not compacted") {
		t.Errorf("after the reset: %+v", s.told)
	}
}
