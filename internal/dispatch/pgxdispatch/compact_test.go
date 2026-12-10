package pgxdispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// TestR10ACompactionIsAskedForOnce: the dispatcher's record of a
// compaction wanted of a session (ADR 0088). The meter says it keeps a
// session to be compacted; the session's pod is told at its watcher's
// pass, and no other pod; the watcher says what became of asking, and
// from then nothing more is asked for that rest, whoever asks again (a
// meter that restarted, a watcher that restarted). The harness's hook
// says it compacted, and the meter is told so. A session that cannot be
// asked (a job's, one that ended, one on the owner's machine) is said to
// be one that cannot.
func TestR10ACompactionIsAskedForOnce(t *testing.T) {
	s, cl, _ := messaging(t)
	s.Place = "host"
	ctx := context.Background()
	c := clocked(s)
	d, other := pod("desk", "pod-d"), pod("desk", "pod-e")
	start(t, s, cl, d, "large", "front", message.Busy)
	start(t, s, cl, other, "elsewhere", "back", message.Idle)
	cl.set("pod-j", true)
	if err := s.Present(ctx, pod("trial", "pod-j"), message.Presence{Session: "job", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	hostStart(t, s, "h-1", "proj", message.Idle)
	if ids, err := s.Compactable(ctx); err != nil || len(ids) != 2 {
		t.Fatalf("whose harness can be asked: %v, %v", ids, err)
	}
	rest := message.Compaction{Account: "a", Limit: "five_hour", Rest: 1796324400, AskBy: c.now().Add(4 * time.Minute)}
	for _, id := range []string{"job", "h-1", "nobody"} {
		if state, err := s.WantCompaction(ctx, id, rest); err != nil || state != message.CompactCannot {
			t.Errorf("a compaction wanted of %s: %q, %v", id, state, err)
		}
	}
	if state, err := s.WantCompaction(ctx, "large", rest); err != nil || state != message.CompactWanted {
		t.Fatalf("wanted: %q, %v", state, err)
	}
	if state, _ := s.CompactionOf(ctx, "large"); state != "" {
		t.Errorf("nothing asked yet, and the meter is told %q", state)
	}
	// Its own pod is told, and no other.
	at, err := s.Attending(ctx, d)
	if err != nil || len(at.Compact) != 1 || at.Compact[0].Session != "large" || at.Compact[0].Account != "a" || at.Compact[0].Shadow {
		t.Fatalf("what its pod is told: %+v, %v", at.Compact, err)
	}
	if at, _ := s.Attending(ctx, other); len(at.Compact) != 0 {
		t.Errorf("another pod is told: %+v", at.Compact)
	}
	if err := s.CompactAsked(ctx, other, "large", message.CompactTyped, ""); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("another pod said it asked: %v", err)
	}
	// Typed: from here it is asked no more, whoever wants it again.
	if err := s.CompactAsked(ctx, d, "large", message.CompactTyped, ""); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.Attending(ctx, d); len(at.Compact) != 0 {
		t.Errorf("asked again after /compact was typed: %+v", at.Compact)
	}
	if state, _ := s.WantCompaction(ctx, "large", rest); state != message.CompactTyped { // a meter that restarted says it again
		t.Errorf("wanted again for the same rest: %q", state)
	}
	if at, _ := s.Attending(ctx, d); len(at.Compact) != 0 {
		t.Errorf("asked again after the meter said it again: %+v", at.Compact)
	}
	if err := s.CompactAsked(ctx, d, "large", message.CompactTold, "a second word"); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "large"); state != "" {
		t.Errorf("typed and not yet done, the meter is told %q", state)
	}
	// Its turn ends and the harness compacts: the hook's word. The session is idle as it was.
	if err := s.Present(ctx, d, message.Presence{Session: "large", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, d, message.Presence{Session: "large", Compacted: "manual"}); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "large"); state != message.CompactDone {
		t.Errorf("after the hook the meter is told %q", state)
	}
	if x, _, _ := s.Store.GetSession(ctx, "large"); x.State != message.Idle || x.Compact == nil || x.Compact.Done.IsZero() {
		t.Errorf("the session after it compacted: %+v", x)
	}
	if err := s.Present(ctx, d, message.Presence{Session: "large", Compacted: "compact"}); err != nil { // the other hook, after
		t.Fatal(err)
	}
	steps := strings.Join(eventsOf(t, s, message.TypeSessionCompact), "\n")
	for _, want := range []string{`"state":"wanted"`, `"state":"typed"`, `"state":"done"`} {
		if strings.Count(steps, want) != 1 {
			t.Errorf("the record does not hold %s once:\n%s", want, steps)
		}
	}
	// Another rest (the limit reset, and was passed again): asked anew.
	next := rest
	next.Rest += 5 * 3600
	if state, _ := s.WantCompaction(ctx, "large", next); state != message.CompactWanted {
		t.Errorf("wanted for another rest: %q", state)
	}
	if at, _ := s.Attending(ctx, d); len(at.Compact) != 1 {
		t.Errorf("not asked for another rest: %+v", at.Compact)
	}
	// A person at the window, told: the meter is told so.
	if err := s.CompactAsked(ctx, d, "large", message.CompactTold, "a person is there"); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "large"); state != message.CompactTold {
		t.Errorf("told, the meter is told %q", state)
	}
	// The person compacts: it counts.
	if err := s.Present(ctx, d, message.Presence{Session: "large", Compacted: "manual"}); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "large"); state != message.CompactDone {
		t.Errorf("the person compacted, and the meter is told %q", state)
	}
}

