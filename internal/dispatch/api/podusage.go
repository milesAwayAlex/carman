package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"carman/internal/dispatch/podusage"
)

// PodUsage reads what the node's pods used, the nodes' pressure and the
// waits (ADR new-pod-usage).
type PodUsage interface {
	PodUsage(ctx context.Context, since, until time.Time, by []string) (podusage.PodsReport, error)
	Pressure(ctx context.Context, since, until time.Time) (podusage.PressureReport, error)
	Waits(ctx context.Context, since, until time.Time) (podusage.WaitsReport, error)
}

// UsageWindow reads a window from a query: since and until (RFC 3339), or
// window (a duration back from now; a day when none is given).
func UsageWindow(q url.Values, now time.Time) (since, until time.Time, err error) {
	until = now
	if u := q.Get("until"); u != "" {
		if until, err = time.Parse(time.RFC3339, u); err != nil {
			return since, until, fmt.Errorf("%w: until is a time (RFC 3339)", errBadRequest)
		}
	}
	if s := q.Get("since"); s != "" {
		if since, err = time.Parse(time.RFC3339, s); err != nil {
			return since, until, fmt.Errorf("%w: since is a time (RFC 3339)", errBadRequest)
		}
	} else {
		w := 24 * time.Hour
		if v := q.Get("window"); v != "" {
			if w, err = time.ParseDuration(v); err != nil || w <= 0 {
				return since, until, fmt.Errorf("%w: window is a duration (24h)", errBadRequest)
			}
		}
		since = until.Add(-w)
	}
	if !since.Before(until) {
		return since, until, fmt.Errorf("%w: since is before until", errBadRequest)
	}
	return since.UTC(), until.UTC(), nil
}

func (s *Server) usageOf(r *http.Request) (time.Time, time.Time, error) {
	if s.PodUsage == nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: this dispatcher does not keep the pods' usage", errBadRequest)
	}
	return UsageWindow(r.URL.Query(), s.now())
}

func (s *Server) usagePods(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	since, until, err := s.usageOf(r)
	if err != nil {
		return nil, err
	}
	by, err := podusage.ParseBy(r.URL.Query().Get("by"))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return s.PodUsage.PodUsage(r.Context(), since, until, by)
}

func (s *Server) usagePressure(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	since, until, err := s.usageOf(r)
	if err != nil {
		return nil, err
	}
	return s.PodUsage.Pressure(r.Context(), since, until)
}

func (s *Server) usageWaits(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	since, until, err := s.usageOf(r)
	if err != nil {
		return nil, err
	}
	return s.PodUsage.Waits(r.Context(), since, until)
}
