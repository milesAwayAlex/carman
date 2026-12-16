package records

import (
	"context"
	"testing"

	"carman/internal/dispatch/message"
)

// sessionOf is a task's latest session.
func sessionOf(t *testing.T, s *Service, id string) string {
	t.Helper()
	tk := must[Task](t)(func() (Task, error) { tk, _, err := s.Task(context.Background(), id); return tk, err }())
	if len(tk.Sessions) == 0 {
		t.Fatalf("task %s has no session", id)
	}
	return tk.Sessions[len(tk.Sessions)-1]
}

func makers(t *testing.T, s *Service, session string) []message.Maker {
	t.Helper()
	return must[[]message.Maker](t)(s.Makers(context.Background(), session))
}

// TestAskTheMakerOfATopLevelTaskIsTheSessionThatMadeIt (ADR
// 0138): a top-level task an agent's session made has that
// session for its maker, then that session's own task's maker; the walk
// stops at a task the owner made.
func TestAskTheMakerOfATopLevelTaskIsTheSessionThatMadeIt(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	desk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "desk work", Done: "d", Agent: "desk"}))
	deskSession := sessionOf(t, s, desk.ID)
	lead := must[Task](t)(s.Create(ctx, agent("desk"), NewTask{Title: "lead it", Done: "d", Agent: "lead", Top: true, Session: deskSession}))
	if lead.Parent != "" || lead.Creator != "agent/desk" || lead.CreatorSession != deskSession {
		t.Fatalf("the lead's task: %+v", lead)
	}
	got := makers(t, s, sessionOf(t, s, lead.ID))
	if len(got) != 1 || got[0].Session != deskSession || got[0].Below != lead.ID || got[0].Of != desk.ID || got[0].Parent ||
		got[0].Agent != "desk" || got[0].Name != desk.ID || !got[0].Known || got[0].Gone != "" {
		t.Fatalf("the lead's makers: %+v", got)
	}
	// The desk's own task is the owner's: it has none.
	if got := makers(t, s, deskSession); len(got) != 0 {
		t.Errorf("a session of the owner's task has makers: %+v", got)
	}
	// Its maker hands its task over: the session that took it is asked.
	must[Task](t)(s.Handover(ctx, agent("desk"), deskSession, desk.ID, "Done: half. Left: half.", ""))
	next := sessionOf(t, s, desk.ID)
	if got := makers(t, s, sessionOf(t, s, lead.ID)); len(got) != 1 || got[0].Session != next || next == deskSession ||
		len(got[0].Before) != 1 || got[0].Before[0] != deskSession {
		t.Errorf("after the maker's hand-over: %+v (the task's latest %s)", got, next)
	}
	// Its conversation's archive forgotten: gone.
	must[error](t)(nil, s.Store.(*Memory).Update(ctx, func(tx Tx) error {
		ss, _, _ := tx.Session(next)
		ss.Tier = TierForgotten
		return tx.PutSession(ss)
	}))
	if got := makers(t, s, sessionOf(t, s, lead.ID)); len(got) != 1 || got[0].Gone == "" {
		t.Errorf("a forgotten maker is not gone: %+v", got)
	}
}

// TestAskTheMakerOfAChildIsItsParentsSession (ADR 0138): a
// child's maker is its parent task's latest session, then the parent's
// maker, up to the top.
func TestAskTheMakerOfAChildIsItsParentsSession(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	desk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "desk work", Done: "d", Agent: "desk"}))
	deskSession := sessionOf(t, s, desk.ID)
	lead := must[Task](t)(s.Create(ctx, agent("desk"), NewTask{Title: "lead it", Done: "d", Agent: "lead", Top: true, Session: deskSession}))
	leadSession := sessionOf(t, s, lead.ID)
	kid := must[Task](t)(child(t, s, lead, "a part", NewTask{}))
	got := makers(t, s, sessionOf(t, s, kid.ID))
	if len(got) != 2 || got[0].Session != leadSession || !got[0].Parent || got[0].Of != lead.ID || got[0].Below != kid.ID ||
		got[1].Session != deskSession || got[1].Below != lead.ID {
		t.Fatalf("the child's makers: %+v", got)
	}
	// A child of the owner's task: its parent's session, and no more.
	ownKid := must[Task](t)(child(t, s, desk, "the desk's part", NewTask{}))
	if got := makers(t, s, sessionOf(t, s, ownKid.ID)); len(got) != 1 || got[0].Session != deskSession || !got[0].Parent {
		t.Errorf("a child of the owner's task: %+v", got)
	}
}

