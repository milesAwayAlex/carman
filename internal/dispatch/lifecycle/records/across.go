package records

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// Across harnesses (ADR 0148, decision 12). A conversation is not
// continued in the other harness; what crosses is what a hand-over
// carries. A hand-over may name the tier the next session starts on
// (Handover's tier), and a task whose session cannot write one, because
// its model does not answer, is moved (Move): the platform ends the
// session and starts the next on the tier named, with a hand-over it makes
// itself from its records; the next session's pod adds what the volume
// holds (the working tree, and a digest of the old conversation's last
// texts, read by the seam with no model).

// ByMove is why a session handed its task over when the platform moved it.
const ByMove = "move"

// Admitter is a Starter that says whether a session of an agent may start
// on a tier: the runner reads the entry's job template, whose mode decides
// whether its pods may run that tier's harness (ADR 0148, decision 9). A
// hand-over or a move to a tier its pods would refuse is refused before
// the session it would end has ended.
type Admitter interface {
	AdmitsTier(ctx context.Context, agent, tier string, k harness.Kind) error
}

// onward is the tier a hand-over or a move names for the next session,
// resolved as it is named.
type onward struct {
	hard                bool
	tier, model, effort string
	harness             harness.Kind
}

// put writes the tier named on the hand-over, and on its event.
func (o *onward) put(h *Handover, before Profile, data map[string]any) {
	h.Tier, h.Model, h.Effort, h.Harness = o.tier, o.model, o.effort, string(o.harness)
	h.HardRequest = new(o.hard)
	h.Before = harnessOf(before)
	data["tier"], data["model"], data["harness_name"], data["before"] = o.tier, o.model, h.Harness, h.Before
	if h.Before != h.Harness {
		data["across"] = true
	}
}

// harnessOf is the harness a session's profile says it runs on, the first
// where it says none.
func harnessOf(p Profile) string {
	return cmp.Or(p.HarnessName, string(harness.Claude))
}

// onward checks that a task may go on to a session on a tier, for the
// actor who names it, and resolves the tier: one of the installation's; not
// for an owner's conversation; a kind of start built on its harness (ADR
// 0148, decision 1); the strongest model only where the task is on it
// already, unless the owner or his machine names it (a session does not
// raise its own task to it, as a child would need a grant to be); and one
// the agent's pods may run (Admitter).
func (s *Service) onward(ctx context.Context, a actor, t Task, cur Profile, tier string) (*onward, error) {
	tier = strings.TrimSpace(tier)
	if err := s.Tiers.Known(tier); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if t.Conversation() {
		return nil, fmt.Errorf("%w: task %s is the owner's conversation %s: it is not moved (he may open a new one on another tier)", ErrForbidden, t.ID, t.Name)
	}
	if t.Routine != "" {
		// Its session's first turn runs the routine on the entry's own
		// ladder of models, whose rungs cross providers by themselves; a
		// tier would be recorded and not used, or, on the other harness,
		// fail every rung.
		return nil, fmt.Errorf("%w: task %s runs routine %s, on its entry's ladder of models: it is not handed over or moved to a tier", ErrInvalid, t.ID, t.Routine)
	}
	model, effort, _ := s.Tiers.Resolve(tier)
	o := &onward{hard: s.strong(model), tier: tier, model: model, effort: effort, harness: s.Tiers.Harness(tier)}
	if err := s.refusedOn(o.harness, t.Agent); err != nil {
		return nil, err
	}
	if !a.owns && !a.rule && s.strong(model) && !s.strong(cmp.Or(cur.Model, t.Model)) {
		return nil, fmt.Errorf("%w: tier %s is the strongest model's, which only the owner moves a task to; a session hands over on a tier below it, or makes a decision child (dispatcher task create --decide)", ErrForbidden, tier)
	}
	if ad, ok := s.Starter.(Admitter); ok {
		if err := ad.AdmitsTier(ctx, t.Agent, tier, o.harness); err != nil {
			return nil, fmt.Errorf("%w: agent %s's sessions do not start on tier %s: %v", ErrInvalid, t.Agent, tier, err)
		}
	}
	return o, nil
}

