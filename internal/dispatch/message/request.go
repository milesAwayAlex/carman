package message

import (
	"strings"
	"time"
)

// Whose words a piece of work traces to: its request's root (ADR
// new-root-giver). The dispatcher records it on each task as the task is
// made, from what it knows itself (who called, what began the turn of
// the session that made it), never from the words of a brief.
const (
	// RootOwner: the owner made it with his token, or it was made in a
	// turn he began: typed at a terminal his own attach opened, or a
	// message of his.
	RootOwner = "owner"
	// RootMachine: made in a turn typed at a session on his machine, or
	// at a terminal his machine's token opened: his hand, as far as his
	// machine says.
	RootMachine = "owner-machine"
	// RootUnknown: the dispatcher does not know, and does not guess.
	RootUnknown = "unknown"
)

// What a request is known by: the act, or what began the turn, that made
// the work.
const (
	CauseToken   = "token"   // made with the caller's own token, in no session's turn
	CauseTyped   = "typed"   // a prompt typed at the session's terminal
	CauseMessage = "message" // a message to the session, or one a task was made of
	CauseTimed   = "timed"   // a message asked for at a time, by another
	CauseRoutine = "routine" // a schedule's routine
	CauseTask    = "task"    // the work of the task the session is of (its brief, and what its turns carry on)
)

// Request is whose words a piece of work traces to, and how the
// dispatcher knows it.
type Request struct {
	// Root: owner, owner-machine, place/NAME (a session on his machine,
	// not known to be at his hand), message:FROM or timed:FROM (another's
	// message: agent/NAME, or place/NAME for his machine's session),
	// routine:NAME, or unknown.
	Root string `json:"root"`
	// Cause is what began the turn, or the act, it is known by.
	Cause string `json:"cause,omitempty"`
	// From is who: a message's sender (session/ID), the routine.
	From string `json:"from,omitempty"`
	// In is the session whose turn it was, as AGENT/NAME.
	In string `json:"in,omitempty"`
	// At is when that turn began, the message was sent, or the act.
	At time.Time `json:"at,omitzero"`
	// Via is the last step it came through to this work: a task whose
	// work it is, a child's end, an item of the queue.
	Via string `json:"via,omitempty"`
	// Why, of an unknown root, says why it is not known.
	Why string `json:"why,omitempty"`
}

// Owners says the request traces to the owner's own words: his, or his
// machine's at his hand.
func (r Request) Owners() bool { return r.Root == RootOwner || r.Root == RootMachine }

// Unknown is a request whose root is not known, and why.
func Unknown(why string) Request { return Request{Root: RootUnknown, Why: why} }

// OwnerToken is the request of what the owner made with his own token.
func OwnerToken(at time.Time) Request {
	return Request{Root: RootOwner, Cause: CauseToken, At: at}
}

// Through is the request as it reaches work through a step: a task, a
// child's end, an item of the queue.
func (r Request) Through(via string) Request {
	r.Via = via
	return r
}

// Words says a request in a line, for a person or a session: its root,
// then how the dispatcher knows it, in brackets.
func (r Request) Words(now time.Time) string {
	root := r.Root
	switch {
	case root == RootOwner:
		root = "owner"
	case root == RootMachine:
		root = "the owner's machine"
	case strings.HasPrefix(root, "message:"):
		root = "a message from " + strings.TrimPrefix(root, "message:")
	case strings.HasPrefix(root, "timed:"):
		root = "a timed message from " + strings.TrimPrefix(root, "timed:")
	case strings.HasPrefix(root, "routine:"):
		root = "the routine " + strings.TrimPrefix(root, "routine:")
	case strings.HasPrefix(root, "place/"):
		root += ", a session on the owner's machine not known to be at his hand"
	case root == "":
		root = RootUnknown
	}
	var how []string
	switch r.Cause {
	case CauseToken:
		switch {
		case r.Root == RootOwner:
			how = append(how, "made with his token")
		default:
			how = append(how, "made with its token, in no session's turn")
		}
	case CauseTyped:
		how = append(how, "typed"+preWords(" in ", r.In))
	case CauseMessage, CauseTimed:
		w := "sent"
		if r.Root == RootOwner {
			w = "his message"
		}
		if r.From != "" && !strings.HasPrefix(r.Root, "message:") && !strings.HasPrefix(r.Root, "timed:") {
			w += " by " + r.From
		} else if r.From != "" && strings.HasPrefix(r.From, "session/") {
			w += " by " + shortAddr(r.From)
		}
		how = append(how, w+preWords(" to ", r.In))
	case CauseRoutine:
		how = append(how, "its schedule")
	case CauseTask:
		how = append(how, "its task's own work"+preWords(" in ", r.In))
	case "":
	default:
		how = append(how, r.Cause+preWords(" in ", r.In))
	}
	if !r.At.IsZero() {
		how = append(how, stamp(r.At, now))
	}
	if r.Via != "" {
		how = append(how, "through "+r.Via)
	}
	if r.Why != "" {
		how = append(how, r.Why)
	}
	if len(how) == 0 {
		return root
	}
	return root + " (" + strings.Join(how, ", ") + ")"
}

