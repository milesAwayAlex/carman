package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// leavePod puts a session off its pod (suspended hot), which makes room.
func leavePod(t *testing.T, s *Service, id string) {
	t.Helper()
	must[Session](t)(s.SessionEvent(context.Background(), id, "hot", nil, func(x *Session) error { x.Tier = TierHot; return nil }))
}

// The waits for room of one agent are served in the order they began
// (ADR new-room-order): a task made when a place has just freed, before
// the minute's StartHeld came, waits behind the tasks that waited before
// it, and is not started ahead of them; StartHeld is asked for at once.
func TestR7NewTasksWaitBehindTheTasksThatWaitedForRoomFirst(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 1
	s.Kicks = make(chan struct{}, 1)
	ctx := context.Background()
	a := top(t, s, owner, "a")
	c.add(time.Second)
	b := top(t, s, owner, "b")
	if b.State != Waiting || !strings.HasPrefix(b.Waits, WaitsRoom) {
		t.Fatalf("b past the limit: %s %q", b.State, b.Waits)
	}
	// a leaves its pod: one place, which b waited for first.
	leavePod(t, s, a.Sessions[0])
	c.add(time.Second)
	late := top(t, s, owner, "late")
	if late.State != Waiting || len(late.Sessions) != 0 || !strings.Contains(late.Waits, "1 wait for room that began before this one") || !strings.Contains(late.Waits, "(sessions.maxLive: 1)") {
		t.Fatalf("a task made as a place freed, with b waiting before it: %s %q, sessions %v; want waiting behind b", late.State, late.Waits, late.Sessions)
	}
	select {
	case <-s.Kicks:
	default:
		t.Fatal("a task held behind a wait that has a place now did not ask for StartHeld at once")
	}
	if err := s.Room(ctx, "platform", "other"); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("room for a wake that would begin now, two waiting before it: %v", err)
	}
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	b, _, _ = s.Task(ctx, b.ID)
	late, _, _ = s.Task(ctx, late.ID)
	if b.State != Open || len(b.Sessions) != 1 || late.State != Waiting {
		t.Fatalf("after StartHeld: b %s %v, late %s; want b started, late waiting", b.State, b.Sessions, late.State)
	}
	leavePod(t, s, b.Sessions[0])
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	if late, _, _ = s.Task(ctx, late.ID); late.State != Open || len(late.Sessions) != 1 {
		t.Fatalf("late, its turn: %s %v", late.State, late.Sessions)
	}
}

// A wake held for room and a task waiting for its first session share
// the agent's one order: whichever began waiting first gets the next
// place. A held wake that is no longer tried (its pool's task gone)
// keeps no place from those after it.
func TestR7WakesAndNewTasksShareOneOrderOfWaitsForRoom(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 1
	s.Kicks = make(chan struct{}, 1)
	ctx := context.Background()
	w := top(t, s, owner, "w")
	ws := w.Sessions[0]
	leavePod(t, s, ws)
	a := top(t, s, owner, "a")
	// w's wake is held first.
	c.add(time.Second)
	if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a wake past the limit: %v", err)
	}
	held, _, _ := s.Session(ctx, ws)
	if held.RoomSince.IsZero() || held.RoomTried.IsZero() {
		t.Fatalf("the held wake's record: since %v, tried %v", held.RoomSince, held.RoomTried)
	}
	c.add(time.Second)
	b := top(t, s, owner, "b")
	leavePod(t, s, a.Sessions[0])
	// The place is w's: the minute's StartHeld leaves it, a new task
	// waits behind both, and the wake, tried again, takes it.
	if n := must[int](t)(s.StartHeld(ctx)); n != 0 || len(s.Kicks) != 0 {
		t.Fatalf("StartHeld started %d ahead of the held wake (kicked: %d); want none, and no kick of itself", n, len(s.Kicks))
	}
	c.add(time.Second)
	d := top(t, s, owner, "d")
	if d.State != Waiting || !strings.Contains(d.Waits, "2 waits for room that began before this one") {
		t.Fatalf("a task made behind a held wake and a waiting task: %s %q", d.State, d.Waits)
	}
	if len(s.Kicks) != 1 {
		t.Fatal("d, held behind b's wait with a place free, did not ask for StartHeld")
	}
	<-s.Kicks
	if err := s.WakeRoom(ctx, ws); err != nil {
		t.Fatalf("the held wake, first in the order: %v", err)
	}
	// As the runner does when the wake's pod starts.
	must[Session](t)(s.SessionEvent(ctx, ws, "starting", nil, func(x *Session) error {
		x.Tier, x.RoomSince, x.RoomTried = TierPod, time.Time{}, time.Time{}
		return nil
	}))
	leavePod(t, s, ws)
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	if b, _, _ = s.Task(ctx, b.ID); b.State != Open {
		t.Fatalf("b, which waited before d: %s", b.State)
	}
	if d, _, _ = s.Task(ctx, d.ID); d.State != Waiting {
		t.Fatalf("d, after b: %s", d.State)
	}

	// A wake held before d that is no longer tried gives d its place.
	c.add(time.Second)
	top(t, s, owner, "e") // waits too, after d
	b, _, _ = s.Task(ctx, b.ID)
	bs := b.Sessions[0]
	leavePod(t, s, bs)
	must[Session](t)(s.SessionEvent(ctx, bs, "held.long.ago", nil, func(x *Session) error {
		x.RoomSince, x.RoomTried = d.Created.Add(-time.Hour), d.Created.Add(-time.Hour)
		return nil
	}))
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with a stale held wake before d", n)
	}
	if d, _, _ = s.Task(ctx, d.ID); d.State != Open {
		t.Fatalf("d, behind a held wake not tried for an hour: %s", d.State)
	}
}

// A hand-over's next session takes its own task's place and is not held
// behind other waits; held for room after one, it waits in the order from
// then.
func TestR7AHandOverIsNotHeldBehindOtherWaits(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 2
	ctx := context.Background()
	a := top(t, s, owner, "a")
	top(t, s, owner, "b")
	c.add(time.Second)
	waiting := top(t, s, owner, "waiting")
	if waiting.State != Waiting {
		t.Fatalf("the third task: %s", waiting.State)
	}
	leavePod(t, s, a.Sessions[0])
	// a's own next session (as at a hand-over) is not held by waiting.
	if _, err := s.StartSession(ctx, a.ID, Profile{Model: "opus"}); err != nil {
		t.Fatalf("a task's next session behind another's wait: %v", err)
	}
}