// TestR10ACompactionNobodyCouldAskFor: a compaction wanted that the
// watcher does not get to in time (the prompt may be in no cache then) is
// one that cannot be, for the meter and for the watcher; and where the
// meter moved the session as it was after /compact had been typed, the
// record says that the compaction will follow all the same. In shadow the
// watcher is told to type nothing, and what it would have typed counts as
// done once the session's turn has ended.
func TestR10ACompactionNobodyCouldAskFor(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	c := clocked(s)
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "late", "front", message.Busy)
	start(t, s, cl, d, "moved", "back", message.Busy)
	start(t, s, cl, d, "shadowed", "side", message.Busy)
	want := message.Compaction{Account: "a", Limit: "five_hour", Rest: 1796324400, AskBy: c.now().Add(4 * time.Minute)}
	for _, id := range []string{"late", "moved"} {
		if _, err := s.WantCompaction(ctx, id, want); err != nil {
			t.Fatal(err)
		}
	}
	shadow := want
	shadow.Shadow = true
	if _, err := s.WantCompaction(ctx, "shadowed", shadow); err != nil {
		t.Fatal(err)
	}
	// Typed, and then the meter moved the session as it was.
	if err := s.CompactAsked(ctx, d, "moved", message.CompactTyped, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.LeftUncompacted(ctx, "moved", "not compacted: its turn went on for 12 requests past the limit without ending"); err != nil {
		t.Fatal(err)
	}
	steps := strings.Join(eventsOf(t, s, message.TypeSessionCompact), "\n")
	if !strings.Contains(steps, "/compact was typed already and cannot be taken back: the compaction follows") {
		t.Errorf("the record of a session moved after /compact was typed:\n%s", steps)
	}
	// Shadow: the pod is told to type nothing; what it would have typed is done when the turn ends.
	at, _ := s.Attending(ctx, d)
	var told *message.CompactAsk
	for i := range at.Compact {
		if at.Compact[i].Session == "shadowed" {
			told = &at.Compact[i]
		}
	}
	if told == nil || !told.Shadow {
		t.Fatalf("what the pod is told in shadow: %+v", at.Compact)
	}
	// The words come with the ask, the dispatcher's own for the reason.
	if words, tell := message.CompactWords(message.CompactAtLimit); told.Words != words || told.Tell != tell || words == "" {
		t.Errorf("the words sent with the ask: %q, %q", told.Words, told.Tell)
	}
	if err := s.CompactAsked(ctx, d, "shadowed", message.CompactWould, ""); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "shadowed"); state != "" {
		t.Errorf("in shadow, the turn still running: %q", state)
	}
	if err := s.Present(ctx, d, message.Presence{Session: "shadowed", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.CompactionOf(ctx, "shadowed"); state != message.CompactDone {
		t.Errorf("in shadow, the turn ended: %q", state)
	}
	// A compaction the harness or a person starts by itself, before the
	// watcher has typed anything, is the compaction: nothing is typed after.
	start(t, s, cl, d, "by-itself", "own", message.Busy)
	if _, err := s.WantCompaction(ctx, "by-itself", want); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, d, message.Presence{Session: "by-itself", Compacted: "auto"}); err != nil {
		t.Fatal(err)
	}
	at, _ = s.Attending(ctx, d)
	for _, k := range at.Compact {
		if k.Session == "by-itself" {
			t.Errorf("a session that compacted by itself is still to be asked: %+v", k)
		}
	}
	if state, _ := s.CompactionOf(ctx, "by-itself"); state != message.CompactDone {
		t.Errorf("it compacted by itself, and the meter is told %q", state)
	}
	if err := s.CompactAsked(ctx, d, "by-itself", message.CompactTyped, ""); err != nil { // a watcher that had it in hand
		t.Fatal(err)
	}
	if x, _, _ := s.Store.GetSession(ctx, "by-itself"); x.Compact == nil || x.Compact.State != message.CompactDone || x.State != message.Busy {
		t.Errorf("after it compacted by itself: %+v", x)
	}
	// Too late for the one nobody got to.
	c.add(5 * time.Minute)
	if state, _ := s.CompactionOf(ctx, "late"); state != message.CompactCannot {
		t.Errorf("past the time to ask, the meter is told %q", state)
	}
}

