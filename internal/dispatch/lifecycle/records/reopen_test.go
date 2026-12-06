package records

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// finishOwn has a task's latest session finish it done, as its own.
func finishOwn(t *testing.T, s *Service, tk Task, first string) Task {
	t.Helper()
	return must[Task](t)(s.Finish(context.Background(), agent("platform"), latest(tk), tk.ID, Done, Result{First: first}))
}

// askAll has the dispatcher's minute's look ask for hand-overs.
func askAll(t *testing.T, s *Service) {
	t.Helper()
	if _, _, err := s.Handovers(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// R6 (ADR new-session-resume): a message for a session whose task finished
// reopens the task by its sender and resumes the session, with its
// conversation; what the task was is kept, its budget gives what a
// message's task would from now, and a deadline that passed is dropped.
func TestR6AMessageReopensAFinishedTaskAndResumesItsSession(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "fix it", Done: "d", Agent: "platform", Budget: 1000, Deadline: c.now().Add(time.Hour)}))
	first := running(t, s, tk, "session-vol-1")
	spend(t, s, first.ID, 300)
	tk = finishOwn(t, s, tk, "fixed in #12")
	must[Session](t)(s.SessionEvent(ctx, first.ID, "hot", nil, func(x *Session) error { x.Tier, x.Pod = TierHot, ""; return nil }))
	c.add(2 * time.Hour)

	if _, ok, err := s.ReopenFor(ctx, first.ID, "dispatcher", false, false, "m0"); ok || !errors.Is(err, ErrForbidden) {
		t.Fatalf("the dispatcher's own message reopened it: %v %v", ok, err)
	}
	if _, ok, err := s.ReopenFor(ctx, first.ID, "session/"+first.ID, false, false, "m0"); ok || !errors.Is(err, ErrForbidden) {
		t.Fatalf("a timed message of its own reopened it: %v %v", ok, err)
	}
	got, ok, err := s.ReopenFor(ctx, first.ID, "agent/director", false, false, "m1")
	if err != nil || !ok {
		t.Fatalf("reopened: %v %v", ok, err)
	}
	if got.State != Open || got.Result != nil || !got.Finished.IsZero() || got.Budget != 300+20_000_000 || !got.Deadline.IsZero() {
		t.Fatalf("the reopened task: %+v", got)
	}
	if len(got.Reopened) != 1 {
		t.Fatalf("reopenings: %+v", got.Reopened)
	}
	r := got.Reopened[0]
	if r.By != "agent/director" || r.Was != Done || r.Result == nil || r.Result.First != "fixed in #12" || r.Message != "m1" || r.Session != first.ID || r.DeadlineDropped.IsZero() {
		t.Fatalf("the reopening: %+v", r)
	}
	ss, _, _ := s.Session(ctx, first.ID)
	if !ss.Ended.IsZero() || ss.EndReason != "" || ss.Tier != TierHot || ss.Volume != "session-vol-1" || ss.Resumed == nil ||
		ss.Resumed.By != "agent/director" || ss.Resumed.From != TierHot || ss.Resumed.First != "fixed in #12" || ss.Resumed.Was != Done {
		t.Fatalf("the resumed session: %+v %+v", ss, ss.Resumed)
	}
	var types []string
	for _, e := range m.Events() {
		types = append(types, e.Type)
	}
	if !slices.Contains(types, TaskReopened) || !slices.Contains(types, SessionPrefix+"reopened") {
		t.Fatalf("events: %v", types)
	}
	// Open now: another message does nothing more.
	if _, ok, err := s.ReopenFor(ctx, first.ID, "agent/director", false, false, "m2"); ok || err != nil {
		t.Fatalf("an open task reopened again: %v %v", ok, err)
	}
	// It finishes again, as any task.
	tk, _, _ = s.Task(ctx, tk.ID)
	if tk = finishOwn(t, s, tk, "fixed again"); tk.State != Done || len(tk.Reopened) != 1 {
		t.Fatalf("finished again: %+v", tk)
	}
}

