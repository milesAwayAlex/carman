package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/dispatch/podusage"
)

type fakeUsage struct {
	since, until time.Time
	by           []string
}

func (f *fakeUsage) PodUsage(_ context.Context, since, until time.Time, by []string) (podusage.PodsReport, error) {
	f.since, f.until, f.by = since, until, by
	return podusage.PodsReport{Since: since, Until: until, Step: 60, By: by,
		Rows: []podusage.PodRow{{Group: map[string]string{"kind": "session", "agent": "lead"}, Pods: 2, Samples: 120, MemMax: 1 << 30}}}, nil
}

func (f *fakeUsage) Pressure(_ context.Context, since, until time.Time) (podusage.PressureReport, error) {
	f.since, f.until = since, until
	return podusage.PressureReport{Since: since, Until: until, Step: 60}, nil
}

func (f *fakeUsage) Waits(_ context.Context, since, until time.Time) (podusage.WaitsReport, error) {
	f.since, f.until = since, until
	return podusage.WaitsReport{Since: since, Until: until}, nil
}

// The pods' usage is read by the owner and the agents named as readers,
// over a window a day long unless asked otherwise, and pod.* events are
// the dispatcher's alone.
func TestR10_PodUsageIsReadByTheOwnerAndTheReaders(t *testing.T) {
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	f := &fakeUsage{}
	s := &Server{
		Store: &accountStore{}, Readers: []string{"director"}, PodUsage: f, Now: func() time.Time { return now },
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "director.pod.token":
				return message.Caller{Agent: "director", Pod: "lifecycle-start-x"}, nil
			case "lead.pod.token":
				return message.Caller{Agent: "lead", Pod: "lifecycle-start-y"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := call("o", "GET", "/v1/usage/pods", "")
	var rep podusage.PodsReport
	if code != 200 || json.Unmarshal([]byte(body), &rep) != nil || len(rep.Rows) != 1 || !f.since.Equal(now.Add(-24*time.Hour)) ||
		!f.until.Equal(now) || strings.Join(f.by, ",") != "kind,agent" {
		t.Fatalf("the owner's default: %d %s (%s to %s by %v)", code, body, f.since, f.until, f.by)
	}
	for _, path := range []string{"/v1/usage/pods?window=2h&by=agent,task", "/v1/usage/pressure?window=2h", "/v1/usage/waits?window=2h"} {
		if code, body := call("director.pod.token", "GET", path, ""); code != 200 || !f.since.Equal(now.Add(-2*time.Hour)) {
			t.Errorf("%s as a reader: %d %s", path, code, body)
		}
	}
	q := url.Values{"since": {"2026-12-09T00:00:00Z"}, "until": {"2026-12-09T12:00:00Z"}}
	if code, _ := call("o", "GET", "/v1/usage/waits?"+q.Encode(), ""); code != 200 || f.since.Hour() != 0 || f.until.Hour() != 12 {
		t.Errorf("since and until: %d %s %s", code, f.since, f.until)
	}
	for _, path := range []string{"/v1/usage/pods?window=often", "/v1/usage/pods?by=colour", "/v1/usage/pods?since=yesterday",
		"/v1/usage/pods?since=2026-12-10T07:00:00Z", "/v1/usage/pods?window=-1h"} {
		if code, body := call("o", "GET", path, ""); code != 400 {
			t.Errorf("%s: %d %s, want 400", path, code, body)
		}
	}
	for _, tok := range []string{"lead.pod.token", "a"} {
		if code, _ := call(tok, "GET", "/v1/usage/pods", ""); code != 403 {
			t.Errorf("an agent not named as a reader, %s: %d, want 403", tok, code)
		}
	}
	if code, body := call("lead.pod.token", "POST", "/v1/events", `{"id":"x","type":"pod.unscheduled","source":"lead","data":{}}`); code != 403 {
		t.Errorf("an agent writes pod.unscheduled: %d %s", code, body)
	}
	s.PodUsage = nil
	if code, body := call("o", "GET", "/v1/usage/pods", ""); code != 400 || !strings.Contains(body, "does not keep") {
		t.Errorf("a dispatcher that keeps none: %d %s", code, body)
	}
}
