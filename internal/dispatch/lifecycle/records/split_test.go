package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/budget"
	"carman/internal/modeltier"
)

func splitService(s *Service) map[string]string {
	s.Strongest = "strong"
	s.Strong = func(m string) bool { return m == "strong" }
	s.Tiers = modeltier.Set{
		"work":  {Model: "plain", Split: &modeltier.Split{Tier: "other", Share: .4}},
		"hard":  {Model: "strong", Split: &modeltier.Split{Tier: "other", Share: .5}},
		"other": {Model: "gpt-example", Harness: "codex", Effort: "medium", Else: "work"},
	}
	env := map[string]string{"AGENT_TIER": "work", "AGENT_EFFECTIVE_MODE": "bypassPermissions"}
	s.Router = &modeltier.Router{Tiers: s.Tiers,
		Entry: func(context.Context, string) (map[string]string, error) { return env, nil },
		Held:  func(context.Context, string) (bool, string) { return false, "" },
		Counts: func(_ context.Context, asked, _ string, _ int) (map[string]int, error) {
			return map[string]int{asked: 1}, nil
		},
	}
	return env
}

func TestR7SplitTaskAndInheritance(t *testing.T) {
	s, _, _, _ := newService(t)
	env := splitService(s)
	s.MaxLive = 100
	mk := func(in NewTask) Task {
		in.Title, in.Done, in.Agent = "task", "done", "worker"
		return must[Task](t)(s.Create(t.Context(), owner, in))
	}
	for _, effort := range []string{"ultra", "persistent"} {
		if _, err := s.Create(t.Context(), owner, NewTask{Agent: "worker", Title: "task", Done: "d", Tier: "other", Effort: effort}); !errors.Is(err, ErrInvalid) {
			t.Fatal(effort, err)
		}
	}
	a := mk(NewTask{})
	if a.TierAsked != "work" || a.TierAnswered != "other" || a.Model != "gpt-example" || a.HarnessName != "codex" || a.Effort != "medium" || a.Split.Own != 1 {
		t.Fatal(a)
	}
	if k := must[Task](t)(child(t, s, a, "inherits", NewTask{})); k.TierAsked != "other" || k.Split != nil || k.Model != a.Model || k.HarnessName != "codex" {
		t.Fatal(k)
	}
	if k := mk(NewTask{Tier: "work", FixedTier: true}); k.Split != nil || k.Model != "plain" {
		t.Fatal(k)
	}
	if k := mk(NewTask{Tier: "work", Effort: "low"}); k.Effort != "low" || k.Follow.Override != "low" || k.Split == nil {
		t.Fatal(k)
	}
	if k := mk(NewTask{Model: "strong"}); k.TierAsked != "hard" || k.TierAnswered != "other" || !k.Split.Hard {
		t.Fatal(k)
	}
	d := must[Task](t)(child(t, s, a, "decide", NewTask{Decide: true, Brief: "data"}))
	if !d.Decision || d.TierAsked != "hard" || d.TierAnswered != "other" || !d.Split.Hard || s.hardLimit(d) != 0 {
		t.Fatal(d)
	}
	if _, err := child(t, s, a, "past the grant", NewTask{Decide: true, Brief: "more"}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	env["AGENT_EFFECTIVE_MODE"] = "auto"
	if k := mk(NewTask{Tier: "work"}); k.Model != "plain" || k.TierAnswered != "work" || !strings.Contains(k.Split.Why, "auto") {
		t.Fatal(k)
	}
}

func TestM8SplitLeavesConversationsAndRoutinesAlone(t *testing.T) {
	s, _ := attendedService(t)
	splitService(s)
	a, _, err := s.Open(t.Context(), owner, NewConversation{Agent: "aide", Name: "plan", Tier: "work"})
	if err != nil || a.Split != nil || a.Model != "plain" {
		t.Fatal(a, err)
	}
	a = must[Task](t)(s.CreateAs(t.Context(), "dispatcher", "", NewTask{Title: "job", Agent: "worker", Routine: "tidy"}))
	if a.Split != nil || a.Model != "" {
		t.Fatal(a)
	}
}

func TestR7SplitReportKeepsOriginalSideAfterElse(t *testing.T) {
	s, mem, clock, _ := newService(t)
	s.Starter = nil
	splitService(s)
	ctx := t.Context()
	since := clock.now()
	for i, state := range []string{Done, Failed, Cancelled, Done} {
		a := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "task", Done: "d", Agent: "worker", Tier: "work"}))
		if i == 0 {
			a = must[Task](t)(s.StartOnElse(ctx, a.ID, "other", "other", "work", "refused"))
			if a.AssignedTier() != "work" || a.Split.Answered != "other" {
				t.Fatal(a)
			}
			must[Task](t)(s.SetStateAs(ctx, "dispatcher", a.ID, Escalated, "why"))
			must[Task](t)(s.SetStateAs(ctx, "dispatcher", a.ID, Open, ""))
		}
		clock.add(time.Duration(i+1) * time.Minute)
		if err := mem.Update(ctx, func(tx Tx) error {
			task, _, err := tx.Task(a.ID)
			if err != nil {
				return err
			}
			task.Usage = 100
			task.State, task.Finished = state, tx.Now()
			return tx.PutTask(task)
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows := must[[]SplitRow](t)(s.SplitReport(ctx, owner, since))
	if len(rows) != 2 || rows[1].Tasks != 0 || rows[1].Median != nil {
		t.Fatal(rows)
	}
	r := rows[0]
	if r.Tier != "work" || r.Side != "other" || r.Tasks != 4 || r.Done != 2 || r.Failed != 1 || r.Cancelled != 1 || r.Escalations != 1 || r.Tokens != 400 || *r.Median != 2.5 {
		t.Fatal(r)
	}
	if later := must[[]SplitRow](t)(s.SplitReport(ctx, owner, since.Add(time.Second))); later[0].Tasks != 3 {
		t.Fatal(later)
	}
}

func TestR7SplitQueuedHardTaskHasNoFreeHardChild(t *testing.T) {
	s, _, _, _ := newService(t)
	splitService(s)
	choice := &modeltier.Choice{Asked: "hard", Answered: "other", Hard: true, Split: *s.Tiers["hard"].Split}
	task := must[Task](t)(s.CreateAs(t.Context(), "owner", "", NewTask{Title: "hard item", Agent: "worker", Model: "gpt-example", Effort: "ultra", Tier: "other", Split: choice, Resolved: true}))
	if task.Effort != "ultra" || !task.hardRequest(s.strong) || s.hardLimit(task) != 0 || task.RanStrong {
		t.Fatal(task)
	}
	if _, err := child(t, s, task, "hard child", NewTask{Tier: "hard"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("free hard child: %v", err)
	}
}

// An entry default is not a request for the strongest model. Neither
// side costs the maker a grant or uses a parent's decision child.
func TestR7SplitDefaultHardEntry(t *testing.T) {
	for _, own := range []int{0, 1} {
		s, _, _, _ := newService(t)
		env := splitService(s)
		env["AGENT_TIER"] = "hard"
		s.MaxLive = 100
		s.Router.Counts = func(_ context.Context, asked, _ string, _ int) (map[string]int, error) {
			return map[string]int{asked: own}, nil
		}
		s.Creators = map[string]budget.Grant{"platform": {Items: 10}}
		s.Writers = map[string][]string{"thinker": {"platform"}}
		top := must[Task](t)(s.Create(t.Context(), agent("platform"), NewTask{Title: "default", Done: "d", Agent: "thinker", Top: true}))
		if top.Split == nil || top.Split.Hard || s.hardLimit(top) != 1 {
			t.Fatal(top)
		}
		k := must[Task](t)(child(t, s, top, "inherits", NewTask{}))
		if k.Model != top.Model || k.HardGrant || s.hardLimit(k) != 1 {
			t.Fatal(k)
		}
		parent := must[Task](t)(s.Create(t.Context(), owner, NewTask{Title: "parent", Done: "d", Agent: "platform", Tier: "work"}))
		for range 2 {
			k := must[Task](t)(child(t, s, parent, "default", NewTask{Agent: "thinker"}))
			if k.HardGrant || k.Split.Hard || s.hardLimit(k) != 1 {
				t.Fatal(k)
			}
		}
		must[Task](t)(child(t, s, parent, "decision", NewTask{Decide: true, Brief: "data"}))
		if _, err := child(t, s, parent, "second", NewTask{Tier: "hard"}); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
	}
}

func TestR7SplitReportSeparatesForcedChoices(t *testing.T) {
	s, _, clock, _ := newService(t)
	env := splitService(s)
	since := clock.now()
	for _, mode := range []string{"auto", "bypassPermissions"} {
		env["AGENT_EFFECTIVE_MODE"] = mode
		must[Task](t)(s.Create(t.Context(), owner, NewTask{Title: "task", Done: "d", Agent: "worker"}))
	}
	rows := must[[]SplitRow](t)(s.SplitReport(t.Context(), owner, since))
	if len(rows) != 4 || rows[0].Selection != "drawn" || rows[0].Tasks != 1 || rows[1].Tasks != 0 || rows[2].Tasks != 0 || rows[3].Selection != "forced" || rows[3].Tasks != 1 {
		t.Fatal(rows)
	}
}

// A hard request still counts against its creator after hand-over to
// work, but the task now has a work task's allowance and children.
func TestProbeAHardTaskHandedDownCountsAsOnMain(t *testing.T) {
	for _, side := range []string{"no split", "hard", "other"} {
		t.Run(side, func(t *testing.T) {
			for _, request := range []NewTask{{Tier: "hard"}, {Decide: true, Brief: "data"}} {
				ctx := t.Context()
				s, _, _, _ := newService(t)
				splitService(s)
				switch side {
				case "no split":
					s.Router = nil
				case "hard":
					s.Router.Counts = func(_ context.Context, asked, _ string, _ int) (map[string]int, error) {
						return map[string]int{asked: 0}, nil
					}
				}
				p := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "hard", Done: "d", Agent: "worker", Tier: "hard"}))
				if side == "no split" && p.Split != nil || side != "no split" && (p.Split == nil || p.Split.Answered != side) {
					t.Fatal(p.Split)
				}
				p = must[Task](t)(s.Handover(ctx, agent("worker"), p.Sessions[len(p.Sessions)-1], p.ID, "Done: a. Left: b.", "work"))
				if !p.RanStrong || s.hardLimit(p) != 1 {
					t.Errorf("ran strong %v, hard limit %d", p.RanStrong, s.hardLimit(p))
				}
				k := must[Task](t)(child(t, s, p, "names no tier", NewTask{}))
				if k.TierAsked != "work" || k.Model != "plain" || k.HardGrant || k.hardRequest(s.strong) {
					t.Errorf("did not inherit work: %+v", k)
				}
				must[Task](t)(child(t, s, p, "its one hard child", request))
				if _, err := child(t, s, p, "past the grant", request); !errors.Is(err, ErrForbidden) {
					t.Fatalf("second hard child: %v", err)
				}
			}
		})
	}
}

