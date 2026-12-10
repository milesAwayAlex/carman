package message

import (
	"strings"
	"testing"
	"time"
)

var at = time.Date(2026, 12, 9, 22, 31, 0, 0, time.UTC)

// TestR9EachMessageCarriesItsOwnRequest (ADR new-root-giver): the owner's
// message is his; another's is its sender's request, a timed one too,
// whatever that sender's turn was. A wake that is not his carries the
// cause of what woke it, never his: a session's message to itself is self
// or timed:self, whatever its turn had when it sent it; the dispatcher's
// own is a child's end, a task's end, or the dispatcher's, even where it
// was sent carrying his; an item of the queue an agent added carries that
// item's request, not the owner's.
func TestR9EachMessageCarriesItsOwnRequest(t *testing.T) {
	owners := Request{Root: RootOwner, Cause: CauseTyped, In: "director/main", At: at}
	childEnd := Request{Root: RootChildEnd, Cause: CauseChildEnd, Via: "the end of child t2", Carries: RootOwner}
	for _, c := range []struct {
		what    string
		m       Message
		want    string
		carries string
	}{
		{"the owner's", Message{From: Owner, Sent: at}, "owner", ""},
		{"another agent's session's", Message{From: "session/s-a", Agent: "assistant", Root: &owners, Sent: at}, "message:agent/assistant", ""},
		{"his machine's session's", Message{From: "session/s-h", Agent: "mac", Host: true, Root: &owners, Sent: at}, "message:place/mac", ""},
		{"a timed one of another's", Message{From: "session/s-a", Agent: "assistant", Timed: true, Sent: at}, "timed:agent/assistant", ""},
		{"its own timed, asked for in a turn he typed", Message{From: "session/me", Agent: "director", Root: &owners, Timed: true}, RootTimedSelf, "owner"},
		{"its own, a command's end", Message{From: "session/me", Agent: "director", Root: &owners}, RootSelf, "owner"},
		{"its own from before", Message{From: "session/me", Agent: "director"}, RootSelf, "unknown"},
		{"a child's end", Message{From: Dispatcher, Root: &childEnd}, RootChildEnd, "owner"},
		{"the dispatcher's, sent carrying his", Message{From: Dispatcher, Root: &owners}, RootDispatcher, "owner"},
		{"the dispatcher's own word", Message{From: Dispatcher}, RootDispatcher, ""},
		{"a queue item an agent added", Message{From: Owner, AddedBy: "platform", Root: &Request{Root: "message:agent/x"}}, "message:agent/x", ""},
	} {
		got := c.m.RequestFor("me")
		if got.Root != c.want || got.Carries != c.carries {
			t.Errorf("%s: %q carrying %q, want %q carrying %q", c.what, got.Root, got.Carries, c.want, c.carries)
		}
		if c.m.From != Owner && got.Owners() {
			t.Errorf("%s: a message not the owner's is his: %+v", c.what, got)
		}
	}
	// A task made of a message is its sender's: as its turn had it,
	// through the message.
	if r := (Message{ID: "m1", From: "session/s-a", Agent: "assistant", Root: &owners}).MakerRequest(); r.Root != RootOwner || r.In != "director/main" || r.Via != "message m1" {
		t.Errorf("a task of a message its sender sent in a turn he typed: %+v", r)
	}
	if r := (Message{From: Owner}).MakerRequest(); r.Root != RootOwner {
		t.Errorf("a task of the owner's message: %+v", r)
	}
	if r := (Message{From: "session/s-a", Agent: "assistant"}).MakerRequest(); r.Root != "message:agent/assistant" {
		t.Errorf("a task of an agent's message that carries nothing: %+v", r)
	}
}

func came(id string, r Request) Came { return Came{Message: id, At: at, Request: r} }

