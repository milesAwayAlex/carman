package records

import (
	"context"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// Events of a follow-up (ADR 0101): a session of a finished task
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
// spend and to whom it is charged, what it has used, and, once it has
// ended, how it ended.
type FollowUp struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
	// Message is the message that asked it.
	Message string `json:"message,omitempty"`
	// Session is the session that answers it: the task's latest.
	Session string `json:"session"`
	// From is the tier the session's storage was on when it was asked.
	From string `json:"from"`
	// Charged is the open task of the session that asked it, whose usage
	// (and so its tree's budget) its usage counts to: work done for that
	// task. Empty for any other asker (the owner, his machine, a standing
	// session, an agent): its usage is on the finished task's record only,
	// and counts to no open tree.
	Charged string `json:"charged,omitempty"`
	// Budget is what it may spend, weighted: FollowUpBudget, or less, what
	// the charged task's tree had left when it was asked.
	Budget int64 `json:"budget"`
	// Usage is what it used, weighted; not counted to the finished task's
	// own usage.
	Usage int64 `json:"usage,omitempty"`
	// Failed is why a turn of it failed, if one did.
	Failed string `json:"failed,omitempty"`
	// Ended, Outcome and why it was cut, once it has ended.
	Ended   time.Time `json:"ended,omitzero"`
	Outcome string    `json:"outcome,omitempty"`
	Cut     string    `json:"cut,omitempty"`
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
	return s.followUpFor(ctx, session, from, owner, answer, true, msg)
}

// AnswerFor resumes, for the answering agent's answer to the dreamer's
// questions that counts (ADR 0121), the dreamer's session
// as FollowUpFor does for a new message, but charged to no open task: the
// answering agent's task, which asked it, is spent on answering, and the
// dreamer's work on the answer is its own follow-up, bounded by
// FollowUpBudget as an owner's answer is.
func (s *Service) AnswerFor(ctx context.Context, session, from, msg string) (string, bool, error) {
	return s.followUpFor(ctx, session, from, false, false, false, msg)
}

func (s *Service) followUpFor(ctx context.Context, session, from string, owner, answer, charge bool, msg string) (string, bool, error) {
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
	return s.followUp(ctx, t.ID, from, msg, charge)
}

// followUp resumes a finished task's latest session for a follow-up, in
// one transaction: its end cleared, the follow-up and what its next pod
// tells it put on its record. The task's state and result do not change.
func (s *Service) followUp(ctx context.Context, task, by, msg string, charge bool) (string, bool, error) {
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
		fu := &FollowUp{At: now, By: by, Message: msg, Session: l, From: ss.Tier, Budget: s.followUpBudget()}
		if charged, ok, err := chargedTask(tx, by); err != nil {
			return err
		} else if ok && charge {
			// Work done for the asker's task: within what its tree has left,
			// and not at all when a limit holds it.
			if why, words, over, err := s.limitOf(tx, charged, now); err != nil {
				return err
			} else if why != "" {
				return fmt.Errorf("%w: a follow-up asked by %s is charged to its task %s, and %s; the owner gives task %s more first", ErrForbidden, by, charged.ID, words, over)
			}
			room, err := roomOf(tx, charged)
			if err != nil {
				return err
			}
			if room >= 0 && room < fu.Budget {
				fu.Budget = room
			}
			fu.Charged = charged.ID
		}
		ss.Ended, ss.EndReason, ss.HandoverAsked, ss.Cut = time.Time{}, "", nil, ""
		ss.TurnFailed, ss.TurnError, ss.Retries, ss.RetriedAt, ss.TurnPod = time.Time{}, "", 0, time.Time{}, ""
		ss.TurnLimited, ss.TurnResets = false, time.Time{}
		ss.FollowUp = fu
		ss.Resumed = &Resumed{At: now, By: by, Was: t.State, First: first, Budget: fu.Budget, From: ss.Tier}
		// From forgotten nothing of the volume was kept: the conversation
		// the harness chose (Codex's) is not on the new volume, and the
		// follow-up begins another, the one case where a session has a
		// second conversation (ADR 0148, decision 8). On any other tier
		// the conversation comes back with the volume, and stays. The
		// last request and prompt were the lost conversation's: cleared
		// with it, so that no compaction is asked for a conversation
		// that has not begun (the new one's are taken once it is on
		// record).
		data := map[string]any{"by": by, "message": msg, "session": l, "tier": ss.Tier, "budget": fu.Budget, "charged": fu.Charged}
		if ss.Tier == TierForgotten && ss.Conversation != "" {
			data["conversation_cleared"] = ss.Conversation
			ss.Conversation, ss.LastRequest, ss.PromptTokens = "", time.Time{}, 0
		}
		ss.Changed = now
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		return taskEvent(tx, TaskFollowUp, t, data)
	})
	if err != nil {
		return "", false, err
	}
	return resumed, resumed != "", nil
}

