package modeltier

import (
	"context"
	"maps"
	"strings"
	"testing"

	"carman/internal/harness"
)

const unified = `{"work":{"codex":{"config":{"model":"gpt-example","effort":"ultra"},"weight":40},"claude":{"config":{"model":"plain","effort":"high"},"weight":60}}}`

func TestM8WeightedTier(t *testing.T) {
	s, err := Parse(unified)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 2 || s["work"].Model != "plain" || s["work"].Effort != "high" || s.Harness("work-codex") != harness.Codex || s["work-codex"].Effort != "ultra" || s["work-codex"].Routed() || !s["work"].Routed() {
		t.Fatal(s)
	}
	one, err := Parse(`{"only":{"codex":{"config":{"model":"gpt-example"},"weight":1}}}`)
	if err != nil || one.Harness("only") != harness.Codex || one["only"].Routed() {
		t.Fatal(one, err)
	}
	for _, bad := range []string{
		strings.Replace(unified, "codex", "missing", 1),
		strings.Replace(unified, "high", "ultra", 1),
		strings.Replace(unified, `"model":"plain"`, `"model":"plain","weight":1`, 1),
		strings.Replace(unified, `"weight":40`, `"bad":40`, 1),
		strings.Replace(unified, `"work":`, `"work-codex":{"model":"x"},"work":`, 1),
		strings.Replace(unified, `"claude":`, `"model":"x","claude":`, 1),
		strings.Replace(unified, "40", "0", 1), strings.Replace(unified, "40", "-1", 1),
		strings.Replace(unified, "40", "0.5", 1), strings.Replace(unified, "40", "9999", 1),
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestR7WeightedRouting(t *testing.T) {
	s, err := Parse(unified)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "work-codex"}
	held := ""
	history := map[string][]string{}
	r := Router{Tiers: s, Entry: func(context.Context, string) (map[string]string, error) { return env, nil },
		Held: func(_ context.Context, id string) (bool, string) { return held == id, "no room" },
		Counts: func(_ context.Context, asked, pool string, limit int) (map[string]int, error) {
			h := history[pool]
			counts := map[string]int{}
			for _, id := range h[max(0, len(h)-limit):] {
				counts[id]++
			}
			return counts, nil
		}}
	draw := func() *Choice {
		t.Helper()
		c, unlock, err := r.Choose(t.Context(), "worker", "work", "", harness.TaskSession, "")
		defer unlock()
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		if c.Why == "share" {
			key := c.Pool
			if key == "" {
				key = c.Tier
			}
			history[key] = append(history[key], c.Answered)
		}
		return c
	}
	delete(env, "AGENT_MODE_RELEASED")
	if c := draw(); c.Answered != "work" || !strings.Contains(c.Why, "auto") {
		t.Fatal(c)
	}
	env["AGENT_MODE_RELEASED"] = "work-codex"
	for i := range 300 {
		c := draw()
		if c.Answered != []string{"work", "work-codex", "work", "work-codex", "work"}[i%5] || c.Share != 0.4 || c.Own+c.Other != min(99, i) {
			t.Fatal(i, c)
		}
	}
	// Exercise the router independently of the number of installed harnesses.
	x := s["work"]
	x.Weights = map[string]int{"work": 3, "work-codex": 2, "third": 1}
	s["work"] = x
	s["third"] = Tier{Model: "third-model"}
	for _, tc := range []struct {
		held string
		n    int
		want map[string]int
	}{
		{"", 306, map[string]int{"work": 153, "work-codex": 102, "third": 51}},
		{"work", 102, map[string]int{"work-codex": 68, "third": 34}},
		{"", 6, map[string]int{"work": 3, "work-codex": 2, "third": 1}},
	} {
		held = tc.held
		got := map[string]int{}
		for range tc.n {
			c := draw()
			got[c.Answered]++
			if c.Pool == "" || c.Why != "share" || (held != "" && !strings.Contains(c.Excluded, "held")) {
				t.Fatal(c)
			}
		}
		if !maps.Equal(got, tc.want) {
			t.Fatal(got)
		}
	}
}

func TestR7SmallWeightGetsItsTurn(t *testing.T) {
	names := []string{"a", "b"}
	weights := map[string]int{"a": 999, "b": 1}
	counts := map[string]int{}
	for range window(names, weights) {
		counts[mostBehind(names, weights, counts)]++
	}
	if !maps.Equal(counts, weights) {
		t.Fatal(counts)
	}
}

func TestM8WeightedTemplateDenyRules(t *testing.T) {
	tiers, err := Parse(unified)
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []harness.Start{harness.TaskSession, harness.Job} {
		for _, tc := range []struct{ tools, permissions, want string }{
			{"NotebookRead", "", "work"},
			{"", `{"deny":["NotebookRead"]}`, "work"},
			{"", "{", "work"},
			{"Artifact", `{"deny":["Bash(example *)"],"allow":["Read(/example)"]}`, "work-codex"},
		} {
			env := map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions", "AGENT_DENIED_TOOLS": tc.tools, "AGENT_PERMISSIONS": tc.permissions}
			r := Router{Tiers: tiers, Entry: func(context.Context, string) (map[string]string, error) { return env, nil },
				Held: func(context.Context, string) (bool, string) { return false, "" },
				Counts: func(_ context.Context, asked, pool string, limit int) (map[string]int, error) {
					if pool != "work-codex" || limit != 99 {
						t.Fatalf("pool %s limit %d", pool, limit)
					}
					return map[string]int{asked: 1}, nil
				}}
			c, unlock, err := r.Choose(t.Context(), "worker", "work", "", start, "")
			unlock()
			if err != nil || c == nil || c.Answered != tc.want || c.Own != 1 || (tc.want == "work") != (c.Why != "share") {
				t.Fatalf("%s %+v: %v %v", start, tc, c, err)
			}
		}
	}
}
