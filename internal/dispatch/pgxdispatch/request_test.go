package pgxdispatch

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// rooted is messaging and the lifecycle's records wired as the
// dispatcher wires them for requests (ADR new-root-giver), with an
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
	l.OwnRequest = s.OwnRequestOf
	l.TellCarrying = s.FromDispatcherCarrying
	s.RootOf = l.RequestOf
	s.Typist = l.Typist
	return s, l, cl
}

// attach records, as the runner does, that he (by) asked to go to a
// session and that its pod opened a terminal: the terminal is his.
func attach(t *testing.T, l *records.Service, session, by string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := l.SessionEvent(ctx, session, "attach.asked", nil, func(x *records.Session) error {
		x.AttachAsked = &records.Asked{By: by, At: now}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SessionEvent(ctx, session, "attached", nil, func(x *records.Session) error {
		records.Attach(x, &records.Attachment{Pod: "pod-aide", At: now, By: records.AttachedBy(x, now)})
		return nil
	}); err != nil {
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

// TestR9AConversationsTypedAndHeadlessTurns (ADR new-root-giver): in the
// owner's conversation, a child made in a turn he typed at a terminal he
// asked to go to is his; one made after a peer's message came into that
// turn is the peer's, though he typed the turn; one made in a headless turn
// a peer's message began is the peer's; one made in a headless turn a
// child's end began carries that child's request. A turn typed at the
// terminal of an attach nobody asked the dispatcher for is unknown.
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
	take(t, s, a, sess.ID, "prompt")
	typed := child(t, l, a, sess.ID, "typed")
	if r := typed.Request; r.Root != message.RootOwner || r.Cause != message.CauseTyped || r.In != "aide/main" {
		t.Errorf("a child of a turn he typed: %+v", r)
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
	// The turn ends; he types again: his once more.
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "typed again").Request; r.Root != message.RootOwner {
		t.Errorf("a child of his next typed turn: %+v", r)
	}
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}

	// He leaves; the session is headless. A peer's message wakes it.
	leave(t, l, sess.ID)
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, p, "sess-p", "session/"+sess.ID, "start the deploy", ""); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "headless").Request; r.Root != "message:agent/platform" {
		t.Errorf("a child of a headless turn a peer's message began: %+v", r)
	}
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}

	// The child he asked for ends: the turn it wakes carries his request.
	if _, err := l.FinishAs(ctx, "dispatcher", typed.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, a, sess.ID, "wake"); len(got.Messages) != 1 || got.Messages[0].Root == nil {
		t.Fatalf("the child's end: %+v", got)
	}
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after his child").Request; r.Root != message.RootOwner || r.Via != "the end of child "+typed.ID {
		t.Errorf("a child of the turn his child's end began: %+v", r)
	}
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	// The peer's child ends: its turn carries the peer's request.
	if _, err := l.FinishAs(ctx, "dispatcher", mixed.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "wake")
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "after the peer's child").Request; r.Root != "message:agent/platform" {
		t.Errorf("a child of the turn the peer's child's end began: %+v", r)
	}
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}

	// A terminal nobody asked the dispatcher for: what is typed there is
	// not known to be his.
	attach(t, l, sess.ID, "")
	if err := s.Present(ctx, a, message.Presence{Session: sess.ID, Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	take(t, s, a, sess.ID, "prompt")
	if r := child(t, l, a, sess.ID, "by hand").Request; r.Root != message.RootUnknown || r.Cause != message.CauseTyped {
		t.Errorf("typed at a terminal nobody asked for: %+v", r)
	}
}

// TestR9AChildInheritsItsParentsRequest (ADR new-root-giver): a task's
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

// TestR9WhatHisMachineAndOthersMake (ADR new-root-giver): his machine's
// session is his machine's where he typed in it, its place where nothing
// says so, and its place by its token outside any session; a standing
// agent's typed turn is unknown, nobody being known at its window; a
// message an agent's session sends carries its turn's request, which a
// task made of it is given; a timed message carries the request its
// sender's turn had when it asked for it.
func TestR9WhatHisMachineAndOthersMake(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	mac := host
	hostStart(t, s, "h-1", "proj", message.Idle)
	if r := l.RequestOf(ctx, mac, "h-1"); r.Root != "place/host" {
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

// TestR9ASessionsTurnSurvivesItsOwnWords (ADR new-root-giver): what began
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
