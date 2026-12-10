package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// lifecyclePeers are sessions of tasks (ADR 0099) as the dispatcher lists
// them: one at work in its pod, one suspended, one in the store, one at a
// terminal, and one that handed its task over.
func lifecyclePeers(now time.Time) []message.Peer {
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	life := func(task, state, tier string) *message.LifecyclePeer {
		return &message.LifecyclePeer{Task: task, TaskState: state, Tier: tier, Title: "Write the newsletter"}
	}
	return []message.Peer{
		{Address: "session/1111aaaa-0000", Kind: "session", Agent: "news", Name: "t1206-0700-aa", Running: true, State: "busy", Pod: "lifecycle-start-x-1-abcde", Mode: "headless", Seen: at(1),
			Lifecycle: life("t1206-0700-aa", "open", "pod")},
		{Address: "session/2222bbbb-0000", Kind: "session", Agent: "dreamer", Name: "tr-x-consolidate", State: "not running", Pod: "lifecycle-start-y-1-fghij", Mode: "headless", Seen: at(300),
			Lifecycle: life("tr-x-consolidate", "done", "hot")},
		{Address: "session/3333cccc-0000", Kind: "session", Agent: "news", Name: "t1205-0700-bb", State: "not running", Mode: "headless", Seen: at(3000),
			Lifecycle: life("t1205-0700-bb", "done", "cold")},
		{Address: "session/4444dddd-0000", Kind: "session", Agent: "news", Name: "t1206-0800-cc", Running: true, State: "idle", Pod: "lifecycle-attach-z-1-klmno", Mode: "interactive", Seen: at(2),
			Lifecycle: &message.LifecyclePeer{Task: "t1206-0800-cc", TaskState: "open", Tier: "pod", Attached: true}},
		{Address: "session/5555eeee-0000", Kind: "session", Agent: "news", Name: "t1206-0900-dd", State: "not running", Mode: "headless", Seen: at(60),
			Lifecycle: &message.LifecyclePeer{Task: "t1206-0900-dd", TaskState: "open", Tier: "passed", PassedTo: "6666ffff-0000"}},
	}
}

// TestR10GoListsLifecycleSessions: carman go --list (and carman top, which
// shows the same words) says of a session of a task where it is and its
// task (ADR 0104), not that it is a job's
// kept conversation; one that handed its task over is not listed.
func TestR10GoListsLifecycleSessions(t *testing.T) {
	now := time.Now()
	all := sessions(lifecyclePeers(now))
	words := map[string]string{}
	for _, s := range all {
		words[s.ID] = s.what(now)
	}
	for id, want := range map[string]string{
		"1111aaaa-0000": "busy, task t1206-0700-aa open: Write the newsletter",
		"2222bbbb-0000": "suspended (hot), task tr-x-consolidate done: Write the newsletter",
		"3333cccc-0000": "in the store (cold), task t1205-0700-bb done: Write the newsletter",
		"4444dddd-0000": "open at a terminal, task t1206-0800-cc open",
	} {
		if !strings.HasPrefix(words[id], want) {
			t.Errorf("%s: %q; want it to begin %q", id, words[id], want)
		}
		if strings.Contains(words[id], "job's conversation") || strings.Contains(words[id], "headless") {
			t.Errorf("%s: %q says it is a job's or headless", id, words[id])
		}
	}
	if _, listed := words["5555eeee-0000"]; listed {
		t.Errorf("a session that handed its task over is listed: %v", words)
	}
}

// TestR6GoIntoALifecycleSession: going to a session of a task is going to
// its pod, at a view of the session's own window with a beat, as for a
// standing agent's (ADR 0071); with no pod yet, it is woken first.
func TestR6GoIntoALifecycleSession(t *testing.T) {
	c := config{Context: "devvm", Namespace: "carman", Kubectl: "kubectl", Term: "xterm-ghostty", Host: "mac"}
	s, err := resolve(sessions(lifecyclePeers(time.Now())), "2222bbbb") // the dreamer's, suspended
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := attach(c, s); !errors.Is(err, errNoPod) {
		t.Fatalf("with no pod: %v", err)
	}
	s.Pod = "lifecycle-attach-y-1-pqrst"
	argv, dir, err := attach(c, s)
	if err != nil || dir != "" {
		t.Fatal(err)
	}
	got := strings.Join(argv, " ")
	want := "kubectl --context devvm --namespace carman exec -it lifecycle-attach-y-1-pqrst -- env AGENT_TERM=xterm-ghostty AGENT_ATTACH_ID=mac/session/2222bbbb-0000 AGENT_VIEW_BEAT=1 agent-view 2222bbbb-0000 2222bbbb-0000"
	if got != want {
		t.Errorf("argv:\n got %s\nwant %s", got, want)
	}
	if b := beat(argv); b == nil || b[len(b)-1] != "--beat" {
		t.Errorf("no beat beside it: %v", b)
	}
}

