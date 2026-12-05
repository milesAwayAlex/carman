package api

import (
	"errors"
	"fmt"
	"net/http"

	"carman/internal/dispatch/lifecycle/runner"
)

// sessionReport: a lifecycle session's supervisor says what its pod is
// doing (ADR new-session-lifecycle); the reply to its start is the wake's
// input.
func (s *Server) sessionReport(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	if s.Runner == nil {
		return nil, fmt.Errorf("%w: this dispatcher runs no lifecycle sessions (no agent's entry says lifecycle: sessions)", errForbidden)
	}
	_, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	if c.Owner || c.Host || c.Pod == "" {
		return nil, fmt.Errorf("%w: only a session's own pod reports on it", errForbidden)
	}
	var rep runner.Report
	if err := decode(r, &rep); err != nil {
		return nil, err
	}
	out, err := s.Runner.Report(r.Context(), c.Agent, c.Pod, rep)
	switch {
	case errors.Is(err, runner.ErrForbidden), errors.Is(err, runner.ErrNotRun):
		return nil, fmt.Errorf("%w: %v", errForbidden, err)
	}
	return out, err
}
