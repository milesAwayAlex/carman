package message

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Whose words a piece of work traces to: its request's root (ADR
// new-root-giver). The dispatcher records it on each task as the task is
// made, from what it knows itself (who called, what began the turn of
// the session that made it), never from the words of a brief. It says
// owner, or owner-machine, only where the dispatcher itself knows the
// owner began that turn; what it does not know is unknown, never his.
const (
	// RootOwner: the owner made it with his token, or it was made in a
	// turn he began: typed at a terminal his own attach opened, or a
	// message of his.
	RootOwner = "owner"
	// RootMachine: made in a turn typed at a session on his machine whose
	// harness says it is attended, or at a terminal his machine's token
	// opened: his hand, as far as his machine says.
	RootMachine = "owner-machine"
	// RootUnknown: the dispatcher does not know, and does not guess.
	RootUnknown = "unknown"
	// What woke a turn, where that was not the owner: a wake carries the
	// cause of what woke it, never the request of the turn before, and
	// what it carried is said beside (Request.Carries).
	//
	// RootChildEnd: the end of a child of the session's task; it carries
	// the child's own request, its task's and what its turns took in.
	RootChildEnd = "child-end"
	// RootTaskEnd: the end of a top-level task the session made, or an
	// item it added became; it carries that task's own.
	RootTaskEnd = "task-end"
	// RootDispatcher: the dispatcher's own word (a warning, a go-on after
	// a cut, a hand-over asked or withdrawn, a refusal), which may quote
	// another's.
	RootDispatcher = "dispatcher"
	// RootSelf: a message the session sent itself, a registered command's
	// end among them; RootTimedSelf: one it asked for at a time.
	RootSelf      = "self"
	RootTimedSelf = "timed:self"
)

// What a request is known by: the act, or what began the turn, that made
// the work.
const (
	CauseToken      = "token"      // made with the caller's own token, in no session's turn
	CauseTyped      = "typed"      // a prompt typed at the session's terminal
	CauseMessage    = "message"    // a message to the session, or one a task was made of
	CauseTimed      = "timed"      // a message asked for at a time
	CauseRoutine    = "routine"    // a schedule's routine
	CauseTask       = "task"       // the work of the task the session is of (its brief, and what its turns carry on)
	CauseChildEnd   = "child-end"  // the end of a child
	CauseTaskEnd    = "task-end"   // the end of a task the session made
	CauseDispatcher = "dispatcher" // the dispatcher's own word
	CauseSelf       = "self"       // the session's own message (a command's end)
	CauseHarness    = "harness"    // a turn its harness began of itself, handed nothing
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
	// Carries, of a wake (a child's end, a task's end, the dispatcher's
	// word, the session's own message), is the root of the request what
	// woke it carried: said beside, never its root.
	Carries string `json:"carries,omitempty"`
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

// Words says a request in a line, for a person or a session: its root as
// it is recorded, the token a reader acting for the owner matches, then
// what it means and how the dispatcher knows it, in brackets.
func (r Request) Words(now time.Time) string {
	root := r.Root
	if root == "" {
		root = RootUnknown
	}
	var how []string
	if w := rootWords(root); w != "" {
		how = append(how, w)
	}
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
			w += " by " + shortAddr(r.From)
		} else if r.From != "" && strings.HasPrefix(r.From, "session/") {
			w += " by " + shortAddr(r.From)
		}
		how = append(how, w+preWords(" to ", r.In))
	case CauseRoutine:
		how = append(how, "its schedule")
	case CauseTask:
		how = append(how, "its task's own work"+preWords(" in ", r.In))
	case CauseHarness:
		how = append(how, "begun by its harness"+preWords(" in ", r.In))
	case "", CauseChildEnd, CauseTaskEnd, CauseDispatcher, CauseSelf:
		if r.In != "" {
			how = append(how, "in "+r.In)
		}
	default:
		how = append(how, r.Cause+preWords(" in ", r.In))
	}
	if !r.At.IsZero() {
		how = append(how, stamp(r.At, now))
	}
	if r.Via != "" {
		how = append(how, "through "+r.Via)
	}
	if r.Carries != "" {
		how = append(how, "which carried "+r.Carries)
	}
	if r.Why != "" {
		how = append(how, r.Why)
	}
	if len(how) == 0 {
		return oneLine(root)
	}
	return oneLine(root + " (" + strings.Join(how, ", ") + ")")
}

