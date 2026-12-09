package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// TestR2ASessionIsToldWhatTheDispatcherSaysAtItsStart (ADR 0118): the
// words the dispatcher's answer to a start carries (a conversation's) are
// in what the session is told.
func TestR2ASessionIsToldWhatTheDispatcherSaysAtItsStart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions" {
			w.Write([]byte(`{"session":"s1","context":"This session is the owner's conversation plan."}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("DISPATCHER_URL", srv.URL)
	t.Setenv("DISPATCHER_TOKEN", "host-token")
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(dir, "no-such-token"))
	t.Setenv("CLAUDE_ENV_FILE", filepath.Join(dir, "env"))
	t.Setenv("AGENT_NAME", "")
	t.Setenv("DISPATCHER_SESSION_NAME", "")
	t.Setenv("DISPATCHER_SESSION_KIND", "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("CLAUDE_CODE_SESSION_ATTENDED", "1")
	t.Setenv("DISPATCHER_PLACE", "host")
	r, w, _ := os.Pipe()
	w.WriteString(`{"session_id":"s1","hook_event_name":"SessionStart","cwd":"/work/plan"}`)
	w.Close()
	out, ow, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, ow
	err := hook(context.Background(), map[string][]string{})
	os.Stdin, os.Stdout = oldIn, oldOut
	ow.Close()
	b, _ := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "the owner's conversation plan") {
		t.Errorf("what the session is told: %s", b)
	}
}

// TestR2TheAttendedAgentsAsTheChartGivesThem (ADR 0118): each attended
// agent with its node directories; none where the chart says none; a
// value that is no map, refused. The default for carman go --new without
// --in is one of them (ADR new-attended-director), or refused.
func TestR2TheAttendedAgentsAsTheChartGivesThem(t *testing.T) {
	get := func(v string, def ...string) func(string) string {
		env := map[string]string{"DISPATCHER_ATTENDED_AGENTS": v}
		if len(def) > 0 {
			env["DISPATCHER_ATTENDED_DEFAULT"] = def[0]
		}
		return func(k string) string { return env[k] }
	}
	got, def, err := attendedAgents(get(`{"aide":["/srv/all","/srv/s"],"bare":[]}`))
	if err != nil || def != "" || !reflect.DeepEqual(got, map[string][]string{"aide": {"/srv/all", "/srv/s"}, "bare": {}}) {
		t.Errorf("attended: %v %q, %v", got, def, err)
	}
	if got, def, err := attendedAgents(get("")); err != nil || got != nil || def != "" {
		t.Errorf("none: %v %q, %v", got, def, err)
	}
	if _, _, err := attendedAgents(get("aide")); err == nil {
		t.Errorf("a value that is no map is taken")
	}
	if _, def, err := attendedAgents(get(`{"aide":[],"bare":[]}`, "bare")); err != nil || def != "bare" {
		t.Errorf("the default: %q, %v", def, err)
	}
	if _, _, err := attendedAgents(get(`{"aide":[]}`, "other")); err == nil || !strings.Contains(err.Error(), "not one of the attended agents") {
		t.Errorf("a default that is not attended: %v", err)
	}
	if _, _, err := attendedAgents(get("", "aide")); err == nil {
		t.Errorf("a default with no attended agents is taken")
	}
}

// TestR2MessagingIsToldTheAttendedAgents (ADR 0118): messaging is told
// which agents are attended, so that a message to one by name is refused,
// and keeps their open conversations in the peers list; with none, it is
// told nothing.
func TestR2MessagingIsToldTheAttendedAgents(t *testing.T) {
	m := &message.Service{}
	attendedMessages(m, &records.Service{Attended: map[string][]string{"aide": nil}})
	if m.Attended == nil || !m.Attended("aide") || m.Attended("desk") || m.Kept == nil {
		t.Errorf("messaging is not told the attended agents")
	}
	m = &message.Service{}
	attendedMessages(m, &records.Service{})
	if m.Attended != nil || m.Kept != nil {
		t.Errorf("with none attended, messaging is told some")
	}
	attendedMessages(nil, &records.Service{Attended: map[string][]string{"aide": nil}})
}
