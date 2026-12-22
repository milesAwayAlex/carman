package modeltier

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"carman/internal/harness"
)

func TestR7SplitWindowAndRoom(t *testing.T) {
	for _, share := range []float64{.25, .4, .5, .9} {
		t.Run(fmt.Sprint(share), func(t *testing.T) {
			var history []string
			env := map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "second", "AGENT_TIER": "work"}
			held := ""
			r := Router{Tiers: Set{"work": {Model: "first", Split: &Split{"second", share}}, "second": {Model: "other", Harness: "codex"}},
				Entry: func(context.Context, string) (map[string]string, error) { return env, nil },
				Held:  func(_ context.Context, tier string) (bool, string) { return held == tier, "no room" },
				Counts: func(_ context.Context, _, _ string, n int) (map[string]int, error) {
					window := history[max(0, len(history)-n):]
					a := 0
					for _, side := range window {
						if side == "work" {
							a++
						}
					}
					return map[string]int{"work": a, "second": len(window) - a}, nil
				}}
			choose := func() *Choice {
				c, release, err := r.Choose(t.Context(), "worker", "", "", harness.TaskSession, "")
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				if c != nil {
					history = append(history, c.Answered)
				}
				return c
			}
			count := 0
			for i := 1; i <= 300; i++ {
				c := choose()
				if c.Answered == "second" {
					count++
				}
				if delta := float64(count) - share*float64(i); delta < -.500001 || delta > .500001 || c.Own+c.Other != min(i-1, 99) {
					t.Fatalf("after %d: %d away (%v)", i, count, c)
				}
			}
			for _, held = range []string{"work", "second"} {
				for range 4 {
					if c := choose(); c.Answered == held || !strings.Contains(c.Why, "no room") {
						t.Fatal(c)
					}
				}
			}
			held = ""
			delete(env, "AGENT_MODE_RELEASED")
			if c := choose(); c.Answered != "work" || !strings.Contains(c.Why, "auto") {
				t.Fatal(c)
			}
			env["AGENT_INTERACTIVE"] = "1"
			if c := choose(); c != nil {
				t.Fatalf("standing: %v", c)
			}
			delete(env, "AGENT_INTERACTIVE")
			env["AGENT_EFFECTIVE_MODE"] = "dontAsk"
			env["CMEM_ROUTINE_TOOLS"] = "memory"
			if c := choose(); c != nil {
				t.Fatalf("restricted: %v", c)
			}
		})
	}
}
func TestR7SplitParse(t *testing.T) {
	for _, p := range []string{`{"tier":"work","share":0.3}`, `{"tier":"gone","share":0.5}`, `{"tier":"other","share":1}`, `{"tier":"other","share":0}`} {
		if _, err := Parse(`{"work":{"model":"a","split":` + p + `},"other":{"model":"b"}}`); err == nil {
			t.Error(p)
		}
	}
}

func TestR7SplitDecimalTiesStayHome(t *testing.T) {
	for percent := 1; percent < 100; percent++ {
		for total := 1; total <= 100; total++ {
			other := percent * total / 100
			if otherBehind(float64(percent)/100, total-1-other, other) != (percent*total > 100*other+50) {
				t.Fatalf("share %d%%, next total %d, other %d", percent, total, other)
			}
		}
	}
}
func TestR7SplitUnknownEntryKeepsOriginalStart(t *testing.T) {
	r := Router{Tiers: Set{"work": {Split: &Split{"other", .4}}}, Entry: func(context.Context, string) (map[string]string, error) { return nil, fmt.Errorf("no template") }}
	c, release, err := r.Choose(t.Context(), "worker", "work", "", harness.TaskSession, "")
	defer release()
	if c != nil || err != nil {
		t.Fatal(c, err)
	}
}