// oneLine keeps words a session's own record gave (its name) to the one
// line they are said in.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
}

// rootWords is what a root means, where its token does not say it.
func rootWords(root string) string {
	switch {
	case root == RootMachine:
		return "the owner's machine, at his hand as far as it says"
	case root == RootTimedSelf:
		return "a message it asked for itself at a time, not the owner's word"
	case strings.HasPrefix(root, "message:"):
		return "a message from " + strings.TrimPrefix(root, "message:")
	case strings.HasPrefix(root, "timed:"):
		return "a timed message from " + strings.TrimPrefix(root, "timed:")
	case strings.HasPrefix(root, "routine:"):
		return "the routine " + strings.TrimPrefix(root, "routine:")
	case strings.HasPrefix(root, "place/"):
		return "a session on the owner's machine not known to be at his hand"
	case root == RootChildEnd:
		return "the end of a child, not the owner's word"
	case root == RootTaskEnd:
		return "the end of a task it made, not the owner's word"
	case root == RootDispatcher:
		return "the dispatcher's own word, not the owner's"
	case root == RootSelf:
		return "its own message (a registered command's end, or one it sent itself), not the owner's word"
	}
	return ""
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
	// Why nobody is known to have typed it, where Typist is "".
	Why string `json:"why,omitempty"`
	// Awaits is who typed it if a key of the terminal open at it, said
	// later, confirms it (Typing.Awaits): until then nobody is known
	// (ConfirmTyped).
	Awaits string `json:"awaits,omitempty"`
	Came   []Came `json:"came,omitempty"`
}

// Typing is who the dispatcher knows typed a prompt at a session's
// terminal: Root owner or owner-machine; "" for nobody known, and Why.
// Awaits, where nobody is known yet, is who did if a key of that
// terminal confirms it later (ADR new-root-giver): the prompt is taken
// at once, never held for its key.
type Typing struct {
	Root   string
	Why    string
	Awaits string
}

// How a typed prompt at a terminal the owner went to is known to be his
// (ADR new-root-giver): his terminal says each key it sends that submits
// a prompt, with how long ago it was pressed; a prompt its harness takes
// is his where such a key was pressed at most KeyFor before the take, or
// at most KeyWait after it (the two reach the dispatcher by different
// ways, his from his machine), each key taken once. A key said more than
// KeyFor after it was pressed is refused. Measured (ADR new-root-giver):
// the harness takes a prompt 15 to 100 ms after its Enter.
const (
	KeyFor  = 1500 * time.Millisecond
	KeyWait = 1000 * time.Millisecond
	// Contested is how soon after a typed turn began another prompt
	// taken in it, or a typed turn begun after it, shows two prompts for
	// one key: either may have spent the other's key.
	Contested = KeyFor + KeyWait
)

