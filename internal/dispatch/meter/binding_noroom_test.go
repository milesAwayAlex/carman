package meter

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

// refusedFive is the API's refusal of an account for its five-hour
// window, until reset.
func refusedFive(reset time.Time, week time.Time) LimitInfo {
	return LimitInfo{Status: "rejected", ResetsAt: reset.Unix(), RateLimitType: "five_hour", Windows: map[string]Window{
		"five_hour": {Utilization: 1, ResetsAt: reset.Unix(), Status: "rejected"},
		"seven_day": {Utilization: 0.3, ResetsAt: week.Unix(), Status: "allowed"},
	}}
}

// TestR10ARestSaysWhetherAnyAccountHasRoom (ADR new-account-rest-notice):
// each rest says whether a new session of the refused model still has an
// account with room, and which; where none has, which has room again
// first and when; and a rest in a stretch with no room that an earlier one
// opened names its start, through a meter's restart, until an account has
// room again.
func TestR10ARestSaysWhetherAnyAccountHasRoom(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := newShadow("a", "b", "c")
	s.Live = true
	week := s.now.Add(4 * 24 * time.Hour)
	for _, n := range []string{"a", "b", "c"} {
		s.read(n, standingOf(0.1, 0.3, week, true, nil))
	}
	s.kinds()
	refuse := func(account string, reset time.Time) Would {
		t.Helper()
		s.Answered(Answered{Session: "", Agent: "desk", Model: fable, Actual: account, Status: 429, Info: refusedFive(reset, week), Said: true, Sent: s.now.Add(-time.Second)})
		var rested []Would
		for _, w := range s.told {
			if w.Kind == "rested" {
				rested = append(rested, w)
			}
		}
		s.told = nil
		if len(rested) != 1 || rested[0].NoRoom == nil {
			t.Fatalf("the rest of %s: %+v", account, rested)
		}
		return rested[0]
	}
	start := s.now
	w := refuse("a", start.Add(time.Hour))
	if *w.NoRoom || !slices.Equal(w.Room, []string{"b", "c"}) || w.NoRoomSince != nil {
		t.Errorf("a rests, b and c have room: %+v", w)
	}
	s.now = start.Add(5 * time.Minute)
	if w = refuse("b", start.Add(2*time.Hour)); *w.NoRoom || !slices.Equal(w.Room, []string{"c"}) {
		t.Errorf("b rests, c has room: %+v", w)
	}
	s.now = start.Add(10 * time.Minute)
	w = refuse("c", start.Add(3*time.Hour))
	if !*w.NoRoom || len(w.Room) != 0 || w.RoomOn != "a" || w.RoomAt != start.Add(time.Hour).Unix() || w.NoRoomSince != nil {
		t.Errorf("c rests, none has room: %+v", w)
	}
	opened := s.now

	// Another model's own limit refused in the same stretch names its
	// start: no account has room for a session of any model.
	s.now = start.Add(20 * time.Minute)
	s.Answered(Answered{Agent: "desk", Model: "claude-opus-5-5", Actual: "b", Status: 429, Info: info(t, ownLimitRefusedAt(start.Add(2*time.Hour), week)), Said: true, Sent: s.now.Add(-time.Second)})
	var rested []Would
	for _, w := range s.told {
		if w.Kind == "rested" {
			rested = append(rested, w)
		}
	}
	if len(rested) != 1 || rested[0].NoRoom == nil || !*rested[0].NoRoom || rested[0].NoRoomSince == nil || !rested[0].NoRoomSince.Equal(opened) {
		t.Errorf("a rest in the stretch: %+v", s.told)
	}
	s.kinds()

	// A meter that starts again takes the stretch up from the table.
	table, _ := s.Table()
	if table.NoRoom[""].Since != opened {
		t.Fatalf("the table's stretch: %+v", table.NoRoom)
	}
	r := newShadow("a", "b", "c")
	r.now, r.Live = s.now, true
	r.Restore(&table, nil)
	if got, open := r.noRoomOf(fable, r.now); !open || !got.Since.Equal(opened) {
		t.Errorf("the stretch after a restart: %+v %v", got, open)
	}
	// And from the log, where the table was kept before it.
	r = newShadow("a", "b", "c")
	r.now, r.Live = s.now, true
	no, yes := true, false
	r.Restore(&BindingTable{At: start}, []Would{{Kind: "rested", From: "c", Model: fable, Limit: "five_hour", Until: start.Add(3 * time.Hour).Unix(), NoRoom: &no, RoomAt: start.Add(time.Hour).Unix(), At: opened}})
	if got, open := r.noRoomOf(fable, r.now); !open || !got.Since.Equal(opened) {
		t.Errorf("the stretch from the log: %+v %v", got, open)
	}
	// A later event of the log that found room ends it.
	r = newShadow("a", "b", "c")
	r.now, r.Live = s.now, true
	r.Restore(&BindingTable{At: start}, []Would{
		{Kind: "rested", From: "c", Model: fable, Limit: "five_hour", Until: start.Add(3 * time.Hour).Unix(), NoRoom: &no, RoomAt: start.Add(time.Hour).Unix(), At: opened},
		{Kind: "full", From: "b", Model: fable, Limit: "seven_day", NoRoom: &yes, Room: []string{"a"}, At: opened.Add(time.Minute)},
	})
	if got, open := r.noRoomOf(fable, r.now); open {
		t.Errorf("a stretch the log ended is taken up: %+v", got)
	}

	// a's window resets: it has room, and the stretch ends.
	s.now = start.Add(time.Hour + time.Minute)
	s.Sweep()
	if _, open := s.noRoomOf(fable, s.now); open {
		t.Error("the stretch outlives an account with room")
	}
	s.now = start.Add(time.Hour + 30*time.Minute)
	w = refuse("a", start.Add(6*time.Hour))
	// b's own week is refused for another model: its window is the first reset.
	if !*w.NoRoom || w.NoRoomSince != nil || w.RoomOn != "b" || w.RoomAt != start.Add(2*time.Hour).Unix() {
		t.Errorf("none has room again, a new stretch: %+v", w)
	}
}

