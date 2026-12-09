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
// that says no request where none is known is unknown, never guessed.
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
// wakes its parent's session with the child's own request; a top-level
// task's end tells the session that made it with the task's.
func TestR9AChildsEndCarriesItsRequest(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tn := turns{}
	s.OwnRequest = tn.own
	cr := &carried{}
	s.TellCarrying = cr.tell
	parent := top(t, s, owner, "parent")
	psid := parent.Sessions[0]
	peer := message.Request{Root: "message:agent/assistant"}
	tn[psid] = message.Session{Turn: &message.Turn{Open: true, Came: []message.Came{{Message: "m1", Request: peer}}}}
	k := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "peer's child", Done: "d", Session: psid}))
	if k.Request.Root != peer.Root {
		t.Fatalf("the child: %+v", k.Request)
	}
	if _, err := s.FinishAs(ctx, "dispatcher", k.ID, Done, Result{First: "ok"}); err != nil {
		t.Fatal(err)
	}
	if len(cr.reqs) != 1 || cr.to[0] != message.SessionAddress(psid) || cr.reqs[0].Root != peer.Root || cr.reqs[0].Via != "the end of child "+k.ID {
		t.Fatalf("told: %v %+v", cr.to, cr.reqs)
	}
}

// TestR9ASessionThatTookATaskOverCarriesWhatTheOneBeforeDid (ADR
// new-root-giver): a hand-over carries what the session before was doing;
// its successor's turns work on that too, the latest that is not the
// owner's.
func TestR9ASessionThatTookATaskOverCarriesWhatTheOneBeforeDid(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tn := turns{}
	s.OwnRequest = tn.own
	tk := top(t, s, owner, "a long task")
	first := running(t, s, tk, "vol-1")
	tn[first.ID] = message.Session{Turn: &message.Turn{Came: []message.Came{{Message: "m1", Request: message.Request{Root: "message:agent/assistant"}}}}}
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: half. Left: half."))
	next := tk.Sessions[1]
	if r := s.RequestOf(ctx, agent("platform"), next); r.Root != "message:agent/assistant" {
		t.Errorf("the session that took it over: %+v", r)
	}
	tn[first.ID] = message.Session{}
	if r := s.RequestOf(ctx, agent("platform"), next); r.Root != message.RootOwner || !strings.HasPrefix(r.Via, "task ") {
		t.Errorf("the session that took over a task of his, nothing else carried: %+v", r)
	}
}
