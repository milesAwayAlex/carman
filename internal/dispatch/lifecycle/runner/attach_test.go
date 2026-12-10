package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// suspend gives a session a first pod that started and went: hot, its
// conversation begun.
func (h *harness) suspend(session, pod string) {
	h.t.Helper()
	ctx := context.Background()
	h.pod(pod, session)
	if _, err := h.runner.Report(ctx, "builder", pod, Report{Session: session, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", pod, Report{Session: session, Kind: KindHot, Reason: "the grace passed"}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) lastSubmitted() dispatch.TaskSpec {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.submitted[len(h.submitted)-1]
}

// R6 (ADR 0104): going into a suspended session wakes it for
// the person, ahead of every other wake, once however often he asks while
// it comes; its pod's start ends the wake; then it is gone to in that pod,
// and while a terminal is at it the records say so.
func TestR6_AttachWakesASuspendedSessionOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.suspend(sid, "p1")
	before := len(h.submitted)

	st, err := h.runner.Attach(ctx, sid, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if st.Ready || st.Wake == "" || st.Tier != records.TierHot || st.Doing == "" || st.TaskState != records.Open || st.Title != "a change" {
		t.Fatalf("the first ask: %+v", st)
	}
	if len(h.submitted) != before+1 {
		t.Fatalf("submitted %d wakes; want one", len(h.submitted)-before)
	}
	w := h.lastSubmitted()
	if w.ID != st.Wake || !strings.HasPrefix(w.ID, "lifecycle-attach/"+sid+"/") || w.Priority != PriorityAttach || w.Pool != Pool || !strings.Contains(string(w.Payload), `"TASK_LIFECYCLE":"attach"`) {
		t.Fatalf("the wake: %+v %s", w, w.Payload)
	}
	// Asked again while it comes: the same wake, nothing more.
	h.now = h.now.Add(10 * time.Second)
	again, err := h.runner.Attach(ctx, sid, "owner")
	if err != nil || again.Wake != st.Wake || len(h.submitted) != before+1 {
		t.Fatalf("asked again: %+v, %v, %d submitted", again, err, len(h.submitted)-before)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if len(s.Wakes) != 1 || s.Wakes[0].Kind != Attach {
		t.Fatalf("wakes on record: %+v", s.Wakes)
	}

	// Its Job is the session's, and its pod's start ends the wake.
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: w, Number: 1, Name: dispatch.AttemptName(w.ID, 1)}); err != nil {
		t.Fatal(err)
	}
	h.pod("p2", sid)
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Attach}); err != nil {
		t.Fatal(err)
	}
	s, _, _ = h.records.Session(ctx, sid)
	if len(s.Wakes) != 0 || s.LastWakeKind != "attach" || s.Pod != "p2" {
		t.Fatalf("after the pod's start: wakes %+v, last wake %q, pod %q", s.Wakes, s.LastWakeKind, s.Pod)
	}
	st, err = h.runner.Attach(ctx, sid, "owner")
	if err != nil || !st.Ready || st.Pod != "p2" || len(h.submitted) != before+1 {
		t.Fatalf("once its pod is there: %+v, %v", st, err)
	}

	// A terminal at it, and gone.
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindAttached, Reason: "a person's terminal"}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ = h.records.Session(ctx, sid); s.Attached == nil || s.Attached.Pod != "p2" || s.Tier != records.TierPod {
		t.Fatalf("attached: %+v, tier %s", s.Attached, s.Tier)
	}
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindLeft, Reason: "nobody at its window"}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ = h.records.Session(ctx, sid); s.Attached != nil {
		t.Fatalf("left, still attached: %+v", s.Attached)
	}
	h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindAttached})
	h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindHot})
	if s, _, _ = h.records.Session(ctx, sid); s.Attached != nil || s.Tier != records.TierHot {
		t.Fatalf("its pod went: attached %+v, tier %s", s.Attached, s.Tier)
	}
	// A minute after a wake that went, another is asked.
	h.now = h.now.Add(2 * time.Minute)
	if st, err = h.runner.Attach(ctx, sid, "owner"); err != nil || st.Wake == "" || st.Wake == w.ID || len(h.submitted) != before+2 {
		t.Fatalf("asked after the pod went: %+v, %v", st, err)
	}
}

// R6: a person's wake is not held for room (sessions.maxLive), as a
// message's is: he waits at his terminal.
func TestR6_AttachIsNotHeldForRoom(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := h.task("a").Sessions[0]
	b := h.task("b").Sessions[0]
	h.suspend(b, "pb")
	h.pod("pa", a)
	h.records.MaxLive = 1
	if err := h.starter.Start(ctx, wakeOf(b, "message-run/x", h.now)); err == nil {
		t.Fatal("a message's wake past the limit started")
	}
	st, err := h.runner.Attach(ctx, b, "owner")
	if err != nil {
		t.Fatal(err)
	}
	w := h.lastSubmitted()
	if w.ID != st.Wake {
		t.Fatalf("no wake for the person: %+v", st)
	}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: w, Number: 1, Name: dispatch.AttemptName(w.ID, 1)}); err != nil {
		t.Fatalf("a person's wake past the limit: %v", err)
	}
}

