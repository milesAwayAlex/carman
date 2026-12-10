package meter

import (
	"strings"
	"testing"
	"time"
)

// The review of the line (ADR new-leave-at-the-line): a hold by name that
// the bindings learn of other than by the session's own request, a reset
// that moves by seconds between readings, the prompt's cache outside a
// request, an account whose room is known only by an old reading, and a
// limit the account already rests for.

// heldBy gives bindings the proxy's word on which agents an account is
// held for by name (Accounts.HeldFor), as the agents the map says.
func heldBy(s *shadow, held map[string]bool) {
	s.HeldFor = func(agent string) bool { return held[agent] }
}

// lineSince is what was told, but the placements: what a meter that
// takes up the table reads in the log after it.
func lineSince(told []Would) []Would {
	var since []Would
	for _, w := range told {
		if w.Kind != "placed" {
			since = append(since, w)
		}
	}
	return since
}

// TestR10AnAgentHeldByNameStaysAtTheLine: the sessions of an agent an
// account is held for by name (account hold --for) are above the
// bindings: a reading at the line neither asks them to compact nor moves
// them, whether the hold came between their requests or the meter that
// saw their held requests has started again since. The account is still
// told to be at its line.
func TestR10AnAgentHeldByNameStaysAtTheLine(t *testing.T) {
	// The hold comes after their last request.
	s := leavingFull(t)
	held := map[string]bool{}
	heldBy(s, held)
	s.asks("large", "desk", lineFable, 221000)
	s.asks("small", "desk", lineFable, 60000)
	s.kinds()
	held["desk"] = true
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "x", lineFable, weekAtLine)
	if got := s.kinds(); got != "full  a>" {
		t.Errorf("held between its requests, at the line: %s", got)
	}
	for _, id := range []string{"large", "small"} {
		if b, _ := s.Bound(id); b.Account != "a" || b.Leaving != nil {
			t.Errorf("held between its requests, %s is on %s, leaving %+v", id, b.Account, b.Leaving)
		}
	}
	if got := s.LeavingSessions(); len(got) != 0 {
		t.Errorf("held between its requests, kept to be compacted: %v", got)
	}

	// Its requests were held, and the meter starts again.
	s = leavingFull(t)
	heldBy(s, held)
	s.asks("large", "desk", lineFable, 221000)
	s.now = s.now.Add(10 * time.Minute)
	if to := s.Ask(Asked{Session: "large", Agent: "desk", Model: lineFable, Message: true, Held: true, Actual: "a"}); to != Unbound {
		t.Fatalf("a held request goes out on %s", to)
	}
	tab, _ := s.Table()
	o := leavingFull(t)
	heldBy(o, held)
	o.now = s.now.Add(time.Minute)
	o.Restore(&tab, lineSince(s.told))
	o.kinds()
	o.at(t, "x", lineFable, weekAtLine)
	if got := o.kinds(); got != "full  a>" {
		t.Errorf("held, after a restart, at the line: %s", got)
	}
	if b, _ := o.Bound("large"); b.Account != "a" || b.Leaving != nil {
		t.Errorf("held, after a restart, the session is on %s, leaving %+v", b.Account, b.Leaving)
	}
}

// TestR10AHeldRequestEndsALeaveAtTheLine: a session kept at the line to be
// compacted whose agent is then held by name stays: its first held
// request ends the leave (told as stays, not compacted, so that the
// dispatcher stops waiting for it), and its compaction is not waited for
// while its requests go to the held account. Once the hold is gone it is
// at the line as any session, and is asked again.
func TestR10AHeldRequestEndsALeaveAtTheLine(t *testing.T) {
	s := leavingFull(t)
	held := map[string]bool{}
	heldBy(s, held)
	s.asks("large", "desk", lineFable, 221000)
	s.kinds()
	s.now = s.now.Add(30 * time.Minute)
	s.at(t, "large", lineFable, weekAtLine)
	if got := s.kinds(); got != "full  a>; leaving large a>" {
		t.Fatalf("at the line: %s", got)
	}
	held["desk"] = true
	s.now = s.now.Add(20 * time.Second)
	if to := s.Ask(Asked{Session: "large", Agent: "desk", Model: lineFable, Message: true, Held: true, Actual: "a"}); to != Unbound {
		t.Fatalf("a held request goes out on %s", to)
	}
	if len(s.told) != 1 || s.told[0].Kind != "stays" || !s.told[0].Line || !strings.HasPrefix(s.told[0].Compacted, "not compacted: its agent is held to an account by name") {
		t.Fatalf("held while kept to be compacted: %+v", s.told)
	}
	s.kinds()
	if got := s.LeavingSessions(); len(got) != 0 {
		t.Errorf("held, still kept to be compacted: %v", got)
	}
	// Its compaction, typed before the hold, does not move it while held.
	s.Compacted("large", "done")
	if b, _ := s.Bound("large"); b.Account != "a" || s.kinds() != "" {
		t.Errorf("held, compacted, it is moved to %s", b.Account)
	}
	// The hold is gone: it is asked again.
	held["desk"] = false
	s.now = s.now.Add(time.Minute)
	if to := s.asks("large", "desk", lineFable, 222000); to != "a" {
		t.Errorf("the hold gone, it goes out on %s", to)
	}
	if got := s.kinds(); got != "leaving large a>" {
		t.Errorf("the hold gone: %s", got)
	}
}