// KeyFits says a key pressed at can have submitted a prompt taken at
// took.
func KeyFits(at, took time.Time) bool {
	return !at.Before(took.Add(-KeyFor)) && !at.After(took.Add(KeyWait))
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
// that takes it. The owner's message is his (an item of his queue an
// agent added, the item's); another's message is its sender's
// (message:FROM, timed:FROM), whatever that sender's own turn was. A wake
// that is not his carries the cause of what woke it, never the request of
// the turn before: a session's message to itself (a reminder it asked
// for, a registered command's end) is self or timed:self, the
// dispatcher's own a child's end, a task's end, or dispatcher; what it
// carried is said beside (Carries). None of these is ever his.
func (m Message) RequestFor(session string) Request {
	switch {
	case session != "" && m.From == SessionAddress(session):
		r := Request{Root: RootSelf, Cause: CauseSelf, From: m.From, At: m.Sent, Carries: RootUnknown}
		if m.Timed {
			r.Root, r.Cause = RootTimedSelf, CauseTimed
		}
		if m.Root != nil && m.Root.Root != "" {
			r.Carries = m.Root.Root
		}
		return r
	case m.From == Dispatcher:
		if m.Root != nil && m.Root.Root != "" && !m.Root.Owners() {
			return *m.Root
		}
		r := Request{Root: RootDispatcher, Cause: CauseDispatcher, From: Dispatcher, At: m.Sent}
		if m.Root != nil {
			r.Carries, r.Via = m.Root.Root, m.Root.Via
		}
		return r
	case m.From == Owner && !m.Host:
		if m.Root != nil {
			return *m.Root
		}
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
// had it when it sent it, the owner's for his, or else its sender;
// through the message, where it says no step of its own (an item of the
// queue's).
func (m Message) MakerRequest() Request {
	var r Request
	switch {
	case m.Root != nil:
		r = *m.Root
	case m.From == Owner && !m.Host:
		r = Request{Root: RootOwner, Cause: CauseMessage, At: m.Sent}
	case m.Host:
		r = Request{Root: "place/" + m.Agent, Cause: CauseMessage, From: m.From, At: m.Sent}
	case m.Agent != "" && m.Agent != Dispatcher:
		r = Request{Root: "message:" + AgentAddress(m.Agent), Cause: CauseMessage, From: m.From, At: m.Sent}
	default:
		r = Unknown("a message from " + m.From + " that says no request")
	}
	if m.ID != "" && r.Via == "" {
		r = r.Through("message " + m.ID)
	}
	return r
}

// Base is what every turn of a session works on besides what began it:
// its task's request, for a session of a task (Always: every turn of it,
// typed or not, works on its task, so it is counted beside whatever came);
// else what the session is (an owner's conversation: not known; a session
// on his machine: its place), counted only where nothing began its turn.
type Base struct {
	Request Request
	Always  bool
	// Own is the message the session's task was made of: taken as the
	// task's request, which it is.
	Own string
}

// TurnRequest is whose words the session's current turn traces to: its
// task's (for a session of a task), what began the turn (typed at its
// terminal by whom, a wake, its harness of itself), then what came into
// it. The latest that is not the owner's wins; where all are his, his
// machine's if any is, else the latest. Between turns (none the
// dispatcher saw begin is under way: a process its turn left running, a
// lost word) it is not known, with what came while none ran. in names the
// session, as AGENT/NAME.
func (x Session) TurnRequest(base Base, in string) Request {
	t := x.Turn
	var entries []Request
	if base.Always {
		entries = append(entries, base.Request)
	}
	var came []Came
	switch {
	case t != nil && t.Open:
		if t.Typed {
			entries = append(entries, typedRequest(t, in))
		}
		came = t.Came
	default:
		entries = append(entries, Request{Root: RootUnknown, In: in,
			Why: "asked between its session's turns: no turn the dispatcher saw begin was under way"})
		came = x.Pending
	}
	for _, r := range cameRequests(came, base.Own) {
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

// typedRequest is the request of a turn typed at the session's terminal:
// whoever the dispatcher knew was there, else not known.
func typedRequest(t *Turn, in string) Request {
	r := Request{Root: t.Typist, Cause: CauseTyped, In: in, At: t.At}
	if r.Root == "" {
		r.Root, r.Why = RootUnknown, or(t.Why, "who typed at its terminal is not known")
	}
	return r
}

// cameRequests are the requests of what came, but the session's task's
// own message (its request is the task's); a came of no root (none is
// recorded so) is the dispatcher's word.
func cameRequests(cs []Came, own string) []Request {
	var out []Request
	for _, c := range cs {
		if c.Message != "" && c.Message == own {
			continue
		}
		r := c.Request
		if r.Root == "" {
			r = Request{Root: RootDispatcher, Cause: CauseDispatcher, At: c.At}
		}
		out = append(out, r)
	}
	return out
}

// Carried is whose words everything the session's turns took traces to,
// beside its task's: what began each turn and what came into it, since
// it started, but its task's own message (own). A child's end carries
// this with its task's request, and the session that takes a task over
// works on it.
func (x Session) Carried(own string) []Request {
	return cameRequests(x.Took, own)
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

// TakeHarness is how a session's hook takes at a prompt its harness
// submitted of itself (a wake a turn set it to, a background task's
// notice): it begins a turn as a tool's end does, never a typed one.
const TakeHarness = "harness"

// beginsTurn says a take begins a turn where none runs.
func beginsTurn(how string) bool {
	return how == "prompt" || how == TakeHarness || how == "tool" || how == "stop"
}

// took folds what a take handed a session into its turn (ADR
// new-root-giver). A take at a prompt, a tool's end or a stop while no
// turn runs begins one, with what came while none ran:
//   - a prompt at an interactive harness that nothing was handed to
//     while no turn ran is typed, by typist; one that something was
//     handed to is that wake's, not typing;
//   - a headless harness's prompt is its runner's (a lifecycle session's
//     supervisor gives it its task, and the messages it took);
//   - a prompt its harness submitted of itself (TakeHarness), a tool's
//     end or a stop, with nothing handed, is a turn its harness began of
//     itself (a reminder, a schedule, a background task's end
//     an earlier turn may have set): not known.
//
// A turn never goes on from the one before. A take while a turn runs adds
// to it; any other take while none runs keeps what it handed for the
// next. What begins a turn and what comes into it is kept on the session
// besides (Took), for what its turns carried.
//
// Two prompts for one key: a prompt taken within Contested of another
// prompt taken at the session (Prompts), whatever began or ended between
// them, means one key may have been spent for both: a process of its pod
// that took at a prompt as his Enter came, and his own prompt, taken
// into its turn, into a turn it began at a tool's end, or after it said
// its turn over; or a prompt of his taken into a turn a process held
// open, its key then left for the process's next. Every typed turn begun
// from the first of them to this one, this one too, is then not known
// (contest), and so is what it makes from then on. The contest is given
// back, for the keys that fit it to be spent.
//
// A take is dated no earlier than any take the session recorded before
// it (notBefore): which prompt came first, and which turns began between
// two, is the order in which the session's record took them (its row's
// lock: its commit order), not the order in which their takes read a
// clock before they took that lock, or the clocks of two dispatchers.
func (x *Session) took(how string, typist Typing, came []Came, now time.Time) *Contest {
	now = x.notBefore(now)
	open := x.Turn != nil && x.Turn.Open
	begins := !open && beginsTurn(how)
	prompt := how == "prompt" && x.Kind == "interactive"
	var c *Contest
	if prompt {
		x.Prompts = slices.DeleteFunc(x.Prompts, func(at time.Time) bool { return now.Sub(at) > Contested })
		if len(x.Prompts) > 0 {
			c = &Contest{From: slices.MinFunc(x.Prompts, func(a, b time.Time) int { return a.Compare(b) }), To: now, Prompts: len(x.Prompts) + 1}
		}
		x.Prompts = append(x.Prompts, now)
		if n := len(x.Prompts); n > maxPrompts {
			x.Prompts = x.Prompts[n-maxPrompts:]
		}
	}
	switch {
	case open:
		x.Turn.Came = keepCame(append(x.Turn.Came, came...))
		x.Took = keepCame(append(x.Took, came...))
	case begins:
		typed := prompt && len(x.Pending) == 0
		all := append(append([]Came(nil), x.Pending...), came...)
		x.Pending = nil
		t := &Turn{At: now, Open: true, Came: keepCame(all)}
		began := all
		switch {
		case typed:
			t.Typed, t.Typist, t.Why, t.Awaits = true, typist.Root, typist.Why, typist.Awaits
			if t.Typist != "" {
				t.Awaits = ""
			}
			began = append([]Came{{At: now, Request: typedRequest(t, "")}}, all...)
		case how != "prompt" && len(all) == 0:
			t.Came = []Came{{At: now, Request: Request{Root: RootUnknown, Cause: CauseHarness, At: now,
				Why: "a turn the dispatcher saw begin at a tool's end or a stop, handed nothing by it: its harness began it of itself " +
					"(a reminder, a schedule or a background task's end an earlier turn may have set), or the take at the prompt that began it was not recorded"}}}
			began = t.Came
		}
		x.Turn = t
		x.Took = keepCame(append(x.Took, began...))
	default:
		x.Pending = keepCame(append(x.Pending, came...))
	}
	if c != nil {
		c.Turns = x.contest(*c)
	}
	return c
}

// notBefore is now, or the latest time the session dated a take of a
// prompt or a turn's beginning, where that is later (Session.took).
func (x Session) notBefore(now time.Time) time.Time {
	for _, at := range x.Prompts {
		if at.After(now) {
			now = at
		}
	}
	if x.Turn != nil && x.Turn.At.After(now) {
		now = x.Turn.At
	}
	return now
}

// A Contest is prompts taken at a session within Contested of each other
// (Session.took): From the first, To the last, how many Prompts, and how
// many typed Turns begun from the first to the last it made not known.
type Contest struct {
	From, To time.Time
	Prompts  int
	Turns    int
}

// maxPrompts is how many prompts taken lately a session keeps.
const maxPrompts = 8

// contest makes every typed turn begun within c not known, the one under
// way too, and says so where its beginning is kept (Took): how many it
// made so.
func (x *Session) contest(c Contest) int {
	what := fmt.Sprintf("%d prompts were taken at its session within %s of each other", c.Prompts, since(c.From, c.To))
	n := 0
	in := func(at time.Time) bool { return !at.Before(c.From) && !at.After(c.To) }
	if t := x.Turn; t != nil && t.Typed && in(t.At) && !contested(t) {
		contestTurn(t, what)
		x.retype(t)
		n++
	}
	for i := range x.Took {
		r := &x.Took[i].Request
		if x.Took[i].Message != "" || r.Cause != CauseTyped || !in(x.Took[i].At) || strings.HasPrefix(r.Why, twoPrompts) {
			continue
		}
		r.Root, r.Why = RootUnknown, twoPromptsWhy(what)
		n++
	}
	return n
}

// contested says a typed turn is one of two prompts for one key.
func contested(t *Turn) bool { return t.Typist == "" && strings.HasPrefix(t.Why, twoPrompts) }

// contestTurn marks a typed turn as one of two prompts for one key (ADR
// new-root-giver): nobody is known to have typed it, and no key said
// later confirms it.
func contestTurn(t *Turn, what string) {
	t.Typist, t.Awaits, t.Why = "", "", twoPromptsWhy(what)
}

func twoPromptsWhy(what string) string {
	return twoPrompts + ": " + what + " (" + Contested.String() + " or less), so one may have spent the other's key: " +
		"a process of its pod that took at a prompt as his Enter came, or a prompt of his taken into a turn it held open, or a prompt typed as the turn ran"
}

func since(from, to time.Time) string { return to.Sub(from).Round(time.Millisecond).String() }

const twoPrompts = "two prompts for one key"

// retype puts what a typed turn now is on what the session's turns took
// (Took), where its beginning is.
func (x *Session) retype(t *Turn) {
	for i := len(x.Took) - 1; i >= 0; i-- {
		c := &x.Took[i]
		if c.Message == "" && c.Request.Cause == CauseTyped && c.At.Equal(t.At) {
			c.Request = typedRequest(t, c.Request.In)
			return
		}
	}
}

// Awaiting is the open typed turn of a session that no key has confirmed
// yet: when it began and who typed it if a key confirms it.
func (x Session) Awaiting() (at time.Time, root string, ok bool) {
	t := x.Turn
	if t == nil || !t.Open || !t.Typed || t.Awaits == "" || t.Typist != "" {
		return time.Time{}, "", false
	}
	return t.At, t.Awaits, true
}

// confirm makes the open typed turn begun at, awaiting a key for root,
// typed by root: a key of its terminal confirmed it. What the turn made
// before stays as it was made.
func (x *Session) confirm(at time.Time, root string) bool {
	t := x.Turn
	if gotAt, want, ok := x.Awaiting(); !ok || !gotAt.Equal(at) || want != root {
		return false
	}
	t.Typist, t.Why, t.Awaits = root, "", ""
	x.retype(t)
	return true
}

// endTurn marks the session's turn over: it said it is idle or ended, or
// its harness started again.
func (x *Session) endTurn() {
	if x.Turn != nil {
		x.Turn.Open = false
	}
}
