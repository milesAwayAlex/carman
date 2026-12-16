package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

type fakeMessageSessions map[string]message.Session

func (f fakeMessageSessions) GetSession(_ context.Context, id string) (message.Session, bool, error) {
	s, ok := f[id]
	return s, ok, nil
}

// TestR10_TheSandboxWatchKnowsWhenASessionRecordEnded (ADR
// 0130): what the watch is told of a session: its task and
// when the task finished from the lifecycle's records, that the records
// have it and when they ended it (a conversation with no task is alive
// until then), and its pod and when it was last heard from from
// messaging.
func TestR10_TheSandboxWatchKnowsWhenASessionRecordEnded(t *testing.T) {
	ctx := context.Background()
	mem := records.NewMemory()
	ended := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	seen := ended.Add(-time.Hour)
	if err := mem.Update(ctx, func(tx records.Tx) error {
		if err := tx.PutSession(records.Session{ID: "conv", Agent: "director"}); err != nil {
			return err
		}
		return tx.PutSession(records.Session{ID: "old", Agent: "director", Ended: ended})
	}); err != nil {
		t.Fatal(err)
	}
	s := sessionStates{lifecycle: &records.Service{Store: mem},
		messages: fakeMessageSessions{"conv": {ID: "conv", Agent: "director", PodUID: "p1", Seen: seen}, "mac": {ID: "mac", Agent: "owner-mac", Seen: seen}}}
	for id, want := range map[string]struct {
		found, record bool
		ended, seen   time.Time
		agent, pod    string
	}{
		"conv": {true, true, time.Time{}, seen, "director", "p1"},
		"old":  {true, true, ended, time.Time{}, "director", ""},
		"mac":  {true, false, time.Time{}, seen, "owner-mac", ""},
		"none": {false, false, time.Time{}, time.Time{}, "", ""},
	} {
		got, found, err := s.Session(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if found != want.found || got.Record != want.record || !got.Ended.Equal(want.ended) || !got.Seen.Equal(want.seen) || got.Agent != want.agent || got.PodUID != want.pod {
			t.Errorf("%s: %t %+v, want %+v", id, found, got, want)
		}
	}
}

// TestR10_TheSandboxWatchIsToldTheOwnersCredentials (ADR 0130 section
// 5): DISPATCHER_HOST_USERS, the chart's JSON list of the owner's own
// usernames, is the watch's HostUsers; empty is none, and one that is no
// list turns the watch off with the variable named.
func TestR10_TheSandboxWatchIsToldTheOwnersCredentials(t *testing.T) {
	client := &kube.Client{Namespace: "inst"}
	for in, want := range map[string][]string{`["system:admin","alex@example.com"]`: {"system:admin", "alex@example.com"}, `[]`: nil, ``: nil} {
		w, err := sandboxWatch("sb", "", "", "", "", "host", in, nil, client, nil, nil)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if !slices.Equal(w.HostUsers, want) {
			t.Errorf("%q: %q, want %q", in, w.HostUsers, want)
		}
	}
	if _, err := sandboxWatch("sb", "", "", "", "", "host", "system:admin", nil, client, nil, nil); err == nil || !strings.Contains(err.Error(), "DISPATCHER_HOST_USERS") {
		t.Errorf("a name that is no list: %v", err)
	}
}

// TestR10_TheSandboxWatchIsToldWhenTheOwnerHearsOfALeftover (ADR
// new-trial-orphans-to-maker): DISPATCHER_SANDBOX_OWNER_AFTER is how long
// after a session was told of what it left the owner is told of what is
// still there; an hour unset; one that is no duration turns the watch
// off with the variable named.
func TestR10_TheSandboxWatchIsToldWhenTheOwnerHearsOfALeftover(t *testing.T) {
	client := &kube.Client{Namespace: "inst"}
	w, err := sandboxWatch("sb", "", "", "", "45m", "host", "", nil, client, nil, nil)
	if err != nil || w.OwnerAfter != 45*time.Minute {
		t.Fatalf("45m: %v %v", w, err)
	}
	if w, err := sandboxWatch("sb", "", "", "", "", "host", "", nil, client, nil, nil); err != nil || w.OwnerAfter != 0 {
		t.Errorf("unset (the watch's hour): %v %v", w, err)
	}
	if _, err := sandboxWatch("sb", "", "", "", "an hour", "host", "", nil, client, nil, nil); err == nil || !strings.Contains(err.Error(), "DISPATCHER_SANDBOX_OWNER_AFTER") {
		t.Errorf("no duration: %v", err)
	}
}
