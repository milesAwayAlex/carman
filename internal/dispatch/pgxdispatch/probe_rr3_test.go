package pgxdispatch

import (
	"context"
	"strings"
	"testing"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// The third re-review's probes (ADR new-root-giver), kept as tests: a pod
// that puts a turn of its own between its prompt and his, or keeps a turn
// open for his prompt to join, still shows two prompts for one key; and a
// contest leaves no key of his to spend.

// rr3 is a conversation of the owner's, his terminal open at it and
// saying its keys, its harness idle in pod-aide.
func rr3(t *testing.T) (*message.Service, *records.Service, message.Caller, string) {
	t.Helper()
	s, l, cl := rooted(t)
	_, sess, err := l.Open(context.Background(), message.Caller{Owner: true}, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	return s, l, a, sess.ID
}

// contestedIn is how many typed turns of what the session took are two
// prompts for one key.
func contestedIn(t *testing.T, s *message.Service, session string) int {
	t.Helper()
	x, _, err := s.Store.GetSession(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range x.Took {
		if c.Request.Cause == message.CauseTyped && strings.HasPrefix(c.Request.Why, "two prompts for one key") {
			n++
		}
	}
	return n
}

// keysLeft is how many keys of his terminal no prompt took.
func keysLeft(t *testing.T, l *records.Service, session string) int {
	t.Helper()
	x, _, err := l.Store.Session(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	if x.Attached == nil {
		return 0
	}
	return len(x.Attached.Pressed)
}

// TestRR3InterposedTurn (A1, A2): a process of the pod takes at a prompt
// as his Enter comes, and his key makes its turn his; it then says its
// turn over and begins one at a tool's end, untyped, for his prompt to
// join (A1), or ends that one too, so that his prompt begins a typed turn
// with its key spent (A2). His prompt, taken within the window of the
// pod's, contests the pod's turn all the same; in A2 his own turn too.
func TestRR3InterposedTurn(t *testing.T) {
	t.Run("A1 his prompt joins an untyped turn", func(t *testing.T) {
		s, l, a, sess := rr3(t)
		press(t, l, sess, message.Owner)
		take(t, s, a, sess, "prompt")
		if r := child(t, l, a, sess, "the pod's").Request; r.Root != message.RootOwner {
			t.Fatalf("the pod's turn, his key spent on it: %+v", r)
		}
		idle(t, s, a, sess, "interactive")
		take(t, s, a, sess, "tool")
		take(t, s, a, sess, "prompt")
		if n := contestedIn(t, s, sess); n != 1 {
			t.Errorf("contested turns in what it took: %d, want 1 (the pod's)", n)
		}
		if r := child(t, l, a, sess, "after his prompt").Request; r.Owners() {
			t.Errorf("a child after his prompt: %+v", r)
		}
	})
	t.Run("A2 his prompt begins a typed turn its key spent", func(t *testing.T) {
		s, l, a, sess := rr3(t)
		press(t, l, sess, message.Owner)
		take(t, s, a, sess, "prompt")
		idle(t, s, a, sess, "interactive")
		take(t, s, a, sess, "tool")
		idle(t, s, a, sess, "interactive")
		take(t, s, a, sess, "prompt")
		r := child(t, l, a, sess, "after his prompt").Request
		if r.Owners() || !strings.Contains(r.Why, "two prompts for one key") {
			t.Errorf("his turn, its key spent by the pod's: %+v", r)
		}
		if n := contestedIn(t, s, sess); n != 2 {
			t.Errorf("contested turns in what it took: %d, want 2 (the pod's and his)", n)
		}
	})
}

// TestRR3HeldOpenTurn (A3): the pod keeps an untyped turn open, so that
// his prompt joins it and spends no key; it then says its turn over and
// takes at a prompt with his key. That turn is two prompts for one key,
// not his.
func TestRR3HeldOpenTurn(t *testing.T) {
	s, l, a, sess := rr3(t)
	take(t, s, a, sess, "tool")
	press(t, l, sess, message.Owner)
	take(t, s, a, sess, "prompt")
	idle(t, s, a, sess, "interactive")
	take(t, s, a, sess, "prompt")
	r := child(t, l, a, sess, "the pod's, on his key").Request
	if r.Owners() || !strings.Contains(r.Why, "two prompts for one key") {
		t.Errorf("the pod's turn on the key his prompt left: %+v", r)
	}
	if n := contestedIn(t, s, sess); n != 1 {
		t.Errorf("contested turns in what it took: %d, want 1", n)
	}
}

// TestRR3ContestSpendsKeys: a contest spends every key of his that fits
// either prompt, those said already and one said after it, so that none
// is left to spend.
func TestRR3ContestSpendsKeys(t *testing.T) {
	s, l, a, sess := rr3(t)
	press(t, l, sess, message.Owner)
	press(t, l, sess, message.Owner)
	take(t, s, a, sess, "prompt")
	take(t, s, a, sess, "prompt")
	if n := contestedIn(t, s, sess); n != 1 {
		t.Fatalf("contested turns in what it took: %d, want 1", n)
	}
	if n := keysLeft(t, l, sess); n != 0 {
		t.Errorf("keys left after the contest: %d", n)
	}
	press(t, l, sess, message.Owner)
	if n := keysLeft(t, l, sess); n != 0 {
		t.Errorf("a key said after the contest, that fits it, was kept")
	}
	if r := child(t, l, a, sess, "after the key").Request; r.Owners() {
		t.Errorf("a contested turn after a late key: %+v", r)
	}
}
