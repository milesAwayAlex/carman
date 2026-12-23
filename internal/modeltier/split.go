package modeltier

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"carman/internal/harness"
)

// Split is the installation's rule for new work only (ADR 0172).
type Split struct {
	Tier  string  `json:"tier"`
	Share float64 `json:"share"`
}

// Choice keeps the initial assignment even after a move or hand-over.
// Own and Other are counts before this choice.
type Choice struct {
	Split
	Asked    string         `json:"asked"`
	Answered string         `json:"answered"`
	Own      int            `json:"own"`
	Other    int            `json:"other"`
	Weights  map[string]int `json:"weights,omitempty"`
	Prior    map[string]int `json:"prior,omitempty"`
	Pool     string         `json:"pool,omitempty"`
	Excluded string         `json:"excluded,omitempty"`
	// Hard preserves the grant charge for a strongest-model request.
	Hard bool   `json:"hard,omitempty"`
	Why  string `json:"why"`
}

func (c Choice) String() string {
	if len(c.Weights) > 0 {
		return fmt.Sprintf("split %s -> %s (weights %v, prior %v, %s)", c.Asked, c.Answered, c.Weights, c.Prior, strings.TrimSpace(c.Why+" "+c.Excluded))
	}
	why := ""
	if c.Why != "share" && c.Why != "" {
		why = ", " + c.Why
	}
	return fmt.Sprintf("split %s -> %s (%s share %g, prior %d/%d on %s/%s%s)", c.Asked, c.Answered, c.Tier, c.Share, c.Own, c.Other, c.Asked, c.Tier, why)
}

// Router is shared by tasks and items. Serialize the read through the
// caller's commit, so concurrent creates in the dispatcher take turns.
// Only committed events count, including across dispatcher restarts.
type Router struct {
	mu     sync.Mutex
	Tiers  Set
	Entry  func(context.Context, string) (map[string]string, error)
	Held   func(context.Context, string) (bool, string)
	Counts func(ctx context.Context, asked, pool string, limit int) (map[string]int, error)
}

// Check the template's copy of the rules before committing a draw.
// The pod still checks its mounted file independently at start.
func checkCodexRules(env map[string]string) error {
	var permissions struct {
		Deny []string `json:"deny"`
	}
	if raw := strings.TrimSpace(env["AGENT_PERMISSIONS"]); raw != "" {
		if err := json.Unmarshal([]byte(raw), &permissions); err != nil {
			return fmt.Errorf("cannot read entry permissions")
		}
	}
	rules := harness.PermitRules{Deny: permissions.Deny}
	if tools := strings.TrimSpace(env["AGENT_DENIED_TOOLS"]); tools != "" {
		rules.DeniedTools = strings.Split(tools, ",")
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	if _, err := harness.ReadPermit(raw); err != nil {
		return fmt.Errorf("entry has deny rules Codex cannot enforce")
	}
	return nil
}

// Choose takes one step, never a split of a split. The caller defers
// release until the creation has committed or failed.
func (r *Router) Choose(ctx context.Context, agent, asked, effort string, start harness.Start, forbidden string) (*Choice, func(), error) {
	noop := func() {}
	if r == nil || agent == "" || (asked != "" && !r.Tiers[asked].Routed()) {
		return nil, noop, nil
	}
	env, err := r.Entry(ctx, agent)
	if err != nil {
		return nil, noop, nil // no verified entry, leave the original start checks in charge
	}
	if asked == "" {
		asked = env["AGENT_TIER"]
	}
	rule := r.Tiers[asked]
	pod := harness.PodFromEnv(func(k string) string { return env[k] })
	if !rule.Routed() || pod.Restricted || env["AGENT_INTERACTIVE"] != "" {
		return nil, noop, nil
	}
	pod.RulesElsewhere = true
	allowed := func(name string) error {
		k := r.Tiers.Harness(name)
		if err := harness.Refused(k, start); err != nil {
			return err
		}
		if effort != "" && !k.TakesEffort(effort) {
			return fmt.Errorf("%s does not take effort %s", k, effort)
		}
		if k == harness.Codex && pod.DenyRules {
			if err := checkCodexRules(env); err != nil {
				return err
			}
		}
		if start == harness.Job {
			_, err := harness.JobMode(k, name, pod, false)
			return err
		}
		_, err := harness.SessionMode(k, name, pod)
		return err
	}
	names := []string{asked}
	if rule.Split != nil {
		names = append(names, rule.Split.Tier)
	} else {
		for _, n := range slices.Sorted(maps.Keys(rule.Weights)) {
			if n != asked {
				names = append(names, n)
			}
		}
	}
	var eligible, excluded []string
	for _, name := range names {
		err := allowed(name)
		if name != asked && forbidden != "" && SameModel(r.Tiers[name].Model, forbidden) {
			err = fmt.Errorf("the strongest model needs a grant")
		}
		if err != nil {
			excluded = append(excluded, name+" refused: "+err.Error())
		} else if held, why := r.Held(ctx, name); held {
			excluded = append(excluded, name+" held: "+why)
		} else {
			eligible = append(eligible, name)
		}
	}
	c := &Choice{Asked: asked, Answered: asked, Why: "share"}
	// Keep pair records readable by existing reports and reuse their history.
	if len(names) == 2 {
		if rule.Split != nil {
			c.Split = *rule.Split
		} else {
			w := rule.Weights[names[1]]
			c.Split = Split{Tier: names[1], Share: float64(w) / float64(w+rule.Weights[asked])}
		}
	} else {
		c.Weights = maps.Clone(rule.Weights)
	}
	if len(eligible) < 2 {
		if len(eligible) == 1 {
			c.Answered = eligible[0]
		}
		c.Why = strings.Join(excluded, ", ")
		if len(names) > 2 {
			return c, noop, nil
		}
	}
	history := names
	pool := c.Tier
	if len(names) > 2 {
		// A reduced set of available harnesses has its own history.
		history = eligible
		c.Pool = strings.Join(eligible, ",")
		c.Excluded = strings.Join(excluded, ", ")
		pool = c.Pool
	}
	r.mu.Lock()
	counts, err := r.Counts(ctx, asked, pool, window(history, rule.Weights)-1)
	if err != nil {
		r.mu.Unlock()
		return nil, noop, err
	}
	if len(names) == 2 {
		c.Own, c.Other = counts[asked], counts[c.Tier]
	} else {
		c.Prior = counts
	}
	if len(eligible) < 2 {
		return c, r.mu.Unlock, nil
	}
	if rule.Split != nil {
		if otherBehind(c.Share, c.Own, c.Other) {
			c.Answered = c.Tier
		}
	} else {
		c.Answered = mostBehind(eligible, rule.Weights, counts)
	}
	return c, r.mu.Unlock, nil
}

// Compare with the break-even share, rounded once like the configured
// decimal. Multiplying first can turn an exact tie into a win.
func otherBehind(share float64, own, other int) bool {
	return share > (float64(other)+0.5)/float64(own+other+1)
}

// SplitForModel resolves a strongest-model request (including --decide
// or --hard) even where the installation named the model directly.
func (s Set) SplitForModel(model string) string {
	for _, name := range s.Names() {
		if s[name].Routed() && SameModel(model, s[name].Model) {
			return name
		}
	}
	return ""
}
