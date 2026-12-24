package pgxdispatch

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// A standing agent's pod opens again, at its start, the sessions it had
// open when its last pod went (ADR 0129).

func names(xs []message.ToReopen) string {
	var b []string
	for _, x := range xs {
		b = append(b, x.Name+":"+x.Was)
	}
	return strings.Join(b, " ")
}

// TestR2ReopenAtStart: the pod that takes the place of one that went is
// told the sessions that went with it, nobody having closed them and none
// having ended of itself: the latest of each name, of this agent and this
// pod's name, in the order busy first and then the most recently at work,
// each with its conversation, directory and the model it started on. The
// same before and after the dispatcher has found the old pod gone, and for
// a session it found gone before it said so on the record. Not for the
// owner's machine, nor another agent's pod.
func TestR2ReopenAtStart(t *testing.T) {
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
	old := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-old"}
	say := func(c message.Caller, p message.Presence) {
		t.Helper()
		cl.set(c.Pod, true)
		if p.Kind == "" {
			p.Kind = "interactive"
		}
		if err := s.Present(ctx, c, p); err != nil {
			t.Fatal(err)
		}
	}
	say(old, message.Presence{Session: "s-a", Name: "alpha", State: "started", Cwd: "/home/agent/work/a", Model: "claude-opus-5-5"})
	say(old, message.Presence{Session: "s-a", State: message.Idle})
	say(old, message.Presence{Session: "s-old-b", Name: "beta", State: message.Idle, Cwd: "/w/b-before"})
	say(old, message.Presence{Session: "s-old-b", State: message.Ended})
	say(old, message.Presence{Session: "s-b", Name: "beta", State: "started", Cwd: "/w/b"})
	say(old, message.Presence{Session: "s-g", Name: "gamma", State: message.Idle, Cwd: "/w/g"})
	say(old, message.Presence{Session: "s-g", State: message.Ended}) // its harness was left
	say(old, message.Presence{Session: "s-d", Name: "delta", State: message.Idle, Cwd: "/w/d"})
	if err := s.Closing(ctx, old, message.ClosingRequest{Name: "delta", How: "closed (agent-open --close)"}); err != nil {
		t.Fatal(err)
	}
	say(old, message.Presence{Session: "s-h", Name: "eta", State: message.Idle, Cwd: "/w/h"})
	if err := s.HarnessGone(ctx, old, "s-h", "its process is not there"); err != nil {
		t.Fatal(err)
	}
	say(old, message.Presence{Session: "s-z", Name: "zeta", State: message.Idle, Cwd: "/w/z"})
	say(old, message.Presence{Session: "s-head", Name: "headless", Kind: "headless", State: message.Idle})
	say(old, message.Presence{Session: "s-anon", State: message.Idle})
	// Another pod of the agent, and another agent's pod of the same name.
	say(message.Caller{Agent: "desk", Pod: "agent-desk-x", PodUID: "uid-x"}, message.Presence{Session: "s-x", Name: "other", State: message.Idle})
	say(message.Caller{Agent: "trial", Pod: "agent-desk-0", PodUID: "uid-t"}, message.Presence{Session: "s-t", Name: "theirs", State: message.Idle})

	// The pod goes; another of its name starts.
	cl.replace(old.PodUID)
	now := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-new"}
	want := "beta:busy zeta:idle alpha:idle"
	r, err := s.Reopening(ctx, now, time.Time{})
	if err != nil || names(r.Sessions) != want {
		t.Fatalf("before the dispatcher found the old pod gone: %+v, %v", r, err)
	}
	// Ended of themselves (gamma, eta): neither to open nor closed; the
	// pod opens them only if it remembers them.
	if strings.Join(r.Closed, " ") != "delta" {
		t.Errorf("closed: %+v", r)
	}
	a := r.Sessions[2]
	if a.ID != "s-a" || a.Cwd != "/home/agent/work/a" || a.Model != "claude-opus-5-5" || r.Sessions[0].ID != "s-b" || r.Sessions[0].Cwd != "/w/b" {
		t.Errorf("a session to open: %+v", r.Sessions)
	}
	if err := (&message.Router{Service: s, Logger: slog.Default()}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if x, _, _ := s.Store.GetSession(ctx, "s-b"); x.State != message.Ended || x.WentWithPod != message.Busy {
		t.Errorf("a session ended for its pod's going says what it was: %+v", x)
	}
	if r, err = s.Reopening(ctx, now, time.Time{}); err != nil || names(r.Sessions) != want {
		t.Errorf("after: %+v, %v", r, err)
	}
	// One the dispatcher ended for its pod before it said what it was.
	if _, _, err := s.Store.AmendSession(ctx, "s-z", func(x *message.Session) { x.WentWithPod = "" }); err != nil {
		t.Fatal(err)
	}
	if r, err = s.Reopening(ctx, now, time.Time{}); err != nil || names(r.Sessions) != want {
		t.Errorf("a session ended with its pod before the record said so: %+v, %v", r, err)
	}

	// Opened in the new pod, a name is no longer to open; any word from
	// it clears what it was when the old pod went.
	say(now, message.Presence{Session: "s-a", Name: "alpha", State: "started", Cwd: "/home/agent/work/a"})
	if x, _, _ := s.Store.GetSession(ctx, "s-a"); x.WentWithPod != "" {
		t.Errorf("a session that started again keeps what it was when its pod went: %+v", x)
	}
	if r, _ = s.Reopening(ctx, now, time.Time{}); names(r.Sessions) != "beta:busy zeta:idle" {
		t.Errorf("a name opened in this pod is opened again: %s", names(r.Sessions))
	}
	// Closed now, it is not opened at the next start either.
	if err := s.Closing(ctx, now, message.ClosingRequest{Name: "zeta", How: "closed (agent-open --close)"}); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Reopening(ctx, now, time.Time{}); names(r.Sessions) != "beta:busy" || !strings.Contains(strings.Join(r.Closed, " "), "zeta") {
		t.Errorf("a session closed after its pod went: %+v", r)
	}

	for _, c := range []message.Caller{
		{Owner: true},
		{Host: true, Agent: "mac"},
		{Agent: "desk"},
	} {
		if _, err := s.Reopening(ctx, c, time.Time{}); !errors.Is(err, message.ErrForbidden) {
			t.Errorf("%+v is told: %v", c, err)
		}
	}
	// Another agent's pod of the same name is told its own, never this one's.
	r, err = s.Reopening(ctx, message.Caller{Agent: "trial", Pod: "agent-desk-0", PodUID: "uid-t2"}, time.Time{})
	if err != nil || names(r.Sessions) != "theirs:idle" {
		t.Errorf("another agent's pod: %+v, %v", r, err)
	}
}

// TestR2ReopenAfterContainerRestart: a restart of the container in the
// same pod (an OOM kill takes the whole container) keeps the pod's UID.
// Told when its container started, the pod is offered what it had before
// then, as a new pod would be, and not what it has opened since; not told,
// nothing of its own pod, as before.
func TestR2ReopenAfterContainerRestart(t *testing.T) {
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
	p := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-p"}
	cl.set(p.Pod, true)
	say := func(ps message.Presence) {
		t.Helper()
		ps.Kind = "interactive"
		if err := s.Present(ctx, p, ps); err != nil {
			t.Fatal(err)
		}
	}
	say(message.Presence{Session: "s-a", Name: "alpha", State: "started", Cwd: "/w/a", Model: "claude-opus-5-5"})
	say(message.Presence{Session: "s-b", Name: "beta", State: message.Idle, Cwd: "/w/b"})
	say(message.Presence{Session: "s-a", State: message.Busy})
	say(message.Presence{Session: "s-c", Name: "gamma", State: message.Idle, Cwd: "/w/c"})
	if err := s.Closing(ctx, p, message.ClosingRequest{Name: "gamma", How: "closed (agent-open --close)"}); err != nil {
		t.Fatal(err)
	}
	say(message.Presence{Session: "s-d", Name: "delta", State: message.Idle, Cwd: "/w/d"})
	say(message.Presence{Session: "s-d", State: message.Ended})

	// The container starts again; the pod, and its UID, stay.
	restart := s.Now()
	r, err := s.Reopening(ctx, p, time.Time{})
	if err != nil || len(r.Sessions) != 0 {
		t.Errorf("not told when its container started: %+v, %v", r, err)
	}
	// What the dispatcher writes of its own (a wake) after the restart is
	// no word from the session: beta is still the old container's.
	x, _, _ := s.Store.GetSession(ctx, "s-b")
	x.Woke = []string{"m-1"}
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		t.Fatal(err)
	}
	r, err = s.Reopening(ctx, p, restart)
	if err != nil || names(r.Sessions) != "alpha:busy beta:idle" || strings.Join(r.Closed, " ") != "gamma" {
		t.Fatalf("after a restart of its container: %+v, %v", r, err)
	}
	if r.Sessions[0].ID != "s-a" || r.Sessions[0].Cwd != "/w/a" || r.Sessions[0].Model != "claude-opus-5-5" {
		t.Errorf("a session to open: %+v", r.Sessions[0])
	}
	// One opened again in the new container is open already.
	say(message.Presence{Session: "s-a", Name: "alpha", State: message.Idle, Cwd: "/w/a"})
	if r, _ = s.Reopening(ctx, p, restart); names(r.Sessions) != "beta:idle" {
		t.Errorf("a session opened since the container started is opened again: %s", names(r.Sessions))
	}
	// A record from before the session's own words were kept apart: its
	// last write stands for them (here, before the restart).
	if _, _, err := s.Store.AmendSession(ctx, "s-b", func(x *message.Session) { x.Heard = time.Time{} }); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Reopening(ctx, p, time.Now().Add(time.Hour)); names(r.Sessions) != "beta:idle alpha:idle" && names(r.Sessions) != "alpha:idle beta:idle" {
		t.Errorf("a record with no word of its own kept: %s", names(r.Sessions))
	}
	if r, _ = s.Reopening(ctx, p, time.Now().Add(-time.Hour)); names(r.Sessions) != "" {
		t.Errorf("a record with no word of its own kept, written after the start: %s", names(r.Sessions))
	}
}

