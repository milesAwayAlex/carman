package records

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// The hand-over (ADR new-session-lifecycle): a session at its second
// compaction, its task's budget or its deadline is asked to write what is
// done, what is left and where things are, and its task goes on in a new
// session, started with that and the brief. At a compaction it goes on at
// once, on the volume the session had; at a budget or a deadline the task
// waits, escalated, until the owner gives it more (Extend).

// Why a session hands its task over.
const (
	ByCompactions = "compactions"
	ByBudget      = "budget"
	ByDeadline    = "deadline"
	ByOwn         = "own" // the session gave one unasked
)

// KindHandoverAsked is the session event of the dispatcher's request.
const KindHandoverAsked = "handover.asked"

// limited says whether a hand-over for this reason waits for the owner.
func limited(why string) bool { return why == ByBudget || why == ByDeadline }

func (s *Service) handoverAt() int {
	if s.HandoverAt > 0 {
		return s.HandoverAt
	}
	return 2
}

func (s *Service) handoverWait() time.Duration {
	if s.HandoverWait > 0 {
		return s.HandoverWait
	}
	return 30 * time.Minute
}

// latest is a task's latest session's id, "" for none.
func latest(t Task) string {
	if len(t.Sessions) == 0 {
		return ""
	}
	return t.Sessions[len(t.Sessions)-1]
}

// dueWhy is why a task's live session is to hand over now, and in words;
// "" when it is not. A limit comes before compactions: it holds the task.
func (s *Service) dueWhy(tx Tx, t Task, ss Session, now time.Time) (string, string, error) {
	if t.Budget > 0 {
		used, err := treeUsage(tx, t)
		if err != nil {
			return "", "", err
		}
		if used >= t.Budget {
			return ByBudget, fmt.Sprintf("its task's budget is spent (%d of %d weighted tokens)", used, t.Budget), nil
		}
	}
	if !t.Deadline.IsZero() && !now.Before(t.Deadline) {
		return ByDeadline, fmt.Sprintf("its task's deadline (%s) has passed", t.Deadline.Format(time.RFC3339)), nil
	}
	if ss.Compactions >= s.handoverAt() {
		return ByCompactions, fmt.Sprintf("its harness has compacted the conversation %d times", ss.Compactions), nil
	}
	return "", "", nil
}

// Compacted counts a compaction of a session's conversation, as its
// harness's PostCompact hook said it; the caller has checked that the
// hook is the session's own pod's.
func (s *Service) Compacted(ctx context.Context, id, trigger string) (Session, error) {
	return s.SessionEvent(ctx, id, "harness.compacted", map[string]any{"trigger": trigger}, func(x *Session) error {
		x.Compactions++
		x.CompactedAt = s.now()
		return nil
	})
}

// Handovers is the minute's look: each task's live session that is due
// is asked for a hand-over, a message from the dispatcher that wakes it;
// one asked that gave none within HandoverWait, and is not in a turn, is
// handed over by the dispatcher with what it has. It gives how many it
// asked and handed over.
func (s *Service) Handovers(ctx context.Context) (asked, handed int, err error) {
	live, err := s.Store.Sessions(ctx, SessionFilter{})
	if err != nil {
		return 0, 0, err
	}
	now := s.now()
	for _, ss := range live {
		if s.Agents != nil && !s.Agents(ss.Agent) {
			continue
		}
		t, ok, err := s.Store.Task(ctx, ss.Task)
		if err != nil {
			return asked, handed, err
		}
		if !ok || Finished(t.State) || latest(t) != ss.ID {
			continue
		}
		if ss.HandoverAsked != nil {
			if now.Sub(ss.HandoverAsked.At) < s.handoverWait() || ss.Activity == Turn {
				continue
			}
			if _, err := s.handOver(ctx, actor{who: "dispatcher", owns: true}, t.ID, ss.ID, s.unwritten(t, ss)); err != nil {
				s.log("a session that gave no hand-over was not handed over", "session", ss.ID, "task", t.ID, "error", err)
				continue
			}
			handed++
			continue
		}
		var ask *HandoverAsk
		err = s.Store.Update(ctx, func(tx Tx) error {
			cur, ok, err := tx.Session(ss.ID)
			if err != nil || !ok || cur.HandoverAsked != nil || !cur.Ended.IsZero() {
				return err
			}
			tt, ok, err := tx.Task(t.ID)
			if err != nil || !ok || Finished(tt.State) || latest(tt) != cur.ID {
				return err
			}
			why, words, err := s.dueWhy(tx, tt, cur, tx.Now())
			if err != nil || why == "" {
				return err
			}
			ask = &HandoverAsk{At: tx.Now(), Why: why, Words: words}
			cur.HandoverAsked, cur.Changed = ask, tx.Now()
			if err := tx.PutSession(cur); err != nil {
				return err
			}
			return sessionEvent(tx, SessionPrefix+KindHandoverAsked, cur, map[string]any{"why": why, "words": words})
		})
		if err != nil {
			return asked, handed, err
		}
		if ask == nil {
			continue
		}
		asked++
		if s.Tell != nil {
			if err := s.Tell(ctx, message.SessionAddress(ss.ID), s.askWords(t, *ask)); err != nil {
				// Nothing wakes it then: the dispatcher hands over after the wait.
				s.log("a session was not told to hand its task over", "session", ss.ID, "task", t.ID, "error", err)
			}
		}
	}
	return asked, handed, nil
}