func TestM8FixedTierUsesCodexDefaultEffort(t *testing.T) {
	s, _, _, _ := newService(t)
	splitService(s)
	s.Tiers = must[modeltier.Set](t)(modeltier.Parse(`{"work":{"claude":{"config":{"model":"plain"},"weight":1},"codex":{"config":{"model":"gpt-example","effort":"ultra"},"weight":1}}}`))
	s.Router.Tiers = s.Tiers
	for _, fixed := range []bool{false, true} {
		a := must[Task](t)(s.Create(t.Context(), owner, NewTask{Title: "fixed", Agent: "worker", Done: "ok", Tier: "work-codex", FixedTier: fixed}))
		if a.Effort != "ultra" || a.Split != nil || a.HarnessName != "codex" {
			t.Fatal(a)
		}
	}
}

func TestM8ProfileFollowsAfterHandover(t *testing.T) {
	tiers := modeltier.Set{"work": {Model: "next", Effort: "high"}, "other": {Model: "new", Harness: "codex", Effort: "medium"}}
	for _, asked := range []string{"", "none"} {
		p := Profile{Model: "pin", HarnessName: "claude", TierAsked: asked, TierAnswered: "work"}
		if note := p.Refresh(tiers); p.Model != "pin" || note != "" {
			t.Fatal(p, note)
		}
	}
	last := Profile{Model: "old", HarnessName: "claude", TierAsked: "work", Effort: "low", Follow: modeltier.Follow{Override: "low"}}
	same := nextProfile(Task{}, last, Handover{}, tiers.Answered)
	same.Refresh(tiers)
	if same.Model != "next" || same.Effort != "low" || same.AssignedTier() != "work" {
		t.Fatal(same)
	}
	moved := nextProfile(Task{}, same, Handover{Tier: "other", Model: "at-move", Harness: "codex"}, tiers.Answered)
	moved.Refresh(tiers)
	if moved.Model != "new" || moved.Effort != "medium" || moved.AssignedTier() != "other" || moved.HarnessName != "codex" {
		t.Fatal(moved)
	}
}

