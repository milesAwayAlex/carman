package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch/harnessvet"
)

// WarmAgent is the warm job's name to the dispatcher (its pod's AGENT_NAME,
// which the chart sets): only its pods report what the channel says and
// what they built (ADR new-harness-vetting).
const WarmAgent = "agent-warm"

// HarnessView is the harness's versions as the installation takes them.
type HarnessView struct {
	harnessvet.State
	Promoted    string    `json:"promoted_version,omitempty"`
	Behind      string    `json:"behind,omitempty"`
	BehindAfter string    `json:"behind_after"`
	Agent       string    `json:"agent"`
	Rows        []string  `json:"rows"`
	Now         time.Time `json:"now"`
}

// HarnessDecision is the owner's promote or hold.
type HarnessDecision struct {
	Action  string `json:"action"`
	Version string `json:"version"`
	Why     string `json:"why"`
}

func (s *Server) harnessService() (*harnessvet.Service, error) {
	if s.Harness == nil {
		return nil, fmt.Errorf("%w: %v", errBadRequest, harnessvet.ErrOff)
	}
	return s.Harness, nil
}

func (s *Server) harnessShown(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.harnessService()
	if err != nil {
		return nil, err
	}
	st, err := svc.State(r.Context())
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	v := HarnessView{State: st, Promoted: st.PromotedVersion(), BehindAfter: svc.Config.BehindAfter, Agent: svc.Config.Agent, Rows: svc.Config.Rows, Now: now}
	if !st.BehindSince.IsZero() {
		v.Behind = now.Sub(st.BehindSince).Round(time.Minute).String()
	}
	return v, nil
}

// harnessReported is a warm run's report, from the warm job's pod alone.
func (s *Server) harnessReported(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.harnessService()
	if err != nil {
		return nil, err
	}
	c := callerOf(r)
	if role != RoleAgent || c.Agent != WarmAgent || c.Pod == "" {
		return nil, fmt.Errorf("%w: what the channel says and what was built is reported by the warm job's pod alone, by its own token for the dispatcher", errForbidden)
	}
	var rep harnessvet.Report
	if err := decode(r, &rep); err != nil {
		return nil, err
	}
	a, err := svc.Reported(r.Context(), rep)
	return a, harnessErr(err)
}

// harnessPromotion is what the warm job asks before it builds.
func (s *Server) harnessPromotion(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.harnessService()
	if err != nil {
		return nil, err
	}
	b, err := svc.Promotion(r.Context())
	return harnessvet.Answer{Promoted: b}, err
}

// harnessVetted is a verdict, from a pod of the vetting task's own
// session alone (its labels name the session).
func (s *Server) harnessVetted(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.harnessService()
	if err != nil {
		return nil, err
	}
	c := callerOf(r)
	session := c.PodSession
	if session == "" {
		session = c.Session
	}
	if role != RoleAgent || c.Pod == "" || session == "" {
		return nil, fmt.Errorf("%w: a verdict is given by a pod of the vetting task's own session, by its own token for the dispatcher", errForbidden)
	}
	var g harnessvet.Given
	if err := decode(r, &g); err != nil {
		return nil, err
	}
	v, err := svc.Vetted(r.Context(), session, g)
	return v, harnessErr(err)
}

// harnessDecided is the owner's promote or hold, by his own token.
func (s *Server) harnessDecided(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.harnessService()
	if err != nil {
		return nil, err
	}
	if c := callerOf(r); !c.Owner {
		return nil, fmt.Errorf("%w: only the owner promotes or holds a version of the harness by hand", errForbidden)
	}
	var req HarnessDecision
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	var d harnessvet.Decision
	switch req.Action {
	case "promote":
		d, err = svc.Promote(r.Context(), req.Version, req.Why)
	case "hold":
		d, err = svc.Hold(r.Context(), req.Version, req.Why)
	default:
		return nil, fmt.Errorf("%w: the action is promote or hold, not %q", errBadRequest, req.Action)
	}
	return d, harnessErr(err)
}

func harnessErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, harnessvet.ErrForbidden):
		return fmt.Errorf("%w: %v", errForbidden, err)
	case errors.Is(err, harnessvet.ErrInvalid):
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return err
}