// TestR10ACompactionLetBeBeforeItWasAskedIsWantedAgain: the meter stopped
// waiting for a session's compaction before its watcher asked (its agent
// was held to an account by name, ADR new-leave-at-the-line); wanted
// again for the same line, its pod is told again. One typed and then let
// be is not wanted again: /compact runs all the same.
func TestR10ACompactionLetBeBeforeItWasAskedIsWantedAgain(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	c := clocked(s)
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "held", "front", message.Busy)
	start(t, s, cl, d, "typed", "back", message.Busy)
	line := message.Compaction{Account: "a", Limit: "seven_day", Rest: 1796407200, AskBy: c.now().Add(50 * time.Minute), Reason: message.CompactAtLine}
	for _, id := range []string{"held", "typed"} {
		if _, err := s.WantCompaction(ctx, id, line); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CompactAsked(ctx, d, "typed", message.CompactTyped, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"held", "typed"} {
		if err := s.LeftUncompacted(ctx, id, "not compacted: its agent is held to an account by name"); err != nil {
			t.Fatal(err)
		}
	}
	if at, _ := s.Attending(ctx, d); len(at.Compact) != 0 {
		t.Fatalf("let be, its pod is told: %+v", at.Compact)
	}
	if state, err := s.WantCompaction(ctx, "held", line); err != nil || state != message.CompactWanted {
		t.Errorf("wanted again: %q, %v", state, err)
	}
	if state, err := s.WantCompaction(ctx, "typed", line); err != nil || state != message.CompactTyped {
		t.Errorf("typed, wanted again: %q, %v", state, err)
	}
	if at, _ := s.Attending(ctx, d); len(at.Compact) != 1 || at.Compact[0].Session != "held" {
		t.Errorf("wanted again, its pod is told: %+v", at.Compact)
	}
}
