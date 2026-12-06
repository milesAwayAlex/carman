package records

import (
	"context"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// Events of a follow-up (ADR new-follow-up): a session of a finished task
// resumed to answer a message, and its end. The task stays finished.
const (
	TaskFollowUp      = "lifecycle.task.followup"
	TaskFollowUpEnded = "lifecycle.task.followup.ended"
)

// Outcomes of a follow-up.
const (
	FollowUpAnswered = "answered" // its pod went once the session had nothing more to do
	FollowUpCut      = "cut"      // its budget was spent: the dispatcher stopped the pod
	FollowUpFailed   = "failed"   // a turn of it failed (not tried again)
)

// FollowUp is a message answered by a session of a finished task, which
// resumes it from whatever tier it is on: who asked, when, what it may
// spend, and, once it has ended, what it used and how it ended.
type FollowUp struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
	// Message is the message that asked it.
	Message string `json:"message,omitempty"`
	// Session is the session that answers it: the task's latest.
	Session string `json:"session"`
	// From is the tier the session's storage was on when it was asked.
	From string `json:"from"`
	// Budget is what it may spend, weighted, from UsageAt, the session's
	// usage when it was asked.
	Budget  int64 `json:"budget"`
	UsageAt int64 `json:"usage_at"`
	// Failed is why a turn of it failed, if one did.
	Failed string `json:"failed,omitempty"`
	// Ended, Usage and Outcome, once it has ended.
	Ended   time.Time `json:"ended,omitzero"`
	Usage   int64     `json:"usage,omitempty"`
	Outcome string    `json:"outcome,omitempty"`
}

// Resumed is how a session of a finished task was resumed for a
// follow-up, until its pod has told it at its first turn: who asked, what
// the task was, what the follow-up may spend, and where its storage came
// back from.
type Resumed struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Was    string    `json:"was"`
	First  string    `json:"first,omitempty"`
	Budget int64     `json:"budget,omitempty"`
	// From is the tier its storage was on: hot, passed (its volume there),
	// cold (restored whole), archive (restored from what the archive kept:
	// Archive) or forgotten (nothing kept).
	From    string `json:"from"`
	Archive *Copy  `json:"archive,omitempty"`
}

// FollowUpFor resumes, for a message, the session that answers it when the
// message is for a session of a finished task: the task's latest session
// (the one the message is for, or the one that took the task over last,
// whose volume holds the earlier sessions' transcripts). It gives that
// session and true; false, doing nothing, when the session's task is not
// finished. A session whose follow-up is still on is given as it is,
// nothing more started: the message goes to it as to any running session.
// The task stays finished; the follow-up is bounded by FollowUpBudget.
//
// Not for a message from the dispatcher itself, from a session of the same
// task (a timed message a session asked for itself before it finished),
// nor an answer but the owner's (it waits with the session, read when the
// session is next resumed): those give an error that says why, and the
// message waits.
func (s *Service) FollowUpFor(ctx context.Context, session, from string, owner, answer bool, msg string) (string, bool, error) {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil || !ok {
		return "", false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok || !Finished(t.State) {
		return "", false, err
	}
	l := latest(t)
	if l == "" {
		return "", false, nil
	}
	if ls, ok, err := s.Store.Session(ctx, l); err != nil {
		return "", false, err
	} else if ok && ls.Ended.IsZero() {
		return l, true, nil // its follow-up is on
	}
	if from == "dispatcher" {
		return "", false, fmt.Errorf("%w: task %s is %s, and a message from the dispatcher does not resume its session", ErrForbidden, t.ID, t.State)
	}
	if strings.HasPrefix(from, "session/") {
		if fs, ok, err := s.Store.Session(ctx, strings.TrimPrefix(from, "session/")); err != nil {
			return "", false, err
		} else if ok && fs.Task == t.ID {
			return "", false, fmt.Errorf("%w: task %s is %s, and a message from its own session does not resume it", ErrForbidden, t.ID, t.State)
		}
	}
	if answer && !owner {
		return "", false, fmt.Errorf("%w: task %s is %s, and an answer does not resume its session: the answer waits with the session, which reads it when it is next resumed (by a new message)", ErrForbidden, t.ID, t.State)
	}
	return s.followUp(ctx, t.ID, from, msg)
}

// followUp resumes a finished task's latest session for a follow-up, in
// one transaction: its end cleared, the follow-up and what its next pod
// tells it put on its record. The task's state and result do not change.
func (s *Service) followUp(ctx context.Context, task, by, msg string) (string, bool, error) {
	var resumed string
	err := s.Store.Update(ctx, func(tx Tx) error {
		t, ok, err := tx.Task(task)
		if err != nil || !ok || !Finished(t.State) {
			return err
		}
		l := latest(t)
		ss, ok, err := tx.Session(l)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: task %s's latest session %s", ErrNotFound, t.ID, short(l))
		}
		resumed = l
		if ss.Ended.IsZero() {
			return nil // resumed meanwhile, by another message
		}
		now := tx.Now()
		first := ""
		if t.Result != nil {
			first = t.Result.First
		}
		fu := &FollowUp{At: now, By: by, Message: msg, Session: l, From: ss.Tier, Budget: s.followUpBudget(), UsageAt: ss.Usage}
		ss.Ended, ss.EndReason, ss.HandoverAsked, ss.Cut = time.Time{}, "", nil, ""
		ss.TurnFailed, ss.TurnError, ss.Retries, ss.RetriedAt = time.Time{}, "", 0, time.Time{}
		ss.FollowUp = fu
		ss.Resumed = &Resumed{At: now, By: by, Was: t.State, First: first, Budget: fu.Budget, From: ss.Tier}
		ss.Changed = now
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		return taskEvent(tx, TaskFollowUp, t, map[string]any{"by": by, "message": msg, "session": l, "tier": ss.Tier, "budget": fu.Budget})
	})
	if err != nil {
		return "", false, err
	}
	return resumed, resumed != "", nil
}

