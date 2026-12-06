package records

import (
	"context"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// TaskReopened: a finished task opened again, so that its session is
// resumed (ADR new-session-resume).
const TaskReopened = "lifecycle.task.reopened"

// Reopening is a finished task opened again: what it was, and who opened
// it and how.
type Reopening struct {
	At  time.Time `json:"at"`
	By  string    `json:"by"`
	Why string    `json:"why,omitempty"`
	// Message is the message whose arrival reopened it, if one did.
	Message string `json:"message,omitempty"`
	// Was, Result and Finished are what it was before.
	Was      string    `json:"was"`
	Result   *Result   `json:"result,omitempty"`
	Finished time.Time `json:"finished,omitzero"`
	// Session is the session resumed, or the one started to take it over
	// from a session that had handed it over.
	Session string `json:"session,omitempty"`
	// DeadlineDropped is its deadline, which had passed, and is no more.
	DeadlineDropped time.Time `json:"deadline_dropped,omitzero"`
	// Handed: a child whose parent had finished, handed to the owner by
	// the reopening; Unsettled: one whose parent is open, which settles
	// it again.
	Handed    bool `json:"handed,omitempty"`
	Unsettled bool `json:"unsettled,omitempty"`
}

// Resumed is how a session of a finished task was resumed, until its pod
// has told it at its first turn: who reopened its task and why, and where
// its storage came back from.
type Resumed struct {
	At    time.Time `json:"at"`
	By    string    `json:"by"`
	Why   string    `json:"why,omitempty"`
	Was   string    `json:"was"`
	First string    `json:"first,omitempty"`
	// From is the tier its storage was on: hot, passed (its volume there),
	// cold (restored whole), archive (restored from what the archive kept:
	// Archive) or forgotten (nothing kept).
	From    string `json:"from"`
	Archive *Copy  `json:"archive,omitempty"`
}

// Reopen opens a finished task again, for the owner or his machine
// (dispatcher task reopen): its latest session is resumed, told why; a
// budget, if given, is what it may spend from now, and a deadline its new
// one. Anyone who may write to the task's agent reopens one with a
// message to a session of it (ReopenFor).
func (s *Service) Reopen(ctx context.Context, c message.Caller, id, why string, budget int64, deadline time.Time) (Task, error) {
	a, err := s.actor(ctx, c, "")
	if err != nil {
		return Task{}, err
	}
	if !a.owns {
		return Task{}, fmt.Errorf("%w: a task is reopened by the owner or his machine; anyone who may write to its agent reopens it with a message to its session", ErrForbidden)
	}
	if budget < 0 {
		return Task{}, fmt.Errorf("%w: a budget is a number of weighted tokens", ErrInvalid)
	}
	t, resumed, err := s.reopen(ctx, a, id, why, "", budget, deadline)
	if err != nil || resumed == "" || s.Tell == nil {
		return t, err
	}
	body := fmt.Sprintf("Your task %s was reopened by %s", t.ID, a.who)
	if why = strings.TrimSpace(why); why != "" {
		body += ": " + why
	} else {
		body += "."
	}
	body += fmt.Sprintf("\nIt is open again: go on with it, and finish it again when it is done (dispatcher task finish %s done 'FIRST LINE').", t.ID)
	if err := s.Tell(ctx, message.SessionAddress(resumed), body); err != nil {
		s.log("a reopened task's session was not told", "task", t.ID, "session", resumed, "error", err)
	}
	return t, nil
}

// ReopenFor reopens the finished task of a session a message is for, by
// the message's sender (messaging's: a message to such a session resumes
// it): from the owner if owner. It gives false, doing nothing, when the
// session has not ended or its task is not finished. Not by the dispatcher
// itself nor a session of the same task (a timed message a session asked
// for itself before it finished): those wait, as for an ended session; nor
// a cancelled task but by the owner.
func (s *Service) ReopenFor(ctx context.Context, session, from string, owner bool, msg string) (Task, bool, error) {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil || !ok || ss.Ended.IsZero() {
		return Task{}, false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok || !Finished(t.State) {
		return t, false, err
	}
	if from == "dispatcher" {
		return t, false, fmt.Errorf("%w: task %s is %s, and a message from the dispatcher does not reopen it", ErrForbidden, t.ID, t.State)
	}
	if strings.HasPrefix(from, "session/") {
		if fs, ok, err := s.Store.Session(ctx, strings.TrimPrefix(from, "session/")); err != nil {
			return t, false, err
		} else if ok && fs.Task == t.ID {
			return t, false, fmt.Errorf("%w: task %s is %s, and a message from its own session does not reopen it", ErrForbidden, t.ID, t.State)
		}
	}
	t, _, err = s.reopen(ctx, actor{who: from, owns: owner}, t.ID, "a message for session "+short(session), msg, 0, time.Time{})
	return t, err == nil, err
}

// reopen opens a finished task again, and gives the session to be resumed
// ("" when the task waits for room or had no session). Its latest session
// is resumed with its conversation, on whatever tier it is; one that had
// handed the task over is followed by a new session, started with that
// hand-over. A task with a budget may spend budget more from now
// (MessageBudget when none is given); a deadline that passed is dropped.
// A child whose parent finished is handed to the owner; one whose parent
// is open is to be settled again, and its parent is told.
func (s *Service) reopen(ctx context.Context, a actor, id, why, msg string, budget int64, deadline time.Time) (Task, string, error) {
	why = strings.TrimSpace(strings.ReplaceAll(why, "\n", " "))
	var resumed, next string
	var tellParent, begin bool
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if !Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s; only a finished task is reopened", ErrInvalid, t.ID, t.State)
		}
		if t.State == Cancelled && !a.owns {
			first := ""
			if t.Result != nil {
				first = " (" + t.Result.First + ")"
			}
			return "", nil, fmt.Errorf("%w: task %s was cancelled%s; only the owner reopens a cancelled task", ErrForbidden, t.ID, first)
		}
		now := tx.Now()
		used, err := treeUsage(tx, *t)
		if err != nil {
			return "", nil, err
		}
		r := Reopening{At: now, By: a.who, Why: why, Message: msg, Was: t.State, Result: t.Result, Finished: t.Finished}
		switch {
		case budget > 0:
			t.Budget = used + budget
		case t.Budget > 0:
			t.Budget = used + s.messageBudget()
		}
		switch {
		case !deadline.IsZero():
			if !deadline.After(now) {
				return "", nil, fmt.Errorf("%w: the deadline %s has passed", ErrInvalid, deadline.Format(time.RFC3339))
			}
			t.Deadline = deadline.UTC()
		case !t.Deadline.IsZero() && !now.Before(t.Deadline):
			r.DeadlineDropped, t.Deadline = t.Deadline, time.Time{}
		}
		if t.Parent != "" {
			p, ok, err := tx.Task(t.Parent)
			if err != nil {
				return "", nil, err
			}
			switch {
			case ok && Finished(p.State):
				if t.Settled != Handed {
					t.Settled, r.Handed = Handed, true
				}
			case ok && t.Settled != "" && t.Settled != Handed:
				t.Settled, r.Unsettled, tellParent = "", true, true
			}
		}
		was := t.State
		t.State, t.Waits, t.Result, t.Finished = Open, "", nil, time.Time{}
		t.HandoverBase = len(t.Handovers)
		if lw, words, over, err := s.limitOf(tx, *t, now); err != nil {
			return "", nil, err
		} else if lw != "" {
			return "", nil, fmt.Errorf("%w: task %s is not reopened: %s; the owner gives task %s more first (dispatcher task extend, or reopen it with --budget or --deadline)", ErrInvalid, t.ID, words, over)
		}
		a.intervene(t, now, "reopened it: "+or(why, "no reason given"))
		data := map[string]any{"by": a.who, "was": was, "why": why, "message": msg, "budget": t.Budget, "deadline": t.Deadline}
		l := latest(*t)
		switch {
		case l == "":
			begin = true
		case heldOver(*t):
			// Its latest session handed the task over and none took it:
			// the next takes it over with that hand-over.
			n, err := s.continueHeld(tx, t)
			if err != nil {
				return "", nil, err
			}
			next, r.Session = n, n
			data["next"] = n
		default:
			ss, ok, err := tx.Session(l)
			if err != nil {
				return "", nil, err
			}
			if !ok {
				return "", nil, fmt.Errorf("%w: task %s's latest session %s", ErrNotFound, t.ID, short(l))
			}
			first := ""
			if r.Result != nil {
				first = r.Result.First
			}
			ss.Ended, ss.EndReason, ss.HandoverAsked, ss.Cut = time.Time{}, "", nil, ""
			ss.TurnFailed, ss.TurnError, ss.Retries, ss.RetriedAt = time.Time{}, "", 0, time.Time{}
			ss.Resumed = &Resumed{At: now, By: a.who, Why: why, Was: was, First: first, From: ss.Tier}
			ss.Changed = now
			if err := tx.PutSession(ss); err != nil {
				return "", nil, err
			}
			if err := sessionEvent(tx, SessionPrefix+"reopened", ss, map[string]any{"by": a.who, "tier": ss.Tier, "message": msg}); err != nil {
				return "", nil, err
			}
			resumed, r.Session = l, l
			data["session"] = l
		}
		t.Reopened = append(t.Reopened, r)
		return TaskReopened, data, nil
	})
	if err != nil {
		return t, "", err
	}
	if begin && s.Starter != nil {
		s.begin(ctx, t)
	}
	if next != "" {
		t = s.beginNext(ctx, t, next)
		resumed = next
	}
	if tellParent && s.Tell != nil {
		if p, ok, err := s.Store.Task(ctx, t.Parent); err == nil && ok && len(p.Sessions) > 0 {
			body := fmt.Sprintf("Your task %s's child %s (%s) was reopened by %s and is open again; settle it again once it finishes.", p.ID, t.ID, t.Title, a.who)
			if err := s.Tell(ctx, message.SessionAddress(p.Sessions[len(p.Sessions)-1]), body); err != nil {
				s.log("a reopened child was not told to its parent's session", "task", t.ID, "parent", p.ID, "error", err)
			}
		}
	}
	return t, resumed, nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