// TestAskTheMakerLeavesTheOwnersTasksAsTheyAre (ADR 0138):
// a task the owner made (his token, his machine's), an item of his queue
// an agent added, his conversation, a task the dispatcher made of a
// message no session sent, and a top-level task an agent's pod made with
// no session, have no maker: their sessions write to the owner.
func TestAskTheMakerLeavesTheOwnersTasksAsTheyAre(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	s.Attended = map[string][]string{"aide": nil}
	s.MaxLive = 50
	for name, tk := range map[string]Task{
		"the owner's":               must[Task](t)(s.Create(ctx, owner, NewTask{Title: "o", Done: "d", Agent: "lead"})),
		"his machine's":             must[Task](t)(s.Create(ctx, place, NewTask{Title: "p", Done: "d", Agent: "lead"})),
		"an item an agent added":    must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{ID: "message/q9", Title: "item", Agent: "lead", Message: "q9", AddedBy: "agent/desk", AddedSession: "sess-q"})),
		"a message's of no session": must[Task](t)(s.CreateAs(ctx, "agent/dreamer", "", NewTask{ID: "message/d9", Title: "questions", Agent: "lead", Message: "d9"})),
		"an attended agent's":       must[Task](t)(s.Create(ctx, owner, NewTask{Title: "talk", Done: "d", Agent: "aide"})),
	} {
		if got := makers(t, s, sessionOf(t, s, tk.ID)); len(got) != 0 {
			t.Errorf("%s task has makers: %+v", name, got)
		}
	}
	// A task an agent's session made, under an attended agent's session
	// (his conversation): that session, and nothing above it.
	talk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "talk 2", Done: "d", Agent: "aide"}))
	s.Creators["aide"] = s.Creators["desk"]
	s.Writers["lead"] = append(s.Writers["lead"], "aide")
	lead := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "lead", Done: "d", Agent: "lead", Top: true, Session: sessionOf(t, s, talk.ID)}))
	if got := makers(t, s, sessionOf(t, s, lead.ID)); len(got) != 1 || got[0].Session != sessionOf(t, s, talk.ID) {
		t.Errorf("a task the owner's conversation made: %+v", got)
	}
	// A session not of these records (a standing agent's) made it: that
	// session, which the records do not know, and nothing above it.
	standing := must[Task](t)(s.CreateFor(ctx, "desk", "sess-standing", NewTask{ID: "message/m9", Title: "m", Brief: "m", Agent: "lead", Message: "m9"}))
	if got := makers(t, s, sessionOf(t, s, standing.ID)); len(got) != 1 || got[0].Session != "sess-standing" || got[0].Known || got[0].Agent != "desk" {
		t.Errorf("a task a standing session made by a message: %+v", got)
	}
	if got := makers(t, s, "no-such-session"); len(got) != 0 {
		t.Errorf("a session of no task: %+v", got)
	}
}

// TestR10_ASessionIsItsOwnFirstMakerOfWhatItLeft (ADR
// new-trial-orphans-to-maker): what a session left in the sandbox is
// told first to that session, described as a maker is (its agent, its
// task's name, known), gone once its conversation is forgotten; one the
// lifecycle does not know is bare, for messaging to say.
func TestR10_ASessionIsItsOwnFirstMakerOfWhatItLeft(t *testing.T) {
	s, _, _ := leadService(t)
	ctx := context.Background()
	desk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "desk work", Done: "d", Agent: "desk"}))
	id := sessionOf(t, s, desk.ID)
	k := must[message.Maker](t)(s.Self(ctx, id))
	if k.Session != id || !k.Known || k.Agent != "desk" || k.Name != desk.ID || k.Gone != "" {
		t.Fatalf("the session as its own maker: %+v", k)
	}
	must[error](t)(nil, s.Store.(*Memory).Update(ctx, func(tx Tx) error {
		ss, _, _ := tx.Session(id)
		ss.Tier = TierForgotten
		return tx.PutSession(ss)
	}))
	if k := must[message.Maker](t)(s.Self(ctx, id)); k.Gone == "" {
		t.Errorf("a forgotten session is not gone: %+v", k)
	}
	if k := must[message.Maker](t)(s.Self(ctx, "nobody")); k.Session != "nobody" || k.Known || k.Gone != "" {
		t.Errorf("a session the lifecycle does not know: %+v", k)
	}
}
