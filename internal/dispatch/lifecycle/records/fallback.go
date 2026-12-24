package records

import (
	"cmp"
	"context"
	"fmt"
	"strings"
)

// The fallback by rule (ADR 0148, decision 12, slice C8): a tier may name
// the tier that takes its work when its provider refuses (its else, in
// the installation's definition). The runner judges; the records move a
// task whose session is live (MoveByRule) and start a new task's first
// session on the else (StartOnElse), each recorded.

// TaskFallback is a task's first session started on its tier's else.
const TaskFallback = "lifecycle.task.fallback"

// StartOnElse puts a task whose first session has not been made on the
// tier named, its tier's else, before that session is made: the task's
// model, effort, tier and harness become that tier's, as a hand-over to a
// tier makes them, so that its session, a child that inherits and a start
// made again from the record take them. The checks are a move's (a tier
// of the installation's, built on its harness, one the agent's pods run;
// not an owner's conversation nor a routine's task). why is said on the
// record and the event. asked is the tier the task asked as the caller
// read it, and from the tier whose else tier is: refused where either is
// no longer so (review of slice C8, A2).
func (s *Service) StartOnElse(ctx context.Context, id, asked, from, tier, why string) (Task, error) {
	a := actor{who: ByRule, rule: true}
	why = strings.TrimSpace(why)
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if !ok {
		return Task{}, fmt.Errorf("%w: no task %s", ErrNotFound, id)
	}
	on, err := s.onward(ctx, a, t, Profile{}, tier)
	if err != nil {
		return Task{}, err
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		if t.AssignedTier() != asked || s.Tiers.Else(from) != tier {
			return "", nil, fmt.Errorf("%w: task %s's tier is no longer %s, or its else no longer %s", ErrInvalid, t.ID, from, tier)
		}
		if len(t.Sessions) > 0 {
			return "", nil, fmt.Errorf("%w: task %s has a session already: a move is for it", ErrInvalid, t.ID)
		}
		if t.Decision {
			return "", nil, fmt.Errorf("%w: task %s is a decision child; only the owner moves it", ErrForbidden, t.ID)
		}
		now := tx.Now()
		before := cmp.Or(t.AssignedTier(), "its agent's")
		data := map[string]any{"from": t.AssignedTier(), "tier": on.tier, "model": on.model, "harness_name": string(on.harness),
			"before": cmp.Or(t.HarnessName, "its agent's"), "by": ByRule, "words": why, "rule": true}
		a.intervene(t, now, fmt.Sprintf("started on tier %s (harness %s), its tier %s's else: %s", on.tier, on.harness, before, why))
		t.RanStrong = t.RanStrong || s.countsHard(*t)
		t.changeTier(on.tier)
		t.HardRequest = new(on.hard)
		t.Follow.Group = s.Tiers[on.tier].Group
		t.Model, t.Effort, t.HarnessName = on.model, on.effort, string(on.harness)
		return TaskFallback, data, nil
	})
}
