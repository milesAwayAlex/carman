package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// R2 (ADR 0118): an owner's conversation's turn without him runs in its
// directory, under its name, and is told how a conversation lives, not
// charged to end its task, and that he is not there.
func TestR2_AConversationsTurnWithoutHimIsToldHowItLives(t *testing.T) {
	t.Setenv("DISPATCHER_SESSION_NAME", "")
	s, d, h := newSupervisor(t, runner.Start)
	d.reply.Task.Name, d.reply.Task.Agent = "plan", "aide"
	d.reply.Profile.Cwd = runner.Mount + "/work/app"
	d.reply.Answer = []string{"m0"}
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	tn := turns[0]
	if tn.Name != "plan" || tn.Cwd != filepath.Join(s.Dir, "work", "app") {
		t.Errorf("name %q, cwd %q", tn.Name, tn.Cwd)
	}
	if _, err := os.Stat(tn.Cwd); err != nil {
		t.Errorf("its directory was not made: %v", err)
	}
	if os.Getenv("DISPATCHER_SESSION_NAME") != "plan" {
		t.Errorf("its name in messages: %q", os.Getenv("DISPATCHER_SESSION_NAME"))
	}
	for _, want := range []string{"owner's conversation plan", "only he closes it", "dispatcher task create", "Change the thing.", "The owner is not at this session now", "only where he asked for that very act in this conversation"} {
		if !strings.Contains(tn.Prompt, want) {
			t.Errorf("the turn is not told %q:\n%s", want, tn.Prompt)
		}
	}
	if strings.Contains(tn.Prompt, "must end your task") {
		t.Errorf("a conversation is charged to end its task:\n%s", tn.Prompt)
	}
}

// R6 (ADR 0118): where a session's harness runs: its volume's work
// directory, a directory under it, or the one its profile names.
func TestR6_ASessionsDirectory(t *testing.T) {
	s := &Supervisor{Config: Config{Dir: "/vol"}}
	for cwd, want := range map[string]string{
		"":                             "/vol/work",
		runner.Mount + "/work":         "/vol/work",
		runner.Mount + "/work/app/lib": "/vol/work/app/lib",
		"/srv/code/app":                "/srv/code/app",
	} {
		s.reply.Profile.Cwd = cwd
		if got := s.cwd(); got != want {
			t.Errorf("%q: %q, want %q", cwd, got, want)
		}
	}
}

// R2 (ADR 0118): every headless turn of the owner's conversation is told he
// is not there, not only its first; a child of one, at its first turn,
// that it speaks for him only where its brief carries his asking; any
// other task is told neither.
func TestR2_ATurnWithoutTheOwnerIsToldSo(t *testing.T) {
	s := &Supervisor{}
	s.reply.Task = runner.Task{ID: "t1", Name: "plan", Agent: "aide", Title: "plan"}
	if p := s.prompt(false, message.Taken{Text: "a message"}); !strings.Contains(p, "The owner is not at this session now") || !strings.HasSuffix(p, "a message") {
		t.Errorf("a later turn of a conversation:\n%s", p)
	}
	s = &Supervisor{}
	s.reply.Task = runner.Task{ID: "t2", Agent: "aide", Title: "look it up", Parent: "t1", Brief: "Find the numbers."}
	s.reply.Conversation = "plan"
	p := s.prompt(true, message.Taken{})
	if !strings.Contains(p, "part of the owner's conversation plan") || !strings.Contains(p, "only where the brief above carries his asking") || strings.Contains(p, "not at this session now") {
		t.Errorf("a child's first turn:\n%s", p)
	}
	if p := s.prompt(false, message.Taken{Text: "its child ended"}); strings.Contains(p, "owner's conversation") {
		t.Errorf("a child's later turn is told again:\n%s", p)
	}
	s = &Supervisor{}
	s.reply.Task = runner.Task{ID: "t3", Agent: "aide", Title: "other"}
	if p := s.prompt(true, message.Taken{}); strings.Contains(p, "owner's conversation") || strings.Contains(p, "not at this session") {
		t.Errorf("another task:\n%s", p)
	}
}

// R7 (ADR 0118, review S1): asked to end for the owner's attach to a full
// pool, an idle pod ends at once, as at its grace's end, saying why; the
// supervisor decides, where its idleness is known.
func TestR7_AnIdlePodAskedToEndForHisAttachEnds(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	s.Grace = 5 * time.Second
	d.yield = "suspended for the owner's attach to session x"
	d.send(message.Message{ID: "m1", From: "owner", Body: "first"})
	start := time.Now()
	wait(t, run(t, s), 4*time.Second)
	if len(h.all()) != 1 {
		t.Errorf("turns: %d; the message is taken first", len(h.all()))
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("it waited out its grace")
	}
	d.mu.Lock()
	last := d.reports[len(d.reports)-1]
	d.mu.Unlock()
	if last.Kind != runner.KindHot || last.Reason != d.yield {
		t.Errorf("its last report: %+v", last)
	}
}
