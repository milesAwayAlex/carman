// Package harness is the seam between the platform and the harness a
// start runs (ADR 0148, decision 4): what differs between Claude Code and
// Codex is behind it. Slice A1 gives it the kinds, the words each takes
// for an effort, the list of the kinds of start not yet built on a harness
// (decision 1), and the table of permission modes (decision 9); each later
// slice adds its own file and shortens the list.
package harness

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Kind is a harness: the one a tier names (tiers.NAME.harness), Claude
// where it names none.
type Kind string

const (
	Claude Kind = "claude"
	Codex  Kind = "codex"
)

// Kinds are the harnesses there are, the first harness first.
var Kinds = []Kind{Claude, Codex}

// Of reads a tier's harness word: empty is Claude.
func Of(word string) (Kind, error) {
	switch k := Kind(strings.TrimSpace(word)); k {
	case "", Claude:
		return Claude, nil
	case Codex:
		return Codex, nil
	default:
		return "", fmt.Errorf("harness %q is not one of claude, codex", word)
	}
}

// Efforts are the words each harness takes for an effort: Claude Code's
// --effort, and Codex's model_reasoning_effort as its pinned release's
// catalogue gives them (deploy/codex-trial/release, rust-v0.177.4: the
// union of every model's supported levels). Empty is the harness's own.
var Efforts = func() map[Kind][]string {
	out := map[Kind][]string{}
	for k, words := range seam.Efforts {
		out[Kind(k)] = words
	}
	return out
}()

// TakesEffort says whether a harness takes an effort word; empty is taken
// by both.
func (k Kind) TakesEffort(effort string) bool {
	if effort == "" {
		return true
	}
	for _, e := range Efforts[k] {
		if e == effort {
			return true
		}
	}
	return false
}

// ModelPrefixes are the vendors' model prefixes, none of which a tier's
// name may start with (decision 1), so that a tier's name is never taken
// for a model's.
var ModelPrefixes = seam.ModelPrefixes

// Start is a kind of start a harness may not have yet (decision 1's list,
// the table after group C of ADR 0148).
type Start string

const (
	// TaskSession: a task's session, a queue item's task.
	TaskSession Start = "task-session"
	// Job: a job's run, a message run, a ladder's rung.
	Job Start = "job"
	// ChildHarness: child-harness from a pod in bypass under no deny rule.
	ChildHarness Start = "child-harness"
	// DenyRule: an entry under a deny rule (agent.deniedTools,
	// agent.permissions, its own), whatever its mode; child-harness from
	// its pod.
	DenyRule Start = "deny-rule"
	// Restricted: a restricted agent (tools: memory or a map), and
	// child-harness from its pod.
	Restricted Start = "restricted"
	// RestrictedRoutine: a restricted routine on a ladder's rung; the
	// dreamer.
	RestrictedRoutine Start = "restricted-routine"
	// Across: a hand-over or a move that names another harness.
	Across Start = "across"
	// Standing: a standing agent's session.
	Standing Start = "standing"
	// Attended: a task's session at the owner's terminal; an attended
	// conversation.
	Attended Start = "attended"
	// Plugins: an entry with plugins.
	Plugins Start = "plugins"
	// Auto: an entry whose effective mode is auto, not released for the
	// tier (permissionModeFor).
	Auto Start = "auto"
	// AsksPerson: a mode that asks a person (acceptEdits, default, manual,
	// plan, and dontAsk anywhere but a restricted job).
	AsksPerson Start = "asks-person"
)

// NotBuilt is one row of the list: on Harness, a start of the kind Start
// is refused with Reason, until the slices named in Until take it off.
type NotBuilt struct {
	Harness Kind   `json:"harness"`
	Start   Start  `json:"start"`
	Reason  string `json:"reason"`
	Until   string `json:"until"`
}

// seamJSON is what the chart reads of the seam too (the prefixes, the
// efforts and the list, in the order the refusals are said): the chart's
// copy (charts/carman/files/harness.json) is held equal to it by a test,
// so that a render and a start are refused by one list.
//
//go:embed harness.json
var seamJSON []byte

var seam = func() (s struct {
	ModelPrefixes []string            `json:"modelPrefixes"`
	Efforts       map[string][]string `json:"efforts"`
	NotBuilt      []NotBuilt          `json:"notBuilt"`
	Permit        struct {
		Rules      map[string]string `json:"rules"`
		CodexTools []CodexTool       `json:"codexTools"`
	} `json:"permit"`
}) {
	if err := json.Unmarshal(seamJSON, &s); err != nil {
		panic("internal/harness/harness.json: " + err.Error())
	}
	return s
}()

