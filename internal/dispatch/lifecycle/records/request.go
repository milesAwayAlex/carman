package records

import (
	"context"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// Whose words a task traces to (ADR new-root-giver): recorded on each
// task as it is made, from the caller's token and what began the turn of
// the session that made it.

// RequestOf is whose words the current turn of the caller's session
// traces to: the owner's token is his; a session of a task works on its
// task (its request, and what the session it took over from carried) and
// on whatever came into its turn; any other session's turn is as
// messaging has it.
func (s *Service) RequestOf(ctx context.Context, c message.Caller, session string) message.Request {
	return s.requestOf(ctx, c, session)
}

func (s *Service) requestOf(ctx context.Context, c message.Caller, session string) message.Request {
	now := s.now()
	switch {
	case c.Owner:
		return message.OwnerToken(now)
	case session == "" && c.Host:
		return message.Request{Root: "place/" + c.Agent, Cause: message.CauseToken, At: now}
	case session == "":
		return message.Unknown("made by agent " + c.Agent + "'s pod in no session it named")
	}
	var base *message.Base
	ss, ok, err := s.Store.Session(ctx, session)
	switch {
	case err != nil:
		return message.Unknown("its session's record could not be read: " + err.Error())
	case ok:
		b := s.baseOf(ctx, ss)
		base = &b
	}
	if s.OwnRequest == nil {
		r := message.Unknown("what began its session's turn is not known here")
		if base != nil && base.Always {
			r = message.Weakest(base.Request, r)
		}
		return r
	}
	return s.OwnRequest(ctx, c, session, base)
}

// baseOf is what a session of a task works on in every turn: its task's
// request, and, for one that took the task over, what the sessions before
// it carried, the latest that is not the owner's. A session of the
// owner's conversation works on no brief: what he typed there is his, and
// a turn he did not type is what began it, else not known.
func (s *Service) baseOf(ctx context.Context, ss Session) message.Base {
	t, ok, err := s.Store.Task(ctx, ss.Task)
	switch {
	case err != nil:
		return message.Base{Request: message.Unknown("its task's record could not be read: " + err.Error()), Always: true}
	case !ok:
		return message.Base{Request: message.Unknown("its task " + ss.Task + " is not on record"), Always: true}
	case t.Conversation():
		return message.Base{Request: message.Unknown("a turn of the owner's conversation " + t.Agent + "/" + t.Name + " that he did not type, and nothing the dispatcher handed began"), Own: t.Message}
	}
	r := requestOfTask(t).Through("task " + t.ID)
	if i := slices.Index(t.Sessions, ss.ID); i > 0 {
		r = message.Weakest(append([]message.Request{r}, s.carried(ctx, t, t.Sessions[:i])...)...)
	}
	return message.Base{Request: r, Always: true, Own: t.Message}
}

// carried is what the turns of these sessions of a task took in, beside
// its own message (their request is the task's); not known where it
// cannot be read.
func (s *Service) carried(ctx context.Context, t Task, sessions []string) []message.Request {
	if s.Carried == nil {
		return []message.Request{message.Unknown("what the sessions of task " + t.ID + " took in is not known here")}
	}
	var out []message.Request
	for _, id := range sessions {
		rs, err := s.Carried(ctx, id, t.Message)
		if err != nil {
			out = append(out, message.Unknown("what session "+short(id)+" of task "+t.ID+" took in could not be read: "+err.Error()))
			continue
		}
		out = append(out, rs...)
	}
	return out
}

// carriedBy is whose words what a task did traces to: its own request,
// and what every turn of its sessions took in, the latest that is not the
// owner's. A task's end carries it, never the request of whoever made it.
func (s *Service) carriedBy(ctx context.Context, t Task) message.Request {
	return message.Weakest(append([]message.Request{requestOfTask(t)}, s.carried(ctx, t, t.Sessions)...)...)
}

// woke is the request of a wake from the dispatcher that tells of task
// t: root the wake's own (a child's end, a task's end, the dispatcher's
// word), never the owner's, and what t did carried beside.
func (s *Service) woke(ctx context.Context, root, via string, t Task) message.Request {
	cause := root
	return message.Request{Root: root, Cause: cause, From: message.Dispatcher, At: s.now(),
		Via: via, Carries: s.carriedBy(ctx, t).Root}
}

// Typist is who the dispatcher knows is at a session's terminal now: the
// owner, or his machine, where the terminal its pod opened is one that
// he, or his machine, asked the dispatcher to go to; "" otherwise.
func (s *Service) Typist(ctx context.Context, session string) string {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil || !ok || ss.Attached == nil {
		return ""
	}
	switch by := ss.Attached.By; {
	case by == message.Owner:
		return message.RootOwner
	case strings.HasPrefix(by, "place/"):
		return message.RootMachine
	}
	return ""
}

// AttachedBy is who asked to go to a session that a terminal of its pod
// opened at: the latest ask, if the dispatcher gave him this pod within
// AttachAskedFor, and then not taken again.
func AttachedBy(x *Session, pod string, now time.Time) string {
	a := x.AttachAsked
	x.AttachAsked = nil
	if a == nil || a.Pod == "" || a.Pod != pod || now.Sub(a.At) > AttachAskedFor || a.At.After(now) {
		return ""
	}
	return a.By
}

// tellCarrying sends a message from the dispatcher carrying a request,
// or, where nothing carries one, as Tell (or TellIfRunning) does.
func (s *Service) tellCarrying(ctx context.Context, to, body string, r message.Request, ifRunning bool) error {
	switch {
	case s.TellCarrying != nil:
		return s.TellCarrying(ctx, to, body, r, ifRunning)
	case ifRunning && s.TellIfRunning != nil:
		return s.TellIfRunning(ctx, to, body)
	case !ifRunning && s.Tell != nil:
		return s.Tell(ctx, to, body)
	}
	return nil
}

// requestOfTask is a task's request, or unknown for one made before it
// was recorded.
func requestOfTask(t Task) message.Request {
	if t.Request != nil {
		return *t.Request
	}
	return message.Unknown("task " + t.ID + " was made before requests were recorded")
}

// requestMade is the request a task is made with: a schedule's routine's
// own; else what its maker said it was made of (a message, an item of the
// queue) or the records worked out for the caller; else unknown, the
// dispatcher's own making in his name included: what does not say is
// never his.
func requestMade(a actor, in NewTask, now time.Time) *message.Request {
	var r message.Request
	switch {
	case a.dispatcher && in.Routine != "":
		r = message.Request{Root: "routine:" + in.Routine, Cause: message.CauseRoutine, From: in.Routine, At: now}
	case in.Request != nil:
		r = *in.Request
	default:
		r = message.Unknown("made by " + a.who + ", which said no request")
	}
	return &r
}
