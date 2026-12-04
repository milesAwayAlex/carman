package meter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// realHeaders are an answer's headers of an account with room, as the API
// sends them, with resets still to come.
func realHeaders(h http.Header) {
	h.Set("Anthropic-Ratelimit-Unified-Status", "allowed")
	h.Set("Anthropic-Ratelimit-Unified-Representative-Claim", "five_hour")
	h.Set("Anthropic-Ratelimit-Unified-Reset", itoa(time.Now().Add(3*time.Hour).Unix()))
	h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.3")
	h.Set("Anthropic-Ratelimit-Unified-5h-Reset", itoa(time.Now().Add(3*time.Hour).Unix()))
	h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
	h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.48")
	h.Set("Anthropic-Ratelimit-Unified-7d-Reset", itoa(time.Now().Add(48*time.Hour).Unix()))
	h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
	h.Set("Anthropic-Ratelimit-Unified-7d_oi-Utilization", "0.44")
	h.Set("Anthropic-Ratelimit-Unified-7d_oi-Reset", itoa(time.Now().Add(48*time.Hour).Unix()))
	h.Set("Anthropic-Ratelimit-Unified-7d_oi-Status", "allowed")
	h.Set("Anthropic-Ratelimit-Unified-Overage-Status", "rejected")
	h.Set("Anthropic-Ratelimit-Unified-Overage-Disabled-Reason", "org_level_disabled")
	h.Set("Request-Id", "req_1")
	h.Set("Content-Type", "application/json")
}

// TestR10WhatAProofForges: the standing each phase puts on an answer. The
// shared windows stay as the answer had them; the model's own window, the
// answer's status, the limit it names and what it says of usage credits
// are the phase's; nothing that is no header of the standing is touched;
// and a value given with the proof stands in place of the phase's own.
func TestR10WhatAProofForges(t *testing.T) {
	now := time.Now()
	for phase, want := range map[string]map[string]string{
		ProofPast:     {"status": "rejected", "representative-claim": "seven_day_overage_included", "7d_oi-utilization": "1", "7d_oi-status": "rejected", "overage-status": "allowed", "overage-disabled-reason": ""},
		ProofWithheld: {"status": "allowed", "representative-claim": "seven_day", "7d_oi-utilization": "0.99", "7d_oi-status": "allowed", "overage-status": "allowed", "overage-disabled-reason": ""},
		ProofOther:    {"status": "allowed", "representative-claim": "five_hour", "7d_oi-utilization": "0.6", "7d_oi-status": "allowed", "overage-status": "rejected", "overage-disabled-reason": "org_level_disabled"},
	} {
		h := http.Header{}
		realHeaders(h)
		was := h.Clone()
		forge(h, phase, now)
		for name, value := range want {
			if got := h.Get(unified + name); got != value {
				t.Errorf("%s: %s is %q, want %q", phase, name, got, value)
			}
		}
		for _, kept := range []string{"5h-utilization", "5h-reset", "5h-status", "7d-utilization", "7d-reset", "7d-status"} {
			if h.Get(unified+kept) != was.Get(unified+kept) {
				t.Errorf("%s: %s changed to %q", phase, kept, h.Get(unified+kept))
			}
		}
		if h.Get("Request-Id") != "req_1" || h.Get("Content-Type") != "application/json" {
			t.Errorf("%s: a header that is none of the standing's changed: %v", phase, h)
		}
		li, _ := ReadHeaders(h)
		refused, _ := Classify(200, li, true, now)
		if (phase == ProofPast) != (len(refused) == 1 && refused[0].Over && refused[0].Own) {
			t.Errorf("%s: read as %+v", phase, refused)
		}
	}
	// The withheld phase is the past one as withhold passes it on.
	past, withheld := http.Header{}, http.Header{}
	realHeaders(past)
	realHeaders(withheld)
	forge(past, ProofPast, now)
	withhold(past)
	forge(withheld, ProofWithheld, now)
	for _, name := range []string{"status", "representative-claim", "reset", "7d_oi-status", "7d_oi-utilization", "overage-status"} {
		if past.Get(unified+name) != withheld.Get(unified+name) {
			t.Errorf("%s: the past standing withheld says %q, the withheld phase %q", name, past.Get(unified+name), withheld.Get(unified+name))
		}
	}
}