func preWords(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

func shortAddr(a string) string {
	kind, rest := Split(a)
	if kind == "session" {
		return "session/" + short(rest)
	}
	return a
}

// stamp is a time in UTC: the hour and minute, with the day when it is
// not now's.
func stamp(t, now time.Time) string {
	t, now = t.UTC(), now.UTC()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04 UTC")
	}
	return t.Format("2006-01-02 15:04 UTC")
}

// Turn is what the dispatcher saw begin a session's latest turn, and what
// came into it since from outside: the messages it took, each with the
// request it carries. Only the dispatcher's own reading of the session's
// takes and words sets it; nothing the session says of it does.
type Turn struct {
	At   time.Time `json:"at"`
	Open bool      `json:"open,omitempty"`
	// Typed: it began at a prompt typed at the session's terminal (its
	// harness, interactive, took at a prompt while no turn ran). Typist is
	// who the dispatcher knows was at that terminal: owner (his attach),
	// owner-machine (his machine's token), or "" (not known).
	Typed  bool   `json:"typed,omitempty"`
	Typist string `json:"typist,omitempty"`
	Came   []Came `json:"came,omitempty"`
}

// Came is a message given to a turn, with the request the turn takes it
// to carry; an empty root is the dispatcher's own word, which carries
// nobody's request.
type Came struct {
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	Request Request   `json:"request"`
}

// maxCame is how many of what came a turn keeps: the latest, and always
// the latest that is not the owner's.
const maxCame = 20

func keepCame(cs []Came) []Came {
	if len(cs) <= maxCame {
		return cs
	}
	latest := -1
	for i := len(cs) - 1; i >= 0; i-- {
		if r := cs[i].Request; r.Root != "" && !r.Owners() {
			latest = i
			break
		}
	}
	kept := append([]Came(nil), cs[len(cs)-maxCame:]...)
	if latest >= 0 && latest < len(cs)-maxCame {
		kept = append([]Came{cs[latest]}, kept[1:]...)
	}
	return kept
}

// RequestFor is the request a message carries into a turn of the session
// that takes it. The owner's message is his; another's message is its
// sender's request (message:FROM, timed:FROM), whatever that sender's own
// turn was; a session's message to itself (a timed reminder, a command's
// end) carries the request its turn had when it sent it; the dispatcher's
// own message carries the request it was sent with (a child's end, an
// item of the queue), or none (a reminder of its own, a warning).
func (m Message) RequestFor(session string) Request {
	switch {
	case session != "" && m.From == SessionAddress(session):
		if m.Root != nil {
			return *m.Root
		}
		return Unknown("its own message, sent before requests were recorded")
	case m.Root != nil && (m.From == Dispatcher || (m.From == Owner && !m.Host)):
		return *m.Root
	case m.From == Dispatcher:
		return Request{}
	case m.From == Owner && !m.Host:
		return Request{Root: RootOwner, Cause: CauseMessage, At: m.Sent}
	}
	who := m.From
	switch {
	case m.Host && m.Agent != "":
		who = "place/" + m.Agent
	case m.Agent != "":
		who = AgentAddress(m.Agent)
	}
	if m.Timed {
		return Request{Root: "timed:" + who, Cause: CauseTimed, From: m.From, At: m.Sent}
	}
	return Request{Root: "message:" + who, Cause: CauseMessage, From: m.From, At: m.Sent}
}

