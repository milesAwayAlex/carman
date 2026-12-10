package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
)

// Maintenance windows (ADR new-maintenance-windows): opened and closed by
// the owner and his machine, never by an agent in the cluster; shown to
// whoever may message, what they held only to the owner and his machine.

// MaintenanceRequest opens or closes a window.
type MaintenanceRequest struct {
	// Action is open or close.
	Action string `json:"action"`
	// Reason and Expected (a duration: 10m) open one.
	Reason   string `json:"reason,omitempty"`
	Expected string `json:"expected,omitempty"`
	// Said is what the closer says of the resumption: recorded as its
	// word; the dispatcher checks for itself.
	Said string `json:"said,omitempty"`
	// Session is the caller's session on the owner's machine, if any.
	Session string `json:"session,omitempty"`
}

// MaintenanceView is the windows as the dispatcher has them: the latest
// first, the open one, if any, among them.
type MaintenanceView struct {
	Now     time.Time            `json:"now"`
	Open    *maintenance.Window  `json:"open,omitempty"`
	Windows []maintenance.Window `json:"windows"`
	// Held is what the window asked for held (with ?window=ID), each
	// with whether it came back: the owner's and his machine's to read.
	Held []maintenance.Held `json:"held,omitempty"`
	// The rules' numbers.
	Cap      string `json:"cap"`
	Grace    string `json:"grace"`
	Cooldown string `json:"cooldown"`
	PerDay   int    `json:"per_day"`
}

func (s *Server) maintenanceService() (*maintenance.Service, error) {
	if s.Maintenance == nil {
		return nil, fmt.Errorf("%w: this dispatcher keeps no maintenance windows", errBadRequest)
	}
	return s.Maintenance, nil
}

func (s *Server) maintenanceShown(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.maintenanceService()
	if err != nil {
		return nil, err
	}
	v, err := s.maintenanceView(r, svc, role, r.URL.Query().Get("window"))
	if err == nil && role != RoleOwner && role != RoleHost {
		v.Windows = forAgents(v.Windows)
		if v.Open != nil {
			v.Open = &forAgents([]maintenance.Window{*v.Open})[0]
		}
	}
	return v, err
}

func (s *Server) maintenanceView(r *http.Request, svc *maintenance.Service, role Role, id string) (MaintenanceView, error) {
	now := s.now().UTC()
	v := MaintenanceView{Now: now, Cap: maintenance.Cap.String(), Grace: maintenance.Grace.String(),
		Cooldown: maintenance.Cooldown.String(), PerDay: maintenance.PerDay}
	ws, err := svc.Windows(r.Context(), 5)
	if err != nil {
		return v, err
	}
	v.Windows = ws
	if len(ws) > 0 && ws[0].OpenAt(now) {
		v.Open = &ws[0]
	}
	if id == "" {
		return v, nil
	}
	w, found, err := svc.Window(r.Context(), id)
	if err != nil {
		return v, maintenanceErr(err)
	}
	if !found {
		return v, fmt.Errorf("%w: no maintenance window %s", errBadRequest, id)
	}
	v.Windows = []maintenance.Window{w}
	if role == RoleOwner || role == RoleHost {
		if v.Held, err = svc.Held(r.Context(), w); err != nil {
			return v, err
		}
	}
	return v, nil
}

// forAgents is what an agent sees of windows: when, who and why; not
// what the closer said nor the events settled.
func forAgents(ws []maintenance.Window) []maintenance.Window {
	out := make([]maintenance.Window, len(ws))
	for i, w := range ws {
		if w.Closed != nil {
			c := *w.Closed
			c.Said = ""
			w.Closed = &c
		}
		if w.Settled != nil {
			w.Settled = &maintenance.Settled{ID: w.Settled.ID, At: w.Settled.At}
		}
		out[i] = w
	}
	return out
}

func (s *Server) maintenanceChange(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	svc, err := s.maintenanceService()
	if err != nil {
		return nil, err
	}
	var req MaintenanceRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	c := callerOf(r)
	by := openerOf(c)
	if by == "" {
		// The route admits the owner and his machine only; said again here.
		return nil, fmt.Errorf("%w: a maintenance window is opened and closed by the owner or his machine, never by an agent in the cluster", errForbidden)
	}
	var w maintenance.Window
	switch req.Action {
	case "open":
		expected, perr := time.ParseDuration(req.Expected)
		if perr != nil {
			return nil, fmt.Errorf("%w: say how long the work is expected to take, as 10m (%q)", errBadRequest, req.Expected)
		}
		w, err = svc.Open(r.Context(), by, req.Session, req.Reason, expected)
	case "close":
		w, err = svc.Close(r.Context(), by, c.Owner, req.Said)
	default:
		return nil, fmt.Errorf("%w: the action is open or close, not %q", errBadRequest, req.Action)
	}
	if err != nil {
		return nil, maintenanceErr(err)
	}
	v, err := s.maintenanceView(r, svc, role, "")
	if err != nil {
		return nil, err
	}
	v.Windows = []maintenance.Window{w}
	return v, nil
}

// openerOf is who opens a window, as the window records it: the owner, or
// place/NAME for his machine; "" for anybody else.
func openerOf(c message.Caller) string {
	switch {
	case c.Owner:
		return message.Owner
	case c.Host && c.Agent != "":
		return "place/" + c.Agent
	}
	return ""
}

func maintenanceErr(err error) error {
	switch {
	case errors.Is(err, maintenance.ErrForbidden):
		return fmt.Errorf("%w: %v", errForbidden, err)
	case errors.Is(err, maintenance.ErrRefused):
		return fmt.Errorf("%w: %v", errHeld, err)
	case errors.Is(err, maintenance.ErrNone):
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return err
}
