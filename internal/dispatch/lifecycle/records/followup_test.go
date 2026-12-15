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

func eventTypes(m *Memory) []string {
	var types []string
	for _, e := range m.Events() {
		types = append(types, e.Type)
	}
	return types
}

// R6 (ADR 0101): a message for a session whose task finished is
// a follow-up: it resumes the session, with its conversation, from its
// tier, and the task stays finished, its result as it was. Not by the
// dispatcher, the task's own session, or an answer but the owner's. When
// its pod goes, the follow-up is on the task's record with who asked and
// what it used, and the session has ended again.
func TestR6AMessageToAFinishedTasksSessionIsAFollowUp(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "fix it", Done: "d", Agent: "platform", Budget: 1000, Deadline: c.now().Add(time.Hour)}))
	first := running(t, s, tk, "session-vol-1")
	spend(t, s, first.ID, 300)
	tk = finishOwn(t, s, tk, "fixed in #12")
	must[Session](t)(s.SessionEvent(ctx, first.ID, "hot", nil, func(x *Session) error { x.Tier, x.Pod = TierHot, ""; return nil }))
	c.add(2 * time.Hour)

	for _, refused := range []struct{ from, why string }{{"dispatcher", "from the dispatcher"}, {"session/" + first.ID, "its own session"}} {
		if _, ok, err := s.FollowUpFor(ctx, first.ID, refused.from, false, false, "m0"); ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), refused.why) {
			t.Fatalf("%s resumed it: %v %v", refused.from, ok, err)
		}
	}
	if _, ok, err := s.FollowUpFor(ctx, first.ID, "agent/builder", false, true, "a1"); ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "an answer does not resume") {
		t.Fatalf("an agent's answer resumed it: %v %v", ok, err)
	}
	to, ok, err := s.FollowUpFor(ctx, first.ID, "agent/director", false, false, "m1")
	if err != nil || !ok || to != first.ID {
		t.Fatalf("a follow-up: %q %v %v", to, ok, err)
	}
	got, _, _ := s.Task(ctx, tk.ID)
	if got.State != Done || got.Result == nil || got.Result.First != "fixed in #12" || got.Finished.IsZero() || got.Budget != 1000 || len(got.FollowUps) != 0 {
		t.Fatalf("the task changed: %+v", got)
	}
	ss, _, _ := s.Session(ctx, first.ID)
	if !ss.Ended.IsZero() || ss.Tier != TierHot || ss.Volume != "session-vol-1" || ss.FollowUp == nil || ss.Resumed == nil {
		t.Fatalf("the resumed session: %+v", ss)
	}
	if f := ss.FollowUp; f.By != "agent/director" || f.Message != "m1" || f.From != TierHot || f.Budget != 5_000_000 || f.Usage != 0 || f.Charged != "" || f.Session != first.ID {
		t.Fatalf("the follow-up: %+v", f)
	}
	if r := ss.Resumed; r.By != "agent/director" || r.Was != Done || r.First != "fixed in #12" || r.From != TierHot || r.Budget != 5_000_000 {
		t.Fatalf("what its pod tells it: %+v", r)
	}
	// A second message while it is on goes to it; nothing more is started.
	if to, ok, err := s.FollowUpFor(ctx, first.ID, "agent/director", false, false, "m2"); err != nil || !ok || to != first.ID {
		t.Fatalf("a message while the follow-up is on: %q %v %v", to, ok, err)
	}
	if n := len(slices.DeleteFunc(eventTypes(m), func(e string) bool { return e != TaskFollowUp })); n != 1 {
		t.Fatalf("%d follow-ups recorded", n)
	}
	// The session cannot act on its finished task.
	if _, err := s.Finish(ctx, agent("platform"), first.ID, tk.ID, Done, Result{First: "again"}); err == nil {
		t.Fatal("a follow-up finished the task again")
	}

	spend(t, s, first.ID, 1200)
	c.add(10 * time.Minute)
	if ok, err := s.EndFollowUp(ctx, first.ID, ""); err != nil || !ok {
		t.Fatalf("ended: %v %v", ok, err)
	}
	got, _, _ = s.Task(ctx, tk.ID)
	if got.State != Done || len(got.FollowUps) != 1 || got.Usage != 300 {
		t.Fatalf("the task's follow-ups: %+v", got)
	}
	if f := got.FollowUps[0]; f.By != "agent/director" || f.Usage != 1200 || f.Outcome != FollowUpAnswered || f.Ended.IsZero() || !f.Ended.After(f.At) {
		t.Fatalf("the follow-up on record: %+v", f)
	}
	ss, _, _ = s.Session(ctx, first.ID)
	if ss.Ended.IsZero() || ss.FollowUp != nil || !strings.Contains(ss.EndReason, "a follow-up by agent/director was answered") {
		t.Fatalf("the session after its follow-up: %+v", ss)
	}
	if !slices.Contains(eventTypes(m), TaskFollowUpEnded) {
		t.Fatalf("events: %v", eventTypes(m))
	}
	if ok, err := s.EndFollowUp(ctx, first.ID, ""); ok || err != nil {
		t.Fatalf("ended twice: %v %v", ok, err)
	}
	// The owner's answer is a follow-up; a cancelled task's session answers
	// one too, and the task stays cancelled.
	if _, ok, err := s.FollowUpFor(ctx, first.ID, message.Owner, true, true, "a2"); err != nil || !ok {
		t.Fatalf("the owner's answer: %v %v", ok, err)
	}
	stopped := top(t, s, owner, "stopped")
	ks := running(t, s, stopped, "session-vol-2")
	must[Task](t)(s.Cancel(ctx, owner, "", stopped.ID, "not now"))
	if _, ok, err := s.FollowUpFor(ctx, ks.ID, "agent/director", false, false, "m3"); err != nil || !ok {
		t.Fatalf("a cancelled task's session: %v %v", ok, err)
	}
	if st, _, _ := s.Task(ctx, stopped.ID); st.State != Cancelled {
		t.Fatalf("a follow-up changed a cancelled task: %+v", st)
	}
	// A session whose task is open is no follow-up's.
	open := top(t, s, owner, "open")
	os := running(t, s, open, "session-vol-3")
	if to, ok, err := s.FollowUpFor(ctx, os.ID, "agent/director", false, false, "m4"); ok || err != nil || to != "" {
		t.Fatalf("an open task's session: %q %v %v", to, ok, err)
	}
}

