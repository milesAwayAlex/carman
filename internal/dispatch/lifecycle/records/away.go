package records

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// While the owner is away from his conversation (ADR 0118), it and all it
// makes spend within the away budget: its own headless turns, and the
// children its session makes and the budgets it extends while nobody is
// attached. A grant is reserved out of what is left (the budget less what
// was used and what the children hold); spent is decided by use alone
// (its own and its counted children's), so a turn that delegates what is
// left goes on. Past it the conversation's turn is cut and its pod ended,
// and what is written to it waits for him. His next attach starts the
// count again.

// Away is a conversation's session's count since he left: since when, what
// its own turns used since, and when the budget was found spent.
type Away struct {
	Since time.Time `json:"since"`
	Used  int64     `json:"used,omitempty"`
	Spent time.Time `json:"spent,omitzero"`
}

// AwayCut begins a session's Cut when its away budget stopped it.
const AwayCut = "away budget: "

// SessionAway is the event of a conversation's away budget found spent.
const SessionAway = SessionPrefix + "away.spent"

func (s *Service) awayBudget() int64 {
	if s.AwayBudget > 0 {
		return s.AwayBudget
	}
	return 20_000_000
}

// awayOf is since when a session's away count runs: an owner's
// conversation's while nobody is attached; false otherwise.
func awayOf(ss Session) (time.Time, bool) {
	switch {
	case !ss.Profile.Attended || ss.Attached != nil || !ss.Ended.IsZero():
		return time.Time{}, false
	case ss.Away != nil:
		return ss.Away.Since, true
	}
	return ss.Created, true
}

// Spent says the session's away budget was found spent while he is
// away: it takes no headless turn until his next attach.
func (ss Session) Spent() bool {
	_, away := awayOf(ss)
	return away && ss.Away != nil && !ss.Away.Spent.IsZero()
}

// Attach is a person's terminal at the session: an owner's conversation's
// away count is over, and a cut for it lifted (ADR 0118).
func Attach(x *Session, at *Attachment) {
	x.Attached, x.Away, x.Yield = at, nil, nil
	if strings.HasPrefix(x.Cut, AwayCut) {
		x.Cut = ""
	}
}

// Leave is the person's terminal gone from the session: an owner's
// conversation's away count starts.
func Leave(x *Session, now time.Time) {
	if x.Attached != nil && x.Profile.Attended {
		x.Away = &Away{Since: now}
	}
	x.Attached = nil
}

// conversationAway is a conversation task's latest session, and since when
// its away count runs; false when he is attached or it has no session.
func conversationAway(tx Tx, t Task) (Session, time.Time, bool, error) {
	if !t.Conversation() || Finished(t.State) || len(t.Sessions) == 0 {
		return Session{}, time.Time{}, false, nil
	}
	ss, ok, err := tx.Session(t.Sessions[len(t.Sessions)-1])
	if err != nil || !ok {
		return Session{}, time.Time{}, false, err
	}
	since, away := awayOf(ss)
	return ss, since, away, nil
}

// awayHeld is what a child holds of its parent conversation's away budget
// counted since then: what it reserves, less what it held before it was
// counted there (a child made while he was attached, extended while away).
func awayHeld(tx Tx, k Task, since time.Time) (int64, error) {
	if !k.AwayOf.Equal(since) {
		return 0, nil
	}
	n, err := reserved(tx, k)
	return max(0, n-k.AwayBase), err
}

// awayLeft is what is left of a conversation's away budget counted since
// then: less what its session used and what its children hold.
func (s *Service) awayLeft(tx Tx, t Task, ss Session, since time.Time) (int64, error) {
	left := s.awayBudget()
	if ss.Away != nil && ss.Away.Since.Equal(since) {
		left -= ss.Away.Used
	}
	kids, err := tx.Children(t.ID)
	if err != nil {
		return 0, err
	}
	for _, k := range kids {
		n, err := awayHeld(tx, k, since)
		if err != nil {
			return 0, err
		}
		left -= n
	}
	return left, nil
}

// awayUse is what a conversation and the children counted in its away
// budget used since then: its session's own use, and each child tree's
// use beyond what it had used when it was first counted.
func (s *Service) awayUse(tx Tx, t Task, ss Session, since time.Time) (int64, error) {
	var used int64
	if ss.Away != nil && ss.Away.Since.Equal(since) {
		used = ss.Away.Used
	}
	kids, err := tx.Children(t.ID)
	if err != nil {
		return 0, err
	}
	for _, k := range kids {
		if !k.AwayOf.Equal(since) {
			continue
		}
		n, err := treeUsage(tx, k)
		if err != nil {
			return 0, err
		}
		used += max(0, n-k.AwayUsed)
	}
	return used, nil
}

