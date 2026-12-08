package meter

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// answer gives an account a reading of a model's answer, with that
// model's own limit ending at its own time.
func (s *shadow) answer(account, model string, li LimitInfo) {
	s.Answered(Answered{Model: model, Actual: account, Status: 200, Info: li, Said: true, Sent: s.Sent()})
}

func withOwn(li LimitInfo, used float64, ends time.Time) LimitInfo {
	li.Windows["seven_day_overage_included"] = Window{Utilization: used, ResetsAt: ends.Unix(), Status: "allowed"}
	return li
}

// TestR7ASessionGoesWhereRoomExpiresSoonest: with the soonest-reset rule
// (ADR 0109), a new session goes to the account whose room
// for its model expires soonest, whatever window the account has: an
// account whose answers carry no five-hour window (its plan changed) is
// not put last. The model's own limit, where it ends before the week,
// is the deadline for that model's sessions alone. The five-hour rule
// still puts accounts with a five-hour window first.
func TestR7ASessionGoesWhereRoomExpiresSoonest(t *testing.T) {
	s := newShadow("a", "b", "c")
	week := s.now.Add(100 * time.Hour)
	s.read("a", standingOf(0.1, 0.3, week, true, nil))                   // a five-hour window, its week in 100h
	s.read("b", standingOf(0, 0.5, s.now.Add(30*time.Hour), false, nil)) // none, its week in 30h
	// c: its week in 120h, the model big's own limit in 20h.
	s.answer("c", "big", withOwn(standingOf(0, 0.2, week.Add(20*time.Hour), true, nil), 0.4, s.now.Add(20*time.Hour)))

	if got := s.candidates("", "", "small", "", s.now); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("five-hour first: %v", got)
	}
	s.Rule = RuleSoonestReset
	for model, want := range map[string][]string{"small": {"b", "a", "c"}, "big": {"c", "b", "a"}, "": {"b", "a", "c"}} {
		if got := s.candidates("", "", model, "", s.now); !slices.Equal(got, want) {
			t.Errorf("soonest reset, a session of %q: %v, want %v", model, got, want)
		}
	}
	if to, why := s.place("", "", "small", s.now, false); to != "b" || !strings.Contains(why, "no five-hour window") {
		t.Errorf("placed on %s: %s", to, why)
	}
	// The order the installation names still comes first.
	s.Order = []string{"a"}
	if got := s.candidates("", "", "big", "", s.now); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("named first: %v", got)
	}
}

// TestR7RoomIsJudgedAsBeforeUnderTheSoonestReset: the rule changes only
// the order. An account whose room expires first but whose five-hour
// window is at its ceiling, whose week is full, or whose model's own
// limit is spent, takes no new session; an account never read comes
// after every one read; when none has room, the fallback is as before.
func TestR7RoomIsJudgedAsBeforeUnderTheSoonestReset(t *testing.T) {
	s := newShadow("a", "b", "c", "d")
	s.Rule = RuleSoonestReset
	s.read("a", standingOf(0.86, 0.2, s.now.Add(10*time.Hour), true, nil)) // five-hour at its ceiling
	s.read("b", standingOf(0, 0.98, s.now.Add(20*time.Hour), false, nil))  // its week full
	s.answer("c", "big", standingOf(0, 0.3, s.now.Add(30*time.Hour), true, map[string]float64{"seven_day_big": 0.97}))
	// d was never read.
	if to, _ := s.place("", "", "small", s.now, false); to != "c" {
		t.Errorf("a session of small is placed on %s, want c", to)
	}
	if to, why := s.place("", "", "big", s.now, false); to != "d" || !strings.Contains(why, "not known") {
		t.Errorf("a session of big, its own limit spent on c: %s (%s)", to, why)
	}
	if p := s.Placement(); p.To != "c" || !slices.Equal(p.May, []string{"c", "d"}) || !slices.Equal(p.MayOf["big"], []string{"d"}) {
		t.Errorf("what the queue is told: %+v", p)
	}
	// None with room, all read: the first in the order that does not rest.
	s.read("c", standingOf(0.9, 0.3, s.now.Add(30*time.Hour), true, nil))
	s.read("d", standingOf(0, 0.99, s.now.Add(5*time.Hour), false, nil))
	if to, why := s.place("", "", "small", s.now, false); to != "d" || !strings.Contains(why, "first in the order that does not rest") {
		t.Errorf("with no room anywhere: %s (%s)", to, why)
	}
}

// TestR7ResetsWithinTheHourGoByRoom: two accounts whose room expires
// within an hour of each other are taken for the same deadline, and the
// one with more of that window left comes first, then by name. A
// mid-week reset (the account's week emptied, its reset unchanged) moves
// it only among such equals; a week whose reset has passed since its
// reading counts from the next one.
func TestR7ResetsWithinTheHourGoByRoom(t *testing.T) {
	s := newShadow("a", "b", "c")
	s.Rule = RuleSoonestReset
	sunday := s.now.Add(46 * time.Hour)
	s.read("a", standingOf(0, 0.6, sunday.Add(30*time.Minute), true, nil))
	s.read("b", standingOf(0, 0.4, sunday, false, nil))
	s.read("c", standingOf(0, 0.1, sunday.Add(5*time.Hour), true, nil))
	if got := s.candidates("", "", "", "", s.now); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Errorf("within the hour, more room first: %v", got)
	}
	// a's week is reset early: same deadline, now the most room.
	s.read("a", standingOf(0, 0, sunday.Add(30*time.Minute), true, nil))
	if got := s.candidates("", "", "", "", s.now); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("after a's mid-week reset: %v", got)
	}
	// Equal room: by name.
	s.read("b", standingOf(0, 0, sunday, false, nil))
	if got := s.candidates("", "", "", "", s.now); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("equal: %v", got)
	}
	// b's reading is older than its reset: its next week ends after the others'.
	s.now = sunday.Add(10 * time.Minute)
	if got := s.candidates("", "", "", "", s.now); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("b's week over since it was read: %v", got)
	}
}

