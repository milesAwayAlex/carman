package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/pgxdispatch"
)

// lifecycleAgents are the agents whose entry says lifecycle: sessions
// (ADR 0099), as the chart gives them.
func lifecycleAgents(getenv func(string) string) []string {
	var out []string
	for _, a := range strings.Split(getenv("DISPATCHER_LIFECYCLE_AGENTS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// attendedAgents are the agents whose entry says lifecycle: attended (ADR
// 0118), each with its node directories, as the chart gives them, and the
// one `carman go --new` takes without --in (ADR 0119).
func attendedAgents(getenv func(string) string) (map[string][]string, string, error) {
	v := strings.TrimSpace(getenv("DISPATCHER_ATTENDED_AGENTS"))
	def := strings.TrimSpace(getenv("DISPATCHER_ATTENDED_DEFAULT"))
	if v == "" {
		if def != "" {
			return nil, "", fmt.Errorf("DISPATCHER_ATTENDED_DEFAULT: %s is not an attended agent: there are none", def)
		}
		return nil, "", nil
	}
	var out map[string][]string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, "", fmt.Errorf("DISPATCHER_ATTENDED_AGENTS: %w", err)
	}
	if _, ok := out[def]; def != "" && !ok {
		return nil, "", fmt.Errorf("DISPATCHER_ATTENDED_DEFAULT: %s is not one of the attended agents", def)
	}
	return out, def, nil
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
	// A session makes children for its own agent or one whose writtenBy
	// names it (ADR 0115).
	writers, err := message.ParseWriters(os.Getenv("DISPATCHER_WRITERS"))
	if err != nil {
		return nil, err
	}
	s.Writers = writers
	// An attended agent's top-level tasks are the owner's conversations,
	// each with the node directories one may work in (ADR 0118).
	attended, def, err := attendedAgents(os.Getenv)
	if err != nil {
		return nil, err
	}
	s.Attended, s.AttendedDefault = attended, def
	attendedMessages(messages, s)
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
	if err := lifecycleLimits(os.Getenv, s); err != nil {
		return nil, err
	}
	// The strongest model, as the queue names it (ADR 0095's hard items),
	// which a decision child runs on.
	s.Strongest = strongest
	s.StrongestTier = strings.TrimSpace(os.Getenv("DISPATCHER_STRONGEST"))
	s.Strong = func(model string) bool {
		model = strings.TrimPrefix(model, "-")
		return message.SameModel(model, strongest)
	}
	if messages != nil {
		// The lifecycle's messages name no event behind them yet (ADR 0096).
		s.Tell = func(ctx context.Context, to, body string) error {
			return messages.FromDispatcher(ctx, to, body, message.Cause{})
		}
		// An ask, or a parent's extend: counted against the session whose
		// command caused it (ADR 0120).
		s.TellFor = messages.FromDispatcherFor // says a hold, for the command's answer
		// A top-level task's end, to the session that made it or added its
		// item: never waits, nor opens a session (ADR 0117).
		s.TellIfRunning = messages.FromDispatcherIfRunning
		// A standing agent's pod names its session to make a task.
		if messages.Cluster != nil {
			s.Standing = func(ctx context.Context, agent string) (bool, error) {
				all, err := messages.Cluster.Agents(ctx)
				return all[agent].Interactive, err
			}
		}
		s.Continued = func(ctx context.Context, from, _ string) error { return messages.RouteWaiting(ctx, from) }
		s.Waits = messages.Waits
		s.Queued = func(ctx context.Context, msg string) (bool, error) { return queuedMessage(ctx, d, msg) }
		s.SessionOf = func(ctx context.Context, c message.Caller, session string) (bool, error) {
			_, ok, err := messages.Act(ctx, c, session)
			return ok, err
		}
		// Whose words a task, a message or an item traces to (ADR
		// 0127): messaging reads a session's turn, the records
		// know what a session of a task works on and who is at its
		// terminal.
		s.OwnRequest = messages.OwnRequestOf
		s.Carried = messages.CarriedOf
		s.TellCarrying = messages.FromDispatcherCarrying
		messages.RootOf = s.RequestOf
		messages.Typist = s.Typist
		messages.Confirm = s.ConfirmTyped
		messages.Spend = s.Spend
		s.AwaitingTurn = messages.AwaitingTurn
		s.ConfirmTurn = messages.ConfirmTyped
		messages.MayBeInteractive = s.MayBeInteractive
		// What a session of a task another session made writes to the
		// owner goes to that session (ADR 0138).
		messages.Makers = s.Makers
		// A session's open child tasks are work it waited on when its pod
		// went (ADR 0161).
		messages.OpenChildren = func(ctx context.Context, session string) ([]string, error) {
			open, err := s.Tasks(ctx, records.TaskFilter{})
			if err != nil {
				return nil, err
			}
			var out []string
			for _, t := range open {
				if t.CreatorSession == session && !records.Finished(t.State) {
					out = append(out, fmt.Sprintf("child task %s (%s): %s", t.ID, t.State, t.Title))
				}
			}
			return out, nil
		}
	}
	logger.Info("the session lifecycle is on", "agents", agents, "creators", s.Creators, "hard_children", s.HardChildren,
		"max_children", s.MaxChildren, "max_live", s.MaxLive, "max_live_of", s.MaxLiveOf, "message_budget", s.MessageBudget, "follow_up_budget", s.FollowUpBudget,
		"hard_per_task", s.HardPerTask, "warn_at", s.WarnAt, "cut_after", s.CutAfter)
	s.Kicks = make(chan struct{}, 1)
	go runLifecycle(work, s, d, logger, time.Minute)
	return s, nil
}

// startRule gives messaging what an agent's message to a lifecycle agent
// by name may start (ADR 0117): its own agent never, another within the
// sender's grant.
// attendedMessages tells messaging of the attended agents (ADR 0118): the
// peers list keeps each open conversation's latest session, and a message
// to such an agent by name is refused but from the owner.
func attendedMessages(messages *message.Service, l *records.Service) {
	if len(l.Attended) == 0 || messages == nil {
		return
	}
	messages.Kept = l.OpenConversations
	messages.Attended = func(agent string) bool { _, ok := l.Attended[agent]; return ok }
}

func startRule(messages *message.Service, l *records.Service) {
	messages.OwnAgent = records.OwnAgentWords
	messages.MayStart = func(ctx context.Context, agent string) error {
		err := l.MayStart(ctx, agent)
		if errors.Is(err, records.ErrForbidden) {
			return fmt.Errorf("%w: %s", message.ErrForbidden, strings.TrimPrefix(err.Error(), records.ErrForbidden.Error()+": "))
		}
		return err
	}
}

// runLifecycle does the lifecycle records' work every so often, and
// starts tasks waiting for room at once when a start or wake found room
// that they wait for (s.Kicks; ADR 0145).
func runLifecycle(ctx context.Context, s *records.Service, log records.UsageLog, logger *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	startHeld := func() {
		if n, err := s.StartHeld(ctx); err != nil && ctx.Err() == nil {
			logger.Error("tasks waiting for room were not started", "error", err)
		} else if n > 0 {
			logger.Info("tasks that waited for room started", "tasks", n)
		}
	}
	for {
		if err := s.Project(ctx, log); err != nil && ctx.Err() == nil {
			logger.Error("the meter's records were not taken into the lifecycle's", "error", err)
		}
		if n, err := s.Warnings(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's limits were not looked at for warnings", "error", err)
		} else if n > 0 {
			logger.Info("sessions warned of their tasks' limits", "tasks", n)
		}
		if asked, handed, err := s.Handovers(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's hand-overs were not looked at", "error", err)
		} else if asked+handed > 0 {
			logger.Info("hand-overs", "asked", asked, "handed_by_the_dispatcher", handed)
		}
		if n, err := s.FollowUps(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's follow-ups were not looked at", "error", err)
		} else if n > 0 {
			logger.Info("follow-ups stopped at their budget", "sessions", n)
		}
		startHeld()
		if n, err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			logger.Error("the lifecycle's children were not reconciled", "error", err)
		} else if n > 0 {
			logger.Info("children of finished tasks cancelled", "tasks", n)
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return
			case <-s.Kicks:
				// Only the tasks waiting for room, in the same goroutine
				// as the minute's, so that two never start one task.
				startHeld()
			case <-t.C:
				waiting = false
			}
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

// lifecycleLimits reads what the chart says sessions may make: children
// of a task, live sessions of an agent (and of each agent whose entry
// sets its own), a message's task's budget,
// children on the strongest model (each task's, and each agent's grant in
// a day), hand-overs a task goes on from by itself, what a follow-up may
// spend, how long a wrap-up turn at a limit goes on, and when a session is
// warned of its limit. Unset: the records' own defaults (one child on the
// strongest model a task, no grant beyond).
func lifecycleLimits(getenv func(string) string, s *records.Service) error {
	for name, n := range map[string]*int{"DISPATCHER_SESSION_MAX_CHILDREN": &s.MaxChildren, "DISPATCHER_SESSION_MAX_LIVE": &s.MaxLive,
		"DISPATCHER_SESSION_HANDOVER_MAX": &s.MaxHandovers} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			x, err := strconv.Atoi(v)
			if err != nil || x <= 0 {
				return fmt.Errorf("%s: a whole number from 1; got %q", name, v)
			}
			*n = x
		}
	}
	// How long a session asked at a limit may go on in a turn.
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_HANDOVER_CUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("DISPATCHER_SESSION_HANDOVER_CUT: a positive duration, for example 5m; got %q", v)
		}
		s.CutAfter = d
	}
	for name, n := range map[string]*int64{"DISPATCHER_SESSION_MESSAGE_BUDGET": &s.MessageBudget, "DISPATCHER_SESSION_FOLLOW_UP_BUDGET": &s.FollowUpBudget} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			x, err := strconv.ParseInt(v, 10, 64)
			if err != nil || x <= 0 {
				return fmt.Errorf("%s: weighted tokens, a whole number from 1; got %q", name, v)
			}
			*n = x
		}
	}
	// Children on the strongest model each task may make with no grant
	// (0: none), and the share of a limit at which a session is warned.
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_HARD_PER_TASK")); v != "" {
		x, err := strconv.Atoi(v)
		if err != nil || x < 0 {
			return fmt.Errorf("DISPATCHER_SESSION_HARD_PER_TASK: a whole number from 0; got %q", v)
		}
		if s.HardPerTask = x; x == 0 {
			s.HardPerTask = -1
		}
	}
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_WARN_AT")); v != "" {
		x, err := strconv.Atoi(v)
		if err != nil || x < 1 || x > 99 {
			return fmt.Errorf("DISPATCHER_SESSION_WARN_AT: a percentage from 1 to 99; got %q", v)
		}
		s.WarnAt = x
	}
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_HARD_CHILDREN")); v != "" {
		if err := json.Unmarshal([]byte(v), &s.HardChildren); err != nil {
			return fmt.Errorf("DISPATCHER_SESSION_HARD_CHILDREN: %w", err)
		}
	}
	// An agent's own number of sessions with a pod at once, where its
	// entry sets one (maxLive), in place of sessions.maxLive.
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_MAX_LIVE_OF")); v != "" {
		if err := json.Unmarshal([]byte(v), &s.MaxLiveOf); err != nil {
			return fmt.Errorf("DISPATCHER_SESSION_MAX_LIVE_OF: %w", err)
		}
		for agent, n := range s.MaxLiveOf {
			if n <= 0 {
				return fmt.Errorf("DISPATCHER_SESSION_MAX_LIVE_OF: agent %s: a whole number from 1; got %d", agent, n)
			}
		}
	}
	return nil
}

// queuedMessage says whether a message is one the owner's queue sent for
// an item (its queue.started record names it).
func queuedMessage(ctx context.Context, d interface {
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
}, msg string) (bool, error) {
	recs, err := d.Last(ctx, TypeQueueStarted, 500)
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		var st queueStarted
		if json.Unmarshal(r.Data, &st) == nil && st.Message == msg {
			return true, nil
		}
	}
	return false, nil
}
