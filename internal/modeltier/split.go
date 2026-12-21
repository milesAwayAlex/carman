package modeltier

import (
	"context"
	"fmt"
	"sync"

	"carman/internal/harness"
)

// Split is the installation's rule for new work only (ADR new-tier-split).
type Split struct {
	Tier  string  `json:"tier"`
	Share float64 `json:"share"`
}

// Choice keeps the initial assignment even after a move or hand-over.
// Own and Other are counts before this choice.
type Choice struct {
	Split
	Asked    string `json:"asked"`
	Answered string `json:"answered"`
	Own      int    `json:"own"`
	Other    int    `json:"other"`
	// Hard preserves the grant charge for a strongest-model request.
	Hard bool   `json:"hard,omitempty"`
	Why  string `json:"why"`
}

func (c Choice) String() string {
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
	Counts func(ctx context.Context, asked, other string, limit int) (int, int, error)
}

// Choose takes one step, never a split of a split. The caller defers
// release until the creation has committed or failed.
func (r *Router) Choose(ctx context.Context, agent, asked, effort string, start harness.Start, forbidden string) (*Choice, func(), error) {
	noop := func() {}
	if r == nil || agent == "" || (asked != "" && r.Tiers[asked].Split == nil) {
		return nil, noop, nil
	}
	env, err := r.Entry(ctx, agent)
	if err != nil {
		return nil, noop, nil // no verified entry, leave the original start checks in charge
	}
	if asked == "" {
		asked = env["AGENT_TIER"]
	}
	rule := r.Tiers[asked].Split
	pod := harness.PodFromEnv(func(k string) string { return env[k] })
	if rule == nil || pod.Restricted || env["AGENT_INTERACTIVE"] != "" {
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
		if start == harness.Job {
			_, err := harness.JobMode(k, name, pod, false)
			return err
		}
		_, err := harness.SessionMode(k, name, pod)
		return err
	}
	other := rule.Tier
	ownErr, otherErr := allowed(asked), allowed(other)
	if forbidden != "" && SameModel(r.Tiers[other].Model, forbidden) {
		otherErr = fmt.Errorf("the strongest model needs a grant")
	}
	ownHeld, ownWhy := r.Held(ctx, asked)
	otherHeld, otherWhy := r.Held(ctx, other)
	r.mu.Lock()
	// 99 preceding assignments plus the next give a 100-place window.
	own, n, err := r.Counts(ctx, asked, other, 99)
	if err != nil {
		r.mu.Unlock()
		return nil, noop, err
	}
	c := &Choice{Split: *rule, Asked: asked, Answered: asked, Own: own, Other: n, Why: "share"}
	// At the next total, the deficits sum to one. Ties stay home.
	switch {
	case otherErr != nil:
		c.Why = other + " refused: " + otherErr.Error()
	case otherHeld:
		c.Why = other + " held: " + otherWhy
	case ownErr != nil:
		c.Answered, c.Why = other, asked+" refused: "+ownErr.Error()
	case ownHeld:
		c.Answered, c.Why = other, asked+" held: "+ownWhy
	case otherBehind(rule.Share, own, n):
		c.Answered = other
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
		if s[name].Split != nil && SameModel(model, s[name].Model) {
			return name
		}
	}
	return ""
}