// R6: only the owner reopens a cancelled task; the owner reopens one with
// a budget of his own, and the session is told.
func TestR6TheOwnerReopensACancelledTaskAndItsSessionIsTold(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "stopped")
	first := running(t, s, tk, "session-vol-1")
	must[Task](t)(s.Cancel(ctx, owner, "", tk.ID, "not now"))
	if _, ok, err := s.ReopenFor(ctx, first.ID, "agent/director", false, false, "m1"); ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("an agent's message reopened a cancelled task: %v %v", ok, err)
	}
	if _, err := s.Reopen(ctx, agent("platform"), tk.ID, "", 0, time.Time{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent reopening by command: %v", err)
	}
	got := must[Task](t)(s.Reopen(ctx, owner, tk.ID, "now is the time", 5000, time.Time{}))
	if got.State != Open || got.Budget != 5000 || got.Reopened[0].Was != Cancelled {
		t.Fatalf("reopened: %+v", got)
	}
	if w := asked(t, tl, first.ID); !strings.Contains(w, "reopened by owner: now is the time") || !strings.Contains(w, "dispatcher task finish "+tk.ID) {
		t.Fatalf("the session was told: %q", w)
	}
	if _, err := s.Reopen(ctx, owner, tk.ID, "", 0, time.Time{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an open task reopened: %v", err)
	}
}

// R6: a message for a session that handed its task over, the task since
// finished by the session after it, reopens the task and resumes its
// latest session, to which the message goes on.
func TestR6AMessageForAnEarlierSessionResumesTheLatest(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	tk := top(t, s, owner, "long")
	first := running(t, s, tk, "session-vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: half."))
	second := tk.Sessions[1]
	tk = finishOwn(t, s, tk, "all done")
	if _, ok, _ := s.Successor(ctx, first.ID); ok {
		t.Fatal("a finished task has a successor")
	}
	if _, ok, err := s.ReopenFor(ctx, first.ID, message.Owner, true, false, "m1"); err != nil || !ok {
		t.Fatalf("reopened: %v %v", ok, err)
	}
	if next, ok, _ := s.Successor(ctx, first.ID); !ok || next != second {
		t.Fatalf("the message goes on to %q (%v), want %s", next, ok, second)
	}
	ss, _, _ := s.Session(ctx, second)
	if !ss.Ended.IsZero() || ss.Resumed == nil {
		t.Fatalf("the latest session: %+v", ss)
	}
	old, _, _ := s.Session(ctx, first.ID)
	if old.Ended.IsZero() {
		t.Fatal("the session that handed over was resumed")
	}
}

// R6: a task cancelled while held after its hand-over at a limit goes on,
// reopened, in a new session that starts with that hand-over.
func TestR6AReopenedTaskHeldAfterAHandOverGoesOnInANewSession(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, tk, "session-vol-1")
	spend(t, s, first.ID, 1200)
	askAll(t, s)
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: most."))
	if tk.State != Escalated {
		t.Fatalf("held: %+v", tk)
	}
	must[Task](t)(s.Cancel(ctx, owner, "", tk.ID, "enough"))
	got := must[Task](t)(s.Reopen(ctx, owner, tk.ID, "one more go", 2000, time.Time{}))
	if got.State != Open || len(got.Sessions) != 2 || got.Handovers[0].To != got.Sessions[1] || got.Reopened[0].Session != got.Sessions[1] || got.Budget != 1200+2000 {
		t.Fatalf("reopened: %+v", got)
	}
	if next, ok, _ := s.Successor(ctx, first.ID); !ok || next != got.Sessions[1] {
		t.Fatalf("successor %q %v", next, ok)
	}
}

