package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// The hand-over (ADR 0099): a session at its second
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

func (s *Service) cutAfter() time.Duration {
	if s.CutAfter > 0 {
		return s.CutAfter
	}
	return 10 * time.Minute
}

func (s *Service) maxHandovers() int {
	if s.MaxHandovers > 0 {
		return s.MaxHandovers
	}
	return 5
}

// capped says a task's next hand-over is past the cap: it escalates the
// task rather than go on by itself.
func (s *Service) capped(t Task) bool { return len(t.Handovers)-t.HandoverBase >= s.maxHandovers() }

// limitOf is the highest task of t's chain, t and its ancestors, whose
// tree has spent its budget or whose deadline has passed: why (budget or
// deadline), in words as for t's session, and its id; "" when none is.
// A budget holds the whole tree under it, so a task is held by any
// ancestor's as well as its own.
func (s *Service) limitOf(tx Tx, t Task, now time.Time) (why, words, over string, err error) {
	chain := []Task{t}
	for c := t; c.Parent != ""; {
		p, ok, err := tx.Task(c.Parent)
		if err != nil {
			return "", "", "", err
		}
		if !ok {
			break
		}
		chain, c = append(chain, p), p
	}
	for i := len(chain) - 1; i >= 0; i-- {
		c, own := chain[i], i == 0
		if c.Budget > 0 {
			used, err := treeUsage(tx, c)
			if err != nil {
				return "", "", "", err
			}
			if used >= c.Budget {
				if own {
					return ByBudget, fmt.Sprintf("its task's budget is spent (%d of %d weighted tokens)", used, c.Budget), c.ID, nil
				}
				return ByBudget, fmt.Sprintf("the budget of task %s, which its task is under, is spent by that task's tree (%d of %d weighted tokens)", c.ID, used, c.Budget), c.ID, nil
			}
		}
		if !c.Deadline.IsZero() && !now.Before(c.Deadline) {
			if own {
				return ByDeadline, fmt.Sprintf("its task's deadline (%s) has passed", c.Deadline.Format(time.RFC3339)), c.ID, nil
			}
			return ByDeadline, fmt.Sprintf("the deadline of task %s (%s), which its task is under, has passed", c.ID, c.Deadline.Format(time.RFC3339)), c.ID, nil
		}
	}
	return "", "", "", nil
}

// dueWhy is why a task's live session is to hand over now, in words, and
// the task whose limit holds it; "" when it is not. A limit comes before
// compactions: it holds the task.
func (s *Service) dueWhy(tx Tx, t Task, ss Session, now time.Time) (string, string, string, error) {
	why, words, over, err := s.limitOf(tx, t, now)
	if err != nil || why != "" {
		return why, words, over, err
	}
	// An owner's conversation keeps its session however often it compacts
	// (ADR 0118): he comes back to the one he left.
	if ss.Compactions >= s.handoverAt() && !t.Conversation() {
		return ByCompactions, fmt.Sprintf("its harness has compacted the conversation %d times", ss.Compactions), "", nil
	}
	return "", "", "", nil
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
// is asked for a hand-over, a message from the dispatcher that wakes it
// (asked again, at a limit, if it was asked for compactions before). One
// asked that gave none within HandoverWait, and is not in a turn, is
// handed over by the dispatcher with what it has; one asked at a budget
// or a deadline that is in a turn CutAfter after it was asked is handed
// over too, and its pod stopped: its turn is cut, not failed. It gives
// how many it asked and handed over.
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
		var ask *HandoverAsk
		if ss.HandoverAsked == nil || !limited(ss.HandoverAsked.Why) {
			if ask, err = s.ask(ctx, ss.ID, t.ID); err != nil {
				return asked, handed, err
			}
		}
		if ask != nil {
			asked++
			if s.Tell != nil {
				if err := s.Tell(ctx, message.SessionAddress(ss.ID), s.askWords(t, *ask)); err != nil {
					// Nothing wakes it then: the dispatcher hands over after the wait.
					s.log("a session was not told to hand its task over", "session", ss.ID, "task", t.ID, "error", err)
				}
			}
			continue
		}
		if ss.HandoverAsked == nil {
			continue
		}
		// Reckoned from its wrap-up turn's start, at a limit: a session
		// idle when asked, whose wake waited, still has the whole of it.
		from := ss.HandoverAsked.At
		if ss.HandoverAsked.Turn.After(from) {
			from = ss.HandoverAsked.Turn
		}
		waited := now.Sub(from)
		cut := limited(ss.HandoverAsked.Why) && ss.Activity == Turn && waited >= s.cutAfter()
		if !cut && (waited < s.handoverWait() || ss.Activity == Turn) {
			continue
		}
		if _, err := s.handOver(ctx, actor{who: "dispatcher", owns: true}, t.ID, ss.ID, s.unwritten(t, ss), cut, nil); errors.Is(err, errWithdrawn) {
			continue
		} else if err != nil {
			s.log("a session that gave no hand-over was not handed over", "session", ss.ID, "task", t.ID, "error", err)
			continue
		}
		if cut {
			s.stop(ctx, []string{ss.ID})
		}
		handed++
	}
	return asked, handed, nil
}

