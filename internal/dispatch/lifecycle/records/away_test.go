package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/budget"
)

// openStopper is the opener that also ends pods, and says which.
type openStopper struct {
	*opener
	stopped []string
}

func (x *openStopper) Stop(_ context.Context, id string) error {
	x.stopped = append(x.stopped, id)
	return nil
}

// awayService is attendedService with its clock, pods that are ended on
// record, and an away budget of 1000.
func awayService(t *testing.T) (*Service, *clock, *openStopper) {
	t.Helper()
	s, _, c, _ := newService(t)
	st := &openStopper{opener: &opener{starter: starter{s: s}}}
	s.Starter = st
	s.Attended = map[string][]string{"aide": nil}
	s.Creators = map[string]budget.Grant{"platform": {Items: 5, Budget: 3_000_000}}
	s.AwayBudget = 1000
	return s, c, st
}

// conversationIn opens a conversation whose session is in its pod, idle.
func conversationIn(t *testing.T, s *Service, name string) (Task, Session) {
	t.Helper()
	tk, ss, err := s.Open(context.Background(), owner, NewConversation{Agent: "aide", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return tk, running(t, s, tk, "session-"+ss.ID)
}

func attach(t *testing.T, s *Service, id string) Session {
	t.Helper()
	return must[Session](t)(s.SessionEvent(context.Background(), id, "attached", nil, func(x *Session) error {
		Attach(x, &Attachment{Pod: x.Pod, At: s.now()})
		return nil
	}))
}

func leave(t *testing.T, s *Service, id string) Session {
	t.Helper()
	return must[Session](t)(s.SessionEvent(context.Background(), id, "left", nil, func(x *Session) error {
		Leave(x, s.now())
		return nil
	}))
}

// TestR6AConversationIsNotHandedOver (ADR 0118, review S2): however often
// its harness compacts it, the owner's conversation keeps its session,
// and its session may not hand its task over by itself.
func TestR6AConversationIsNotHandedOver(t *testing.T) {
	s, _, _ := awayService(t)
	ctx := context.Background()
	tk, ss := conversationIn(t, s, "plan")
	for range 3 {
		must[Session](t)(s.Compacted(ctx, ss.ID, "auto"))
	}
	if a, h, err := s.Handovers(ctx); err != nil || a+h != 0 {
		t.Errorf("after three compactions: asked %d, handed %d, %v", a, h, err)
	}
	_, err := s.Handover(ctx, agent("aide"), ss.ID, tk.ID, "Done: x. Left: y.")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not handed over") {
		t.Errorf("its session handing it over: %v", err)
	}
	if tk, _, _ = s.Task(ctx, tk.ID); len(tk.Sessions) != 1 || len(tk.Handovers) != 0 {
		t.Errorf("its task: sessions %v, hand-overs %v", tk.Sessions, tk.Handovers)
	}
}

// TestR7AConversationsAwayBudgetHoldsAllItMakesWhileHeIsAway (ADR 0118):
// a child made while he is attached gets at most the ceiling and is not
// counted; from his leaving, children and extensions are reserved out of
// what is left of the away budget, each at most the ceiling. Spent is
// decided by use (its own and its counted children's), not by what they
// hold: a turn that gives a child all that is left goes on (review M1).
// Past it the session is marked spent and its pod ended, its turn cut,
// not failed; his next attach starts the count again.
func TestR7AConversationsAwayBudgetHoldsAllItMakesWhileHeIsAway(t *testing.T) {
	s, c, st := awayService(t)
	ctx := context.Background()
	aide := agent("aide")
	tk, ss := conversationIn(t, s, "plan")
	attach(t, s, ss.ID)
	big := must[Task](t)(s.Create(ctx, aide, NewTask{Title: "big", Done: "d", Session: ss.ID, Budget: 50_000_000}))
	if big.Budget != 20_000_000 || !big.AwayOf.IsZero() {
		t.Errorf("a child made while he is there: budget %d, away of %v", big.Budget, big.AwayOf)
	}
	small := must[Task](t)(s.Create(ctx, aide, NewTask{Title: "small", Done: "d", Session: ss.ID, Budget: 1000}))
	if _, spent, _ := s.AwaySpent(ctx, ss.ID); spent {
		t.Error("spent while he is there")
	}

	c.add(time.Minute)
	ss = leave(t, s, ss.ID)
	if ss.Away == nil || !ss.Away.Since.Equal(c.now()) {
		t.Fatalf("his leaving: %+v", ss.Away)
	}
	since := ss.Away.Since
	c.add(time.Minute)
	must0(t, s.Observe(ctx, map[string]Seen{ss.ID: {Seq: 1, Agent: "aide", Last: c.now(), Weighted: 100}}))
	if ss = session(t, s, ss.ID); ss.Away.Used != 100 {
		t.Errorf("its own turn's use while he is away: %d", ss.Away.Used)
	}
	half := must[Task](t)(s.Create(ctx, aide, NewTask{Title: "half", Done: "d", Session: ss.ID}))
	if half.Budget != 450 || !half.AwayOf.Equal(since) {
		t.Errorf("a child asking nothing while he is away: budget %d, away of %v", half.Budget, half.AwayOf)
	}
	// Raising a child made while he was there: what it adds is reserved.
	small = must[Task](t)(s.Grant(ctx, aide, ss.ID, small.ID, More{Budget: 1300}))
	if !small.AwayOf.Equal(since) || small.AwayBase != 1000 {
		t.Errorf("extended while he is away: away of %v, base %d", small.AwayOf, small.AwayBase)
	}
	if _, err := s.Grant(ctx, aide, ss.ID, small.ID, More{Budget: 1500}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "give at most 1450") {
		t.Errorf("extended past what is left: %v", err)
	}
	if _, err := s.Grant(ctx, aide, ss.ID, big.ID, More{Budget: 20_000_100}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "at most 20000000") {
		t.Errorf("extended past the ceiling while he is away (review S3): %v", err)
	}
	words := must[string](t)(func() (string, error) {
		var w string
		err := s.Store.Update(ctx, func(tx Tx) error {
			var err error
			w, err = s.remainderWords(tx, tk)
			return err
		})
		return w, err
	}())
	if !strings.Contains(words, "150 weighted tokens are left of its away budget") || !strings.Contains(words, "at most 20000000") {
		t.Errorf("what its session is told it may give (review S2): %q", words)
	}
	// All that is left, to one child: the turn that gave it goes on.
	last := must[Task](t)(s.Create(ctx, aide, NewTask{Title: "last", Done: "d", Session: ss.ID, Budget: 2000}))
	if last.Budget != 150 {
		t.Errorf("a child asking more than is left: %d", last.Budget)
	}
	if _, err := s.Create(ctx, aide, NewTask{Title: "none", Done: "d", Session: ss.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "while he is away") {
		t.Errorf("a child past what is left: %v", err)
	}
	if _, spent, _ := s.AwaySpent(ctx, ss.ID); spent {
		t.Error("spent by what its children hold (review M1)")
	}
	if n, err := s.AwayCuts(ctx); err != nil || n != 0 || len(st.stopped) != 0 {
		t.Fatalf("cut by what its children hold: %d, %v, %v", n, err, st.stopped)
	}

	// Use, its own and its counted children's, reaches the budget.
	half, _, _ = s.Task(ctx, half.ID)
	must0(t, s.Observe(ctx, map[string]Seen{half.Sessions[0]: {Seq: 2, Agent: "aide", Last: c.now(), Weighted: 400}}))
	if _, spent, _ := s.AwaySpent(ctx, ss.ID); spent {
		t.Error("spent at 500 of 1000")
	}
	must0(t, s.Observe(ctx, map[string]Seen{ss.ID: {Seq: 3, Agent: "aide", Last: c.now(), Weighted: 500}}))
	why, spent, err := s.AwaySpent(ctx, ss.ID)
	if err != nil || !spent || !strings.Contains(why, "conversation plan") || !strings.Contains(why, "awayBudget: 1000") {
		t.Errorf("AwaySpent: %q %v %v", why, spent, err)
	}

	// The minute's look marks it spent and ends its pod.
	if n, err := s.AwayCuts(ctx); err != nil || n != 1 || len(st.stopped) != 1 || st.stopped[0] != ss.ID {
		t.Fatalf("AwayCuts: %d, %v, stopped %v", n, err, st.stopped)
	}
	ss = session(t, s, ss.ID)
	if !ss.Spent() || !strings.HasPrefix(ss.Cut, AwayCut) {
		t.Errorf("spent: %+v, cut %q", ss.Away, ss.Cut)
	}
	if n, _ := s.AwayCuts(ctx); n != 0 || len(st.stopped) != 1 {
		t.Errorf("stopped again: %d", n)
	}

	// He comes back: the count is over, the cut lifted.
	ss = attach(t, s, ss.ID)
	if ss.Away != nil || ss.Cut != "" || ss.Spent() {
		t.Errorf("at his attach: away %+v, cut %q", ss.Away, ss.Cut)
	}
	if _, spent, _ := s.AwaySpent(ctx, ss.ID); spent {
		t.Error("spent after his attach")
	}
	if tk, _, _ = s.Task(ctx, tk.ID); tk.Budget != 0 {
		t.Errorf("the conversation was given a budget: %d", tk.Budget)
	}
}

// TestR7AConversationsPodWokenForHimIsNotEndedAtItsAwayBudget (ADR 0118,
// review C1): spent while a pod that came for him after he left waits for
// him, it is marked spent, and the pod is left for his attach.
func TestR7AConversationsPodWokenForHimIsNotEndedAtItsAwayBudget(t *testing.T) {
	s, c, st := awayService(t)
	ctx := context.Background()
	_, ss := conversationIn(t, s, "plan")
	leave(t, s, ss.ID)
	c.add(time.Minute)
	must0(t, s.Observe(ctx, map[string]Seen{ss.ID: {Seq: 1, Agent: "aide", Last: c.now(), Weighted: 1000}}))
	must[Session](t)(s.SessionEvent(ctx, ss.ID, "pod", nil, func(x *Session) error { x.PodKind, x.LastWake = WakeAttach, c.now(); return nil }))
	if n, err := s.AwayCuts(ctx); err != nil || n != 0 || len(st.stopped) != 0 {
		t.Fatalf("AwayCuts: %d, %v, stopped %v", n, err, st.stopped)
	}
	if ss = session(t, s, ss.ID); !ss.Spent() || ss.Cut != "" {
		t.Errorf("marked: %+v, cut %q", ss.Away, ss.Cut)
	}
}

// TestR7AChildUnderATaskWithNoBudgetIsCapped (ADR 0118): for every
// lifecycle agent, a child an agent's session makes under a task with no
// budget gets at most the agent's addsBudget, else sessions.messageBudget,
// at creation and when its parent's session raises it; the owner is not
// capped.
func TestR7AChildUnderATaskWithNoBudgetIsCapped(t *testing.T) {
	s, _, _ := awayService(t)
	ctx := context.Background()
	root := top(t, s, owner, "open-ended")
	running(t, s, root, "session-vol-1")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 9_000_000}))
	if k.Budget != 3_000_000 {
		t.Errorf("a child asking more than its agent's addsBudget: %d", k.Budget)
	}
	k2 := must[Task](t)(child(t, s, root, "k2", NewTask{}))
	if k2.Budget != 3_000_000 {
		t.Errorf("a child asking nothing: %d", k2.Budget)
	}
	if _, err := s.Grant(ctx, agent("platform"), root.Sessions[0], k.ID, More{Budget: 4_000_000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "at most 3000000") {
		t.Errorf("raised past the ceiling by its parent's session: %v", err)
	}
	var words string
	must0(t, s.Store.Update(ctx, func(tx Tx) error {
		var err error
		words, err = s.remainderWords(tx, root)
		return err
	}))
	if !strings.Contains(words, "has no budget of its own; you may give a child at most 3000000") {
		t.Errorf("what its session is told it may give (review S2): %q", words)
	}
	if k = must[Task](t)(s.Grant(ctx, owner, "", k.ID, More{Budget: 40_000_000})); k.Budget != 40_000_000 {
		t.Errorf("raised by the owner: %d", k.Budget)
	}
}

func session(t *testing.T, s *Service, id string) Session {
	t.Helper()
	ss, ok, err := s.Session(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("session %s: %v %v", id, ok, err)
	}
	return ss
}
