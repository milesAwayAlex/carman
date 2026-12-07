package limits

import (
	"sort"
	"time"
)

// Held is the account held for everybody from a time (model.account).
type Held struct {
	At      time.Time
	Account string
}

// Binding is a live change of a session's account (model.binding):
// placed or moved to To, lapsed, or every binding held on To.
type Binding struct {
	At      time.Time
	Kind    string
	Session string
	To      string
}

// Attributor says which account a record without one went out on, for
// the meter's records from before they said it: the session's live
// binding where there was one, else the account held.
type Attributor struct {
	held  []Held
	sess  map[string][]Held
	holds []Held
}

// NewAttributor orders the changes.
func NewAttributor(held []Held, bindings []Binding) *Attributor {
	a := &Attributor{held: append([]Held(nil), held...), sess: map[string][]Held{}}
	sort.SliceStable(a.held, func(i, j int) bool { return a.held[i].At.Before(a.held[j].At) })
	sort.SliceStable(bindings, func(i, j int) bool { return bindings[i].At.Before(bindings[j].At) })
	for _, b := range bindings {
		switch b.Kind {
		case "placed", "moved":
			if b.Session != "" {
				a.sess[b.Session] = append(a.sess[b.Session], Held{b.At, b.To})
			}
		case "lapsed":
			if b.Session != "" {
				a.sess[b.Session] = append(a.sess[b.Session], Held{b.At, ""})
			}
		case "held":
			a.holds = append(a.holds, Held{b.At, b.To})
		}
	}
	return a
}

func at(l []Held, t time.Time) (Held, bool) {
	i := sort.Search(len(l), func(i int) bool { return l[i].At.After(t) })
	if i == 0 {
		return Held{}, false
	}
	return l[i-1], true
}

// Account is the account a record of these sessions at t went out on.
func (a *Attributor) Account(t time.Time, sessions []string) string {
	for _, s := range sessions {
		b, ok := at(a.sess[s], t)
		if !ok || b.Account == "" {
			continue
		}
		if h, ok := at(a.holds, t); ok && h.At.After(b.At) {
			return h.Account
		}
		return b.Account
	}
	h, _ := at(a.held, t)
	return h.Account
}
