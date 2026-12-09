package message

import (
	"strings"
	"testing"
	"time"
)

var at = time.Date(2026, 12, 9, 22, 31, 0, 0, time.UTC)

// TestR9EachMessageCarriesItsOwnRequest (ADR new-root-giver): the owner's
// message is his; another's is its sender's request, a timed one too,
// whatever that sender's turn was; a session's message to itself carries
// what its turn had when it sent it; the dispatcher's own carries what it
// was sent with (a child's end, an item of the queue), or nothing; an item
// of the queue an agent added carries that item's request, not the owner's.
func TestR9EachMessageCarriesItsOwnRequest(t *testing.T) {
	owners := Request{Root: RootOwner, Cause: CauseTyped, In: "director/main", At: at}
	for _, c := range []struct {
		what string
		m    Message
		want string
	}{
		{"the owner's", Message{From: Owner, Sent: at}, "owner"},
		{"another agent's session's", Message{From: "session/s-a", Agent: "assistant", Root: &owners, Sent: at}, "message:agent/assistant"},
		{"his machine's session's", Message{From: "session/s-h", Agent: "mac", Host: true, Root: &owners, Sent: at}, "message:place/mac"},
		{"a timed one of another's", Message{From: "session/s-a", Agent: "assistant", Timed: true, Sent: at}, "timed:agent/assistant"},
		{"its own, carrying its turn's", Message{From: "session/me", Agent: "director", Root: &owners, Timed: true}, "owner"},
		{"its own from before", Message{From: "session/me", Agent: "director"}, "unknown"},
		{"a child's end", Message{From: Dispatcher, Root: &Request{Root: "message:agent/platform"}}, "message:agent/platform"},
		{"the dispatcher's own word", Message{From: Dispatcher}, ""},
		{"a queue item an agent added", Message{From: Owner, AddedBy: "platform", Root: &Request{Root: "message:agent/x"}}, "message:agent/x"},
	} {
		if got := c.m.RequestFor("me").Root; got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	// A task made of a message is its sender's: as its turn had it.
	if r := (Message{From: "session/s-a", Agent: "assistant", Root: &owners}).MakerRequest(); r.Root != RootOwner || r.In != "director/main" {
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
// typed is his until a peer's message comes into it; then it is the
// peer's, whatever came after from him. A turn the platform began works on
// its session's task as well; one he typed at a terminal nobody is known
// to be at is unknown. His machine's is weaker than his.
func TestR9TheLatestCauseNotTheOwnersWins(t *testing.T) {
	task := Base{Request: Request{Root: RootOwner, Cause: CauseToken}, Always: true, Own: "m-own"}
	peer := Request{Root: "message:agent/assistant", Cause: CauseMessage, From: "session/s-a"}
	his := Request{Root: RootOwner, Cause: CauseMessage}
	for _, c := range []struct {
		what string
		x    Session
		base Base
		want string
	}{
		{"typed by him", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}, task, "owner"},
		{"typed, then a peer's message", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, Came: []Came{came("m1", peer)}}}, task, "message:agent/assistant"},
		{"a peer's, then his", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, Came: []Came{came("m1", peer), came("m2", his)}}}, task, "message:agent/assistant"},
		{"typed at a terminal nobody is known at", Session{Turn: &Turn{Open: true, Typed: true}}, task, "unknown"},
		{"typed on his machine, then his message", Session{Turn: &Turn{Open: true, Typed: true, Typist: RootMachine, Came: []Came{came("m2", his)}}}, task, "owner-machine"},
		{"headless, on its task", Session{Turn: &Turn{Open: true}}, task, "owner"},
		{"headless, its task's own message", Session{Turn: &Turn{Open: true, Came: []Came{came("m-own", peer)}}}, task, "owner"},
		{"headless, a peer's message", Session{Turn: &Turn{Open: true, Came: []Came{came("m1", peer)}}}, task, "message:agent/assistant"},
		{"headless, the dispatcher's word", Session{Turn: &Turn{Open: true, Came: []Came{came("m3", Request{})}}}, task, "owner"},
		{"over, a peer's waiting for the next", Session{Turn: &Turn{Typed: true, Typist: RootOwner}, Pending: []Came{came("m1", peer)}}, task, "message:agent/assistant"},
		{"no task, no turn", Session{}, Base{Request: Request{Root: "place/mac"}}, "place/mac"},
		{"no task, his message began it", Session{Turn: &Turn{Open: true, Came: []Came{came("m2", his)}}}, Base{Request: Unknown("a standing agent's")}, "owner"},
	} {
		if got := c.x.TurnRequest(c.base, "director/main"); got.Root != c.want {
			t.Errorf("%s: %q (%+v), want %q", c.what, got.Root, got, c.want)
		}
	}
	if r := (Session{Turn: &Turn{Open: true, Typed: true, Typist: RootOwner, At: at}}).TurnRequest(task, "director/main"); r.In != "director/main" || r.Cause != CauseTyped || !r.At.Equal(at) {
		t.Errorf("where and when it was typed: %+v", r)
	}
}