// askWords is the dispatcher's request for a hand-over.
func (s *Service) askWords(t Task, a HandoverAsk) string {
	next := "Your task goes on at once in a new session, which takes over this session's volume: /session/work as you leave it."
	if limited(a.Why) {
		next = "Your task then waits for the owner, escalated, and goes on in a new session when he gives it more; push or commit what is not pushed, since the volume may be copied away meanwhile."
	}
	return fmt.Sprintf("The platform asks this session to hand task %s over: %s.\n\n"+
		"Write a hand-over for the session that continues it: what is done, what is left, and where things are "+
		"(files, branches, pull requests, children, timed messages you asked for). Give it with:\n\n"+
		"  dispatcher task handover %s --file FILE   (or - for standard input)\n\n"+
		"This session ends when the hand-over is given: end your turn right after it, as the next session waits for this one's pod to go. "+
		"Messages for it go to the next. %s "+
		"If none is given within %s, the dispatcher hands over with what it has.",
		t.ID, a.Words, t.ID, next, s.handoverWait())
}

// unwritten is the hand-over the dispatcher writes for a session that
// gave none.
func (s *Service) unwritten(t Task, ss Session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Session %s was asked at %s to hand this task over (%s) and gave no hand-over within %s; this is the dispatcher's, from its records.\n",
		ss.ID, ss.HandoverAsked.At.Format(time.RFC3339), ss.HandoverAsked.Words, s.handoverWait())
	if t.Progress != "" {
		fmt.Fprintf(&b, "Its last progress line: %s\n", t.Progress)
	}
	fmt.Fprintf(&b, "Its conversation is %s.jsonl under /session/projects, on the volume you take over if it passed to you; its last turn's stream is /session/last-turn.jsonl.\n", ss.ID)
	return b.String()
}

// Handover is a session's hand-over of its own task: it ends the session
// and starts the next (at a compaction), or holds the task for the owner
// (at a budget or deadline).
func (s *Service) Handover(ctx context.Context, c message.Caller, session, id, text string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	if a.task == "" || a.task != id {
		return Task{}, fmt.Errorf("%w: a task is handed over by its own session", ErrForbidden)
	}
	return s.handOver(ctx, a, id, a.session, text)
}

func (s *Service) handOver(ctx context.Context, a actor, id, from, text string) (Task, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return Task{}, fmt.Errorf("%w: a hand-over says what is done, what is left and where things are", ErrInvalid)
	case len(text) > 32<<10:
		return Task{}, fmt.Errorf("%w: a hand-over is at most 32 KiB; put more in a file in /session/work and name it", ErrInvalid)
	}
	var next string
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		if latest(*t) != from {
			return "", nil, fmt.Errorf("%w: session %s is not task %s's latest", ErrForbidden, short(from), t.ID)
		}
		ss, ok, err := tx.Session(from)
		if err != nil {
			return "", nil, err
		}
		if !ok || !ss.Ended.IsZero() {
			return "", nil, fmt.Errorf("%w: session %s has ended", ErrInvalid, short(from))
		}
		now := tx.Now()
		why, words := ByOwn, "given by the session unasked"
		if ss.HandoverAsked != nil {
			why, words = ss.HandoverAsked.Why, ss.HandoverAsked.Words
		}
		h := Handover{From: ss.ID, At: now, Why: why, By: a.who, Text: text}
		ss.Ended, ss.EndReason, ss.Changed = now, "handed its task over: "+words, now
		data := map[string]any{"from": ss.ID, "why": why, "by": a.who, "bytes": len(text)}
		if limited(why) {
			t.State = Escalated
			t.Waits = fmt.Sprintf("%s; its session handed over, and the next starts with that when the owner gives more: dispatcher task extend %s --budget N|--deadline T", words, t.ID)
			a.intervene(t, now, "escalated: "+words)
		} else {
			n, err := s.continueIn(tx, t, &ss, &h)
			if err != nil {
				return "", nil, err
			}
			next = n.ID
		}
		if err := tx.PutSession(ss); err != nil {
			return "", nil, err
		}
		if err := sessionEvent(tx, SessionPrefix+"ended", ss, map[string]any{"reason": ss.EndReason, "next": h.To}); err != nil {
			return "", nil, err
		}
		t.Handovers = append(t.Handovers, h)
		data["to"], data["volume"] = h.To, h.Volume
		return TaskHandover, data, nil
	})
	if err != nil {
		return t, err
	}
	return s.beginNext(ctx, t, next), nil
}