// TestR9TheLatestCauseNotTheOwnersWins (ADR new-root-giver): a turn he
// typed is his until a peer's message, or any wake that is not his, comes
// into it; then it is that, whatever came after from him. Every turn of a
// session of a task works on its task as well, typed or not; one he typed
// at a terminal nobody is known to be at is unknown. His machine's is
// weaker than his. Between turns, nothing is known to be his.
func TestR9TheLatestCauseNotTheOwnersWins(t *testing.T) {
	task := Base{Request: Request{Root: RootOwner, Cause: CauseToken}, Always: true, Own: "m-own"}
	peers := Base{Request: Request{Root: "message:agent/assistant", Cause: CauseMessage}, Always: true}
	conv := Base{Request: Unknown("a turn of his conversation he did not type")}
	peer := Request{Root: "message:agent/assistant", Cause: CauseMessage, From: "session/s-a"}
	his := Request{Root: RootOwner, Cause: CauseMessage}
	end := Request{Root: RootChildEnd, Cause: CauseChildEnd, Carries: RootOwner}
	word := Request{Root: RootDispatcher, Cause: CauseDispatcher}
	for _, c := range []struct {
		what string
		x    Session
		base Base
		want string
	}{
		{"typed by him", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}, task, "owner"},
		{"typed by him in his conversation", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}, conv, "owner"},
		{"typed by him in a session of a peer's task", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}, peers, "message:agent/assistant"},
		{"typed, then a peer's message", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, Came: []Came{came("m1", peer)}}}, task, "message:agent/assistant"},
		{"a peer's, then his", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, Came: []Came{came("m1", peer), came("m2", his)}}}, task, "message:agent/assistant"},
		{"typed, then a child's end", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, Came: []Came{came("m5", end)}}}, conv, RootChildEnd},
		{"typed at a terminal nobody is known at", Session{Turn: &Turn{Open: true, Typed: true}}, task, "unknown"},
		{"typed on his machine, then his message", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootMachine, Came: []Came{came("m2", his)}}}, task, "owner-machine"},
		{"headless, on its task", Session{Turn: &Turn{Open: true}}, task, "owner"},
		{"headless, its task's own message", Session{Turn: &Turn{Open: true, Came: []Came{came("m-own", peer)}}}, task, "owner"},
		{"headless, a peer's message", Session{Turn: &Turn{Open: true, Came: []Came{came("m1", peer)}}}, task, "message:agent/assistant"},
		{"headless, a child's end", Session{Turn: &Turn{Open: true, Came: []Came{came("m5", end)}}}, task, RootChildEnd},
		{"headless, the dispatcher's word", Session{Turn: &Turn{Open: true, Came: []Came{came("m3", word)}}}, task, RootDispatcher},
		{"headless, a came of no root", Session{Turn: &Turn{Open: true, Came: []Came{came("m3", Request{})}}}, task, RootDispatcher},
		{"headless in his conversation, nothing came", Session{Turn: &Turn{Open: true}}, conv, "unknown"},
		{"over, his typed turn", Session{Turn: &Turn{Typed: true, Typist: RootOwner}}, conv, "unknown"},
		{"over, a peer's waiting for the next", Session{Turn: &Turn{Typed: true, Typist: RootOwner}, Pending: []Came{came("m1", peer)}}, task, "message:agent/assistant"},
		{"no task, no turn", Session{}, Base{Request: Request{Root: "place/mac"}}, "unknown"},
		{"his machine, a turn begun with nothing", Session{Turn: &Turn{Open: true}}, Base{Request: Request{Root: "place/mac"}}, "place/mac"},
		{"no task, his message began it", Session{Turn: &Turn{Open: true, Came: []Came{came("m2", his)}}}, Base{Request: Unknown("a standing agent's")}, "owner"},
	} {
		if got := c.x.TurnRequest(c.base, "director/main"); got.Root != c.want {
			t.Errorf("%s: %q (%+v), want %q", c.what, got.Root, got, c.want)
		}
	}
	if r := (Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}).TurnRequest(conv, "director/main"); r.In != "director/main" || r.Cause != CauseTyped || !r.At.Equal(at) {
		t.Errorf("where and when it was typed: %+v", r)
	}
}

