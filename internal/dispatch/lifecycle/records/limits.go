package records

import (
	"context"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// What happens when legitimate work reaches a limit (ADR 0102):
// a session is warned before a budget or a deadline, given a turn to
// wrap up at it, and held for whoever may give more, which is its
// parent's session for a child and the owner only for a top-level task,
// told with the session's status. A session asks for more itself (Ask),
// and a parent's session gives a child more from its own remainder
// (Grant); the agent that made a top-level task on the owner's behalf
// gives it more within its addsBudget (ADR 0137).

// AskEvery is how often a task's session may ask for more while it has
// not been given any.
const AskEvery = time.Hour

// More is what a task is given, or asks for: a new budget (weighted
// tokens, the whole budget, not an addition), a later deadline, and how
// many children, and children on the strongest model, it may have.
type More struct {
	Budget   int64     `json:"budget,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	Children int       `json:"children,omitempty"`
	Hard     int       `json:"hard,omitempty"`
}

func (m More) empty() bool {
	return m.Budget == 0 && m.Deadline.IsZero() && m.Children == 0 && m.Hard == 0
}

// lifts says the grant can lift a limit that holds a task (a budget or a
// deadline).
func (m More) lifts() bool { return m.Budget > 0 || !m.Deadline.IsZero() }

func (m More) words() string {
	var w []string
	if m.Budget > 0 {
		w = append(w, fmt.Sprintf("a budget of %d weighted tokens", m.Budget))
	}
	if !m.Deadline.IsZero() {
		w = append(w, "a deadline of "+m.Deadline.UTC().Format(time.RFC3339))
	}
	if m.Children > 0 {
		w = append(w, fmt.Sprintf("%d children", m.Children))
	}
	if m.Hard > 0 {
		w = append(w, fmt.Sprintf("%d children on the strongest model", m.Hard))
	}
	return strings.Join(w, ", ")
}

func (m More) flags() string {
	var w []string
	if m.Budget > 0 {
		w = append(w, fmt.Sprintf("--budget %d", m.Budget))
	}
	if !m.Deadline.IsZero() {
		w = append(w, "--deadline "+m.Deadline.UTC().Format(time.RFC3339))
	}
	if m.Children > 0 {
		w = append(w, fmt.Sprintf("--children %d", m.Children))
	}
	if m.Hard > 0 {
		w = append(w, fmt.Sprintf("--strongest %d", m.Hard))
	}
	return strings.Join(w, " ")
}

// WrappingUp says a session was asked to hand over at a limit and has
// not yet: its wrap-up turn is one short turn, which the agent's room
// (sessions.maxLive) does not hold back.
func WrappingUp(s Session) bool {
	return s.Ended.IsZero() && s.HandoverAsked != nil && limited(s.HandoverAsked.Why)
}

// TurnStarted marks, on a session asked to hand over at a limit, the
// start of its wrap-up turn: the first turn after the request, from
// which its cut is reckoned. The runner calls it as a turn starts.
func TurnStarted(s *Session, now time.Time) {
	if WrappingUp(*s) && s.HandoverAsked.Turn.IsZero() && now.After(s.HandoverAsked.At) {
		s.HandoverAsked.Turn = now
	}
}

// reader is what giver reads: a transaction, or the store.
type reader interface {
	Task(id string) (Task, bool, error)
	Session(id string) (Session, bool, error)
}

type storeReader struct {
	ctx context.Context
	s   Store
}

func (r storeReader) Task(id string) (Task, bool, error)       { return r.s.Task(r.ctx, id) }
func (r storeReader) Session(id string) (Session, bool, error) { return r.s.Session(r.ctx, id) }

// giver is who gives a task more: its parent's latest session while the
// parent is open and that session has not ended, else the owner. It gives
// the address, and the parent when it is the parent's session.
func giver(r reader, t Task) (string, *Task, error) {
	if t.Parent == "" {
		return message.Owner, nil, nil
	}
	p, ok, err := r.Task(t.Parent)
	if err != nil || !ok || Finished(p.State) || latest(p) == "" {
		return message.Owner, nil, err
	}
	ps, ok, err := r.Session(latest(p))
	if err != nil || !ok || !ps.Ended.IsZero() {
		return message.Owner, nil, err
	}
	return message.SessionAddress(ps.ID), &p, nil
}

// giverWords names who gives a task more, as its session is told.
func giverWords(t Task) string {
	if t.Parent == "" {
		return "the owner"
	}
	return fmt.Sprintf("the session of its parent task %s (the owner if it has none)", t.Parent)
}

// childLimitWords is the refusal of a child past its parent's limit, with
// how to go on.
func (s *Service) childLimitWords(r reader, p Task, n int) string {
	limit := fmt.Sprintf("sessions.maxChildren: %d", s.maxChildren())
	if p.ChildLimit > 0 {
		limit = fmt.Sprintf("raised to %d for it", p.ChildLimit)
	}
	if p.Conversation() {
		return fmt.Sprintf("task %s has %d children not yet ended, as many as it may have at once (%s; a child that ended frees its place). "+
			"To go on: wait for one to end, or cancel one (dispatcher task cancel ID), or ask the owner for more: dispatcher task ask %s --children N 'WHY'",
			p.ID, n, limit, p.ID)
	}
	return fmt.Sprintf("task %s has had %d children, as many as it may have (%s; every child it had counts, cancelled ones too). "+
		"To go on: do the rest of the work in this session (collect the children that finished, whose results are yours), "+
		"or ask for more, saying what is done, what is left and why more children: dispatcher task ask %s --children N 'WHY'. "+
		"That goes to %s, who raises it with dispatcher task extend %s --children N",
		p.ID, n, limit, p.ID, giverWords(p), p.ID)
}

// hardWords is the refusal of a child on the strongest model past both
// its parent's own and its agent's grant.
func (s *Service) hardWords(p Task, own int, who string, granted, allowed int) string {
	mine := fmt.Sprintf("task %s may make %d children on the strongest model and has made %d", p.ID, s.hardLimit(p), own)
	if s.hardLimit(p) == 0 && s.strong(p.Model) {
		mine = fmt.Sprintf("task %s runs on the strongest model itself, so makes none of its own", p.ID)
	}
	return fmt.Sprintf("%s, and %s has made %d children on it under its agent's grant in the last 24 hours, all the grant gives (hardChildren: %d). "+
		"Name another model; or, if a decision is still the owner's to make, escalate it (dispatcher task state %s escalated 'THE QUESTION, THE OPTIONS, WHAT YOU RECOMMEND'); "+
		"or ask the owner for more: dispatcher task ask %s --strongest N 'WHY'",
		mine, who, granted, allowed, p.ID, p.ID)
}

// tellDecision tells the owner, and the parent's session, that a decision
// child's session escalated it.
func (s *Service) tellDecision(ctx context.Context, t Task, why string) {
	if s.Tell == nil {
		return
	}
	sess := latest(t)
	body := fmt.Sprintf("Decision task %s (%s), given to the strongest model because the session of task %s could not decide it after gathering data, is escalated to you by its session: %s\n\n"+
		"What it was given is the task's brief (dispatcher task show %s). Answer it with a message to its session (dispatcher send session/%s 'YOUR ANSWER'): "+
		"it takes your word, finishes the task with it, and its parent goes on. To end it instead: dispatcher task cancel %s 'WHY'.",
		t.ID, t.Title, t.Parent, why, t.ID, sess, t.ID)
	if err := s.Tell(ctx, message.Owner, body); err != nil {
		s.log("the owner was not told of an escalated decision", "task", t.ID, "error", err)
	}
	to, _, err := giver(storeReader{ctx, s.Store}, t)
	if err != nil || to == message.Owner {
		return
	}
	body = fmt.Sprintf("Your decision child %s (%s) was escalated to the owner by its session: %s\nIt waits for him. Go on with what does not depend on it, or wait for it (dispatcher task state %s waiting 'the owner, on decision %s'); its end wakes you.",
		t.ID, t.Title, why, t.Parent, t.ID)
	// It quotes the child's session: the dispatcher's word, carrying what
	// the child did (ADR 0127).
	r := s.woke(ctx, message.RootDispatcher, "the escalation of decision child "+t.ID, t)
	if err := s.tellCarrying(ctx, to, body, r, false); err != nil {
		s.log("a parent was not told of its decision child's escalation", "task", t.ID, "error", err)
	}
}

// standing says where a task stands against its limits, in a line.
func (s *Service) standing(tx Tx, t Task, now time.Time) (string, error) {
	var w []string
	used, err := treeUsage(tx, t)
	if err != nil {
		return "", err
	}
	if t.Budget > 0 {
		w = append(w, fmt.Sprintf("used %d of its budget of %d weighted tokens (its children's use counted)", used, t.Budget))
	} else {
		w = append(w, fmt.Sprintf("used %d weighted tokens, with no budget of its own", used))
	}
	if !t.Deadline.IsZero() {
		if now.Before(t.Deadline) {
			w = append(w, fmt.Sprintf("its deadline %s is %s away", t.Deadline.Format(time.RFC3339), t.Deadline.Sub(now).Round(time.Minute)))
		} else {
			w = append(w, fmt.Sprintf("its deadline %s has passed", t.Deadline.Format(time.RFC3339)))
		}
	}
	kids, err := tx.Children(t.ID)
	if err != nil {
		return "", err
	}
	hard := hardMade(kids, s.strong)
	of := "children ever made"
	if t.Conversation() {
		of = "children not yet finished"
	}
	w = append(w, fmt.Sprintf("%d of %d %s, %d of %d on the strongest model", childrenCounted(t, kids), s.childLimit(t), of, hard, s.hardLimit(t)))
	if t.Progress != "" {
		w = append(w, "its progress line: "+t.Progress)
	}
	return strings.Join(w, "; "), nil
}

// remainderWords says what a parent has left to give a child.
func remainderWords(tx Tx, p Task) (string, error) {
	if p.Budget == 0 {
		return fmt.Sprintf("your task %s has no budget of its own, so you may give it what the work needs", p.ID), nil
	}
	left, err := budgetLeft(tx, p)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("your task %s has %d weighted tokens left to give (its budget less what it used and what its children hold)", p.ID, max(left, 0)), nil
}

// Ask is a task's own session asking for more: a message, with the task's
// standing and the session's words, to whoever gives it more (giver): its
// parent's session, or the owner for a top-level task or for children on
// the strongest model. It gives where it went.
func (s *Service) Ask(ctx context.Context, c message.Caller, session, id string, m More, why string) (string, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return "", err
	}
	switch why = strings.TrimSpace(why); {
	case a.task == "" || a.task != id:
		return "", fmt.Errorf("%w: a task's own session asks for more for it", ErrForbidden)
	case m.empty():
		return "", fmt.Errorf("%w: say what more it needs: --budget N (its whole new budget), --deadline T, --children N or --strongest N", ErrInvalid)
	case m.Budget < 0 || m.Children < 0 || m.Hard < 0:
		return "", fmt.Errorf("%w: what is asked is a number from 1", ErrInvalid)
	case why == "":
		return "", fmt.Errorf("%w: say what is done, what is left, and what more it needs and why", ErrInvalid)
	case len(why) > 8<<10:
		return "", fmt.Errorf("%w: what you say is at most 8 KiB; put more in a file in /session/work and name it", ErrInvalid)
	}
	var to, body string
	var ask *message.Ask
	// Its message's id is chosen here, so that the task can name the ask
	// it carries (TaskAsk), and the owner answer it by that id.
	mid := message.NewID()
	var before TaskAsk // the ask it replaces, back if this one is not sent
	_, err = s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		// One ask an hour while none is answered: a session in a loop
		// does not fill its giver's inbox.
		if now := tx.Now(); !t.Asked.IsZero() && now.Sub(t.Asked) < AskEvery {
			return "", nil, fmt.Errorf("%w: task %s asked for more at %s and has not been given any since; ask again after %s, and go on with what you can meanwhile",
				ErrInvalid, t.ID, t.Asked.Format("15:04 MST"), t.Asked.Add(AskEvery).Format("15:04 MST"))
		}
		t.Asked = tx.Now()
		var p *Task
		var err error
		if to, p, err = giver(tx, *t); err != nil {
			return "", nil, err
		}
		if m.Hard > 0 {
			to, p = message.Owner, nil
		}
		st, err := s.standing(tx, *t, tx.Now())
		if err != nil {
			return "", nil, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Session %s of task %s (%s) asks for more: %s.\n\nIn its words:\n%s\n\nWhere the task stands: %s.\n\n", session, t.ID, t.Title, m.words(), why, st)
		if p != nil {
			rem, err := remainderWords(tx, *p)
			if err != nil {
				return "", nil, err
			}
			fmt.Fprintf(&b, "It is your child, so it is yours to give, not the owner's: %s. To give it:\n\ndispatcher task extend %s %s\n\n"+
				"(A budget is its whole new budget.) If you cannot, say so to it (dispatcher send session/%s 'WHY'), or ask for more for your own task first (dispatcher task ask %s ...).",
				rem, t.ID, m.flags(), session, p.ID)
		} else {
			fmt.Fprintf(&b, "To give it:\n\ndispatcher task extend %s %s\n\n(A budget is its whole new budget.) To say no, or what instead: dispatcher send session/%s 'WHY'.", t.ID, m.flags(), session)
		}
		body = b.String()
		ask = &message.Ask{Task: t.ID, Title: t.Title, Session: a.session, What: m.words(), Flags: m.flags(), Words: why, Message: mid}
		before, t.Ask = t.Ask, TaskAsk{Message: mid, At: tx.Now(), Session: a.session, To: to, More: m}
		return TaskAsked, map[string]any{"to": to, "budget": m.Budget, "deadline": m.Deadline, "children": m.Children, "hard": m.Hard, "session": session, "message": mid}, nil
	})
	if err != nil {
		return "", err
	}
	if s.Tell != nil {
		held, err := s.tellFor(ctx, to, body, message.SessionAddress(a.session), ask)
		if err == nil && held != "" {
			// Held: not counted as asked, so it may be said again at once.
			if _, e := s.act(ctx, id, func(_ Tx, t *Task) (string, map[string]any, error) {
				t.Asked = time.Time{}
				return TaskAsked, map[string]any{"held": held}, nil
			}); e != nil {
				return to, e
			}
			return to, &Held{To: to, Why: held}
		}
		if err != nil {
			// Not sent: not counted, so it may be said again at once.
			if _, e := s.act(ctx, id, func(_ Tx, t *Task) (string, map[string]any, error) {
				t.Asked = time.Time{}
				if t.Ask.Message == mid {
					t.Ask = before // no message carries it: the one before is the latest
				}
				return TaskAsked, map[string]any{"unsent": true}, nil
			}); e != nil {
				return to, fmt.Errorf("the ask was not sent (%v), and is still counted (%v); ask again in an hour", err, e)
			}
			return to, fmt.Errorf("the ask was not sent (%v); say it again", err)
		}
	}
	return to, nil
}

// Grant gives a task more: the owner or his machine anything, its parent's
// session a later budget or deadline from what the parent has left, or
// more children up to what the parent may have itself; the agent that made
// a top-level task on his behalf, from any session of it, a later budget
// within its addsBudget or a later deadline (ADR 0137). A task held after
// a hand-over at a limit, or at the cap of hand-overs, goes on in a new
// session started with that hand-over once no limit holds it (its own nor
// an ancestor's); held at the cap, it goes on when given nothing. Held
// tasks under it that its limit held go on as well, and a task whose
// session is live is told what it was given.
func (s *Service) Grant(ctx context.Context, c message.Caller, session, id string, m More) (Task, error) {
	return s.grant(ctx, c, session, id, m, "")
}

// grant is Grant; with ask (a message's id), it gives what that ask
// asked, the task's latest and not yet answered (Give), and m is not
// read.
func (s *Service) grant(ctx context.Context, c message.Caller, session, id string, m More, ask string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	if m.Budget < 0 || m.Children < 0 || m.Hard < 0 {
		return Task{}, fmt.Errorf("%w: a budget is a number of weighted tokens, and children a number", ErrInvalid)
	}
	var next string
	var byParent, byMaker bool
	waiting := s.waitingFor(ctx, id)
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if ask != "" {
			if err := askOpen(*t, ask); err != nil {
				return "", nil, err
			}
			m = t.Ask.More
		}
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		byParent = !a.owns && a.task != "" && a.task == t.Parent
		byMaker = !a.owns && !byParent && s.maker(*t) == a.who
		if !a.owns && !byParent && !byMaker {
			return "", nil, fmt.Errorf("%w: a task is given more by the owner, his machine, or its parent task's session; a top-level task an agent made on his behalf, also by a session of that agent, within its addsBudget (ADR 0137)", ErrForbidden)
		}
		held := heldForMore(*t)
		if m.empty() && !held {
			return "", nil, fmt.Errorf("%w: say a budget (weighted tokens), a deadline, children or children on the strongest model; only a task held after a hand-over goes on with none", ErrInvalid)
		}
		now := tx.Now()
		if byParent {
			if err := s.parentMay(tx, *t, m, now); err != nil {
				return "", nil, err
			}
		}
		if byMaker {
			if err := s.makerMay(tx, a, *t, m); err != nil {
				return "", nil, err
			}
		}
		if m.Budget > 0 {
			t.Budget = m.Budget
		}
		if !m.Deadline.IsZero() {
			if !m.Deadline.After(now) {
				return "", nil, fmt.Errorf("%w: the deadline %s has passed", ErrInvalid, m.Deadline.Format(time.RFC3339))
			}
			if err := carryDeadline(tx, t.ID, t.Deadline, m.Deadline.UTC()); err != nil {
				return "", nil, err
			}
			t.Deadline, t.DeadlineFrom = m.Deadline.UTC(), now
		}
		if m.Children > 0 {
			t.ChildLimit = m.Children
		}
		if m.Hard > 0 {
			t.HardLimit = m.Hard
		}
		t.Asked = time.Time{} // answered: it may ask again
		data := map[string]any{"budget": t.Budget, "deadline": t.Deadline, "by": a.who}
		// A grant after which it has all its open ask asked answers it,
		// given as asked or not: a later give of that ask is refused as
		// answered. A grant of part of it leaves it open.
		if !m.empty() && t.Ask.Message != "" && t.Ask.Answer == "" && s.covers(*t, t.Ask.More) {
			t.Ask.Answer, t.Ask.AnsweredBy, t.Ask.AnsweredAt = AskGiven, a.who, now
			data["ask"] = t.Ask.Message
		}
		if m.Children > 0 {
			data["children"] = m.Children
		}
		if m.Hard > 0 {
			data["hard"] = m.Hard
		}
		if byParent {
			data["by_parent"] = true
		}
		if byMaker {
			data["by_maker"] = true
		}
		what := "let it go on"
		if !m.empty() {
			what = "gave it " + m.words()
		}
		a.intervene(t, now, what)
		if !held || !(m.lifts() || m.empty()) {
			return TaskExtended, data, nil
		}
		// Held after a hand-over: on, if no limit holds it now.
		if why, words, _, err := s.limitOf(tx, *t, now); err != nil {
			return "", nil, err
		} else if why != "" {
			return "", nil, fmt.Errorf("%w: task %s is still held: %s", ErrInvalid, t.ID, words)
		}
		base := t.HandoverBase
		n, err := s.continueHeld(tx, t, waiting)
		if err != nil {
			return "", nil, err
		}
		if byMaker {
			// The cap counts from when the owner, or a parent, last let it
			// go on: the maker's grant does not reset it.
			t.HandoverBase = base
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
	t = s.beginNext(ctx, t, next)
	withdrawn := false
	if m.lifts() {
		withdrawn = s.withdrawUnder(ctx, t.ID)
		notify := message.Owner
		if (byParent || byMaker) && a.session != "" {
			notify = message.SessionAddress(a.session)
		}
		if held := s.continueUnder(ctx, t.ID); len(held) > 0 && s.Tell != nil {
			body := fmt.Sprintf("Task %s was given more, and these tasks under it are still held by limits of their own:\n%s", t.ID, strings.Join(held, "\n"))
			if err := s.Tell(ctx, notify, body); err != nil {
				s.log("tasks still held under an extended task were not told", "task", t.ID, "error", err)
			}
		}
	}
	if next == "" && !withdrawn && !m.empty() {
		as := "" // the owner's grant counts against nobody
		if byParent || byMaker && a.session != "" {
			as = message.SessionAddress(a.session)
		} else if byMaker {
			as = a.who // a job agent's pod, with no session: its agent's count
		}
		if held := s.tellGiven(ctx, t, a.who, as, m); held != "" {
			return t, &Held{To: message.SessionAddress(latest(t)), Why: held}
		}
	}
	return t, nil
}

// parentMay checks what a parent's session gives its child: from the
// parent's own remainder, no later than its own deadline, no more
// children than it may have itself, and none on the strongest model.
func (s *Service) parentMay(tx Tx, t Task, m More, now time.Time) error {
	p, ok, err := tx.Task(t.Parent)
	if err != nil {
		return err
	}
	if !ok || Finished(p.State) {
		return fmt.Errorf("%w: task %s's parent is not open", ErrInvalid, t.ID)
	}
	if m.Hard > 0 {
		return fmt.Errorf("%w: children on the strongest model past a task's own are the owner's to give; ask him: dispatcher task ask %s --strongest N 'WHY'", ErrForbidden, p.ID)
	}
	if why, words, _, err := s.limitOf(tx, p, now); err != nil {
		return err
	} else if why != "" {
		return fmt.Errorf("%w: your own task is held: %s; ask for more for it first: dispatcher task ask %s --budget N|--deadline T 'WHY'", ErrInvalid, words, p.ID)
	}
	if m.Budget > 0 && p.Budget > 0 {
		if m.Budget <= t.Budget {
			return fmt.Errorf("%w: a parent gives a child more, not less: task %s's budget is %d", ErrInvalid, t.ID, t.Budget)
		}
		was, err := reserved(tx, t)
		if err != nil {
			return err
		}
		used, err := treeUsage(tx, t)
		if err != nil {
			return err
		}
		left, err := budgetLeft(tx, p)
		if err != nil {
			return err
		}
		if more := max(m.Budget, used) - was; more > left {
			return fmt.Errorf("%w: task %s has %d weighted tokens left to give (its budget less what it used and what its children hold), and a budget of %d for task %s takes %d more; give at most %d, or ask for more for your own task: dispatcher task ask %s --budget N 'WHY'",
				ErrInvalid, p.ID, max(left, 0), m.Budget, t.ID, more, t.Budget+max(left, 0), p.ID)
		}
	}
	if !m.Deadline.IsZero() && !p.Deadline.IsZero() && m.Deadline.After(p.Deadline) {
		return fmt.Errorf("%w: a child's deadline is no later than its parent's (%s); ask for more time for your own task first: dispatcher task ask %s --deadline T 'WHY'", ErrInvalid, p.Deadline.Format(time.RFC3339), p.ID)
	}
	if m.Children > s.childLimit(p) {
		return fmt.Errorf("%w: a parent gives a child at most the children it may have itself (%d)", ErrInvalid, s.childLimit(p))
	}
	return nil
}

// maker is the agent (agent/NAME) that made a top-level task on the
// owner's behalf, which may give it more within its addsBudget (ADR
// 0137); "" for any other task: a child, one the owner, his
// machine or the dispatcher made (a queue item's task among them, whoever
// added the item), and an attended agent's (ADR 0118).
func (s *Service) maker(t Task) string {
	if t.Parent != "" || t.Conversation() || !strings.HasPrefix(t.Creator, "agent/") || t.OnBehalf != message.Owner {
		return ""
	}
	if _, ok := s.Attended[t.Agent]; ok {
		return ""
	}
	return t.Creator
}

// makerMay checks what the agent that made a top-level task gives it: a
// budget or a deadline only, not to a task its session works under, and a
// budget more than it has, within the agent's addsBudget as it would be
// counted making the task now. The refusal names the room that is left.
// A task handed over as many times as the cap since it was last let go on
// is the owner's, whether the cap or a limit holds it.
func (s *Service) makerMay(tx Tx, a actor, t Task, m More) error {
	if m.empty() {
		return fmt.Errorf("%w: the agent that made a task gives it a budget or a deadline; a task held at the cap of hand-overs goes on as it is when the owner lets it", ErrInvalid)
	}
	if m.Children > 0 || m.Hard > 0 {
		return fmt.Errorf("%w: the agent that made a top-level task gives it a budget or a deadline; more children are the owner's to give: dispatcher task ask %s --children N|--strongest N 'WHY' from its session", ErrForbidden, t.ID)
	}
	if heldOver(t) && s.capped(t) {
		return fmt.Errorf("%w: task %s has been handed over %d times since it was last let go on (sessions.handover.max: %d); it goes on when the owner lets it go on, not the agent that made it: ask him", ErrForbidden, t.ID, len(t.Handovers)-t.HandoverBase, s.maxHandovers())
	}
	// Not to a task it works under: the session's own, or with no session
	// said, any live session of the agent's (review finding 2).
	under := []string{a.task}
	if a.session == "" {
		live, err := tx.LiveSessions(strings.TrimPrefix(a.who, "agent/"))
		if err != nil {
			return err
		}
		under = under[:0]
		for _, ss := range live {
			under = append(under, ss.Task)
		}
	}
	for _, from := range under {
		for id, n := from, 0; id != "" && n <= t.Depth+64; n++ {
			if id == t.ID {
				return fmt.Errorf("%w: a session gives no more to the task it works under (task %s); ask for it: dispatcher task ask %s --budget N|--deadline T 'WHY'", ErrForbidden, t.ID, from)
			}
			u, ok, err := tx.Task(id)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			id = u.Parent
		}
	}
	grant := s.Creators[strings.TrimPrefix(a.who, "agent/")]
	if grant.Items <= 0 {
		return fmt.Errorf("%w: %s no longer adds work on the owner's behalf (addsItems on its entry), so task %s is the owner's to give more: ask him", ErrForbidden, a.who, t.ID)
	}
	if !m.Deadline.IsZero() && !t.Deadline.IsZero() && !m.Deadline.After(t.Deadline) {
		return fmt.Errorf("%w: the agent that made a task gives it a later deadline: task %s's is %s", ErrInvalid, t.ID, t.Deadline.Format(time.RFC3339))
	}
	if m.Budget <= 0 {
		return nil
	}
	if m.Budget <= t.Budget {
		return fmt.Errorf("%w: the agent that made a task gives it more, not less: task %s's budget is %d", ErrInvalid, t.ID, t.Budget)
	}
	if grant.Budget > 0 && m.Budget > grant.Budget {
		room := max(grant.Budget-t.Budget, 0)
		if room == 0 {
			return fmt.Errorf("%w: a budget of %d weighted tokens for task %s is more than the installation lets %s give a task it makes on the owner's behalf (addsBudget: %d), and its budget of %d leaves no room; ask the owner", ErrForbidden, m.Budget, t.ID, a.who, grant.Budget, t.Budget)
		}
		return fmt.Errorf("%w: a budget of %d weighted tokens for task %s is more than the installation lets %s give a task it makes on the owner's behalf (addsBudget: %d); its budget is %d, so there is room for %d more: give at most --budget %d, or ask the owner", ErrForbidden, m.Budget, t.ID, a.who, grant.Budget, t.Budget, room, grant.Budget)
	}
	return nil
}

// tellGiven tells a task's live session what it was given, a run it
// starts counted against as (the parent's session that gave it); it says
// why the limit held it, or "".
func (s *Service) tellGiven(ctx context.Context, t Task, by, as string, m More) string {
	if s.Tell == nil || latest(t) == "" || Finished(t.State) || heldOver(t) {
		return ""
	}
	ss, ok, err := s.Store.Session(ctx, latest(t))
	if err != nil || !ok || !ss.Ended.IsZero() {
		return ""
	}
	body := fmt.Sprintf("Task %s was given %s by %s. Go on with it.", t.ID, m.words(), by)
	held, err := s.tellFor(ctx, message.SessionAddress(ss.ID), body, as, nil)
	if err != nil {
		s.log("a session was not told what its task was given", "task", t.ID, "error", err)
	}
	return held
}

// tellFor tells as Tell does, a run it starts counted against as where
// TellFor is set and as is said; it says why the limit held it, or "".
func (s *Service) tellFor(ctx context.Context, to, body, as string, ask *message.Ask) (string, error) {
	if s.TellFor != nil && as != "" {
		return s.TellFor(ctx, to, body, as, ask)
	}
	return "", s.Tell(ctx, to, body)
}

// Held is the answer of a command that was done while the notice it
// caused was held by the run limit (ADR 0120): it waits
// for the owner's lift. Ask and Grant return it as their error.
type Held struct{ To, Why string }

func (h *Held) Error() string {
	return fmt.Sprintf("done, but what tells %s of it is held: %s", h.To, h.Why)
}

// heldForMore says a task is held after its latest session handed it over
// for whoever gives it more: the owner (escalated) or its parent's session
// (waiting), at a limit or at the cap of hand-overs; or set open so, with
// no session after (review M3).
func heldForMore(t Task) bool {
	return heldOver(t) && (t.State == Escalated || t.State == Open || t.State == Waiting && strings.HasPrefix(t.Waits, WaitsMore))
}

// holdAt holds a task after its hand-over at a limit, for whoever gives
// the task whose limit it is (over) more: escalated to the owner when over
// is top-level, waiting for over's parent's session otherwise.
func holdAt(tx Tx, t *Task, words, over string) error {
	o := *t
	if over != t.ID {
		x, ok, err := tx.Task(over)
		if err != nil {
			return err
		}
		if ok {
			o = x
		}
	}
	t.HeldBy = over
	if o.Parent == "" {
		if t.State != Escalated {
			t.Escalations++
		}
		t.State, t.Waits = Escalated, heldWaits(words, over)
		return nil
	}
	t.State, t.Waits = Waiting, WaitsMore+fmt.Sprintf("%s; its session handed over, and the next starts with that when the session of task %s (or the owner) gives task %s more: dispatcher task extend %s --budget N|--deadline T", words, o.Parent, over, over)
	return nil
}

// holdCapped holds a task at the cap of hand-overs: for the owner when it
// is top-level, for its parent's session otherwise.
func (s *Service) holdCapped(t *Task, n int) {
	t.HeldBy = t.ID
	cap := fmt.Sprintf("its sessions have handed it over %d times since it was last let go on, past what the installation lets a task go on from by itself (sessions.handover.max: %d)", n, s.maxHandovers())
	if t.Parent == "" {
		if t.State != Escalated {
			t.Escalations++
		}
		t.State, t.Waits = Escalated, fmt.Sprintf("%s; the next starts with the last hand-over when the owner lets it: dispatcher task extend %s", cap, t.ID)
		return
	}
	t.State, t.Waits = Waiting, WaitsMore+fmt.Sprintf("%s; the next starts with the last hand-over when the session of task %s (or the owner) lets it: dispatcher task extend %s", cap, t.Parent, t.ID)
}

// tellHeld tells whoever gives a task held after its hand-over more that
// it waits for them, with the session's status (its hand-over): the owner
// for a top-level task, its parent's session for a child.
func (s *Service) tellHeld(ctx context.Context, t Task, words string, h Handover, capped bool) {
	if s.Tell == nil {
		return
	}
	var to, rem string
	err := s.Store.Update(ctx, func(tx Tx) error {
		var p *Task
		var err error
		if to, p, err = giver(tx, t); err != nil || p == nil {
			return err
		}
		rem, err = remainderWords(tx, *p)
		return err
	})
	if err != nil {
		s.log("whoever gives a held task more was not found", "task", t.ID, "error", err)
		return
	}
	how := "Its session wrapped up and wrote this hand-over, its status:"
	switch {
	case h.Why == ByMove:
		how = fmt.Sprintf("Its session was ended by a move %s made; the hand-over is the platform's, from its records:", h.By)
	case h.By == "dispatcher":
		how = "Its session gave no hand-over; the dispatcher's, from its records:"
	}
	what := fmt.Sprintf("Task %s (%s) %s, and waits for you.", t.ID, t.Title, words)
	give := fmt.Sprintf("To let it go on: dispatcher task extend %s --budget N (its whole new budget) or --deadline T; its next session starts with this hand-over.", t.ID)
	if capped {
		give = fmt.Sprintf("To let it go on as it is: dispatcher task extend %s; its next session starts with this hand-over.", t.ID)
	}
	if mk := s.maker(t); mk != "" && !capped && to == message.Owner {
		give += fmt.Sprintf(" %s, which made it on your behalf, may give it that too, a budget within its addsBudget (ADR 0137).", mk)
	}
	end := fmt.Sprintf("To end it instead: dispatcher task cancel %s 'WHY'.", t.ID)
	if to != message.Owner {
		what = fmt.Sprintf("Your task %s's child %s (%s) %s, and waits for you, not the owner.", t.Parent, t.ID, t.Title, words)
		if !capped {
			give = fmt.Sprintf("You may give it more from your own: %s. %s If that is not enough, ask for more for your own task: dispatcher task ask %s --budget N 'WHY'.", rem, give, t.Parent)
		}
		end = fmt.Sprintf("To end it instead: dispatcher task settle %s cancel 'WHY'.", t.ID)
	}
	body := fmt.Sprintf("%s %s\n\n%s\n\n%s %s", what, how, strings.TrimSpace(h.Text), give, end)
	// It quotes the task's session: the dispatcher's word, carrying what
	// the task did (ADR 0127).
	r := s.woke(ctx, message.RootDispatcher, "the hand-over of task "+t.ID, t)
	if err := s.tellCarrying(ctx, to, body, r, false); err != nil {
		s.log("a held task was not told to whoever gives it more", "task", t.ID, "to", to, "error", err)
	}
}

// warnable says a task's session is at work on it, so is warned: open,
// or waiting on something of its own (its children spend its budget
// too), not held for room, for its giver or for the owner.
func warnable(t Task) bool {
	return t.State == Open || t.State == Waiting && !strings.HasPrefix(t.Waits, WaitsRoom) && !strings.HasPrefix(t.Waits, WaitsMore)
}

// unwarned says a task has a budget or a deadline its session has not
// been warned near yet: the look reads no further for one that has.
func unwarned(t Task) bool {
	w := t.Warned
	if w == nil {
		w = &Warned{}
	}
	return t.Budget > 0 && w.Budget != t.Budget || !t.Deadline.IsZero() && !w.Deadline.Equal(t.Deadline)
}

// Warnings is the minute's look before the limits: each open task whose
// tree has used WarnAt of its budget, or whose deadline is WarnAt of the
// way from when it was set, has its live session told how much is left
// and to plan to finish or ask; once for each budget and each deadline,
// so an extension warns again, and only while the session has a pod. It
// gives how many it told.
func (s *Service) Warnings(ctx context.Context) (int, error) {
	open, err := s.Store.Tasks(ctx, TaskFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range open {
		if !warnable(t) || latest(t) == "" || !unwarned(t) || (s.Agents != nil && !s.Agents(t.Agent)) {
			continue
		}
		var words, to string
		err := s.Store.Update(ctx, func(tx Tx) error {
			cur, ok, err := tx.Task(t.ID)
			if err != nil || !ok || !warnable(cur) {
				return err
			}
			// Told while it has a pod, not woken for it: a warning's own
			// turn on a cold cache could spend much of a small budget's
			// rest. A hot session is warned when its next wake brings a pod.
			ss, ok, err := tx.Session(latest(cur))
			if err != nil || !ok || !ss.Ended.IsZero() || ss.HandoverAsked != nil || (ss.Tier != TierPod && ss.Tier != TierHeld) {
				return err
			}
			now := tx.Now()
			w := cur.Warned
			if w == nil {
				w = &Warned{}
			}
			var parts []string
			data := map[string]any{}
			if cur.Budget > 0 && w.Budget != cur.Budget {
				used, err := treeUsage(tx, cur)
				if err != nil {
					return err
				}
				if used < cur.Budget && used*100 >= cur.Budget*int64(s.warnAt()) {
					parts = append(parts, fmt.Sprintf("it has used %d of its budget of %d weighted tokens (%d%%), its children's use counted: %d are left", used, cur.Budget, used*100/cur.Budget, cur.Budget-used))
					w.Budget = cur.Budget
					data["budget"], data["used"] = cur.Budget, used
				}
			}
			if !cur.Deadline.IsZero() && !w.Deadline.Equal(cur.Deadline) && now.Before(cur.Deadline) {
				from := cur.DeadlineFrom
				if from.IsZero() {
					from = cur.Created
				}
				if span := cur.Deadline.Sub(from); span > 0 && now.Sub(from)*100 >= span*time.Duration(s.warnAt()) {
					parts = append(parts, fmt.Sprintf("its deadline %s is %s away (%d%% of its time is gone)", cur.Deadline.Format(time.RFC3339), cur.Deadline.Sub(now).Round(time.Minute), int(now.Sub(from)*100/span)))
					w.Deadline = cur.Deadline
					data["deadline"] = cur.Deadline
				}
			}
			if len(parts) == 0 {
				return nil
			}
			cur.Warned, cur.Changed = w, now
			if err := tx.PutTask(cur); err != nil {
				return err
			}
			if err := taskEvent(tx, TaskWarned, cur, data); err != nil {
				return err
			}
			to = message.SessionAddress(ss.ID)
			words = fmt.Sprintf("Task %s is near its limit: %s.\n\n"+
				"Plan to finish within it: commit and push as you go, and keep dispatcher task progress current. "+
				"If the work needs more, ask now rather than at the limit, saying what is done, what is left and what more it needs and why: "+
				"dispatcher task ask %s --budget N|--deadline T 'WHY' (it goes to %s; a budget is the whole new budget). "+
				"At the limit you are given one turn to wrap up (commit, push, and a hand-over with your status) before anything is stopped, and nothing is lost.",
				cur.ID, strings.Join(parts, "; and "), cur.ID, giverWords(cur))
			return nil
		})
		if err != nil {
			return n, err
		}
		if words == "" {
			continue
		}
		n++
		if s.Tell != nil {
			if err := s.Tell(ctx, to, words); err != nil {
				s.log("a session was not warned of its task's limit", "task", t.ID, "error", err)
			}
		}
	}
	return n, nil
}
