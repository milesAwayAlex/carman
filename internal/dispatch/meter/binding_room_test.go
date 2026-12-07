package meter

import (
	"slices"
	"testing"
	"time"
)

// TestR7EveryAccountASessionMayGoToIsSaid: beside where a new session is
// placed, the meter says every account it may be placed on (ADR
// 0108): those that do not rest and have room by place's own
// rule, in its order, then those never read; the first is the one place
// chooses, and a model whose own limit is spent on one account has a
// list without it. The queue and the admission rule judge these.
func TestR7EveryAccountASessionMayGoToIsSaid(t *testing.T) {
	s := newShadow("a", "b", "c", "d", "e")
	s.Order, s.Live, s.Wait = []string{"a"}, true, true
	if p := s.Placement(); p.To != "" || p.May != nil {
		t.Errorf("before the kept table is taken up: %+v", p)
	}
	s.Restore(nil, nil)
	week := s.now.Add(80 * time.Hour)
	s.read("a", standingOf(0.1, 0.39, week, true, nil))
	s.read("b", standingOf(0, 0, week.Add(24*time.Hour), false, nil))
	s.Answered(Answered{Model: "big", Actual: "c", Status: 200, Info: standingOf(0, 0, week.Add(-24*time.Hour), true, map[string]float64{"seven_day_big": 0.98}), Said: true, Sent: s.Sent()})
	s.read("d", standingOf(0, 0.99, week, false, nil)) // its week spent: no room
	p := s.Placement()
	// a first (named), then c (a five-hour window), then b; d has no room;
	// e was never read and comes last.
	if p.To != "a" || !slices.Equal(p.May, []string{"a", "c", "b", "e"}) {
		t.Errorf("placement: %+v", p)
	}
	if p.NoRoom != nil {
		t.Errorf("no room said while there is: %v", p.NoRoom)
	}
	if !slices.Equal(p.MayOf["big"], []string{"a", "b", "e"}) || len(p.MayOf) != 1 {
		t.Errorf("a model whose own limit is spent on c: %v", p.MayOf)
	}
	// Each list's first is where place puts a new session of that model.
	for _, m := range []string{"", "big"} {
		may := p.May
		if l, ok := p.MayOf[m]; ok {
			may = l
		}
		if to, _ := s.place("", "", m, s.now, false); to != may[0] {
			t.Errorf("a session of %q is placed on %s, the list being %v", m, to, may)
		}
	}
	// No account has room: the one place falls back to, alone.
	for _, n := range []string{"a", "b", "c", "e"} {
		s.read(n, standingOf(0.9, 0.99, week, true, nil))
	}
	if p := s.Placement(); len(p.May) != 1 || p.May[0] != p.To || !slices.Contains(p.NoRoom, "") || !slices.Contains(p.NoRoom, "big") {
		t.Errorf("no account with room: %+v", p)
	}
}