// Move ends a task's session, which may be in a turn, and starts the next
// on the tier named, with a hand-over the platform makes from its records
// (ADR 0148, decision 12): by the owner, his machine, the session of its
// parent, or the session that made it. Its own session hands over instead.
func (s *Service) Move(ctx context.Context, c message.Caller, session, id, tier, why string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	return s.move(ctx, a, id, tier, why)
}

// MoveByRule is Move made by the dispatcher by the task's tier's else
// (ADR 0148, decision 12, slice C8): the owner's word for that tier, so it
// moves as he may (the strongest model's tier, a decision child), and its
// moves count toward the hand-overs' cap as a session's do, so that work
// moved back and forth is held as a session's is.
// from is the tier whose else tier is: the move is refused unless, in its
// transaction, the session is still of that tier, its last turn still
// failed, not in a turn again, nobody at its terminal and no follow-up on
// (review of slice C8, A2).
func (s *Service) MoveByRule(ctx context.Context, id, from, tier, why string) (Task, error) {
	return s.move(ctx, actor{who: ByRule, rule: true}, id, tier, why, func(t Task, ss Session) error {
		switch {
		case s.Tiers.Else(cmp.Or(ss.Profile.AssignedTier(), t.AssignedTier())) != tier || cmp.Or(ss.Profile.AssignedTier(), t.AssignedTier()) != from:
			return fmt.Errorf("%w: session %s is no longer of tier %s, whose else is %s", ErrInvalid, short(ss.ID), from, tier)
		case ss.TurnFailed.IsZero() || ss.Activity == Turn || ss.Attached != nil || ss.FollowUp != nil:
			return fmt.Errorf("%w: session %s's turn no longer stands failed", ErrInvalid, short(ss.ID))
		}
		return nil
	})
}

