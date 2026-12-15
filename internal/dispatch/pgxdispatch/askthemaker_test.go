package pgxdispatch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// makerChains gives messaging the makers above each session's task, as
// the lifecycle's records would (records.Makers).
func makerChains(chains map[string][]message.Maker) func(context.Context, string) ([]message.Maker, error) {
	return func(_ context.Context, session string) ([]message.Maker, error) { return chains[session], nil }
}

// unreadFor are the messages to an address not yet read.
func unreadFor(t *testing.T, inst *Dispatcher, to string) []message.Message {
	t.Helper()
	recs, err := inst.Unread(context.Background(), []string{to}, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	var out []message.Message
	for _, r := range recs {
		var m message.Message
		if json.Unmarshal(r.Data, &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// TestAskTheMakerAMessageToTheOwnerGoesToTheSessionThatMadeItsTask (ADR
// 0138): a lead's message to the owner, from a task the
// desk's session made, goes to that session instead, with the owner noted
// as whom it was written to, under no writers' rule; the lead is told
// where it went and that the maker decides what goes to the owner. The
// maker gets it as a message it answers, told what it is; its answer
// reaches the lead; what it writes to the owner itself reaches him. The
// owner gets nothing of the lead's.
func TestAskTheMakerAMessageToTheOwnerGoesToTheSessionThatMadeItsTask(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	desk, lead := pod("desk", "pod-d"), pod("lead", "pod-l")
	cl.agents["lead"] = message.AgentInfo{Name: "lead", Class: "agent-lead"}
	start(t, s, cl, desk, "sess-desk", "tenant-isolation", message.Idle)
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{
		"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Of: "t-desk", Known: true}},
	})

	res, err := s.Send(ctx, lead, "sess-lead", "owner", "IP-4184 staging US drill needs your announcement first\nThe rest.", "")
	if err != nil || res.State == "refused" || res.To != "session/sess-desk" {
		t.Fatalf("the lead's message to the owner: %+v %v", res, err)
	}
	for _, want := range []string{"sent to agent desk's session tenant-isolation (sess-des", "which made your task; it decides what goes to the owner", "its answer comes to you as a message"} {
		if !strings.Contains(res.Detail, want) {
			t.Errorf("the lead is not told %q: %s", want, res.Detail)
		}
	}
	m := sentMessage(t, inst, res.ID)
	if m.To != "session/sess-desk" || m.Given != "owner" || m.From != "session/sess-lead" || m.Taken == nil || m.Taken.Meant != "owner" || m.Taken.Via != "" ||
		m.Taken.Maker.Session != "sess-desk" {
		t.Fatalf("the message as sent: %+v (taken %+v)", m, m.Taken)
	}
	if got := unreadFor(t, inst, "owner"); len(got) != 0 {
		t.Errorf("the owner got the lead's message: %+v", got)
	}
	got := unreadFor(t, inst, "session/sess-desk")
	if len(got) != 1 || got[0].ID != res.ID {
		t.Fatalf("the maker's messages: %+v", got)
	}
	words := message.Format(got)
	for _, want := range []string{"wrote this as a message to the owner (dispatcher send owner)", "this session, of task t-desk, made the sender's task, t-lead",
		"tell him yourself (dispatcher send owner, or notify-owner)", "dispatcher reply " + res.ID} {
		if !strings.Contains(words, want) {
			t.Errorf("the maker is not told %q:\n%s", want, words)
		}
	}
	// The maker answers; the lead gets it, though the desk's writers do
	// not name the lead.
	ans, err := s.Send(ctx, desk, "sess-desk", "", "Hold it until Monday.", res.ID)
	if err != nil || ans.State == "refused" || ans.To != "session/sess-lead" {
		t.Fatalf("the maker's answer: %+v %v", ans, err)
	}
	// The maker escalates: its own task is the owner's, and he gets it.
	esc, err := s.Send(ctx, desk, "sess-desk", "owner", "The lead's drill needs your announcement; may it go Monday?", "")
	if err != nil || esc.To != "owner" || strings.Contains(esc.Detail, "made your task") {
		t.Fatalf("the maker's message to the owner: %+v %v", esc, err)
	}
	if got := unreadFor(t, inst, "owner"); len(got) != 1 || got[0].ID != esc.ID {
		t.Errorf("the owner's messages: %+v", got)
	}
}

// TestAskTheMakerASessionWritesToItsMakerWhateverTheWriters (ADR
// 0138): a session may write to the session that made its
// task, though that session's agent's writtenBy does not name its own;
// to another session of that agent it may not.
func TestAskTheMakerASessionWritesToItsMakerWhateverTheWriters(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	desk, lead := pod("desk", "pod-d"), pod("lead", "pod-l")
	start(t, s, cl, desk, "sess-desk", "tenant-isolation", message.Idle)
	start(t, s, cl, pod("desk", "pod-d2"), "sess-other", "other", message.Idle)
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})
	if res, err := s.Send(ctx, lead, "sess-lead", "session/sess-desk", "a question", ""); err != nil || res.State == "refused" {
		t.Errorf("to its maker: %+v %v", res, err)
	}
	if res, err := s.Send(ctx, lead, "sess-lead", "session/sess-other", "a question", ""); err != nil || res.State != "refused" {
		t.Errorf("to another session of the maker's agent: %+v %v", res, err)
	}
}

// TestAskTheMakerUnchangedForTheOwnersOwn (ADR 0138): a
// session with no maker (the owner's task, his conversation, a session of
// no task), a session on his machine, and an answer to his own message
// write to the owner as before.
func TestAskTheMakerUnchangedForTheOwnersOwn(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	s.Place = "mac"
	desk, lead := pod("desk", "pod-d"), pod("lead", "pod-l")
	start(t, s, cl, desk, "sess-desk", "tenant-isolation", message.Idle)
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})
	owner := message.Caller{Owner: true}

	if res, err := s.Send(ctx, desk, "sess-desk", "owner", "from a session of no maker", ""); err != nil || res.To != "owner" {
		t.Errorf("a session with no maker: %+v %v", res, err)
	}
	mac := message.Caller{Host: true, Agent: "mac"}
	if err := s.Present(ctx, mac, message.Presence{Session: "sess-mac", Kind: "interactive", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	s.Makers = makerChains(map[string][]message.Maker{
		"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}},
		"sess-mac":  {{Session: "sess-desk", Agent: "desk", Below: "t-x", Known: true}},
	})
	if res, err := s.Send(ctx, mac, "sess-mac", "owner", "from his machine", ""); err != nil || res.To != "owner" {
		t.Errorf("a session on his machine: %+v %v", res, err)
	}
	// He writes to the lead himself: its answer is his.
	q, err := s.Send(ctx, owner, "", "session/sess-lead", "how far is the drill?", "")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.Send(ctx, lead, "sess-lead", "", "half way", q.ID); err != nil || res.To != "owner" {
		t.Errorf("an answer to the owner's own message: %+v %v", res, err)
	}
	// A new message of the lead's still goes to its maker.
	if res, err := s.Send(ctx, lead, "sess-lead", "owner", "and one more thing", ""); err != nil || res.To != "session/sess-desk" {
		t.Errorf("the lead's new message: %+v %v", res, err)
	}
	if n := len(unreadFor(t, inst, "owner")); n != 3 {
		t.Errorf("the owner has %d messages, want 3", n)
	}
}

// TestAskTheMakerGoesUpPastAMakerThatIsGone (ADR 0138): a
// maker that is closed, forgotten from messaging's records, or gone as
// the lifecycle says, is passed for the next above it; with none left,
// the owner gets it as before, and his notice says why.
func TestAskTheMakerGoesUpPastAMakerThatIsGone(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	desk, lead := pod("desk", "pod-d"), pod("lead", "pod-l")
	start(t, s, cl, desk, "sess-desk", "tenant-isolation", message.Idle)
	start(t, s, cl, pod("director", "pod-r"), "sess-main", "main", message.Idle)
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	chain := []message.Maker{
		{Session: "sess-desk", Agent: "desk", Below: "t-lead", Of: "t-desk", Known: true},
		{Session: "sess-main", Agent: "director", Below: "t-desk", Known: true},
	}
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": chain})
	if err := s.Closing(ctx, message.Caller{Owner: true}, message.ClosingRequest{Session: "sess-desk"}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Send(ctx, lead, "sess-lead", "owner", "a question", "")
	if err != nil || res.To != "session/sess-main" {
		t.Fatalf("past a closed maker: %+v %v", res, err)
	}
	if m := sentMessage(t, inst, res.ID); m.Taken == nil || len(m.Taken.Passed) != 1 || !strings.Contains(m.Taken.Passed[0], "closed by owner") {
		t.Errorf("the closed maker passed is not said: %+v", m.Taken)
	}
	// The one above gone too (as the lifecycle says), and one messaging
	// does not know: to the owner, saying why.
	chain[1].Gone = "its conversation is forgotten (its archive is past its age)"
	chain = append(chain, message.Maker{Session: "sess-nobody", Below: "t-main"})
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": chain})
	res, err = s.Send(ctx, lead, "sess-lead", "owner", "another question", "")
	if err != nil || res.To != "owner" {
		t.Fatalf("with every maker gone: %+v %v", res, err)
	}
	m := sentMessage(t, inst, res.ID)
	if m.Taken != nil || len(m.Passed) != 3 || !strings.Contains(m.Passed[2], "no longer on record") {
		t.Errorf("what it passed: %+v", m.Passed)
	}
}

// TestAskTheMakerTakesNotifyOwnerToo (ADR 0138): a call of
// notify-owner from a pod made for a session of a task another session
// made (the session its token's labels name) is sent to that session as
// a message, said to be a notice; with no maker, or from a pod that is
// not one session's, nothing is recorded and the caller notifies the
// owner as before.
func TestAskTheMakerTakesNotifyOwnerToo(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	desk := pod("desk", "pod-d")
	start(t, s, cl, desk, "sess-desk", "tenant-isolation", message.Idle)
	lead := pod("lead", "pod-l")
	lead.Session = "sess-lead"
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})

	call := message.NoticeCall{Title: "IP-4184 staging US drill needs your announcement first", Text: "The drill starts Monday.", Urgency: "today", Link: "https://example.invalid/pr/1"}
	res, err := s.NoticeToMaker(ctx, lead, call)
	if err != nil || res.State == message.ForOwner || res.To != "session/sess-desk" || !strings.Contains(res.Detail, "which made your task; it decides what goes to the owner") {
		t.Fatalf("notify-owner from the lead: %+v %v", res, err)
	}
	m := sentMessage(t, inst, res.ID)
	if m.Taken == nil || m.Taken.Via != message.ViaNotify || !strings.Contains(m.Body, "IP-4184") || !strings.Contains(m.Body, "Link: https://example.invalid/pr/1") ||
		!strings.Contains(m.Body, "urgency today") {
		t.Fatalf("the notice as a message: %+v", m)
	}
	if words := message.Format([]message.Message{m}); !strings.Contains(words, "wrote this as a notice to the owner (notify-owner)") {
		t.Errorf("the maker is not told it was a notice:\n%s", words)
	}
	// No maker: the owner's, nothing recorded.
	s.Makers = makerChains(nil)
	if res, err := s.NoticeToMaker(ctx, lead, call); err != nil || res.State != message.ForOwner || res.ID != "" {
		t.Errorf("with no maker: %+v %v", res, err)
	}
	// A pod that is not one session's (no session on its labels).
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})
	if res, err := s.NoticeToMaker(ctx, pod("lead", "pod-l"), call); err != nil || res.State != message.ForOwner {
		t.Errorf("from a pod of no session: %+v %v", res, err)
	}
	if n := len(unreadFor(t, inst, "owner")); n != 0 {
		t.Errorf("the owner has %d messages", n)
	}
}