// TestR10AProofIsForOneSessionAndLapses: nothing is forged unless a proof
// is armed, and then only for the session it names, from a pod of an
// agent it names, on an answer (2xx) to a request of its main thread.
// Another session, another agent's pod claiming that session's id, a
// subagent's request and a refusal are left as the API sent them. It
// lapses an hour after it was armed, whatever it says of itself, and a
// proof with no session, no agent or no phase of the three is not taken.
// Each answer changed is told, with what the API had said.
func manySet(n int) map[string]string {
	m := map[string]string{}
	for i := range n {
		m["x-"+strconv.Itoa(i)] = "1"
	}
	return m
}

func TestR10AProofIsForOneSessionAndLapses(t *testing.T) {
	now := time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)
	var told []ProofAct
	p := &Proofs{Now: func() time.Time { return now }, Told: func(a ProofAct) { told = append(told, a) }}
	answer := func(session, agent, class string, status int) (http.Header, bool) {
		h := http.Header{}
		realHeaders(h)
		return h, p.Forge(session, agent, class, "b", "claude-fable-5-2", status, h)
	}
	if _, did := answer("proof", "platform", "main", 200); did {
		t.Fatal("forged with nothing armed")
	}
	var none *Proofs
	if none.Forge("proof", "platform", "main", "b", "m", 200, http.Header{}) {
		t.Fatal("forged with no switch at all")
	}
	for name, bad := range map[string]*Proof{
		"no session":     {Phase: ProofPast, Agents: []string{"platform"}, Armed: now, Until: now.Add(time.Hour)},
		"no agent":       {Session: "proof", Phase: ProofPast, Armed: now, Until: now.Add(time.Hour)},
		"no phase":       {Session: "proof", Phase: "everything", Agents: []string{"platform"}, Armed: now, Until: now.Add(time.Hour)},
		"over":           {Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now.Add(-2 * time.Hour), Until: now.Add(time.Hour)},
		"over, said":     {Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now.Add(-61 * time.Minute), Until: now.Add(time.Hour)},
		"ahead":          {Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now.Add(10 * time.Hour), Until: now.Add(11 * time.Hour)},
		"a minute ahead": {Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now.Add(time.Minute), Until: now.Add(61 * time.Minute)},
		"many set":       {Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now, Until: now.Add(time.Hour), Set: manySet(MostProofSet + 1)},
	} {
		p.Arm(bad)
		if _, armed := p.Armed(); armed {
			t.Errorf("%s: armed", name)
		}
	}
	p.Arm(&Proof{Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now, Until: now.Add(24 * time.Hour)})
	if armed, ok := p.Armed(); !ok || !armed.Until.Equal(now.Add(time.Hour)) {
		t.Fatalf("armed for a day: %+v, %v", armed, ok)
	}
	h, did := answer("proof", "platform", "main", 200)
	if !did || h.Get(unified+"status") != "rejected" || len(told) != 1 || told[0].Was["status"] != "allowed" || told[0].Sent["status"] != "rejected" || told[0].Phase != ProofPast || told[0].Session != "proof" {
		t.Fatalf("the session's main answer: %v, %+v", h, told)
	}
	if h, did := answer("proof", "platform", "", 200); !did || h.Get(unified+"7d_oi-status") != "rejected" {
		t.Errorf("an answer whose request says no class: %v", did)
	}
	for name, c := range map[string]struct {
		session, agent, class string
		status                int
	}{
		"another session":      {"other", "platform", "main", 200},
		"another agent's pod":  {"proof", "desk", "main", 200},
		"a subagent's request": {"proof", "platform", "subagent", 200},
		"a compaction":         {"proof", "platform", "compaction", 200},
		"a refusal":            {"proof", "platform", "main", 429},
		"no session":           {"", "platform", "main", 200},
	} {
		if h, did := answer(c.session, c.agent, c.class, c.status); did || h.Get(unified+"status") != "allowed" || h.Get(unified+"overage-status") != "rejected" {
			t.Errorf("%s: forged", name)
		}
	}
	// A value given with the proof, and one taken off.
	p.Arm(&Proof{Session: "proof", Phase: ProofOther, Agents: []string{"platform"}, Armed: now, Until: now.Add(time.Hour),
		Set: map[string]string{"7d_oi-utilization": "0.2", "overage-disabled-reason": "", "x: y": "no", "status": "allowed\r\nX-Other: 1"}})
	h, _ = answer("proof", "platform", "main", 200)
	if h.Get(unified+"7d_oi-utilization") != "0.2" || h.Get(unified+"overage-disabled-reason") != "" || h.Get(unified+"status") != "allowed" || h.Get("X-Other") != "" {
		t.Errorf("values given with the proof: %v", h)
	}
	// An hour on, and when told there is none.
	now = now.Add(time.Hour)
	if _, did := answer("proof", "platform", "main", 200); did {
		t.Error("forged an hour after it was armed")
	}
	now = now.Add(-30 * time.Minute)
	p.Arm(&Proof{Session: "proof", Phase: ProofPast, Agents: []string{"platform"}, Armed: now, Until: now.Add(time.Hour)})
	p.Arm(nil)
	if _, did := answer("proof", "platform", "main", 200); did {
		t.Error("forged after it was undone")
	}
}

