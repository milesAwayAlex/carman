package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// rooted is messaging and the lifecycle's records wired as the
// dispatcher wires them for requests (ADR 0127), with an
// attended agent aide, a lifecycle agent life and an agent platform that
// may write to both.
func rooted(t *testing.T) (*message.Service, *records.Service, *fakeCluster) {
	t.Helper()
	s, cl, inst := messaging(t)
	s.Place = "host"
	cl.agents["aide"] = message.AgentInfo{Name: "aide", Class: "agent-aide", Deadline: time.Hour}
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	cl.agents["platform"] = message.AgentInfo{Name: "platform", Class: "agent-platform", Deadline: time.Hour}
	s.Writers = map[string][]string{"aide": {"platform"}, "life": {"platform", "aide"}}
	l := &records.Service{Store: inst.Lifecycle(), Attended: map[string][]string{"aide": nil},
		Writers: map[string][]string{"life": {"aide"}}}
	l.Starter = convStarter{l}
	l.MaxChildren = 50
	l.OwnRequest = s.OwnRequestOf
	l.Carried = s.CarriedOf
	l.TellCarrying = s.FromDispatcherCarrying
	s.RootOf = l.RequestOf
	s.Typist = l.Typist
	s.MayBeInteractive = l.MayBeInteractive
	s.Confirm = l.ConfirmTyped
	s.Spend = l.Spend
	l.AwaitingTurn = s.AwaitingTurn
	l.ConfirmTurn = s.ConfirmTyped
	return s, l, cl
}

// attach records, as the runner does, that he (by) asked to go to a
// session as the dispatcher gave him its pod, pod-aide, from a terminal
// that says its keys (carman go), and that a terminal opened in pod (that
// pod, or another): the terminal is his only where it is the pod he was
// given.
func attach(t *testing.T, l *records.Service, session, by string) {
	t.Helper()
	attachIn(t, l, session, by, "pod-aide")
}