// TestAskTheMakerWhoseTaskFinishedAndIsNotResumed (ADR
// 0138): a maker whose task finished is resumed for the
// message as any follow-up; where it is not resumed, the message goes on
// to the owner as its sender wrote it, saying why, and is not left with
// nobody.
func TestAskTheMakerWhoseTaskFinishedAndIsNotResumed(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, finished: map[string]bool{"sess-maker": true}, refuse: map[string]string{}}
	s.Lifecycle = lc
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	maker, lead := pod("life", "pod-m"), pod("lead", "pod-l")
	start(t, s, cl, maker, "sess-maker", "t-maker", message.Idle)
	cl.set("pod-m", false)
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-maker", Agent: "life", Below: "t-lead", Of: "t-maker", Known: true}}})

	res, err := s.Send(ctx, lead, "sess-lead", "owner", "a question", "")
	if err != nil || res.To != "session/sess-maker" || len(lc.resumed) != 1 {
		t.Fatalf("to a maker whose task finished: %+v %v, resumed %v", res, err, lc.resumed)
	}
	lc.refuse["sess-maker"] = "its follow-up budget is spent"
	res, err = s.Send(ctx, lead, "sess-lead", "owner", "another question", "")
	if err != nil || res.To != "session/sess-maker" || !strings.Contains(res.Detail, "went on to the owner") {
		t.Fatalf("to a maker not resumed: %+v %v", res, err)
	}
	got := unreadFor(t, inst, "owner")
	if len(got) != 1 || got[0].Instead != res.ID || got[0].From != "session/sess-lead" || !strings.Contains(got[0].Body, "another question") ||
		!strings.Contains(got[0].Body, "its follow-up budget is spent") {
		t.Fatalf("the owner's: %+v", got)
	}
}

