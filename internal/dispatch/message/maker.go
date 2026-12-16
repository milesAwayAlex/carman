package message

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"carman/internal/dispatch"
)

// A session asks the session that made its task, not the owner (ADR
// 0138). What a session of a task that another session made
// writes to the owner (a message, a call of notify-owner) goes to that
// session instead, the maker, which answers it as any message, and
// escalates to the owner itself where it must. The maker of a top-level
// task an agent's session made (ADR 0117, 0120) is that session; of a
// child, its parent task's session. Above a maker that is gone (closed,
// forgotten) is its own task's maker, and at the top the owner, as before.
// Unchanged: the owner's own sessions (on his machine), his conversations
// (ADR 0118), a task he made himself (his token, his machine's, an item of
// his queue), a session of no task, and an answer to his own message.

// Maker is a session above a session's task, which takes what that
// session writes to the owner: the session that made a top-level task, or
// the latest session of a child's parent task.
type Maker struct {
	// Session is the session, and Agent and Name its agent and name.
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Name    string `json:"name,omitempty"`
	// Below is the task it made (a top-level task) or whose parent's
	// session it is (a child), and Of its own task, if it is a session
	// of one.
	Below string `json:"below"`
	Of    string `json:"of,omitempty"`
	// Parent: it is the session of Below's parent task; else it made
	// Below itself (as a session of Of, which may have handed it over to
	// this one since).
	Parent bool `json:"parent,omitempty"`
	// Gone is why the lifecycle has it gone (its conversation's archive
	// forgotten); messaging adds its own (closed, no longer on record).
	Gone string `json:"gone,omitempty"`
	// Known: the lifecycle has a record of it, which messaging's record
	// may not have yet (a session not yet started).
	Known bool `json:"known,omitempty"`
	// Before are the sessions of its task before it (and, for a
	// top-level task, the session that made it), the latest last: a
	// session writes to any of them as to its maker, and a message for
	// one messaging has no record of yet goes to the latest it has,
	// whose task the router follows on to the session that took it.
	Before []string `json:"before,omitempty"`
}

// Words name a maker for the sender and the owner.
func (k Maker) Words() string {
	who := "session " + short(k.Session)
	if k.Agent != "" {
		who = "agent " + k.Agent + "'s session "
		if k.Name != "" {
			who += k.Name + " (" + short(k.Session) + ")"
		} else {
			who += short(k.Session)
		}
	}
	return who
}

// stands says how a maker stands to the task below it, as a phrase that
// follows its name.
func (k Maker) stands() string {
	if k.Parent {
		return fmt.Sprintf("the session of task %s, the parent of task %s", k.Of, k.Below)
	}
	if k.Of != "" {
		return fmt.Sprintf("the session of task %s, which made task %s", k.Of, k.Below)
	}
	return "which made task " + k.Below
}

// ToMaker is a message to the owner that the dispatcher took to the maker
// of its sender's task (ADR 0138): who the sender wrote to,
// how (a message, or notify-owner), and the maker it went to.
type ToMaker struct {
	Meant string `json:"meant"`
	Via   string `json:"via,omitempty"` // notify-owner; empty for a message
	Maker Maker  `json:"maker"`
	// Passed are the makers below it that were gone, with why.
	Passed []string `json:"passed,omitempty"`
}

// ViaNotify marks what a call of notify-owner said, taken to a maker.
const ViaNotify = "notify-owner"

// makerHop is where a sender's message to the owner goes (ADR
// 0138): the first maker above its task that is not gone,
// with the gone ones it passed; or none, with why each was passed. An
// answer to the owner's own message goes to him.
func (s *Service) makerHop(ctx context.Context, c Caller, session, answers string) (*Maker, []string, error) {
	if s.Makers == nil || c.Owner || c.Host || session == "" {
		return nil, nil, nil
	}
	if answers != "" {
		orig, ok, err := s.message(ctx, answers)
		if err != nil {
			return nil, nil, err
		}
		if ok && orig.From == Owner {
			return nil, nil, nil
		}
	}
	chain, err := s.Makers(ctx, session)
	if err != nil {
		// Not known: to the owner, as before, rather than to nobody.
		if s.Log != nil {
			s.Log.Warn("the makers of a session's task could not be read; its message to the owner goes to him", "session", session, "error", err)
		}
		return nil, nil, nil
	}
	var passed []string
	for _, k := range chain {
		if k.Session == "" || k.Session == session {
			continue
		}
		gone, err := s.makerGone(ctx, &k)
		if err != nil {
			return nil, nil, err
		}
		if gone != "" {
			passed = append(passed, fmt.Sprintf("%s (%s): %s", k.Words(), k.stands(), gone))
			continue
		}
		return &k, passed, nil
	}
	return nil, passed, nil
}

