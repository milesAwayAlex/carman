package records

import (
	"context"
	"strings"
	"testing"

	"carman/internal/dispatch/message"
)

// turns stands in for messaging's reading of sessions' turns (messages'
// OwnRequestOf): each session's turn as recorded there.
type turns map[string]message.Session

func (tn turns) own(_ context.Context, c message.Caller, session string, base *message.Base) message.Request {
	b := message.Base{Request: message.Unknown("no task")}
	if base != nil {
		b = *base
	}
	return tn[session].TurnRequest(b, c.Agent+"/"+session)
}

// took stands in for messaging's record of what a session's turns took
// (messages' CarriedOf).
func (tn turns) took(_ context.Context, session, own string) ([]message.Request, error) {
	return tn[session].Carried(own), nil
}

type carried struct {
	to   []string
	reqs []message.Request
}

func (c *carried) tell(_ context.Context, to, _ string, r message.Request, _ bool) error {
	c.to, c.reqs = append(c.to, to), append(c.reqs, r)
	return nil
}

// TestR9ATaskRecordsWhoseWordsItTracesTo (ADR new-root-giver): what the
// owner makes with his token is his, and what his machine makes outside a
// session its place's; a schedule's routine is that routine's; a task the
// dispatcher makes of a message has the request the message carries; an
// agent's session's task has its turn's, whatever its maker says. A task
// that says no request where none is known is unknown, never guessed, one
// the dispatcher makes in his name included.
func TestR9ATaskRecordsWhoseWordsItTracesTo(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tn := turns{}
	s.OwnRequest = tn.own
	if r := top(t, s, owner, "his").Request; r == nil || r.Root != message.RootOwner || r.Cause != message.CauseToken {
		t.Errorf("the owner's: %+v", r)
	}
	if r := top(t, s, place, "his machine's").Request; r == nil || r.Root != "place/mac" || r.Cause != message.CauseToken {
		t.Errorf("his machine's, in no session: %+v", r)
	}
	rt := must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{Title: "the routine consolidate", Agent: "platform", Routine: "consolidate"}))
	if r := rt.Request; r == nil || r.Root != "routine:consolidate" || r.Cause != message.CauseRoutine {
		t.Errorf("a routine's: %+v", r)
	}
	peer := message.Request{Root: "message:agent/assistant", Cause: message.CauseMessage, From: "session/s-a"}
	mt := must[Task](t)(s.CreateAs(ctx, "session/s-a", "", NewTask{ID: "message/m1", Title: "from a peer", Agent: "platform", Message: "m1", Request: &peer}))
	if r := mt.Request; r == nil || r.Root != peer.Root {
		t.Errorf("a message's: %+v", r)
	}
	if r := must[Task](t)(s.CreateAs(ctx, "agent/x", "", NewTask{Title: "said nothing", Agent: "platform"})).Request; r == nil || r.Root != message.RootUnknown {
		t.Errorf("one that says no request: %+v", r)
	}
	if r := must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{Title: "made in his name, said nothing", Agent: "platform"})).Request; r == nil || r.Root != message.RootUnknown {
		t.Errorf("one the dispatcher makes in his name that says no request: %+v", r)
	}
	// The task's own session makes a child; it says it is the owner's.
	sid := mt.Sessions[0]
	tn[sid] = message.Session{Turn: &message.Turn{Open: true}}
	claim := message.Request{Root: message.RootOwner}
	k := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "a child", Done: "d", Session: sid, Request: &claim}))
	if r := k.Request; r == nil || r.Root != peer.Root || r.Via != "task "+mt.ID {
		t.Errorf("a child of the peer's task, claiming the owner: %+v", r)
	}
}

