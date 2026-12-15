package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/modeltier"
)

type Tier = modeltier.Tier

// M8, R6 (ADR 0148, decision 12, slice C8): the dispatcher moves a task by
// its tier's else as the owner's word, to the strongest model's tier too,
// recorded as the rule's; not a decision child. Its moves count toward the
// hand-overs' cap as a session's do, and at the cap it is refused and the
// session lives (review M1).
func TestM8AMoveByRuleIsTheOwnersWordAndCounted(t *testing.T) {
	s, m, _, _, _ := acrossService(t)
	s.Tiers["work"] = Tier{Model: "opus", Effort: "high", Else: "work-codex"}
	s.Tiers["work-codex"] = Tier{Model: "gpt-6.3-astra", Effort: "medium", Harness: "codex", Else: "work"}
	s.Tiers["hard"] = Tier{Model: "fable", Effort: "high", Else: "work-codex"}
	running := func(t *testing.T, s *Service, tk Task, volume string) Session {
		t.Helper()
		id := tk.Sessions[len(tk.Sessions)-1]
		return must[Session](t)(s.SessionEvent(context.Background(), id, "pod", nil, func(x *Session) error {
			x.Tier, x.Activity, x.Volume, x.Pod = TierPod, Idle, volume, "pod-1"
			x.TurnFailed, x.TurnError = time.Now(), "API Error: 529 overloaded"
			return nil
		}))
	}
	s.MaxHandovers = 2
	s.Strongest = "fable"
	ctx := context.Background()
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Tier: "work", Budget: 100_000}))
	running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "moved by rule", NewTask{Tier: "work"}))
	if _, err := s.MoveByRule(ctx, k.ID, "work", "work-codex", "x"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no longer stands failed") {
		t.Fatalf("a session whose turn did not fail moved by rule: %v", err)
	}
	running(t, s, k, "vol-k")
	if _, err := s.MoveByRule(ctx, k.ID, "work", "hard", "x"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "whose else is hard") {
		t.Fatalf("moved by rule to a tier that is not its else: %v", err)
	}
	k = must[Task](t)(s.MoveByRule(ctx, k.ID, "work", "work-codex", "tier work's provider refuses"))
	h := k.Handovers[len(k.Handovers)-1]
	if k.State != Open || len(k.Sessions) != 2 || h.By != ByRule || h.Tier != "work-codex" || h.Harness != "codex" || k.HarnessName != "codex" {
		t.Fatalf("moved by rule: %+v", k)
	}
	if !strings.Contains(h.Text, "at the word of dispatcher: tier work's provider refuses") {
		t.Fatalf("the made hand-over: %s", h.Text)
	}
	var ev string
	for _, e := range m.Events() {
		if e.Type == TaskHandover {
			ev = string(e.Data)
		}
	}
	if !strings.Contains(ev, `"rule":true`) || !strings.Contains(ev, `"by":"dispatcher"`) {
		t.Fatalf("the move's event: %s", ev)
	}
	running(t, s, k, "vol-k")
	k = must[Task](t)(s.MoveByRule(ctx, k.ID, "work-codex", "work", "back"))
	running(t, s, k, "vol-k")
	if _, err := s.MoveByRule(ctx, k.ID, "work", "work-codex", "once more"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "the rule does not move it") {
		t.Fatalf("the rule's third move past a cap of two is not refused: %v", err)
	}
	k, _, _ = s.Store.Task(ctx, k.ID)
	if last, _, _ := s.Store.Session(ctx, k.Sessions[len(k.Sessions)-1]); k.State != Open || len(k.Sessions) != 3 || !last.Ended.IsZero() {
		t.Fatalf("refused at the cap, the task or its session changed: %+v %+v", k, last)
	}
	d := must[Task](t)(child(t, s, root, "DECIDE: x", NewTask{Decide: true, Brief: "data"}))
	running(t, s, d, "vol-d")
	if _, err := s.MoveByRule(ctx, d.ID, d.TierAsked, s.Tiers.Else(d.TierAsked), "the strongest's provider refuses"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a decision child moved by rule: %v", err)
	}
}

// M8, R6 (slice C8): a task whose first session is not made starts on its
// tier's else: its model, effort, tier and harness the else's, recorded
// (lifecycle.task.fallback) and said; a task with a session, a routine's,
// an owner's conversation and a tier its agent's pods do not run are not.
func TestM8AStartOnElseRetiersATaskBeforeItsFirstSession(t *testing.T) {
	s, m, _, _, st := acrossService(t)
	s.Tiers["work"] = Tier{Model: "opus", Effort: "high", Else: "work-codex"}
	ctx := context.Background()
	s.Starter = nil // nothing begins: the runner calls StartOnElse before it makes the first session
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "new", Done: "d", Agent: "platform", Tier: "work"}))
	if len(tk.Sessions) != 0 {
		t.Fatalf("the task began: %+v", tk)
	}
	if _, err := s.StartOnElse(ctx, tk.ID, "", "work", "work-codex", "x"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no longer work") {
		t.Fatalf("a task whose tier changed since it was read: %v", err)
	}
	tk = must[Task](t)(s.StartOnElse(ctx, tk.ID, "work", "work", "work-codex", "tier work's provider refuses"))
	if tk.TierAsked != "work-codex" || tk.Model != "gpt-6.3-astra" || tk.Effort != "medium" || tk.HarnessName != "codex" {
		t.Fatalf("the task on its else: %+v", tk)
	}
	if n := len(tk.Interventions); n == 0 || tk.Interventions[n-1].Who != ByRule || !strings.Contains(tk.Interventions[n-1].What, "started on tier work-codex (harness codex), its tier work's else: tier work's provider refuses") {
		t.Fatalf("its record says nothing of it: %+v", tk.Interventions)
	}
	var ev string
	for _, e := range m.Events() {
		if e.Type == TaskFallback {
			ev = string(e.Data)
		}
	}
	for _, w := range []string{`"from":"work"`, `"tier":"work-codex"`, `"harness_name":"codex"`, `"rule":true`} {
		if !strings.Contains(ev, w) {
			t.Fatalf("the event has no %s: %s", w, ev)
		}
	}
	st.refuse["platform/work-codex"] = errors.New("its pods run Codex in no mode")
	s.Starter = st
	other := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "other", Done: "d", Agent: "platform", Tier: "work"}))
	if _, err := s.StartOnElse(ctx, other.ID, "work", "work", "work-codex", "x"); err == nil || !strings.Contains(err.Error(), "do not start on tier work-codex") {
		t.Fatalf("a tier the agent's pods do not run: %v", err)
	}
	delete(st.refuse, "platform/work-codex")
	if _, err := s.StartOnElse(ctx, other.ID, "work", "work", "work-codex", "x"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "has a session already") {
		t.Fatalf("a task with a session: %v", err)
	}
}