// makerGone is why a maker cannot take a message (closed, forgotten), or
// "": the lifecycle's word, else messaging's record of it.
func (s *Service) makerGone(ctx context.Context, k *Maker) (string, error) {
	if k.Gone != "" {
		return k.Gone, nil
	}
	x, ok, err := s.Store.GetSession(ctx, k.Session)
	if err != nil {
		return "", err
	}
	if !ok && k.Known {
		// The lifecycle's, not yet heard of by messaging (one that took
		// its task over and waits to start): the latest session before
		// it that messaging has, which the router follows on.
		for i := len(k.Before) - 1; i >= 0 && !ok; i-- {
			if k.Before[i] == k.Session {
				continue
			}
			if x, ok, err = s.Store.GetSession(ctx, k.Before[i]); err != nil {
				return "", err
			} else if ok {
				k.Session = x.ID
			}
		}
		if !ok {
			return "no longer on messaging's record (forgotten there)", nil
		}
	}
	if ok {
		if k.Agent == "" {
			k.Agent = x.Agent
		}
		if k.Name == "" {
			k.Name = x.Name
		}
	}
	switch {
	case !ok:
		return "no longer on record (forgotten)", nil
	case !k.Known && x.State == Ended && x.Kind != "interactive":
		// A job's run that ended: a question would start a run of its
		// own, with none of the context, for each question.
		return "a run that has ended", nil
	case ok && x.Closed != nil:
		by := x.Closed.By
		if by == "" {
			by = "somebody"
		}
		return "closed by " + by, nil
	}
	return "", nil
}

// takenDetail is what the sender of a message taken to a maker is told.
func takenDetail(k Maker, how string) string {
	where := ""
	switch {
	case k.Parent:
		where = fmt.Sprintf(" (the session of your task's parent, task %s)", k.Of)
	case k.Of != "":
		where = fmt.Sprintf(" (the session of task %s)", k.Of)
	}
	return fmt.Sprintf("sent to %s%s, which made your task; it decides what goes to the owner. "+
		"A session asks the session that made its task, not the owner: its answer comes to you as a message. Where it is now: %s",
		k.Words(), where, how)
}

// takenWords tell the maker what it was handed.
func takenWords(t ToMaker, sender string) string {
	what := "a message to the owner (dispatcher send owner)"
	if t.Via == ViaNotify {
		what = "a notice to the owner (notify-owner)"
	}
	k := t.Maker
	mine := fmt.Sprintf("this session made the sender's task, %s", k.Below)
	switch {
	case k.Parent:
		mine = fmt.Sprintf("the sender's task, %s, is a child of this session's task, %s", k.Below, k.Of)
	case k.Of != "":
		mine = fmt.Sprintf("this session, of task %s, made the sender's task, %s (or the session it took task %s over from did)", k.Of, k.Below, k.Of)
	}
	return fmt.Sprintf("%s wrote this as %s. The dispatcher brought it to you instead, since %s: "+
		"a session asks the session that made its task, not the owner. "+
		"Answer it as any message, from what you know and what the owner already said. "+
		"Where it needs the owner (his decision, his word, an act only he may take), tell him yourself (dispatcher send owner, or notify-owner) "+
		"in your own words, saying what you need of him, and answer the sender that you did.\n",
		sender, what, mine)
}

// NoticeCall is a call of notify-owner the dispatcher may take to the
// maker of its caller's task: its words as the caller gave them.
type NoticeCall struct {
	Title, Text, Link, Urgency, Importance string
}

// body is a notice's words as a message.
func (n NoticeCall) body() string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(n.Title))
	if t := strings.TrimSpace(n.Text); t != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(t)
	}
	if n.Link != "" {
		fmt.Fprintf(&b, "\n\nLink: %s", n.Link)
	}
	var flags []string
	if n.Urgency != "" {
		flags = append(flags, "urgency "+n.Urgency)
	}
	if n.Importance != "" {
		flags = append(flags, "importance "+n.Importance)
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, "\n\n(As a notice: %s.)", strings.Join(flags, ", "))
	}
	return b.String()
}

// ForOwner is the state of a call of notify-owner the dispatcher leaves to
// go to the owner as its caller sends it: no maker takes it.
const ForOwner = "owner"