// FollowUpOf is the follow-up of a session's task that took a message:
// the one it asked, or else the one on when it came (at), which it reached
// as a running session; ended or not (Ended zero). False where none did
// (ADR 0121: what became of the dreamer's work on the
// answer that counted).
func (s *Service) FollowUpOf(ctx context.Context, session, msg string, at time.Time) (FollowUp, bool, error) {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil || !ok {
		return FollowUp{}, false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok {
		return FollowUp{}, false, err
	}
	all := append([]FollowUp{}, t.FollowUps...)
	for _, id := range t.Sessions {
		x, ok, err := s.Store.Session(ctx, id)
		if err != nil {
			return FollowUp{}, false, err
		}
		if ok && x.FollowUp != nil {
			all = append(all, *x.FollowUp)
		}
	}
	for _, fu := range all {
		if fu.Message == msg {
			return fu, true, nil
		}
	}
	for _, fu := range all {
		if !fu.At.After(at) && (fu.Ended.IsZero() || !fu.Ended.Before(at)) {
			return fu, true, nil
		}
	}
	return FollowUp{}, false, nil
}

// EndFollowUp ends the follow-up a session answers, if one is on and the
// session has no pod (but at its budget, cut): its outcome goes on its
// task's FollowUps, and the session ends again, its tiers going on from
// there. Outcome "" is answered, or failed if a turn of it failed. Messages
// for the session that are not delivered (one routed to it while its pod
// was going) are routed again, each a follow-up of its own.
func (s *Service) EndFollowUp(ctx context.Context, id, outcome string) (bool, error) {
	ended := false
	err := s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil || !ok || ss.FollowUp == nil {
			return err
		}
		ended, err = endFollowUp(tx, ss, outcome, "")
		return err
	})
	if err == nil && ended && outcome != FollowUpCut && s.Continued != nil {
		if err := s.Continued(ctx, id, id); err != nil {
			s.log("messages that waited for a session whose follow-up ended were not routed again", "session", id, "error", err)
		}
	}
	return ended, err
}