// TestR6GoWakesTheSessionForTheOwner: the dispatcher is asked until the
// session's pod is there, saying what it waits for (its volume restored,
// with the copy's size, and for how long); a session that handed its task
// over leads to the one that has it; a finished task's is a follow-up, and
// an opening the dispatcher could not record is said.
func TestR6GoWakesTheSessionForTheOwner(t *testing.T) {
	old := wakeEvery
	wakeEvery = time.Millisecond
	defer func() { wakeEvery = old }()
	since := time.Now().Add(-40 * time.Second)
	var asked []string
	answers := []api.Attached{
		{AttachState: runner.AttachState{PassedTo: "7777aaaa-0000"}},
		{AttachState: runner.AttachState{Tier: "cold", Wake: "w1", Since: since, Doing: "its volume is being restored from the store", Bytes: 34 << 20}},
		{AttachState: runner.AttachState{Tier: "cold", Wake: "w1", Since: since, Doing: "its volume is being restored from the store", Bytes: 34 << 20}},
		{AttachState: runner.AttachState{Tier: "cold", Wake: "w1", Since: since, Doing: "its pod is starting on its volume"}},
		{AttachState: runner.AttachState{Ready: true, Pod: "lifecycle-attach-w1-1-abcde", FollowUp: true, Task: "t1", TaskState: "done", Budget: 5000000}, OpeningError: "the dispatcher was restarting"},
	}
	ask := func(_ context.Context, id string) (api.Attached, error) {
		asked = append(asked, id)
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	find := func(id string) (session, bool) {
		return session{ID: id, Agent: "news", Name: "next", Latest: true, Lifecycle: &message.LifecyclePeer{Task: "t1", Tier: "cold"}}, true
	}
	var out bytes.Buffer
	s := session{ID: "5555eeee-0000", Agent: "news", Lifecycle: &message.LifecyclePeer{Task: "t1", Tier: "passed"}}
	got, err := goInto(context.Background(), ask, s, find, &out)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "7777aaaa-0000" || got.Pod != "lifecycle-attach-w1-1-abcde" || !got.Running {
		t.Errorf("gone to %+v", got)
	}
	if strings.Join(asked, " ") != "5555eeee-0000 7777aaaa-0000 7777aaaa-0000 7777aaaa-0000 7777aaaa-0000" {
		t.Errorf("asked %v", asked)
	}
	said := out.String()
	for _, want := range []string{
		"session/5555eeee-0000 handed its task over; going to the session that has it, 7777aaaa",
		"news/next (in the store (cold)): waiting for its volume is being restored from the store, a copy of 34.0 MB (40s so far)",
		"waiting for its pod is starting on its volume",
		"its task t1 is done: this is a follow-up by you (it stays done), within 5000000 weighted tokens",
		"did not record you as opening it (the dispatcher was restarting)",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("not said: %q\nin:\n%s", want, said)
		}
	}
	if strings.Count(said, "being restored") != 1 {
		t.Errorf("the same wait said twice at once:\n%s", said)
	}
}

// TestR10GoListsWhenAConversationWasVisited (ADR 0118): the list says of
// the owner's conversation when he last went to it, or that he never did,
// whether or not it runs; not while he is at it, nor of another task.
func TestR10GoListsWhenAConversationWasVisited(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.Local)
	conv := func(tier string, attached bool) *message.LifecyclePeer {
		return &message.LifecyclePeer{Task: "t1", TaskState: "open", Tier: tier, Conversation: "plan", Attached: attached}
	}
	for _, c := range []struct {
		s          session
		want, none string
	}{
		{session{ID: "a", Lifecycle: conv("cold", false), Visited: now.Add(-2 * time.Hour)}, "in the store (cold), visited 10:00, task t1 open", ""},
		{session{ID: "b", Lifecycle: conv("hot", false)}, "suspended (hot), not visited, task t1 open", ""},
		{session{ID: "c", Running: true, State: "idle", Lifecycle: conv("pod", false), Visited: now.Add(-26 * time.Hour)}, "idle, visited Dec 8 10:00, task t1 open", ""},
		{session{ID: "d", Running: true, State: "idle", Lifecycle: conv("pod", true), Visited: now}, "open at a terminal, task t1 open", "visited"},
		{session{ID: "e", Lifecycle: &message.LifecyclePeer{Task: "t2", TaskState: "open", Tier: "hot"}}, "suspended (hot), task t2 open", "visited"},
	} {
		got := c.s.what(now)
		if got != c.want && !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q; want %q", c.s.ID, got, c.want)
		}
		if c.none != "" && strings.Contains(got, c.none) {
			t.Errorf("%s: %q says %q", c.s.ID, got, c.none)
		}
	}
}

// TestR9GoAndTopSayWhoseWordsATaskTracesTo (ADR new-root-giver): carman
// go's list and carman top's row say a session's task's request root, as
// the dispatcher recorded it, in full: top's where its cut does not reach;
// a conversation's too, and a task from before it was recorded says
// unknown.
func TestR9GoAndTopSayWhoseWordsATaskTracesTo(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		lp   message.LifecyclePeer
		want string
	}{
		{message.LifecyclePeer{Task: "t1209-2235-bfa76869", TaskState: "open", Tier: "hot", Title: "Merge the branch the reviews passed", Request: "message:agent/assistant"}, "request message:agent/assistant"},
		{message.LifecyclePeer{Task: "t1209-2235-bfa76869", TaskState: "open", Tier: "hot", Request: "owner"}, "request owner"},
		{message.LifecyclePeer{Task: "t1209-2235-bfa76869", TaskState: "open", Tier: "hot", Request: "place/mac", Conversation: "main"}, "request place/mac"},
		{message.LifecyclePeer{Task: "t1209-2235-bfa76869", TaskState: "open", Tier: "hot"}, "request unknown"},
	} {
		lp := c.lp
		s := session{ID: "0123456789abcdef", Agent: "director", Running: true, State: "busy", Lifecycle: &lp}
		if got := s.row(now); !strings.Contains(got, c.want) {
			t.Errorf("top's row, %+v: %q", c.lp, got)
		}
		if got := s.line(now); !strings.Contains(got, c.want) {
			t.Errorf("go's list, %+v: %q", c.lp, got)
		}
	}
	// A session of no task says none.
	if got := (session{ID: "0123456789abcdef", Agent: "assistant", Running: true, State: "idle"}).row(now); strings.Contains(got, "request") {
		t.Errorf("a session of no task: %q", got)
	}
}
