package message

import (
	"context"
	"fmt"
	"time"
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
		return Weakest(b.Request, Unknown("its session's turns are not on record"))
	}
	return x.TurnRequest(b, in)
}

// CarriedOf is what a session's turns carried since it started, but its
// task's own message (own) (Session.Carried): nothing for a session
// messaging has no record of, which took nothing.
func (s *Service) CarriedOf(ctx context.Context, session, own string) ([]Request, error) {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil || !ok {
		return nil, err
	}
	return x.Carried(own), nil
}

// fold puts what a take handed a session into its turn (Session.took),
// before the take hands it: written only where it changes something, so
// that a tool's take in a turn under way costs nothing more. Where it
// cannot be written the take fails and hands nothing (the messages wait
// for the next), so that no turn goes on as the owner's with what it did
// not record.
func (s *Service) fold(ctx context.Context, c Caller, session, how string, ms []Message) error {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil {
		return fmt.Errorf("what began the turn of session %s could not be read: %w", session, err)
	}
	if !ok {
		// No record to begin a turn on: what it makes is not known.
		return nil
	}
	open := x.Turn != nil && x.Turn.Open
	begins := !open && beginsTurn(how)
	// Every prompt at a terminal is kept, for two prompts for one key to
	// show (Session.took).
	if len(ms) == 0 && !begins && !(how == "prompt" && x.Kind == "interactive") {
		return nil
	}
	came := make([]Came, 0, len(ms))
	for _, m := range ms {
		came = append(came, Came{Message: m.ID, At: m.Sent, Request: m.RequestFor(session)})
	}
	var typist Typing
	if begins && how == "prompt" && x.Kind == "interactive" && len(x.Pending) == 0 {
		typist = s.typist(ctx, c, x)
	}
	// The take is dated under the record's lock, so that the session's
	// takes are dated in the order it recorded them (Session.took).
	var contest *Contest
	y, _, err := s.Store.AmendSession(ctx, session, func(y *Session) {
		contest = y.took(how, typist, came, s.now().UTC())
	})
	if err != nil {
		return fmt.Errorf("what began the turn of session %s could not be recorded: %w", session, err)
	}
	if contest != nil {
		if s.Log != nil {
			s.Log.Warn("two prompts for one key: typed turns are not known to be anyone's", "session", session, "how", how,
				"prompts", contest.Prompts, "within", contest.To.Sub(contest.From).String(), "turns", contest.Turns, "agent", c.Agent, "pod", c.Pod)
		}
		if s.Spend != nil {
			if err := s.Spend(ctx, session, contest.From, contest.To); err != nil && s.Log != nil {
				s.Log.Warn("spending the keys of contested prompts", "session", session, "error", err)
			}
		}
	}
	// A turn that awaits its key: the key may have come as it was
	// recorded (ADR new-root-giver). Never waited for.
	if _, _, ok := y.Awaiting(); ok && s.Confirm != nil {
		if err := s.Confirm(ctx, session); err != nil && s.Log != nil {
			s.Log.Warn("confirming a typed turn by its key", "session", session, "error", err)
		}
	}
	return nil
}

// AwaitingTurn is the open typed turn of a session that no key has
// confirmed yet (Session.Awaiting).
func (s *Service) AwaitingTurn(ctx context.Context, session string) (at time.Time, root string, ok bool, err error) {
	x, found, err := s.Store.GetSession(ctx, session)
	if err != nil || !found {
		return time.Time{}, "", false, err
	}
	at, root, ok = x.Awaiting()
	return at, root, ok, nil
}

// ConfirmTyped makes the session's open typed turn begun at, awaiting a
// key for root, typed by root: a key of its terminal confirmed it (ADR
// new-root-giver). False where that turn is no longer under way, awaits
// no key, or was contested.
func (s *Service) ConfirmTyped(ctx context.Context, session string, at time.Time, root string) (bool, error) {
	confirmed := false
	_, _, err := s.Store.AmendSession(ctx, session, func(y *Session) { confirmed = y.confirm(at, root) })
	return confirmed, err
}

// typist is who the dispatcher knows typed the prompt at the session's
// terminal: on the owner's machine, his machine, where its harness said
// it is attended (the machine's own word); else whom the lifecycle knows
// is at its terminal and whose terminal said the key that submitted it.
func (s *Service) typist(ctx context.Context, c Caller, x Session) Typing {
	switch {
	case c.Host && x.Attended:
		return Typing{Root: RootMachine}
	case c.Host:
		return Typing{Why: "its harness on his machine does not say it runs at a terminal"}
	case s.Typist != nil:
		return s.Typist(ctx, x.ID)
	}
	return Typing{Why: "nobody is known to be at its terminal"}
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
