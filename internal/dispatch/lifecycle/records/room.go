package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The order of an agent's waits for room among its sessions with a pod
// (sessions.maxLive; ADR 0145). One order an agent: its tasks
// whose session waits for room (a first start, or the session that takes
// a task over after a hand-over) and its sessions whose wake is held for
// room, each from when it began waiting. A start or wake takes room only
// when, with the sessions that hold a pod, the waits before it still
// leave a place: one that comes when room has just freed waits behind
// those that waited first, however it came (a new task made, a wake
// tried again by the pool, the minute's StartHeld).

const (
	// roomStale is how long a held wake that is not tried again keeps its
	// place before others: its pool's task tries it each second while it
	// is held for room, and one gone (or waiting for a place in the pool,
	// or for disk) holds no place from the rest meanwhile. Tried again,
	// it waits from then, as a new wait.
	roomStale = 2 * time.Minute
	// roomTouch is how often a held wake's try is put on its record.
	roomTouch = 30 * time.Second
)

// roomWait is a wait for room: the task whose session waits, and since
// when.
type roomWait struct {
	task  string
	since time.Time
	// wake: a held wake of a session of the task, which its pool's
	// task starts; else the task's, which StartHeld starts.
	wake bool
}

// waitsForRoom says a task waits for room for its session: its first, or
// the one that takes it over after a hand-over.
func waitsForRoom(t Task) bool {
	return t.State == Waiting && strings.HasPrefix(t.Waits, WaitsRoom) && !waitsForStorage(t) && (len(t.Sessions) == 0 || heldOver(t))
}

// roomSinceOf is when a task's wait for room began: its making, for its
// first session (whose start is asked as it is made); for the session
// that takes it over, when it was set waiting for room (the hand-over's
// time, for a record from before that was kept).
func roomSinceOf(t Task) time.Time {
	if len(t.Sessions) == 0 {
		return t.Created
	}
	if !t.RoomSince.IsZero() {
		return t.RoomSince
	}
	if n := len(t.Handovers); n > 0 {
		return t.Handovers[n-1].At
	}
	return t.Changed
}

// heldWake says a session's wake is held for room and still tried (a
// session with a pod, an owner's conversation's, holds or waits for no
// place here).
func heldWake(ss Session, now time.Time) bool {
	// One held for disk (ADR 0141) waits for disk, not room.
	if !ss.Ended.IsZero() || ss.RoomSince.IsZero() || !ss.DiskSince.IsZero() || ss.Profile.Attended || ss.Tier == TierPod || ss.Tier == TierHeld {
		return false
	}
	return !roomGone(ss, now)
}

// roomGone says a session's wake held for room has not been tried for
// roomStale: it keeps no place, and tried again it waits from then.
func roomGone(ss Session, now time.Time) bool {
	tried := ss.RoomTried
	if tried.IsZero() {
		tried = ss.RoomSince
	}
	return now.Sub(tried) >= roomStale
}

// roomOrder is an agent's waits for room, oldest first: of its tasks,
// those that wait for room (waiting may be all of the agent's tasks), and
// of its sessions (live: those not ended), the wakes held.
func roomOrder(waiting []Task, live []Session, now time.Time) []roomWait {
	var out []roomWait
	for _, t := range waiting {
		if waitsForRoom(t) && !t.Conversation() {
			out = append(out, roomWait{task: t.ID, since: roomSinceOf(t)})
		}
	}
	for _, ss := range live {
		if heldWake(ss, now) {
			out = append(out, roomWait{task: ss.Task, since: ss.RoomSince, wake: true})
		}
	}
	slices.SortStableFunc(out, func(a, b roomWait) int {
		if c := a.since.Compare(b.since); c != 0 {
			return c
		}
		return strings.Compare(a.task, b.task)
	})
	return out
}

// ahead is the waits before one: how many, and how many of them are
// tasks' (which StartHeld starts, where a held wake starts itself).
type ahead struct{ waits, tasks int }

// aheadOf counts the waits of other tasks than task that began before
// since (the task's own, a wake of its session or the task itself, are
// not counted: they are the one asking).
func aheadOf(order []roomWait, task string, since time.Time) ahead {
	var a ahead
	for _, w := range order {
		if w.task == task {
			continue
		}
		if w.since.Before(since) || (w.since.Equal(since) && w.task < task) {
			a.waits++
			if !w.wake {
				a.tasks++
			}
		}
	}
	return a
}