// ownLimitRefusedAt is a model's own weekly limit refused, until week,
// on an account whose five-hour window is refused until five.
func ownLimitRefusedAt(five, week time.Time) string {
	return `{"status":"rejected","resetsAt":` + strconv.FormatInt(week.Unix(), 10) + `,"rateLimitType":"seven_day_overage_included","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":` +
		strconv.FormatInt(five.Unix(), 10) + `,"status":"rejected"},"seven_day":{"utilization":0.5,"resetsAt":` + strconv.FormatInt(week.Unix(), 10) + `,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":` + strconv.FormatInt(week.Unix(), 10) + `,"status":"rejected"}}}`
}

// TestR10ALineSaysWhetherAnyAccountHasRoom: an account at its weekly line
// says the same of room as a rest: another account's room, and with none,
// the first reset.
func TestR10ALineSaysWhetherAnyAccountHasRoom(t *testing.T) {
	s := newShadow("a", "b")
	s.Live, s.LeaveFull = true, true
	weekA, weekB := s.now.Add(2*24*time.Hour), s.now.Add(3*24*time.Hour)
	s.read("b", standingOf(0, 0.5, weekB, false, nil))
	s.kinds()
	s.read("a", standingOf(0, 0.99, weekA, false, nil))
	if len(s.told) != 1 || s.told[0].Kind != "full" || s.told[0].NoRoom == nil || *s.told[0].NoRoom || !slices.Equal(s.told[0].Room, []string{"b"}) {
		t.Fatalf("a at its line, b with room: %+v", s.told)
	}
	s.kinds()
	s.read("b", standingOf(0, 0.99, weekB, false, nil))
	if len(s.told) != 1 || s.told[0].Kind != "full" || s.told[0].NoRoom == nil || !*s.told[0].NoRoom || s.told[0].RoomOn != "a" || s.told[0].RoomAt != weekA.Unix() {
		t.Fatalf("b at its line too: %+v", s.told)
	}
}

// refusedBoth is the API's refusal of an account for its five-hour window
// and its week at once.
func refusedBoth(five, week time.Time) LimitInfo {
	return LimitInfo{Status: "rejected", ResetsAt: week.Unix(), RateLimitType: "seven_day", Windows: map[string]Window{
		"five_hour": {Utilization: 1, ResetsAt: five.Unix(), Status: "rejected"},
		"seven_day": {Utilization: 1, ResetsAt: week.Unix(), Status: "rejected"},
	}}
}

// TestR10RoomIsJudgedForTheRefusedModelAndItsAgent: two limits refused in
// one answer open one stretch, the second naming it; a model's own limit
// refused leaves room where another account has it for that model; and a
// request of an agent an account is held for by name is not judged, its
// rest told as before.
func TestR10RoomIsJudgedForTheRefusedModelAndItsAgent(t *testing.T) {
	const fable = "claude-fable-5-2"
	s := newShadow("a")
	s.Live = true
	week := s.now.Add(3 * 24 * time.Hour)
	s.read("a", standingOf(0.1, 0.3, week, true, nil))
	s.kinds()
	s.Answered(Answered{Session: "s1", Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: refusedBoth(s.now.Add(time.Hour), week), Said: true, Sent: s.now.Add(-time.Second)})
	var rested []Would
	for _, w := range s.told {
		if w.Kind == "rested" {
			rested = append(rested, w)
		}
	}
	if len(rested) != 2 || rested[0].NoRoom == nil || !*rested[0].NoRoom || rested[0].NoRoomSince != nil ||
		rested[1].NoRoom == nil || !*rested[1].NoRoom || rested[1].NoRoomSince == nil || !rested[1].NoRoomSince.Equal(s.now) {
		t.Fatalf("two limits in one answer: %+v", rested)
	}

	s = newShadow("a", "b")
	s.Live = true
	s.read("a", standingOf(0.1, 0.3, week, true, nil))
	s.read("b", standingOf(0.1, 0.3, week, true, nil))
	s.kinds()
	s.Answered(Answered{Agent: "desk", Model: fable, Actual: "a", Status: 429, Info: info(t, ownLimitRefusedAt(s.now.Add(time.Hour), week)), Said: true, Sent: s.now.Add(-time.Second)})
	for _, w := range s.told {
		if w.Kind == "rested" && w.Limit == "own/"+fable && (w.NoRoom == nil || *w.NoRoom || !slices.Equal(w.Room, []string{"b"})) {
			t.Errorf("a's own limit for %s, b with room for it: %+v", fable, w)
		}
	}
	s.kinds()

	s.HeldFor = func(agent string) bool { return agent == "held" }
	s.Answered(Answered{Session: "h1", Agent: "held", Model: fable, Actual: "b", Status: 429, Info: refusedFive(s.now.Add(time.Hour), week), Said: true, Sent: s.now.Add(-time.Second)})
	if len(s.told) == 0 || s.told[0].Kind != "rested" || s.told[0].NoRoom != nil {
		t.Errorf("a rest found by an agent held by name: %+v", s.told)
	}
}
