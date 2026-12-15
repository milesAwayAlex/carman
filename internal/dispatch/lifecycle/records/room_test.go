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
// (ADR 0145): a task made when a place has just freed, before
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

// A task held after its hand-over for its storage's step waits for the
// step, not for room: it takes no place in its agent's order, nor stops
// StartHeld from starting the tasks after it; once the step is done it
// waits for room from then.
func TestR7AStorageWaitHoldsNoPlaceInTheOrder(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 2
	ctx := context.Background()
	x := top(t, s, owner, "x")
	first := running(t, s, x, "session-vol-1")
	must[Session](t)(s.SessionEvent(ctx, first.ID, "x", nil, func(ss *Session) error {
		ss.Tier, ss.Tiering = TierHot, &Tiering{Op: "copy", Ref: "copy-1", Started: time.Now()}
		return nil
	}))
	x = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, x.ID, "Done: A.", ""))
	if !waitsForStorage(x) || waitsForRoom(x) {
		t.Fatalf("handed over during a copy: %s %q", x.State, x.Waits)
	}
	c.add(time.Second)
	a := top(t, s, owner, "a")
	b := top(t, s, owner, "b")
	if a.State != Open || b.State != Open {
		t.Fatalf("two places, a task waiting for its storage: a %s, b %s %q; want both open", a.State, b.State, b.Waits)
	}
	c.add(time.Second)
	w := top(t, s, owner, "w")
	leavePod(t, s, a.Sessions[0])
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		x, _, _ = s.Task(ctx, x.ID)
		w, _, _ = s.Task(ctx, w.ID)
		t.Fatalf("StartHeld with a place and a storage wait: started %d; x %s %q %v; w %s", n, x.State, x.Waits, x.Sessions, w.State)
	}
	if w, _, _ = s.Task(ctx, w.ID); w.State != Open {
		t.Fatalf("w, behind no wait for room: %s %q", w.State, w.Waits)
	}
	// The step done, with no place: x waits for room from then, in order.
	must[Session](t)(s.SessionEvent(ctx, first.ID, "x", nil, func(ss *Session) error { ss.Tiering = nil; return nil }))
	c.add(time.Second)
	if n := must[int](t)(s.StartHeld(ctx)); n != 0 {
		t.Fatalf("started %d with no place", n)
	}
	x, _, _ = s.Task(ctx, x.ID)
	if !waitsForRoom(x) || !x.RoomSince.Equal(c.now()) {
		t.Fatalf("x, its step done: %s %q since %v; want waiting for room from now", x.State, x.Waits, x.RoomSince)
	}
	c.add(time.Second)
	late := top(t, s, owner, "late")
	leavePod(t, s, b.Sessions[0])
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	x, _, _ = s.Task(ctx, x.ID)
	late, _, _ = s.Task(ctx, late.ID)
	if x.State != Open || len(x.Sessions) != 2 || late.State != Waiting {
		t.Fatalf("x, waiting before late: x %s %v, late %s", x.State, x.Sessions, late.State)
	}
}

// A task held after its hand-over at a limit, and continued when it is
// given more or set open, waits for room from then, behind the waits
// before it; one that waited for room keeps its place when set open.
func TestR7AHeldTaskContinuedLaterWaitsInTheOrder(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 1
	ctx := context.Background()
	h := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, h, "session-vol-1")
	must0(t, s.Observe(ctx, map[string]Seen{first.ID: {Seq: 1, Agent: "platform", Last: time.Now(), Prompt: 10, Weighted: 1200}}))
	must[int](t)(func() (int, error) { n, _, err := s.Handovers(ctx); return n, err }())
	h = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, h.ID, "Done: half. Left: half.", ""))
	if !heldOver(h) || waitsForRoom(h) {
		t.Fatalf("held at its budget: %s %q", h.State, h.Waits)
	}
	c.add(time.Second)
	b := top(t, s, owner, "b")
	c.add(time.Second)
	w := top(t, s, owner, "w")
	if w.State != Waiting {
		t.Fatalf("w past the limit: %s", w.State)
	}
	leavePod(t, s, b.Sessions[0])
	c.add(time.Second)
	h = must[Task](t)(s.Extend(ctx, owner, h.ID, 5000, time.Time{}))
	if !waitsForRoom(h) || len(h.Sessions) != 1 || !strings.Contains(h.Waits, "began before this one") || !h.RoomSince.Equal(c.now()) {
		t.Fatalf("extended as a place freed, w waiting before it: %s %q, sessions %v, since %v; want waiting behind w", h.State, h.Waits, h.Sessions, h.RoomSince)
	}
	if n := must[int](t)(s.StartHeld(ctx)); n != 1 {
		t.Fatalf("started %d with room for one", n)
	}
	if w, _, _ = s.Task(ctx, w.ID); w.State != Open {
		t.Fatalf("w, first in the order: %s", w.State)
	}
	// Set open while it waits for room, it keeps its place: behind none,
	// before a task made after it.
	c.add(time.Second)
	late := top(t, s, owner, "late")
	leavePod(t, s, w.Sessions[0])
	h = must[Task](t)(s.SetState(ctx, owner, "", h.ID, Open, ""))
	late, _, _ = s.Task(ctx, late.ID)
	if h.State != Open || len(h.Sessions) != 2 || late.State != Waiting {
		t.Fatalf("set open, first in the order: h %s %v, late %s", h.State, h.Sessions, late.State)
	}
}

