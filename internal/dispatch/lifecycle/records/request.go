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

// maxHandoverReach is how many sessions back a task's hand-overs are
// followed for what the session before carried.
const maxHandoverReach = 8

// RequestOf is whose words the current turn of the caller's session
// traces to: the owner's token is his; a session of a task works on its
// task (its request, and what the session it took over from carried) and
// on whatever came into its turn; any other session's turn is as
// messaging has it.
func (s *Service) RequestOf(ctx context.Context, c message.Caller, session string) message.Request {
	return s.requestOf(ctx, c, session, 0)
}

func (s *Service) requestOf(ctx context.Context, c message.Caller, session string, depth int) message.Request {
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
		b := s.baseOf(ctx, ss, depth)
		base = &b
	}
	if s.OwnRequest == nil {
		if base != nil {
			return base.Request
		}
		return message.Unknown("what began its session's turn is not on record")
	}
	return s.OwnRequest(ctx, c, session, base)
}

// baseOf is what a session of a task works on in every turn: its task's
// request, and, for one that took the task over, what the session before
// it carried at its end, the latest that is not the owner's.
func (s *Service) baseOf(ctx context.Context, ss Session, depth int) message.Base {
	t, ok, err := s.Store.Task(ctx, ss.Task)
	switch {
	case err != nil:
		return message.Base{Request: message.Unknown("its task's record could not be read: " + err.Error()), Always: true}
	case !ok:
		return message.Base{Request: message.Unknown("its task " + ss.Task + " is not on record"), Always: true}
	}
	r := message.Unknown("its task was made before requests were recorded")
	if t.Request != nil {
		r = *t.Request
	}
	r = r.Through("task " + t.ID)
	if i := slices.Index(t.Sessions, ss.ID); i > 0 && depth < maxHandoverReach {
		before := s.requestOf(ctx, message.Caller{Agent: ss.Agent}, t.Sessions[i-1], depth+1)
		r = message.Weakest(r, before)
	}
	return message.Base{Request: r, Always: true, Own: t.Message}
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
// opened at: the latest ask, if it was made within AttachAskedFor, and
// then not taken again.
func AttachedBy(x *Session, now time.Time) string {
	a := x.AttachAsked
	x.AttachAsked = nil
	if a == nil || now.Sub(a.At) > AttachAskedFor || a.At.After(now) {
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
// queue) or the records worked out for the caller; else the owner's for
// what the dispatcher makes in his name, and unknown for anything else.
func requestMade(a actor, in NewTask, now time.Time) *message.Request {
	var r message.Request
	switch {
	case a.dispatcher && in.Routine != "":
		r = message.Request{Root: "routine:" + in.Routine, Cause: message.CauseRoutine, From: in.Routine, At: now}
	case in.Request != nil:
		r = *in.Request
	case a.who == message.Owner:
		r = message.OwnerToken(now)
	default:
		r = message.Unknown("made by " + a.who + ", which said no request")
	}
	return &r
}
