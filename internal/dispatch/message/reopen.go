package message

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/modeltier"
)

// A standing agent's pod, when it starts, opens again the sessions it had
// open when its last pod went (ADR 0129). The dispatcher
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
}

// ToReopen is a session that was running or idle when its pod went.
type ToReopen struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Cwd   string `json:"cwd,omitempty"`
	Model string `json:"model,omitempty"` // the model it last started on
	Was   string `json:"was"`             // busy or idle, when its pod went
	// Waited is what it was waiting on when its pod went, in words: what
	// its harness left running behind its last turn, if it was idle, and
	// its open child tasks (ADR 0161). Busy, or idle with any,
	// it was at work, and is owed the note.
	Waited []string `json:"waited,omitempty"`
	// Active is when it was last at work: its last word, when it went
	// idle, or when it started, whichever is latest.
	Active time.Time `json:"active,omitzero"`
}

// Reopening says which sessions of the caller's agent went with a pod of
// the caller's pod's name, or with the caller's own container before it
// started again, nobody having closed or ended them, so that the caller
// opens them again. Only the latest session of each name counts (by when
// it was last at work), and none of a name that runs, or ran, in the
// caller: in its pod, or, where started (when the caller's container
// started) is given, in its pod and heard from since then. Busy ones come
// first (a turn was cut), then the most recently at work.
//
// A name whose latest session ended of itself (its harness was left, or
// found gone) is neither here nor among the closed: the dispatcher does
// not open it, and the pod does if it remembers it.
func (s *Service) Reopening(ctx context.Context, c Caller, started time.Time) (Reopen, error) {
	out := Reopen{Sessions: []ToReopen{}, Closed: []string{}}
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
	// The latest of each name first, whatever order the store gives: by
	// when it was last at work, which the dispatcher's own writes (the
	// sweep's end, a wake) do not move, as they move Seen.
	slices.SortStableFunc(all, func(a, b Session) int { return active(b).Compare(active(a)) })
	seen := map[string]bool{}
	atWork := map[string]Session{}
	for _, x := range all {
		if x.Name == "" || x.Kind != "interactive" || x.Pod != c.Pod || seen[x.Name] {
			continue
		}
		seen[x.Name] = true
		if x.PodUID == c.PodUID && (started.IsZero() || !heard(x).Before(started)) {
			// Opened in this pod already, or ended here. With the
			// container's start given: one heard from before it went
			// with the container that was there before (a restart in the
			// same pod, which keeps its UID), and is opened again.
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
			continue // ended of itself
		}
		var waited []string
		if was == Idle {
			waited = append(waited, x.Waiting...)
		}
		if s.OpenChildren != nil {
			kids, err := s.OpenChildren(ctx, x.ID)
			if err != nil {
				return out, err
			}
			waited = append(waited, kids...)
		}
		out.Sessions = append(out.Sessions, ToReopen{ID: x.ID, Name: x.Name, Cwd: x.Cwd, Model: x.ModelAtStart, Was: was, Waited: waited, Active: active(x)})
		atWork[x.Name] = x
	}
	// Busy first (a turn was cut), then those at work on something they
	// waited on, then the most recently at work.
	rank := func(x ToReopen) int {
		switch {
		case x.Was == Busy:
			return 0
		case len(x.Waited) > 0:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out.Sessions, func(a, b ToReopen) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		return b.Active.Compare(a.Active)
	})
	// Each at work when its pod went is owed the note, which the router's
	// sweep gives once the session is open again: given its place in the
	// order, as the pod opens a few at a time.
	for i, o := range out.Sessions {
		if o.Was == Busy || len(o.Waited) > 0 {
			if err := s.oweNote(ctx, c, atWork[o.Name], o.Was, o.Waited, started, i); err != nil {
				return out, err
			}
		}
	}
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

// active is when a session was last at work, as far as its record says:
// its last word, when it last went idle, or when it started, whichever is
// latest.
func active(x Session) time.Time {
	t := x.Started
	for _, u := range []time.Time{x.IdleAt, x.Heard} {
		if u.After(t) {
			t = u
		}
	}
	return t
}

// heard is when the session last said anything: Seen, on a record from
// before that was kept apart.
func heard(x Session) time.Time {
	if x.Heard.IsZero() {
		return x.Seen
	}
	return x.Heard
}

// RanCommand is a command a session registered (dispatcher run --detach)
// that was running when its pod went.
type RanCommand struct {
	Cmd     string
	Started time.Time
}

// EndedNote is what a session opened again after its pod went is told
// first (ADR 0136): when, what of its ended there (the commands it
// registered that ran, and whatever else it ran in the background), what
// the dispatcher keeps for it, and to check what it was waiting on. went
// says what happened, as a sentence without its stop ("this pod restarted
// at ..., and this session was opened again on its conversation").
func EndedNote(went string, cmds []RanCommand) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The dispatcher: %s.", went)
	if len(cmds) > 0 {
		b.WriteString(" These commands you registered with `dispatcher run --detach` were running and ended there; their ends will not wake you:")
		for _, c := range cmds {
			fmt.Fprintf(&b, "\n- `%s` (since %s)", c.Cmd, NoteTime(c.Started))
		}
		b.WriteString("\nAny other background shell, monitor or watcher you started there is gone too.")
	} else {
		b.WriteString(" Any background shell, monitor or watcher you started there is gone, and its end will not wake you.")
	}
	b.WriteString(" Your timed messages, watches (dispatcher watch) and child tasks are kept." +
		" Check what you were waiting on, and start again what you still need.")
	return b.String()
}

// NoteTime is a time as a note says it: UTC, to the minute, with the day.
func NoteTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// Settings is read before a standing harness starts, including in a pod
// that predates the current definition. Tiers omits the router weights.
type Settings struct {
	Tiers    modeltier.Set   `json:"tiers"`
	Previous modeltier.Start `json:"previous,omitzero"`
	Model    string          `json:"model,omitempty"` // legacy record
}

func (s *Service) StandingSettings(ctx context.Context, c Caller, id string) (Settings, error) {
	if err := s.podOnly(c); err != nil {
		return Settings{}, err
	}
	out := Settings{Tiers: s.Tiers}
	if id != "" {
		x, ok, err := s.Store.GetSession(ctx, id)
		if err != nil {
			return Settings{}, err
		}
		if ok && x.Agent == c.Agent && x.Pod == c.Pod && x.Kind == "interactive" {
			out.Previous, out.Model = x.Selection, x.ModelAtStart
		}
	}
	return out, nil
}