// TestR10AProofThroughTheMeter: through the meter. The named session's
// caller is shown the forged standing; another session's caller, at the
// same moment, what the API sent; and the meter's own reading of the
// named session's answer, and what the accounts know, are what the API
// said, not what was forged.
func TestR10AProofThroughTheMeter(t *testing.T) {
	accounts := twoHeld(t, "b")
	var mu sync.Mutex
	var told []ProofAct
	proofs := &Proofs{Told: func(a ProofAct) { mu.Lock(); told = append(told, a); mu.Unlock() }}
	p, _ := meterOf(t, accounts, nil, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		realHeaders(w.Header())
		io.WriteString(w, `{"id":"m","model":"claude-fable-5-2","content":[],"usage":{"input_tokens":7,"output_tokens":3}}`)
	})
	p.Proofs = proofs
	observer := &Observer{Every: time.Nanosecond}
	p.Observer = observer
	front := httptest.NewServer(p)
	defer front.Close()
	ask := func(session string) http.Header {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, front.URL+"/v1/messages?beta=true", strings.NewReader(aMessage))
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		req.Header.Set("X-Claude-Code-Session-Id", session)
		req.Header.Set("X-Claude-Code-Request-Class", "main")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.Header
	}
	if h := ask("proof"); h.Get(unified+"status") != "allowed" {
		t.Fatalf("with nothing armed: %v", h)
	}
	proofs.Arm(&Proof{Session: "proof", Phase: ProofPast, Agents: []string{"desk"}, Armed: time.Now(), Until: time.Now().Add(time.Hour)})
	observer.Take()
	h := ask("proof")
	if h.Get(unified+"status") != "rejected" || h.Get(unified+"representative-claim") != "seven_day_overage_included" || h.Get(unified+"overage-status") != "allowed" || h.Get(unified+"5h-utilization") != "0.3" {
		t.Errorf("the named session's caller was shown: %v", h)
	}
	if h := ask("another"); h.Get(unified+"status") != "allowed" || h.Get(unified+"overage-status") != "rejected" {
		t.Errorf("another session's caller was shown: %v", h)
	}
	for _, rd := range observer.Take() {
		if rd.Info.Status != "allowed" || rd.Over || rd.Info.Windows["seven_day_overage_included"].Utilization != 0.44 {
			t.Errorf("the meter's own reading is the forged one: %+v", rd)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0].Session != "proof" || told[0].Account != "b" || told[0].Was["status"] != "allowed" {
		t.Errorf("told: %+v", told)
	}
}
