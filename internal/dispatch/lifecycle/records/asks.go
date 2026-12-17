package records

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// A task's ask for more, answered by the one it went to in one short
// command (ADR new-carman-give): the task keeps its latest ask, by the
// id of the message that carried it, with what it asked; Give gives that,
// Refuse marks it refused (the words go as the answerer's own message),
// and whatever the task is given answers it.

// TaskAsk is a task's latest ask for more: the message that carried it,
// when, the asking session, to whom it went, what it asked, and how it
// was answered (empty while it is open).
type TaskAsk struct {
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	Session string    `json:"session"`
	To      string    `json:"to"`
	More    More      `json:"more"`
	// Answer: AskGiven (a grant after which the task has all it asked,
	// given as asked or not) or AskRefused; AnsweredBy who (owner, place/NAME,
	// agent/NAME).
	Answer     string    `json:"answer,omitempty"`
	AnsweredBy string    `json:"answered_by,omitempty"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
}

// How an ask was answered.
const (
	AskGiven   = "given"
	AskRefused = "refused"
)

// An ask's state as AskView says it: open, or why it is not.
const (
	AskOpen     = "open"
	AskReplaced = "replaced" // the task asked again since
	AskSettled  = "settled"  // the task is finished
	AskUnknown  = "unknown"  // not on the task's record: asked before asks were kept
)

// TaskAsked's data says the ask's message; TaskAskRefused records a no.
const TaskAskRefused = "lifecycle.task.ask.refused"

// AskView is an ask as the owner's commands show it: whose, what, to
// whom, its state (AskOpen, AskGiven, AskRefused, AskReplaced,
// AskSettled, AskUnknown) and, where it is not open, why in words; and
// where the task stands now.
type AskView struct {
	Message string    `json:"message"`
	Task    string    `json:"task"`
	Title   string    `json:"title"`
	Agent   string    `json:"agent"`
	Session string    `json:"session"`
	To      string    `json:"to"`
	At      time.Time `json:"at"`
	// What is asked, in words, and as the flags of dispatcher task
	// extend.
	What  string `json:"what"`
	Flags string `json:"flags"`
	// Words are the asker's, from the message (the API's to fill).
	Words      string    `json:"words,omitempty"`
	State      string    `json:"state"`
	Why        string    `json:"why,omitempty"`
	AnsweredBy string    `json:"answered_by,omitempty"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
	// Latest is the task's latest ask, where it is not this one.
	Latest    string `json:"latest,omitempty"`
	TaskState string `json:"task_state"`
	Budget    int64  `json:"budget,omitempty"`
	Standing  string `json:"standing,omitempty"`
}

// askOpen says why the ask by that message may not be given or refused
// now, or nil: the task's latest, not answered, and the task not
// finished. An answer, or a later ask, is said before the task's end.
func askOpen(t Task, msg string) error {
	switch {
	case msg != "" && t.Ask.Message != "" && t.Ask.Message != msg:
		return fmt.Errorf("%w: %s is not task %s's latest ask: it asked again since, by %s; answer that one", ErrInvalid, msg, t.ID, t.Ask.Message)
	case t.Ask.Message != "" && t.Ask.Answer != "":
		return fmt.Errorf("%w: ask %s of task %s was answered already: %s by %s at %s", ErrInvalid, t.Ask.Message, t.ID, t.Ask.Answer, t.Ask.AnsweredBy, t.Ask.AnsweredAt.UTC().Format(time.RFC3339))
	case Finished(t.State):
		return fmt.Errorf("%w: task %s is %s, so its ask is not given or refused: nothing waits on it", ErrInvalid, t.ID, t.State)
	case t.Ask.Message == "":
		return fmt.Errorf("%w: task %s has no ask on record (one asked before asks were kept is given with dispatcher task extend %s FLAGS)", ErrInvalid, t.ID, t.ID)
	}
	return nil
}

// covers says the task has, now, all its ask asked: a grant of part of it
// (a parent's budget for a child that asked the owner for children on the
// strongest model too) leaves the ask open.
func (s *Service) covers(t Task, m More) bool {
	return t.Budget >= m.Budget && !t.Deadline.Before(m.Deadline) &&
		(m.Children == 0 || s.childLimit(t) >= m.Children) && (m.Hard == 0 || s.hardLimit(t) >= m.Hard)
}

// readTx reads the store outside a transaction, for a view that changes
// nothing (where a task stands): an Update would hold the records it
// read and wake the pool loop, for a GET.
type readTx struct {
	ctx context.Context
	s   Store
	now time.Time
}

var errReadOnly = fmt.Errorf("%w: a view writes nothing", ErrInvalid)

func (r readTx) Task(id string) (Task, bool, error) { return r.s.Task(r.ctx, id) }
func (r readTx) Children(id string) ([]Task, error) {
	return r.s.Tasks(r.ctx, TaskFilter{Parent: id})
}
func (r readTx) Session(id string) (Session, bool, error)       { return r.s.Session(r.ctx, id) }
func (r readTx) Now() time.Time                                 { return r.now }
func (readTx) PutTask(Task) error                               { return errReadOnly }
func (readTx) MadeBy(string, time.Time) ([]Task, error)         { return nil, errReadOnly }
func (readTx) ChildrenMadeBy(string, time.Time) ([]Task, error) { return nil, errReadOnly }
func (readTx) LiveSessions(string) ([]Session, error)           { return nil, errReadOnly }
func (readTx) PutSession(Session) error                         { return errReadOnly }
func (readTx) Append(dispatch.Event) error                      { return errReadOnly }

