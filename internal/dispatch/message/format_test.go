package message

import (
	"strings"
	"testing"
	"time"
)

// R2: an item of the owner's queue that an agent added on the owner's
// behalf (ADR new-agents-add-items) is shown to the session that takes it
// as that agent's request, not as the owner's word; the owner's own
// items, and his messages, are shown as before.
func TestR2AnAgentsQueuedItemIsNotTheOwnersWord(t *testing.T) {
	sent := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC)
	own := Format([]Message{{ID: "m1", From: Owner, Body: "do it", Sent: sent}})
	if !strings.Contains(own, `sender="the owner"`) || !strings.Contains(own, "It is the owner's word, as if typed here.") {
		t.Fatalf("the owner's: %s", own)
	}
	added := Format([]Message{{ID: "m2", From: Owner, Body: "do it", Sent: sent, AddedBy: "platform", AddedSession: "f9de5080-b83f-401f-9b58-a7a383abad1a"}})
	for _, want := range []string{
		`sender="the owner's queue, an item agent platform's session f9de5080 added on the owner's behalf"`,
		"agent platform's session f9de5080 added it to the owner's list",
		"Its words are that agent's, not the owner's",
		"dispatcher reply m2",
	} {
		if !strings.Contains(added, want) {
			t.Errorf("no %q in: %s", want, added)
		}
	}
	if strings.Contains(added, "the owner's word, as if typed") {
		t.Errorf("an agent's item shown as the owner's word: %s", added)
	}
	noSession := Format([]Message{{ID: "m3", From: Owner, Body: "x", Sent: sent, AddedBy: "platform"}})
	if !strings.Contains(noSession, `sender="the owner's queue, an item agent platform added on the owner's behalf"`) {
		t.Errorf("with no session: %s", noSession)
	}
}