// NoticeToMaker is a call of notify-owner from a pod made for one session
// (its token's labels, c.Session), asked before the installation's
// command runs (ADR 0138): where that session's task has a
// maker that is not gone, the notice is sent to it as a message from the
// session, and the caller is told so and sends nothing; else ForOwner,
// with nothing recorded, and the caller notifies the owner as before.
func (s *Service) NoticeToMaker(ctx context.Context, c Caller, n NoticeCall) (Result, error) {
	if c.Owner || c.Host || c.Meter || c.Pod == "" || c.Session == "" || s.Makers == nil {
		return Result{State: ForOwner, To: Owner, Detail: "for the owner"}, nil
	}
	body := n.body()
	if strings.TrimSpace(body) == "" {
		return Result{}, fmt.Errorf("%w: a notice has a title or a text", ErrInvalid)
	}
	return s.send(ctx, c, c.Session, Owner, body, "", false, SendOptions{via: ViaNotify})
}

// takenOnToOwner sends a message taken to a maker on to the owner, as its
// sender wrote it, where the maker cannot take it after all (its task
// finished, and its session was not resumed): it is not left with nobody.
func (s *Service) takenOnToOwner(ctx context.Context, orig Message, why string) error {
	m := orig
	m.ID, m.To, m.Given, m.Taken, m.Instead, m.Sent = "own-"+orig.ID, Owner, Owner, nil, orig.ID, s.now().UTC()
	m.Direct = why
	m.Passed = []string{fmt.Sprintf("%s (%s): %s", orig.Taken.Maker.Words(), orig.Taken.Maker.stands(), why)}
	m.Body = orig.Body + "\n\n(The dispatcher took this first to " + orig.Taken.Maker.Words() + ", which made its sender's task: " + why + "; so it came to you.)"
	data, _ := json.Marshal(m)
	sent, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeSent + "/" + m.ID, Type: TypeSent, Source: Source, Subject: m.ID, Data: data})
	if err != nil || !sent {
		return err
	}
	_, err = s.Route(ctx, m)
	return err
}

// inMakers says whether an address is a session above the sender's
// task: a session writes to the session that made its task, whoever may
// write to that session's agent (ADR 0138).
func (s *Service) inMakers(ctx context.Context, c Caller, session, to string) (bool, error) {
	kind, id := Split(to)
	if s.Makers == nil || c.Owner || c.Host || session == "" || kind != "session" {
		return false, nil
	}
	chain, err := s.Makers(ctx, session)
	if err != nil {
		return false, err
	}
	for _, k := range chain {
		if k.Session == id || slices.Contains(k.Before, id) {
			return true, nil
		}
	}
	return false, nil
}

// FromDispatcherToMaker sends a message from the dispatcher to a session
// about what it did (what it left in the sandbox, ADR
// new-trial-orphans-to-maker), or, where that session is gone (closed,
// forgotten, a run that ended), to the first session above its task that
// is not, by ADR 0138's path; a session whose task finished is
// resumed for it as for any message. self is the session as a maker
// (records.Service.Self; a bare one where the lifecycle has none). It
// says which session it went to, "" where none can take it (the owner's
// then, the caller's to tell), and why each passed was; the message to
// one above says that the session it is about is gone, and why.
func (s *Service) FromDispatcherToMaker(ctx context.Context, self Maker, body string, because Cause) (string, []string, error) {
	if self.Session == "" {
		return "", nil, nil
	}
	chain := []Maker{self}
	if s.Makers != nil {
		above, err := s.Makers(ctx, self.Session)
		if err != nil {
			return "", nil, err
		}
		chain = append(chain, above...)
	}
	var passed []string
	for _, k := range chain {
		if k.Session == "" {
			continue
		}
		gone, err := s.makerGone(ctx, &k)
		if err != nil {
			return "", nil, err
		}
		if gone != "" {
			passed = append(passed, k.Words()+": "+gone)
			continue
		}
		text := body
		if len(passed) > 0 {
			text += fmt.Sprintf("\n(This came to you, %s, since the session it is about cannot take it (%s): a session's task goes up to the session that made it, or its parent's (ADR 0138). Act on it, or ask the owner yourself where it needs him.)\n",
				k.Words(), strings.Join(passed, "; "))
		}
		if err := s.fromDispatcher(ctx, SessionAddress(k.Session), text, because); err != nil {
			return "", nil, err
		}
		return k.Session, passed, nil
	}
	return "", passed, nil
}