// R6: a reopened child whose parent is open is to be settled again, and
// its parent's session is told; one whose parent finished is handed to
// the owner. A limit above it that still holds refuses the reopening.
func TestR6AReopenedChildIsSettledAgainOrHandedToTheOwner(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	parent := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "parent", Done: "d", Agent: "platform", Budget: 10_000}))
	ps := running(t, s, parent, "session-vol-p")
	kid := must[Task](t)(s.Create(ctx, pa, NewTask{Title: "kid", Done: "d", Session: ps.ID, Budget: 1000}))
	ks := running(t, s, kid, "session-vol-k")
	kid = finishOwn(t, s, kid, "kid done")
	must[Task](t)(s.Settle(ctx, pa, ps.ID, kid.ID, "collect", ""))

	kid = must[Task](t)(s.Reopen(ctx, owner, kid.ID, "look again", 500, time.Time{}))
	if kid.State != Open || kid.Settled != "" || !kid.Reopened[0].Unsettled {
		t.Fatalf("a child reopened under an open parent: %+v", kid)
	}
	if w := asked(t, tl, ps.ID); !strings.Contains(w, "child "+kid.ID) || !strings.Contains(w, "reopened by owner") {
		t.Fatalf("the parent was told: %q", w)
	}
	// The parent cannot finish while it is not settled again.
	if _, err := s.Finish(ctx, pa, ps.ID, parent.ID, Done, Result{First: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the parent finished with its reopened child unsettled: %v", err)
	}
	kid = must[Task](t)(s.Finish(ctx, pa, ks.ID, kid.ID, Done, Result{First: "kid done again"}))
	must[Task](t)(s.Settle(ctx, pa, ps.ID, kid.ID, "collect", ""))
	parent, _, _ = s.Task(ctx, parent.ID)
	finishOwn(t, s, parent, "parent done")

	kid, _, _ = s.Task(ctx, kid.ID)
	kid = must[Task](t)(s.Reopen(ctx, owner, kid.ID, "", 500, time.Time{}))
	if kid.Settled != Handed || !kid.Reopened[1].Handed {
		t.Fatalf("a child reopened after its parent finished: %+v", kid)
	}

	// The parent's tree past its budget holds a child, reopened or not.
	kid = finishOwn(t, s, kid, "kid done a third time")
	spend(t, s, ps.ID, 20_000)
	if _, err := s.Reopen(ctx, owner, kid.ID, "", 500, time.Time{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), parent.ID) {
		t.Fatalf("a child reopened under a spent parent: %v", err)
	}
}

// N5 (the second review): while a task is held after its hand-over, a
// message for any of its sessions waits, not only for the latest; when the
// owner gives more, what waited for each goes on to the session that takes
// it over; and the latest session's volume is kept for it (HeldFrom).
func TestN5WhatWaitsWhileATaskIsHeldGoesOnWhenItIsExtended(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, tk, "session-vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: a quarter."))
	second := tk.Sessions[1]
	spend(t, s, second, 1200)
	askAll(t, s)
	tk = must[Task](t)(s.Handover(ctx, pa, second, tk.ID, "Done: most."))
	if tk.State != Escalated {
		t.Fatalf("held: %+v", tk)
	}
	for _, id := range []string{first.ID, second} {
		if task, held, err := s.Held(ctx, id); err != nil || !held || task != tk.ID {
			t.Fatalf("a message for %s does not wait: %q %v %v", id, task, held, err)
		}
	}
	if !HeldFrom(tk, second) || HeldFrom(tk, first.ID) {
		t.Fatal("the held task's latest session's volume is not kept for the next")
	}
	var continued []string
	s.Continued = func(_ context.Context, from, to string) error { continued = append(continued, from+">"+to); return nil }
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 5000, time.Time{}))
	third := tk.Sessions[2]
	if want := []string{first.ID + ">" + third, second + ">" + third}; !slices.Equal(continued, want) {
		t.Fatalf("what waited went on as %v, want %v", continued, want)
	}
	if HeldFrom(tk, second) {
		t.Fatal("still held once taken over")
	}
}

// N5: a task held so long that its latest session's volume went cold goes
// on in a session restored from that cold copy, not on an empty volume.
func TestN5ASuccessorIsRestoredFromTheColdCopyOfTheSessionBefore(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, tk, "session-vol-1")
	spend(t, s, first.ID, 1200)
	askAll(t, s)
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: most."))
	must[Session](t)(s.SessionEvent(ctx, first.ID, "cold", nil, func(x *Session) error {
		x.Tier, x.Volume, x.Pod = TierCold, "", ""
		x.Cold = &Copy{Repository: "s3:x", Snapshot: "c01d", At: time.Now()}
		return nil
	}))
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 5000, time.Time{}))
	h := tk.Handovers[0]
	next, _, _ := s.Session(ctx, tk.Sessions[1])
	if h.Volume != "" || h.FromCopy != "c01d" || next.Tier != TierCold || next.Volume != "" || next.Cold == nil ||
		next.Cold.Snapshot != "c01d" || next.Cold.Session != first.ID {
		t.Fatalf("the next session: %+v %+v, hand-over %+v", next, next.Cold, h)
	}
}

