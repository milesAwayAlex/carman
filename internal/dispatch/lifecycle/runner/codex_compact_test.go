package runner

import (
	"context"
	"testing"
)

// M8: a compaction of a session on Codex is counted on the dispatcher's
// session (ADR 0148, decision 7; slice B3b): Codex's PostCompact names its
// own conversation's id, and the hook says the compaction for the session
// its start named (DISPATCHER_HOOK_SESSION), which is the record's. Told
// from the session's pod it is counted, and at the second the session is
// asked for its hand-over as on the first harness; Codex's own id names
// no session of the dispatcher's.
func TestM8ACodexSessionsCompactionsAreCountedOnItsRecord(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a long change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	const conversation = "01a279ce-5a62-7393-a605-835acb588ef7" // Codex's, as its hooks name it
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindConversation, Conversation: conversation})
	if err := h.runner.Compacted(ctx, "builder", "p1", conversation, "auto"); err == nil {
		t.Error("a compaction told under Codex's own id was counted")
	}
	for _, trigger := range []string{"manual", "auto"} {
		if err := h.runner.Compacted(ctx, "builder", "p1", sid, trigger); err != nil {
			t.Fatal(err)
		}
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.Compactions != 2 || s.CompactedAt.IsZero() {
		t.Fatalf("compactions %d at %v; want 2", s.Compactions, s.CompactedAt)
	}
	if asked, _, err := h.records.Handovers(ctx); err != nil || asked != 1 {
		t.Errorf("hand-overs asked %d, %v; want the session's, at its second compaction", asked, err)
	}
}
