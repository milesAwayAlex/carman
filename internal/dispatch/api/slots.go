package api

import (
	"errors"
	"fmt"
	"net/http"

	"carman/internal/dispatch"
	"carman/internal/dispatch/slots"
)

// The node's build slots (ADR new-build-slots): an agent's pod, by its own
// token, asks for a slot, asks again while it waits, renews the lease it
// holds and gives it back; whoever may write messages sees them.

// GiveRequest gives a lease back, with its command's exit code if it ran
// (slots.Giving).
type GiveRequest = slots.Giving

// ModeRequest sets the slots' mode (off, record, on; empty: the
// installation's again).
type ModeRequest struct {
	Mode string `json:"mode"`
}

func (s *Server) slotService() (*slots.Service, error) {
	if s.Slots == nil {
		return nil, fmt.Errorf("%w: this dispatcher keeps no build slots", dispatch.ErrNotFound)
	}
	return s.Slots, nil
}

// slotHolder is the caller as a holder: an agent's pod by its own token,
// never the shared agent token, the owner or his machine.
func slotHolder(r *http.Request, role Role) (slots.Holder, error) {
	c := callerOf(r)
	if role != RoleAgent || c.Agent == "" || c.Pod == "" {
		return slots.Holder{}, fmt.Errorf("%w: a build slot is taken by an agent's pod, by its own token", errForbidden)
	}
	return slots.Holder{Agent: c.Agent, Pod: c.Pod, PodUID: c.PodUID, Session: c.Session}, nil
}

func slotErr(err error) error {
	if errors.Is(err, slots.ErrForbidden) {
		return fmt.Errorf("%w: %v", errForbidden, err)
	}
	return err
}

func (s *Server) slotsShown(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	return svc.View(r.Context())
}

func (s *Server) slotTake(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	h, err := slotHolder(r, role)
	if err != nil {
		return nil, err
	}
	var req slots.Ask
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	ans, err := svc.Take(r.Context(), h, req)
	return ans, slotErr(err)
}

func (s *Server) slotGive(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	h, err := slotHolder(r, role)
	if err != nil {
		return nil, err
	}
	var req GiveRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"id": r.PathValue("id")}, slotErr(svc.Give(r.Context(), h, r.PathValue("id"), req))
}

// slotsSummary is the last days' heavy commands (?days=, 7).
func (s *Server) slotsSummary(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	days, err := intParam(r, "days", 7, 31)
	if err != nil {
		return nil, err
	}
	return svc.Summary(r.Context(), int(days))
}

// slotsMode sets the slots' mode: the owner's, at run time, read at the
// next ask of every pod.
func (s *Server) slotsMode(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	var req ModeRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if err := svc.SetMode(r.Context(), req.Mode, "owner"); err != nil {
		return nil, err
	}
	return svc.View(r.Context())
}

func (s *Server) slotUnslotted(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.slotService()
	if err != nil {
		return nil, err
	}
	h, err := slotHolder(r, role)
	if err != nil {
		return nil, err
	}
	var req slots.Unslotted
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]bool{"recorded": true}, slotErr(svc.Unslotted(r.Context(), h, req))
}