// continueIn starts the session that takes a task over from ss, which has
// ended or is ending: its model and effort, and its volume when it still
// has one that no step of the tiers is copying, restoring or deleting (the
// platform's compaction, a turn of the session's own, touches no files).
func (s *Service) continueIn(tx Tx, t *Task, ss *Session, h *Handover) (Session, error) {
	p := Profile{Image: ss.Profile.Image, Model: ss.Profile.Model, Effort: ss.Profile.Effort, Cwd: ss.Profile.Cwd, Home: ss.Profile.Home}
	data := map[string]any{"after": ss.ID}
	movable := ss.Volume != "" && (ss.Tiering == nil || ss.Tiering.Op == "" || ss.Tiering.Op == "compact") &&
		(ss.Tier == TierPod || ss.Tier == TierHeld || ss.Tier == TierHot)
	if movable {
		data["volume"] = ss.Volume
	}
	n, err := startIn(tx, t, p, data)
	if err != nil {
		return n, err
	}
	if movable {
		n.Volume, h.Volume = ss.Volume, ss.Volume
		ss.Volume, ss.PassedTo = "", n.ID
		if ss.Tier == TierHot {
			ss.Tier = TierPassed
		}
		if err := tx.PutSession(n); err != nil {
			return n, err
		}
	}
	h.To = n.ID
	return n, nil
}

// beginNext starts the pod of a task's new session, if there is one (its
// room was looked at as it was recorded); a start that fails escalates the
// task, as a first session's does.
func (s *Service) beginNext(ctx context.Context, t Task, next string) Task {
	if next == "" || s.Starter == nil {
		return t
	}
	if s.Continued != nil && len(t.Handovers) > 0 {
		// What waited for the session that handed over goes on to this one.
		h := t.Handovers[len(t.Handovers)-1]
		defer func() {
			if err := s.Continued(ctx, h.From, next); err != nil {
				s.log("messages for a session that handed over were not sent on", "session", h.From, "error", err)
			}
		}()
	}
	if _, err := s.Starter.Begin(ctx, t.ID); err != nil {
		s.log("a task's next session did not start", "task", t.ID, "session", next, "error", err)
		if u, err2 := s.SetStateAs(ctx, "dispatcher", t.ID, Escalated, "its next session did not start: "+err.Error()); err2 == nil {
			t = u
		}
	}
	if u, ok, err := s.Store.Task(ctx, t.ID); err == nil && ok {
		t = u
	}
	return t
}

// Extend gives a task more budget or a later deadline: the owner or his
// machine. A task held for the owner after a hand-over at its limit goes
// on in a new session, started with that hand-over, once neither limit
// holds it.
func (s *Service) Extend(ctx context.Context, c message.Caller, id string, budget int64, deadline time.Time) (Task, error) {
	a, err := s.actor(ctx, c, "")
	if err != nil {
		return Task{}, err
	}
	if !a.owns {
		return Task{}, fmt.Errorf("%w: a task is given more by the owner or his machine", ErrForbidden)
	}
	if budget < 0 || (budget == 0 && deadline.IsZero()) {
		return Task{}, fmt.Errorf("%w: say a budget (weighted tokens) or a deadline, or both", ErrInvalid)
	}
	var next string
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		now := tx.Now()
		if budget > 0 {
			t.Budget = budget
		}
		if !deadline.IsZero() {
			if !deadline.After(now) {
				return "", nil, fmt.Errorf("%w: the deadline %s has passed", ErrInvalid, deadline.Format(time.RFC3339))
			}
			t.Deadline = deadline.UTC()
		}
		data := map[string]any{"budget": t.Budget, "deadline": t.Deadline, "by": a.who}
		a.intervene(t, now, "gave it "+limitsWords(budget, deadline.UTC()))
		if !heldOver(*t) {
			return TaskExtended, data, nil
		}
		// Held after a hand-over at its limit: on, if the limit is lifted.
		if why, words, err := s.dueWhy(tx, *t, Session{}, now); err != nil {
			return "", nil, err
		} else if why != "" {
			return "", nil, fmt.Errorf("%w: task %s is still held: %s", ErrInvalid, t.ID, words)
		}
		n, err := s.continueHeld(tx, t)
		if err != nil {
			return "", nil, err
		}
		if next = n; next != "" {
			data["next"] = next
		} else {
			data["waits"] = t.Waits
		}
		return TaskExtended, data, nil
	})
	if err != nil {
		return t, err
	}
	return s.beginNext(ctx, t, next), nil
}