func TestR7StrongestRenameKeepsGrants(t *testing.T) {
	ctx := t.Context()
	s, _, _, _ := newService(t)
	s.MaxLive = 100
	s.Strong = func(model string) bool { return model == s.Strongest }
	s.Strongest = "strong-1"
	s.Tiers = modeltier.Set{"hard": {Model: s.Strongest}, "work": {Model: "plain"}}
	hard := NewTask{Title: "strong", Done: "done", Agent: "platform", Tier: "hard"}
	parent := must[Task](t)(s.Create(ctx, agent("platform"), hard))
	p := top(t, s, owner, "siblings")
	first := must[Task](t)(child(t, s, p, "first", hard))
	s.HardChildren = map[string]int{"platform": 1}
	grant := must[Task](t)(child(t, s, p, "agent grant", hard))
	if !grant.HardGrant || first.HardGrant {
		t.Fatal(first, grant)
	}
	s.Strongest = "strong-2"
	s.Tiers["hard"] = modeltier.Tier{Model: s.Strongest}
	if s.hardLimit(parent) != 0 || s.hardLimit(first) != 0 {
		t.Error("hard tasks got new decision allowances")
	}
	if _, err := s.Create(ctx, agent("platform"), hard); !errors.Is(err, ErrForbidden) {
		t.Errorf("added another hard task: %v", err)
	}
	if _, err := child(t, s, p, "third", hard); !errors.Is(err, ErrForbidden) {
		t.Errorf("made a third hard sibling: %v", err)
	}
	for range 5 {
		k := must[Task](t)(child(t, s, parent, "inherited", NewTask{}))
		if k.Model != "" || k.AssignedTier() != "" || k.HardGrant {
			t.Errorf("inherited without room: %+v", k)
		}
	}
	parent = must[Task](t)(s.Handover(ctx, agent("platform"), parent.Sessions[0], parent.ID, "Done: half. Left: more.", "work"))
	if !parent.RanStrong || s.hardLimit(parent) != 1 {
		t.Fatal(parent)
	}
}

