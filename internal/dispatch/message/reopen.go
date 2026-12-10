package message

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// A standing agent's pod, when it starts, opens again the sessions it had
// open when its last pod went (ADR new-reopen-at-start). The dispatcher
// says which: it knows every session of the agent that reported from a pod
// of that name, and what became of each.

// Reopen is what a standing agent's pod is told at its start.
type Reopen struct {
	// Sessions are the ones to open again, in the order to open them.
	Sessions []ToReopen `json:"sessions"`
	// Closed are the names whose latest session was closed or forgotten
	// (agent-open --close, --forget, carman go --close): not opened again,
	// even where the pod still remembers them.
	Closed []string `json:"closed"`
	// Ended are the names whose latest session ended of itself before its
	// pod went (its harness was left, or found gone): not the dispatcher's
	// to open again; the pod opens them only if it remembers them.
	Ended []string `json:"ended"`
}

// ToReopen is a session that was running or idle when its pod went.
type ToReopen struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Cwd   string `json:"cwd,omitempty"`
	Model string `json:"model,omitempty"` // the model it last started on
	Was   string `json:"was"`             // busy or idle, when its pod went
	// Active is when it was last at work: when it went idle, or else when
	// it started (its last word may be the dispatcher's own, its end).
	Active time.Time `json:"active,omitzero"`
}

// Reopening says which sessions of the caller's agent went with a pod of
// the caller's pod's name, nobody having closed or ended them, so that the
// caller, the pod that took its place, opens them again. Only the latest
// session of each name counts, and none of a name that runs, or ran, in
// the caller's own pod. Busy ones come first (a turn was cut), then the
// most recently at work.
func (s *Service) Reopening(ctx context.Context, c Caller) (Reopen, error) {
	out := Reopen{Sessions: []ToReopen{}, Closed: []string{}, Ended: []string{}}
	if c.Host {
		return out, fmt.Errorf("%w: only a standing agent's pod opens its sessions again at its start", ErrForbidden)
	}
	if err := s.podOnly(c); err != nil {
		return out, err
	}
	all, err := s.Store.Sessions(ctx, c.Agent, s.now().Add(-s.keep()))
	if err != nil {
		return out, err
	}
	// The latest of each name first, whatever order the store gives.
	slices.SortStableFunc(all, func(a, b Session) int { return b.Seen.Compare(a.Seen) })
	seen := map[string]bool{}
	for _, x := range all {
		if x.Name == "" || x.Kind != "interactive" || x.Pod != c.Pod || seen[x.Name] {
			continue
		}
		seen[x.Name] = true
		if x.PodUID == c.PodUID {
			// Opened in this pod already, or ended here.
			continue
		}
		if x.Closed != nil {
			out.Closed = append(out.Closed, x.Name)
			continue
		}
		was, err := s.wentWithPod(ctx, x)
		if err != nil {
			return out, err
		}
		if was == "" {
			out.Ended = append(out.Ended, x.Name)
			continue
		}
		out.Sessions = append(out.Sessions, ToReopen{ID: x.ID, Name: x.Name, Cwd: x.Cwd, Model: x.ModelAtStart, Was: was, Active: active(x)})
	}
	slices.SortStableFunc(out.Sessions, func(a, b ToReopen) int {
		if (a.Was == Busy) != (b.Was == Busy) {
			if a.Was == Busy {
				return -1
			}
			return 1
		}
		return b.Active.Compare(a.Active)
	})
	return out, nil
}

// wentWithPod says what a session of a pod that has been replaced was when
// that pod went: busy or idle, or "" if it had ended of itself before.
// A session not yet found ended is as it was; one the dispatcher ended for
// its pod's going says so on its record, or, ended before the record said
// it, in the reason of its latest end.
func (s *Service) wentWithPod(ctx context.Context, x Session) (string, error) {
	switch {
	case x.State == Busy || x.State == Idle:
		return x.State, nil
	case x.WentWithPod != "":
		return x.WentWithPod, nil
	}
	recs, err := s.Store.OfTypeAbout(ctx, TypeSessionEnded, x.ID)
	if err != nil || len(recs) == 0 {
		return "", err
	}
	var e struct {
		Why string `json:"why"`
	}
	if json.Unmarshal(recs[len(recs)-1].Data, &e) == nil && e.Why == podGoneWhy(x.Pod) {
		// Busy or idle, it does not say: idle is the lesser claim.
		return Idle, nil
	}
	return "", nil
}

// podGoneWhy is the reason the sweep gives for the end of a session whose
// pod has gone.
func podGoneWhy(pod string) string { return "its pod " + pod + " has gone" }

// active is when a session was last at work, as far as its record says.
func active(x Session) time.Time {
	if !x.IdleAt.IsZero() && x.IdleAt.After(x.Started) {
		return x.IdleAt
	}
	return x.Started
}