// R6: a follow-up asked of a session that handed its task over is
// answered by the task's latest session, whose volume holds the earlier
// one's transcript; the earlier one stays ended.
func TestR6AFollowUpForAnEarlierSessionIsAnsweredByTheLatest(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	tk := top(t, s, owner, "long")
	first := running(t, s, tk, "session-vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: half."))
	second := tk.Sessions[1]
	tk = finishOwn(t, s, tk, "all done")
	to, ok, err := s.FollowUpFor(ctx, first.ID, message.Owner, true, false, "m1")
	if err != nil || !ok || to != second {
		t.Fatalf("the follow-up goes to %q (%v, %v), want %s", to, ok, err, second)
	}
	if ss, _, _ := s.Session(ctx, second); !ss.Ended.IsZero() || ss.FollowUp == nil || ss.FollowUp.Session != second {
		t.Fatalf("the latest session: %+v", ss)
	}
	if old, _, _ := s.Session(ctx, first.ID); old.Ended.IsZero() || old.FollowUp != nil {
		t.Fatal("the session that handed over was resumed")
	}
	// The message the dispatcher sends on to the latest finds it on.
	if to, ok, err := s.FollowUpFor(ctx, second, "dispatcher", false, false, "fwd-m1"); err != nil || !ok || to != second {
		t.Fatalf("the message sent on: %q %v %v", to, ok, err)
	}
}