func (s *Service) move(ctx context.Context, a actor, id, tier, why string, guards ...func(Task, Session) error) (Task, error) {
	why = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, why))
	if why == "" {
		return Task{}, fmt.Errorf("%w: a move says why (the words go to the next session and on record)", ErrInvalid)
	}
	if r := []rune(why); len(r) > 300 {
		why = string(r[:300])
	}
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if !ok {
		return Task{}, fmt.Errorf("%w: no task %s", ErrNotFound, id)
	}
	if err := a.mayMove(t); err != nil {
		return Task{}, err
	}
	if t.Decision && !a.owns {
		// Put on the strongest model to decide what its parent could not:
		// only the owner moves it to a model that may not; not the rule
		// either, whose else would decide in its place (review of slice C8).
		return Task{}, fmt.Errorf("%w: task %s is a decision child; only the owner moves it", ErrForbidden, t.ID)
	}
	from := latest(t)
	ss, ok, err := s.Store.Session(ctx, from)
	if err != nil {
		return Task{}, err
	}
	if from == "" || !ok || !ss.Ended.IsZero() {
		return Task{}, fmt.Errorf("%w: task %s has no live session to move: its first has not started, or its last handed over and the next has not (that one starts on the tier its hand-over named, if it named one)", ErrInvalid, id)
	}
	on, err := s.onward(ctx, a, t, ss.Profile, tier)
	if err != nil {
		return Task{}, err
	}
	waiting, err := s.waitingOf(ctx, t.Agent)
	if err != nil {
		return Task{}, err
	}
	var next string
	var pod, held, capped bool
	var heldWords string
	out, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		if latest(*t) != from {
			return "", nil, fmt.Errorf("%w: task %s's latest session is no longer %s: look again", ErrInvalid, t.ID, short(from))
		}
		ss, ok, err := tx.Session(from)
		if err != nil {
			return "", nil, err
		}
		if !ok || !ss.Ended.IsZero() {
			return "", nil, fmt.Errorf("%w: session %s has ended", ErrInvalid, short(from))
		}
		for _, g := range guards {
			if err := g(*t, ss); err != nil {
				return "", nil, err
			}
		}
		now := tx.Now()
		pod = ss.Tier == TierPod || ss.Tier == TierHeld
		h := Handover{From: ss.ID, At: now, Why: ByMove, By: a.who, Text: madeText(*t, ss, a.who, why, on)}
		data := map[string]any{"from": ss.ID, "why": ByMove, "by": a.who, "bytes": len(h.Text), "words": why, "made": true}
		if a.rule {
			data["rule"] = true
		}
		on.put(&h, ss.Profile, data)
		ss.Ended, ss.Changed = now, now
		ss.EndReason = fmt.Sprintf("its task was moved to tier %s by %s: %s", on.tier, a.who, why)
		if ss.Activity == Turn {
			data["in_turn"] = true
		}
		a.intervene(t, now, fmt.Sprintf("moved to tier %s (harness %s), from %s%s: %s", on.tier, on.harness, t.State, prefixedWords(": ", t.Waits), why))
		// What it waited on (an escalation after its turns failed, a wait
		// for the reset of a limit) was the session's; the next starts
		// open, or is held at a limit as a hand-over is.
		lw, lwords, over, err := s.limitOf(tx, *t, now)
		if err != nil {
			return "", nil, err
		}
		capAt := !a.owns && s.capped(*t)
		if a.rule && (capAt || lw != "") {
			// The rule's move does not end a session that would go on after
			// the refusal to leave its task held: at the cap, or where a
			// budget or deadline would hold the next, it is refused and the
			// session lives (review of slice C8, M1).
			if capAt {
				return "", nil, fmt.Errorf("%w: task %s has been handed over or moved %d times since it was last let go on (sessions.handover.max: %d): the rule does not move it", ErrInvalid, t.ID, len(t.Handovers)-t.HandoverBase, s.maxHandovers())
			}
			return "", nil, fmt.Errorf("%w: task %s's next session would be held (%s): the rule does not move it", ErrInvalid, t.ID, lwords)
		}
		roomless := false
		if !pod && lw == "" && !capAt {
			if roomless, err = s.noRoom(tx, t, waiting, now); err != nil {
				return "", nil, err
			}
		}
		switch {
		case lw != "":
			if err := holdAt(tx, t, lwords, over); err != nil {
				return "", nil, err
			}
			held, heldWords = over == t.ID, lwords
			h.HeldAt = lw
			data["held"], data["held_at"] = lwords, lw
		case capAt:
			// A session's moves are hand-overs as the cap counts them: one
			// that moves a task again and again is held as one that hands
			// over again and again is. The owner's word is not held.
			n := len(t.Handovers) - t.HandoverBase + 1
			s.holdCapped(t, n)
			data["capped"] = true
			held, capped, heldWords = true, true, fmt.Sprintf("has been handed over or moved %d times since it was last let go on (sessions.handover.max: %d)", n, s.maxHandovers())
		case !pod && roomless:
			// A session in no pod (its turns failed and its pod ended, or
			// it is suspended) is not one pod swapped for another: the next
			// waits for room as a held hand-over does, in its agent's order
			// (ADR 0145), and StartHeld starts it on the tier named.
			data["waits"] = t.Waits
		default:
			t.State, t.Waits = Open, ""
			n, err := s.continueIn(tx, t, &ss, &h)
			switch {
			case errors.Is(err, errStorageBusy):
				t.State, t.Waits = Waiting, storageWaits(ss)
				data["waits"] = t.Waits
			case err != nil:
				return "", nil, err
			default:
				next = n.ID
			}
		}
		if err := tx.PutSession(ss); err != nil {
			return "", nil, err
		}
		if err := sessionEvent(tx, SessionPrefix+"ended", ss, map[string]any{"reason": ss.EndReason, "next": h.To, "moved": true}); err != nil {
			return "", nil, err
		}
		t.Handovers = append(t.Handovers, h)
		if a.owns && !held {
			// The owner's word lets it go on as his extension does: the
			// cap counts the session's hand-overs from here.
			t.HandoverBase = len(t.Handovers)
		}
		data["to"], data["volume"] = h.To, h.Volume
		return TaskHandover, data, nil
	})
	if err != nil {
		return out, err
	}
	if pod {
		// Its turn, if one runs, ends with its pod: the platform ends it,
		// as it cuts a turn at a limit, and the next waits for the volume.
		s.stop(ctx, []string{from})
	}
	if held {
		if !capped {
			heldWords = limitWords(heldWords)
		}
		s.tellHeld(ctx, out, heldWords, out.Handovers[len(out.Handovers)-1], capped)
	}
	return s.beginNext(ctx, out, next), nil
}

