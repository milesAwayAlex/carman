package modeltier

import (
	"cmp"
	"fmt"
	"strings"
	"unicode"

	"carman/internal/harness"
)

// Start is what the platform last selected for a conversation. A bare
// model has no Tier. Never derive one by matching an answer to a model.
type Start struct {
	Tier      string `json:"tier,omitempty"`
	FromEntry bool   `json:"from_entry,omitempty"` // a standing session with no --model
	Harness   string `json:"harness"`
	Model     string `json:"model"`
	Effort    string `json:"effort,omitempty"`
	Follow    Follow `json:"follow,omitzero"`
}

// Follow keeps the parts a resolved model and effort cannot express.
// Group is the original weighted map, even when its primary changes.
// Change is the last transition, Missing an outstanding warning.
type Follow struct {
	Group    string `json:"group,omitempty"`
	Override string `json:"override,omitempty"`
	Default  string `json:"default,omitempty"`
	Change   string `json:"change,omitempty"`
	Missing  bool   `json:"missing,omitempty"`
}

// ValidSelection checks the fields a standing pod sends back through
// presence. They go into the session list and the next start's arguments.
func (a Start) ValidSelection() bool {
	k := harness.Kind(a.Harness)
	if k != harness.Claude && k != harness.Codex {
		return false
	}
	for _, name := range []string{a.Tier, a.Follow.Group} {
		if name != "" && !nameRe.MatchString(name) {
			return false
		}
	}
	for _, value := range []string{a.Model, a.Follow.Change, a.Follow.Default, a.Follow.Override} {
		if len(value) > 512 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return false
		}
	}
	return !strings.HasPrefix(a.Model, "-") && k.TakesEffort(a.Effort)
}

func (a Start) Follows() bool {
	return a.Tier != "" && a.Tier != None && (a.Harness == string(harness.Claude) || a.Harness == string(harness.Codex))
}

// pair follows a fixed assignment, never the router, weights or else.
// A map's sole Codex entry can acquire or lose a qualified name. Only
// follow aliases backed by the actual map, never a similar flat name.
func (s Set) pair(a Start) (Tier, bool) {
	name := a.Tier
	if a.Follow.Group != "" {
		name = a.Follow.Group
	}
	if t, ok := s[name]; ok && t.Group != "" {
		if s.Harness(name) == harness.Kind(a.Harness) {
			return t, true
		}
		if n := name + "-" + a.Harness; s[n].Group == name && s.Harness(n) == harness.Kind(a.Harness) {
			return s[n], true
		}
		return Tier{}, false
	}
	t, ok := s[a.Tier]
	return t, ok && s.Harness(a.Tier) == harness.Kind(a.Harness)
}

func settings(model, effort string) string {
	return cmp.Or(model, "default") + " (" + cmp.Or(effort, "default") + ")"
}

// Refresh returns a line for the start event only on a transition.
// The caller commits the new start and that line together.
func (s Set) Refresh(a Start) (Start, string) {
	if !a.Follows() {
		return a, ""
	}
	t, ok := s.pair(a)
	if !ok {
		if a.Follow.Missing {
			return a, ""
		}
		a.Follow.Missing = true
		a.Follow.Change = "pair unavailable, keeping last settings"
		return a, a.Follow.Change
	}
	if t.Group != "" {
		a.Follow.Group = t.Group
	}
	effort := cmp.Or(a.Follow.Override, t.Effort, a.Follow.Default)
	note := ""
	if a.Model != t.Model || a.Effort != effort {
		note = "was " + settings(a.Model, a.Effort)
		if a.Model != t.Model {
			note += ", model change may reread the conversation without cache"
		}
	} else if a.Follow.Missing {
		note = "pair available again"
	}
	a.Model, a.Effort, a.Follow.Missing = t.Model, effort, false
	if note != "" {
		a.Follow.Change = note
	}
	return a, note
}

// Words is the current choice and the last change for the session list.
func (a Start) Words() string {
	if !a.Follows() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%s %s", a.Tier, a.Harness, settings(a.Model, a.Effort))
	if a.Follow.Change != "" {
		b.WriteString(", " + a.Follow.Change)
	}
	return b.String()
}