// ask records the dispatcher's request that a task's latest session hand
// it over, when it is due and not asked yet, or was asked for compactions
// and is now at a limit; it gives the request it made, nil for none.
func (s *Service) ask(ctx context.Context, session, task string) (*HandoverAsk, error) {
	var ask *HandoverAsk
	err := s.Store.Update(ctx, func(tx Tx) error {
		cur, ok, err := tx.Session(session)
		if err != nil || !ok || !cur.Ended.IsZero() || (cur.HandoverAsked != nil && limited(cur.HandoverAsked.Why)) {
			return err
		}
		t, ok, err := tx.Task(task)
		if err != nil || !ok || Finished(t.State) || latest(t) != cur.ID {
			return err
		}
		why, words, over, err := s.dueWhy(tx, t, cur, tx.Now())
		if err != nil || why == "" || (cur.HandoverAsked != nil && !limited(why)) {
			return err
		}
		data := map[string]any{"why": why, "words": words}
		if over != "" {
			data["over"] = over
		}
		if cur.HandoverAsked != nil {
			data["before"] = cur.HandoverAsked.Why
		}
		ask = &HandoverAsk{At: tx.Now(), Why: why, Words: words, Over: over}
		cur.HandoverAsked, cur.Changed = ask, tx.Now()
		if err := tx.PutSession(cur); err != nil {
			return err
		}
		return sessionEvent(tx, SessionPrefix+KindHandoverAsked, cur, data)
	})
	return ask, err
}