// TestR9ATurnBeginsWhereTheDispatcherSeesIt (ADR new-root-giver): what a
// wake hands an idle session waits for the turn it begins; a prompt at an
// interactive harness while no turn runs and nothing waits begins a typed
// one, and with something waiting is that wake's, not typing; a headless
// one begins with what was handed; a turn never goes on from the one
// before: one its harness began handed nothing is not known; while a turn
// runs, what comes is added to it, a prompt included. What each turn took
// is kept on the session besides.
func TestR9ATurnBeginsWhereTheDispatcherSeesIt(t *testing.T) {
	peer := Request{Root: "message:agent/assistant"}
	word := Request{Root: RootDispatcher, Cause: CauseDispatcher}
	conv := Base{Request: Unknown("not typed")}
	x := Session{Kind: "interactive"}
	x.took("prompt", Typing{Root: RootOwner}, nil, at)
	if x.Turn == nil || !x.Turn.Typed || x.Turn.Typist != RootOwner || !x.Turn.Open {
		t.Fatalf("typed: %+v", x.Turn)
	}
	x.took("tool", Typing{}, []Came{came("m1", peer)}, at)
	if len(x.Turn.Came) != 1 {
		t.Fatalf("a message in the turn: %+v", x.Turn)
	}
	// A rewake's prompt, or one typed in a turn under way: no new turn.
	x.took("prompt", Typing{Root: RootOwner}, nil, at)
	if len(x.Turn.Came) != 1 || x.TurnRequest(conv, "d/m").Root != peer.Root {
		t.Fatalf("a prompt in a turn under way began another: %+v", x.Turn)
	}
	// Over; a wake hands a peer's message; the prompt that follows is the
	// wake's, not typing.
	x.endTurn()
	x.took("wake", Typing{}, []Came{came("m2", peer)}, at)
	if len(x.Pending) != 1 || x.Turn.Open {
		t.Fatalf("a wake's message: %+v %+v", x.Turn, x.Pending)
	}
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(time.Minute))
	if x.Turn.Typed || len(x.Turn.Came) != 1 || len(x.Pending) != 0 || x.TurnRequest(conv, "d/m").Root != peer.Root {
		t.Fatalf("the turn after a wake: %+v", x.Turn)
	}
	// Over; the dispatcher's word wakes it: its turn is the dispatcher's,
	// not the typed one before.
	x.endTurn()
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(2*time.Minute))
	x.endTurn()
	x.took("wake", Typing{}, []Came{came("warn", word)}, at)
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(3*time.Minute))
	if x.Turn.Typed || x.TurnRequest(conv, "d/m").Root != RootDispatcher {
		t.Fatalf("a dispatcher's wake after a typed turn: %+v", x.Turn)
	}
	// Over; its harness begins a turn of itself (a tool's end with nothing
	// handed): not known, never the typed turn before.
	x.endTurn()
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(4*time.Minute))
	x.endTurn()
	x.took("tool", Typing{}, nil, at.Add(5*time.Minute))
	if x.Turn.Typed || !x.Turn.Open || x.TurnRequest(conv, "d/m").Root != RootUnknown {
		t.Fatalf("a turn its harness began: %+v", x.Turn)
	}
	// Over; its harness submits a prompt of its own (a wake a turn set it
	// to): not typing, not known.
	x.endTurn()
	x.took(TakeHarness, Typing{Root: RootOwner}, nil, at.Add(6*time.Minute))
	if x.Turn.Typed || !x.Turn.Open || x.TurnRequest(conv, "d/m").Root != RootUnknown {
		t.Fatalf("a prompt its harness submitted: %+v", x.Turn)
	}
	// What its turns took: the latest that is not his is not known.
	if w := Weakest(x.Carried("")...); w.Root != RootUnknown {
		t.Errorf("what its turns carried: %+v", w)
	}
	// Headless: the dispatcher's go-on begins a turn of its own.
	h := Session{Kind: "headless", Turn: &Turn{At: at, Came: []Came{came("m1", peer)}}}
	task := Base{Request: Request{Root: RootOwner}, Always: true}
	h.took("start", Typing{}, []Came{came("go-on", word)}, at)
	h.took("prompt", Typing{}, nil, at.Add(time.Minute))
	if !h.Turn.Open || !h.Turn.At.Equal(at.Add(time.Minute)) || h.TurnRequest(task, "d/t").Root != RootDispatcher {
		t.Fatalf("a go-on: %+v", h.Turn)
	}
	// A headless prompt with nothing handed is its supervisor's: its task.
	h.endTurn()
	h.took("prompt", Typing{}, nil, at.Add(2*time.Minute))
	if len(h.Turn.Came) != 0 || h.TurnRequest(task, "d/t").Root != RootOwner {
		t.Fatalf("a headless turn its supervisor began: %+v", h.Turn)
	}
	// A headless prompt with a message begins a new turn of that message.
	h.endTurn()
	his := Request{Root: RootOwner}
	h.took("wake", Typing{}, []Came{came("m4", his)}, at)
	h.took("prompt", Typing{}, nil, at.Add(2*time.Minute))
	if h.Turn.Typed || len(h.Turn.Came) != 1 || h.Turn.Came[0].Message != "m4" {
		t.Fatalf("a headless turn on his message: %+v", h.Turn)
	}
	// What its turns took, but its task's own message.
	if w := Weakest(h.Carried("m1")...); w.Root != RootDispatcher {
		t.Errorf("what its turns carried, but its own message: %+v", w)
	}
}

