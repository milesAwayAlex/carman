package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
)

// The sweep reads a task as finished only in a final state, and as live
// while a session of it has a pod or is held for its commands.
func TestR6_TreeStateOf(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	shown := func(state string, tiers ...string) records.Shown {
		var sh records.Shown
		sh.State, sh.Finished = state, at
		for _, tier := range tiers {
			sh.Sessions = append(sh.Sessions, records.Session{Tier: tier})
		}
		return sh
	}
	for _, c := range []struct {
		sh             records.Shown
		finished, live bool
	}{
		{shown(records.Open, records.TierPod), false, true},
		{shown(records.Waiting, records.TierHot), false, false},
		{shown(records.Done, records.TierCold), true, false},
		{shown(records.Done, records.TierPassed, records.TierPod), true, true},
		{shown(records.Cancelled, records.TierHeld), true, true},
		{shown(records.Failed), true, false},
	} {
		st := stateOf(c.sh)
		if !st.Known || st.Finished != c.finished || st.Live != c.live || !st.At.Equal(at) {
			t.Errorf("%s %v: %+v", c.sh.State, c.sh.Sessions, st)
		}
	}
}

func TestR6_TreeNeedsTheSharedWork(t *testing.T) {
	getenv := func(string) string { return "" }
	if err := treeCmd(t.Context(), getenv, []string{"list"}, nil, nil); err == nil || !strings.Contains(err.Error(), "sharedWork") {
		t.Fatalf("got %v", err)
	}
	getenv = func(k string) string {
		return map[string]string{EnvSharedWork: t.TempDir(), envSweepAfter: "soon"}[k]
	}
	if err := treeCmd(t.Context(), getenv, []string{"sweep"}, nil, nil); err == nil || !strings.Contains(err.Error(), "not a duration") {
		t.Fatalf("got %v", err)
	}
}

// The sweep's question to the dispatcher: a task it does not have (or the
// pod may not read: not found) is unknown, and kept; any other refusal is
// an error, and kept; a task it has is read by stateOf.
func TestR6_TreeTaskStates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/lifecycle/tasks/gone":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"no task gone"}`))
		case "/v1/lifecycle/tasks/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/v1/lifecycle/tasks/done":
			var sh records.Shown
			sh.ID, sh.State, sh.Finished = "done", records.Done, time.Now()
			json.NewEncoder(w).Encode(sh)
		default:
			t.Errorf("asked %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	states := taskStates(&api.Client{URL: srv.URL, Token: "t"})
	if st, err := states(t.Context(), "gone"); err != nil || st.Known {
		t.Errorf("gone: %+v %v", st, err)
	}
	if _, err := states(t.Context(), "broken"); err == nil {
		t.Error("broken: no error")
	}
	if st, err := states(t.Context(), "done"); err != nil || !st.Known || !st.Finished || st.Live {
		t.Errorf("done: %+v %v", st, err)
	}
}