// EndFollowUp ends the follow-up a session answers, if one is on and the
// session has no pod (but at its budget, cut): its usage since it was
// asked and its outcome go on its task's FollowUps, and the session ends
// again, its tiers going on from there. Outcome "" is answered, or failed
// if a turn of it failed.
func (s *Service) EndFollowUp(ctx context.Context, id, outcome string) (bool, error) {
	ended := false
	err := s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil || !ok || ss.FollowUp == nil {
			return err
		}
		if outcome != FollowUpCut && (ss.Tier == TierPod || ss.Tier == TierHeld) {
			// A pod for it again (a message just after the last went):
			// the follow-up goes on, and ends when that pod goes.
			return nil
		}
		t, ok, err := tx.Task(ss.Task)
		if err != nil {
			return err
		}
		now := tx.Now()
		fu := *ss.FollowUp
		switch {
		case outcome != "":
		case fu.Failed != "":
			outcome = FollowUpFailed
		default:
			outcome = FollowUpAnswered
		}
		fu.Ended, fu.Usage, fu.Outcome = now, max(0, ss.Usage-fu.UsageAt), outcome
		ss.FollowUp, ss.Changed = nil, now
		if ss.Ended.IsZero() {
			ss.Ended, ss.EndReason = now, fmt.Sprintf("its task is %s; a follow-up by %s was %s", t.State, fu.By, outcome)
		}
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		ended = true
		if !ok {
			return nil
		}
		t.FollowUps = append(t.FollowUps, fu)
		t.Changed = now
		if err := tx.PutTask(t); err != nil {
			return err
		}
		return taskEvent(tx, TaskFollowUpEnded, t, map[string]any{"by": fu.By, "message": fu.Message, "session": id,
			"usage": fu.Usage, "outcome": outcome, "failed": fu.Failed})
	})
	return ended, err
}

// FollowUps is the minute's look at the follow-ups that are on: one that
// has spent its budget is ended, its pod stopped, and its asker told (the
// owner, or a session; an agent by name would be given a new task). It
// gives how many it cut.
func (s *Service) FollowUps(ctx context.Context) (int, error) {
	live, err := s.Store.Sessions(ctx, SessionFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ss := range live {
		fu := ss.FollowUp
		if fu == nil || ss.Usage-fu.UsageAt < fu.Budget {
			continue
		}
		if ok, err := s.EndFollowUp(ctx, ss.ID, FollowUpCut); err != nil {
			return n, err
		} else if !ok {
			continue
		}
		s.stop(ctx, []string{ss.ID})
		n++
		if s.Tell != nil && (fu.By == message.Owner || strings.HasPrefix(fu.By, "session/")) {
			body := fmt.Sprintf("Your follow-up to session %s (task %s, which stays finished) was stopped at its budget, %d weighted tokens (sessions.followUpBudget). "+
				"More work on that task is a new task that follows it: dispatcher task create 'TITLE' --agent %s --follows %s --done '...' --brief '...'.",
				ss.ID, ss.Task, fu.Budget, ss.Agent, ss.Task)
			if err := s.Tell(ctx, fu.By, body); err != nil {
				s.log("the asker of a follow-up stopped at its budget was not told", "session", ss.ID, "error", err)
			}
		}
	}
	return n, nil
}

// NoteFollowUpFailure notes on a session's record that a turn of its
// follow-up failed, if one is on: it is not tried again (the task is
// finished), and the follow-up ends failed when its pod goes.
func NoteFollowUpFailure(x *Session, why string) bool {
	if x.FollowUp == nil {
		return false
	}
	fu := *x.FollowUp
	fu.Failed = why
	x.FollowUp = &fu
	return true
}
