package pgxdispatch

import (
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// The final review's probe F1 (ADR new-root-giver), kept as a test: two
// prompts for one key are found by the order in which the session's
// record took them (its row's lock), not by the times their takes read
// before taking it.

// TestFinalClockOrder (F1): the pod takes at a prompt with his key, and
// his harness's take, which read the clock 50 ms before the pod's was
// recorded, is recorded after it. That is still two prompts for one key:
// the pod's turn is contested, and what is made after his prompt is not
// his.
func TestFinalClockOrder(t *testing.T) {
	s, l, a, sess := rr3(t)
	press(t, l, sess, message.Owner)
	take(t, s, a, sess, "prompt")
	if r := child(t, l, a, sess, "the pod's").Request; r.Root != message.RootOwner {
		t.Fatalf("the pod's turn, his key spent on it: %+v", r)
	}
	// His harness's take read the clock before the pod's take was recorded.
	s.Now = func() time.Time { return time.Now().Add(-50 * time.Millisecond) }
	take(t, s, a, sess, "prompt")
	s.Now = nil
	if n := contestedIn(t, s, sess); n != 1 {
		t.Errorf("contested turns in what it took: %d, want 1 (the pod's)", n)
	}
	r := child(t, l, a, sess, "after his prompt").Request
	if r.Owners() || !strings.Contains(r.Why, "two prompts for one key") {
		t.Errorf("a child after his prompt: %+v", r)
	}
}