// askWords is the dispatcher's request for a hand-over.
func (s *Service) askWords(t Task, a HandoverAsk) string {
	next := "Your task goes on at once in a new session, which takes over this session's volume: /session/work as you leave it."
	switch {
	case limited(a.Why):
		return s.wrapUpWords(t, a)
	case s.capped(t):
		next = fmt.Sprintf("Your task has been handed over %d times since it was last let go on, as many as the installation lets it go on by itself (sessions.handover.max), so it then waits for %s, who is given your hand-over as its status: "+
			"commit and push what is not pushed, and say in it what more the task needs to finish and why.", len(t.Handovers)-t.HandoverBase, giverWords(t))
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

// wrapUpWords is the request at a budget or a deadline: one turn to wrap
// up, so that nothing is left half-done, and who reads the status.
func (s *Service) wrapUpWords(t Task, a HandoverAsk) string {
	over := a.Over
	if over == "" {
		over = t.ID
	}
	reader := "the owner, who decides whether it goes on and with how much more"
	if over != t.ID {
		reader = fmt.Sprintf("whoever gives task %s more (its limit holds yours)", over)
	} else if t.Parent != "" {
		reader = fmt.Sprintf("the session of your parent task %s, which may give it more from its own (the owner only if it cannot)", t.Parent)
	}
	return fmt.Sprintf("The platform asks this session to wrap up task %s: %s.\n\n"+
		"This is your wrap-up turn. Start no new work on the task; leave it so that nothing is half-done: "+
		"commit and push what you have (a branch of its own is fine), stop cleanly what you started, settle or leave word on children, "+
		"then write your status as a hand-over: what is done, what is left, where things are (files, branches, pull requests, children, timed messages you asked for), "+
		"and what more the task needs to finish and why (budget, time). Give it with:\n\n"+
		"  dispatcher task handover %s --file FILE   (or - for standard input)\n\n"+
		"It goes to %s, and the next session starts from it when the task goes on; this session ends when it is given, so end your turn right after. "+
		"If this session is still in a turn %s after its wrap-up turn began, the dispatcher hands over for it with what its records say and stops its pod. "+
		"If none is given within %s, the dispatcher hands over with what it has.",
		t.ID, a.Words, t.ID, reader, s.cutAfter(), s.handoverWait())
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
	fmt.Fprintf(&b, "Its conversation is %s.jsonl under /session/projects, on the volume you take over if it passed to you; its last turn's stream is /session/turns/%s.jsonl.\n", ss.ID, ss.ID)
	return b.String()
}

// Handover is a session's hand-over of its own task: it ends the session
// and starts the next (at a compaction), or holds the task for the owner
// (at a budget or deadline). tier, where given, is the tier the next
// session starts on, on that tier's harness (ADR 0148, decision 12); empty,
// the next keeps this one's profile.
func (s *Service) Handover(ctx context.Context, c message.Caller, session, id, text, tier string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	if a.task == "" || a.task != id {
		return Task{}, fmt.Errorf("%w: a task is handed over by its own session", ErrForbidden)
	}
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if ok && t.Conversation() {
		// He comes back to the session he left (ADR 0118).
		return Task{}, fmt.Errorf("%w: task %s is the owner's conversation %s, whose session he comes back to: it is not handed over; what is long is compacted (/compact), and work for the background is a child (dispatcher task create)", ErrForbidden, t.ID, t.Name)
	}
	var on *onward
	if tier != "" && ok {
		ss, _, err := s.Store.Session(ctx, a.session)
		if err != nil {
			return Task{}, err
		}
		if on, err = s.onward(ctx, a, t, ss.Profile, tier); err != nil {
			return Task{}, err
		}
	}
	return s.handOver(ctx, a, id, a.session, text, false, on)
}

// handOver ends a task's latest session with a hand-over, and starts the
// next or holds the task. cut: the dispatcher stopped the session in its
// turn at a limit, on record as such.
//
// on, where not nil, is the tier the next session starts on (a hand-over
// that names one).
func (s *Service) handOver(ctx context.Context, a actor, id, from, text string, cut bool, on *onward) (Task, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return Task{}, fmt.Errorf("%w: a hand-over says what is done, what is left and where things are", ErrInvalid)
	case len(text) > 32<<10:
		return Task{}, fmt.Errorf("%w: a hand-over is at most 32 KiB; put more in a file in /session/work and name it", ErrInvalid)
	}
	var next, heldWords string
	var withdrawn, held, capped bool
	var given Handover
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
		why, words, over := ByOwn, "given by the session unasked", ""
		if ss.HandoverAsked != nil {
			why, words, over = ss.HandoverAsked.Why, ss.HandoverAsked.Words, ss.HandoverAsked.Over
		}
		// A limit is read again: the owner may have lifted it since.
		if limited(why) {
			lw, lwords, lover, err := s.limitOf(tx, *t, now)
			switch {
			case err != nil:
				return "", nil, err
			case lw != "":
				why, words, over = lw, lwords, lover
			case a.task == "":
				// The dispatcher's own hand-over of a request no limit holds
				// now: the request is withdrawn, and the session goes on.
				withdrawn = true
				return "", nil, withdraw(tx, &ss)
			default:
				why, words, over = ByOwn, "given by the session after the limit it was asked at was lifted", ""
			}
		}
		h := Handover{From: ss.ID, At: now, Why: why, By: a.who, Text: text}
		ss.Ended, ss.EndReason, ss.Changed = now, "handed its task over: "+words, now
		data := map[string]any{"from": ss.ID, "why": why, "by": a.who, "bytes": len(text)}
		if on != nil {
			on.put(&h, ss.Profile, data)
		}
		if cut {
			ss.Cut, ss.EndReason = why, fmt.Sprintf("its turn was cut at its task's limit, %s after it was asked to hand over: %s", s.cutAfter(), words)
			data["cut"] = true
			if err := sessionEvent(tx, SessionPrefix+"cut", ss, map[string]any{"why": why, "words": words, "asked": ss.HandoverAsked.At}); err != nil {
				return "", nil, err
			}
		}
		switch {
		case limited(why):
			if over == "" {
				over = t.ID
			}
			if err := holdAt(tx, t, words, over); err != nil {
				return "", nil, err
			}
			a.intervene(t, now, t.State+": "+words)
			// Told to whoever gives more, with the status, by the task
			// whose own limit it is; those under it its limit holds are not.
			held, heldWords = over == t.ID, words
		case s.capped(*t):
			n := len(t.Handovers) - t.HandoverBase + 1
			s.holdCapped(t, n)
			a.intervene(t, now, fmt.Sprintf("%s: handed over %d times", t.State, n))
			data["capped"] = true
			held, capped, heldWords = true, true, fmt.Sprintf("has been handed over %d times since it was last let go on (sessions.handover.max: %d)", n, s.maxHandovers())
		default:
			n, err := s.continueIn(tx, t, &ss, &h)
			switch {
			case errors.Is(err, errStorageBusy):
				// Held for its storage: StartHeld goes on once the step is done.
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
		if err := sessionEvent(tx, SessionPrefix+"ended", ss, map[string]any{"reason": ss.EndReason, "next": h.To}); err != nil {
			return "", nil, err
		}
		t.Handovers = append(t.Handovers, h)
		given = h
		data["to"], data["volume"] = h.To, h.Volume
		return TaskHandover, data, nil
	})
	if err != nil {
		return t, err
	}
	if withdrawn {
		s.tellWithdrawn(ctx, t, from)
		return t, errWithdrawn
	}
	if held {
		if !capped {
			heldWords = limitWords(heldWords)
		}
		s.tellHeld(ctx, t, heldWords, given, capped)
	}
	return s.beginNext(ctx, t, next), nil
}

// limitWords says a task's own limit as its giver is told it.
func limitWords(words string) string {
	return "reached its limit: " + strings.TrimPrefix(words, "its task's ")
}

// errWithdrawn: the dispatcher's hand-over found no limit holding the task
// now, and withdrew its request instead.
var errWithdrawn = errors.New("the request was withdrawn: no limit holds the task now")

// heldWaits is what a task held at a limit waits on: the task to extend.
func heldWaits(words, over string) string {
	return fmt.Sprintf("%s; its session handed over, and the next starts with that when the owner gives more: dispatcher task extend %s --budget N|--deadline T", words, over)
}

// withdraw takes back the dispatcher's request that a session hand over, in
// a transaction, on record.
func withdraw(tx Tx, ss *Session) error {
	why := ss.HandoverAsked.Why
	ss.HandoverAsked, ss.Changed = nil, tx.Now()
	if err := tx.PutSession(*ss); err != nil {
		return err
	}
	return sessionEvent(tx, SessionPrefix+"handover.withdrawn", *ss, map[string]any{"why": why, "words": "no limit holds its task now"})
}

// tellWithdrawn tells a session its request to hand over is withdrawn.
func (s *Service) tellWithdrawn(ctx context.Context, t Task, session string) {
	if s.Tell == nil {
		return
	}
	body := fmt.Sprintf("The platform withdraws its request that this session hand task %s over: the owner has lifted the limit it was asked at, and no limit holds the task now. Go on with it; do not hand it over.", t.ID)
	if err := s.Tell(ctx, message.SessionAddress(session), body); err != nil {
		s.log("a session was not told its hand-over request was withdrawn", "session", session, "task", t.ID, "error", err)
	}
}

// nextProfile is the profile of the session that takes a task over: the
// last one's whole, less what a first start fills in (the image's digest,
// the harness, its flags and MCP servers); the task's scope over the last
// one's, which mends a hand-over made before the scope was copied. Where
// the hand-over named a tier, the next session's model, effort, tier and
// harness are that tier's as they were then (ADR 0148, decision 12), and
// answered names the tier they fit.
func nextProfile(t Task, last Profile, h Handover, answered func(model, effort, asked string) string) Profile {
	p := last
	p.ImageDigest, p.Harness, p.Flags, p.MCP = "", "", nil, nil
	if t.Scope != "" {
		p.Scope = t.Scope
	}
	if h.Tier != "" {
		p.Split = nil
		p.Follow = modeltier.Follow{}
		p.Model, p.Effort, p.TierAsked, p.HarnessName = h.Model, h.Effort, h.Tier, h.Harness
		p.TierAnswered = answered(h.Model, h.Effort, h.Tier)
	}
	return p
}

// continueIn starts the session that takes a task over from ss, which has
// ended or is ending: its model and effort, and its volume when it still
// has one that no step of the tiers is copying, restoring or deleting (the
// platform's compaction, a turn of the session's own, touches no files).
//
// While a step of the tiers is in flight on ss's storage (a copy, a
// delete, a restore) it starts none: errStorageBusy, and the task waits
// for that step (storageWaits), not a new session on an empty volume
// (review M4).
func (s *Service) continueIn(tx Tx, t *Task, ss *Session, h *Handover) (Session, error) {
	if storageBusy(*ss) {
		return Session{}, errStorageBusy
	}
	p := nextProfile(*t, ss.Profile, *h, s.Tiers.Answered)
	if h.Tier != "" {
		// The task runs on the tier named from now: a child that inherits
		// its model inherits this, and a session started again from its
		// record starts on it. What it ran on before is kept for the
		// counts of work on the strongest model.
		t.RanStrong = t.RanStrong || s.countsHard(*t)
		t.changeTier(h.Tier)
		t.HardRequest = h.HardRequest
		p.Follow.Group = s.Tiers[h.Tier].Group
		t.Follow = p.Follow
		t.Model, t.Effort, t.HarnessName = h.Model, h.Effort, h.Harness
	}
	data := map[string]any{"after": ss.ID}
	movable := ss.Volume != "" && (ss.Tiering == nil || ss.Tiering.Op == "" || ss.Tiering.Op == "compact") &&
		(ss.Tier == TierPod || ss.Tier == TierHeld || ss.Tier == TierHot)
	if movable {
		data["volume"] = ss.Volume
	}
	// Gone cold (before the task was held, or while it waited before
	// the rule that keeps it): the next is restored from that copy.
	restored := !movable && ss.Tier == TierCold && ss.Cold != nil && ss.Cold.Snapshot != "" &&
		(ss.Tiering == nil || ss.Tiering.Op == "" || ss.Tiering.Op == "compact")
	if restored {
		data["from_copy"] = ss.Cold.Snapshot
	}
	n, err := s.startIn(tx, t, p, data)
	if err != nil {
		return n, err
	}
	switch {
	case movable:
		n.Volume, h.Volume = ss.Volume, ss.Volume
		n.VolumeFrom = append(slices.Clone(ss.VolumeFrom), ss.ID)
		ss.Volume, ss.PassedTo = "", n.ID
		if ss.Tier == TierHot {
			ss.Tier = TierPassed
		}
		if err := tx.PutSession(n); err != nil {
			return n, err
		}
	case restored:
		// Its volume is the copy, restored when its pod is to start.
		c := *ss.Cold
		if c.Session == "" {
			c.Session = ss.ID
		}
		n.Tier, n.Cold, h.FromCopy = TierCold, &c, c.Snapshot
		if err := tx.PutSession(n); err != nil {
			return n, err
		}
	}
	h.To = n.ID
	return n, nil
}

// errStorageBusy: the session a task goes on from has a step of the tiers
// in flight on its storage; the next session waits for it.
var errStorageBusy = errors.New("its last session's storage is in a step of the tiers")

// storageBusy says a step of the tiers that moves a session's storage is
// in flight: its volume is neither to be passed on nor its cold copy
// restored from until it ends. The platform's compaction touches no files.
func storageBusy(ss Session) bool {
	return ss.Tiering != nil && ss.Tiering.Op != "" && ss.Tiering.Op != "compact"
}

// storageWaits is what a task waits on while its last session's storage
// is in a step: StartHeld continues it once the step is done.
func storageWaits(ss Session) string {
	return fmt.Sprintf("%s%s%s is in a step of the tiers (%s, since %s); the next session takes it over once that is done",
		WaitsRoom, waitsStorage, short(ss.ID), ss.Tiering.Op, ss.Tiering.Started.UTC().Format("15:04 UTC"))
}

// waitsStorage follows WaitsRoom in what a task waits on while its last
// session's storage is in a step (storageWaits): a wait for the step, not
// for room, which takes no place in its agent's order of waits for room.
const waitsStorage = "the storage of its last session "

// waitsForStorage says a task waits for its last session's storage step
// (storageWaits).
func waitsForStorage(t Task) bool {
	return t.State == Waiting && strings.HasPrefix(t.Waits, WaitsRoom+waitsStorage)
}

// beginNext starts the pod of a task's new session, if there is one (its
// room was looked at as it was recorded); a start that fails escalates the
// task, as a first session's does.
func (s *Service) beginNext(ctx context.Context, t Task, next string) Task {
	if next == "" || s.Starter == nil {
		return t
	}
	if s.Continued != nil && len(t.Handovers) > 0 {
		// What waited for the sessions before it (the one that handed
		// over, and any earlier, whose messages waited while the task was
		// held) goes on to this one.
		defer func() {
			for _, from := range t.Sessions {
				if from == next {
					continue
				}
				if err := s.Continued(ctx, from, next); err != nil {
					s.log("messages for a session that handed over were not sent on", "session", from, "error", err)
				}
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

// Extend gives a task more budget or a later deadline, as the owner or
// his machine (or a parent's session: Grant); a task held after a
// hand-over goes on once no limit holds it.
func (s *Service) Extend(ctx context.Context, c message.Caller, id string, budget int64, deadline time.Time) (Task, error) {
	return s.Grant(ctx, c, "", id, More{Budget: budget, Deadline: deadline})
}

// carryDeadline moves to a task's new deadline the deadline of the tasks
// under it that took its old one, or that would be past its new one, and
// of theirs in turn.
func carryDeadline(tx Tx, id string, was, to time.Time) error {
	kids, err := tx.Children(id)
	if err != nil {
		return err
	}
	for _, k := range kids {
		old := k.Deadline
		if Finished(k.State) || old.Equal(to) || !(old.Equal(was) || old.IsZero() || old.After(to)) {
			continue
		}
		k.Deadline, k.DeadlineFrom, k.Changed = to, tx.Now(), tx.Now()
		if err := tx.PutTask(k); err != nil {
			return err
		}
		if err := taskEvent(tx, TaskExtended, k, map[string]any{"deadline": to, "was": old, "by": "dispatcher", "with": id}); err != nil {
			return err
		}
		if err := carryDeadline(tx, k.ID, old, to); err != nil {
			return err
		}
	}
	return nil
}

// withdrawUnder withdraws the requests to hand over at a limit made of the
// sessions of a task and those under it that no limit holds now, and tells
// each session; it says whether it told the task's own.
func (s *Service) withdrawUnder(ctx context.Context, id string) (told bool) {
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil || !ok || Finished(t.State) {
		return false
	}
	if l := latest(t); l != "" {
		var done bool
		err := s.Store.Update(ctx, func(tx Tx) error {
			ss, ok, err := tx.Session(l)
			if err != nil || !ok || !ss.Ended.IsZero() || ss.HandoverAsked == nil || !limited(ss.HandoverAsked.Why) {
				return err
			}
			tt, ok, err := tx.Task(id)
			if err != nil || !ok || latest(tt) != l {
				return err
			}
			if why, _, _, err := s.limitOf(tx, tt, tx.Now()); err != nil || why != "" {
				return err
			}
			done = true
			return withdraw(tx, &ss)
		})
		if err != nil {
			s.log("a hand-over request no limit holds was not withdrawn", "task", id, "session", l, "error", err)
		} else if done {
			s.tellWithdrawn(ctx, t, l)
			told = true
		}
	}
	kids, err := s.Children(ctx, id)
	if err != nil {
		s.log("the tasks under an extended task were not looked at", "task", id, "error", err)
		return told
	}
	for _, k := range kids {
		s.withdrawUnder(ctx, k.ID)
	}
	return told
}

// continueUnder continues the tasks under a task that an extension of it
// may have freed: held after a hand-over at a limit, escalated, and held
// by no limit now. One still held by a limit of its own is set to name
// the task that holds it now; it gives those, in words for the owner.
func (s *Service) continueUnder(ctx context.Context, id string) []string {
	kids, err := s.Children(ctx, id)
	if err != nil {
		s.log("the tasks under an extended task were not looked at", "task", id, "error", err)
		return nil
	}
	var held []string
	for _, k := range kids {
		if Finished(k.State) {
			continue
		}
		var next, still, own string
		waiting, err := s.waitingOf(ctx, k.Agent)
		if err != nil {
			s.log("the tasks waiting for room were not read", "agent", k.Agent, "error", err)
		}
		k, err := s.act(ctx, k.ID, func(tx Tx, t *Task) (string, map[string]any, error) {
			n := len(t.Handovers)
			if !heldForMore(*t) || !limited(t.Handovers[n-1].Why) && !limited(t.Handovers[n-1].HeldAt) {
				return "", nil, nil
			}
			was := t.State
			why, words, over, err := s.limitOf(tx, *t, tx.Now())
			if err != nil {
				return "", nil, err
			}
			if why != "" {
				ws, ww := t.State, t.Waits
				// HeldBy: the task that held it; the words, for a record from
				// before the field.
				before := t.HeldBy
				if before == "" && strings.Contains(ww, "extend "+t.ID+" ") {
					before = t.ID
				}
				if over == t.ID && before != t.ID {
					// Held now by its own limit, where another's held it: told
					// to its own giver with its hand-over, as a new hold is.
					own = words
				} else {
					still = fmt.Sprintf("- %s (%s): %s; dispatcher task extend %s --budget N|--deadline T", t.ID, t.Title, words, over)
				}
				if err := holdAt(tx, t, words, over); err != nil {
					return "", nil, err
				}
				if t.State != ws || t.Waits != ww {
					return TaskState, map[string]any{"from": was, "waits": t.Waits, "by": "dispatcher", "extended": id}, nil
				}
				return "", nil, nil
			}
			nx, err := s.continueHeld(tx, t, waiting)
			if err != nil {
				return "", nil, err
			}
			next = nx
			return TaskState, map[string]any{"from": was, "next": nx, "waits": t.Waits, "by": "dispatcher", "extended": id}, nil
		})
		if err != nil {
			s.log("a task held under an extended task was not continued", "task", k.ID, "extended", id, "error", err)
			continue
		}
		if still != "" {
			held = append(held, still)
		}
		if own != "" {
			s.tellHeld(ctx, k, limitWords(own), k.Handovers[len(k.Handovers)-1], false)
		}
		s.beginNext(ctx, k, next)
		held = append(held, s.continueUnder(ctx, k.ID)...)
	}
	return held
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
// it), the hand-over still open. It takes its place in its agent's order
// of waits for room (ADR 0145), among waiting (its agent's
// tasks, read before the transaction): a task that waits for room
// already from when it began to, any other (held at a limit, or for its
// storage, until now) as a wait that begins now.
func (s *Service) continueHeld(tx Tx, t *Task, waiting []Task) (string, error) {
	now := tx.Now()
	live, err := tx.LiveSessions(t.Agent)
	if err != nil {
		return "", err
	}
	ss, ok, err := tx.Session(latest(*t))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: task %s's latest session %s", ErrNotFound, t.ID, short(latest(*t)))
	}
	if storageBusy(ss) {
		// It waits for the step first, which holds no place.
		t.State, t.Waits = Waiting, storageWaits(ss)
		return "", nil
	}
	since := now
	if waitsForRoom(*t) {
		since = roomSinceOf(*t)
	}
	a := aheadOf(roomOrder(waiting, live, now), t.ID, since)
	if why, _ := s.roomWhy(live, t.Agent, t.ID, a); why != "" {
		if !waitsForRoom(*t) {
			t.RoomSince = now
		}
		t.State, t.Waits = Waiting, WaitsRoom+why
		return "", nil
	}
	n := len(t.Handovers)
	h := t.Handovers[n-1]
	ns, err := s.continueIn(tx, t, &ss, &h)
	if errors.Is(err, errStorageBusy) {
		t.State, t.Waits = Waiting, storageWaits(ss)
		return "", nil
	}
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
	t.State, t.Waits, t.HeldBy, t.RoomSince = Open, "", "", time.Time{}
	t.HandoverBase = len(t.Handovers)
	return ns.ID, nil
}

// continueWaiting continues a task held after a hand-over that waited for
// room, now that there is some: StartHeld's, for such a task.
func (s *Service) continueWaiting(ctx context.Context, id string) (bool, error) {
	var next string
	t0, ok, err := s.Store.Task(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	waiting, err := s.waitingOf(ctx, t0.Agent)
	if err != nil {
		return false, err
	}
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if t.State != Waiting || !strings.HasPrefix(t.Waits, WaitsRoom) || !heldOver(*t) {
			return "", nil, errStill
		}
		storage := waitsForStorage(*t)
		n, err := s.continueHeld(tx, t, waiting)
		if err != nil {
			return "", nil, err
		}
		if n == "" {
			if storage != waitsForStorage(*t) {
				// Its step done, it waits for room from now, or the other
				// way: on record, so that it keeps its place, or holds none.
				return TaskState, map[string]any{"from": Waiting, "waits": t.Waits, "by": "dispatcher"}, nil
			}
			return "", nil, errStill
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
	return next != "", nil
}

// errStill: nothing to do yet (an act that writes nothing).
var errStill = errors.New("still waiting")

// Held is the task a session handed over that no session has taken yet
// (held for the owner at a limit, or then for room): a message for the
// session, or for any of the task's sessions before it, waits, and is
// sent on when one takes it (Continued).
func (s *Service) Held(ctx context.Context, id string) (string, bool, error) {
	ss, ok, err := s.Store.Session(ctx, id)
	if err != nil || !ok || ss.Ended.IsZero() {
		return "", false, err
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil || !ok || Finished(t.State) || !heldOver(t) {
		return "", false, err
	}
	return t.ID, true, nil
}

// HeldFrom says a task is held after its latest session, id, handed it
// over: that session's volume is kept for the next (the tiers do not take
// it cold), however long the owner takes.
func HeldFrom(t Task, id string) bool {
	return !Finished(t.State) && heldOver(t) && latest(t) == id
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