// TestR10AResetThatMovesBySecondsIsTheSameLine: the reset a reading gives
// moves by a second or a minute between answers; the line is still the
// same one, told once, and a session that has nowhere to go is told once
// that it stays, by this meter and by one that takes up its table.
func TestR10AResetThatMovesBySecondsIsTheSameLine(t *testing.T) {
	s := leavingFull(t)
	s.asks("small", "desk", lineFable, 60000)
	s.read("b", info(t, otherAtLine))
	s.kinds()
	s.now = s.now.Add(30 * time.Minute)
	reading := func(reset string) string {
		return strings.ReplaceAll(weekAtLine, `"resetsAt":1796407200`, `"resetsAt":`+reset)
	}
	for i, reset := range []string{"1796407200", "1796407201", "1796407200", "1796407260"} {
		s.at(t, "small", lineFable, reading(reset))
		want := ""
		if i == 0 {
			want = "full  a>; stays small a>"
		}
		if got := s.kinds(); got != want {
			t.Errorf("a reset of %s: %s", reset, got)
		}
		s.now = s.now.Add(time.Minute)
	}
	tab, _ := s.Table()
	o := leavingFull(t)
	o.now = s.now
	o.Restore(&tab, nil)
	o.kinds()
	o.at(t, "x", lineFable, reading("1796407203"))
	if got := o.kinds(); strings.Contains(got, "full") {
		t.Errorf("taken up, a reset seconds apart told again: %s", got)
	}
	// A week later is another line.
	s.now = s.now.Add(time.Minute)
	s.at(t, "small", lineFable, reading("1797012000"))
	if got := s.kinds(); got != "full  a>; stays small a>" {
		t.Errorf("the next week: %s", got)
	}
}

// TestR10OutsideARequestThePromptIsCachedFromItsLastRequest: a session
// asked to compact at the line by a reading (an answer's, a look at the
// log) wrote its prompt to the cache for the hour at its last request:
// it has until then, not until an hour after the request before.
func TestR10OutsideARequestThePromptIsCachedFromItsLastRequest(t *testing.T) {
	for _, gap := range []time.Duration{58 * time.Minute, 40 * time.Minute} {
		s := leavingFull(t)
		s.asks("large", "desk", lineFable, 221000)
		s.now = s.now.Add(gap)
		s.asks("large", "desk", lineFable, 222000)
		last := s.now
		s.kinds()
		s.now = s.now.Add(3 * time.Second)
		s.at(t, "large", lineFable, weekAtLine)
		var leaving *Would
		for i, w := range s.told {
			if w.Kind == "leaving" {
				leaving = &s.told[i]
			}
		}
		if leaving == nil || leaving.AskBy == nil || !leaving.AskBy.Equal(last.Add(55*time.Minute)) {
			t.Errorf("after a gap of %s: %s, ask by %v", gap, s.kinds(), leaving)
		}
	}
}

// TestR10ASessionLeavesOnlyForAnAccountReadOfLate: b had room by a reading
// three hours old, and nothing has read it since; a reading at the line of
// a does not send a's sessions there, nor ask one to compact for it. They
// stay, told once why; when b is read again and has room, they leave.
func TestR10ASessionLeavesOnlyForAnAccountReadOfLate(t *testing.T) {
	s := leavingFull(t) // b read at 18:09:12
	for i := int64(0); i <= 6; i++ {
		s.asks("large", "desk", lineFable, 221000+i)
		s.asks("small", "desk", lineFable, 60000+i)
		s.now = s.now.Add(30 * time.Minute)
	}
	s.kinds()
	s.at(t, "small", lineFable, weekAtLine)
	if len(s.told) != 3 || s.told[1].Kind != "stays" || !strings.Contains(s.told[1].Why, "account b was last read 3h30m0s ago") {
		t.Fatalf("b read long ago: %+v", s.told)
	}
	if got := s.kinds(); got != "full  a>; stays large a>; stays small a>" {
		t.Errorf("b read long ago: %s", got)
	}
	s.Seed(Logged{})
	if got := s.kinds(); got != "" {
		t.Errorf("told again: %s", got)
	}
	s.read("b", info(t, otherRoom))
	s.Seed(Logged{})
	if got := s.kinds(); got != "leaving large a>; moved small a>b" {
		t.Errorf("b read again, with room: %s", got)
	}
}

// TestR10ALimitTheAccountRestsForIsNotAlsoAtItsLine: a model's own limit
// the API refused (the account rests for it) is not told as at its line
// as well, short of its limit, at the next look.
func TestR10ALimitTheAccountRestsForIsNotAlsoAtItsLine(t *testing.T) {
	s := leavingFull(t)
	s.asks("small", "desk", lineFable, 60000)
	s.kinds()
	s.now = s.now.Add(30 * time.Minute)
	s.Answered(Answered{Session: "small", Agent: "desk", Model: lineFable, Actual: "a", Status: 429, Info: info(t, ownLimitRefused), Said: true, Sent: s.now.Add(-time.Second)})
	if got := s.kinds(); got != "rested  a>; moved small a>b" {
		t.Fatalf("refused: %s", got)
	}
	s.now = s.now.Add(15 * time.Second)
	s.Seed(Logged{})
	if got := s.kinds(); got != "" {
		t.Errorf("a rest told again as a line: %s", got)
	}
}