// R6: a session with a pod is gone to there; one whose pod is not there
// yet says so; one of a finished task is a follow-up by whoever goes in
// (ADR 0101); one that handed its task over names the session that has it.
func TestR6_AttachToAPodAFinishedTaskAndAHandOver(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	before := len(h.submitted)
	if st, err := h.runner.Attach(ctx, sid, "owner"); err != nil || st.Ready || st.Doing != "its pod is starting" || len(h.submitted) != before {
		t.Fatalf("its first pod not there yet: %+v, %v", st, err)
	}
	h.pod("p1", sid)
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if st, err := h.runner.Attach(ctx, sid, "owner"); err != nil || !st.Ready || st.Pod != "p1" {
		t.Fatalf("in its pod: %+v, %v", st, err)
	}

	// Its task finished: a follow-up by the owner, the task left done.
	if _, err := h.records.FinishAs(ctx, "owner", task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	// Its pod was ended with the task (the fake API deletes at once); it
	// says the session is hot as it goes.
	h.pod("p1", sid)
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	st, err := h.runner.Attach(ctx, sid, "owner")
	if err != nil || !st.FollowUp || st.Budget <= 0 || st.Wake == "" || st.TaskState != records.Done {
		t.Fatalf("a finished task's session: %+v, %v", st, err)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.FollowUp == nil || s.FollowUp.By != "owner" || !s.Ended.IsZero() {
		t.Fatalf("the follow-up on record: %+v, ended %v", s.FollowUp, s.Ended)
	}
	if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Done {
		t.Fatalf("the task is %s", got.State)
	}

	// A session that handed its task over names the one that has it.
	other := h.task("another")
	first := other.Sessions[0]
	h.pod("po", first)
	h.runner.Report(ctx, "builder", "po", Report{Session: first, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if _, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "po"}, first, other.ID, "what is done, what is left"); err != nil {
		t.Fatal(err)
	}
	other, _, _ = h.records.Task(ctx, other.ID)
	if len(other.Sessions) != 2 {
		t.Fatalf("no session took the task over: %+v", other.Sessions)
	}
	if st, err := h.runner.Attach(ctx, first, "owner"); err != nil || st.PassedTo != other.Sessions[1] || st.Wake != "" {
		t.Fatalf("a session that handed its task over: %+v, %v", st, err)
	}
	// Another agent's session, not run here, is refused.
	if _, err := h.runner.Attach(ctx, "nobody", "owner"); err == nil {
		t.Fatal("a session nobody knows was attached")
	}
}

// R6: a pod that went without saying so while a person was at it leaves
// nobody at the session: it is not listed as open at a terminal.
func TestR6_APodGoneWhileAttachedIsNotAttached(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached}); err != nil {
		t.Fatal(err)
	}
	delete(h.api.pods, "p1")
	h.now = h.now.Add(2 * time.Minute)
	list, _ := h.records.Sessions(ctx, records.SessionFilter{})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Tier != records.TierHot || s.Attached != nil {
		t.Fatalf("tier %s, attached %+v", s.Tier, s.Attached)
	}
}

// R6: a session in a pod only to compact it is not gone to there (it opens
// nothing at a terminal): he is told it compacts, and waits for it to go.
func TestR6_AttachWaitsForACompaction(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.suspend(sid, "p1")
	h.pod("pc", sid)
	if _, err := h.runner.Report(ctx, "builder", "pc", Report{Session: sid, Kind: KindPod, Lifecycle: Compact}); err != nil {
		t.Fatal(err)
	}
	before := len(h.submitted)
	st, err := h.runner.Attach(ctx, sid, "owner")
	if err != nil || st.Ready || !strings.Contains(st.Doing, "compacting") || len(h.submitted) != before {
		t.Fatalf("while it compacts: %+v, %v", st, err)
	}
}

