package records

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// While the owner is away from his conversation (ADR 0118), it and all it
// makes spend at most the away budget: its own headless turns, and the
// children its session makes and the budgets it extends while nobody is
// attached, each reserved out of what is left. Past it the conversation's
// turn is cut and its pod ended, and what is written to it waits for him.
// His next attach starts the count again.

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
	x.Attached, x.Away = at, nil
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
			left, err := s.awayLeft(tx, t, ss, since)
			if err != nil || left > 0 {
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
			left, err := s.awayLeft(tx, t, ss, since)
			if err != nil || left > 0 {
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
			if stop = ss.Tier == TierPod || ss.Tier == TierHeld; stop {
				ss.Cut = AwayCut + words
			}
			if err := tx.PutSession(ss); err != nil {
				return err
			}
			return sessionEvent(tx, SessionAway, ss, map[string]any{"since": since, "used": a.Used, "left": left, "budget": s.awayBudget(), "stopped": stop})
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
