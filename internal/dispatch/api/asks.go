package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// A task's ask for more, answered in one short command (ADR
// new-carman-give): read by the id of the message that carried it, or by
// its task's id for its latest; given as it was asked, or refused with
// the answerer's words sent to the asking session as his own message.

// AskAnswer is an answer to an ask: give, or no with words.
type AskAnswer struct {
	Action  string `json:"action"`
	Session string `json:"session,omitempty"`
	Words   string `json:"words,omitempty"`
}

// AskRefused is a no: the ask as it is now, and the message that told
// its session.
type AskRefused struct {
	Ask     records.AskView `json:"ask"`
	Message message.Result  `json:"message"`
}

// AskGiven is a give: the task as given more, and why the run limit held
// what tells its session so, where it did.
type AskGiven struct {
	Extended
	Ask records.AskView `json:"ask"`
}

func (s *Server) asks(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	out, err := l.Asks(r.Context(), callerOf(r))
	if out == nil && err == nil {
		out = []records.AskView{}
	}
	return out, lifecycleErr(err)
}

// askOf resolves what was given (an ask's message id, or a task's id for
// its latest ask) to the ask, with the asker's words from its message.
func (s *Server) askOf(ctx context.Context, l *records.Service, c message.Caller, id string) (records.AskView, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return records.AskView{}, fmt.Errorf("%w: say which ask: its message's id, or its task's", errBadRequest)
	}
	var m *message.Message
	task, msg := id, ""
	if !strings.HasPrefix(id, "t") {
		if s.Messages == nil {
			return records.AskView{}, fmt.Errorf("%w: this dispatcher carries no messages", errForbidden)
		}
		st, err := s.Messages.Status(ctx, c, id)
		if err != nil {
			return records.AskView{}, messageErr(err)
		}
		if st.Message.ID == "" {
			return records.AskView{}, fmt.Errorf("%w: no message %s", records.ErrNotFound, id)
		}
		if st.Message.From != message.Dispatcher || st.Message.Asks == nil || st.Message.Asks.Task == "" {
			return records.AskView{}, fmt.Errorf("%w: message %s carries no task's ask for more", errBadRequest, id)
		}
		m, task, msg = &st.Message, st.Message.Asks.Task, id
	}
	v, err := l.AskOf(ctx, c, task, msg)
	if err != nil && v.Task == "" {
		return v, lifecycleErr(err)
	}
	if m == nil && v.Message != "" && s.Messages != nil {
		if st, err := s.Messages.Status(ctx, c, v.Message); err == nil && st.Message.Asks != nil {
			m = &st.Message
		}
	}
	if m != nil {
		a := m.Asks
		v.Words = a.Words
		if v.What == "" {
			// Not the task's latest, or asked before asks were kept:
			// what it asked is its message's.
			v.What, v.Flags, v.Session, v.At, v.To = a.What, a.Flags, a.Session, m.Sent, m.To
		}
	}
	return v, lifecycleErr(err)
}

func (s *Server) ask(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	return s.askOf(r.Context(), l, callerOf(r), r.PathValue("id"))
}

func (s *Server) askAnswer(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	var in AskAnswer
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, c := r.Context(), callerOf(r)
	v, err := s.askOf(ctx, l, c, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "give":
		t, err := l.Give(ctx, c, in.Session, v.Task, v.Message)
		held := ""
		if h := (*records.Held)(nil); errors.As(err, &h) {
			held, err = h.Why, nil
		}
		if err != nil {
			return nil, lifecycleErr(err)
		}
		v.State, v.TaskState, v.Budget = records.AskGiven, t.State, t.Budget
		return AskGiven{Extended: Extended{Task: t, Held: held}, Ask: v}, nil
	case "no":
		if s.Messages == nil {
			return nil, fmt.Errorf("%w: this dispatcher carries no messages", errForbidden)
		}
		if len(in.Words) > 8<<10 {
			return nil, fmt.Errorf("%w: what you say is at most 8 KiB", errBadRequest)
		}
		a, err := l.Refuse(ctx, c, in.Session, v.Task, v.Message)
		if err != nil {
			return nil, lifecycleErr(err)
		}
		// Sent as the answerer's own message, answering the ask's, as
		// dispatcher send SESSION 'WHY' does.
		res, err := s.Messages.Send(ctx, c, in.Session, message.SessionAddress(a.Session), records.RefusalWords(v.Task, a, in.Words), v.Message)
		if err == nil && res.State == "refused" {
			err = fmt.Errorf("%w: the message was refused: %s", errBadRequest, res.Detail)
		}
		if err != nil {
			if e := l.Unrefuse(ctx, v.Task, v.Message); e != nil {
				return nil, fmt.Errorf("the no was not sent (%v), and the ask stays marked refused (%v)", err, e)
			}
			return nil, fmt.Errorf("the no was not sent, and the ask is open as it was: %w", messageErr(err))
		}
		v.State, v.AnsweredBy, v.AnsweredAt = records.AskRefused, a.AnsweredBy, a.AnsweredAt
		return AskRefused{Ask: v, Message: res}, nil
	}
	return nil, fmt.Errorf("%w: an answer to an ask is give or no", errBadRequest)
}