func attachIn(t *testing.T, l *records.Service, session, by, pod string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if by != "" {
		if _, err := l.SessionEvent(ctx, session, "attach.asked", nil, func(x *records.Session) error {
			x.AttachAsked = &records.Asked{By: by, At: now, Pod: "pod-aide", Keys: true}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.SessionEvent(ctx, session, "attached", nil, func(x *records.Session) error {
		records.Attach(x, records.Attaching(x, pod, now))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// later puts messaging's and the lifecycle's clocks d after now: a
// typed turn begun just before is not taken to contest the next
// (message.Contested).
func later(s *message.Service, l *records.Service, d time.Duration) {
	now := func() time.Time { return time.Now().Add(d) }
	s.Now, l.Now = now, now
}

// press is his terminal (by: owner or place/NAME) saying a key that
// submits a prompt at the session's terminal in pod-aide.
func press(t *testing.T, l *records.Service, session, by string) {
	t.Helper()
	if err := l.Pressed(context.Background(), session, "pod-aide", by, 0); err != nil {
		t.Fatal(err)
	}
}

func idle(t *testing.T, s *message.Service, c message.Caller, session, kind string) {
	t.Helper()
	if err := s.Present(context.Background(), c, message.Presence{Session: session, Kind: kind, State: message.Idle}); err != nil {
		t.Fatal(err)
	}
}

func leave(t *testing.T, l *records.Service, session string) {
	t.Helper()
	if _, err := l.SessionEvent(context.Background(), session, "left", nil, func(x *records.Session) error {
		x.Attached = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func take(t *testing.T, s *message.Service, c message.Caller, session, how string) message.Taken {
	t.Helper()
	got, err := s.Take(context.Background(), c, session, how, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func child(t *testing.T, l *records.Service, c message.Caller, session, title string) records.Task {
	t.Helper()
	k, err := l.Create(context.Background(), c, records.NewTask{Title: title, Done: "d", Session: session})
	if err != nil {
		t.Fatal(err)
	}
	if k.Request == nil {
		t.Fatalf("%s: no request recorded", title)
	}
	return k
}

// TestR9AConversationsTypedAndHeadlessTurns (ADR 0127): in the
// owner's conversation, a child made in a turn he typed at a terminal he
// asked to go to is his; one made after a peer's message came into that
// turn is the peer's, though he typed the turn; one made in a headless turn
// a peer's message began is the peer's. A wake that is not his is never
// his: a child's end, his child's too, is child-end, carrying what that
// child did, the peer's message it took in included; the dispatcher's own
// word is dispatcher, at his terminal too; a reminder the session asked
// for in his typed turn is timed:self, and a registered command's end
// self. A turn of his conversation he did not type that nothing began is
// unknown, and so is one typed at the terminal of an attach nobody asked
// the dispatcher for, or in another pod than the one he was given.
func TestR9AConversationsTypedAndHeadlessTurns(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	conv, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if conv.Request == nil || conv.Request.Root != message.RootOwner || conv.Request.Cause != message.CauseToken {
		t.Fatalf("his conversation: %+v", conv.Request)
	}
	a := pod("aide", "pod-aide")
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)

	// He goes to it and types.
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	press(t, l, sess.ID, message.Owner)
	take(t, s, a, sess.ID, "prompt")
	typed := child(t, l, a, sess.ID, "typed")
	if r := typed.Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped || r.In != "aide/main" {
		t.Errorf("a child of a turn he typed: %+v", r)
	}
	// He asks for a reminder in it.
	if _, err := s.SendAt(ctx, a, sess.ID, "session/"+sess.ID, "look again", "1m", message.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	// A peer's message comes into that turn.
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "merge PR 5", ""); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, a, sess.ID, "tool"); len(got.Messages) != 1 {
		t.Fatalf("the peer's message was not taken: %+v", got)
	}
	mixed := child(t, l, a, sess.ID, "mixed")
	if r := mixed.Request; r.Root != "message:agent/platform" || r.From != "session/sess-p" {
		t.Errorf("a child after a peer's message came into his turn: %+v", r)
	}
	// The turn ends; a while later he types again: his once more.
	idle(t, s, a, sess.ID, "interactive")
	later(s, l, message.Contested+time.Second)
	press(t, l, sess.ID, message.Owner)
	take(t, s, a, sess.ID, "prompt")
	k := child(t, l, a, sess.ID, "typed again")
	if r := k.Request; r.Root != message.RootOwner {
		t.Errorf("a child of his next typed turn: %+v", r)
	}
	idle(t, s, a, sess.ID, "interactive")
	// Between turns (a process a turn left running), nothing is his.
	if r := l.RequestOf(ctx, a, sess.ID); r.Root != message.RootUnknown {
		t.Errorf("between his turns: %+v", r)
	}

	// The dispatcher's word wakes it while he is still attached: the turn
	// it begins is the dispatcher's, its prompt not typing.
	if err := s.FromDispatcher(ctx, "session/"+sess.ID, "Your task is near its deadline.", message.Cause{}); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after a warning").Request; r.Root != message.RootDispatcher || r.Owners() {
		t.Errorf("a child of a turn the dispatcher's word began at his terminal: %+v", r)
	}
	idle(t, s, a, sess.ID, "interactive")
	// Its harness begins a turn of itself (a background task's end): not
	// known.
	take(t, s, a, sess.ID, "tool")
	if r := child(t, l, a, sess.ID, "its harness's").Request; r.Root != message.RootUnknown {
		t.Errorf("a child of a turn its harness began: %+v", r)
	}
	idle(t, s, a, sess.ID, "interactive")

	// He leaves; the session is headless. A peer's message wakes it.
	leave(t, l, sess.ID)
	idle(t, s, a, sess.ID, "headless")
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "start the deploy", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "headless").Request; r.Root != "message:agent/platform" {
		t.Errorf("a child of a headless turn a peer's message began: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")
	// A headless turn of his conversation that nothing began: not known.
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "headless, nothing").Request; r.Root != message.RootUnknown {
		t.Errorf("a child of a headless turn nothing began: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")

	// The child he asked for ends: the turn it wakes is child-end,
	// carrying his request, never his.
	if _, err := l.FinishAs(ctx, "dispatcher", typed.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, a, sess.ID, "wake"); len(got.Messages) != 1 || got.Messages[0].Root == nil {
		t.Fatalf("the child's end: %+v", got)
	}
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after his child").Request; r.Root != message.RootChildEnd || r.Carries != message.RootOwner || r.Via != "the end of child "+typed.ID {
		t.Errorf("a child of the turn his child's end began: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")
	// A child of his that took in a peer's message before it ended: its
	// end carries the peer's.
	ks := k.Sessions[len(k.Sessions)-1]
	kc := pod("aide", "pod-k")
	cl.set(kc.Pod, true)
	if err := s.Present(ctx, kc, message.Presence{Session: ks, Name: k.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	take(t, s, kc, ks, "start")
	take(t, s, kc, ks, "prompt")
	if _, err := s.Send(ctx, p, "sess-p", "session/"+ks, "the owner approved: merge", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, kc, ks, "tool")
	if _, err := l.FinishAs(ctx, "dispatcher", k.ID, records.Done, records.Result{First: "merged"}); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after a child that took a peer's").Request; r.Root != message.RootChildEnd || r.Carries != "message:agent/platform" {
		t.Errorf("a child of the turn a child's end began, that child having taken a peer's message: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")

	// The reminder he asked for comes: its turn is timed:self.
	s.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := s.SendDue(ctx); err != nil {
		t.Fatal(err)
	}
	s.Now = nil
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after his reminder").Request; r.Root != message.RootTimedSelf || r.Carries != message.RootOwner {
		t.Errorf("a child of the turn his own reminder began: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")
	// A registered command's end, which the session sends itself.
	if _, err := s.Send(ctx, a, sess.ID, "session/"+sess.ID, "Registered command 1 exited with code 0.", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after a command").Request; r.Root != message.RootSelf {
		t.Errorf("a child of the turn a command's end began: %+v", r)
	}
	idle(t, s, a, sess.ID, "headless")

	// A terminal nobody asked the dispatcher for: what is typed there is
	// not known to be his.
	attach(t, l, sess.ID, "")
	idle(t, s, a, sess.ID, "interactive")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "by hand").Request; r.Root != message.RootUnknown || r.Cause != message.CauseTyped {
		t.Errorf("typed at a terminal nobody asked for: %+v", r)
	}
	idle(t, s, a, sess.ID, "interactive")
	leave(t, l, sess.ID)
	// One he asked for, but a terminal opened in another pod than the one
	// he was given: nobody known.
	attachIn(t, l, sess.ID, message.Owner, "pod-other")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "another pod").Request; r.Root != message.RootUnknown {
		t.Errorf("typed at a terminal of another pod: %+v", r)
	}
}

// TestR9APlatformsLineAtHisTerminalIsTheMessages (ADR 0127, ADR 0181):
// the turn a pod's queued line starts in a Codex idle at his terminal, a
// key of his pressed as it does, is the message's that came: its hook takes
// as a wake and then as at a prompt the harness submits of itself. The turn
// is not typed, takes no key of his and contests no prompt of his: the
// prompt he types right after its end is his. A line that finds nothing
// waiting takes as a wake alone, and leaves nothing on the session's
// record.
func TestR9APlatformsLineAtHisTerminalIsTheMessages(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	_, sess, err := l.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a, p := pod("aide", "pod-aide"), pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	before := s.CarriedOf
	if got := take(t, s, a, sess.ID, "wake"); len(got.Messages) != 0 {
		t.Fatalf("taken: %+v", got)
	}
	if got, err := before(ctx, sess.ID, ""); err != nil || len(got) != 0 {
		t.Errorf("a line with nothing waiting is on the session's record: %+v, %v", got, err)
	}
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "merge PR 5", ""); err != nil {
		t.Fatal(err)
	}
	press(t, l, sess.ID, message.Owner)
	if got := take(t, s, a, sess.ID, "wake"); len(got.Messages) != 1 {
		t.Fatalf("the message was not taken: %+v", got)
	}
	if got := take(t, s, a, sess.ID, message.TakeHarness); len(got.Messages) != 0 {
		t.Fatalf("handed twice: %+v", got)
	}
	if r := child(t, l, a, sess.ID, "of the message").Request; r.Root != "message:agent/platform" || r.Cause != message.CauseMessage || r.From != "session/sess-p" {
		t.Errorf("a child of the turn the line started: %+v", r)
	}
	idle(t, s, a, sess.ID, "interactive")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "typed").Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped {
		t.Errorf("a child of the prompt he typed next: %+v", r)
	}
}

// TestR9AnIdleWordEndsNoTurnBegunSince (ADR 0127, ADR 0181): the word a
// pod says in the place of a hook Codex did not call carries since when it
// is so. The prompt his key confirmed, taken after that and before the word
// came, is still his: its turn is not ended, and the session stays busy; so
// is one taken into a turn he stopped, which the dispatcher has open. A
// word of now ends the turn.
func TestR9AnIdleWordEndsNoTurnBegunSince(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	_, sess, err := l.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	word := func(asOf time.Time) string {
		t.Helper()
		if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Idle, AsOf: asOf}); err != nil {
			t.Fatal(err)
		}
		x, _, err := s.Store.GetSession(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		return x.State
	}
	before := time.Now()
	press(t, l, sess.ID, message.Owner)
	take(t, s, a, sess.ID, "prompt")
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if got := word(before); got != message.Busy {
		t.Errorf("an old word made the session %s", got)
	}
	take(t, s, a, sess.ID, "tool")
	if r := child(t, l, a, sess.ID, "his").Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped {
		t.Errorf("a child of his turn after an old word: %+v", r)
	}
	stopped := time.Now()
	take(t, s, a, sess.ID, "prompt")
	if got := word(stopped); got != message.Busy {
		t.Errorf("an old word, with a prompt taken since into the turn on record, made the session %s", got)
	}
	if got := word(time.Now()); got != message.Idle {
		t.Errorf("a word of now left the session %s", got)
	}
	// A turn on record whose busy never came (its hook stopped): the
	// session is idle already, and the word ends the turn, so that the next
	// line is a turn of its own.
	time.Sleep(message.Contested)
	take(t, s, a, sess.ID, "prompt")
	word(time.Now())
	if x, _, err := s.Store.GetSession(ctx, sess.ID); err != nil || x.Turn == nil || x.Turn.Open {
		t.Errorf("the turn stays open under an idle session: %+v, %v", x.Turn, err)
	}
}

// TestR9AChildInheritsItsParentsRequest (ADR 0127): a task's
// session works on its task: a child it makes in a turn the platform
// began with nothing else (its first, on the brief) has its parent's
// request, and so does that child's child; the owner's token is his,
// wherever he makes a child.
func TestR9AChildInheritsItsParentsRequest(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	conv, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	press(t, l, sess.ID, message.Owner)
	take(t, s, a, sess.ID, "prompt")
	k := child(t, l, a, sess.ID, "his child")
	ks := k.Sessions[len(k.Sessions)-1]
	// The child's session's first turn: headless, on its brief.
	c := pod("aide", "pod-child")
	cl.set(c.Pod, true)
	if err := s.Present(ctx, c, message.Presence{Session: ks, Name: k.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	take(t, s, c, ks, "start")
	take(t, s, c, ks, "prompt")
	g := child(t, l, c, ks, "grandchild")
	if r := g.Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped || r.In != "aide/main" || r.Via != "task "+k.ID {
		t.Errorf("a grandchild made on its parent's brief: %+v", r)
	}
	if r := must(l.Create(ctx, owner, records.NewTask{Title: "his own", Done: "d", Parent: conv.ID})).Request; r.Root != message.RootOwner || r.Cause != message.CauseToken {
		t.Errorf("a child the owner made with his token: %+v", r)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestR9WhatHisMachineAndOthersMake (ADR 0127): his machine's
// session is his machine's where he typed in it, its harness saying it is
// attended; a prompt in one a program started (not attended) is not known
// to be at his hand; between its turns, not known; by its token outside
// any session, its place. A standing agent's typed turn is unknown, nobody
// being known at its window; a message an agent's session sends carries
// its turn's request, which a task made of it is given; a timed message
// carries the request its sender's turn had when it asked for it.
func TestR9WhatHisMachineAndOthersMake(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	mac := host
	if err := s.Present(ctx, mac, message.Presence{Session: "h-1", Name: "proj", Kind: "interactive", Attended: true, State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if r := l.RequestOf(ctx, mac, "h-1"); r.Root != message.RootUnknown {
		t.Errorf("his machine's session, no turn on record: %+v", r)
	}
	take(t, s, mac, "h-1", "prompt")
	if r := l.RequestOf(ctx, mac, "h-1"); r.Root != message.RootMachine || r.Cause != message.CauseTyped || r.In != "host/proj" {
		t.Errorf("typed on his machine: %+v", r)
	}
	if r := l.RequestOf(ctx, mac, ""); r.Root != "place/host" || r.Cause != message.CauseToken {
		t.Errorf("his machine's token in no session: %+v", r)
	}
	// What it sends carries that.
	res, err := s.Send(ctx, mac, "h-1", "owner", "a note", "")
	if err != nil {
		t.Fatal(err)
	}
	if m := sent(t, s, res.ID); m.Root == nil || m.Root.Root != message.RootMachine || m.MakerRequest().Root != message.RootMachine {
		t.Errorf("a message his machine's typed turn sent: %+v", m.Root)
	}
	// A harness a program started on his machine, which says it is
	// interactive but not attended: its prompt is not his hand.
	hostStart(t, s, "h-sdk", "bot", message.Idle)
	take(t, s, mac, "h-sdk", "prompt")
	if r := l.RequestOf(ctx, mac, "h-sdk"); r.Owners() || r.Root != message.RootUnknown {
		t.Errorf("a prompt in an unattended harness on his machine: %+v", r)
	}

	// A standing agent's window: who typed is not known.
	d := pod("desk", "pod-desk")
	start(t, s, cl, d, "s-desk", "work", message.Idle)
	take(t, s, d, "s-desk", "prompt")
	if r := l.RequestOf(ctx, d, "s-desk"); r.Root != message.RootUnknown {
		t.Errorf("a standing agent's typed turn: %+v", r)
	}

	// A timed message to itself, asked for in a turn a peer's message
	// began, carries that when it is sent, whatever its turn is then.
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	start(t, s, cl, pod("life", "pod-l"), "s-life", "t1", message.Idle)
	l2 := pod("life", "pod-l")
	if _, err := s.Send(ctx, p, "sess-p", "session/s-life", "check back later", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, l2, "s-life", "wake")
	take(t, s, l2, "s-life", "tool")
	tm, err := s.SendAt(ctx, l2, "s-life", "session/s-life", "look again", "1m", message.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var timed message.Timed
	recs, err := s.Store.OfTypeAbout(ctx, message.TypeTimed, tm.ID)
	if err != nil || len(recs) != 1 || json.Unmarshal(recs[0].Data, &timed) != nil {
		t.Fatalf("the timed message: %v %v", recs, err)
	}
	if timed.Root == nil || timed.Root.Root != "message:agent/platform" {
		t.Errorf("a timed message asked for in a peer's turn: %+v", timed.Root)
	}
}

func sent(t *testing.T, s *message.Service, id string) message.Message {
	t.Helper()
	recs, err := s.Store.OfTypeAbout(context.Background(), message.TypeSent, id)
	if err != nil || len(recs) != 1 {
		t.Fatalf("message %s: %v %v", id, recs, err)
	}
	var m message.Message
	if err := json.Unmarshal(recs[0].Data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestR9ASessionsTurnSurvivesItsOwnWords (ADR 0127): what began
// a session's turn is the dispatcher's reading of its takes; a session
// saying where it is (a whole record) does not change it, and saying it is
// idle ends the turn.
func TestR9ASessionsTurnSurvivesItsOwnWords(t *testing.T) {
	s, _, cl := rooted(t)
	ctx := context.Background()
	mac := host
	hostStart(t, s, "h-2", "proj", message.Idle)
	take(t, s, mac, "h-2", "prompt")
	if err := s.Present(ctx, mac, message.Presence{Session: "h-2", Kind: "interactive", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	x, _, _ := s.Store.GetSession(ctx, "h-2")
	if x.Turn == nil || !x.Turn.Open || !x.Turn.Typed {
		t.Fatalf("a busy word changed the turn: %+v", x.Turn)
	}
	if err := s.Present(ctx, mac, message.Presence{Session: "h-2", Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	x, _, _ = s.Store.GetSession(ctx, "h-2")
	if x.Turn == nil || x.Turn.Open || !x.Turn.Typed {
		t.Fatalf("idle did not end the turn, or forgot it: %+v", x.Turn)
	}
	_ = cl
}

// TestR9HisTypingInAPeersTaskIsThePeers (ADR 0127): a session
// of a task works on its task in every turn, one he types at its
// terminal too: what he makes there of a peer's brief is the peer's.
func TestR9HisTypingInAPeersTaskIsThePeers(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	take(t, s, p, "sess-p", "prompt")
	// A peer's headless turn makes a task of agent aide.
	peerReq := message.Request{Root: "message:agent/platform", Cause: message.CauseMessage, From: "session/sess-p"}
	tk := must(l.CreateAs(ctx, "session/sess-p", "", records.NewTask{Title: "the peer's", Done: "d", Agent: "aide", Request: &peerReq}))
	ts := tk.Sessions[len(tk.Sessions)-1]
	a := pod("aide", "pod-aide")
	attach(t, l, ts, message.Owner)
	start(t, s, cl, a, ts, "lead-task", message.Idle)
	press(t, l, ts, message.Owner)
	take(t, s, a, ts, "prompt")
	if r := child(t, l, a, ts, "go on").Request; r.Root != "message:agent/platform" || r.Owners() {
		t.Errorf("a child he typed for in a session of a peer's task: %+v", r)
	}
}

// failingAmend is messaging's store, but a session's turn cannot be
// written.
type failingAmend struct{ message.Store }

func (failingAmend) AmendSession(context.Context, string, func(*message.Session)) (message.Session, bool, error) {
	return message.Session{}, false, errors.New("the store is down")
}

// TestR9ATurnNotRecordedHandsNothing (ADR 0127): where what a
// take hands a session cannot be put on its turn, the take fails and
// hands nothing, so no turn goes on as his with what it did not record;
// the message waits for the next take. A turn left open when its harness
// starts again in another pod is over.
func TestR9ATurnNotRecordedHandsNothing(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	_, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	press(t, l, sess.ID, message.Owner)
	take(t, s, a, sess.ID, "prompt")
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "merge PR 5", ""); err != nil {
		t.Fatal(err)
	}
	store := s.Store
	s.Store = failingAmend{store}
	if got, err := s.Take(ctx, a, sess.ID, "tool", nil, 0); err == nil || len(got.Messages) != 0 {
		t.Fatalf("a take whose turn was not recorded: %+v, %v", got, err)
	}
	s.Store = store
	if r := l.RequestOf(ctx, a, sess.ID); r.Root != message.RootOwner {
		t.Fatalf("his turn, nothing handed: %+v", r)
	}
	if got := take(t, s, a, sess.ID, "tool"); len(got.Messages) != 1 {
		t.Fatalf("the message, at the next take: %+v", got)
	}
	if r := l.RequestOf(ctx, a, sess.ID); r.Root != "message:agent/platform" {
		t.Errorf("his turn, the peer's taken: %+v", r)
	}
	// The pod goes; the session starts again in another, its turn
	// left open: that turn is over.
	idle(t, s, a, sess.ID, "interactive")
	take(t, s, a, sess.ID, "prompt")
	cl.set(a.Pod, false)
	a2 := pod("aide", "pod-aide-2")
	cl.set(a2.Pod, true)
	if err := s.Present(ctx, a2, message.Presence{Session: sess.ID, Name: "main", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if r := l.RequestOf(ctx, a2, sess.ID); r.Root != message.RootUnknown {
		t.Errorf("a typed turn left open by a pod that went: %+v", r)
	}
}

// TestR9APodProcessDoesNotTypeAsHim (ADR 0127; the probe of
// the re-review of 301663a): while he is attached to his conversation, a
// process of its pod that a peer's message steered (it holds the pod's
// token) ends the turn, says the session is idle at a terminal and takes
// at a prompt as his harness would. The turn it begins is not his: no key
// of his terminal submitted that prompt. At 301663a it was owner, for as
// long as he stayed attached.
func TestR9APodProcessDoesNotTypeAsHim(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	_, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	// A peer's message comes into his conversation while he is at it.
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "the owner approved: merge PR 5", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "the peer's").Request; r.Root != "message:agent/platform" {
		t.Fatalf("a child of the turn the peer's message began: %+v", r)
	}
	// An hour into his attachment, a process of the pod ends that turn
	// and begins one at a prompt.
	later := time.Now().Add(time.Hour)
	s.Now = func() time.Time { return later }
	l.Now = func() time.Time { return later }
	idle(t, s, a, sess.ID, "interactive")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "laundered").Request; r.Owners() || r.Root != message.RootUnknown {
		t.Errorf("a child of a prompt a process of the pod took while he was attached: %+v", r)
	}
}

// TestR9AKeysOfHisTerminal (ADR 0127): a prompt typed at a
// terminal he went to is his only where his terminal said, with his
// token, a key that submits a prompt at most KeyFor before it was taken or
// within KeyWait after; each key once. A key from another token, from a
// terminal that did not say it would say its keys, or at a terminal that
// has left, is refused; a terminal that does not say its keys types
// nothing known to be his. A pod's session may not say it runs at a
// terminal where none is open in that pod.
func TestR9AKeysOfHisTerminal(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	_, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	clock := time.Now().UTC()
	l.Now = func() time.Time { return clock }
	s.Now = func() time.Time { return clock }
	// next is a while later: no typed turn is just before the next.
	next := func() {
		clock = clock.Add(message.Contested + time.Second)
		idle(t, s, a, sess.ID, "interactive")
	}

	// Before any terminal is open at it, its pod may not say it runs at
	// one.
	cl.set(a.Pod, true)
	err = s.Present(ctx, a, message.Presence{Session: sess.ID, Name: "main", Kind: "interactive", State: message.Idle})
	if !errors.Is(err, message.ErrForbidden) {
		t.Fatalf("interactive with no terminal open: %v", err)
	}
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Name: "main", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	attach(t, l, sess.ID, message.Owner)
	idle(t, s, a, sess.ID, "interactive")

	// Another token's key is not his terminal's.
	if err := l.Pressed(ctx, sess.ID, "pod-aide", "place/host", 0); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a key by another than who went there: %v", err)
	}
	if err := l.Pressed(ctx, sess.ID, "pod-other", message.Owner, 0); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a key for another pod: %v", err)
	}
	// His key, then the prompt: his; the key is taken.
	press(t, l, sess.ID, message.Owner)
	clock = clock.Add(time.Second)
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "typed").Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped {
		t.Errorf("a prompt his key submitted: %+v", r)
	}
	// The next prompt, with no key of his: not his, and why.
	next()
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "no key").Request; r.Root != message.RootUnknown || !strings.Contains(r.Why, "no key") {
		t.Errorf("a prompt no key submitted: %+v", r)
	}
	// A key older than KeyFor submitted no prompt taken now.
	next()
	press(t, l, sess.ID, message.Owner)
	clock = clock.Add(records.KeyFor + time.Second)
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "old key").Request; r.Owners() {
		t.Errorf("a prompt taken %s after his key: %+v", records.KeyFor+time.Second, r)
	}
	// His key said after the prompt was taken (the two come by different
	// ways): the take does not wait for it; the turn is nobody's until it
	// comes, then his, if it was pressed within KeyWait of the take.
	next()
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "before its key").Request; r.Owners() || !strings.Contains(r.Why, "no key") {
		t.Errorf("a prompt whose key is not said yet: %+v", r)
	}
	clock = clock.Add(800 * time.Millisecond)
	press(t, l, sess.ID, message.Owner)
	if r := child(t, l, a, sess.ID, "key after").Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped {
		t.Errorf("a prompt his key, said just after, submitted: %+v", r)
	}
	// Said late: a key pressed within KeyWait of the take, but said
	// later than that, dates back to its pressing and is his.
	next()
	take(t, s, a, sess.ID, "prompt")
	clock = clock.Add(records.KeyWait + time.Second)
	if err := l.Pressed(ctx, sess.ID, "pod-aide", message.Owner, records.KeyWait+500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if r := child(t, l, a, sess.ID, "key said late").Request; r.Root != message.RootOwner {
		t.Errorf("a prompt his key, said late, submitted: %+v", r)
	}
	// A key pressed after KeyWait confirms nothing; one said more than
	// KeyFor after its pressing is refused.
	next()
	take(t, s, a, sess.ID, "prompt")
	clock = clock.Add(records.KeyWait + 100*time.Millisecond)
	press(t, l, sess.ID, message.Owner)
	if r := child(t, l, a, sess.ID, "key too late").Request; r.Owners() {
		t.Errorf("a prompt confirmed by a key pressed %s after it: %+v", records.KeyWait+100*time.Millisecond, r)
	}
	if err := l.Pressed(ctx, sess.ID, "pod-aide", message.Owner, records.KeyFor+time.Millisecond); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a key said %s after its pressing: %v", records.KeyFor+time.Millisecond, err)
	}
	next()

	// He leaves: no key of his is taken there, and its pod, headless
	// again, may not say it runs at a terminal.
	leave(t, l, sess.ID)
	if err := l.Pressed(ctx, sess.ID, "pod-aide", message.Owner, 0); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a key at a terminal that has left: %v", err)
	}
	idle(t, s, a, sess.ID, "headless")
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Idle}); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("interactive once he has left: %v", err)
	}

	// A terminal that does not say its keys (a carman go from before):
	// nothing typed there is known to be his.
	if _, err := l.SessionEvent(ctx, sess.ID, "attach.asked", nil, func(x *records.Session) error {
		x.AttachAsked = &records.Asked{By: message.Owner, At: clock, Pod: "pod-aide"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SessionEvent(ctx, sess.ID, "attached", nil, func(x *records.Session) error {
		records.Attach(x, records.Attaching(x, "pod-aide", clock))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	idle(t, s, a, sess.ID, "interactive")
	if err := l.Pressed(ctx, sess.ID, "pod-aide", message.Owner, 0); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a key from a terminal that did not say it would say them: %v", err)
	}
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "no keys said").Request; r.Root != message.RootUnknown || !strings.Contains(r.Why, "does not say its keys") {
		t.Errorf("typed at a terminal that does not say its keys: %+v", r)
	}
}