// TestR2ReopenLatestOfAName: of two sessions of one name that were both
// open when their pod went, the one last at work is opened, whatever the
// dispatcher wrote of its own after (the sweep's end, a wake), which moves
// when each was last written.
func TestR2ReopenLatestOfAName(t *testing.T) {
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
	old := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-old"}
	cl.set(old.Pod, true)
	for _, ps := range []message.Presence{
		{Session: "s-1", Name: "beta", State: "started", Cwd: "/w/1"},
		{Session: "s-2", Name: "beta", State: "started", Cwd: "/w/2"},
		{Session: "s-2", State: message.Idle},
		{Session: "s-1", State: message.Busy}, // s-1 is the one last at work
	} {
		ps.Kind = "interactive"
		if err := s.Present(ctx, old, ps); err != nil {
			t.Fatal(err)
		}
	}
	// The dispatcher writes s-2 last: a wake handed it a message.
	x, _, _ := s.Store.GetSession(ctx, "s-2")
	x.Woke = []string{"m-1"}
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		t.Fatal(err)
	}
	cl.replace(old.PodUID)
	now := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-new"}
	r, err := s.Reopening(ctx, now, time.Time{})
	if err != nil || len(r.Sessions) != 1 || r.Sessions[0].ID != "s-1" || r.Sessions[0].Was != message.Busy {
		t.Errorf("the latest of a name, before the sweep: %+v, %v", r, err)
	}
	if err := (&message.Router{Service: s, Logger: slog.Default()}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	// The sweep may end them in either order; end s-2 last whatever it did.
	x, _, _ = s.Store.GetSession(ctx, "s-2")
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		t.Fatal(err)
	}
	r, err = s.Reopening(ctx, now, time.Time{})
	if err != nil || len(r.Sessions) != 1 || r.Sessions[0].ID != "s-1" || r.Sessions[0].Was != message.Busy {
		t.Errorf("the latest of a name, after the sweep: %+v, %v", r, err)
	}
}

