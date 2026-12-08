package limits

import (
	"sort"
	"strings"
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
	// Model: of a diversion, the model whose requests go to To.
	Model string
}

// AgentHold is an account held for named agents from a time
// (model.account.agents); Release ends it for them.
type AgentHold struct {
	At      time.Time
	Account string
	Agents  []string
	Release bool
}

// Aside is one model's requests going out on another account than the one
// held from a time (model.account.for); To equal to Held ends it.
type Aside struct {
	At    time.Time
	Model string
	To    string
	Held  string
}

// Attributor says which account a record without one went out on, for
// the meter's records from before they said it: an account held for its
// agent by name, else its session's live binding (or where it diverted
// that model), else the account its model was sent to aside, else the
// account held.
type Attributor struct {
	held []Held
	sess map[string][]Held
	// diverts: a session's requests of one model sent elsewhere, by
	// session and model; To back on the session's own account ends it.
	diverts map[string][]Held
	holds   []Held
	agents  []AgentHold
	asides  map[string][]Held
}

// NewAttributor orders the changes.
func NewAttributor(held []Held, bindings []Binding, agents []AgentHold, asides []Aside) *Attributor {
	a := &Attributor{held: append([]Held(nil), held...), sess: map[string][]Held{}, diverts: map[string][]Held{}, asides: map[string][]Held{},
		agents: append([]AgentHold(nil), agents...)}
	sort.SliceStable(a.held, func(i, j int) bool { return a.held[i].At.Before(a.held[j].At) })
	sort.SliceStable(a.agents, func(i, j int) bool { return a.agents[i].At.Before(a.agents[j].At) })
	sort.SliceStable(asides, func(i, j int) bool { return asides[i].At.Before(asides[j].At) })
	for _, s := range asides {
		to := s.To
		if to == s.Held {
			to = ""
		}
		a.asides[s.Model] = append(a.asides[s.Model], Held{s.At, to})
	}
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
		case "diverted":
			if b.Session != "" && b.Model != "" {
				k := b.Session + "\x00" + b.Model
				a.diverts[k] = append(a.diverts[k], Held{b.At, b.To})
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

// agentAt is the account held at t for the agent by its name or the first
// part of it (a trial's agents are trial/TRIAL/NAME).
func (a *Attributor) agentAt(t time.Time, agent string) string {
	named := map[string]string{}
	for _, h := range a.agents {
		if h.At.After(t) {
			break
		}
		for _, n := range h.Agents {
			if h.Release {
				delete(named, n)
			} else {
				named[n] = h.Account
			}
		}
	}
	for n := agent; n != ""; {
		if acc, ok := named[n]; ok {
			return acc
		}
		i := strings.LastIndexByte(n, '/')
		if i < 0 {
			break
		}
		n = n[:i]
	}
	return ""
}

// Account is the account a record of this agent's, of this model and these
// sessions, at t went out on.
func (a *Attributor) Account(t time.Time, agent, model string, sessions []string) string {
	if acc := a.agentAt(t, agent); acc != "" {
		return acc
	}
	for _, s := range sessions {
		b, ok := at(a.sess[s], t)
		if !ok || b.Account == "" {
			continue
		}
		// A diversion of the model since the binding was made or moved.
		if d, ok := at(a.diverts[s+"\x00"+model], t); ok && d.At.After(b.At) && d.Account != "" {
			b = d
		}
		if h, ok := at(a.holds, t); ok && h.At.After(b.At) {
			return h.Account
		}
		return b.Account
	}
	h, _ := at(a.held, t)
	// A model sent aside stays aside until it comes back or the account
	// held changes.
	if m, ok := at(a.asides[model], t); ok && m.Account != "" && !h.At.After(m.At) {
		return m.Account
	}
	return h.Account
}