// MakerRequest is the request of a task the dispatcher makes of a
// message (to an agent by name): its sender's, as the sender's own turn
// had it when it sent it, the owner's for his, or else its sender.
func (m Message) MakerRequest() Request {
	switch {
	case m.Root != nil:
		return *m.Root
	case m.From == Owner && !m.Host:
		return Request{Root: RootOwner, Cause: CauseMessage, At: m.Sent}
	case m.Host:
		return Request{Root: "place/" + m.Agent, Cause: CauseMessage, From: m.From, At: m.Sent}
	case m.Agent != "" && m.Agent != Dispatcher:
		return Request{Root: "message:" + AgentAddress(m.Agent), Cause: CauseMessage, From: m.From, At: m.Sent}
	}
	return Unknown("a message from " + m.From + " that says no request")
}

// Base is what a turn the platform began works on, when the session's
// turn has nothing of its own to say: its task's request, for a
// session of a task (Always: every turn of it works on its task, so it
// is counted beside whatever came); else what the session is, counted
// only where nothing came.
type Base struct {
	Request Request
	Always  bool
	// Own is the message the session's task was made of: taken as the
	// task's request, which it is.
	Own string
}

// TurnRequest is whose words the session's current turn traces to: what
// began it (typed at its terminal by whom, or the platform's turn on its
// base), then what came into it. The latest that is not the owner's wins;
// where all are his, his machine's if any is, else the latest. What came
// while no turn ran belongs to the next, and is counted with the latest.
// in names the session, as AGENT/NAME.
func (x Session) TurnRequest(base Base, in string) Request {
	t := x.Turn
	var came []Came
	if t != nil {
		came = append(came, t.Came...)
	}
	if t == nil || !t.Open {
		came = append(came, x.Pending...)
	}
	var entries []Request
	switch {
	case t != nil && t.Typed:
		r := Request{Root: t.Typist, Cause: CauseTyped, In: in, At: t.At}
		if r.Root == "" {
			r.Root, r.Why = RootUnknown, "who was at its terminal is not known"
		}
		entries = append(entries, r)
	case base.Always:
		entries = append(entries, base.Request)
	}
	for _, c := range came {
		r := c.Request
		switch {
		case c.Message != "" && c.Message == base.Own:
			continue // the task's own message: its request is the base
		case r.Root == "":
			continue // the dispatcher's own word
		}
		if r.In == "" {
			r.In = in
		}
		entries = append(entries, r)
	}
	if len(entries) == 0 {
		r := base.Request
		if r.Root == "" {
			r = Unknown("nothing on record began its turn")
		}
		return r
	}
	return Weakest(entries...)
}

// Weakest is the request work that answers several traces to: the latest
// that is not the owner's; where all are his, his machine's if any is,
// else the latest. None: unknown.
func Weakest(rs ...Request) Request {
	if len(rs) == 0 {
		return Unknown("nothing on record")
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if !rs[i].Owners() {
			return rs[i]
		}
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].Root == RootMachine {
			return rs[i]
		}
	}
	return rs[len(rs)-1]
}

// took folds what a take handed a session into its turn (ADR
// new-root-giver): a take at a prompt, a tool's end or a stop while no
// turn runs begins one (typed, by typist, where it was at an interactive
// harness's prompt), with what came while none ran; a turn that only
// the dispatcher's own words, or nothing, began goes on from the turn
// before it. A take while a turn runs adds to it; any other take while
// none runs keeps what it handed for the next.
func (x *Session) took(how, typist string, came []Came, now time.Time) {
	open := x.Turn != nil && x.Turn.Open
	begins := !open && (how == "prompt" || how == "tool" || how == "stop")
	switch {
	case open:
		x.Turn.Came = keepCame(append(x.Turn.Came, came...))
	case begins:
		all := append(append([]Came(nil), x.Pending...), came...)
		x.Pending = nil
		typed := how == "prompt" && x.Kind == "interactive"
		if !typed && x.Turn != nil && !carries(all) {
			// The platform's own go-on, or a turn with nothing given:
			// the turn before goes on.
			x.Turn.Open = true
			x.Turn.Came = keepCame(append(x.Turn.Came, all...))
			return
		}
		t := &Turn{At: now, Open: true, Came: keepCame(all)}
		if typed {
			t.Typed, t.Typist = true, typist
		}
		x.Turn = t
	default:
		x.Pending = keepCame(append(x.Pending, came...))
	}
}

// carries says something given carries a request.
func carries(cs []Came) bool {
	for _, c := range cs {
		if c.Request.Root != "" {
			return true
		}
	}
	return false
}
