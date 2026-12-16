package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/owners"
)

// sandboxWatch is the watch of whose everything is (ADR
// 0130): the sandbox DISPATCHER_SANDBOX names and the
// dispatcher's own namespace, listed every DISPATCHER_SANDBOX_EVERY (5m),
// an object an orphan DISPATCHER_SANDBOX_ORPHAN_AFTER (2h) after its owner
// ended, or once seen with no owner for DISPATCHER_SANDBOX_UNOWNED_AFTER
// (30m); what a session left is told to it first, and to the owner only
// DISPATCHER_SANDBOX_OWNER_AFTER (1h) later if still there (ADR
// new-trial-orphans-to-maker). What carries made-by/place naming the host place (place, where
// the host role has a token) is the place's: in the sandbox where one of
// the owner's own credentials made it (DISPATCHER_HOST_USERS, a JSON list
// of usernames). The client is the
// dispatcher's (its selector is not used: the watch reads everything of
// both namespaces).
func sandboxWatch(sandbox, every, after, unowned, ownerAfter, place, hostUsers string, log owners.Log, client *kube.Client, sessions owners.Sessions, logger *slog.Logger) (*owners.Watch, error) {
	w := &owners.Watch{Log: log, Sessions: sessions, Logger: logger}
	if place != "" {
		w.Places = []string{place}
	}
	if hostUsers != "" {
		if err := json.Unmarshal([]byte(hostUsers), &w.HostUsers); err != nil {
			return nil, fmt.Errorf("DISPATCHER_HOST_USERS: %q is not a list of names: %w", hostUsers, err)
		}
	}
	for _, d := range []struct {
		name, v string
		to      *time.Duration
	}{{"DISPATCHER_SANDBOX_EVERY", every, &w.Every}, {"DISPATCHER_SANDBOX_ORPHAN_AFTER", after, &w.OrphanAfter}, {"DISPATCHER_SANDBOX_UNOWNED_AFTER", unowned, &w.NoneGrace}, {"DISPATCHER_SANDBOX_OWNER_AFTER", ownerAfter, &w.OwnerAfter}} {
		if d.v == "" {
			continue
		}
		x, err := time.ParseDuration(d.v)
		if err != nil || x <= 0 {
			return nil, fmt.Errorf("%s: %q is not a duration", d.name, d.v)
		}
		*d.to = x
	}
	c := *client
	c.Selector = ""
	w.Lister = owners.Kube{Client: &c, Sandbox: sandbox, Home: client.Namespace}
	return w, nil
}

// sessionStates is what the dispatcher knows of a session, for the watch:
// a lifecycle session's task and when it finished, and when its record
// ended; and what messaging keeps of any session (its agent, its pod, when
// it was last heard from).
type sessionStates struct {
	lifecycle *records.Service
	messages  interface {
		GetSession(ctx context.Context, id string) (message.Session, bool, error)
	}
}

func (s sessionStates) Session(ctx context.Context, id string) (owners.SessionState, bool, error) {
	var out owners.SessionState
	found := false
	if s.lifecycle != nil {
		ls, ok, err := s.lifecycle.Session(ctx, id)
		if err != nil {
			return out, false, err
		}
		if ok {
			found = true
			out.Agent, out.Task = ls.Agent, ls.Task
			out.Record, out.Ended = true, ls.Ended
			if ls.Task != "" {
				t, ok, err := s.lifecycle.Task(ctx, ls.Task)
				if err != nil {
					return out, false, err
				}
				if ok && records.Finished(t.State) {
					out.TaskFinished = t.Finished
					if out.TaskFinished.IsZero() {
						out.TaskFinished = t.Changed
					}
				}
			}
		}
	}
	if s.messages != nil {
		ms, ok, err := s.messages.GetSession(ctx, id)
		if err != nil {
			return out, false, err
		}
		if ok {
			found = true
			if out.Agent == "" {
				out.Agent = ms.Agent
			}
			out.PodUID, out.Seen = ms.PodUID, ms.Seen
		}
	}
	return out, found, nil
}

// sandboxMakers tells a session what it left in the sandbox, or, where it
// is gone, the first session above its task that is not (ADR
// new-trial-orphans-to-maker, by ADR 0138's path).
type sandboxMakers struct {
	lifecycle *records.Service
	messages  *message.Service
}

func (m sandboxMakers) Taker(ctx context.Context, session string) (string, []string, error) {
	self := message.Maker{Session: session}
	if m.lifecycle != nil {
		var err error
		if self, err = m.lifecycle.Self(ctx, session); err != nil {
			return "", nil, err
		}
	}
	return m.messages.TakerOf(ctx, self)
}

func (m sandboxMakers) Send(ctx context.Context, to, body, event string) error {
	return m.messages.FromDispatcher(ctx, message.SessionAddress(to), body, message.Cause{Event: event, Type: owners.TypeLeftover, Source: owners.Source})
}

// sandboxMade is the watch as the API asks it at a task's finish; nil
// where there is none, which the API takes as no sandbox.
func sandboxMade(w *owners.Watch) api.SandboxMade {
	if w == nil {
		return nil
	}
	return w
}
