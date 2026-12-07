// Package modeltier is the installation's named tiers of model and
// effort (ADR new-agent-tiers): check, scoped, work and hard, each a
// model and an effort, so that a model changes in one line of the values.
// Wherever a model is named, a tier's name may stand instead.
package modeltier

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Tier is one tier: the model its work runs on and the effort its harness
// is started with (empty: the harness's own).
type Tier struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// Set is the installation's tiers by name.
type Set map[string]Tier

// None is what a record says of a run or session that no tier's model and
// effort describe.
const None = "none"

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	efforts = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	dated   = regexp.MustCompile(`^-[0-9]{8}$`)
)

// Parse reads the tiers as the chart gives them (AGENT_TIERS,
// DISPATCHER_TIERS): a JSON object of name to {model, effort}. Empty is
// no tiers.
func Parse(raw string) (Set, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var s Set
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("tiers: %w", err)
	}
	for name, t := range s {
		switch {
		case !nameRe.MatchString(name) || strings.HasPrefix(name, "claude-"):
			return nil, fmt.Errorf("tiers: %q is not a tier's name (a short lowercase word, not a model's)", name)
		case strings.TrimSpace(t.Model) == "":
			return nil, fmt.Errorf("tiers: %s names no model", name)
		case !efforts[t.Effort]:
			return nil, fmt.Errorf("tiers: %s: effort %q is not one of low, medium, high, xhigh, max", name, t.Effort)
		}
	}
	return s, nil
}

// Resolve reads a name given where a model is named. A tier's name gives
// its model, its effort and the name; anything else is a model's name
// and is given back as it is, with no effort and no tier.
func (s Set) Resolve(name string) (model, effort, tier string) {
	if t, ok := s[name]; ok {
		return t.Model, t.Effort, name
	}
	return name, "", ""
}

// Known says why a name is no tier of the set, or nil where it is one.
func (s Set) Known(name string) error {
	if _, ok := s[name]; ok {
		return nil
	}
	if len(s) == 0 {
		return fmt.Errorf("no tier %s: the installation names no tiers", name)
	}
	return fmt.Errorf("no tier %s; the installation's are: %s", name, strings.Join(s.Names(), ", "))
}

// Answered is the tier a run or session on that model at that effort is
// of: the one asked, where it fits, else the first by name that does, else
// None. An effort unknown or unsaid fits only a tier that says none.
func (s Set) Answered(model, effort, asked string) string {
	if len(s) == 0 || model == "" {
		return ""
	}
	if effort == "unknown" {
		effort = ""
	}
	fits := func(t Tier) bool { return SameModel(t.Model, model) && t.Effort == effort }
	if t, ok := s[asked]; ok && fits(t) {
		return asked
	}
	for _, n := range s.Names() {
		if fits(s[n]) {
			return n
		}
	}
	return None
}

// Names are the tiers' names, sorted.
func (s Set) Names() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// SameModel says two names are of one model: the same, or one the other
// with a date of eight digits after it; what stands in brackets after a
// name (a context window) is left out.
func SameModel(a, b string) bool {
	plain := func(m string) string {
		if i := strings.IndexByte(m, '['); i >= 0 {
			m = m[:i]
		}
		return strings.TrimSpace(m)
	}
	a, b = plain(a), plain(b)
	switch {
	case a == "" || b == "":
		return false
	case a == b:
		return true
	}
	return (strings.HasPrefix(a, b) && dated.MatchString(a[len(b):])) || (strings.HasPrefix(b, a) && dated.MatchString(b[len(a):]))
}
