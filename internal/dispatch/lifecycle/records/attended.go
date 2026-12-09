package records

import (
	"context"
	"slices"
	"time"
)

// childCeiling is the most a child of a task with no budget may be given
// by an agent's session: its agent's addsBudget, else the message budget
// (ADR 0118).
func (s *Service) childCeiling(agent string) int64 {
	if g, ok := s.Creators[agent]; ok && g.Budget > 0 {
		return g.Budget
	}
	return s.messageBudget()
}

// Attach is a person's terminal at the session: an ask to end its pod for
// another's attach no longer holds (ADR 0118).
func Attach(x *Session, at *Attachment) {
	x.Attached, x.Yield = at, nil
}

// YieldFor is how long an ask to end for his attach holds unless it is
// asked again: past it he has given up waiting (ADR 0118).
const YieldFor = 5 * time.Minute

// Yielding says what a session's idle pod is asked: to end for another's
// attach to the full pool (ADR 0118); "" for nothing. Its supervisor
// ends it only if it is idle, nobody is at it and no command runs.
func (s *Service) Yielding(ctx context.Context, id string) (string, error) {
	ss, ok, err := s.Store.Session(ctx, id)
	if err != nil || !ok || ss.Yield == nil || ss.Attached != nil || ss.Tier != TierPod || s.now().Sub(ss.Yield.At) > YieldFor {
		return "", err
	}
	// Only while his wake that asked still waits for its place.
	w, ok, err := s.Store.Session(ctx, ss.Yield.For)
	if err != nil || !ok || !slices.ContainsFunc(w.Wakes, func(k Wake) bool { return k.Kind == WakeAttach && k.Room == id }) {
		return "", err
	}
	return "suspended for the owner's attach to session " + ss.Yield.For + ": the pool of his conversations' pods is full", nil
}