// waitingOf are an agent's tasks that wait for room, read apart from the
// transaction that takes room: the order they give is the dispatcher's
// best knowledge, while the count of sessions with a pod, which the limit
// is, is the transaction's own.
func (s *Service) waitingOf(ctx context.Context, agent string) ([]Task, error) {
	all, err := s.Store.Tasks(ctx, TaskFilter{Agent: agent})
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, t := range all {
		if waitsForRoom(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// waitingFor are the tasks that wait for room of a task's agent, for a
// change that may continue the task (waitingOf); nil, logged, when they
// cannot be read: the task then goes before them, as before the order.
func (s *Service) waitingFor(ctx context.Context, id string) []Task {
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil || !ok {
		return nil
	}
	waiting, err := s.waitingOf(ctx, t.Agent)
	if err != nil {
		s.log("the tasks waiting for room were not read", "agent", t.Agent, "error", err)
	}
	return waiting
}

// roomWhy says why a start or wake of a session of task may not have a
// pod now, or "": the agent's sessions that hold a pod, of other tasks
// than task, and the waits before it leave no place. kick says there
// would be a place but for tasks waiting before it, which StartHeld may
// start now rather than at the minute (Kick).
func (s *Service) roomWhy(live []Session, agent, task string, a ahead) (why string, kick bool) {
	n := 0
	for _, ss := range live {
		// An owner's conversation's sessions are not counted (ADR 0118).
		if ss.Task != task && ss.Ended.IsZero() && !ss.Profile.Attended && (ss.Tier == TierPod || ss.Tier == TierHeld) {
			n++
		}
	}
	limit, by := s.maxLive(agent)
	if n+a.waits < limit {
		return "", false
	}
	if a.waits == 0 || n >= limit {
		return fmt.Sprintf("agent %s has %d sessions with a pod, as many as the installation lets it at once (%s: %d)", agent, n, by, limit), false
	}
	waits := "waits"
	if a.waits == 1 {
		waits = "wait"
	}
	return fmt.Sprintf("agent %s has %d sessions with a pod and %d %s for room that began before this one, which go first; the installation lets it %d at once (%s: %d)", agent, n, a.waits, waits, limit, by, limit), a.tasks > 0
}

// roomAt says whether a session of task may have a pod now, in its
// agent's order of waits for room as one that began waiting at since:
// ErrNoRoom, with why, when it may not. StartHeld's own asking (held)
// kicks nothing: it is what a kick asks for.
func (s *Service) roomAt(ctx context.Context, agent, task string, since time.Time, held bool) error {
	waiting, err := s.waitingOf(ctx, agent)
	if err != nil {
		return err
	}
	live, err := s.Store.Sessions(ctx, SessionFilter{Agent: agent})
	if err != nil {
		return err
	}
	why, kick := s.roomWhy(live, agent, task, aheadOf(roomOrder(waiting, live, s.now()), task, since))
	if why != "" {
		if kick && !held {
			s.Kick()
		}
		return fmt.Errorf("%w: %s", ErrNoRoom, why)
	}
	return nil
}

// WakeRoom says whether a wake of a session may have a pod now, in its
// agent's order of waits for room (ErrNoRoom when it may not). Held, the
// session's record says since when (RoomSince, and
// lifecycle.session.room.waiting once) and when it was last tried
// (RoomTried), which keeps its place before later waits. It is asked at
// each try of the wake (each second while it is held): it decides on what
// it reads, and writes only the first refusal and a try every roomTouch,
// for a write wakes the pool, which would try it again at once.
func (s *Service) WakeRoom(ctx context.Context, id string) error {
	ss, ok, err := s.Store.Session(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: no session %s", ErrNotFound, id)
	}
	waiting, err := s.waitingOf(ctx, ss.Agent)
	if err != nil {
		return err
	}
	live, err := s.Store.Sessions(ctx, SessionFilter{Agent: ss.Agent})
	if err != nil {
		return err
	}
	now := s.now()
	// A wake not tried for a while (its start gone, or held in the pool
	// or for disk) waits from now, as a new one.
	fresh := ss.RoomSince.IsZero() || roomGone(ss, now)
	since := ss.RoomSince
	if fresh {
		since = now
	}
	why, kick := s.roomWhy(live, ss.Agent, ss.Task, aheadOf(roomOrder(waiting, live, now), ss.Task, since))
	if why == "" {
		if !ss.RoomSince.IsZero() && now.Sub(ss.RoomTried) >= roomTouch {
			// Its place found, its start may still wait (a restore's
			// turn): tried, it keeps the place.
			return s.touchWake(ctx, id)
		}
		return nil
	}
	if kick {
		s.Kick()
	}
	held := fmt.Errorf("%w: %s", ErrNoRoom, why)
	if !fresh && now.Sub(ss.RoomTried) < roomTouch {
		return held
	}
	if err := s.holdWake(ctx, id, held.Error()); err != nil {
		return errors.Join(held, err)
	}
	return held
}

// touchWake puts on a held wake's record that it was tried and found
// room (RoomTried), keeping since when it waits.
func (s *Service) touchWake(ctx context.Context, id string) error {
	return s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil || !ok || ss.RoomSince.IsZero() {
			return err
		}
		now := tx.Now()
		ss.RoomTried, ss.Changed = now, now
		return tx.PutSession(ss)
	})
}

// holdWake puts a held wake's try on its session's record: when it was
// tried (RoomTried) and, first held or held again after it was not tried
// for a while, since when (RoomSince, with lifecycle.session.room.waiting).
func (s *Service) holdWake(ctx context.Context, id, why string) error {
	return s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil || !ok {
			return err
		}
		now := tx.Now()
		first := ss.RoomSince.IsZero() || roomGone(ss, now)
		if first {
			ss.RoomSince = now
		}
		ss.RoomTried, ss.Changed = now, now
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		if !first {
			return nil
		}
		return sessionEvent(tx, SessionPrefix+"room.waiting", ss, map[string]any{"detail": map[string]any{"why": why}})
	})
}

// Kick asks for StartHeld at once (Kicks): a start or wake found a place
// that tasks waiting before it are to have, which StartHeld starts, and
// they need not wait for the minute.
func (s *Service) Kick() {
	if s.Kicks == nil {
		return
	}
	select {
	case s.Kicks <- struct{}{}:
	default:
	}
}