// limitsWords says what an extension gave: the budget, the deadline or both.
func limitsWords(budget int64, deadline time.Time) string {
	var w []string
	if budget > 0 {
		w = append(w, fmt.Sprintf("a budget of %d", budget))
	}
	if !deadline.IsZero() {
		w = append(w, "a deadline of "+deadline.Format(time.RFC3339))
	}
	return strings.Join(w, " and ")
}

// heldOver says the task's latest session handed it over and no session
// has taken it yet (held at a limit, or then for room).
func heldOver(t Task) bool {
	n := len(t.Handovers)
	return n > 0 && t.Handovers[n-1].To == "" && t.Handovers[n-1].From == latest(t)
}

// continueHeld starts the session that takes over a task held after a
// hand-over, in the transaction, and gives its id; when the agent has no
// room it starts none, and the task waits for room (StartHeld continues
// it), the hand-over still open.
func (s *Service) continueHeld(tx Tx, t *Task) (string, error) {
	now := tx.Now()
	live, err := tx.LiveSessions(t.Agent)
	if err != nil {
		return "", err
	}
	if why := s.full(live, t.Agent, t.ID); why != "" {
		t.State, t.Waits = Waiting, WaitsRoom+why
		return "", nil
	}
	ss, ok, err := tx.Session(latest(*t))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: task %s's latest session %s", ErrNotFound, t.ID, short(latest(*t)))
	}
	n := len(t.Handovers)
	h := t.Handovers[n-1]
	ns, err := s.continueIn(tx, t, &ss, &h)
	if err != nil {
		return "", err
	}
	t.Handovers[n-1] = h
	if ss.PassedTo != "" {
		ss.Changed = now
		if err := tx.PutSession(ss); err != nil {
			return "", err
		}
		if err := sessionEvent(tx, SessionPrefix+"passed", ss, map[string]any{"to": ns.ID, "volume": h.Volume}); err != nil {
			return "", err
		}
	}
	t.State, t.Waits = Open, ""
	return ns.ID, nil
}

// continueWaiting continues a task held after a hand-over that waited for
// room, now that there is some: StartHeld's, for such a task.
func (s *Service) continueWaiting(ctx context.Context, id string) (bool, error) {
	var next string
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if t.State != Waiting || !strings.HasPrefix(t.Waits, WaitsRoom) || !heldOver(*t) {
			return "", nil, errStill
		}
		n, err := s.continueHeld(tx, t)
		if err != nil || n == "" {
			if err == nil {
				err = errStill
			}
			return "", nil, err
		}
		next = n
		return TaskState, map[string]any{"from": Waiting, "next": n, "by": "dispatcher"}, nil
	})
	if errors.Is(err, errStill) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.beginNext(ctx, t, next)
	return true, nil
}

// errStill: nothing to do yet (an act that writes nothing).
var errStill = errors.New("still waiting")

// Held is the task a session handed over that no session has taken yet
// (held for the owner at a limit, or then for room): a message for the
// session waits, and is sent on when one takes it (Continued).
func (s *Service) Held(ctx context.Context, id string) (string, bool, error) {
	ss, ok, err := s.Store.Session(ctx, id)
	if err != nil || !ok || ss.Ended.IsZero() {
		return "", false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok || Finished(t.State) || !heldOver(t) || latest(t) != id {
		return "", false, err
	}
	return t.ID, true, nil
}

// Successor is the session that took a task over from a session that
// handed it over, for a message to the old one: the task's latest, if it
// is live and the task is not finished.
func (s *Service) Successor(ctx context.Context, id string) (string, bool, error) {
	ss, ok, err := s.Store.Session(ctx, id)
	if err != nil || !ok || ss.Ended.IsZero() {
		return "", false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok || Finished(t.State) || len(t.Handovers) == 0 {
		return "", false, err
	}
	l := latest(t)
	if l == id {
		return "", false, nil
	}
	ls, ok, err := s.Store.Session(ctx, l)
	if err != nil || !ok || !ls.Ended.IsZero() {
		return "", false, err
	}
	return l, true, nil
}
