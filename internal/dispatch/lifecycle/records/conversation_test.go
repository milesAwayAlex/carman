package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/message"
)

// opener starts a conversation's first session as the runner does: the
// task's latest session if it has not ended, else a new one; and counts
// the wakes it was asked for.
type opener struct {
	starter
	opened []string
}

func (o *opener) Open(ctx context.Context, task, by string) (Session, error) {
	o.opened = append(o.opened, task+" by "+by)
	if t, ok, err := o.s.Store.Task(ctx, task); err == nil && ok && len(t.Sessions) > 0 {
		if ss, ok, err := o.s.Store.Session(ctx, t.Sessions[len(t.Sessions)-1]); err == nil && ok && ss.Ended.IsZero() {
			return ss, nil
		}
	}
	return o.s.StartSession(ctx, task, Profile{Model: "opus", Image: "agent@sha256:1", Cwd: "/session/work"})
}

// attendedService is a lifecycle with one attended agent, aide, whose
// node directory is /srv/code, beside platform, which has a grant.
func attendedService(t *testing.T) (*Service, *opener) {
	t.Helper()
	s, _, _, _ := newService(t)
	o := &opener{starter: starter{s: s}}
	s.Starter = o
	s.Attended = map[string][]string{"aide": {"/srv/code"}}
	s.Creators = map[string]budget.Grant{"platform": {Items: 5}}
	return s, o
}

// TestR1TheOwnerOpensAConversationWithAnAttendedAgent (ADR 0118): only
// the owner or his machine opens one, with an attended agent, under a
// name; its task says how it is done, has no budget, keeps its name and
// directory, and its session is woken for him with no start of a brief.
func TestR1TheOwnerOpensAConversationWithAnAttendedAgent(t *testing.T) {
	s, o := attendedService(t)
	ctx := context.Background()
	if _, _, err := s.Open(ctx, agent("platform"), NewConversation{Agent: "aide", Name: "plan"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent opening one: %v", err)
	}
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "platform", Name: "plan"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "not attended") {
		t.Errorf("with an agent that is not attended: %v", err)
	}
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "a plan"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a name with a space: %v", err)
	}
	tk, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan", Dir: "/srv/code/app", Model: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if tk.Name != "plan" || tk.Title != "plan" || tk.Dir != "/srv/code/app" || tk.Done != ConversationDone || tk.Budget != 0 || tk.Parent != "" || tk.Model != "sonnet" || !tk.Conversation() {
		t.Errorf("its task: %+v", tk)
	}
	if ss.ID == "" || ss.Task != tk.ID || len(o.opened) != 1 || o.opened[0] != tk.ID+" by owner" || o.begun != 0 {
		t.Errorf("its session %+v, opened %v, begun %d", ss, o.opened, o.begun)
	}
	if tk.SessionName() != "plan" {
		t.Errorf("its sessions' name: %q", tk.SessionName())
	}
	// A task of no conversation is called by its id.
	if other := top(t, s, owner, "x"); other.Conversation() || other.SessionName() != other.ID {
		t.Errorf("another task: %q", other.SessionName())
	}
}

// TestR1AConversationsNameIsTakenWhileItIsOpen (ADR 0118): opened again
// before its session has started, by the owner or his machine, the
// opening is replaced: the old task cancelled, and a new one made with
// what is asked now (review S5, S6); once started, the name is refused;
// once closed, it is free. A name shaped as a task's id is refused.
func TestR1AConversationsNameIsTakenWhileItIsOpen(t *testing.T) {
	s, o := attendedService(t)
	ctx := context.Background()
	first, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan", Dir: "/srv/code/a"})
	if err != nil {
		t.Fatal(err)
	}
	again, ss2, err := s.Open(ctx, place, NewConversation{Agent: "aide", Name: "plan", Dir: "/srv/code/b", Model: "sonnet"})
	if err != nil || again.ID == first.ID || ss2.ID == ss.ID || again.Dir != "/srv/code/b" || again.Model != "sonnet" || len(o.opened) != 2 {
		t.Fatalf("opened again before it started: %v, %+v (first %s), opened %v", err, again, first.ID, o.opened)
	}
	if old, _, _ := s.Store.Task(ctx, first.ID); old.State != Cancelled {
		t.Errorf("the opening replaced is %s", old.State)
	}
	if old, _, _ := s.Store.Session(ctx, ss.ID); old.Ended.IsZero() {
		t.Errorf("the replaced opening's session has not ended")
	}
	if _, err := s.SessionEvent(ctx, ss2.ID, "report", nil, func(x *Session) error { x.Profile.Harness = "2.1"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "carman go plan") {
		t.Errorf("once started: %v", err)
	}
	if _, err := s.Finish(ctx, owner, "", again.ID, Done, Result{First: "closed by the owner"}); err != nil {
		t.Fatal(err)
	}
	next, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"})
	if err != nil || next.ID == again.ID {
		t.Errorf("once closed: %v, %s", err, next.ID)
	}
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "t1205-0800-c6dd4999"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "task id") {
		t.Errorf("a name shaped as a task id: %v", err)
	}
}