// A held wake is tried each second: what it reads decides, and only its
// first refusal and a try every roomTouch are written, for a write wakes
// the pool, which would try it again at once. One not tried for roomStale
// waits from its next try, as a new wait.
func TestR7AHeldWakeIsWrittenSeldom(t *testing.T) {
	s, m, c, _ := newService(t)
	s.MaxLive = 1
	ctx := context.Background()
	w := top(t, s, owner, "w")
	ws := w.Sessions[0]
	leavePod(t, s, ws)
	top(t, s, owner, "a")
	writes := func() int { return len(m.Events()) }
	if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
		t.Fatal(err)
	}
	held, _, _ := s.Session(ctx, ws)
	n := writes()
	for range 10 {
		c.add(time.Second)
		if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
			t.Fatal(err)
		}
	}
	if ss, _, _ := s.Session(ctx, ws); writes() != n || !ss.Changed.Equal(held.Changed) {
		t.Fatalf("ten tries within %v wrote %d events, changed %v -> %v", roomTouch, writes()-n, held.Changed, ss.Changed)
	}
	c.add(roomTouch)
	must0(t, func() error {
		if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
			return err
		}
		return nil
	}())
	if ss, _, _ := s.Session(ctx, ws); !ss.RoomTried.Equal(c.now()) || !ss.RoomSince.Equal(held.RoomSince) {
		t.Fatalf("a try after %v: tried %v, since %v", roomTouch, ss.RoomTried, ss.RoomSince)
	}
	c.add(roomStale + time.Second)
	if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
		t.Fatal(err)
	}
	if ss, _, _ := s.Session(ctx, ws); !ss.RoomSince.Equal(c.now()) {
		t.Fatalf("tried again after %v untried: since %v; want now", roomStale, ss.RoomSince)
	}
}

// A held wake whose turn has come but whose start waits for something
// else (a restore's turn) is tried each second and finds room: it keeps
// its place, and its wait, past two minutes.
func TestR7AWakeThatFoundRoomKeepsItsPlaceWhileItsStartWaits(t *testing.T) {
	s, _, c, _ := newService(t)
	s.MaxLive = 1
	ctx := context.Background()
	w := top(t, s, owner, "w")
	ws := w.Sessions[0]
	leavePod(t, s, ws)
	a := top(t, s, owner, "a")
	if err := s.WakeRoom(ctx, ws); !errors.Is(err, ErrNoRoom) {
		t.Fatal(err)
	}
	held, _, _ := s.Session(ctx, ws)
	c.add(10 * time.Second)
	x := top(t, s, owner, "x")
	c.add(10 * time.Second)
	leavePod(t, s, a.Sessions[0])
	for range 180 {
		c.add(time.Second)
		if err := s.WakeRoom(ctx, ws); err != nil {
			t.Fatalf("the wake, first in the order, at %v: %v", c.now().Sub(held.RoomSince), err)
		}
	}
	if n := must[int](t)(s.StartHeld(ctx)); n != 0 {
		t.Fatalf("StartHeld started %d ahead of a wake that found room 3m ago", n)
	}
	if x, _, _ = s.Task(ctx, x.ID); x.State != Waiting {
		t.Fatalf("x: %s", x.State)
	}
	if ss, _, _ := s.Session(ctx, ws); !ss.RoomSince.Equal(held.RoomSince) {
		t.Fatalf("its wait moved from %v to %v", held.RoomSince, ss.RoomSince)
	}
}