// TestR7TheOtherRuleIsRecordedBesideEachPlacement: in shadow the
// five-hour rule places and the soonest-reset rule's choice is recorded
// beside it, deciding nothing; live, the other way about. Whether a
// resting account is tried is TestR7OnlyTheDecidingRuleTriesARestingAccount's.
func TestR7TheOtherRuleIsRecordedBesideEachPlacement(t *testing.T) {
	for _, c := range []struct {
		rule, shadow, to, other string
	}{
		{RuleFiveHourFirst, RuleSoonestReset, "a", "b"},
		{RuleSoonestReset, RuleFiveHourFirst, "b", "a"},
		{"", "", "a", ""},
	} {
		s := newShadow("a", "b")
		s.Rule, s.Shadow = c.rule, c.shadow
		s.read("a", standingOf(0.1, 0.3, s.now.Add(100*time.Hour), true, nil))
		s.read("b", standingOf(0, 0.5, s.now.Add(30*time.Hour), false, nil))
		s.told = nil
		if got := s.main("s1", "small", "a"); got != c.to {
			t.Errorf("%q: a session went to %s, want %s", c.rule, got, c.to)
		}
		if len(s.told) != 1 {
			t.Fatalf("%q: told %+v", c.rule, s.told)
		}
		w := s.told[0]
		want := c.rule
		if want == "" {
			want = RuleFiveHourFirst
		}
		if w.Kind != "placed" || w.To != c.to || w.Rule != want || w.OtherRule != c.shadow || w.OtherTo != c.other {
			t.Errorf("%q: recorded %+v", c.rule, w)
		}
		if c.other != "" && !strings.Contains(w.OtherWhy, "account "+c.other) {
			t.Errorf("%q: the other rule's reason: %q", c.rule, w.OtherWhy)
		}
	}
}

// TestR7OnlyTheDecidingRuleTriesARestingAccount: live, an account that
// rests is asked once an hour whether it still does, by the rule that
// places; the other rule, asked only where it would go, tries none. A
// placement that is such a try is no rule's choice, and nothing of the
// other rule is set beside it (ADR 0109).
func TestR7OnlyTheDecidingRuleTriesARestingAccount(t *testing.T) {
	for _, c := range []struct {
		rule, shadow, to, other string
	}{
		// a comes first by the five-hour rule, b (resting) by the soonest reset.
		{RuleFiveHourFirst, RuleSoonestReset, "a", "a"},
		{RuleSoonestReset, RuleFiveHourFirst, "b", ""},
	} {
		s := newShadow("a", "b")
		s.Live, s.Rule, s.Shadow = true, c.rule, c.shadow
		s.read("a", standingOf(0.1, 0.3, s.now.Add(100*time.Hour), true, nil))
		s.read("b", standingOf(0, 0.5, s.now.Add(30*time.Hour), false, nil))
		refused := LimitInfo{Status: "rejected", RateLimitType: "seven_day", Windows: map[string]Window{"seven_day": {Status: "rejected", Utilization: 1, ResetsAt: s.now.Add(30 * time.Hour).Unix()}}}
		s.Answered(Answered{Model: "small", Actual: "b", Status: 429, Info: refused, Said: true})
		s.now = s.now.Add(61 * time.Minute)
		s.told = nil
		got := s.Ask(Asked{Session: "s1", Agent: "desk", Model: "small", Message: true, Hour: true, Actual: "a", Kept: true})
		var w Would
		for _, x := range s.told {
			if x.Kind == "placed" {
				w = x
			}
		}
		if got != c.to || w.To != c.to {
			t.Errorf("%s: placed on %s (%+v), want %s", c.rule, got, w, c.to)
		}
		if w.OtherTo != c.other || (c.other == "") != (w.OtherRule == "") {
			t.Errorf("%s: the other rule recorded as %q to %q, want to %q", c.rule, w.OtherRule, w.OtherTo, c.other)
		}
		tried := len(s.tried["b"]) > 0
		if tried != (c.to == "b") {
			t.Errorf("%s: b tried %v: %v", c.rule, tried, s.tried)
		}
	}
}

// TestR7AChainOfNearDeadlinesIsOrderedTheSameWhateverTheNames: deadlines
// each within an hour of the next but not of the first are grouped from
// the first: the first two tie (more room first), the third, 70 minutes
// after the first, comes after both, whatever the accounts are called.
func TestR7AChainOfNearDeadlinesIsOrderedTheSameWhateverTheNames(t *testing.T) {
	for _, names := range [][3]string{{"x", "y", "z"}, {"z", "y", "x"}, {"z", "x", "y"}, {"y", "z", "x"}} {
		s := newShadow(names[0], names[1], names[2])
		s.Rule = RuleSoonestReset
		s.read("x", standingOf(0, 0.9, s.now.Add(10*time.Hour), false, nil))
		s.read("y", standingOf(0, 0.5, s.now.Add(10*time.Hour+30*time.Minute), false, nil))
		s.read("z", standingOf(0, 0.1, s.now.Add(11*time.Hour+10*time.Minute), false, nil))
		if got := s.candidates("", "", "", "", s.now); !slices.Equal(got, []string{"y", "x", "z"}) {
			t.Errorf("names %v: %v, want [y x z]", names, got)
		}
		if to, _ := s.place("", "", "", s.now, false); to != "y" {
			t.Errorf("names %v: placed on %s, want y", names, to)
		}
	}
}