// TestR1TheOwnersCloseLeavesChildrenToTheGrace (ADR 0118, review S4): he
// closes his conversation with a child not settled; the child is left to
// the reconciler, as any finished task's.
func TestR1TheOwnersCloseLeavesChildrenToTheGrace(t *testing.T) {
	s, _ := attendedService(t)
	ctx := context.Background()
	tk, ss := openAt(t, s, "plan")
	kid := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "dig", Done: "d", Session: ss.ID}))
	if kid.Parent != tk.ID {
		t.Fatalf("the child: %+v", kid)
	}
	if got, err := s.Finish(ctx, owner, "", tk.ID, Done, Result{First: "closed by the owner"}); err != nil || got.State != Done {
		t.Errorf("closed with a child not settled: %v, %s", err, got.State)
	}
}

// openAt opens a conversation whose session is in its pod.
func openAt(t *testing.T, s *Service, name string) (Task, Session) {
	t.Helper()
	ctx := context.Background()
	tk, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	ss = must[Session](t)(s.SessionEvent(ctx, ss.ID, "pod", nil, func(x *Session) error { x.Pod = "agent-aide-0"; return nil }))
	return tk, ss
}

// TestR6AConversationsDirectoryIsOnItsVolumeOrANodeDirectory (ADR
// 0118): none is the session's volume; one not absolute is under it and
// may not leave it; an absolute one is within a node directory of the
// agent's.
func TestR6AConversationsDirectoryIsOnItsVolumeOrANodeDirectory(t *testing.T) {
	for _, c := range []struct {
		dir, want, refused string
	}{
		{"", "", ""},
		{".", "", ""},
		{"app", "/session/work/app", ""},
		{"app/../lib/", "/session/work/lib", ""},
		{"../etc", "", "leaves it"},
		{"/srv/code", "/srv/code", ""},
		{"/srv/code/app/", "/srv/code/app", ""},
		{"/srv/codex", "", "none of the agent's node directories"},
		{"/srv/code/../etc", "", "none of the agent's node directories"},
	} {
		got, err := conversationDir(c.dir, []string{"/srv/code"})
		switch {
		case c.refused != "" && (!errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.refused)):
			t.Errorf("%q: refused with %v, want %q", c.dir, err, c.refused)
		case c.refused == "" && (err != nil || got != c.want):
			t.Errorf("%q: %q, %v; want %q", c.dir, got, err, c.want)
		}
	}
	if _, err := conversationDir("/srv/code", nil); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no node directories") {
		t.Errorf("with no node directories: %v", err)
	}
}

// TestR1OnlyTheOwnerClosesHisConversation (ADR 0118): its own session,
// or any other agent's, does not finish it; the owner and his machine do.
func TestR1OnlyTheOwnerClosesHisConversation(t *testing.T) {
	s, _ := attendedService(t)
	ctx := context.Background()
	tk, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionEvent(ctx, ss.ID, "pod", nil, func(x *Session) error { x.Pod = "agent-aide-0"; return nil }); err != nil {
		t.Fatal(err)
	}
	aide := agent("aide")
	if _, err := s.Finish(ctx, aide, ss.ID, tk.ID, Done, Result{First: "wrapped it up"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "only he closes") {
		t.Errorf("its own session finishing it: %v", err)
	}
	if _, err := s.Finish(ctx, place, "", tk.ID, Done, Result{First: "closed by the owner"}); err != nil {
		t.Errorf("his machine closing it: %v", err)
	}
}

// TestR7AnAttendedAgentsTopLevelTasksAreTheOwnersOnly (ADR 0118): no
// grant makes a top-level task of an attended agent; the owner's
// conversations have no budget even when his machine opens one; and
// they are not held for room among the agent's live sessions.
func TestR7AnAttendedAgentsTopLevelTasksAreTheOwnersOnly(t *testing.T) {
	s, _ := attendedService(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, agent("platform"), NewTask{Title: "x", Done: "d", Agent: "aide"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "attended") {
		t.Errorf("a grant's top-level task for an attended agent: %v", err)
	}
	// A queue item an agent added is a grant's task too (review S7); the
	// owner's own is not refused.
	item := NewTask{ID: "message/q1", Title: "an item", Agent: "aide", Message: "q1", AddedBy: "agent/platform", AddedSession: "sess-q"}
	if _, err := s.CreateAs(ctx, "owner", "", item); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "queue item") {
		t.Errorf("a queue item an agent added for an attended agent: %v", err)
	}
	if _, err := s.CreateAs(ctx, "owner", "", NewTask{ID: "message/q2", Title: "his item", Agent: "aide", Message: "q2"}); err != nil {
		t.Errorf("the owner's own item: %v", err)
	}
	s.MaxLive = 2 // the owner's item holds one place
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "one"}); err != nil {
		t.Fatal(err)
	}
	tk, ss, err := s.Open(ctx, place, NewConversation{Agent: "aide", Name: "two"})
	if err != nil {
		t.Fatalf("a second beside the first, past maxLive: %v", err)
	}
	if tk.Budget != 0 || ss.ID == "" {
		t.Errorf("his machine's conversation: budget %d, session %q", tk.Budget, ss.ID)
	}
	// Conversations are not counted in maxLive: a child of one starts
	// (review S1).
	ss = must[Session](t)(s.SessionEvent(ctx, ss.ID, "pod", nil, func(x *Session) error { x.Pod = "agent-aide-0"; return nil }))
	kid := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "dig", Done: "d", Session: ss.ID}))
	if kid.State != Open || len(kid.Sessions) != 1 {
		t.Errorf("a child beside two conversations and an item, under maxLive 2: %s (%s), %d sessions", kid.State, kid.Waits, len(kid.Sessions))
	}
}