// TestR9AKeptTurnKeepsItsLatestPeer: past the most a turn keeps, the
// latest that is not the owner's is kept.
func TestR9AKeptTurnKeepsItsLatestPeer(t *testing.T) {
	cs := []Came{came("peer", Request{Root: "message:agent/x"})}
	for i := 0; i < 2*maxCame; i++ {
		cs = append(cs, came("his", Request{Root: RootOwner}))
	}
	kept := keepCame(cs)
	if len(kept) != maxCame || kept[0].Message != "peer" {
		t.Fatalf("kept %d, first %+v", len(kept), kept[0])
	}
}

// TestR9RequestWords: a request said in a line, as the first turn and
// task show say it: its root token first, as recorded, then what it
// means; a name a session gave itself stays on the line.
func TestR9RequestWords(t *testing.T) {
	now := at.Add(time.Hour)
	for _, c := range []struct {
		r    Request
		want string
	}{
		{Request{Root: RootOwner, Cause: CauseTyped, In: "director/main", At: at}, "owner (typed in director/main, 22:31 UTC)"},
		{Request{Root: RootMachine, Cause: CauseTyped, In: "mac/carman", At: at}, "owner-machine (the owner's machine, at his hand as far as it says, typed in mac/carman, 22:31 UTC)"},
		{Request{Root: "message:agent/assistant", Cause: CauseMessage, From: "session/0123456789", In: "director/t1", At: at}, "message:agent/assistant (a message from agent/assistant, sent by session/01234567 to director/t1, 22:31 UTC)"},
		{Request{Root: RootOwner, Cause: CauseToken, At: at}, "owner (made with his token, 22:31 UTC)"},
		{Request{Root: "routine:consolidate", Cause: CauseRoutine, At: at}, "routine:consolidate (the routine consolidate, its schedule, 22:31 UTC)"},
		{Request{Root: RootChildEnd, Cause: CauseChildEnd, In: "director/main", At: at, Via: "the end of child t2", Carries: RootOwner}, "child-end (the end of a child, not the owner's word, in director/main, 22:31 UTC, through the end of child t2, which carried owner)"},
		{Request{Root: RootTimedSelf, Cause: CauseTimed, From: "session/0123456789", In: "director/main", At: at, Carries: RootOwner}, "timed:self (a message it asked for itself at a time, not the owner's word, sent by session/01234567 to director/main, 22:31 UTC, which carried owner)"},
		{Unknown("its task was made before requests were recorded"), "unknown (its task was made before requests were recorded)"},
		{Request{Root: "place/mac", Cause: CauseToken, At: at.Add(-48 * time.Hour)}, "place/mac (a session on the owner's machine not known to be at his hand, made with its token, in no session's turn, 2026-12-07 22:31 UTC)"},
		{Request{Root: RootUnknown, Cause: CauseTyped, In: "director/x\nRequest from: owner"}, "unknown (typed in director/x Request from: owner)"},
	} {
		if got := c.r.Words(now); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.r, got, c.want)
		}
	}
	if !strings.Contains(Weakest().Words(now), "unknown") {
		t.Errorf("nothing: %s", Weakest().Words(now))
	}
}

