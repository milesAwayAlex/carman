package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/meter"
)

// The proof switch (ADR 0088), as the dispatcher tells it to the meter:
// armed and undone by a word here, with no deploy, as a hold is told. The
// owner, and a session of an agent the installation names for it
// (ProofAgents), may arm it, for one session of such an agent, for an
// hour at most. With no agent named it cannot be armed at all.

// ProofRequest arms the switch for a session, in a phase, or undoes it.
type ProofRequest struct {
	Session string            `json:"session,omitempty"`
	Phase   string            `json:"phase"` // past, other, withheld; off
	Set     map[string]string `json:"set,omitempty"`
}

// ProofNow is what is armed, and by whom.
type ProofNow struct {
	Armed *meter.Proof `json:"armed,omitempty"`
	By    string       `json:"by,omitempty"`
}

// proofNow is the proof the log names as armed now, if one is: the latest
// word, unless it undid it or its time has passed.
func (s *Server) proofNow(r *http.Request) (ProofNow, error) {
	last, err := s.Store.Last(r.Context(), meter.TypeModelProof, 1)
	if err != nil || len(last) == 0 {
		return ProofNow{}, err
	}
	var p meter.Proof
	if json.Unmarshal(last[len(last)-1].Data, &p) != nil || p.Session == "" || p.Phase == "off" {
		return ProofNow{}, nil
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if !now.Before(p.Until) || p.Until.Sub(p.Armed) > meter.ProofLife {
		return ProofNow{}, nil
	}
	return ProofNow{Armed: &p, By: last[len(last)-1].Source}, nil
}

func (s *Server) mayProve(r *http.Request) bool {
	c := callerOf(r)
	return c.Owner || (c.Agent != "" && c.Pod != "" && slices.Contains(s.ProofAgents, c.Agent))
}

func (s *Server) proofShown(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	if !s.mayProve(r) {
		return nil, fmt.Errorf("%w: the proof switch is the owner's, and the agents' the installation names for it (%s)", errForbidden, orNoAgents(s.ProofAgents))
	}
	return s.proofNow(r)
}

func (s *Server) proofArm(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	c := callerOf(r)
	if !s.mayProve(r) {
		return nil, fmt.Errorf("%w: the proof switch is armed by the owner, and by the agents the installation names for it (egress.model.accounts.proofAgents: %s); %s is none of them",
			errForbidden, orNoAgents(s.ProofAgents), c)
	}
	var req ProofRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	p := meter.Proof{Session: req.Session, Phase: req.Phase, Agents: slices.Clone(s.ProofAgents), Armed: now, Until: now.Add(meter.ProofLife), Set: req.Set}
	switch req.Phase {
	case "off":
		p = meter.Proof{Phase: "off", Armed: now, Until: now}
	case meter.ProofPast, meter.ProofOther, meter.ProofWithheld:
		if len(s.ProofAgents) == 0 {
			return nil, fmt.Errorf("%w: the installation names no agent whose session the proof switch may be armed for (egress.model.accounts.proofAgents)", errBadRequest)
		}
		if s.Messages == nil {
			return nil, fmt.Errorf("%w: no sessions are known here", errBadRequest)
		}
		x, ok, err := s.Messages.Store.GetSession(r.Context(), req.Session)
		if err != nil {
			return nil, err
		}
		if !ok || !slices.Contains(s.ProofAgents, x.Agent) {
			return nil, fmt.Errorf("%w: the proof switch is armed for a session of %s, by its whole id; %q is none", errBadRequest, orNoAgents(s.ProofAgents), req.Session)
		}
		for name := range req.Set {
			if _, isWindow := meter.StandingHeader(name); !isWindow {
				return nil, fmt.Errorf("%w: %q is no header of the standing (what follows anthropic-ratelimit-unified-)", errBadRequest, name)
			}
		}
	default:
		return nil, fmt.Errorf("%w: a proof's phase is past, other or withheld, or off", errBadRequest)
	}
	data, _ := json.Marshal(p)
	by := "owner"
	if !c.Owner {
		by = "agent/" + c.Agent
	}
	if err := s.Store.Emit(r.Context(), dispatch.Event{ID: meter.TypeModelProof + "/" + now.Format(time.RFC3339Nano),
		Type: meter.TypeModelProof, Source: by, Subject: p.Session, Time: now, Data: data}); err != nil {
		return nil, err
	}
	return s.proofNow(r)
}
