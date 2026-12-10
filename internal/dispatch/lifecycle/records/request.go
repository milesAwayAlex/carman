package records

import (
	"context"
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
// go there) says each key it sends that submits a prompt; a prompt its
// harness takes is typed by him only where such a key was pressed at
// most KeyFor before the take, or within KeyWait after it (the two reach
// the dispatcher by different ways), and each key is taken by one prompt
// only. The pod cannot say a key: it does not hold his token.
const (
	KeyFor  = 5 * time.Second
	KeyWait = 5 * time.Second
	// maxPressed is how many keys not taken are kept.
	maxPressed = 8
	// keyLook is how often a take that waits for its key looks again.
	keyLook = 200 * time.Millisecond
)

// Typist is who the dispatcher knows typed the prompt its harness takes
// now at a session's terminal (message.Typing): the owner, or his
// machine, where the terminal its pod opened is one that he, or his
// machine, asked the dispatcher to go to, and that terminal said a key
// that submits a prompt, unused, within KeyFor before now or KeyWait
// after; else nobody, with why. It waits for the key only at a terminal
// that says its keys (Attachment.Keys).
func (s *Service) Typist(ctx context.Context, session string) message.Typing {
	took := s.now()
	waited := time.NewTimer(s.keyWait())
	defer waited.Stop()
	for {
		ss, ok, err := s.Store.Session(ctx, session)
		switch {
		case err != nil:
			return message.Typing{Why: "its session's record could not be read: " + err.Error()}
		case !ok || ss.Attached == nil:
			return message.Typing{Why: "no terminal is known to be open at it"}
		case ss.Attached.By == "":
			return message.Typing{Why: "its terminal is not one the owner or his machine asked the dispatcher to go to"}
		case !ss.Attached.Keys:
			return message.Typing{Why: "the terminal " + ss.Attached.By + " went to does not say its keys (a carman go from before it did), so nothing shows the prompt came from it"}
		}
		root := ""
		switch by := ss.Attached.By; {
		case by == message.Owner:
			root = message.RootOwner
		case strings.HasPrefix(by, "place/"):
			root = message.RootMachine
		default:
			return message.Typing{Why: "its terminal was asked for by " + by}
		}
		if slices.ContainsFunc(ss.Attached.Pressed, func(at time.Time) bool { return keyFits(at, took) }) {
			taken := false
			pod := ss.Attached.Pod
			if _, err := s.SessionEvent(ctx, session, "key.taken", map[string]any{"by": ss.Attached.By, "pod": pod},
				func(x *Session) error {
					if x.Attached == nil || x.Attached.Pod != pod {
						return nil
					}
					if i := slices.IndexFunc(x.Attached.Pressed, func(at time.Time) bool { return keyFits(at, took) }); i >= 0 {
						x.Attached.Pressed = slices.Delete(x.Attached.Pressed, i, i+1)
						taken = true
					}
					return nil
				}); err != nil {
				return message.Typing{Why: "the key that confirmed it could not be taken: " + err.Error()}
			}
			if taken {
				return message.Typing{Root: root}
			}
			continue
		}
		select {
		case <-ctx.Done():
			return message.Typing{Why: "the take ended before a key of its terminal was said"}
		case <-waited.C:
			return message.Typing{Why: fmt.Sprintf("no key of the terminal %s went to submitted it (none within %s before it or %s after it): "+
				"a prompt a process of its pod, or its harness, submitted", ss.Attached.By, KeyFor, s.keyWait())}
		case <-time.After(keyLook):
		}
	}
}

// keyFits says a key pressed at, not taken yet, can have submitted a
// prompt taken at took.
func keyFits(at, took time.Time) bool {
	return !at.Before(took.Add(-KeyFor))
}

func (s *Service) keyWait() time.Duration {
	if s.KeyWait != 0 {
		return s.KeyWait
	}
	return KeyWait
}

// Pressed records a key that submits a prompt at the terminal of a
// session, as that terminal says with the token that asked to go to it
// (by: owner or place/NAME): only at the terminal open at it now, in pod,
// that this asker went to.
func (s *Service) Pressed(ctx context.Context, session, pod, by string) error {
	_, err := s.SessionEvent(ctx, session, "key", map[string]any{"by": by, "pod": pod}, func(x *Session) error {
		a := x.Attached
		if a == nil || a.Pod != pod || a.By != by || by == "" || !a.Keys {
			return fmt.Errorf("%w: no terminal %s went to is open at session %s in pod %s", ErrForbidden, by, session, pod)
		}
		now := s.now()
		a.Pressed = slices.DeleteFunc(a.Pressed, func(at time.Time) bool { return at.Before(now.Add(-KeyFor)) })
		a.Pressed = append(a.Pressed, now)
		if n := len(a.Pressed); n > maxPressed {
			a.Pressed = a.Pressed[n-maxPressed:]
		}
		return nil
	})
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