// R7 (ADR 0101): a follow-up spends at most FollowUpBudget from
// its start: past it the dispatcher's minute's look ends it, stops the
// pod, and tells the asker that more is a new task. A turn of one that
// failed is not tried again; the follow-up ends failed.
func TestR7AFollowUpPastItsBudgetIsStopped(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st
	s.FollowUpBudget = 500
	tk := top(t, s, owner, "done long ago")
	ss := running(t, s, tk, "session-vol-1")
	spend(t, s, ss.ID, 10_000)
	tk = finishOwn(t, s, tk, "done")
	var continued []string
	s.Continued = func(_ context.Context, from, to string) error { continued = append(continued, from+">"+to); return nil }
	if _, ok, err := s.FollowUpFor(ctx, ss.ID, message.Owner, true, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	spend(t, s, ss.ID, 499)
	if n, err := s.FollowUps(ctx); n != 0 || err != nil {
		t.Fatalf("cut within its budget: %d %v", n, err)
	}
	spend(t, s, ss.ID, 1)
	if n, err := s.FollowUps(ctx); n != 1 || err != nil {
		t.Fatalf("not cut at its budget: %d %v", n, err)
	}
	if got := st.got(); !slices.Contains(got, ss.ID) {
		t.Fatalf("stopped %v", got)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	if tk.State != Done || len(tk.FollowUps) != 1 || tk.FollowUps[0].Outcome != FollowUpCut || tk.FollowUps[0].Usage != 500 || tk.Usage != 10_000 || !strings.Contains(tk.FollowUps[0].Cut, "budget") {
		t.Fatalf("the task: %+v", tk)
	}
	if n := toldOwner(tl, "--follows "+tk.ID); n != 1 {
		t.Fatalf("the owner was told %d times", n)
	}
	if n, _ := s.FollowUps(ctx); n != 0 {
		t.Fatal("cut twice")
	}

	// A failed turn: not a turn to try again, and the follow-up's outcome.
	if _, ok, err := s.FollowUpFor(ctx, ss.ID, message.Owner, true, false, "m2"); err != nil || !ok {
		t.Fatalf("a second follow-up: %v %v", ok, err)
	}
	cur := must[Session](t)(s.SessionEvent(ctx, ss.ID, "idle", nil, func(x *Session) error {
		if !NoteFollowUpFailure(x, "the API failed") {
			t.Error("no follow-up to note the failure on")
		}
		return nil
	}))
	if cur.FollowUp.Failed != "the API failed" || !cur.TurnFailed.IsZero() {
		t.Fatalf("after a failed turn: %+v", cur)
	}
	if ok, _ := s.EndFollowUp(ctx, ss.ID, ""); ok {
		t.Fatal("a follow-up ended while its session has a pod")
	}
	must[Session](t)(s.SessionEvent(ctx, ss.ID, "hot", nil, func(x *Session) error { x.Tier, x.Pod = TierHot, ""; return nil }))
	must[bool](t)(s.EndFollowUp(ctx, ss.ID, ""))
	tk, _, _ = s.Task(ctx, tk.ID)
	if f := tk.FollowUps[1]; f.Outcome != FollowUpFailed || f.Failed != "the API failed" {
		t.Fatalf("the failed follow-up: %+v", f)
	}
	// What waited for the session is routed again once a follow-up ends
	// (not at a cut, which would only start it again).
	if want := []string{ss.ID + ">" + ss.ID}; !slices.Equal(continued, want) {
		t.Fatalf("routed again: %v, want %v", continued, want)
	}
}

// R6 (ADR 0101): new work on a finished task is a new task that
// follows it; it follows a finished task only.
func TestR6NewWorkOnAFinishedTaskIsANewTaskThatFollowsIt(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	old := top(t, s, owner, "first round")
	running(t, s, old, "session-vol-1")
	if _, err := s.Create(ctx, owner, NewTask{Title: "more", Done: "d", Agent: "platform", Follows: old.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a task following an open one: %v", err)
	}
	if _, err := s.Create(ctx, owner, NewTask{Title: "more", Done: "d", Agent: "platform", Follows: "t-none"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a task following none: %v", err)
	}
	finishOwn(t, s, old, "first round done")
	next := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "second round", Done: "d", Agent: "platform", Follows: old.ID}))
	if next.Follows != old.ID || next.State != Open {
		t.Fatalf("the new task: %+v", next)
	}
	if o, _, _ := s.Task(ctx, old.ID); o.State != Done {
		t.Fatalf("the old task: %+v", o)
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

// R7 (ADR 0101; the review's probe): a follow-up asked by anyone
// but a session of an open task is charged to no open tree: a finished
// child's follow-up, asked by another agent, does not spend its open
// parent's budget nor hold the parent. Asked by a session of an open
// task, it is that task's work: charged to it, bounded by what its tree
// has left, refused when a limit holds it, and cut when one comes to.
// Usage that arrives after a follow-up ended is still the follow-up's.
func TestR7AFollowUpIsChargedToWhoAskedIt(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	st := &stopping{starter: starter{s: s}}
	s.Starter = st
	pa := agent("platform")
	parent := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "parent", Done: "d", Agent: "platform", Budget: 1_000_000}))
	ps := running(t, s, parent, "session-vol-p")
	kid := must[Task](t)(s.Create(ctx, pa, NewTask{Title: "kid", Done: "d", Session: ps.ID, Budget: 200_000}))
	ks := running(t, s, kid, "session-vol-k")
	spend(t, s, ks.ID, 100_000)
	kid = finishOwn(t, s, kid, "kid done")
	must[Task](t)(s.Settle(ctx, pa, ps.ID, kid.ID, "collect", ""))

	// Another agent asks: nothing of it reaches the parent.
	if _, ok, err := s.FollowUpFor(ctx, ks.ID, "agent/builder", false, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	spend(t, s, ks.ID, 1_100_000)
	askAll(t, s)
	if w := asked(t, tl, ps.ID); strings.Contains(w, "task handover") {
		t.Fatalf("the parent was asked to hand over: %q", w)
	}
	pt, _, _ := s.Task(ctx, parent.ID)
	kt, _, _ := s.Task(ctx, kid.ID)
	if kt.Usage != 100_000 || pt.Usage != 0 {
		t.Fatalf("usage: kid %d, parent %d", kt.Usage, pt.Usage)
	}
	if ss, _, _ := s.Session(ctx, ks.ID); ss.FollowUp == nil || ss.FollowUp.Usage != 1_100_000 || ss.FollowUp.Charged != "" {
		t.Fatalf("the follow-up: %+v", ss.FollowUp)
	}
	must[Session](t)(s.SessionEvent(ctx, ks.ID, "hot", nil, func(x *Session) error { x.Tier, x.Pod = TierHot, ""; return nil }))
	must[bool](t)(s.EndFollowUp(ctx, ks.ID, ""))
	// A late record of it: the follow-up's still, not the task's.
	spend(t, s, ks.ID, 7)
	kt, _, _ = s.Task(ctx, kid.ID)
	if kt.Usage != 100_000 || kt.FollowUps[0].Usage != 1_100_007 {
		t.Fatalf("after a late record: kid %d, follow-up %+v", kt.Usage, kt.FollowUps[0])
	}

	// The parent's session asks: the parent's work, within its tree's room.
	pt, _, _ = s.Task(ctx, parent.ID)
	to, ok, err := s.FollowUpFor(ctx, ks.ID, "session/"+ps.ID, false, false, "m2")
	if err != nil || !ok || to != ks.ID {
		t.Fatalf("the parent's follow-up: %q %v %v", to, ok, err)
	}
	ss, _, _ := s.Session(ctx, ks.ID)
	if f := ss.FollowUp; f.Charged != parent.ID || f.Budget != 900_000 {
		t.Fatalf("charged %q, budget %d; want %s and 900000 (the tree's room)", f.Charged, f.Budget, parent.ID)
	}
	spend(t, s, ks.ID, 50_000)
	pt, _, _ = s.Task(ctx, parent.ID)
	if pt.Usage != 50_000 {
		t.Fatalf("the parent's usage: %d", pt.Usage)
	}
	// Its tree's budget spent by its own work meanwhile: the follow-up is cut.
	spend(t, s, ps.ID, 900_000)
	if n, err := s.FollowUps(ctx); n != 1 || err != nil {
		t.Fatalf("cut at the asker's limit: %d %v", n, err)
	}
	kt, _, _ = s.Task(ctx, kid.ID)
	if f := kt.FollowUps[1]; f.Outcome != FollowUpCut || f.Usage != 50_000 || !strings.Contains(f.Cut, "charged to task "+parent.ID) {
		t.Fatalf("the cut follow-up: %+v", f)
	}
	if !slices.Contains(st.got(), ks.ID) {
		t.Fatalf("stopped %v", st.got())
	}
	if w := asked(t, tl, ps.ID); !strings.Contains(w, "was stopped: it is charged to task "+parent.ID) {
		t.Fatalf("the asker was told: %q", w)
	}
	// And with no room, the parent's session asks none.
	if _, ok, err := s.FollowUpFor(ctx, ks.ID, "session/"+ps.ID, false, false, "m3"); ok || !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "charged to its task "+parent.ID) {
		t.Fatalf("a follow-up for a spent tree: %v %v", ok, err)
	}
}

