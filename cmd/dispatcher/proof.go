package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// proofCmd is the proof switch (ADR 0088), from where it is armed:
// dispatcher account proof, account proof SESSION PHASE [--set NAME=VALUE],
// account proof off.
func proofCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string) error {
	var now api.ProofNow
	switch {
	case len(pos) == 0:
		if err := c.Do(ctx, http.MethodGet, "/v1/model/proof", nil, nil, &now); err != nil {
			return err
		}
	case len(pos) == 1 && pos[0] == "off":
		if err := c.Do(ctx, http.MethodPost, "/v1/model/proof", nil, api.ProofRequest{Phase: "off"}, &now); err != nil {
			return err
		}
	case len(pos) == 2:
		req := api.ProofRequest{Session: pos[0], Phase: pos[1]}
		for _, kv := range flags["set"] {
			name, value, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("--set is NAME=VALUE, the name what follows %s: %q", meter.StandingPrefix, kv)
			}
			if req.Set == nil {
				req.Set = map[string]string{}
			}
			req.Set[strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), meter.StandingPrefix)] = value
		}
		if err := c.Do(ctx, http.MethodPost, "/v1/model/proof", nil, req, &now); err != nil {
			return err
		}
	default:
		return errors.New("say: dispatcher account proof, dispatcher account proof SESSION past|other|withheld [--set NAME=VALUE ...], or dispatcher account proof off")
	}
	for _, l := range proofLines(now, time.Now()) {
		fmt.Println(l)
	}
	return nil
}

func proofLines(now api.ProofNow, at time.Time) []string {
	p := now.Armed
	if p == nil {
		return []string{"The proof switch is off: the meter changes the standing on no answer."}
	}
	what := map[string]string{
		meter.ProofPast:     "says the account is past the model's own weekly limit and answers on extra usage",
		meter.ProofOther:    "says the account has room and extra usage is off for it",
		meter.ProofWithheld: "is the past-the-limit standing with the rejection withheld, as a session that leaves is passed it",
	}[p.Phase]
	lines := []string{
		fmt.Sprintf("The proof switch is armed for %s, phase %s, by %s, until %s (in %s).", p.Session, p.Phase, now.By,
			p.Until.UTC().Format("15:04 UTC"), p.Until.Sub(at).Round(time.Second)),
		"  The standing on its main requests' answers " + what + "; nothing else of the request or the answer is changed,",
		"  the meter's own readings stay what the API said, and each answer changed is recorded (" + meter.TypeModelProofAct + ").",
		"  Only a session of " + strings.Join(p.Agents, ", ") + " is ever given it. The meter hears a change at its next asking (15 s where a person holds the account, a minute otherwise).",
		"  Undone at once: dispatcher account proof off.",
		"  It is for a throwaway session, started with a harness home of its own (CLAUDE_CONFIG_DIR=a new directory): the harness",
		"  writes what it hears of usage credits to a file every session of a home reads, which is the one way this reaches",
		"  a session it does not name. Whether the session named is a throwaway is yours to see to: the platform cannot tell.",
	}
	names := make([]string, 0, len(p.Set))
	for n := range p.Set {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		lines = append(lines, fmt.Sprintf("  set: %s%s: %s", meter.StandingPrefix, n, p.Set[n]))
	}
	return lines
}