func TestR6StandingSelectionSurvivesRestart(t *testing.T) {
	s, cl, _ := messaging(t)
	p := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "old"}
	cl.set(p.Pod, true)
	a := modeltier.Start{Tier: "work", Harness: "claude", Model: "one", Effort: "low"}
	say := func(start modeltier.Start) {
		t.Helper()
		if err := s.Present(t.Context(), p, message.Presence{Session: "s-a", Name: "alpha", Kind: "interactive", State: message.Idle, Selection: start}); err != nil {
			t.Fatal(err)
		}
	}
	say(a)
	say(modeltier.Start{})
	for _, uid := range []string{"old", "new"} {
		if p.PodUID != uid {
			if err := s.Present(t.Context(), p, message.Presence{Session: "s-a", State: message.Ended}); err != nil {
				t.Fatal(err)
			}
		}
		p.PodUID = uid
		read, err := s.StandingSettings(t.Context(), p, "s-a")
		if err != nil || read.Previous != a {
			t.Fatal(read, err)
		}
		a.Model += "-next"
		a.Follow.Change = "was " + read.Previous.Model
		say(a)
		say(modeltier.Start{})
	}
	if err := s.Present(t.Context(), p, message.Presence{Session: "s-a", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	p.PodUID = "again"
	say(a)
	events, err := s.Store.OfTypeAbout(t.Context(), message.TypeSessionStarted, "s-a")
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	for _, e := range events {
		if strings.Contains(string(e.Data), `"change"`) {
			changes++
		}
	}
	if changes != 2 {
		t.Fatalf("wanted two changes across %d starts, got %d", len(events), changes)
	}
	other := p
	other.Agent = "trial"
	if set, err := s.StandingSettings(t.Context(), other, "s-a"); err != nil || set.Previous.Harness != "" {
		t.Fatal(set, err)
	}
}