// TestR9ATurnBeginsWhereTheDispatcherSeesIt (ADR new-root-giver): what a
// wake hands an idle session waits for the turn it begins; a prompt at an
// interactive harness while no turn runs begins a typed one; a headless
// one begins with what was handed; one begun by the dispatcher's word
// alone, or nothing, goes on from the turn before; while a turn runs, what
// comes is added to it, a prompt included.
func TestR9ATurnBeginsWhereTheDispatcherSeesIt(t *testing.T) {
	peer := Request{Root: "message:agent/assistant"}
	x := Session{Kind: "interactive"}
	x.took("prompt", RootOwner, nil, at)
	if x.Turn == nil || !x.Turn.Typed || x.Turn.Typist != RootOwner || !x.Turn.Open {
		t.Fatalf("typed: %+v", x.Turn)
	}
	x.took("tool", "", []Came{came("m1", peer)}, at)
	if len(x.Turn.Came) != 1 {
		t.Fatalf("a message in the turn: %+v", x.Turn)
	}
	// A rewake's prompt, or one typed in a turn under way: no new turn.
	x.took("prompt", RootOwner, nil, at)
	if len(x.Turn.Came) != 1 || x.TurnRequest(Base{}, "d/m").Root != peer.Root {
		t.Fatalf("a prompt in a turn under way began another: %+v", x.Turn)
	}
	// Over; a wake hands a peer's message; the turn it begins has it.
	x.Turn.Open = false
	x.took("wake", "", []Came{came("m2", peer)}, at)
	if len(x.Pending) != 1 || x.Turn.Open {
		t.Fatalf("a wake's message: %+v %+v", x.Turn, x.Pending)
	}
	x.took("prompt", RootOwner, nil, at.Add(time.Minute))
	if !x.Turn.Typed || len(x.Turn.Came) != 1 || len(x.Pending) != 0 || x.TurnRequest(Base{}, "d/m").Root != peer.Root {
		t.Fatalf("the turn after a wake: %+v", x.Turn)
	}
	// Headless: the dispatcher's go-on alone continues the turn before.
	h := Session{Kind: "headless", Turn: &Turn{At: at, Came: []Came{came("m1", peer)}}}
	h.took("start", "", []Came{came("go-on", Request{})}, at)
	h.took("prompt", "", nil, at.Add(time.Minute))
	if !h.Turn.Open || !h.Turn.At.Equal(at) || h.TurnRequest(Base{Request: Request{Root: RootOwner}, Always: true}, "d/t").Root != peer.Root {
		t.Fatalf("a go-on: %+v", h.Turn)
	}
	// A headless prompt with a message begins a new turn of that message.
	h.Turn.Open = false
	his := Request{Root: RootOwner}
	h.took("wake", "", []Came{came("m4", his)}, at)
	h.took("prompt", "", nil, at.Add(2*time.Minute))
	if h.Turn.Typed || len(h.Turn.Came) != 1 || h.Turn.Came[0].Message != "m4" {
		t.Fatalf("a headless turn on his message: %+v", h.Turn)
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
// task show say it.
func TestR9RequestWords(t *testing.T) {
	now := at.Add(time.Hour)
	for _, c := range []struct {
		r    Request
		want string
	}{
		{Request{Root: RootOwner, Cause: CauseTyped, In: "director/main", At: at}, "owner (typed in director/main, 22:31 UTC)"},
		{Request{Root: "message:agent/assistant", Cause: CauseMessage, From: "session/0123456789", In: "director/t1", At: at}, "a message from agent/assistant (sent by session/01234567 to director/t1, 22:31 UTC)"},
		{Request{Root: RootOwner, Cause: CauseToken, At: at}, "owner (made with his token, 22:31 UTC)"},
		{Request{Root: "routine:consolidate", Cause: CauseRoutine, At: at}, "the routine consolidate (its schedule, 22:31 UTC)"},
		{Request{Root: RootOwner, Cause: CauseTyped, In: "director/main", At: at, Via: "the end of child t2"}, "owner (typed in director/main, 22:31 UTC, through the end of child t2)"},
		{Unknown("its task was made before requests were recorded"), "unknown (its task was made before requests were recorded)"},
		{Request{Root: "place/mac", Cause: CauseToken, At: at.Add(-48 * time.Hour)}, "place/mac, a session on the owner's machine not known to be at his hand (made with its token, in no session's turn, 2026-12-07 22:31 UTC)"},
	} {
		if got := c.r.Words(now); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.r, got, c.want)
		}
	}
	if !strings.Contains(Weakest().Words(now), "unknown") {
		t.Errorf("nothing: %s", Weakest().Words(now))
	}
}
