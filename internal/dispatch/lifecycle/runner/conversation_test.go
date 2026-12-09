package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// R1 (ADR 0118): an owner's conversation's first session is made with its
// volume and woken for him, with no start of a brief; its directory is in
// its profile; Begin starts no first session of one, Revive never starts
// it, and going to it again before its pod has come wakes it again once
// the first wake has gone.
func TestR1_AConversationsFirstSessionIsAWakeForTheOwner(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.Attended = map[string][]string{"builder": nil}
	tk, ss, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "plan", Dir: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if ss.Volume != "session-"+ss.ID || ss.Profile.Cwd != "/session/work/app" {
		t.Errorf("its session: volume %q, cwd %q", ss.Volume, ss.Profile.Cwd)
	}
	if len(h.submitted) != 1 || !strings.HasPrefix(h.submitted[0].ID, "lifecycle-attach/"+ss.ID+"/") || h.submitted[0].Priority != PriorityAttach {
		t.Fatalf("submitted %+v; want one wake for the owner and no start", h.submitted)
	}
	if _, err := h.runner.Begin(ctx, tk.ID); err == nil || !strings.Contains(err.Error(), "when he goes to it") {
		t.Errorf("Begin of a conversation: %v", err)
	}
	h.now = h.now.Add(10 * time.Minute)
	if n, err := h.runner.Revive(ctx); err != nil || n != 0 || len(h.submitted) != 1 {
		t.Errorf("revived %d (%v), submitted %d; want nothing started without him", n, err, len(h.submitted))
	}
	// The first wake went with no pod: going to it wakes it again.
	st, err := h.runner.Attach(ctx, ss.ID, "owner")
	if err != nil || st.Wake == "" || st.Wake == h.submitted[0].ID || len(h.submitted) != 2 {
		t.Fatalf("going to it again: %+v, %v, submitted %d", st, err, len(h.submitted))
	}
	h.now = h.now.Add(10 * time.Second)
	if again, err := h.runner.Attach(ctx, ss.ID, "owner"); err != nil || again.Wake != st.Wake || len(h.submitted) != 2 {
		t.Errorf("asked again while it comes: %+v, %v", again, err)
	}
	// Once its pod has come, it is gone to there.
	h.pod("p1", ss.ID)
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: ss.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332"}); err != nil {
		t.Fatal(err)
	}
	if st, err := h.runner.Attach(ctx, ss.ID, "owner"); err != nil || !st.Ready || st.Pod != "p1" {
		t.Errorf("once its pod is there: %+v, %v", st, err)
	}
}

// R6 (ADR 0118): a conversation with no directory works on its volume,
// and one given an absolute directory works there.
func TestR6_AConversationsDirectoryIsItsSessionsCwd(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.Attended = map[string][]string{"builder": {"/srv/code"}}
	_, plain, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	_, there, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "there", Dir: "/srv/code/app"})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Profile.Cwd != Mount+"/work" || there.Profile.Cwd != "/srv/code/app" {
		t.Errorf("cwd: %q and %q", plain.Profile.Cwd, there.Profile.Cwd)
	}
}

// R6 (ADR 0118, review): with an attended agent, a task of an agent that
// is no conversation still starts with its brief once Begin is split.
func TestR6_ATaskThatIsNoConversationStillStarts(t *testing.T) {
	h := newHarness(t)
	h.records.Attended = map[string][]string{"builder": nil}
	sid := h.task("plain").Sessions[0]
	if len(h.submitted) != 1 || h.submitted[0].ID != "lifecycle-start/"+sid {
		t.Fatalf("submitted %+v; want the start of %s", h.submitted, sid)
	}
}

// R2 (ADR 0118): a pod is told the owner's conversation its task is, or is
// a child of at any depth, so that its turns are told he is not there;
// nothing for another task.
func TestR2_APodIsToldTheConversationItsTaskIsUnder(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.Attended = map[string][]string{"builder": nil}
	conv, ss, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	me := message.Caller{Agent: "builder", Pod: "p1"}
	kid, err := h.records.Create(ctx, me, records.NewTask{Title: "kid", Done: "d", Session: ss.ID, Budget: 1000})
	if err != nil {
		t.Fatal(err)
	}
	grand, err := h.records.Create(ctx, me, records.NewTask{Title: "grandkid", Done: "d", Session: kid.Sessions[0], Budget: 500})
	if err != nil {
		t.Fatal(err)
	}
	other, err := h.records.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "other", Done: "d", Agent: "builder", Brief: "b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		task Task
		want string
	}{{conv, "plan"}, {kid, "plan"}, {grand, "plan"}, {other, ""}} {
		if got := h.runner.conversationOf(ctx, c.task); got != c.want {
			t.Errorf("task %s (%s): %q, want %q", c.task.ID, c.task.Title, got, c.want)
		}
	}
	h.pod("p1", ss.ID)
	reply, err := h.runner.Report(ctx, "builder", "p1", Report{Session: ss.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332"})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := reply.(PodReply); !ok || r.Conversation != "plan" {
		t.Errorf("the conversation's pod is told %+v", reply)
	}
}

// R6 (ADR 0118): what a pod's set-up could not install is on the
// session's record and its pod's event, and a later pod's set-up that
// installed all clears it.
func TestR6_WhatSetUpCouldNotInstallIsOnTheRecord(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.Attended = map[string][]string{"builder": nil}
	_, ss, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	h.pod("p1", ss.ID)
	missing := []string{"marketplace example/plugins", "tracker@example"}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: ss.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332", Missing: missing}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := h.records.Session(ctx, ss.ID)
	if !slices.Equal(got.Missing, missing) {
		t.Errorf("the record has %q", got.Missing)
	}
	h.pod("p2", ss.ID)
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: ss.ID, Kind: KindPod, Lifecycle: Woken, Harness: "2.1.332"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := h.records.Session(ctx, ss.ID); got.Missing != nil {
		t.Errorf("a later pod that installed all leaves %q", got.Missing)
	}
}
