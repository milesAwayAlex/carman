package meter

import (
	"strings"
	"testing"
	"time"
)

// The re-review of the line (ADR new-leave-at-the-line): what a session
// was asked or told once is of the account it was on, not of every
// account whose reset is near; and a destination's room for a model is
// known by that model's own reading, not by the account's.

// lineReset is weekAtLine with the week's reset given.
func lineReset(reset string) string {
	return strings.ReplaceAll(weekAtLine, `"resetsAt":1796407200`, `"resetsAt":`+reset)
}

// answers is an account's answer to a session's request, with the standing given.
func (s *shadow) answers(t *testing.T, account, session, model, raw string) {
	s.Answered(Answered{Session: session, Agent: "desk", Model: model, Actual: account, Status: 200, Info: info(t, raw), Said: true, Sent: s.now.Add(-time.Second)})
}

// TestR10AnotherAccountsLineIsAskedAndToldAgain: a large session asked to
// compact at a's line, compacted and moved to b, is asked to compact again
// at b's line, whose reset is half an hour from a's: it is another
// account's limit, not the one it was asked for. So for one told that it
// stays at a's line: moved to b, it is told it stays at b's line.
func TestR10AnotherAccountsLineIsAskedAndToldAgain(t *testing.T) {
	s := newShadow("a", "b", "c")
	s.Order, s.Live, s.Compact, s.LeaveFull = []string{"a", "b"}, true, true, true
	s.CanCompact = func(_, agent string) bool { return agent == "desk" }
	s.now = time.Date(2026, 12, 3, 18, 9, 12, 0, time.UTC)
	s.read("a", info(t, roomBefore))
	s.read("b", info(t, otherRoom))
	s.read("c", info(t, otherRoom))
	s.asks("large", "desk", lineFable, 221000)
	s.kinds()
	s.now = s.now.Add(10 * time.Minute)
	s.at(t, "large", lineFable, lineReset("1796407200"))
	if got := s.kinds(); got != "full  a>; leaving large a>" {
		t.Fatalf("a at its line: %s", got)
	}
	s.now = s.now.Add(40 * time.Second)
	s.Compacted("large", "done")
	if got := s.kinds(); got != "moved large a>b" {
		t.Fatalf("compacted: %s", got)
	}
	// Its prompt grows again on b, and b comes to its line, its reset
	// within the hour of a's.
	for i := int64(0); i < 4; i++ {
		s.now = s.now.Add(10 * time.Minute)
		if to := s.asks("large", "desk", lineFable, 200000+10000*i); to != "b" {
			t.Fatalf("after its move it goes out on %s", to)
		}
	}
	s.read("c", info(t, otherRoom))
	s.kinds()
	s.answers(t, "b", "large", lineFable, lineReset("1796409000"))
	if got := s.kinds(); got != "full  b>; leaving large b>" {
		t.Errorf("b at its line, its reset 30 minutes from a's: %s", got)
	}

	// Told that it stays: at a's line, then on b at b's.
	s = leavingFull(t)
	s.asks("small", "desk", lineFable, 60000)
	s.read("b", info(t, otherAtLine))
	s.kinds()
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "small", lineFable, lineReset("1796407200"))
	if got := s.kinds(); got != "full  a>; stays small a>" {
		t.Fatalf("a at its line, b too: %s", got)
	}
	s.read("b", info(t, otherRoom))
	s.Seed(Logged{})
	if got := s.kinds(); got != "moved small a>b" {
		t.Fatalf("b with room again: %s", got)
	}
	s.now = s.now.Add(10 * time.Minute)
	s.asks("small", "desk", lineFable, 61000)
	s.at(t, "x", lineFable, lineReset("1796407200")) // a at its line still
	s.kinds()
	s.answers(t, "b", "small", lineFable, lineReset("1796409000"))
	if got := s.kinds(); got != "full  b>; stays small b>" {
		t.Errorf("b at its line, a too, its reset 30 minutes from a's: %s", got)
	}
}