// askView is an ask by a message (the task's latest where msg is ""), as of
// the task t.
func (s *Service) askView(ctx context.Context, t Task, msg string) (AskView, error) {
	v := AskView{Message: msg, Task: t.ID, Title: t.Title, Agent: t.Agent, TaskState: t.State, Budget: t.Budget}
	if msg == "" {
		v.Message = t.Ask.Message
	}
	if v.Message != "" && v.Message == t.Ask.Message {
		a := t.Ask
		v.Session, v.To, v.At, v.What, v.Flags = a.Session, a.To, a.At, a.More.words(), a.More.flags()
		v.AnsweredBy, v.AnsweredAt = a.AnsweredBy, a.AnsweredAt
	}
	if v.Message == "" {
		return v, fmt.Errorf("%w: task %s has no ask on record", ErrNotFound, t.ID)
	}
	switch err := askOpen(t, v.Message); {
	case err == nil:
		v.State = AskOpen
	case t.Ask.Message != "" && v.Message != t.Ask.Message:
		v.State, v.Why, v.Latest = AskReplaced, err.Error(), t.Ask.Message
	case t.Ask.Message != "" && t.Ask.Answer != "":
		v.State, v.Why = t.Ask.Answer, err.Error()
	case Finished(t.State):
		v.State, v.Why = AskSettled, err.Error()
	default:
		v.State, v.Why = AskUnknown, err.Error()
	}
	st, err := s.standing(readTx{ctx, s.Store, s.now()}, t, s.now())
	v.Standing = st
	return v, err
}

// AskOf is an ask by its message's id, of task id (its latest with msg
// ""), as the owner, his machine or an agent that may read the task sees
// it.
func (s *Service) AskOf(ctx context.Context, c message.Caller, id, msg string) (AskView, error) {
	if err := readable(c); err != nil {
		return AskView{}, err
	}
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil {
		return AskView{}, err
	}
	if !ok || !visible(c, t) {
		return AskView{}, fmt.Errorf("%w: no task %s", ErrNotFound, id)
	}
	return s.askView(ctx, t, msg)
}

// Asks are the open asks that went to the owner, newest first: the
// tasks not finished whose latest ask is not answered. Only the owner's
// and his machine's to read.
func (s *Service) Asks(ctx context.Context, c message.Caller) ([]AskView, error) {
	if !c.Owner && !c.Host {
		return nil, fmt.Errorf("%w: the owner's asks are read by the owner and his machine", ErrForbidden)
	}
	ts, err := s.Store.Tasks(ctx, TaskFilter{})
	if err != nil {
		return nil, err
	}
	var out []AskView
	for _, t := range ts {
		if t.Ask.Message == "" || t.Ask.To != message.Owner || askOpen(t, "") != nil {
			continue
		}
		v, err := s.askView(ctx, t, "")
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b AskView) int { return b.At.Compare(a.At) })
	return out, nil
}

// Give gives task id what its ask by that message asked (its latest with
// msg ""), as dispatcher task extend does, by Grant's rules; refused,
// saying why, where the ask is answered, replaced or its task finished.
func (s *Service) Give(ctx context.Context, c message.Caller, session, id, msg string) (Task, error) {
	if msg == "" {
		t, ok, err := s.Store.Task(ctx, id)
		if err != nil {
			return Task{}, err
		}
		if !ok {
			return Task{}, fmt.Errorf("%w: no task %s", ErrNotFound, id)
		}
		if t.Ask.Message == "" {
			return Task{}, askOpen(t, "")
		}
		msg = t.Ask.Message
	}
	return s.grant(ctx, c, session, id, More{}, msg)
}

// Refuse marks task id's ask by that message (its latest with msg "")
// refused, by whoever may give the task more; it gives the ask as it
// was, whose session the answerer's words go to. A later Give of it is
// refused. It does not let the session ask again before its hour: a no
// is not more.
func (s *Service) Refuse(ctx context.Context, c message.Caller, session, id, msg string) (TaskAsk, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return TaskAsk{}, err
	}
	var out TaskAsk
	_, err = s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if err := askOpen(*t, msg); err != nil {
			return "", nil, err
		}
		byParent := a.task != "" && a.task == t.Parent
		byMaker := s.maker(*t) != "" && s.maker(*t) == a.who
		if !a.owns && !byParent && !byMaker {
			return "", nil, fmt.Errorf("%w: an ask is refused by whoever may give the task more: the owner, his machine, its parent task's session, or the agent that made it", ErrForbidden)
		}
		t.Ask.Answer, t.Ask.AnsweredBy, t.Ask.AnsweredAt = AskRefused, a.who, tx.Now()
		out = t.Ask
		return TaskAskRefused, map[string]any{"ask": t.Ask.Message, "by": a.who}, nil
	})
	return out, err
}

// Unrefuse takes back a refusal whose words could not be sent: the ask is
// open again, as it was.
func (s *Service) Unrefuse(ctx context.Context, id, msg string) error {
	_, err := s.act(ctx, id, func(_ Tx, t *Task) (string, map[string]any, error) {
		if t.Ask.Message != msg || t.Ask.Answer != AskRefused {
			return "", nil, nil
		}
		t.Ask.Answer, t.Ask.AnsweredBy, t.Ask.AnsweredAt = "", "", time.Time{}
		return TaskAskRefused, map[string]any{"ask": msg, "undone": "its words were not sent"}, nil
	})
	return err
}

// RefusalWords are what the asking session is told of a no: which ask,
// and the answerer's words, or that none were given.
func RefusalWords(task string, a TaskAsk, words string) string {
	words = strings.TrimSpace(words)
	head := fmt.Sprintf("No to your ask for more for task %s (%s).", task, a.More.words())
	if words == "" {
		return head + " Go on within what the task has, or finish with what is done."
	}
	return head + " " + words
}
