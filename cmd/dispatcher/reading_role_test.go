package main

import (
	"context"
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
)

// TestR7TheReadingJobWritesReadingsByItsPod: `dispatcher reading` in the
// usage reading's pod writes by the pod's own token, not the shared agent
// token beside it (ADR new-reading-role): a reading and a call refused for
// a limit (ADR 0052) are both taken; the same with the shared token alone,
// or from another agent's pod, is refused and nothing is recorded.
func TestR7TheReadingJobWritesReadingsByItsPod(t *testing.T) {
	d := &readingsLog{}
	srv := httptest.NewServer((&api.Server{Store: d, Tokens: map[string]api.Role{"shared": api.RoleAgent}, ReadingAgent: "usage",
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "usage.pod.token":
				return message.Caller{Agent: "usage", Pod: "agent-usage-1-x"}, nil
			case "other.pod.token":
				return message.Caller{Agent: "platform", Pod: "platform-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	t.Setenv("DISPATCHER_URL", srv.URL)
	t.Setenv("DISPATCHER_TOKEN", "shared")
	dir := t.TempDir()
	pod := func(token string) {
		f := filepath.Join(dir, token)
		if err := os.WriteFile(f, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DISPATCHER_IDENTITY", f)
	}
	read := func(stream string) error {
		r, w, _ := os.Pipe()
		w.WriteString(stream)
		w.Close()
		old := os.Stdin
		os.Stdin = r
		defer func() { os.Stdin = old }()
		return run(context.Background(), []string{"reading", "--model", "claude-haiku-5-5", "--every", "1"})
	}
	allowed := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.2,"resetsAt":1795766400}}}}
{"type":"result","total_cost_usd":0.001}`
	refused := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day_opus","resetsAt":1795800000}}
{"type":"result","is_error":true,"result":"You've hit your limit · resets 6pm (UTC)"}`

	pod("usage.pod.token")
	for name, s := range map[string]string{"a reading": allowed, "a refusal": refused} {
		if err := read(s); err != nil {
			t.Errorf("%s from the reading job's pod: %v", name, err)
		}
	}
	pod("other.pod.token")
	if err := read(allowed); err == nil {
		t.Error("a reading from another agent's pod was taken")
	}
	t.Setenv("DISPATCHER_IDENTITY", filepath.Join(dir, "none"))
	if err := read(allowed); err == nil {
		t.Error("a reading by the shared agent token was taken")
	}
	rs := d.emitted
	if len(rs) != 2 {
		t.Fatalf("recorded %d readings, want 2: %+v", len(rs), rs)
	}
	for _, r := range rs {
		if r.Source != "agent/usage/usage-reading" {
			t.Errorf("a reading recorded from %q", r.Source)
		}
	}
	if !strings.Contains(string(rs[0].Data)+string(rs[1].Data), `"refused"`) {
		t.Errorf("the refusal was not recorded as a reading: %s / %s", rs[0].Data, rs[1].Data)
	}
}

// readingsLog keeps what is emitted.
type readingsLog struct {
	api.Store
	emitted []dispatch.Event
}

func (l *readingsLog) Emit(_ context.Context, e dispatch.Event) error {
	l.emitted = append(l.emitted, e)
	return nil
}