// toldOwner counts what the owner was told that says words.
func toldOwner(tl *told, words string) int {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	n := 0
	for _, m := range tl.msgs {
		if strings.HasPrefix(m, message.Owner+": ") && strings.Contains(m, words) {
			n++
		}
	}
	return n
}

// R6, the review of new-session-resume: a reopening by others than the
// owner gives a message's budget even to a task that had none; an answer
// does not reopen (it waits with the session) unless it is the owner's;
// and others reopen a task as often as MaxReopenings since the owner last
// did, past which a message waits for him, who is told once.
func TestR6OthersReopenWithAMessagesBudgetAFewTimesAndNotByAnAnswer(t *testing.T) {
	s, _, _, tl := newService(t)
	s.MaxReopenings = 2
	ctx := context.Background()
	tk := top(t, s, owner, "no budget")
	first := running(t, s, tk, "session-vol-1")
	spend(t, s, first.ID, 300)
	tk = finishOwn(t, s, tk, "done once")
	if tk.Budget != 0 {
		t.Fatalf("the owner's task had a budget: %d", tk.Budget)
	}
	if _, ok, err := s.ReopenFor(ctx, first.ID, "agent/builder", false, true, "a1"); ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "an answer does not reopen") {
		t.Fatalf("an agent's answer reopened it: %v %v", ok, err)
	}
	got, ok, err := s.ReopenFor(ctx, first.ID, "agent/builder", false, false, "m1")
	if err != nil || !ok || got.Budget != 300+20_000_000 || got.Reopened[0].Owner {
		t.Fatalf("an agent's reopening of a task with no budget: %v %v budget %d", ok, err, got.Budget)
	}
	tk = finishOwn(t, s, got, "done twice")
	if _, ok, err := s.ReopenFor(ctx, first.ID, "agent/builder", false, false, "m2"); err != nil || !ok {
		t.Fatalf("the second: %v %v", ok, err)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	tk = finishOwn(t, s, tk, "done thrice")
	for i, id := range []string{"m3", "m4"} {
		_, ok, err := s.ReopenFor(ctx, first.ID, "agent/builder", false, false, id)
		if ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "waits for the owner") {
			t.Fatalf("past the cap (%d): %v %v", i, ok, err)
		}
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	if tk.State != Done || tk.ReopenHeld.IsZero() || len(tk.Reopened) != 2 {
		t.Fatalf("held at its reopenings: %+v", tk)
	}
	if n := toldOwner(tl, "dispatcher task reopen "+tk.ID); n != 1 {
		t.Fatalf("the owner was told %d times", n)
	}
	// The owner's answer reopens it; others may again from there.
	if _, ok, err := s.ReopenFor(ctx, first.ID, message.Owner, true, true, "a2"); err != nil || !ok {
		t.Fatalf("the owner's answer: %v %v", ok, err)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	if !tk.ReopenHeld.IsZero() || !tk.Reopened[2].Owner {
		t.Fatalf("after the owner's reopening: %+v", tk)
	}
	tk = finishOwn(t, s, tk, "done four times")
	if _, ok, err := s.ReopenFor(ctx, first.ID, "agent/builder", false, false, "m5"); err != nil || !ok {
		t.Fatalf("after the owner's: %v %v", ok, err)
	}
	// Opened meanwhile (the owner's reopening between the look and the
	// transaction): not refused, the message routed as for an open task.
	if _, _, err := s.reopen(ctx, actor{who: "agent/builder"}, tk.ID, "", "m6", 0, time.Time{}); !errors.Is(err, errNotFinished) {
		t.Fatalf("an open task: %v", err)
	}
}
