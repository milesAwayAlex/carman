package records

import (
	"context"
	"errors"
	"fmt"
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

// How a typed prompt at a terminal he went to is known to be his (ADR
// new-root-giver): his terminal (carman go, with the token that asked to
// go there) says each key it sends that submits a prompt, and how long
// ago it was pressed; a prompt its harness takes is typed by him only
// where such a key was pressed at most KeyFor before the take, or at most
// KeyWait after it (message.KeyFits), and each key is taken by one prompt
// only. The pod cannot say a key: it does not hold his token. The take
// never waits for its key: a turn whose key is not there yet is recorded
// as awaiting it, nobody's, and the key, when it is said, confirms it.
const (
	KeyFor  = message.KeyFor
	KeyWait = message.KeyWait
	// maxPressed is how many keys not taken are kept.
	maxPressed = 8
)

// Typist is who the dispatcher knows typed the prompt its harness takes
// now at a session's terminal (message.Typing): the owner, or his
// machine, where the terminal its pod opened is one that he, or his
// machine, asked the dispatcher to go to, and that terminal said a key
// that submits a prompt, unused, pressed within KeyFor before now; else
// nobody, with why, and, at a terminal that says its keys, who typed it
// if such a key pressed within KeyWait after now is said later
// (ConfirmTyped). It never waits.
func (s *Service) Typist(ctx context.Context, session string) message.Typing {
	took := s.now()
	ss, ok, err := s.Store.Session(ctx, session)
	switch {
	case err != nil:
		return message.Typing{Why: "its session's record could not be read: " + err.Error()}
	case !ok || ss.Attached == nil:
		return message.Typing{Why: "no terminal is known to be open at it"}
	case ss.Attached.By == "":
		return message.Typing{Why: "its terminal is not one the owner or his machine asked the dispatcher to go to"}
	case !ss.Attached.Keys:
		return message.Typing{Why: "the terminal " + ss.Attached.By + " went to does not say its keys (a carman go from before it did, or one that could not), so nothing shows the prompt came from it"}
	}
	root := typistOf(ss.Attached.By)
	if root == "" {
		return message.Typing{Why: "its terminal was asked for by " + ss.Attached.By}
	}
	if hasKey(ss.Attached, took) && s.takeKey(ctx, session, ss.Attached.By, ss.Attached.Pod, took) {
		return message.Typing{Root: root}
	}
	return message.Typing{Awaits: root, Why: fmt.Sprintf("no key of the terminal %s went to confirmed it "+
		"(one pressed within %s before it was taken, or %s after): who submitted it at its terminal is not known", ss.Attached.By, KeyFor, KeyWait)}
}

// typistOf is who types at a terminal by asked for: the owner, or his
// machine; "" for any other.
func typistOf(by string) string {
	switch {
	case by == message.Owner:
		return message.RootOwner
	case strings.HasPrefix(by, "place/"):
		return message.RootMachine
	}
	return ""
}

// takeKey takes a key, not taken yet, of the terminal by went to in pod,
// that can have submitted a prompt taken at took: true where it did.
func (s *Service) takeKey(ctx context.Context, session, by, pod string, took time.Time) bool {
	taken := false
	if _, err := s.SessionEvent(ctx, session, "key.taken", map[string]any{"by": by, "pod": pod, "prompt_at": took},
		func(x *Session) error {
			a := x.Attached
			if a == nil || a.Pod != pod || a.By != by || !a.Keys {
				return errNoKey
			}
			i := slices.IndexFunc(a.Pressed, func(at time.Time) bool { return message.KeyFits(at, took) })
			if i < 0 {
				return errNoKey
			}
			a.Pressed = slices.Delete(a.Pressed, i, i+1)
			taken = true
			return nil
		}); err != nil {
		return false
	}
	return taken
}

// hasKey says a key of the terminal a, not taken yet, can have submitted
// a prompt taken at took.
func hasKey(a *Attachment, took time.Time) bool {
	return slices.ContainsFunc(a.Pressed, func(at time.Time) bool { return message.KeyFits(at, took) })
}

// errNoKey: no key to take, and nothing recorded.
var errNoKey = errors.New("no key to take")

// Pressed records a key that submits a prompt at the terminal of a
// session, pressed age ago, as that terminal says with the token that
// asked to go to it (by: owner or place/NAME): only at the terminal open
// at it now, in pod, that this asker went to, and only one said within
// KeyFor of its pressing. It then confirms the session's typed turn that
// awaits it, if the key can have submitted it.
func (s *Service) Pressed(ctx context.Context, session, pod, by string, age time.Duration) error {
	if age < 0 || age > KeyFor {
		return fmt.Errorf("%w: a key said %s after it was pressed cannot be matched to a prompt (at most %s)", ErrForbidden, age, KeyFor)
	}
	detail := map[string]any{"by": by, "pod": pod, "age_ms": age.Milliseconds()}
	_, err := s.SessionEvent(ctx, session, "key", detail, func(x *Session) error {
		a := x.Attached
		if a == nil || a.Pod != pod || a.By != by || by == "" || !a.Keys {
			return fmt.Errorf("%w: no terminal %s went to is open at session %s in pod %s", ErrForbidden, by, session, pod)
		}
		now := s.now()
		a.Pressed = slices.DeleteFunc(a.Pressed, func(at time.Time) bool { return at.Before(now.Add(-KeyFor - KeyWait)) })
		at := now.Add(-age)
		if a.Spent.Has(at) {
			// It fits prompts that contested each other: spent.
			detail["spent"] = true
			return nil
		}
		a.Pressed = append(a.Pressed, at)
		slices.SortFunc(a.Pressed, func(x, y time.Time) int { return x.Compare(y) })
		if n := len(a.Pressed); n > maxPressed {
			a.Pressed = a.Pressed[n-maxPressed:]
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.ConfirmTyped(ctx, session)
}

// Spend spends the keys of the terminal open at a session that fit any
// prompt taken from from to to: prompts that contested each other
// (message.Contest), of which none is known to be his. Those said already
// are dropped, and those said later are not kept (Attachment.Spent).
func (s *Service) Spend(ctx context.Context, session string, from, to time.Time) error {
	w := Span{From: from.Add(-KeyFor), To: to.Add(KeyWait)}
	detail := map[string]any{"from": w.From, "to": w.To}
	_, err := s.SessionEvent(ctx, session, "key.spent", detail, func(x *Session) error {
		a := x.Attached
		if a == nil {
			return errNoKey
		}
		n := len(a.Pressed)
		a.Pressed = slices.DeleteFunc(a.Pressed, w.Has)
		detail["keys"] = n - len(a.Pressed)
		// One that no key said now can fall in is let go.
		if p := a.Spent; p != nil && !p.To.Before(s.now().Add(-KeyFor)) {
			w = Span{From: minTime(w.From, p.From), To: maxTime(w.To, p.To)}
		}
		a.Spent = &w
		return nil
	})
	if errors.Is(err, errNoKey) || errors.Is(err, ErrNotFound) {
		// No terminal open at it, or not a session of the lifecycle (one
		// on his machine): no key to spend.
		return nil
	}
	return err
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ConfirmTyped confirms the session's open typed turn that awaits its
// key with a key of its terminal, not taken yet, that can have submitted
// it: asked as such a turn is recorded, and as a key is said, so that
// whichever comes second finds the other. What the turn made before is
// as it was made.
func (s *Service) ConfirmTyped(ctx context.Context, session string) error {
	if s.AwaitingTurn == nil || s.ConfirmTurn == nil {
		return nil
	}
	at, root, ok, err := s.AwaitingTurn(ctx, session)
	if err != nil || !ok {
		return err
	}
	ss, found, err := s.Store.Session(ctx, session)
	if err != nil || !found || ss.Attached == nil || typistOf(ss.Attached.By) != root {
		return err
	}
	if !hasKey(ss.Attached, at) || !s.takeKey(ctx, session, ss.Attached.By, ss.Attached.Pod, at) {
		return nil
	}
	// The key is spent even where the turn was confirmed by another, or
	// contested, meanwhile: a key lost makes a turn weaker, never one
	// stronger.
	_, err = s.ConfirmTurn(ctx, session, at, root)
	return err
}

// Attaching is the person's terminal a session's pod says opened: who
// asked to go to it, and whether it says its keys, from the latest ask,
// if the dispatcher gave that asker this pod within AttachAskedFor; the
// ask is then not taken again.
func Attaching(x *Session, pod string, now time.Time) *Attachment {
	a := x.AttachAsked
	x.AttachAsked = nil
	at := &Attachment{Pod: pod, At: now}
	if a == nil || a.Pod == "" || a.Pod != pod || now.Sub(a.At) > AttachAskedFor || a.At.After(now) {
		return at
	}
	at.By, at.Keys = a.By, a.Keys
	return at
}

// MayBeInteractive says whether a session's harness may say, from pod, it
// runs at a terminal: a session of a task only while a terminal is open
// at it in that pod, or the dispatcher has just given someone that pod to
// go to (AttachAskedFor). Any other session is not the lifecycle's to say.
func (s *Service) MayBeInteractive(ctx context.Context, session, pod string) error {
	ss, ok, err := s.Store.Session(ctx, session)
	switch {
	case err != nil || !ok:
		return err
	case ss.Attached != nil && ss.Attached.Pod == pod:
		return nil
	}
	if a := ss.AttachAsked; a != nil && a.Pod == pod && !s.now().Before(a.At) && s.now().Sub(a.At) <= AttachAskedFor {
		return nil
	}
	return fmt.Errorf("%w: no terminal is open at session %s in pod %s, nor was that pod given to anyone to go to: its harness runs headless there", ErrForbidden, session, pod)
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