// noRoom says the agent has no room for a moved task's next session, and
// sets it waiting for room from now.
func (s *Service) noRoom(tx Tx, t *Task, waiting []Task, now time.Time) (bool, error) {
	live, err := tx.LiveSessions(t.Agent)
	if err != nil {
		return false, err
	}
	why, _ := s.roomWhy(live, t.Agent, t.ID, aheadOf(roomOrder(waiting, live, now), t.ID, now))
	if why == "" {
		return false, nil
	}
	t.RoomSince = now
	t.State, t.Waits = Waiting, WaitsRoom+why
	return true, nil
}

// mayMove: the owner, his machine, the session of the task's parent, or
// the session that made it (an agent's top-level task: its creator's
// session) move a task; its own session hands it over instead.
func (a actor) mayMove(t Task) error {
	switch {
	case a.owns, a.rule:
		return nil
	case a.task != "" && a.task == t.ID:
		return fmt.Errorf("%w: a task's own session hands it over, naming the tier (dispatcher task handover %s --tier T --file FILE); a move is for a session that cannot", ErrForbidden, t.ID)
	case a.task != "" && a.task == t.Parent:
		return nil
	case t.Creator == a.who && a.session != "" && t.CreatorSession == a.session:
		return nil
	}
	return fmt.Errorf("%w: task %s is moved by the owner, his machine, its parent's session or the session that made it", ErrForbidden, t.ID)
}

// madeText is the hand-over the platform makes when it moves a task: what
// its records hold. The task's brief is given to the next session beside
// it, as to every session of the task; its pod adds what the volume holds.
func madeText(t Task, ss Session, by, why string, on *onward) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The platform moved this task from session %s (harness %s, tier %s, model %s) to a session on tier %s (harness %s, model %s), at the word of %s: %s\n\n",
		ss.ID, harnessOf(ss.Profile), cmp.Or(ss.Profile.AssignedTier(), t.AssignedTier(), "none named"), cmp.Or(ss.Profile.Model, "its agent's"), on.tier, on.harness, on.model, by, why)
	fmt.Fprintf(&b, "Session %s did not write this hand-over: the platform made it from the task's records, with no model. "+
		"What was only in that session's context is lost; what it said last, and what its working tree holds that no commit does, follow below where its volume came with the task. "+
		"The task's brief is given to you as to every session of it.\n", ss.ID)
	if t.State != Open {
		// What the task waited on is not carried as its state (it goes on
		// open): it is said here, for the session that takes it.
		fmt.Fprintf(&b, "\nThe task was %s when it was moved: %s\n", t.State, clipText(cmp.Or(t.Waits, "(nothing said)"), 2<<10))
	}
	if ss.TurnError != "" {
		fmt.Fprintf(&b, "\nIts last turn failed: %s\n", clipText(ss.TurnError, 2<<10))
	}
	if len(t.ProgressLines) > 0 {
		b.WriteString("\nThe task's progress lines, oldest first:\n")
		for _, p := range t.ProgressLines {
			fmt.Fprintf(&b, "- %s %s\n", p.At.UTC().Format(time.RFC3339), p.Line)
		}
	} else if t.Progress != "" {
		fmt.Fprintf(&b, "\nThe task's last progress line: %s\n", t.Progress)
	}
	if n := len(t.Handovers); n > 0 {
		h := t.Handovers[n-1]
		text := h.Text
		if len(text) > 16<<10 {
			text = clipText(text, 16<<10) + " the whole is in /session/handovers on the volume, and in dispatcher task show"
		}
		fmt.Fprintf(&b, "\nThe task's last hand-over, from session %s (%s, by %s, at %s):\n\n%s\n", h.From, h.Why, h.By, h.At.UTC().Format(time.RFC3339), strings.TrimSpace(text))
	}
	return clipText(strings.TrimSpace(b.String()), 32<<10)
}

// clipText cuts a text to n bytes at most, whole runes, saying so.
func clipText(t string, n int) string {
	if len(t) <= n {
		return t
	}
	for n > 0 && !utf8.RuneStart(t[n]) {
		n--
	}
	return t[:n] + "\n[... cut here ...]"
}

func prefixedWords(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}
