package pgxdispatch

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// A standing agent's pod opens again, at its start, the sessions it had
// open when its last pod went (ADR new-reopen-at-start).

func names(xs []message.ToReopen) string {
	var b []string
	for _, x := range xs {
		b = append(b, x.Name+":"+x.Was)
	}
	return strings.Join(b, " ")
}

// TestR2ReopenAtStart: the pod that takes the place of one that went is
// told the sessions that went with it, nobody having closed them and none
// having ended of itself: the latest of each name, of this agent and this
// pod's name, in the order busy first and then the most recently at work,
// each with its conversation, directory and the model it started on. The
// same before and after the dispatcher has found the old pod gone, and for
// a session it found gone before it said so on the record. Not for the
// owner's machine, nor another agent's pod.
func TestR2ReopenAtStart(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	var mu sync.Mutex
	clock := time.Now().UTC()
	s.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Second)
		return clock
	}
	old := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-old"}
	say := func(c message.Caller, p message.Presence) {
		t.Helper()
		cl.set(c.Pod, true)
		if p.Kind == "" {
			p.Kind = "interactive"
		}
		if err := s.Present(ctx, c, p); err != nil {
			t.Fatal(err)
		}
	}
	say(old, message.Presence{Session: "s-a", Name: "alpha", State: "started", Cwd: "/home/agent/work/a", Model: "claude-opus-5-5"})
	say(old, message.Presence{Session: "s-a", State: message.Idle})
	say(old, message.Presence{Session: "s-old-b", Name: "beta", State: message.Idle, Cwd: "/w/b-before"})
	say(old, message.Presence{Session: "s-old-b", State: message.Ended})
	say(old, message.Presence{Session: "s-b", Name: "beta", State: "started", Cwd: "/w/b"})
	say(old, message.Presence{Session: "s-g", Name: "gamma", State: message.Idle, Cwd: "/w/g"})
	say(old, message.Presence{Session: "s-g", State: message.Ended}) // its harness was left
	say(old, message.Presence{Session: "s-d", Name: "delta", State: message.Idle, Cwd: "/w/d"})
	if err := s.Closing(ctx, old, message.ClosingRequest{Name: "delta", How: "closed (agent-open --close)"}); err != nil {
		t.Fatal(err)
	}
	say(old, message.Presence{Session: "s-h", Name: "eta", State: message.Idle, Cwd: "/w/h"})
	if err := s.HarnessGone(ctx, old, "s-h", "its process is not there"); err != nil {
		t.Fatal(err)
	}
	say(old, message.Presence{Session: "s-z", Name: "zeta", State: message.Idle, Cwd: "/w/z"})
	say(old, message.Presence{Session: "s-head", Name: "headless", Kind: "headless", State: message.Idle})
	say(old, message.Presence{Session: "s-anon", State: message.Idle})
	// Another pod of the agent, and another agent's pod of the same name.
	say(message.Caller{Agent: "desk", Pod: "agent-desk-x", PodUID: "uid-x"}, message.Presence{Session: "s-x", Name: "other", State: message.Idle})
	say(message.Caller{Agent: "trial", Pod: "agent-desk-0", PodUID: "uid-t"}, message.Presence{Session: "s-t", Name: "theirs", State: message.Idle})

	// The pod goes; another of its name starts.
	cl.replace(old.PodUID)
	now := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "uid-new"}
	want := "beta:busy zeta:idle alpha:idle"
	r, err := s.Reopening(ctx, now)
	if err != nil || names(r.Sessions) != want {
		t.Fatalf("before the dispatcher found the old pod gone: %+v, %v", r, err)
	}
	if strings.Join(r.Closed, " ") != "delta" || strings.Join(r.Ended, " ") != "eta gamma" && strings.Join(r.Ended, " ") != "gamma eta" {
		t.Errorf("closed and ended: %+v", r)
	}
	a := r.Sessions[2]
	if a.ID != "s-a" || a.Cwd != "/home/agent/work/a" || a.Model != "claude-opus-5-5" || r.Sessions[0].ID != "s-b" || r.Sessions[0].Cwd != "/w/b" {
		t.Errorf("a session to open: %+v", r.Sessions)
	}
	if err := (&message.Router{Service: s, Logger: slog.Default()}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if x, _, _ := s.Store.GetSession(ctx, "s-b"); x.State != message.Ended || x.WentWithPod != message.Busy {
		t.Errorf("a session ended for its pod's going says what it was: %+v", x)
	}
	if r, err = s.Reopening(ctx, now); err != nil || names(r.Sessions) != want {
		t.Errorf("after: %+v, %v", r, err)
	}
	// One the dispatcher ended for its pod before it said what it was.
	if _, _, err := s.Store.AmendSession(ctx, "s-z", func(x *message.Session) { x.WentWithPod = "" }); err != nil {
		t.Fatal(err)
	}
	if r, err = s.Reopening(ctx, now); err != nil || names(r.Sessions) != want {
		t.Errorf("a session ended with its pod before the record said so: %+v, %v", r, err)
	}

	// Opened in the new pod, a name is no longer to open; any word from
	// it clears what it was when the old pod went.
	say(now, message.Presence{Session: "s-a", Name: "alpha", State: "started", Cwd: "/home/agent/work/a"})
	if x, _, _ := s.Store.GetSession(ctx, "s-a"); x.WentWithPod != "" {
		t.Errorf("a session that started again keeps what it was when its pod went: %+v", x)
	}
	if r, _ = s.Reopening(ctx, now); names(r.Sessions) != "beta:busy zeta:idle" {
		t.Errorf("a name opened in this pod is opened again: %s", names(r.Sessions))
	}
	// Closed now, it is not opened at the next start either.
	if err := s.Closing(ctx, now, message.ClosingRequest{Name: "zeta", How: "closed (agent-open --close)"}); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Reopening(ctx, now); names(r.Sessions) != "beta:busy" || !strings.Contains(strings.Join(r.Closed, " "), "zeta") {
		t.Errorf("a session closed after its pod went: %+v", r)
	}

	for _, c := range []message.Caller{
		{Owner: true},
		{Host: true, Agent: "mac"},
		{Agent: "desk"},
	} {
		if _, err := s.Reopening(ctx, c); !errors.Is(err, message.ErrForbidden) {
			t.Errorf("%+v is told: %v", c, err)
		}
	}
	// Another agent's pod of the same name is told its own, never this one's.
	r, err = s.Reopening(ctx, message.Caller{Agent: "trial", Pod: "agent-desk-0", PodUID: "uid-t2"})
	if err != nil || names(r.Sessions) != "theirs:idle" {
		t.Errorf("another agent's pod: %+v, %v", r, err)
	}
}