// R9 (ADR new-root-giver): a terminal a session's pod opens is the
// owner's, or his machine's, only where he or it asked the dispatcher to
// go to the session and the dispatcher gave that pod to go to, shortly
// before: the pod's word says only that one opened. An ask while no pod
// is there to give records nothing a pod could take; the ask is taken
// once; a terminal opened after no ask, one too old, or in another pod is
// nobody's known.
func TestR9_AnAttachIsWhoAskedForIt(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	// Asked while no pod runs it: nothing to take.
	if st, err := h.runner.Attach(ctx, sid, "owner"); err != nil || st.Ready {
		t.Fatalf("no pod yet: %+v %v", st, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.AttachAsked != nil {
		t.Fatalf("an ask with no pod to give: %+v", s.AttachAsked)
	}
	h.pod("p1", sid)
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if st, err := h.runner.AttachWith(ctx, sid, "place/mac", true); err != nil || !st.Ready {
		t.Fatalf("its pod runs: %+v %v", st, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.AttachAsked == nil || s.AttachAsked.By != "place/mac" || s.AttachAsked.Pod != "p1" || !s.AttachAsked.Keys {
		t.Fatalf("the ask: %+v", s.AttachAsked)
	}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached}); err != nil {
		t.Fatal(err)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.Attached == nil || s.Attached.By != "place/mac" || !s.Attached.Keys || s.AttachAsked != nil {
		t.Fatalf("attached: %+v, ask left %+v", s.Attached, s.AttachAsked)
	}
	if who := h.records.Typist(ctx, sid); who.Root != "" || who.Awaits != message.RootMachine || !strings.Contains(who.Why, "no key") {
		t.Errorf("a prompt no key of its terminal submitted: %+v", who)
	}
	// Its terminal says a key: the prompt it submitted is the machine's,
	// once.
	if err := h.records.Pressed(ctx, sid, "p1", "owner", 0); err == nil {
		t.Errorf("a key said by another than who went there was taken")
	}
	if err := h.records.Pressed(ctx, sid, "p1", "place/mac", 0); err != nil {
		t.Fatal(err)
	}
	if who := h.records.Typist(ctx, sid); who.Root != message.RootMachine {
		t.Errorf("who types there: %+v", who)
	}
	if who := h.records.Typist(ctx, sid); who.Root != "" {
		t.Errorf("a key taken twice: %+v", who)
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindLeft})
	if who := h.records.Typist(ctx, sid); who.Root != "" {
		t.Errorf("after he left: %+v", who)
	}
	if err := h.records.Pressed(ctx, sid, "p1", "place/mac", 0); err == nil {
		t.Errorf("a key at a terminal that has left was taken")
	}
	// Opened again with no ask: nobody known.
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached})
	if s, _, _ := h.records.Session(ctx, sid); s.Attached == nil || s.Attached.By != "" || h.records.Typist(ctx, sid).Root != "" {
		t.Errorf("a terminal nobody asked for: %+v", s.Attached)
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindLeft})
	// The owner's ask, too old by the time a terminal opens.
	if _, err := h.runner.Attach(ctx, sid, "owner"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(records.AttachAskedFor + time.Minute)
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached})
	if s, _, _ := h.records.Session(ctx, sid); s.Attached == nil || s.Attached.By != "" {
		t.Errorf("an old ask: %+v", s.Attached)
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindLeft})
	// His, in time, but a terminal in another pod says it opened: not his.
	if _, err := h.runner.Attach(ctx, sid, "owner"); err != nil {
		t.Fatal(err)
	}
	h.pod("p2", sid)
	h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindAttached})
	if s, _, _ := h.records.Session(ctx, sid); s.Attached != nil && s.Attached.By != "" {
		t.Errorf("a terminal in another pod than the one he was given: %+v", s.Attached)
	}
	h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindLeft})
	// His, in time, in the pod he was given.
	if _, err := h.runner.Attach(ctx, sid, "owner"); err != nil {
		t.Fatal(err)
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached})
	if s, _, _ := h.records.Session(ctx, sid); s.Attached == nil || s.Attached.By != "owner" || s.Attached.Keys {
		t.Errorf("his attach: %+v", s.Attached)
	}
	// From a terminal that does not say its keys: what is typed there is
	// not known to be his.
	if who := h.records.Typist(ctx, sid); who.Root != "" || !strings.Contains(who.Why, "does not say its keys") {
		t.Errorf("his attach, no keys said: %+v", who)
	}
	if err := h.records.Pressed(ctx, sid, "p1", "owner", 0); err == nil {
		t.Errorf("a key from a terminal that did not say it would say them was taken")
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindLeft})
	// The machine goes to it, from a terminal that says its keys.
	if _, err := h.runner.AttachWith(ctx, sid, "place/mac", true); err != nil {
		t.Fatal(err)
	}
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindAttached})
	// Its terminal could not say its keys after all and asks again
	// without them: the terminal open there says none from now on.
	if err := h.records.Pressed(ctx, sid, "p1", "place/mac", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.AttachWith(ctx, sid, "place/mac", false); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Attached == nil || s.Attached.Keys || len(s.Attached.Pressed) != 0 {
		t.Errorf("asked again without keys: %+v", s.Attached)
	}
	if who := h.records.Typist(ctx, sid); who.Root != "" || who.Awaits != "" || !strings.Contains(who.Why, "does not say its keys") {
		t.Errorf("typed at a terminal asked again without keys: %+v", who)
	}
}
