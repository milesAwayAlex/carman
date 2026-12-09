package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
)

// R2 (ADR 0118): an owner's conversation's turn without him runs in its
// directory, under its name, and is told how a conversation lives, not
// charged to end its task.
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
	for _, want := range []string{"owner's conversation plan", "only he closes it", "dispatcher task create", "Change the thing."} {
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