func (s *Service) awayWords(t Task) string {
	return fmt.Sprintf("the owner's conversation %s has spent what it may while he is away (sessions.attended.awayBudget: %d weighted tokens, with all it made since he left)", t.Name, s.awayBudget())
}

// childCeiling is the most a child of a task with no budget may be given
// by an agent's session: its agent's addsBudget, else the message budget
// (ADR 0118).
func (s *Service) childCeiling(agent string) int64 {
	if g, ok := s.Creators[agent]; ok && g.Budget > 0 {
		return g.Budget
	}
	return s.messageBudget()
}

// chargeAway counts weighted tokens a conversation's session used, its
// last request at last, to its away count when that came after he left
// (a tally that spans his leaving counts wholly by its last request).
func chargeAway(ss *Session, t Task, last time.Time, w int64) {
	since, away := awayOf(*ss)
	if !away || !t.Conversation() || Finished(t.State) || last.Before(since) {
		return
	}
	a := Away{Since: since}
	if ss.Away != nil {
		a = *ss.Away
	}
	a.Used += w
	ss.Away = &a
}

// AwaySpent says why a session's wakes wait for the owner: it is his
// conversation, he is away, and its away budget is spent.
func (s *Service) AwaySpent(ctx context.Context, id string) (string, bool, error) {
	// Most sessions are no conversation: looked at without a transaction.
	if cur, ok, err := s.Store.Session(ctx, id); err != nil || !ok {
		return "", false, err
	} else if _, away := awayOf(cur); !away {
		return "", false, nil
	}
	var words string
	spent := false
	err := s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil || !ok {
			return err
		}
		since, away := awayOf(ss)
		if !away {
			return nil
		}
		t, ok, err := tx.Task(ss.Task)
		if err != nil || !ok || Finished(t.State) {
			return err
		}
		if ss.Away == nil || ss.Away.Spent.IsZero() {
			used, err := s.awayUse(tx, t, ss, since)
			if err != nil || used < s.awayBudget() {
				return err
			}
		}
		words, spent = s.awayWords(t), true
		return nil
	})
	return words, spent, err
}

// AwayCuts is the minute's look at the owner's conversations he is away
// from: one past its away budget is marked spent, and its pod, if it has
// one, stopped; its turn is cut, not failed. It gives how many it stopped.
func (s *Service) AwayCuts(ctx context.Context) (int, error) {
	live, err := s.Store.Sessions(ctx, SessionFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, cur := range live {
		if _, away := awayOf(cur); !away || (cur.Away != nil && !cur.Away.Spent.IsZero()) {
			continue
		}
		stop := false
		err := s.Store.Update(ctx, func(tx Tx) error {
			ss, ok, err := tx.Session(cur.ID)
			if err != nil || !ok {
				return err
			}
			since, away := awayOf(ss)
			if !away || (ss.Away != nil && !ss.Away.Spent.IsZero()) {
				return nil
			}
			t, ok, err := tx.Task(ss.Task)
			if err != nil || !ok || Finished(t.State) {
				return err
			}
			used, err := s.awayUse(tx, t, ss, since)
			if err != nil || used < s.awayBudget() {
				return err
			}
			now := tx.Now()
			a := Away{Since: since}
			if ss.Away != nil {
				a = *ss.Away
			}
			a.Spent = now
			ss.Away, ss.Changed = &a, now
			words := s.awayWords(t)
			// A pod woken for him that he has not been at yet is his in
			// a moment: his attach lifts it all, and it is not ended
			// under him. Once he has left it, it is cut as any other.
			forHim := ss.PodKind == WakeAttach && !since.After(ss.LastWake)
			if stop = (ss.Tier == TierPod || ss.Tier == TierHeld) && !forHim; stop {
				ss.Cut = AwayCut + words
			}
			if err := tx.PutSession(ss); err != nil {
				return err
			}
			return sessionEvent(tx, SessionAway, ss, map[string]any{"since": since, "used": used, "own": a.Used, "budget": s.awayBudget(), "stopped": stop})
		})
		if err != nil {
			return n, err
		}
		if stop {
			s.stop(ctx, []string{cur.ID})
			n++
		}
	}
	return n, nil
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
