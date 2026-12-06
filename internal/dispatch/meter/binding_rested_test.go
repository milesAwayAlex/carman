package meter

import (
	"testing"
	"time"
)

// TestR10ARestSaysWhatFoundIt: the event of an account beginning to rest
// says what found it (the session whose request was refused, or a reading
// of the account by name) and how many sessions were bound to the account
// then, of those the limit binds: every session for a limit of the
// account's, and that model's for a model's own.
func TestR10ARestSaysWhatFoundIt(t *testing.T) {
	const fable, opus = "claude-fable-5-2", "claude-opus-5-5"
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

	// The reading asks b, where no session is bound, and the API refuses it.
	s.now = time.Date(2026, 12, 3, 18, 40, 3, 0, time.UTC)
	s.Answered(Answered{Agent: "usage", Model: fable, Actual: "b", Status: 429, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second), Reading: true})
	if len(s.told) != 1 || s.told[0].Kind != "rested" || s.told[0].From != "b" || !s.told[0].Reading || s.told[0].Agent != "usage" ||
		s.told[0].Bound == nil || *s.told[0].Bound != 0 || s.told[0].AskedBy != "" {
		t.Fatalf("a reading's rest: %+v", s.told)
	}
	s.kinds()
	// A session's request on a, where four are bound, refused for the window.
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: info(t, fiveHourOver), Said: true, Sent: s.now.Add(-time.Second)})
	if len(s.told) == 0 || s.told[0].Kind != "rested" || s.told[0].From != "a" || s.told[0].Reading || s.told[0].AskedBy != "desk-1" ||
		s.told[0].Bound == nil || *s.told[0].Bound != 4 {
		t.Fatalf("a session's rest: %+v", s.told)
	}

	// A model's own limit counts that model's sessions alone.
	s = newShadow("a", "b")
	s.Order, s.Live = []string{"a"}, true
	s.now = time.Date(2026, 12, 3, 19, 30, 0, 0, time.UTC)
	s.read("b", info(t, otherRoom))
	s.read("a", info(t, roomBefore))
	s.main("desk-1", fable, "b")
	s.main("desk-2", fable, "b")
	s.Ask(Asked{Session: "opus", Agent: "desk", Model: opus, Message: true, Hour: true, Actual: "b"})
	s.kinds()
	s.now = time.Date(2026, 12, 3, 20, 1, 20, 0, time.UTC)
	s.Answered(Answered{Session: "desk-1", Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: info(t, ownOver), Said: true, Sent: s.now.Add(-time.Second)})
	if len(s.told) == 0 || s.told[0].Kind != "rested" || s.told[0].Limit != "own/"+fable || s.told[0].Bound == nil || *s.told[0].Bound != 2 {
		t.Fatalf("a model's own rest: %+v", s.told)
	}
}
