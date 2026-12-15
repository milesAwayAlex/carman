package harness

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Pod is what a pod says of the entry it runs, for a harness it starts of
// its own (child-harness, ADR 0148, decision 9): read from the variables
// the chart sets (an entry's env may not set them). A session can set them
// in its own shell, as it can the first harness's: this refuses the
// honest path with the reason. The hold is the chart's: where an entry's
// effective mode is not bypass and it releases no tier, its pods have
// /etc/codex/requirements.toml, root's, under which Codex starts no
// session at all (agent.codexRefused); a deny rule is held on Codex only
// from slice B5.
type Pod struct {
	// Effective is the entry's effective mode (AGENT_EFFECTIVE_MODE, the
	// chart's reckoning of decision 9: its own, else auto for a standing
	// or attended agent, bypass for a job with tools: all, dontAsk for a
	// restricted job). Empty where the chart did not say it.
	Effective string
	// Restricted: a restricted job (tools: memory or a map).
	Restricted bool
	// Released are the tiers the entry's permissionModeFor releases to
	// bypass (AGENT_MODE_RELEASED).
	Released []string
	// DenyRules: the pod is under a deny rule (agent.deniedTools,
	// agent.permissions' deny, its entry's own).
	DenyRules bool
}

// PodFromEnv reads a pod's word on its entry from its environment.
func PodFromEnv(getenv func(string) string) Pod {
	p := Pod{
		Effective: strings.TrimSpace(getenv("AGENT_EFFECTIVE_MODE")),
		Released:  strings.Fields(strings.ReplaceAll(getenv("AGENT_MODE_RELEASED"), ",", " ")),
	}
	// A restricted job: not standing, its tools not all; its mode is dontAsk.
	p.Restricted = getenv("AGENT_INTERACTIVE") == "" && getenv("CMEM_ROUTINE_TOOLS") != "all" && p.Effective == DontAsk
	if strings.Trim(getenv("AGENT_DENIED_TOOLS"), ", ") != "" {
		p.DenyRules = true
	}
	if raw := strings.TrimSpace(getenv("AGENT_PERMISSIONS")); raw != "" {
		var rules struct {
			Deny []string `json:"deny"`
		}
		// Rules that cannot be read are taken as denying: agent-env keeps
		// the last start's deny rules then.
		if err := json.Unmarshal([]byte(raw), &rules); err != nil || len(rules.Deny) > 0 {
			p.DenyRules = true
		}
	}
	return p
}

// ChildMode is the mode a harness of kind k started from the pod with
// child-harness on the tier named runs in, or why it is refused (decision
// 9). On the first harness it is the pod's own matter (child-harness's
// flags, the managed settings): nothing is refused here. On Codex: from a
// pod whose effective mode is bypass, under no deny rule, Codex in bypass;
// from a pod in auto that releases the tier, the same; from anything else
// refused, with the reason the list gives: a deny rule until B5, a
// restricted pod until C4, auto until A7, a mode that asks a person until
// a later record. A pod that does not say its mode is refused.
func ChildMode(k Kind, tier string, p Pod) (string, error) {
	return podMode(k, ChildHarness, tier, p, "child")
}

// StandingMode is the mode a standing session of the pod's entry
// (agent-open) runs in on harness k, started on the tier named, or why it
// is refused (decision 9): as ChildMode, for the kind of start Standing.
// Codex runs in bypass where the entry's effective mode is bypass, or auto
// and the entry releases that tier; under a deny rule it is refused until
// B5; a mode that asks a person, until a later record.
func StandingMode(k Kind, tier string, p Pod) (string, error) {
	return podMode(k, Standing, tier, p, "standing session")
}

// podMode is a start of the kind given from the pod, on harness k.
func podMode(k Kind, start Start, tier string, p Pod, what string) (string, error) {
	if k == Claude {
		return p.Effective, nil
	}
	if err := Refused(k, start); err != nil {
		return "", err
	}
	return startMode(k, tier, p, what)
}

// JobMode is the mode a job's own run on the tier named runs in on
// harness k from its pod (a routine's attempt, a ladder's rung, a message
// run; decision 11), or why it is refused: on Codex, refused while a job
// is not built there, then as ChildMode reckons it (a deny rule until
// B5, a restricted job until C4, and its routine until C7, auto not
// released until A7, a mode that asks a person until a later record);
// bypass otherwise. routine says it is a routine's run (cmem routine),
// not a message run.
func JobMode(k Kind, tier string, p Pod, routine bool) (string, error) {
	if k == Claude {
		return p.Effective, nil
	}
	if err := Refused(k, Job); err != nil {
		return "", err
	}
	if p.Restricted && routine {
		// A restricted routine, on a rung or the dreamer's (C7), after
		// the hold of a restricted agent (C4).
		if err := Refused(k, RestrictedRoutine); err != nil {
			return "", err
		}
	}
	return startMode(k, tier, p, "run")
}

// startMode is the mode a start of its own of a pod's (what: a child, a
// run, a standing session) on Codex runs in, or why it is refused.
func startMode(k Kind, tier string, p Pod, what string) (string, error) {
	if p.Effective == "" {
		return "", fmt.Errorf("harness %s: this pod does not say its entry's effective mode (AGENT_EFFECTIVE_MODE; ADR 0148, decision 9), so no Codex %s is started from it", k, what)
	}
	if p.DenyRules {
		if err := Refused(k, DenyRule); err != nil {
			return "", err
		}
	}
	released := false
	for _, t := range p.Released {
		released = released || (t == tier && tier != "")
	}
	mode, err := Mode(k, p.Effective, p.Restricted, released)
	if err != nil {
		return "", err
	}
	if mode != Bypass {
		// Codex's own automatic review (A7) or asking (C3), once built,
		// are for the session's own start; a child is started in bypass
		// or not at all until a record says otherwise.
		return "", fmt.Errorf("harness %s: a %s in %s is not built yet; Codex is started in bypass only", k, what, mode)
	}
	return mode, nil
}
