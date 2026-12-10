package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/notice"
)

// TestAReaderReadsFromEachOfItsPods: an agent the installation names as a
// reader (dispatcher.readers) reads the log from each of its pods as from
// its standing pod: also from a pod of the session lifecycle (a start, an
// attach: ADR 0099), which is made from the agent's job template and so
// has DISPATCHER_TOKEN, the token all agents share, beside the pod's own.
// An agent not named reads nothing from a pod of the same kind, nor does
// the shared token alone.
func TestAReaderReadsFromEachOfItsPods(t *testing.T) {
	d := &noticeLog{}
	data, _ := json.Marshal(notice.Called{Title: "A pull request waits", By: "agent/builder", Agent: "builder"})
	d.recs = []dispatch.Record{{Seq: 1, Event: dispatch.Event{ID: "notice.called/1", Type: notice.TypeCalled, Data: data}}}
	pods := map[string]message.Caller{
		"standing.pod.token": {Agent: "director", Pod: "agent-director-0"},
		"start.pod.token":    {Agent: "director", Pod: "lifecycle-start-4b0b94b9-x7489"},
		"attach.pod.token":   {Agent: "director", Pod: "lifecycle-attach-4b0b94b9-k2l9q"},
		"builder.pod.token":  {Agent: "builder", Pod: "lifecycle-start-0c1d2e3f-p0q1r"},
	}
	srv := httptest.NewServer((&api.Server{Store: d, Tokens: map[string]api.Role{"shared": api.RoleAgent}, Readers: []string{"platform", "director"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			if c, ok := pods[tok]; ok {
				return c, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	t.Setenv("DISPATCHER_URL", srv.URL)
	dir := t.TempDir()
	// pod is the environment of a pod: its own token, and the shared one
	// where the pod is made from a job's template.
	pod := func(token, shared string) {
		f := filepath.Join(dir, token)
		if err := os.WriteFile(f, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DISPATCHER_IDENTITY", f)
		t.Setenv("DISPATCHER_TOKEN", shared)
	}
	read := func(cmd ...string) error {
		old := os.Stdout
		os.Stdout, _ = os.Open(os.DevNull)
		defer func() { os.Stdout = old }()
		return run(context.Background(), cmd)
	}
	for _, p := range []struct{ name, token, shared string }{
		{"its standing pod", "standing.pod.token", ""},
		{"a lifecycle start's pod", "start.pod.token", "shared"},
		{"a lifecycle attach's pod", "attach.pod.token", "shared"},
	} {
		pod(p.token, p.shared)
		for _, cmd := range [][]string{{"notices"}, {"log", "--last", "5"}} {
			if err := read(cmd...); err != nil {
				t.Errorf("dispatcher %s, from the reader's %s: %v", strings.Join(cmd, " "), p.name, err)
			}
		}
	}
	pod("builder.pod.token", "shared")
	if err := read("notices"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("an agent not named read the notices from its lifecycle pod: %v", err)
	}
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(dir, "none"))
	t.Setenv("DISPATCHER_TOKEN", "shared")
	if err := read("notices"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("the shared agent token alone read the notices: %v", err)
	}
}

// noticeLog is a log of records, by type.
type noticeLog struct {
	api.Store
	recs []dispatch.Record
}

func (l *noticeLog) Last(_ context.Context, typ string, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if typ == "" || r.Type == typ {
			out = append(out, r)
		}
	}
	return out[max(0, len(out)-n):], nil
}
