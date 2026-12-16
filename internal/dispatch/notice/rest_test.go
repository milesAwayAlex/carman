package notice

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/meter"
)

// TestR10ARestIsToldOnlyWhenNoAccountHasRoom (ADR new-account-rest-notice):
// a rest, or a line, of an account is told when no account has room for a
// new session of its model, saying when the first has room again, and
// once in that stretch; while another has room it is withheld with why.
// A rest answered on extra usage is told as before, and a meter that did
// not judge room is taken as ADR 0096 had it.
func TestR10ARestIsToldOnlyWhenNoAccountHasRoom(t *testing.T) {
	const fable = "claude-fable-5-2"
	no, yes, two, zero := false, true, 2, 0
	until := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC).Unix()
	first := time.Date(2026, 12, 15, 13, 10, 0, 0, time.UTC)
	rest := meter.Would{Kind: "rested", Live: true, From: "a", Model: fable, Limit: "five_hour", Until: until, Agent: "desk", AskedBy: "s1", Bound: &two}

	w := rest
	w.NoRoom, w.Room = &no, []string{"b", "c"}
	line, tell, why := Rest(w)
	if tell || line == "" || !strings.Contains(why, "an account still has room for a new session of "+fable+" (b, c)") {
		t.Errorf("room on b and c: %v %q %q", tell, why, line)
	}

	w = rest
	w.NoRoom, w.RoomOn, w.RoomAt = &yes, "b", first.Unix()
	line, tell, why = Rest(w)
	if !tell || why != "" || !strings.Contains(line, "account a was refused by the API for five_hour") ||
		!strings.Contains(line, "No account has room for a new session of "+fable+" now: each rests, or is at its line or the five-hour ceiling, for it; the first to have room again is account b, at 2026-12-15 13:10 UTC") {
		t.Errorf("no room: %v %q %q", tell, why, line)
	}
	w.RoomAt = 0
	if line, _, _ = Rest(w); !strings.HasSuffix(line, "when one has room again is not known") {
		t.Errorf("no room, no reset known: %q", line)
	}

	w = rest
	since := first.Add(-time.Hour)
	w.NoRoom, w.NoRoomSince = &yes, &since
	if _, tell, why = Rest(w); tell || !strings.Contains(why, "no account has had room for a new session of "+fable+" since 2026-12-15 12:10 UTC, which was told then") {
		t.Errorf("no room, told already: %v %q", tell, why)
	}

	// On extra usage, paid for: told while another account has room.
	w = rest
	w.Over, w.Extra, w.NoRoom, w.Room = true, "avoid", &no, []string{"b"}
	if _, tell, _ = Rest(w); !tell {
		t.Error("a rest on extra usage is withheld")
	}

	// A line with room elsewhere, and with none, nothing bound there.
	line, tell, why = Rest(meter.Would{Kind: "full", Live: true, From: "a", Limit: "seven_day", Until: until, Line: true, Bound: &zero, NoRoom: &no, Room: []string{"b"}, Why: "a reading shows ..."})
	if tell || line == "" || why == "" {
		t.Errorf("a line with room elsewhere: %v %q", tell, why)
	}
	if line, tell, _ = Rest(meter.Would{Kind: "full", Live: true, From: "a", Limit: "seven_day", Until: until, Line: true, Bound: &zero, NoRoom: &yes, RoomOn: "b", RoomAt: first.Unix()}); !tell ||
		!strings.Contains(line, "No account has room for a new session now") {
		t.Errorf("a line with no room: %v %q", tell, line)
	}

	// A meter that did not judge: as before.
	if _, tell, _ = Rest(rest); !tell {
		t.Error("an unjudged session's rest is not told")
	}
	if _, tell, why = Rest(meter.Would{Kind: "rested", Live: true, From: "b", Limit: "five_hour", Until: until, Reading: true, Bound: &zero}); tell || why == "" {
		t.Errorf("an unjudged reading's rest with nothing bound: %v %q", tell, why)
	}
	if line, _, _ = Rest(meter.Would{Kind: "full", Live: true, From: "a", Limit: "seven_day", Bound: &zero}); line != "" {
		t.Errorf("an unjudged line with nothing bound is a notice: %q", line)
	}
	// Shadow, and what is no rest, are nothing.
	w = rest
	w.Live = false
	if line, _, _ = Rest(w); line != "" {
		t.Errorf("shadow: %q", line)
	}
	if line, _, _ = Rest(meter.Would{Kind: "moved", Live: true, From: "a", To: "b"}); line != "" {
		t.Errorf("a move: %q", line)
	}
}

// TestR10ARestNotToldIsRecordedWithheld: the notices record a rest the
// owner is not told of as withheld, with its words and why; a rest that
// is told goes as the dispatcher's message, and the meter's event gives
// no second notice.
func TestR10ARestNotToldIsRecordedWithheld(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Class: "notify", Enabled: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	no, yes := false, true
	until := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC).Unix()
	f.add(meter.TypeBinding, "a", meter.Would{Kind: "rested", Live: true, From: "a", Model: "m", Limit: "five_hour", Until: until, NoRoom: &no, Room: []string{"b"}})
	f.add(meter.TypeBinding, "c", meter.Would{Kind: "rested", Live: true, From: "c", Model: "m", Limit: "five_hour", Until: until, NoRoom: &yes, RoomOn: "a", RoomAt: until})
	f.add(meter.TypeBinding, "s1", meter.Would{Kind: "placed", Live: true, Session: "s1", To: "b"})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.submitted) != 0 {
		t.Errorf("the meter's event was handed on as a notice: %+v", f.submitted)
	}
	var given []Given
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			var g Given
			if err := json.Unmarshal(r.Data, &g); err != nil {
				t.Fatal(err)
			}
			given = append(given, g)
		}
	}
	if len(given) != 1 {
		t.Fatalf("withheld: %+v", given)
	}
	g := given[0]
	if g.About != meter.TypeBinding || g.RaisedBy != "dispatcher" || g.Title != "The model's account a rests" ||
		!strings.Contains(g.Text, "account a was refused by the API for five_hour") || !strings.Contains(g.Rest, "an account still has room for a new session of m (b)") {
		t.Errorf("the withheld rest: %+v", g)
	}
}