// TestAskTheMakerReviewCases (ADR 0138), from the review of
// the slice: a maker the lifecycle has and messaging has not yet (one
// that took its task over and waits to start) is reached through the
// latest session before it that messaging has, and one messaging forgot
// is passed; a pod made for one session that names none writes as that
// session; a job's run that ended is passed; a session writes to any
// session of its maker's task.
func TestAskTheMakerReviewCases(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	desk, lead := pod("desk", "pod-d"), pod("lead", "pod-l")
	start(t, s, cl, desk, "sess-desk", "t-desk", message.Idle)
	lead.Session = "sess-lead"
	start(t, s, cl, lead, "sess-lead", "t-lead", message.Busy)

	// Took over, not yet started: through the one before it.
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk-2", Agent: "desk", Below: "t-lead", Of: "t-desk", Known: true, Before: []string{"sess-desk"}}}})
	res, err := s.Send(ctx, lead, "sess-lead", "owner", "a question", "")
	if err != nil || res.To != "session/sess-desk" {
		t.Fatalf("to a maker messaging has not heard of yet: %+v %v", res, err)
	}
	if res, err := s.Send(ctx, lead, "sess-lead", "session/sess-desk", "to the session that made my task", ""); err != nil || res.State == "refused" {
		t.Errorf("to a session of its maker's task before the latest: %+v %v", res, err)
	}
	// Forgotten by messaging, every session of it: passed, to the owner.
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-gone", Agent: "desk", Below: "t-lead", Known: true, Before: []string{"sess-gone-0"}}}})
	res, err = s.Send(ctx, lead, "sess-lead", "owner", "another", "")
	if err != nil || res.To != "owner" {
		t.Fatalf("a maker messaging forgot: %+v %v", res, err)
	}
	if m := sentMessage(t, inst, res.ID); len(m.Passed) != 1 || !strings.Contains(m.Passed[0], "forgotten there") {
		t.Errorf("why: %+v", m.Passed)
	}
	// No session named: the pod's own, by its token.
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})
	res, err = s.Send(ctx, lead, "", "owner", "no session named", "")
	if err != nil || res.To != "session/sess-desk" {
		t.Fatalf("a pod of one session naming none: %+v %v", res, err)
	}
	if m := sentMessage(t, inst, res.ID); m.From != "session/sess-lead" {
		t.Errorf("sent as %s", m.From)
	}
	// A job's run that ended made it: passed.
	job := pod("builder", "pod-b")
	cl.set("pod-b", true)
	if err := s.Present(ctx, job, message.Presence{Session: "sess-job", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, job, message.Presence{Session: "sess-job", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": {{Session: "sess-job", Below: "t-lead"}}})
	res, err = s.Send(ctx, lead, "sess-lead", "owner", "from under a job", "")
	if err != nil || res.To != "owner" {
		t.Fatalf("a job's ended run as maker: %+v %v", res, err)
	}
	if m := sentMessage(t, inst, res.ID); len(m.Passed) != 1 || !strings.Contains(m.Passed[0], "a run that has ended") {
		t.Errorf("why: %+v", m.Passed)
	}
}

// TestAskTheMakerAnAnswerAfterAHandOverIsTheOwners (ADR
// 0138): the owner's message to a session that handed its
// task over is forwarded saying to answer the message itself; that answer
// goes to him, not to the maker.
func TestAskTheMakerAnAnswerAfterAHandOverIsTheOwners(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, next: map[string]string{"sess-l1": "sess-l2"}}
	s.Lifecycle = lc
	desk := pod("desk", "pod-d")
	start(t, s, cl, desk, "sess-desk", "t-desk", message.Idle)
	l1, l2 := pod("life", "pod-1"), pod("life", "pod-2")
	start(t, s, cl, l1, "sess-l1", "t-lead", message.Idle)
	cl.set("pod-1", false)
	start(t, s, cl, l2, "sess-l2", "t-lead", message.Busy)
	s.Makers = makerChains(map[string][]message.Maker{"sess-l2": {{Session: "sess-desk", Agent: "desk", Below: "t-lead", Known: true}}})

	q, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-l1", "how far is it?", "")
	if err != nil {
		t.Fatal(err)
	}
	fwd := sentMessage(t, inst, "fwd-"+q.ID)
	if !strings.Contains(fwd.Body, "dispatcher reply "+q.ID+" ") {
		t.Fatalf("the forward does not say to answer the message itself: %s", fwd.Body)
	}
	res, err := s.Send(ctx, l2, "sess-l2", "", "half way", q.ID)
	if err != nil || res.To != "owner" {
		t.Fatalf("the successor's answer to the owner's message: %+v %v", res, err)
	}
}

// TestR10_ALeftoverGoesToItsSessionOrTheOneAbove (ADR
// new-trial-orphans-to-maker): what a session left in the sandbox is told
// by the dispatcher to that session; past it, once closed, to the first
// session above its task that is not gone (ADR 0138's path), the message
// saying why it came there; with every one gone, to nobody, for the watch
// to tell the owner.
func TestR10_ALeftoverGoesToItsSessionOrTheOneAbove(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	start(t, s, cl, pod("desk", "pod-d"), "sess-desk", "tenant-isolation", message.Idle)
	start(t, s, cl, pod("lead", "pod-l"), "sess-lead", "t-lead", message.Idle)
	chain := []message.Maker{{Session: "sess-desk", Agent: "desk", Below: "t-lead", Of: "t-desk", Known: true}}
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": chain})
	self := message.Maker{Session: "sess-lead", Known: true}
	because := message.Cause{Event: "sandbox.leftover/1", Type: "sandbox.leftover", Source: "sandbox"}

	to, passed, err := s.FromDispatcherToMaker(ctx, self, "Left over in the sandbox: job/x", because)
	if err != nil || to != "sess-lead" || len(passed) != 0 {
		t.Fatalf("to the session that made it: %q %v %v", to, passed, err)
	}
	got := unreadFor(t, inst, "session/sess-lead")
	if len(got) != 1 || got[0].From != message.Dispatcher || got[0].Because == nil || got[0].Because.Event != "sandbox.leftover/1" || strings.Contains(got[0].Body, "came to you") {
		t.Fatalf("its message: %+v", got)
	}

	if err := s.Closing(ctx, message.Caller{Owner: true}, message.ClosingRequest{Session: "sess-lead"}); err != nil {
		t.Fatal(err)
	}
	to, passed, err = s.FromDispatcherToMaker(ctx, self, "Left over in the sandbox: job/y", because)
	if err != nil || to != "sess-desk" || len(passed) != 1 || !strings.Contains(passed[0], "closed by owner") {
		t.Fatalf("past the closed session: %q %v %v", to, passed, err)
	}
	got = unreadFor(t, inst, "session/sess-desk")
	if len(got) != 1 || !strings.Contains(got[0].Body, "job/y") || !strings.Contains(got[0].Body, "came to you") || !strings.Contains(got[0].Body, "closed by owner") {
		t.Fatalf("the message above: %+v", got)
	}

	chain[0].Gone = "its conversation is forgotten (its archive is past its age)"
	s.Makers = makerChains(map[string][]message.Maker{"sess-lead": chain})
	to, passed, err = s.FromDispatcherToMaker(ctx, self, "Left over in the sandbox: job/z", because)
	if err != nil || to != "" || len(passed) != 2 {
		t.Fatalf("with every one gone: %q %v %v", to, passed, err)
	}
	if got := unreadFor(t, inst, "owner"); len(got) != 0 {
		t.Errorf("the owner got a message: it is the watch's to tell him: %+v", got)
	}
}
