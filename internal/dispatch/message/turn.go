package message

import (
	"context"
	"fmt"
)

// RequestOf is whose words the caller's session's current turn traces to
// (ADR new-root-giver): the owner's token is his; with no session, the
// caller as its token says; else the session's turn, read through the
// lifecycle where it knows the session (RootOf), else as messaging has it.
func (s *Service) RequestOf(ctx context.Context, c Caller, session string) Request {
	if s.RootOf != nil {
		return s.RootOf(ctx, c, session)
	}
	return s.OwnRequestOf(ctx, c, session, nil)
}

// OwnRequestOf is RequestOf as messaging alone reads it, with the base
// given for a session of a task (nil for any other): a session on the
// owner's machine has its place for a base, counted only where nothing
// came into its turn; any other's is not known.
func (s *Service) OwnRequestOf(ctx context.Context, c Caller, session string, base *Base) Request {
	now := s.now().UTC()
	switch {
	case c.Owner:
		return OwnerToken(now)
	case session == "" && c.Host:
		return Request{Root: "place/" + c.Agent, Cause: CauseToken, At: now}
	case session == "":
		return Unknown("made by agent " + c.Agent + "'s pod in no session it named")
	}
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil {
		return Unknown("its session's record could not be read: " + err.Error())
	}
	in := c.Agent + "/" + short(session)
	if ok && x.Name != "" {
		in = x.Agent + "/" + x.Name
	}
	b := Base{Request: Unknown("what began its session's turn is not on record")}
	switch {
	case base != nil:
		b = *base
	case c.Host:
		b.Request = Request{Root: "place/" + c.Agent, In: in}
	}
	if !ok {
		return b.Request
	}
	return x.TurnRequest(b, in)
}

// fold puts what a take handed a session into its turn (Session.took):
// written only where it changes something, so that a tool's take in a
// turn under way costs nothing more.
func (s *Service) fold(ctx context.Context, c Caller, session, how string, ms []Message) {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil || !ok {
		return
	}
	open := x.Turn != nil && x.Turn.Open
	begins := !open && (how == "prompt" || how == "tool" || how == "stop")
	if len(ms) == 0 && !begins {
		return
	}
	came := make([]Came, 0, len(ms))
	for _, m := range ms {
		came = append(came, Came{Message: m.ID, At: m.Sent, Request: m.RequestFor(session)})
	}
	typist := ""
	if begins && how == "prompt" && x.Kind == "interactive" {
		typist = s.typist(ctx, c, session)
	}
	now := s.now().UTC()
	if _, _, err := s.Store.AmendSession(ctx, session, func(y *Session) { y.took(how, typist, came, now) }); err != nil && s.Log != nil {
		s.Log.Warn("a session's turn was not recorded", "session", session, "error", err)
	}
}

// typist is who the dispatcher knows is at the session's terminal: on the
// owner's machine, his machine; else whom the lifecycle knows attached.
func (s *Service) typist(ctx context.Context, c Caller, session string) string {
	switch {
	case c.Host:
		return RootMachine
	case s.Typist != nil:
		return s.Typist(ctx, session)
	}
	return ""
}

// turnEnded marks a session's turn over: it said it is idle or ended.
func (s *Service) turnEnded(ctx context.Context, x Session) {
	if x.Turn == nil || !x.Turn.Open {
		return
	}
	if _, _, err := s.Store.AmendSession(ctx, x.ID, func(y *Session) {
		if y.Turn != nil {
			y.Turn.Open = false
		}
	}); err != nil && s.Log != nil {
		s.Log.Warn("a session's turn was not marked over", "session", x.ID, "error", err)
	}
}

// FromDispatcherCarrying sends a message from the dispatcher that carries
// a request (ADR new-root-giver): a child's end, a top-level task's end,
// each the task's own. With ifRunning it never waits (ADR 0117).
func (s *Service) FromDispatcherCarrying(ctx context.Context, to, body string, r Request, ifRunning bool) error {
	if ifRunning {
		if kind, _ := Split(to); kind != "session" {
			return fmt.Errorf("%w: a message that never waits is for a session", ErrInvalid)
		}
	}
	return s.fromDispatcherOf(ctx, Message{To: to, Body: body, Root: &r, IfRunning: ifRunning}, Cause{})
}