// TestR10ATableKeptByLimitAloneIsOfItsAccount: a table kept before what a
// session was asked was kept by account has the limit alone: it is taken
// as of the account the session is bound to, and the session is not asked
// again for that rest.
func TestR10ATableKeptByLimitAloneIsOfItsAccount(t *testing.T) {
	s := compacting(t)
	s.asks("large", "desk", lineFable, 221000)
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.over(t, "large", "desk", lineFable)
	s.asks("large", "desk", lineFable, 222000)
	table, _ := s.Table()
	for i := range table.Bindings {
		if b := &table.Bindings[i]; b.Session == "large" {
			if b.Asked["a five_hour"] == 0 {
				t.Fatalf("kept: %+v", b.Asked)
			}
			b.Asked, b.Leaving = map[string]int64{"five_hour": b.Asked["a five_hour"]}, nil
		}
	}
	var told []Would
	next := &Bindings{Names: s.Names, Order: []string{"a"}, Live: true, Compact: true, CanCompact: s.CanCompact, Now: s.Bindings.Now,
		Told: func(w Would) { told = append(told, w) }}
	next.Restore(&table, nil)
	next.Counted("large", lineFable, "a", "a", map[string]int64{"cache_read_input_tokens": 240000})
	next.Answered(Answered{Session: "large", Agent: "desk", Model: lineFable, Actual: "a", Status: 200, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	for _, w := range told {
		if w.Kind == "leaving" {
			t.Errorf("asked again for the same rest, after a table kept by limit alone: %+v", w)
		}
	}
}

// TestR10ASessionLeavesOnlyForAnAccountWhoseOwnLimitIsReadOfLate: b's
// own limit for Fable was read five hours ago, and since then b has
// answered only Haiku: b's week is read of late, its Fable limit not. A
// Fable session at a's own line for Fable does not leave for b, and says
// why once; one at a's week line does not either, b having an own limit
// for Fable. When b's own limit for Fable is read again, by an answer or
// by the log, they leave. Where b's own limit for the model was never
// read, a session at the model's own line does not leave for it either.
func TestR10ASessionLeavesOnlyForAnAccountWhoseOwnLimitIsReadOfLate(t *testing.T) {
	const ownRoom = `{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.18,"resetsAt":1796580000,"status":"allowed"},"seven_day_overage_included":{"utilization":0.5,"resetsAt":1796580000,"status":"allowed"}}}`
	ownHigh := strings.ReplaceAll(ownRoom, `"utilization":0.5`, `"utilization":0.96`)
	for _, line := range []string{"own", "week"} {
		s := leavingFull(t)
		s.answers(t, "b", "", lineFable, ownHigh)
		for i := int64(0); i < 10; i++ {
			s.now = s.now.Add(30 * time.Minute)
			s.asks("fable", "desk", lineFable, 60000+i)
		}
		s.answers(t, "b", "", lineHaiku, otherRoom) // the week, read of late
		s.now = s.now.Add(10 * time.Minute)
		s.kinds()
		raw := ownAtLine
		if line == "week" {
			raw = weekAtLine
		}
		s.at(t, "fable", lineFable, raw)
		if len(s.told) != 2 || s.told[1].Kind != "stays" ||
			!strings.Contains(s.told[1].Why, "account b's own limit for claude-fable-5-2 was last read 5h10m0s ago") {
			t.Fatalf("at the %s line, b's own limit read long ago: %s %+v", line, s.kinds(), s.told)
		}
		if got := s.kinds(); got != "full  a>; stays fable a>" {
			t.Errorf("at the %s line, b's own limit read long ago: %s", line, got)
		}
		s.Seed(Logged{})
		if got := s.kinds(); got != "" {
			t.Errorf("told again: %s", got)
		}
		if line == "own" {
			s.answers(t, "b", "", lineFable, ownRoom)
		} else {
			// By the log: b's own limit for Fable read a minute ago, its
			// week before the meter's own reading of it.
			s.Seed(Logged{Accounts: map[string]LoggedAccount{"b": {
				Stood:      Stood{At: s.now.Add(-time.Hour), SevenDay: Window{Utilization: 0.18, ResetsAt: 1796580000}},
				NoFiveHour: true,
				Own:        map[string]Window{lineFable: {Utilization: 0.5, ResetsAt: 1796580000}},
				OwnAt:      map[string]time.Time{lineFable: s.now.Add(-time.Minute)}}}})
		}
		s.Seed(Logged{})
		if got := s.kinds(); got != "moved fable a>b" {
			t.Errorf("at the %s line, b's own limit read again, with room: %s", line, got)
		}
	}

	// Never read for Fable: a session at Fable's own line stays.
	s := leavingFull(t) // b read by an answer of another model
	s.asks("fable", "desk", lineFable, 60000)
	s.now = s.now.Add(30 * time.Minute)
	s.kinds()
	s.at(t, "fable", lineFable, ownAtLine)
	told := s.told
	if got := s.kinds(); got != "full  a>; stays fable a>" || !strings.Contains(told[1].Why, "account b's own limit for claude-fable-5-2 was never read") {
		t.Errorf("b's own limit never read: %s %+v", got, told)
	}
}

// TestR10ALineThatComesBackIsAskedAgain: a session asked to compact at
// the line, whose account is under its line again before it compacted, is
// asked again when the line comes back with the same reset: it was not
// compacted. And a session kept at the line to be compacted whose agent is
// then held to an account by name stops waiting at the next look, not at
// its next request.
func TestR10ALineThatComesBackIsAskedAgain(t *testing.T) {
	s := leavingFull(t)
	s.asks("large", "desk", lineFable, 221000)
	s.kinds()
	s.now = s.now.Add(10 * time.Minute)
	s.at(t, "x", lineFable, weekAtLine)
	if got := s.kinds(); got != "full  a>; leaving large a>" {
		t.Fatalf("at the line: %s", got)
	}
	s.at(t, "x", lineFable, weekBelow)
	s.asks("large", "desk", lineFable, 222000)
	if got := s.kinds(); got != "stays large a>" {
		t.Fatalf("under its line again: %s", got)
	}
	s.now = s.now.Add(time.Minute)
	s.at(t, "x", lineFable, weekAtLine)
	if got := s.kinds(); got != "leaving large a>" {
		t.Errorf("the line back, the same reset: %s", got)
	}

	held := map[string]bool{}
	heldBy(s, held)
	held["desk"] = true
	s.now = s.now.Add(15 * time.Second)
	s.Seed(Logged{})
	if got := s.kinds(); got != "stays large a>" {
		t.Errorf("held while kept to be compacted, at the next look: %s", got)
	}
	if got := s.LeavingSessions(); len(got) != 0 {
		t.Errorf("held, still kept to be compacted: %v", got)
	}
}
