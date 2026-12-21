// Package modeltier is the installation's named tiers of model and
// effort (ADR 0106): check, scoped, work and hard, each a
// model and an effort, so that a model changes in one line of the values.
// Wherever a model is named, a tier's name may stand instead.
package modeltier

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"carman/internal/harness"
)

// Tier is one tier: the model its work runs on, the effort its harness
// is started with (empty: the harness's own), and the harness (ADR 0148,
// decision 1): claude where it names none. Else names the tier that takes
// its work when its provider refuses (decision 12, slice C8): a tier of
// the set on another harness, written in the installation's definition
// and the owner's word for that tier; none where empty.
type Tier struct {
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	Harness string `json:"harness,omitempty"`
	Split   *Split `json:"split,omitempty"`
	Else    string `json:"else,omitempty"`
}

// Set is the installation's tiers by name.
type Set map[string]Tier

// None is what a record says of a run or session that no tier's model and
// effort describe.
const None = "none"

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	dated  = regexp.MustCompile(`^-[0-9]{8}$`)
)

// Parse reads the tiers as the chart gives them (AGENT_TIERS,
// DISPATCHER_TIERS): a JSON object of name to {model, effort, harness,
// else, split}. Empty is no tiers. A tier's name starts with no vendor's model
// prefix, its effort is one its harness takes, and its else is another
// tier of the set, on another harness.
func Parse(raw string) (Set, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var s Set
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("tiers: %w", err)
	}
	for name, t := range s {
		if !nameRe.MatchString(name) || modelPrefixed(name) {
			return nil, fmt.Errorf("tiers: %q is not a tier's name (a short lowercase word, not a model's: none of %s first)", name, strings.Join(harness.ModelPrefixes, ", "))
		}
		k, err := harness.Of(t.Harness)
		if err != nil {
			return nil, fmt.Errorf("tiers: %s: %v", name, err)
		}
		switch {
		case strings.TrimSpace(t.Model) == "":
			return nil, fmt.Errorf("tiers: %s names no model", name)
		case !k.TakesEffort(t.Effort):
			return nil, fmt.Errorf("tiers: %s: effort %q is not one the %s harness takes: %s", name, t.Effort, k, strings.Join(harness.Efforts[k], ", "))
		}
		t.Harness = string(k)
		s[name] = t
	}
	for name, t := range s {
		if p := t.Split; p != nil {
			if _, ok := s[p.Tier]; !ok || p.Tier == name || !(p.Share > 0 && p.Share < 1) {
				return nil, fmt.Errorf("tiers: %s: split needs another tier of the installation and a share strictly between 0 and 1", name)
			}
		}
		if t.Else == "" {
			continue
		}
		e, ok := s[t.Else]
		switch {
		case !ok:
			return nil, fmt.Errorf("tiers: %s: else %q is no tier of the installation's", name, t.Else)
		case e.Harness == t.Harness:
			return nil, fmt.Errorf("tiers: %s: else %s is on the %s harness too; the tier that takes its work when its provider refuses is on the other", name, t.Else, t.Harness)
		}
	}
	return s, nil
}

// Else is the tier that takes a tier's work when its provider refuses
// (ADR 0148, decision 12): "" where it names none, or name is no tier.
func (s Set) Else(name string) string { return s[name].Else }

func modelPrefixed(name string) bool {
	for _, p := range harness.ModelPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Harness is the harness a name given where a model is named runs on: its
// tier's, where it is a tier's name; the first harness for a model named
// directly (decision 1), and for nothing named.
func (s Set) Harness(name string) harness.Kind {
	if t, ok := s[name]; ok && t.Harness != "" {
		return harness.Kind(t.Harness)
	}
	return harness.Claude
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
