package meter

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The proof switch (ADR 0088). Whether withholding a rejected standing
// keeps a harness from switching a session to another model cannot be
// shown behind a relay: the harness's gate about usage credits runs only
// on a direct connection with a real account. So the meter can be told,
// by the owner or an agent that may tell it which account to hold, to
// forge the standing on the answers of ONE named session, which a person
// then watches. It is the only place the meter says of an account what
// the API did not, and it is bounded: one session at a time, a session of
// an agent named to it and no other, for an hour at most, on answers
// (2xx) of its main thread only; every answer it changes is told; and
// with nothing armed, which is how it starts, it does nothing.

// The phases of a proof.
const (
	// ProofPast: as an account says that is past a model's included
	// allowance and answered on usage credits.
	ProofPast = "past"
	// ProofOther: as an account says that has room in every window and
	// usage credits off.
	ProofOther = "other"
	// ProofWithheld: the standing of ProofPast as the meter passes it on
	// to a session that leaves the account (withhold.go).
	ProofWithheld = "withheld"
)

// The events of it in the dispatcher's log: a proof armed or undone (the
// subject its session, the data a Proof; phase "off" undoes), and each
// answer changed (a ProofAct).
const (
	TypeModelProof    = "model.proof"
	TypeModelProofAct = "model.proof.act"
)

// StandingPrefix is what every header of the standing begins with.
const StandingPrefix = unified

// StandingHeader says a name is one a header of the standing may have
// after the common beginning: lower-case letters, digits, "-" and "_".
func StandingHeader(name string) (string, bool) {
	if name == "" || len(name) > 64 {
		return "", false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '-' && c != '_' {
			return "", false
		}
	}
	return name, true
}

// StandingValue says a value is one such a header may be given: printable
// ASCII and short (empty takes the header away).
func StandingValue(v string) bool {
	for _, c := range v {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return len(v) <= 128
}

// MostProofSet is how many headers a proof may set by hand.
const MostProofSet = 16

// ProofLife is the longest a proof stays armed.
const ProofLife = time.Hour

// Proof is what is armed: the session, the phase, and until when.
type Proof struct {
	Session string `json:"session"`
	Phase   string `json:"phase"`
	// Agents are the agents whose pod the session may be of.
	Agents []string  `json:"agents,omitempty"`
	Armed  time.Time `json:"armed"`
	Until  time.Time `json:"until"`
	// Set gives headers of the standing other values than the phase's
	// own, by their name after "anthropic-ratelimit-unified-": for trying
	// which of them the harness's gate reads. No other header can be set.
	Set map[string]string `json:"set,omitempty"`
}

// ProofAct is one answer changed.
type ProofAct struct {
	Session string            `json:"session"`
	Agent   string            `json:"agent"`
	Phase   string            `json:"phase"`
	Account string            `json:"account,omitempty"`
	Model   string            `json:"model,omitempty"`
	Was     map[string]string `json:"was"` // the standing the API sent
	Sent    map[string]string `json:"sent"`
	At      time.Time         `json:"at"`
}

// Proofs holds the proof that is armed, if one is.
type Proofs struct {
	Now  func() time.Time
	Told func(ProofAct)

	mu    sync.Mutex
	armed *Proof
}

func (p *Proofs) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Arm takes the proof the dispatcher's log names, or none. One that names
// no session or no agent, a phase that is none of the three, more headers
// to set than MostProofSet, or a time it was armed that is ahead of the
// clock, is not taken; a life of more than an hour is held to the hour.
func (p *Proofs) Arm(want *Proof) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = nil
	if want == nil || want.Session == "" || len(want.Agents) == 0 || len(want.Set) > MostProofSet || !slices.Contains([]string{ProofPast, ProofOther, ProofWithheld}, want.Phase) {
		return
	}
	c := *want
	if c.Armed.IsZero() || c.Until.Sub(c.Armed) > ProofLife {
		c.Until = c.Armed.Add(ProofLife)
	}
	// The hour is counted on this clock: a word armed ahead of it is not
	// taken (it would be armed past its hour), nor one whose hour is over.
	if now := p.now(); c.Armed.After(now) || !now.Before(c.Until) {
		return
	}
	p.armed = &c
}

