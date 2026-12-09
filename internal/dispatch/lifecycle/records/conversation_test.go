package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"carman/internal/dispatch/budget"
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
// before its session has started, the same task is opened for whoever
// made it; once started, or by anyone else, refused; once closed, the
// name is free.
func TestR1AConversationsNameIsTakenWhileItIsOpen(t *testing.T) {
	s, o := attendedService(t)
	ctx := context.Background()
	first, ss, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	again, ss2, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"})
	if err != nil || again.ID != first.ID || ss2.ID != ss.ID || len(o.opened) != 2 {
		t.Fatalf("opened again before it started: %v, %s (first %s), opened %v", err, again.ID, first.ID, o.opened)
	}
	if _, _, err := s.Open(ctx, place, NewConversation{Agent: "aide", Name: "plan"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "open already") {
		t.Errorf("by another opener: %v", err)
	}
	if _, err := s.SessionEvent(ctx, ss.ID, "report", nil, func(x *Session) error { x.Profile.Harness = "2.1"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "carman go plan") {
		t.Errorf("once started: %v", err)
	}
	if _, err := s.Finish(ctx, owner, "", first.ID, Done, Result{First: "closed by the owner"}); err != nil {
		t.Fatal(err)
	}
	next, _, err := s.Open(ctx, owner, NewConversation{Agent: "aide", Name: "plan"})
	if err != nil || next.ID == first.ID {
		t.Errorf("once closed: %v, %s", err, next.ID)
	}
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
	s.MaxLive = 1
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
}