func TestM8PreHarnessProfileFollowsOnlyClaude(t *testing.T) {
	p := Profile{TierAsked: "work", Model: "old", Effort: "low"}
	p.Refresh(modeltier.Set{"work": {Model: "next", Effort: "high"}})
	if p.Model != "next" || p.Effort != "high" || p.Start().Harness != "claude" {
		t.Fatal(p)
	}
	p.Refresh(modeltier.Set{"work": {Model: "other", Harness: "codex"}})
	if p.Model != "next" || !p.Follow.Missing {
		t.Fatal(p)
	}
}

func TestR7RefreshLegacyChargesAndFixedQueue(t *testing.T) {
	s, _, _, _ := newService(t)
	s.Strong = func(m string) bool { return m == "strong-2" }
	s.Tiers = modeltier.Set{"hard": {Model: "strong-2"}}
	legacy := Task{TierAsked: "hard", Model: "strong-1"}
	if s.hardLimit(legacy) != 0 || legacy.hardRequest(s.strong) {
		t.Fatal("an old tier reserves a place but cannot prove permission")
	}
	for _, charged := range []bool{true, false} {
		tk := must[Task](t)(s.CreateAs(t.Context(), "owner", "", NewTask{Title: "queue", Agent: "worker", Tier: "hard", Model: "strong-1", Resolved: true, HardRequest: &charged}))
		if tk.hardRequest(s.strong) != charged || (s.hardLimit(tk) == 0) != charged {
			t.Fatal(tk)
		}
		ss, _, _ := s.Session(t.Context(), tk.Sessions[0])
		if ss.Profile.HardRequest != charged {
			t.Fatal(ss.Profile)
		}
	}
	// A direct task cannot self-authorize or exempt itself.
	for _, hard := range []bool{true, false} {
		model := "plain"
		if hard {
			model = "strong-2"
		}
		tk := must[Task](t)(s.Create(t.Context(), agent("platform"), NewTask{Title: "direct", Done: "done", Agent: "platform", Model: model, HardRequest: new(!hard)}))
		if tk.hardRequest(s.strong) != hard {
			t.Fatal(tk)
		}
	}
}

func TestR7LegacySplitRefreshUsesRecordedCharge(t *testing.T) {
	s, _, _, _ := newService(t)
	s.Strong = func(model string) bool { return model == "strong" }
	for _, charged := range []bool{true, false} {
		p := Profile{Model: "old", HarnessName: "codex", TierAsked: "work", TierAnswered: "other", Split: &modeltier.Choice{Asked: "work", Answered: "other", Hard: charged}}
		s.RefreshProfile(&p, modeltier.Set{"other": {Model: "strong", Harness: "codex"}})
		if (p.Model == "strong") != charged || p.Follow.Missing == charged {
			t.Fatal(p)
		}
	}
}

func TestR7LegacyStrongestTierRename(t *testing.T) {
	s, _, _, _ := newService(t)
	s.StrongestTier = "highest"
	s.Strong = func(m string) bool { return m == "strong-2" }
	s.Tiers = modeltier.Set{"highest": {Model: "strong-2"}, "work": {Model: "strong-2"}}
	for _, tc := range []struct {
		tier          string
		known, follow bool
	}{{"highest", false, true}, {"highest", true, false}, {"work", false, false}} {
		p := Profile{TierAsked: tc.tier, Model: "strong-1", ChargeKnown: tc.known}
		s.RefreshProfile(&p, s.Tiers)
		if (p.Model == "strong-2") != tc.follow || p.Follow.Missing == tc.follow {
			t.Fatal(tc, p)
		}
	}
}