// R6, M8 (ADR 0148, decision 8): a follow-up that resumes a session from
// forgotten, where nothing of its volume was kept, clears the conversation
// its harness chose (Codex's), in the same change of the record, and says
// so in the follow-up's event: the follow-up begins another, the one case
// where a session has a second conversation. From any other tier the
// conversation comes back with the volume, and stays.
func TestR6AFollowUpFromForgottenClearsTheHarnesssConversation(t *testing.T) {
	const conv = "01a2784f-413c-7e72-8d58-2623d407f099"
	for _, tier := range []string{TierForgotten, TierArchive, TierCold, TierHot} {
		t.Run(tier, func(t *testing.T) {
			s, m, c, _ := newService(t)
			ctx := context.Background()
			tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "fix it", Done: "d", Agent: "platform", Budget: 1000, Deadline: c.now().Add(time.Hour)}))
			first := running(t, s, tk, "session-vol-1")
			must[Session](t)(s.SessionEvent(ctx, first.ID, "conversation", nil, func(x *Session) error {
				x.Conversation, x.LastRequest, x.PromptTokens = conv, c.now(), 150_000
				return nil
			}))
			finishOwn(t, s, tk, "fixed")
			must[Session](t)(s.SessionEvent(ctx, first.ID, "tier", nil, func(x *Session) error { x.Tier, x.Pod = tier, ""; return nil }))
			c.add(2 * time.Hour)
			if _, ok, err := s.FollowUpFor(ctx, first.ID, message.Owner, true, false, "m1"); err != nil || !ok {
				t.Fatalf("a follow-up: %v %v", ok, err)
			}
			ss, _, _ := s.Session(ctx, first.ID)
			var data string
			for _, e := range m.Events() {
				if e.Type == TaskFollowUp {
					data = string(e.Data)
				}
			}
			if tier == TierForgotten {
				if ss.Conversation != "" || !ss.LastRequest.IsZero() || ss.PromptTokens != 0 || ss.Resumed == nil || ss.Resumed.From != TierForgotten {
					t.Fatalf("resumed from forgotten, the record keeps the conversation %q, its last request %v and prompt %d (%+v)", ss.Conversation, ss.LastRequest, ss.PromptTokens, ss.Resumed)
				}
				if !strings.Contains(data, `"conversation_cleared":"`+conv+`"`) {
					t.Fatalf("the follow-up's event does not say the conversation was cleared: %s", data)
				}
				return
			}
			if ss.Conversation != conv || ss.PromptTokens != 150_000 || strings.Contains(data, "conversation_cleared") {
				t.Fatalf("resumed from %s, the conversation is %q; event %s", tier, ss.Conversation, data)
			}
		})
	}
}