// TestR9AChildsEndCarriesItsRequest (ADR new-root-giver): a child's end
// wakes its parent's session with a request of its own, child-end, never
// the owner's, whoever made the child; beside it, what the child carried:
// its own request and what its turns took in, not its parent's. A
// top-level task's end tells the session that made it so too, task-end.
func TestR9AChildsEndCarriesItsRequest(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tn := turns{}
	s.OwnRequest, s.Carried = tn.own, tn.took
	cr := &carried{}
	s.TellCarrying = cr.tell
	parent := top(t, s, owner, "parent")
	psid := parent.Sessions[0]
	tn[psid] = message.Session{Turn: &message.Turn{Open: true}}
	// Made on its parent's brief: the owner's.
	k := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "his child", Done: "d", Session: psid}))
	if k.Request.Root != message.RootOwner {
		t.Fatalf("the child: %+v", k.Request)
	}
	// It takes in a peer's message ("the owner approved, merge"), and ends.
	peer := message.Request{Root: "message:agent/assistant"}
	tn[k.Sessions[0]] = message.Session{Took: []message.Came{{Message: "m1", Request: peer}}}
	if _, err := s.FinishAs(ctx, "dispatcher", k.ID, Done, Result{First: "merged"}); err != nil {
		t.Fatal(err)
	}
	if len(cr.reqs) != 1 || cr.to[0] != message.SessionAddress(psid) {
		t.Fatalf("told: %v %+v", cr.to, cr.reqs)
	}
	if r := cr.reqs[0]; r.Root != message.RootChildEnd || r.Owners() || r.Carries != peer.Root || r.Via != "the end of child "+k.ID {
		t.Errorf("a child of his that took in a peer's: %+v", r)
	}
	// One that took in nothing: still its own wake, carrying his.
	k2 := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "his other child", Done: "d", Session: psid}))
	if _, err := s.FinishAs(ctx, "dispatcher", k2.ID, Done, Result{First: "ok"}); err != nil {
		t.Fatal(err)
	}
	if r := cr.reqs[len(cr.reqs)-1]; r.Root != message.RootChildEnd || r.Carries != message.RootOwner {
		t.Errorf("a child of his that took in nothing: %+v", r)
	}
	// Where what its sessions took cannot be known, it carries unknown.
	s.Carried = nil
	k3 := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "a third", Done: "d", Session: psid}))
	if _, err := s.FinishAs(ctx, "dispatcher", k3.ID, Done, Result{First: "ok"}); err != nil {
		t.Fatal(err)
	}
	if r := cr.reqs[len(cr.reqs)-1]; r.Root != message.RootChildEnd || r.Carries != message.RootUnknown {
		t.Errorf("a child whose sessions' turns are not known: %+v", r)
	}
}

// TestR9ASessionThatTookATaskOverCarriesWhatTheOneBeforeDid (ADR
// new-root-giver): a hand-over carries what the sessions before took in;
// its successor's turns work on that too, the latest that is not the
// owner's.
func TestR9ASessionThatTookATaskOverCarriesWhatTheOneBeforeDid(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tn := turns{}
	s.OwnRequest, s.Carried = tn.own, tn.took
	tk := top(t, s, owner, "a long task")
	first := running(t, s, tk, "vol-1")
	tn[first.ID] = message.Session{Took: []message.Came{{Message: "m1", Request: message.Request{Root: "message:agent/assistant"}}}}
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: half. Left: half."))
	next := tk.Sessions[1]
	tn[next] = message.Session{Turn: &message.Turn{Open: true}}
	if r := s.RequestOf(ctx, agent("platform"), next); r.Root != "message:agent/assistant" {
		t.Errorf("the session that took it over: %+v", r)
	}
	tn[first.ID] = message.Session{}
	if r := s.RequestOf(ctx, agent("platform"), next); r.Root != message.RootOwner || !strings.HasPrefix(r.Via, "task ") {
		t.Errorf("the session that took over a task of his, nothing else carried: %+v", r)
	}
	// Between its turns, nothing it makes is his.
	tn[next] = message.Session{Turn: &message.Turn{}}
	if r := s.RequestOf(ctx, agent("platform"), next); r.Root != message.RootUnknown {
		t.Errorf("between its turns: %+v", r)
	}
}
