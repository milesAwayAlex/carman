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

// R7 (ADR new-limits-landing): a session's first turn is told the limits
// and what happens at them (a warning, a wrap-up turn, asking for more,
// a decision child); a decision child is told to decide or escalate to
// the owner.
func TestR7_TheFirstTurnIsToldTheLimitsAndADecisionChildToDecide(t *testing.T) {
	s, _, h := newSupervisor(t, runner.Start)
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	for _, w := range []string{"dispatcher task ask t1 --budget N", "one wrap-up turn", "--decide --brief-file FILE", "dispatcher task extend CHILD", "it waits (it does not fail)"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("the first turn is not told %q", w)
		}
	}
	if strings.Contains(turns[0].Prompt, "You run on the strongest model") {
		t.Error("a task that is no decision is told it is one")
	}

	s, d, h := newSupervisor(t, runner.Start)
	d.reply.Task.Decision, d.reply.Task.Parent, d.reply.Task.Title = true, "t0", "DECIDE: A or B"
	wait(t, run(t, s), 5*time.Second)
	turns = h.all()
	for _, w := range []string{"You run on the strongest model", "session of task t0 could not make", "dispatcher task finish t1 done 'THE DECISION'", "dispatcher task state t1 escalated", "He is told"} {
		if len(turns) != 1 || !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("a decision child's first turn is not told %q", w)
		}
	}
}

// R7: a wake that waited for room or a place is told how long at the first
// turn it runs, and the turn's report says so; with nothing else for it,
// it runs no turn for the note alone.
func TestR7_AWakeThatWaitedIsTold(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.reply.Waited = "This wake of the session waited 12m0s for room: nothing failed, it only waited."
	wait(t, run(t, s), 5*time.Second)
	if turns := h.all(); len(turns) != 0 {
		t.Fatalf("a turn for the note alone: %+v", turns)
	}
	s, d, h = newSupervisor(t, runner.Woken)
	p = filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.reply.Waited = "This wake of the session waited 12m0s for room: nothing failed, it only waited."
	d.send(message.Message{ID: "m1", From: "owner", Body: "how is it going?"})
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || !strings.Contains(turns[0].Prompt, "waited 12m0s for room") || !strings.Contains(turns[0].Prompt, "how is it going?") {
		t.Fatalf("turns = %+v", turns)
	}
	var told bool
	for _, r := range d.reports {
		told = told || (r.Kind == runner.KindTurn && r.Waited)
	}
	if !told {
		t.Errorf("no turn's report says it was told: %+v", d.reports)
	}
}
