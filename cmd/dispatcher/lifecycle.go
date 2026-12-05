package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/pgxdispatch"
)

// lifecycleAgents are the agents whose entry says lifecycle: sessions
// (ADR new-session-lifecycle), as the chart gives them.
func lifecycleAgents(getenv func(string) string) []string {
	var out []string
	for _, a := range strings.Split(getenv("DISPATCHER_LIFECYCLE_AGENTS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// lifecycleOf is the lifecycle's records, where an agent's entry turns it
// on, and its minute's work: the meter's records taken in, children of a
// finished parent cancelled after the grace. Nil when no agent does.
func lifecycleOf(work context.Context, d *pgxdispatch.Dispatcher, messages *message.Service, strongest string, logger *slog.Logger) (*records.Service, error) {
	agents := lifecycleAgents(os.Getenv)
	if len(agents) == 0 {
		return nil, nil
	}
	s := &records.Service{Store: d.Lifecycle(), Agents: func(n string) bool { return slices.Contains(agents, n) },
		Log: func(msg string, args ...any) { logger.Warn(msg, args...) }}
	// The grant of addsItems (and addsHardItems) on an agent's entry lets
	// it make top-level tasks too, as many a day, a count of their own
	// (ADR 0095).
	creators, err := parseCreators(os.Getenv("DISPATCHER_ITEM_ADDERS"))
	if err != nil {
		return nil, err
	}
	s.Creators = creators
	// The hand-over (sessions.handover in the chart).
	if v := strings.TrimSpace(os.Getenv("DISPATCHER_SESSION_HANDOVER_AT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("DISPATCHER_SESSION_HANDOVER_AT: a number of compactions, 1 or more; got %q", v)
		}
		s.HandoverAt = n
	}
	if v := strings.TrimSpace(os.Getenv("DISPATCHER_SESSION_HANDOVER_WAIT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("DISPATCHER_SESSION_HANDOVER_WAIT: a positive duration, for example 30m; got %q", v)
		}
		s.HandoverWait = d
	}
	// The strongest model, as the queue names it (ADR 0095's hard items).
	s.Strong = func(model string) bool {
		model = strings.TrimPrefix(model, "-")
		return message.SameModel(model, strongest) || strings.Contains(strings.ToLower(model), "fable")
	}
	if messages != nil {
		s.Tell = messages.FromDispatcher
		s.SessionOf = func(ctx context.Context, c message.Caller, session string) (bool, error) {
			_, ok, err := messages.Act(ctx, c, session)
			return ok, err
		}
	}
	logger.Info("the session lifecycle is on", "agents", agents, "creators", s.Creators)
	go runLifecycle(work, s, d, logger, time.Minute)
	return s, nil
}

// runLifecycle does the lifecycle records' work every so often.
func runLifecycle(ctx context.Context, s *records.Service, log records.UsageLog, logger *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.Project(ctx, log); err != nil && ctx.Err() == nil {
			logger.Error("the meter's records were not taken into the lifecycle's", "error", err)
		}
		if asked, handed, err := s.Handovers(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's hand-overs were not looked at", "error", err)
		} else if asked+handed > 0 {
			logger.Info("hand-overs", "asked", asked, "handed_by_the_dispatcher", handed)
		}
		if n, err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's children were not reconciled", "error", err)
		} else if n > 0 {
			logger.Info("children of finished tasks cancelled", "tasks", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// parseCreators reads the grant the chart hands the dispatcher, as the
// owner's list reads it (ADR 0095): {"AGENT": {"items": N, "hard": M}}.
func parseCreators(raw string) (map[string]budget.Grant, error) {
	var out map[string]budget.Grant
	if raw = strings.TrimSpace(raw); raw == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("DISPATCHER_ITEM_ADDERS: %w", err)
	}
	return out, nil
}
