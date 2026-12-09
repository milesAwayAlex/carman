package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// TestR2GoNewWithWhichAttendedAgent (ADR 0118): --in names an attended
// agent, or a standing one as before; without it, the one attended agent
// when there is one, and with several, an error naming them.
func TestR2GoNewWithWhichAttendedAgent(t *testing.T) {
	peers := []message.Peer{{Kind: "agent", Agent: "desk", Standing: true}, {Kind: "agent", Agent: "aide", Attended: true}}
	for in, want := range map[string]string{"": "aide", "aide": "aide", "desk": ""} {
		if got, err := conversationAgent(peers, in); err != nil || got != want {
			t.Errorf("--in %q: %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := conversationAgent(peers[:1], ""); err != nil || got != "" {
		t.Errorf("none attended: %q, %v", got, err)
	}
	two := append(peers, message.Peer{Kind: "agent", Agent: "atelier", Attended: true})
	if _, err := conversationAgent(two, ""); err == nil || !strings.Contains(err.Error(), "aide, atelier") || !strings.Contains(err.Error(), "sessions.attended.default") {
		t.Errorf("two attended, none named: %v", err)
	}
	if w := opensWith(two); !strings.Contains(w, "none is the default") {
		t.Errorf("the list, with no default: %q", w)
	}
	if w := opensWith(peers); w != "" {
		t.Errorf("the list, with one attended agent: %q", w)
	}
}

// TestR2GoNewTakesTheDefaultAttendedAgent (ADR new-attended-director):
// with several attended agents, --new without --in takes the one the
// dispatcher marks as the default; --in still names another; the list
// says which is the default and which need --in.
func TestR2GoNewTakesTheDefaultAttendedAgent(t *testing.T) {
	peers := []message.Peer{{Kind: "agent", Agent: "desk", Standing: true},
		{Kind: "agent", Agent: "aide", Attended: true, AttendedDefault: true},
		{Kind: "agent", Agent: "atelier", Attended: true}}
	for in, want := range map[string]string{"": "aide", "atelier": "atelier", "aide": "aide", "desk": ""} {
		if got, err := conversationAgent(peers, in); err != nil || got != want {
			t.Errorf("--in %q: %q, %v; want %q", in, got, err, want)
		}
	}
	if w := opensWith(peers); !strings.Contains(w, "with aide, the default") || !strings.Contains(w, "--in AGENT, with atelier") {
		t.Errorf("the list: %q", w)
	}
	// --in naming no agent is refused, naming both kinds; a standing
	// agent is gone to as before, said.
	if _, err := conversationAgent(peers, "atelir"); err == nil || !strings.Contains(err.Error(), "no attended agent") || !strings.Contains(err.Error(), "aide, atelier") {
		t.Errorf("--in a mistyped name: %v", err)
	}
	if n := standingNote(peers, "desk"); !strings.Contains(n, "desk is a standing agent, not an attended one") {
		t.Errorf("--in a standing agent, said: %q", n)
	}
	if n := standingNote(peers, "aide"); n != "" {
		t.Errorf("--in an attended agent, a note: %q", n)
	}
	// A default flag on an agent that is not attended is no default.
	odd := []message.Peer{{Kind: "agent", Agent: "aide", Attended: true}, {Kind: "agent", Agent: "atelier", Attended: true}, {Kind: "agent", Agent: "desk", AttendedDefault: true}}
	if _, err := conversationAgent(odd, ""); err == nil {
		t.Errorf("a default that is not attended is taken")
	}
}

// TestR2GoNewOpensAConversationAndCloseClosesIt (ADR 0118): --new asks the
// dispatcher to open the conversation, with what was given, and gives its
// session to go to as a session of a task; --tier and --scope are refused
// for a standing agent's pod, and --model beside --tier. --close finishes
// an open conversation's task, done, and only a conversation's.
func TestR2GoNewOpensAConversationAndCloseClosesIt(t *testing.T) {
	var asked, finished []string
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1/lifecycle/open":
			asked = append(asked, string(b))
			json.NewEncoder(w).Encode(api.Opened{Task: records.Task{ID: "t9", State: records.Open, Name: "plan"}, Session: "s9", Tier: records.TierPod})
		case strings.HasPrefix(r.URL.Path, "/v1/lifecycle/tasks/"):
			finished = append(finished, r.URL.Path+" "+string(b))
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	owner := filepath.Join(t.TempDir(), "owner.token")
	os.WriteFile(owner, []byte("o-token\n"), 0o600)
	c := config{URL: srv.URL, Token: "machine", OwnerTokenFile: owner}
	ctx := context.Background()
	peers := []message.Peer{{Kind: "agent", Agent: "desk", Standing: true}, {Kind: "agent", Agent: "aide", Attended: true}}

	s, err := openFor(ctx, c, peers, opening{Name: "plan", Dir: "/srv/code/app", Tier: "work", Scope: "repo:example.com/o/app"})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], `"agent":"aide","name":"plan","dir":"/srv/code/app"`) || !strings.Contains(asked[0], `"tier":"work"`) || !strings.Contains(asked[0], `"scope":"repo:example.com/o/app"`) || auth != "Bearer o-token" {
		t.Errorf("what was asked: %v, as %q", asked, auth)
	}
	if s.ID != "s9" || s.By() != "aide/plan" || !s.lifecycle() || s.Lifecycle.Task != "t9" || s.Mode != "interactive" {
		t.Errorf("the session to go to: %+v", s)
	}
	if _, err := openFor(ctx, c, peers, opening{Name: "x", In: "desk", Tier: "work"}); err == nil || !strings.Contains(err.Error(), "attended agent") {
		t.Errorf("--tier for a standing agent's pod: %v", err)
	}
	if _, err := openFor(ctx, c, peers, opening{Name: "x", Model: "m", Tier: "work"}); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("--model and --tier: %v", err)
	}

	// --close finds the conversation among the open tasks, so one whose
	// session never started (none listed) is closed too (review S6).
	open := []records.Node{
		{Task: records.Task{ID: "t9", Agent: "aide", Name: "plan", State: records.Open}},
		{Task: records.Task{ID: "t5", Agent: "builder", State: records.Open}},
		{Task: records.Task{ID: "t7", Agent: "aide", Name: "old", State: records.Done}},
		{Task: records.Task{ID: "t8", Agent: "atelier", Name: "notes", State: records.Open}},
		{Task: records.Task{ID: "t6", Agent: "aide", Name: "notes", State: records.Open}},
	}
	for word, want := range map[string]string{"t5": "none of your open conversations", "old": "none of your open conversations", "notes": "aide/notes, atelier/notes"} {
		if _, err := closing(open, word); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("closing %s: %v", word, err)
		}
	}
	for _, word := range []string{"plan", "aide/plan", "t9"} {
		if got, err := closing(open, word); err != nil || got.ID != "t9" {
			t.Errorf("closing %s: %+v, %v", word, got, err)
		}
	}
	got, _ := closing(open, "plan")
	if err := closeConversation(ctx, mustClient(t, c), got); err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || !strings.HasPrefix(finished[0], "/v1/lifecycle/tasks/t9 ") || !strings.Contains(finished[0], `"action":"finish"`) ||
		!strings.Contains(finished[0], `"state":"done"`) || !strings.Contains(finished[0], "closed by the owner") {
		t.Errorf("what closed it: %v", finished)
	}
	if code := goCmd([]string{"--close", "plan", "--keep"}); code != exitNoMatch {
		t.Errorf("--close with more: %d", code)
	}
}

func mustClient(t *testing.T, c config) *api.Client {
	t.Helper()
	cl, err := ownerOrMachine(c)
	if err != nil {
		t.Fatal(err)
	}
	return cl
}
