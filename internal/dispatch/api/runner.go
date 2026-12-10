package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// sessionReport: a lifecycle session's supervisor says what its pod is
// doing (ADR 0099); the reply to its start is the wake's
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

// AttachRequest is a person's request to go into a lifecycle session (ADR
// 0104): which, and where from, as said.
type AttachRequest struct {
	Session string `json:"session"`
	From    string `json:"from,omitempty"`
	// Keys: this terminal says each key at it that submits a prompt
	// (KeyRequest), so that a prompt typed there is known to be the
	// caller's (ADR new-root-giver).
	Keys bool `json:"keys,omitempty"`
}

// KeyRequest is a terminal that went into a lifecycle session saying a
// key at it that submits a prompt: the session, and the pod it went to.
type KeyRequest struct {
	Session string `json:"session"`
	Pod     string `json:"pod"`
	// AgeMS is how long ago, in milliseconds, the key was pressed, as
	// the terminal's own clock (monotonic) says as it sends it: the
	// dispatcher dates the key back by it, and refuses one older than
	// records.KeyFor (ADR new-root-giver).
	AgeMS int64 `json:"age_ms"`
}

// Attached is where the session is, and, once its pod is there, whether
// the dispatcher recorded the opening as the caller's.
type Attached struct {
	runner.AttachState
	// Opening says why the opening was not recorded, when it was not.
	OpeningError string `json:"opening_error,omitempty"`
}

// HowAttached is how an opening by going into a lifecycle session is said.
const HowAttached = "carman go: attached to a lifecycle session"

// sessionAttach: the owner, or his machine, goes into a lifecycle session:
// it is woken for him if it has no pod, and once its pod is there the
// opening is recorded as his, for that pod (ADR 0091, 0097).
func (s *Server) sessionAttach(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	if s.Runner == nil {
		return nil, fmt.Errorf("%w: this dispatcher runs no lifecycle sessions (no agent's entry says lifecycle: sessions)", errForbidden)
	}
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	if !c.Owner && !c.Host {
		return nil, fmt.Errorf("%w: only the owner, or his machine, goes into a session", errForbidden)
	}
	var req AttachRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Session == "" {
		return nil, fmt.Errorf("%w: say which session", errBadRequest)
	}
	by := message.Owner
	if c.Host {
		by = "place/" + c.Agent
	}
	st, err := s.Runner.AttachWith(r.Context(), req.Session, by, req.Keys)
	switch {
	case errors.Is(err, runner.ErrForbidden), errors.Is(err, runner.ErrNotRun), errors.Is(err, records.ErrForbidden):
		return nil, fmt.Errorf("%w: %v", errForbidden, err)
	case err != nil:
		return nil, err
	}
	out := Attached{AttachState: st}
	if st.Ready {
		// The start his terminal makes in that pod is his: by his token,
		// for that pod only, once.
		if err := m.Opening(r.Context(), c, message.OpeningRequest{Agent: st.Agent, Session: st.Session, InPod: st.Pod, How: HowAttached, From: req.From}); err != nil {
			out.OpeningError = err.Error()
		}
	}
	return out, nil
}

// sessionKey: the terminal the owner, or his machine, went into a session
// at says a key that submits a prompt there (ADR new-root-giver): only
// the token that asked to go there says it, so a prompt its harness takes
// at about that time is known to be typed at that terminal, which a
// process in the pod, holding no such token, cannot say.
func (s *Server) sessionKey(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	if s.Runner == nil || s.Lifecycle == nil {
		return nil, fmt.Errorf("%w: this dispatcher runs no lifecycle sessions (no agent's entry says lifecycle: sessions)", errForbidden)
	}
	_, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	if !c.Owner && !c.Host {
		return nil, fmt.Errorf("%w: only the owner's terminal, or his machine's, says its keys", errForbidden)
	}
	var req KeyRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Session == "" || req.Pod == "" {
		return nil, fmt.Errorf("%w: say which session, and which pod", errBadRequest)
	}
	by := message.Owner
	if c.Host {
		by = "place/" + c.Agent
	}
	switch err := s.Lifecycle.Pressed(r.Context(), req.Session, req.Pod, by, time.Duration(req.AgeMS)*time.Millisecond); {
	case errors.Is(err, records.ErrForbidden), errors.Is(err, records.ErrNotFound):
		return nil, fmt.Errorf("%w: %v", errForbidden, err)
	case err != nil:
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}
