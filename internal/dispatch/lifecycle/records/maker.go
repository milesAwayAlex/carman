package records

import (
	"context"
	"slices"
	"strings"

	"carman/internal/dispatch/message"
)

// maxMakers bounds the walk up a session's makers: a task tree is at
// most a few deep, and a top-level task an agent's session made sits
// under that session's own task.
const maxMakers = 16

// Makers are the sessions above a session's task, the nearest first (ADR
// 0138), which take what that session writes to the owner:
//
//   - a child: its parent task's latest session, then the parent's own;
//   - a top-level task an agent's session made (task create, or a message
//     to an agent by name that became a task, ADR 0117 and 0120): the
//     session that made it, or the latest session of the task it was a
//     session of, which took that task over since; then that task's own,
//     where the maker is a session of a task.
//
// The walk stops at a task the owner made (his token, his machine's, an
// item of his queue, which the agent that added it did not make), at his
// conversation (ADR 0118: an attended agent's top-level task), at the
// dispatcher's own (a routine's, the dreamer's questions), and at a task
// no session made. A session of no task has none. A maker whose
// conversation's archive is forgotten is marked gone; messaging marks
// the closed and the forgotten of its own records.
func (s *Service) Makers(ctx context.Context, session string) ([]message.Maker, error) {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil || !ok || ss.Task == "" {
		return nil, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok {
		return nil, err
	}
	var out []message.Maker
	seen := map[string]bool{t.ID: true}
	for len(out) < maxMakers && !s.ownersTask(t) {
		var k message.Maker
		var next string
		switch {
		case t.Parent != "":
			p, ok, err := s.Store.Task(ctx, t.Parent)
			if err != nil {
				return nil, err
			}
			if !ok {
				return out, nil
			}
			k = message.Maker{Session: latest(p), Agent: p.Agent, Below: t.ID, Of: p.ID, Parent: true, Before: before(p)}
			next = p.ID
		case strings.HasPrefix(t.Creator, "agent/") && t.CreatorSession != "":
			k = message.Maker{Session: t.CreatorSession, Agent: strings.TrimPrefix(t.Creator, "agent/"), Below: t.ID}
			ms, ok, err := s.Store.Session(ctx, t.CreatorSession)
			if err != nil {
				return nil, err
			}
			if ok && ms.Task != "" {
				// A session of a task: the task's latest session takes
				// what its sessions are written (it took the task over).
				k.Of, next = ms.Task, ms.Task
				if mt, ok, err := s.Store.Task(ctx, ms.Task); err != nil {
					return nil, err
				} else if ok && latest(mt) != "" {
					k.Session, k.Before = latest(mt), before(mt)
					if !slices.Contains(k.Before, t.CreatorSession) && t.CreatorSession != k.Session {
						k.Before = append([]string{t.CreatorSession}, k.Before...)
					}
				}
			}
		default:
			return out, nil
		}
		if k.Session != "" {
			if err := s.describe(ctx, &k); err != nil {
				return nil, err
			}
			out = append(out, k)
		}
		if next == "" || seen[next] {
			return out, nil
		}
		seen[next] = true
		if t, ok, err = s.Store.Task(ctx, next); err != nil || !ok {
			return out, err
		}
	}
	return out, nil
}

// ownersTask says whether a session of a task writes to the owner as it
// does now: a task the owner, his machine or the dispatcher made, an
// item of his queue, his conversation.
func (s *Service) ownersTask(t Task) bool {
	if t.Conversation() {
		return true
	}
	if t.Parent != "" {
		return false
	}
	if _, ok := s.Attended[t.Agent]; ok {
		return true
	}
	return !strings.HasPrefix(t.Creator, "agent/") || t.CreatorSession == ""
}

// describe fills in what the records know of a maker's session: its
// agent and name, and whether it is gone (its conversation's archive
// forgotten, which no message resumes).
func (s *Service) describe(ctx context.Context, k *message.Maker) error {
	ms, ok, err := s.Store.Session(ctx, k.Session)
	if err != nil || !ok {
		return err
	}
	k.Known, k.Agent = true, ms.Agent
	if mt, ok, err := s.Store.Task(ctx, ms.Task); err != nil {
		return err
	} else if ok {
		k.Name = mt.SessionName()
	}
	if ms.Tier == TierForgotten {
		k.Gone = "its conversation is forgotten (its archive is past its age)"
	}
	return nil
}

// before are a task's sessions before its latest, the latest last.
func before(t Task) []string {
	if len(t.Sessions) < 2 {
		return nil
	}
	return slices.Clone(t.Sessions[:len(t.Sessions)-1])
}

// Self is a session as a maker of what it did itself (what it left in
// the sandbox, ADR new-trial-orphans-to-maker), described as Makers
// describes those above it: its agent and name, known to the lifecycle,
// and gone where its conversation is forgotten. A session the lifecycle
// has no record of is bare, for messaging to say.
func (s *Service) Self(ctx context.Context, session string) (message.Maker, error) {
	k := message.Maker{Session: session}
	return k, s.describe(ctx, &k)
}