// endFollowUp ends a session's follow-up in a transaction: not while the
// session has a pod again (a message just after the last pod went), but
// at a cut.
func endFollowUp(tx Tx, ss Session, outcome, cut string) (bool, error) {
	if outcome != FollowUpCut && (ss.Tier == TierPod || ss.Tier == TierHeld) {
		return false, nil
	}
	t, ok, err := tx.Task(ss.Task)
	if err != nil {
		return false, err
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
	fu.Ended, fu.Outcome, fu.Cut = now, outcome, cut
	ss.FollowUp, ss.Changed = nil, now
	if ss.Ended.IsZero() {
		ss.Ended, ss.EndReason = now, fmt.Sprintf("its task is %s; a follow-up by %s was %s", t.State, fu.By, outcome)
	}
	if err := tx.PutSession(ss); err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	t.FollowUps = append(t.FollowUps, fu)
	t.Changed = now
	if err := tx.PutTask(t); err != nil {
		return false, err
	}
	return true, taskEvent(tx, TaskFollowUpEnded, t, map[string]any{"by": fu.By, "message": fu.Message, "session": ss.ID,
		"usage": fu.Usage, "charged": fu.Charged, "outcome": outcome, "failed": fu.Failed, "cut": cut})
}

// FollowUps is the minute's look at the follow-ups that are on: one that
// has spent its budget, or whose charged task a limit holds (its tree's
// budget spent by other work meanwhile, or its deadline passed), is ended,
// its pod stopped, and its asker told (the owner, or a session; an agent
// by name would be given a new task). It gives how many it cut.
func (s *Service) FollowUps(ctx context.Context) (int, error) {
	live, err := s.Store.Sessions(ctx, SessionFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, cur := range live {
		if cur.FollowUp == nil {
			continue
		}
		var cut *FollowUp
		var words string
		err := s.Store.Update(ctx, func(tx Tx) error {
			ss, ok, err := tx.Session(cur.ID)
			if err != nil || !ok || ss.FollowUp == nil {
				return err
			}
			fu := *ss.FollowUp
			switch {
			case fu.Usage >= fu.Budget:
				words = fmt.Sprintf("its budget, %d weighted tokens, is spent", fu.Budget)
			case fu.Charged != "":
				c, ok, err := tx.Task(fu.Charged)
				if err != nil || !ok {
					return err
				}
				if why, w, _, err := s.limitOf(tx, c, tx.Now()); err != nil {
					return err
				} else if why != "" {
					words = fmt.Sprintf("it is charged to task %s, and %s", c.ID, strings.TrimPrefix(w, "its "))
				}
			}
			if words == "" {
				return nil
			}
			if ended, err := endFollowUp(tx, ss, FollowUpCut, words); err != nil || !ended {
				return err
			}
			cut = &fu
			return nil
		})
		if err != nil {
			return n, err
		}
		if cut == nil {
			continue
		}
		s.stop(ctx, []string{cur.ID})
		n++
		if s.Tell != nil && (cut.By == message.Owner || strings.HasPrefix(cut.By, "session/")) {
			body := fmt.Sprintf("Your follow-up to session %s (task %s, which stays finished) was stopped: %s. "+
				"More work on that task is a new task that follows it: dispatcher task create 'TITLE' --agent %s --follows %s --done '...' --brief '...'.",
				cur.ID, cur.Task, words, cur.Agent, cur.Task)
			if err := s.Tell(ctx, cut.By, body); err != nil {
				s.log("the asker of a follow-up that was stopped was not told", "session", cur.ID, "error", err)
			}
		}
	}
	return n, nil
}

// chargedTask is the open task of the session an asker is, if it is one of
// these records' sessions: a follow-up it asks is work done for that task.
func chargedTask(tx Tx, by string) (Task, bool, error) {
	id, ok := strings.CutPrefix(by, "session/")
	if !ok {
		return Task{}, false, nil
	}
	as, ok, err := tx.Session(id)
	if err != nil || !ok {
		return Task{}, false, err
	}
	t, ok, err := tx.Task(as.Task)
	if err != nil || !ok || Finished(t.State) {
		return Task{}, false, err
	}
	return t, true, nil
}

// roomOf is the least any budget over a task has left (its own and each
// ancestor's, of what its tree used); -1 when none has a budget.
func roomOf(tx Tx, t Task) (int64, error) {
	room := int64(-1)
	for c := t; ; {
		if c.Budget > 0 {
			used, err := treeUsage(tx, c)
			if err != nil {
				return 0, err
			}
			if left := max(0, c.Budget-used); room < 0 || left < room {
				room = left
			}
		}
		if c.Parent == "" {
			return room, nil
		}
		p, ok, err := tx.Task(c.Parent)
		if err != nil || !ok {
			return room, err
		}
		c = p
	}
}

// chargeFollowUp says where weighted tokens a session used go, when its
// task is finished: to the follow-up that is on (or the latest of the
// session's that had begun by the request, for a record that arrives
// late), and to the task it is charged to; never to the finished task's
// own usage. It gives false for usage of no follow-up's (the task's last
// turn's, arriving after it finished), which counts to the task.
func chargeFollowUp(tx Tx, ss *Session, t *Task, last time.Time, w int64) (bool, error) {
	var charged string
	switch {
	case ss.FollowUp != nil && !last.Before(ss.FollowUp.At):
		fu := *ss.FollowUp
		fu.Usage += w
		ss.FollowUp, charged = &fu, fu.Charged
	default:
		i := -1
		for j, f := range t.FollowUps {
			if f.Session == ss.ID && !last.Before(f.At) {
				i = j
			}
		}
		if i < 0 {
			return false, nil
		}
		t.FollowUps[i].Usage += w
		charged = t.FollowUps[i].Charged
		if err := tx.PutTask(*t); err != nil {
			return false, err
		}
	}
	if charged != "" {
		c, ok, err := tx.Task(charged)
		if err != nil {
			return false, err
		}
		if ok {
			c.Usage += w
			if err := tx.PutTask(c); err != nil {
				return false, err
			}
		}
	}
	return true, nil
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