// Armed is the proof that is armed now, if one is.
func (p *Proofs) Armed() (Proof, bool) {
	if p == nil {
		return Proof{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.armed == nil || !p.now().Before(p.armed.Until) {
		p.armed = nil
		return Proof{}, false
	}
	return *p.armed, true
}

// Forge changes the standing an answer's headers carry, if the answer is
// to the session a proof is armed for: an answer (2xx) to a request of
// its main thread (class main, or none said), from a pod of an agent the
// proof names. It says whether it did.
func (p *Proofs) Forge(session, agent, class, account, model string, status int, h http.Header) bool {
	armed, ok := p.Armed()
	if !ok || session == "" || session != armed.Session || status/100 != 2 || (class != "" && class != "main") || !slices.Contains(armed.Agents, agent) {
		return false
	}
	now := p.now()
	was := proofStanding(h)
	forge(h, armed.Phase, now)
	for name, value := range armed.Set {
		if _, ok := StandingHeader(name); !ok || !StandingValue(value) {
			continue
		}
		if value == "" {
			h.Del(unified + name)
		} else {
			h.Set(unified+name, value)
		}
	}
	if p.Told != nil {
		p.Told(ProofAct{Session: session, Agent: agent, Phase: armed.Phase, Account: account, Model: model, Was: was, Sent: proofStanding(h), At: now})
	}
	return true
}

// proofStanding is the standing an answer's headers carry, by each header's
// name after the common beginning.
func proofStanding(h http.Header) map[string]string {
	out := map[string]string{}
	for name, vs := range h {
		if short, ok := strings.CutPrefix(strings.ToLower(name), unified); ok && len(vs) > 0 {
			out[short] = vs[0]
		}
	}
	return out
}

// forge sets the standing of a phase. The shared windows (5h, 7d) are
// kept as the answer had them; every other header of the standing is
// taken off and set anew.
func forge(h http.Header, phase string, now time.Time) {
	keep := map[string]bool{}
	for _, w := range []string{"5h", "7d"} {
		for _, part := range []string{"utilization", "reset", "status"} {
			keep[w+"-"+part] = true
		}
	}
	weekReset := strings.TrimSpace(h.Get(unified + "7d-reset"))
	fiveReset := strings.TrimSpace(h.Get(unified + "5h-reset"))
	for name := range h {
		if short, ok := strings.CutPrefix(strings.ToLower(name), unified); ok && !keep[short] {
			h.Del(name)
		}
	}
	// The windows kept say allowed: the proof is of the model's own limit.
	for _, w := range []string{"5h", "7d"} {
		if h.Get(unified+w+"-status") != "" {
			h.Set(unified+w+"-status", "allowed")
			if u, err := strconv.ParseFloat(strings.TrimSpace(h.Get(unified+w+"-utilization")), 64); err == nil && u >= 1 {
				h.Set(unified+w+"-utilization", "0.5")
			}
		}
	}
	own := weekReset
	if own == "" {
		own = strconv.FormatInt(now.Add(20*time.Hour).Unix(), 10)
	}
	set := func(name, value string) { h.Set(unified+name, value) }
	// The window an answer that is not past any limit names: the
	// five-hour one where the answer has it, else the week.
	open := func() {
		switch {
		case fiveReset != "":
			set("representative-claim", "five_hour")
			set("reset", fiveReset)
		case weekReset != "":
			set("representative-claim", "seven_day")
			set("reset", weekReset)
		}
	}
	set("7d_oi-reset", own)
	switch phase {
	case ProofPast, ProofWithheld:
		set("status", "rejected")
		set("representative-claim", "seven_day_overage_included")
		set("reset", own)
		set("7d_oi-utilization", "1")
		set("7d_oi-status", "rejected")
		set("overage-status", "allowed")
		if phase == ProofWithheld {
			// The same, as the meter passes it on to a session that leaves.
			withhold(h)
		}
	case ProofOther:
		set("status", "allowed")
		set("7d_oi-utilization", "0.6")
		set("7d_oi-status", "allowed")
		set("overage-status", "rejected")
		set("overage-disabled-reason", "org_level_disabled")
		open()
	}
}
