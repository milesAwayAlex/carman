package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
)

// wakeOf is the attempt of a message's wake of a session, asked at a time.
func wakeOf(session, id string, asked time.Time) dispatch.Attempt {
	env := map[string]string{EnvSession: session, EnvAsked: asked.UTC().Format(time.RFC3339)}
	Payload(env)
	payload, _ := json.Marshal(map[string]any{"env": env})
	spec := dispatch.TaskSpec{ID: id, Class: "agent-builder", Payload: payload}
	return dispatch.Attempt{Task: spec, Number: 1, Name: dispatch.AttemptName(spec.ID, 1)}
}

// A wake held for room only waits, and the session is told how long when
// it starts, once: the note is on its record from its start to the turn
// that was given it (sessions.maxLive). A wait for a place among the
// sessions' pods (sessions.maxRunning) is told the same way.
func TestR7_ARoomWaitIsToldToTheSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, b := h.task("a").Sessions[0], h.task("b").Sessions[0]
	h.records.MaxLive = 1
	h.pod("pa", a)
	h.pod("pb", b)
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	wake := wakeOf(b, "message-run/m1", h.now)
	// Tried again and again (the pool tries each second; here each
	// minute, within the two after which an untried wake keeps no place).
	for range 12 {
		if err := h.starter.Start(ctx, wake); !errors.Is(err, records.ErrNoRoom) {
			t.Fatalf("a wake past the limit: %v; want no room", err)
		}
		h.now = h.now.Add(time.Minute)
	}
	s, _, _ := h.records.Session(ctx, b)
	if s.RoomSince.IsZero() {
		t.Fatal("the wait for room is not on the session's record")
	}
	n := 0
	for _, e := range h.mem.Events() {
		if e.Type == records.SessionPrefix+"room.waiting" && e.Subject == b {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d room.waiting events for twelve refusals; want one", n)
	}
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if err := h.starter.Start(ctx, wake); err != nil {
		t.Fatalf("the wake once there was room: %v", err)
	}
	s, _, _ = h.records.Session(ctx, b)
	if !s.RoomSince.IsZero() || !strings.Contains(s.Waited, "12m0s for room") || !strings.Contains(s.Waited, "sessions.maxLive") || !strings.Contains(s.Waited, "nothing failed") {
		t.Fatalf("after the wait: since %v, told %q", s.RoomSince, s.Waited)
	}
	if ms := roomOf(t, h, b); len(ms) != 1 || ms[0] != (12*time.Minute).Milliseconds() {
		t.Fatalf("the room wait recorded: %v", ms)
	}
	h.pod("pb2", b)
	reply, err := h.runner.Report(ctx, "builder", "pb2", Report{Session: b, Kind: KindPod, Lifecycle: Woken})
	if err != nil {
		t.Fatal(err)
	}
	if r := reply.(PodReply); r.Waited != s.Waited {
		t.Fatalf("the pod was told %q; want %q", r.Waited, s.Waited)
	}
	if _, err := h.runner.Report(ctx, "builder", "pb2", Report{Session: b, Kind: KindTurn, Waited: true}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ = h.records.Session(ctx, b); s.Waited != "" {
		t.Fatalf("told, the note stays: %q", s.Waited)
	}

	// A wake that waited in the pool, with room all along.
	if _, err := h.runner.Report(ctx, "builder", "pb2", Report{Session: b, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if err := h.starter.Start(ctx, wakeOf(b, "message-run/m2", h.now.Add(-7*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if s, _, _ = h.records.Session(ctx, b); !strings.Contains(s.Waited, "7m0s for a place") || !strings.Contains(s.Waited, "sessions.maxRunning: 6") || strings.Contains(s.Waited, "for room") {
		t.Fatalf("a wait in the pool: %q", s.Waited)
	}
	// With room at once: a room wait of 0, recorded.
	if ms := roomOf(t, h, b); len(ms) != 2 || ms[1] != 0 {
		t.Fatalf("the room waits recorded: %v", ms)
	}
	// One under a minute is not told.
	h.pod("pb3", b)
	h.runner.Report(ctx, "builder", "pb3", Report{Session: b, Kind: KindPod, Lifecycle: Woken})
	h.runner.Report(ctx, "builder", "pb3", Report{Session: b, Kind: KindTurn, Waited: true})
	h.runner.Report(ctx, "builder", "pb3", Report{Session: b, Kind: KindHot})
	if err := h.starter.Start(ctx, wakeOf(b, "message-run/m3", h.now.Add(-20*time.Second))); err != nil {
		t.Fatal(err)
	}
	if s, _, _ = h.records.Session(ctx, b); s.Waited != "" {
		t.Fatalf("a short wait was told: %q", s.Waited)
	}
}

// A wake that comes as a place frees, while a task of its agent waited
// for room before it, waits behind that task (ADR new-room-order): the
// pool's retry of the wake each second does not take the place ahead of
// the minute's StartHeld. Held, it keeps its own place before tasks made
// after it.
func TestR7_AWakeWaitsBehindATaskThatWaitedForRoomFirst(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, b := h.task("a").Sessions[0], h.task("b").Sessions[0]
	h.pod("pa", a)
	h.pod("pb", b)
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	h.records.MaxLive = 1
	h.now = h.now.Add(time.Minute)
	c := h.task("c")
	if c.State != records.Waiting {
		t.Fatalf("c past the limit: %s", c.State)
	}
	h.now = h.now.Add(time.Minute)
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	wake := wakeOf(b, "message-run/m1", h.now)
	if err := h.starter.Start(ctx, wake); !errors.Is(err, records.ErrNoRoom) || !strings.Contains(err.Error(), "began before this one") {
		t.Fatalf("a wake as a place freed, c waiting before it: %v; want no room", err)
	}
	if n, err := h.records.StartHeld(ctx); err != nil || n != 1 {
		t.Fatalf("StartHeld started %d, %v", n, err)
	}
	if c, _, _ = h.records.Task(ctx, c.ID); c.State != records.Open {
		t.Fatalf("c, first in the order: %s", c.State)
	}
	// d is made after b's wake was held: b goes first when c's place frees.
	h.now = h.now.Add(time.Minute)
	d := h.task("d")
	if d.State != records.Waiting {
		t.Fatalf("d past the limit: %s", d.State)
	}
	if _, err := h.records.SessionEvent(ctx, c.Sessions[0], "hot", nil, func(x *Session) error { x.Tier = records.TierHot; return nil }); err != nil {
		t.Fatal(err)
	}
	if n, err := h.records.StartHeld(ctx); err != nil || n != 0 {
		t.Fatalf("StartHeld started %d ahead of the held wake, %v", n, err)
	}
	if err := h.starter.Start(ctx, wake); err != nil {
		t.Fatalf("the held wake, first in the order: %v", err)
	}
	if s, _, _ := h.records.Session(ctx, b); !s.RoomSince.IsZero() || !s.RoomTried.IsZero() || !strings.Contains(s.Waited, "for room") {
		t.Fatalf("the wake once started: since %v, tried %v, told %q", s.RoomSince, s.RoomTried, s.Waited)
	}
}

// A task whose first session waited for room is told so at its start.
func TestR7_AFirstStartThatWaitedForRoomIsTold(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.MaxLive = 1
	a := h.task("a").Sessions[0]
	h.pod("pa", a)
	b := h.task("b")
	if b.State != records.Waiting || len(b.Sessions) != 0 {
		t.Fatalf("the second task: %s, %d sessions", b.State, len(b.Sessions))
	}
	h.now = h.now.Add(25 * time.Minute)
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if n, err := h.records.StartHeld(ctx); err != nil || n != 1 {
		t.Fatalf("started %d, %v", n, err)
	}
	b, _, _ = h.records.Task(ctx, b.ID)
	h.mu.Lock()
	start := h.submitted[len(h.submitted)-1]
	h.mu.Unlock()
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: start, Number: 1, Name: dispatch.AttemptName(start.ID, 1)}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, b.Sessions[0]); !strings.Contains(s.Waited, "This session's start waited 25m0s for room") {
		t.Fatalf("the first session was told %q", s.Waited)
	}
	if ms := roomOf(t, h, b.Sessions[0]); len(ms) != 1 || ms[0] != (25*time.Minute).Milliseconds() {
		t.Fatalf("the room wait recorded: %v", ms)
	}
}

// roomOf is the room waits a session's lifecycle.session.starting events
// record, in milliseconds, for the waits' read (ADR 0132); each
// says its agent.
func roomOf(t *testing.T, h *harness, session string) []int64 {
	t.Helper()
	var out []int64
	for _, e := range h.mem.Events() {
		if e.Type != records.SessionPrefix+"starting" || e.Subject != session {
			continue
		}
		var d struct {
			Detail struct {
				Agent  string `json:"agent"`
				RoomMS *int64 `json:"room_ms"`
			} `json:"detail"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.Detail.RoomMS == nil {
			continue
		}
		if d.Detail.Agent != "builder" {
			t.Errorf("a room wait of agent %q", d.Detail.Agent)
		}
		out = append(out, *d.Detail.RoomMS)
	}
	return out
}

// At a limit the session's wrap-up turn is not held for room, and its
// cut is reckoned from that turn's start, not from the request: a session
// idle when asked, whose wake waited, still has the whole of it.
func TestR7_AWrapUpTurnIsNotHeldAndItsCutCountsFromIt(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := h.task("a").Sessions[0]
	bt := h.task("b")
	h.pod("pa", a)
	h.records.MaxLive = 1
	b := bt.Sessions[0]
	h.pod("pb", b)
	h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindHot})
	if err := h.records.Observe(ctx, map[string]records.Seen{b: {Seq: 1, Agent: "builder", Last: h.now, Weighted: bt.Budget}}); err != nil {
		t.Fatal(err)
	}
	if asked, _, err := h.records.Handovers(ctx); err != nil || asked != 1 {
		t.Fatalf("asked %d, %v", asked, err)
	}
	// a holds the one place; b's wake to wrap up starts all the same.
	h.now = h.now.Add(9 * time.Minute)
	if err := h.starter.Start(ctx, wakeOf(b, "message-run/wrap", h.now)); err != nil {
		t.Fatalf("a wrap-up wake past the limit: %v", err)
	}
	h.pod("pb2", b)
	h.runner.Report(ctx, "builder", "pb2", Report{Session: b, Kind: KindPod, Lifecycle: Woken})
	h.runner.Report(ctx, "builder", "pb2", Report{Session: b, Kind: KindTurn})
	s, _, _ := h.records.Session(ctx, b)
	if s.HandoverAsked == nil || !s.HandoverAsked.Turn.Equal(h.now) {
		t.Fatalf("the wrap-up turn's start: %+v", s.HandoverAsked)
	}
	h.now = h.now.Add(9 * time.Minute)
	if _, n, err := h.records.Handovers(ctx); err != nil || n != 0 {
		t.Fatalf("cut %d into its wrap-up turn (18 after the request): %v", n, err)
	}
	h.now = h.now.Add(time.Minute)
	if _, n, err := h.records.Handovers(ctx); err != nil || n != 1 {
		t.Fatalf("not cut at the end of its wrap-up turn: %d, %v", n, err)
	}
	if s, _, _ = h.records.Session(ctx, b); s.Cut != records.ByBudget {
		t.Fatalf("cut %q", s.Cut)
	}
}