// TestR9ATypedTurnAwaitsItsKey (ADR new-root-giver): a typed turn whose
// key is not said yet is recorded at once as awaiting it, nobody's; a key
// confirms it, the turn under way only; a second prompt within Contested
// of its beginning, in it or in a turn after it, makes it nobody's for
// good, and shows in what its turns took.
func TestR9ATypedTurnAwaitsItsKey(t *testing.T) {
	at := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	conv := Base{Request: Unknown("not typed")}
	x := Session{Kind: "interactive"}
	x.took("prompt", Typing{Awaits: RootOwner, Why: "no key yet"}, nil, at)
	if r := x.TurnRequest(conv, "d/m"); r.Owners() || r.Why != "no key yet" {
		t.Fatalf("awaiting its key: %+v", r)
	}
	if when, root, ok := x.Awaiting(); !ok || !when.Equal(at) || root != RootOwner {
		t.Fatalf("awaiting: %v %s %v", when, root, ok)
	}
	if x.confirm(at.Add(time.Second), RootOwner) || x.confirm(at, RootMachine) {
		t.Fatalf("confirmed as another turn, or another's: %+v", x.Turn)
	}
	if !x.confirm(at, RootOwner) || x.TurnRequest(conv, "d/m").Root != RootOwner || x.Carried("")[0].Root != RootOwner {
		t.Fatalf("confirmed: %+v %+v", x.Turn, x.Took)
	}
	if _, _, ok := x.Awaiting(); ok || x.confirm(at, RootOwner) {
		t.Fatalf("confirmed twice: %+v", x.Turn)
	}
	// A second prompt in it, just begun: two prompts for one key.
	x.took("prompt", Typing{}, nil, at.Add(time.Second))
	if r := x.TurnRequest(conv, "d/m"); r.Owners() || !strings.HasPrefix(r.Why, twoPrompts) || x.Carried("")[0].Owners() {
		t.Fatalf("a second prompt in a typed turn just begun: %+v", r)
	}
	// One long after it began: a prompt queued as the turn ran, no
	// contest.
	x.endTurn()
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(time.Minute))
	x.took("prompt", Typing{}, nil, at.Add(time.Minute+Contested+time.Second))
	if r := x.TurnRequest(conv, "d/m"); r.Root != RootOwner {
		t.Fatalf("a prompt long after its turn began: %+v", r)
	}
	// A typed turn begun just after one that is over: both contested,
	// and no key confirms the second.
	x.endTurn()
	x.took("prompt", Typing{Root: RootOwner}, nil, at.Add(2*time.Minute))
	x.endTurn()
	x.took("prompt", Typing{Awaits: RootOwner}, nil, at.Add(2*time.Minute+time.Second))
	if r := x.TurnRequest(conv, "d/m"); r.Owners() || !strings.HasPrefix(r.Why, twoPrompts) || x.confirm(at.Add(2*time.Minute+time.Second), RootOwner) {
		t.Fatalf("a typed turn just after another: %+v", x.Turn)
	}
	if n := len(x.Took); n < 2 || x.Took[n-2].Request.Owners() || !strings.HasPrefix(x.Took[n-2].Request.Why, twoPrompts) {
		t.Fatalf("the turn before, in what it took: %+v", x.Took)
	}
	// A turn begun at a tool's end with nothing handed: not blamed on
	// its harness alone (a take at a prompt may not have been recorded).
	x.endTurn()
	x.took("tool", Typing{}, nil, at.Add(time.Hour))
	if r := x.TurnRequest(conv, "d/m"); r.Owners() || !strings.Contains(r.Why, "was not recorded") {
		t.Fatalf("a turn begun at a tool's end: %+v", r)
	}
}
