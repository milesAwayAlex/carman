package pgxdispatch

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// A standing session at work when its pod went is taken up again by the
// dispatcher, and one that was idle is left idle (ADR new-reopen-busy).

// sentTo are the dispatcher's messages to an address, in order.
func sentTo(t *testing.T, s *message.Service, to string) []message.Message {
	t.Helper()
	recs, err := s.Store.EventsOfTypes(context.Background(), 0, []string{message.TypeSent}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []message.Message
	for _, r := range recs {
		var m message.Message
		if json.Unmarshal(r.Data, &m) == nil && m.To == to && m.From == message.Dispatcher {
			out = append(out, m)
		}
	}
	return out
}

func waitedNames(xs []message.ToReopen) string {
	var b []string
	for _, x := range xs {
		w := ""
		if len(x.Waited) > 0 {
			w = "+" + strings.Join(x.Waited, ",")
		}
		b = append(b, x.Name+":"+x.Was+w)
	}
	return strings.Join(b, " ")
}

// TestR2ReopenBusyNote: what a standing session's harness left running
// behind its turn is on its record while it is idle, and cleared by its
// next word; the pod that takes the place of one that went is told what
// each session waited on (left running, if idle, and its open child
// tasks), those at work first. Each at work is owed the note once,
// however often the pod asks; it is sent, as the dispatcher's message, to
// the session once it has spoken in the pod again, or to the one that
// went after a wait, and says what the session was doing. One that was
// idle with nothing is sent nothing. A note taken in a turn is settled;
// one not taken in time is told to the owner once, by the session's name.
// A note whose send failed after it was claimed is sent again.
func TestR2ReopenBusyNote(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	var mu sync.Mutex
	clock := time.Now().UTC()
	s.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Second)
		return clock
	}
	later := func(d time.Duration) {
		mu.Lock()
		clock = clock.Add(d)
		mu.Unlock()
	}
	s.WaitNotice = 10 * time.Minute
	s.OpenChildren = func(_ context.Context, session string) ([]string, error) {
		if session == "s-kid" {
			return []string{"child task t1 (running): measure"}, nil
		}
		return nil, nil
	}
	sweep := func() {
		t.Helper()
		if err := s.TellReopened(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep() // the router's first sweep: from here on
	old := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-old"}
	say := func(c message.Caller, p message.Presence) {
		t.Helper()
		cl.set(c.Pod, true)
		p.Kind = "interactive"
		if err := s.Present(ctx, c, p); err != nil {
			t.Fatal(err)
		}
	}
	say(old, message.Presence{Session: "s-busy", Name: "busy", State: "started", Cwd: "/w/busy"})
	say(old, message.Presence{Session: "s-busy", State: message.Busy})
	say(old, message.Presence{Session: "s-bg", Name: "bg", State: "started", Cwd: "/w/bg"})
	say(old, message.Presence{Session: "s-bg", State: message.Idle, Waiting: []string{"a background shell of yours (pid 7): sleep 600"}})
	say(old, message.Presence{Session: "s-kid", Name: "kid", State: "started", Cwd: "/w/kid"})
	say(old, message.Presence{Session: "s-kid", State: message.Idle})
	say(old, message.Presence{Session: "s-idle", Name: "idle", State: "started", Cwd: "/w/idle"})
	say(old, message.Presence{Session: "s-idle", State: message.Busy})
	say(old, message.Presence{Session: "s-idle", State: message.Idle, Waiting: []string{"a background shell of yours (pid 8): make"}})
	say(old, message.Presence{Session: "s-idle", State: message.Busy})
	say(old, message.Presence{Session: "s-idle", State: message.Idle})
	if x, _, _ := s.Store.GetSession(ctx, "s-idle"); len(x.Waiting) != 0 {
		t.Errorf("what a turn left running is kept past the next turn: %+v", x.Waiting)
	}
	if x, _, _ := s.Store.GetSession(ctx, "s-bg"); strings.Join(x.Waiting, ",") != "a background shell of yours (pid 7): sleep 600" {
		t.Errorf("what its turn left running is not on an idle session's record: %+v", x.Waiting)
	}
	// A compaction's word keeps it.
	say(old, message.Presence{Session: "s-bg", Compacted: "auto"})
	if x, _, _ := s.Store.GetSession(ctx, "s-bg"); len(x.Waiting) != 1 {
		t.Errorf("a compaction clears what an idle session waits on: %+v", x)
	}

	// The pod goes (its container, in the same pod: the restart of the
	// machine under it), and its start asks.
	started := clock.Add(time.Second)
	later(2 * time.Second)
	now := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-old"}
	r, err := s.Reopening(ctx, now, started)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := waitedNames(r.Sessions), "busy:busy bg:idle+a background shell of yours (pid 7): sleep 600 kid:idle+child task t1 (running): measure idle:idle"; got != want {
		t.Errorf("the sessions to open:\n got %s\nwant %s", got, want)
	}
	if _, err := s.Reopening(ctx, now, started); err != nil { // asked again: owes nothing more
		t.Fatal(err)
	}
	owed, _ := s.Store.EventsOfTypes(ctx, 0, []string{message.TypeReopenOwed}, 100)
	if len(owed) != 3 {
		t.Fatalf("owed %d notes, not one each for busy, bg and kid: %+v", len(owed), owed)
	}

	// Its harness starts again for busy, in the pod: the note goes to it.
	say(now, message.Presence{Session: "s-busy", Name: "busy", State: message.Idle, Cwd: "/w/busy"})
	sweep()
	notes := sentTo(t, s, "session/s-busy")
	if len(notes) != 1 || !strings.Contains(notes[0].Body, "your pod restarted at "+message.NoteTime(started)) ||
		!strings.Contains(notes[0].Body, "You were in a turn when it went") {
		t.Fatalf("the note to a session that was in a turn: %+v", notes)
	}
	if len(sentTo(t, s, "session/s-bg"))+len(sentTo(t, s, "session/s-kid"))+len(sentTo(t, s, "session/s-idle")) != 0 {
		t.Errorf("a note is sent before its session is open again, or to one that was idle")
	}
	// Taken by its listener: a turn begins with it, and it is settled.
	if _, err := s.Take(ctx, now, "s-busy", "wake", nil, 0); err != nil {
		t.Fatal(err)
	}
	sweep()
	if len(sentTo(t, s, "session/s-busy")) != 1 {
		t.Errorf("the note is sent twice")
	}
	// bg's harness starts again under another id (its conversation was
	// not resumed): the note goes to that one, and says what it waited on.
	say(now, message.Presence{Session: "s-bg2", Name: "bg", State: message.Idle, Cwd: "/w/bg"})
	sweep()
	if notes := sentTo(t, s, "session/s-bg2"); len(notes) != 1 || !strings.Contains(notes[0].Body, "you were waiting on:\n- a background shell of yours (pid 7): sleep 600") ||
		strings.Contains(notes[0].Body, "You were in a turn") {
		t.Errorf("the note to a session that waited on a command: %+v", notes)
	}
	// kid is never opened: after the wait the note goes to the session
	// that went, where it waits. Its send is claimed, and failed (nothing
	// on record): it is sent again, with the same id, at the next sweep.
	for _, r := range owed {
		if r.Subject == "s-kid" {
			data, _ := json.Marshal(map[string]string{"message": "1217-0000-lostlostlost", "to": "session/s-kid", "agent": "desk", "name": "kid"})
			if _, err := s.Store.Claim(ctx, dispatch.Event{ID: message.TypeReopenNoted + "/" + r.ID, Type: message.TypeReopenNoted, Source: message.Source, Subject: r.ID, Data: data}); err != nil {
				t.Fatal(err)
			}
		}
	}
	later(message.ReopenSendAfter)
	sweep()
	if notes := sentTo(t, s, "session/s-kid"); len(notes) != 1 || notes[0].ID != "1217-0000-lostlostlost" || !strings.Contains(notes[0].Body, "child task t1 (running): measure") {
		t.Errorf("the note to a session not opened again, after the wait: %+v", notes)
	}
	if len(sentTo(t, s, "session/s-idle")) != 0 {
		t.Errorf("a session that was idle with nothing it waited on is sent the note")
	}
	// Not taken in the time a sender is told a message waits: the owner is
	// told, once, by the session's name; not of those taken or not yet due.
	later(s.WaitNotice + time.Minute)
	sweep()
	sweep()
	told := sentTo(t, s, message.Owner)
	var stalled []message.Message
	for _, m := range told {
		if strings.Contains(m.Body, "was at work when its pod") {
			stalled = append(stalled, m)
		}
	}
	if len(stalled) != 2 || !strings.Contains(stalled[0].Body+stalled[1].Body, "Session desk/kid was at work when its pod agent-desk-0 restarted") ||
		!strings.Contains(stalled[0].Body+stalled[1].Body, "Session desk/bg ") || strings.Contains(stalled[0].Body+stalled[1].Body, "desk/busy") {
		t.Errorf("the owner is told of the notes not taken, once each, by name: %+v", told)
	}
	if recs, _ := s.Store.EventsOfTypes(ctx, 0, []string{message.TypeReopenStalled}, 100); len(recs) != 2 {
		t.Errorf("stalled on record %d times", len(recs))
	}
}