// TestR7AnAttendedAgentsGrantMakesWorkForOthers (ADR new-attended-director):
// an attended agent may hold the grant itself, and its sessions make
// top-level tasks with it for an agent whose writtenBy names it, on the
// owner's behalf; never for itself or another attended agent, whose
// top-level tasks stay the owner's conversations.
func TestR7AnAttendedAgentsGrantMakesWorkForOthers(t *testing.T) {
	s, _ := attendedService(t)
	ctx := context.Background()
	s.Attended["atelier"] = nil
	s.Creators["aide"] = budget.Grant{Items: 2}
	s.Writers = map[string][]string{"lead": {"aide"}, "atelier": {"aide"}, "aide": {"aide"}}
	tk, err := s.Create(ctx, agent("aide"), NewTask{Title: "build it", Done: "merged", Agent: "lead"})
	if err != nil || tk.Parent != "" || tk.OnBehalf != message.Owner || tk.Budget == 0 {
		t.Fatalf("its grant's task for the lead: %+v, %v", tk, err)
	}
	for _, other := range []string{"aide", "atelier"} {
		if _, err := s.Create(ctx, agent("aide"), NewTask{Title: "x", Done: "d", Agent: other}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "attended") {
			t.Errorf("its grant's task for %s, attended: %v", other, err)
		}
	}
}

// TestR7AConversationCountsTheChildrenItHasNow (ADR new-attended-director):
// an owner's conversation never finishes, so its children are counted
// against maxChildren while they have not ended: at the limit a child is
// refused, saying so; once one ends the next is made, with no word from
// the owner. Any other task still counts every child it ever had, so
// that cancelling frees no room.
func TestR7AConversationCountsTheChildrenItHasNow(t *testing.T) {
	s, _ := attendedService(t)
	ctx := context.Background()
	s.MaxChildren = 2
	_, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	ss = must[Session](t)(s.SessionEvent(ctx, ss.ID, "pod", nil, func(x *Session) error { x.Pod = "agent-aide-0"; return nil }))
	child := func(title string) (Task, error) {
		return s.Create(ctx, agent("aide"), NewTask{Title: title, Done: "d", Session: ss.ID})
	}
	one := must[Task](t)(child("one"))
	must[Task](t)(child("two"))
	if _, err := child("three"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not yet ended") {
		t.Fatalf("a third child with two running, the limit 2: %v", err)
	}
	if _, err := s.Cancel(ctx, owner, "", one.ID, "not needed"); err != nil {
		t.Fatal(err)
	}
	three, err := child("three")
	if err != nil {
		t.Fatalf("a child once one ended: %v", err)
	}
	// A child handed to the owner and still running is counted: handing
	// frees no place (review round 2, R2-S1).
	if _, err := s.Settle(ctx, agent("aide"), ss.ID, three.ID, "hand", "for the owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := child("four"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not yet ended") {
		t.Errorf("a child with one running and one handed but running, the limit 2: %v", err)
	}
	var line string
	if err := s.Store.Update(ctx, func(tx Tx) error {
		p, _, err := tx.Task(one.Parent)
		if err == nil {
			line, err = s.standing(tx, p, tx.Now())
		}
		return err
	}); err != nil || !strings.Contains(line, "2 of 2 children not yet finished") {
		t.Errorf("the conversation's standing line: %q, %v", line, err)
	}

	// An ordinary task of the same agent keeps the count of every child.
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "plain", Done: "d", Agent: "aide"}))
	ts := must[Session](t)(s.SessionEvent(ctx, tk.Sessions[len(tk.Sessions)-1], "pod", nil, func(x *Session) error { x.Pod = "agent-aide-1"; return nil }))
	a := must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "a", Done: "d", Session: ts.ID}))
	must[Task](t)(s.Create(ctx, agent("aide"), NewTask{Title: "b", Done: "d", Session: ts.ID}))
	if _, err := s.Cancel(ctx, owner, "", a.ID, "not needed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, agent("aide"), NewTask{Title: "c", Done: "d", Session: ts.ID}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "every child it had counts") {
		t.Errorf("a task that is not a conversation, after cancelling one of two: %v", err)
	}
}
