package pgxdispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// The pty re-review's probes (ADR new-root-giver), kept as tests.

// TestProbeRaceHisEnter: a process of the pod takes at a prompt as his
// Enter comes, and his key confirms its turn; his own prompt, taken
// next, finds that turn begun just now: two prompts for one key, which
// shows. The turn is then nobody's, and so is what it makes after; a pod
// process that says its turn is over before his prompt is taken is shown
// the same way.
func TestProbeRaceHisEnter(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	_, sess, err := l.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)

	// The pod's process takes at a prompt; his key is said 300 ms later.
	took := make(chan struct{})
	go func() {
		defer close(took)
		if _, err := s.Take(ctx, a, sess.ID, "prompt", nil, 0); err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(300 * time.Millisecond)
	press(t, l, sess.ID, message.Owner)
	<-took
	// The window the ADR states: what the pod's turn made before his
	// prompt was taken is as it was made (his key confirmed it).
	if r := child(t, l, a, sess.ID, "the pod's").Request; r.Root != message.RootOwner {
		t.Errorf("the pod's child, before his prompt was taken: %+v", r)
	}
	// His harness takes his prompt.
	take(t, s, a, sess.ID, "prompt")
	r := child(t, l, a, sess.ID, "after his prompt").Request
	if r.Owners() || r.Root != message.RootUnknown || !strings.Contains(r.Why, "two prompts for one key") {
		t.Errorf("a child after his prompt joined the pod's turn: %+v", r)
	}
	x, _, err := s.Store.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if x.Turn == nil || x.Turn.Typist != "" || !strings.HasPrefix(x.Turn.Why, "two prompts for one key") {
		t.Errorf("the contested turn: %+v", x.Turn)
	}
	// A key said later does not make it anyone's.
	press(t, l, sess.ID, message.Owner)
	if r := child(t, l, a, sess.ID, "a key after the contest").Request; r.Owners() {
		t.Errorf("a contested turn confirmed by a later key: %+v", r)
	}

	// A while later: the pod's process takes at a prompt, his key confirms
	// it, and it says its turn is over before his prompt is taken.
	idle(t, s, a, sess.ID, "interactive")
	later(s, l, message.Contested+time.Second)
	take(t, s, a, sess.ID, "prompt")
	press(t, l, sess.ID, message.Owner)
	idle(t, s, a, sess.ID, "interactive")
	take(t, s, a, sess.ID, "prompt")
	r = child(t, l, a, sess.ID, "his, after the pod's turn was over").Request
	if r.Owners() || !strings.Contains(r.Why, "two prompts for one key") {
		t.Errorf("his prompt after a pod's turn begun just before it: %+v", r)
	}
	// What its turns carried shows the turn before contested too.
	x, _, err = s.Store.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	contested := 0
	for _, c := range x.Took {
		if c.Request.Cause == message.CauseTyped && strings.HasPrefix(c.Request.Why, "two prompts for one key") {
			contested++
		}
	}
	if contested != 3 {
		t.Errorf("contested turns in what it took: %d, want 3: %+v", contested, x.Took)
	}
}

// TestProbeHookTimeout: a prompt whose key is not there yet is never
// held: its take is done at once, within the hook's patience, and hands
// what waits for it; its turn is recorded as awaiting its key, nobody's,
// with a reason that does not say its harness began it of itself. His
// key, said within the window, makes it his; what it made before stays
// as it was made.
func TestProbeHookTimeout(t *testing.T) {
	s, l, cl := rooted(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	_, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	attach(t, l, sess.ID, message.Owner)
	start(t, s, cl, a, sess.ID, "main", message.Idle)
	if _, err := s.Send(ctx, owner, "", "session/"+sess.ID, "when you can, look at PR 5", ""); err != nil {
		t.Fatal(err)
	}

	// The hook gives up far sooner than any wait for a key would end.
	hook, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	got, err := s.Take(hook, a, sess.ID, "prompt", nil, 0)
	if err != nil {
		t.Fatalf("the take at his prompt, with no key yet: %v", err)
	}
	if d := time.Since(began); d > 100*time.Millisecond {
		t.Errorf("the take at his prompt took %s", d)
	}
	if len(got.Messages) != 1 {
		t.Errorf("what waited for his prompt was not handed with it: %+v", got)
	}
	before := child(t, l, a, sess.ID, "before its key")
	if r := before.Request; r.Owners() || r.Cause != message.CauseTyped || !strings.Contains(r.Why, "no key") || strings.Contains(r.Why, "of itself") {
		t.Errorf("a child before its key: %+v", r)
	}
	take(t, s, a, sess.ID, "tool")

	// His key, said 500 ms after the take: the turn is his from now on.
	time.Sleep(500 * time.Millisecond)
	press(t, l, sess.ID, message.Owner)
	if r := child(t, l, a, sess.ID, "after its key").Request; r.Root != message.RootOwner {
		t.Errorf("a child after his key confirmed the turn: %+v", r)
	}
	if k, ok, err := l.Store.Task(ctx, before.ID); err != nil || !ok || k.Request == nil || k.Request.Owners() {
		t.Errorf("the child made before his key: %+v %v", k.Request, err)
	}
}
