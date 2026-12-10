package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
)

// windowStore is a log in memory for the maintenance windows.
type windowStore struct {
	fakeStore
	recs []dispatch.Record
}

func (l *windowStore) Emit(_ context.Context, e dispatch.Event) error {
	for _, r := range l.recs {
		if r.ID == e.ID {
			return nil
		}
	}
	l.recs = append(l.recs, dispatch.Record{Seq: int64(len(l.recs) + 1), Event: e})
	return nil
}
func (l *windowStore) Last(_ context.Context, typ string, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}
func (l *windowStore) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (l *windowStore) Mark(context.Context, string, any) (bool, error) { return false, nil }

// TestR10MaintenanceWindowsThroughTheAPI: the owner and his machine open
// and close a window; an agent in the cluster may see one and never open,
// close or forge one (its emit of maintenance.* is refused, and the
// owner's too: a window is made only by its rules). What a window held is
// shown to the owner and his machine.
func TestR10MaintenanceWindowsThroughTheAPI(t *testing.T) {
	now := time.Date(2026, 12, 10, 7, 40, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := &windowStore{}
	s := &Server{Store: store, Tokens: map[string]Role{"o": RoleOwner, "h": RoleHost, "a": RoleAgent},
		Messages: &message.Service{Place: "host"}, Now: clock,
		Maintenance: &maintenance.Service{Log: store, Now: clock}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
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
	open := `{"action":"open","reason":"the VM is given 8 CPUs","expected":"10m","session":"5c5a8c1a"}`
	if code, body := call("a", "POST", "/v1/maintenance", open); code != 403 {
		t.Errorf("an agent opens one: %d %s", code, body)
	}
	for _, typ := range []string{maintenance.TypeOpened, maintenance.TypeClosed} {
		for _, token := range []string{"a", "o"} {
			if code, body := call(token, "POST", "/v1/events", `{"id":"x","type":"`+typ+`","source":"s","subject":"1"}`); code != 403 || !strings.Contains(body, "maintenance") {
				t.Errorf("%s emitted by %s: %d %s", typ, token, code, body)
			}
		}
	}
	if code, body := call("h", "POST", "/v1/maintenance", `{"action":"open","reason":"x","expected":"45m"}`); code != 409 || !strings.Contains(body, "30 min at most") {
		t.Errorf("past the cap: %d %s", code, body)
	}
	if code, body := call("h", "POST", "/v1/maintenance", `{"action":"open","reason":"x","expected":"soon"}`); code != 400 {
		t.Errorf("an expected length that is none: %d %s", code, body)
	}
	code, body := call("h", "POST", "/v1/maintenance", open)
	var v MaintenanceView
	json.Unmarshal([]byte(body), &v)
	if code != 200 || v.Open == nil || v.Open.By != "place/host" || v.Open.Session != "5c5a8c1a" || v.Cap != "30m0s" {
		t.Fatalf("the machine opens one: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/maintenance", open); code != 409 || !strings.Contains(body, "one at a time") {
		t.Errorf("a second: %d %s", code, body)
	}
	// Everybody who may message sees it open; an agent not what it held.
	now = now.Add(3 * time.Minute)
	one := 255
	data, _ := json.Marshal(kube.JobEnded{Job: "j-1", Template: "agent-desk", Outcome: "failed", ExitCode: &one, Ended: now})
	store.Emit(context.Background(), dispatch.Event{ID: "job.ended/1", Type: kube.TypeJobEnded, Data: data})
	held, _ := json.Marshal(map[string]any{"title": "agent-desk failed", "event": "job.ended/1", "about": kube.TypeJobEnded, "window": "1", "event_seq": len(store.recs)})
	store.Emit(context.Background(), dispatch.Event{ID: "notice.withheld/job.ended/1", Type: "notice.withheld", Data: held})
	for _, token := range []string{"a", "h", "o"} {
		code, body := call(token, "GET", "/v1/maintenance?window=1", "")
		var v MaintenanceView
		json.Unmarshal([]byte(body), &v)
		if code != 200 || v.Open == nil || len(v.Windows) != 1 {
			t.Errorf("shown to %s: %d %s", token, code, body)
		}
		if mayRead := token != "a"; (len(v.Held) == 1) != mayRead || (mayRead && (v.Held[0].What != "the Job j-1" || v.Held[0].Back.Back)) {
			t.Errorf("what it held, shown to %s: %+v", token, v.Held)
		}
	}
	// Its opener or the owner closes it; the machine's word is recorded.
	if code, body := call("a", "POST", "/v1/maintenance", `{"action":"close"}`); code != 403 {
		t.Errorf("an agent closes it: %d %s", code, body)
	}
	if code, body := call("h", "POST", "/v1/maintenance", `{"action":"close","said":"all pods are back"}`); code != 200 || !strings.Contains(body, `"said":"all pods are back"`) {
		t.Fatalf("the machine closes it: %d %s", code, body)
	}
	if code, body := call("a", "GET", "/v1/maintenance?window=1", ""); code != 200 || strings.Contains(body, "all pods are back") || !strings.Contains(body, `"by":"place/host"`) {
		t.Errorf("an agent reads what the closer said: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/maintenance", `{"action":"close"}`); code != 400 || !strings.Contains(body, "no window is open") {
		t.Errorf("closed again: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/maintenance", open); code != 409 || !strings.Contains(body, "may open from") {
		t.Errorf("opened again at once: %d %s", code, body)
	}
	if code, body := call("o", "GET", "/v1/maintenance", ""); code != 200 || strings.Contains(body, `"open"`) {
		t.Errorf("shown after: %d %s", code, body)
	}
}