// List is the list as it stands: each slice that builds a kind of start
// takes its row off.
func List() []NotBuilt { return append([]NotBuilt(nil), seam.NotBuilt...) }

// SeamJSON is the file as the chart reads it.
func SeamJSON() []byte { return seamJSON }

// Refusal is a start refused because its kind is not built on a harness.
type Refusal struct {
	Harness Kind
	Start   Start
	Reason  string
	Until   string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("harness %s: %s (until slice %s of ADR 0148)", r.Harness, r.Reason, r.Until)
}

// TryingEnv names the kinds of start of the list that a process starts
// anyway, by commas: a trial's dispatcher, given harness.trying, to try
// the slice that builds them before the slices after it have finished
// them. Set nowhere else.
const TryingEnv = "DISPATCHER_HARNESS_TRYING"

// trying are the kinds of start the process is told to start anyway.
func trying() []Start {
	var out []Start
	for _, w := range strings.Split(os.Getenv(TryingEnv), ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, Start(w))
		}
	}
	return out
}

// Refused says why a start on harness k that is of each of the kinds
// given is refused: the first row of the list, in the list's order, that
// names k and one of them, and that the process is not told to try
// (TryingEnv); nil where none does.
func Refused(k Kind, starts ...Start) error {
	tried := trying()
	for _, nb := range List() {
		if nb.Harness != k || slices.Contains(tried, nb.Start) {
			continue
		}
		for _, s := range starts {
			if s == nb.Start {
				return &Refusal{Harness: k, Start: s, Reason: nb.Reason, Until: nb.Until}
			}
		}
	}
	return nil
}

// The permission modes of the first harness (ADR 0117, 0061).
const (
	Bypass      = "bypassPermissions"
	AutoMode    = "auto"
	DontAsk     = "dontAsk"
	AcceptEdits = "acceptEdits"
	Default     = "default"
	Manual      = "manual"
	Plan        = "plan"
)

// Effective is the mode that counts for an entry (decision 9): its own,
// else the chart's default: auto for a standing or attended agent, bypass
// for a job with tools: all, dontAsk for a restricted job (whose own mode
// the chart refuses).
func Effective(own string, standingOrAttended, restricted bool) string {
	switch {
	case restricted && !standingOrAttended:
		return DontAsk
	case own != "":
		return own
	case standingOrAttended:
		return AutoMode
	default:
		return Bypass
	}
}

// Mode is the mode a start runs in on harness k, from the entry's
// effective mode (decision 9's table): whether the entry is a restricted
// job, and whether it releases the start's tier (permissionModeFor:
// {TIER: bypassPermissions}). On Claude it is the effective mode itself.
// On Codex, whose sandbox does not start in an unprivileged pod, it is
// bypass, held to the pod, or refused: never bypass silently.
func Mode(k Kind, effective string, restricted, released bool) (string, error) {
	if k == Claude {
		return effective, nil
	}
	switch effective {
	case Bypass:
		return Bypass, nil
	case DontAsk:
		if restricted {
			// Bypass in Codex, held by the managed hook (slice C4).
			if err := Refused(k, Restricted); err != nil {
				return "", err
			}
			return Bypass, nil
		}
		return "", refusedMode(k, effective)
	case AutoMode:
		// Codex's automatic review needs its sandbox (slice A7); until
		// then only the entry's release of the tier runs it, in bypass.
		if released {
			return Bypass, nil
		}
		if err := Refused(k, Auto); err != nil {
			return "", err
		}
		// Built (A7): Codex's automatic review.
		return AutoMode, nil
	case AcceptEdits, Default, Manual, Plan:
		return "", refusedMode(k, effective)
	default:
		return "", fmt.Errorf("harness %s: permission mode %q is no mode a start is given", k, effective)
	}
}

func refusedMode(k Kind, mode string) error {
	if err := Refused(k, AsksPerson); err != nil {
		return fmt.Errorf("%w: permission mode %s", err, mode)
	}
	return fmt.Errorf("harness %s: permission mode %s has no counterpart yet", k, mode)
}

// ModeStart is the kind of start an entry's mode makes on harness k, for
// Refused: Auto for auto not released, AsksPerson for a mode that asks a
// person, nothing for one Mode carries. The chart reckons the same.
func ModeStart(k Kind, effective string, restricted, released bool) []Start {
	if k == Claude {
		return nil
	}
	switch {
	case effective == AutoMode && !released:
		return []Start{Auto}
	case effective == DontAsk && restricted, effective == Bypass, effective == AutoMode:
		return nil
	default:
		return []Start{AsksPerson}
	}
}
