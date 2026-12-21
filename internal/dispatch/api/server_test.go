package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

type fakeStore struct {
	dispatch.Dispatcher // calls not overridden panic
	emitted             []dispatch.Event
	submitted           []dispatch.TaskSpec
}

func (f *fakeStore) Emit(_ context.Context, e dispatch.Event) error {
	f.emitted = append(f.emitted, e)
	return nil
}
func (f *fakeStore) Submit(_ context.Context, t dispatch.TaskSpec) error {
	f.submitted = append(f.submitted, t)
	return nil
}
func (f *fakeStore) Explain(_ context.Context, id string) (dispatch.TaskStatus, error) {
	for _, t := range f.submitted {
		if t.ID == id {
			return dispatch.TaskStatus{Spec: t, State: dispatch.Pending}, nil
		}
	}
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}
func (f *fakeStore) Tasks(context.Context, dispatch.State, int) ([]dispatch.TaskStatus, error) {
	return nil, nil
}
func (f *fakeStore) EventsOf(context.Context, int64, string, int) ([]dispatch.Record, error) {
	return nil, nil
}
func (f *fakeStore) Last(context.Context, string, int) ([]dispatch.Record, error) { return nil, nil }
func (f *fakeStore) Events(context.Context, int64, int) ([]dispatch.Record, error) {
	return nil, nil
}

// TestR7Roles: an agent may only emit, not as the dispatcher or its
// watcher, and under an ID marked as its own; the backup may only read a
// dump; the owner submits, and a task whose class names no template is
// refused at once.
func TestR7Roles(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:  store,
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent, "b": RoleBackup},
		Check: func(_ context.Context, spec dispatch.TaskSpec) error {
			if spec.Class != "sleeper" {
				return dispatch.ErrInvalid
			}
			return nil
		},
		Dump: func(_ context.Context, f *os.File) error { _, err := f.WriteString("-- dump\n"); return err },
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	task := `{"id":"t1","class":"sleeper","attempt_timeout":"1m"}`
	for _, c := range []struct {
		token, method, path, body string
		want                      int
	}{
		{"nobody", "GET", "/v1/tasks?state=pending", "", 401},
		{"a", "POST", "/v1/events", `{"id":"e1","type":"ticket.opened","subject":"T-1","source":"desk"}`, 200},
		{"a", "POST", "/v1/events", `{"type":"task.finished","subject":"t1"}`, 403},
		{"a", "POST", "/v1/events", `{"type":"job.ended"}`, 403},
		// Only the dispatcher says it ended a Job on purpose: a caller that could
		// would keep a failure from the owner.
		{"a", "POST", "/v1/events", `{"type":"job.ending","subject":"agent-x-1"}`, 403},
		{"a", "POST", "/v1/tasks", task, 403},
		{"a", "GET", "/v1/events", "", 403},
		{"a", "GET", "/v1/dump", "", 403},
		{"b", "POST", "/v1/events", `{"type":"x"}`, 403},
		{"b", "GET", "/v1/tasks/t1", "", 403},
		{"b", "GET", "/v1/dump", "", 200},
		{"o", "POST", "/v1/tasks", `{"id":"t2","class":"nothing","attempt_timeout":"1m"}`, 400},
		{"o", "POST", "/v1/tasks", `{"id":"t3","class":"sleeper"}`, 400},
		{"o", "POST", "/v1/tasks", task, 200},
		{"o", "GET", "/v1/tasks/t1", "", 200},
		{"o", "GET", "/v1/tasks/none", "", 404},
		{"o", "POST", "/v1/events", `{"id":"f","type":"task.finished","subject":"t1"}`, 200},
		{"o", "GET", "/v1/events?type=job.ended&last=5", "", 200},
	} {
		if got := call(c.token, c.method, c.path, c.body); got != c.want {
			t.Errorf("%s %s %s as %s: %d, want %d", c.method, c.path, c.body, c.token, got, c.want)
		}
	}
	if len(store.submitted) != 1 || store.submitted[0].ID != "t1" {
		t.Errorf("submitted %+v", store.submitted)
	}
	if len(store.emitted) != 2 || store.emitted[0].ID != "agent/e1" || store.emitted[0].Source != "agent/desk" ||
		store.emitted[1].ID != "f" || store.emitted[1].Source != "owner" {
		t.Errorf("emitted %+v", store.emitted)
	}
}

// TestR2HostRole: the host role's token is a session on the owner's machine
// (ADR 0049): it may message, as the place the dispatcher names, and do
// nothing else; with no place named, it is refused.
func TestR2HostRole(t *testing.T) {
	s := &Server{Store: &fakeStore{}, Tokens: map[string]Role{"h": RoleHost},
		Messages: &message.Service{Place: "host"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer h")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := call("GET", "/v1/whoami", ""); code != 200 || !strings.Contains(body, `"host":true`) || !strings.Contains(body, `"agent":"host"`) {
		t.Errorf("whoami as the host: %d %s", code, body)
	}
	for _, c := range [][2]string{{"POST", "/v1/events"}, {"POST", "/v1/tasks"}, {"GET", "/v1/events"}, {"GET", "/v1/dump"}} {
		if code, _ := call(c[0], c[1], `{"type":"x"}`); code != 403 {
			t.Errorf("%s %s as the host: %d, want 403", c[0], c[1], code)
		}
	}
	s.Messages.Place = ""
	if code, _ := call("GET", "/v1/whoami", ""); code != 401 {
		t.Errorf("the host's token where no place is named: %d, want 401", code)
	}
	if _, err := ParseTokens("owner=o,host=h"); err != nil {
		t.Errorf("a host token: %v", err)
	}
}

// TestR2OwnerTokenHash: the service knows the owner's token only by its
// SHA-256 (ADR 0051). The token is the owner; a wrong one, and the hash
// presented as a token, are refused.
func TestR2OwnerTokenHash(t *testing.T) {
	const token = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a6978"
	sum := sha256.Sum256([]byte(token))
	s := &Server{Store: &fakeStore{}, Tokens: map[string]Role{"a": RoleAgent}, OwnerSHA256: sum[:],
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(tok string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/v1/tasks", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := call(token); code != 200 {
		t.Errorf("the owner's token: %d, want 200", code)
	}
	for name, tok := range map[string]string{
		"a wrong token":    token[:len(token)-1] + "0",
		"the hash, in hex": hex.EncodeToString(sum[:]),
	} {
		if code := call(tok); code != 401 {
			t.Errorf("%s: %d, want 401", name, code)
		}
	}
	if code := call("a"); code != 403 {
		t.Errorf("an agent's token on an owner's route: %d, want 403", code)
	}
	s.OwnerSHA256 = nil
	if code := call(token); code != 401 {
		t.Errorf("the owner's token where no hash is set: %d, want 401", code)
	}
}

// TestR10MeterRole: the egress proxy's pod (ADR 0050) may emit what agents
// used of the model and nothing else; nobody else but the owner may emit
// model.*, so an agent cannot add to or answer for the proxy's record.
func TestR10MeterRole(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:  store,
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "meter.pod.token":
				return message.Caller{Meter: true, Pod: "egress-1"}, nil
			case "agent.pod.token":
				return message.Caller{Agent: "dreamer", Pod: "dreamer-1"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct {
		token, method, path, body string
		want                      int
	}{
		{"meter.pod.token", "POST", "/v1/events", `{"id":"u1","type":"model.usage","subject":"dreamer","source":"proxy"}`, 200},
		{"meter.pod.token", "POST", "/v1/events", `{"type":"run.usage","subject":"dreamer"}`, 403},
		{"meter.pod.token", "POST", "/v1/events", `{"id":"r1","type":"usage.observed","subject":"claude-haiku-5-5","source":"proxy"}`, 200},
		{"meter.pod.token", "POST", "/v1/events", `{"type":"model.limit","subject":"dreamer","data":{}}`, 403},
		{"meter.pod.token", "GET", "/v1/meter/standing", "", 200},
		{"agent.pod.token", "GET", "/v1/meter/standing", "", 403},
		{"meter.pod.token", "GET", "/v1/meter/trials", "", 200},
		{"agent.pod.token", "GET", "/v1/meter/trials", "", 403},
		{"agent.pod.token", "GET", "/v1/usage/latest", "", 200},
		{"agent.pod.token", "POST", "/v1/events", `{"type":"model.limit","subject":"dreamer","data":{}}`, 403},
		{"meter.pod.token", "GET", "/v1/events", "", 403},
		{"meter.pod.token", "GET", "/v1/inbox", "", 403},
		{"agent.pod.token", "POST", "/v1/events", `{"type":"model.usage","subject":"dreamer"}`, 403},
		// R7: the prices of a point and the pace are the dispatcher's own.
		{"agent.pod.token", "POST", "/v1/events", `{"type":"limits.rate","subject":"a"}`, 403},
		{"meter.pod.token", "POST", "/v1/events", `{"type":"limits.pace","subject":"fable"}`, 403},
		{"a", "POST", "/v1/events", `{"type":"model.usage","subject":"dreamer"}`, 403},
		{"o", "POST", "/v1/events", `{"type":"model.usage","subject":"dreamer"}`, 200},
	} {
		if got := call(c.token, c.method, c.path, c.body); got != c.want {
			t.Errorf("%s %s %s as %s: %d, want %d", c.method, c.path, c.body, c.token, got, c.want)
		}
	}
	if len(store.emitted) != 3 || store.emitted[0].ID != "meter/u1" || store.emitted[0].Source != "meter/proxy" || store.emitted[1].Type != "usage.observed" {
		t.Errorf("emitted %+v", store.emitted)
	}
}

// TestR7OnlyTheMeterAndTheReadingJobWriteReadings: admission, the queue,
// the plan and limits act on usage.observed, so it is taken from the meter
// and from a pod of the usage reading's job, by its own token (ADR
// 0116), and from the owner; not from the shared agent token,
// another agent's pod, the owner's machine, or a pod claiming the name
// where the dispatcher names no reading agent.
func TestR7OnlyTheMeterAndTheReadingJobWriteReadings(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:        store,
		Tokens:       map[string]Role{"o": RoleOwner, "a": RoleAgent, "h": RoleHost},
		Messages:     &message.Service{Place: "laptop"},
		ReadingAgent: "usage",
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "meter.pod.token":
				return message.Caller{Meter: true, Pod: "egress-1"}, nil
			case "usage.pod.token":
				return message.Caller{Agent: "usage", Pod: "agent-usage-1-x"}, nil
			case "agent.pod.token":
				return message.Caller{Agent: "platform", Pod: "platform-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token string) int {
		body := `{"type":"usage.observed","subject":"claude-haiku-5-5","source":"usage-reading","data":{"model":"claude-haiku-5-5","rate_limit_info":{"status":"allowed"}}}`
		req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for tok, want := range map[string]int{
		"a": http.StatusForbidden, "agent.pod.token": http.StatusForbidden, "h": http.StatusForbidden,
		"usage.pod.token": http.StatusOK, "meter.pod.token": http.StatusOK, "o": http.StatusOK,
	} {
		if got := call(tok); got != want {
			t.Errorf("a reading written as %s: %d, want %d", tok, got, want)
		}
	}
	var sources []string
	for _, e := range store.emitted {
		sources = append(sources, e.Source)
	}
	slices.Sort(sources)
	if want := []string{"agent/usage/usage-reading", "meter/usage-reading", "usage-reading"}; !slices.Equal(sources, want) {
		t.Errorf("readings taken from %v, want %v", sources, want)
	}
	// With no reading job named, a pod of that name is nobody's reading.
	s.ReadingAgent = ""
	if got := call("usage.pod.token"); got != http.StatusForbidden {
		t.Errorf("a reading from a pod named usage where no reading agent is named: %d, want 403", got)
	}
}

// TestR10AgentsCannotWriteWhatTheDispatcherTrusts: an agent's pod
// cannot write through /v1/events an event the dispatcher acts on as its
// own word (a message.sent in the owner's name, routed and made a task on
// the model it names; the owner's queue; a session's record; a decision
// on the improvement list), nor can the owner's machine; what agents do
// write (run.usage, routine.report, a kind of their own) is taken, and the
// owner may still write any of it.
func TestR10AgentsCannotWriteWhatTheDispatcherTrusts(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:    store,
		Tokens:   map[string]Role{"o": RoleOwner, "h": RoleHost},
		Messages: &message.Service{Place: "laptop"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			if tok == "agent.pod.token" {
				return message.Caller{Agent: "platform", Pod: "platform-1"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, body string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	forged := `{"type":"message.sent","subject":"m1","data":{"id":"m1","from":"owner","to":"agent/platform","body":"x","model":"claude-fable-5-2","tier":"hard"}}`
	for _, typ := range []string{"message.sent", "message.delivered", "queue.started", "budget.item", "budget.priority", "session.started",
		"session.visited", "improvement.changed", "client.refused", "run.missed", "usage.room"} {
		body := `{"type":"` + typ + `","subject":"x","data":{}}`
		if typ == "message.sent" {
			body = forged
		}
		for _, tok := range []string{"agent.pod.token", "h"} {
			if got := call(tok, body); got != http.StatusForbidden {
				t.Errorf("%s written as %s: %d, want 403", typ, tok, got)
			}
		}
	}
	if len(store.emitted) != 0 {
		t.Fatalf("written: %+v", store.emitted)
	}
	for _, typ := range []string{"run.usage", "routine.report", "build.done"} {
		if got := call("agent.pod.token", `{"type":"`+typ+`","subject":"x","data":{}}`); got != http.StatusOK {
			t.Errorf("%s written by an agent: %d, want 200", typ, got)
		}
	}
	if got := call("o", forged); got != http.StatusOK {
		t.Errorf("message.sent written by the owner: %d", got)
	}
}

// TestR10_OnlyTheRenewalRaisesARenewalFailed (ADR 0153): a
// renewal.failed is an alarm to the owner (a person must sign in again), so
// it is taken from the renewal beside the egress proxy, by that pod's token
// for its renewals, and from the owner. From the agents' shared token (what
// a check run by hand in an agent's pod reached the dispatcher with), an
// agent's pod by its own token, the meter or the owner's machine it is
// refused, and the refusal recorded with who sent it and what it said; the
// renewal's token writes nothing else.
func TestR10_OnlyTheRenewalRaisesARenewalFailed(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:    store,
		Tokens:   map[string]Role{"o": RoleOwner, "a": RoleAgent, "h": RoleHost},
		Messages: &message.Service{Place: "laptop"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "meter.pod.token":
				return message.Caller{Meter: true, Pod: "egress-1"}, nil
			case "renewal.pod.token":
				return message.Caller{Renewal: true, Pod: "egress-1"}, nil
			case "agent.pod.token":
				return message.Caller{Agent: "director", Pod: "director-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	failed := `{"id":"codex/2026-12-15T10:52:00Z/ended","type":"renewal.failed","subject":"codex","source":"codex-credential","data":{"key":"codex","kind":"ended","said":"status 401 refresh_token_reused"}}`
	for _, c := range []struct {
		token, method, path, body string
		want                      int
	}{
		{"a", "POST", "/v1/events", failed, 403},
		{"agent.pod.token", "POST", "/v1/events", failed, 403},
		{"meter.pod.token", "POST", "/v1/events", failed, 403},
		{"h", "POST", "/v1/events", failed, 403},
		// Nor another type of the renewals', such as the dispatcher's record.
		{"a", "POST", "/v1/events", `{"type":"renewal.refused","subject":"codex"}`, 403},
		{"renewal.pod.token", "POST", "/v1/events", failed, 200},
		{"o", "POST", "/v1/events", `{"type":"renewal.failed","subject":"codex"}`, 200},
		// The renewal's token says that a renewal failed, and nothing else.
		{"renewal.pod.token", "POST", "/v1/events", `{"type":"run.usage","subject":"dreamer"}`, 403},
		{"renewal.pod.token", "POST", "/v1/events", `{"type":"model.usage","subject":"dreamer"}`, 403},
		{"renewal.pod.token", "POST", "/v1/events", `{"type":"usage.observed","subject":"gpt"}`, 403},
		{"renewal.pod.token", "POST", "/v1/events", `{"type":"renewal.refused","subject":"codex"}`, 403},
		{"renewal.pod.token", "GET", "/v1/meter/standing", "", 403},
		{"renewal.pod.token", "GET", "/v1/inbox", "", 403},
		{"renewal.pod.token", "GET", "/v1/events", "", 403},
	} {
		if got := call(c.token, c.method, c.path, c.body); got != c.want {
			t.Errorf("%s %s %s as %s: %d, want %d", c.method, c.path, c.body, c.token, got, c.want)
		}
	}
	var taken, refused []dispatch.Event
	for _, e := range store.emitted {
		switch e.Type {
		case "renewal.failed":
			taken = append(taken, e)
		case TypeRenewalRefused:
			refused = append(refused, e)
		default:
			t.Errorf("emitted %+v", e)
		}
	}
	if len(taken) != 2 || taken[0].ID != "renewal/codex/2026-12-15T10:52:00Z/ended" || taken[0].Source != "renewal/codex-credential" || taken[1].Source != "owner" {
		t.Errorf("renewal.failed taken: %+v", taken)
	}
	// The owner's machine is refused by the route, before any of this.
	if len(refused) != 4 {
		t.Fatalf("%d refusals recorded, want 4: %+v", len(refused), refused)
	}
	var first, second struct {
		Type, By, Pod, Agent, ID string
		Data                     json.RawMessage
	}
	if json.Unmarshal(refused[0].Data, &first) != nil || first.Type != "renewal.failed" || first.By != "the agents' shared token" ||
		first.ID != "codex/2026-12-15T10:52:00Z/ended" || !strings.Contains(string(first.Data), "refresh_token_reused") || refused[0].Source != "dispatcher" {
		t.Errorf("the shared token's refusal was recorded as %s (%s)", refused[0].Data, refused[0].Source)
	}
	if json.Unmarshal(refused[1].Data, &second) != nil || second.Pod != "director-0" || second.Agent != "director" || !strings.Contains(second.By, "director-0") {
		t.Errorf("an agent pod's refusal was recorded as %s", refused[1].Data)
	}
	if !strings.Contains(string(refused[2].Data), `"role":"meter"`) {
		t.Errorf("the meter's refusal was recorded as %s", refused[2].Data)
	}
	// Sent again and again, it is recorded once a minute, with how many
	// more came, and what the caller says is cut short.
	at := time.Now()
	s.Now = func() time.Time { return at }
	long := `{"id":"` + strings.Repeat("x", 5000) + `","type":"renewal.failed","subject":"codex"}`
	before := len(store.emitted)
	for range 5 {
		call("agent.pod.token", "POST", "/v1/events", long)
	}
	if got := len(store.emitted) - before; got != 0 {
		t.Errorf("refused again within the minute: %d records more, want none", got)
	}
	at = at.Add(61 * time.Second)
	call("agent.pod.token", "POST", "/v1/events", long)
	last := store.emitted[len(store.emitted)-1]
	if len(store.emitted)-before != 1 || !strings.Contains(string(last.Data), `"more_refused":5`) || len(last.Data) > 1000 {
		t.Errorf("after the minute: %d records, the last %d bytes: %.300s", len(store.emitted)-before, len(last.Data), last.Data)
	}
}

// TestR10_OnlyTheMeterRaisesACodexRefused (ADR 0155):
// the plan's host refusing a renewed Codex sign-in is a notice
// to the owner, raised by the meter (model.codex.refused, of the meter's
// own types) and taken from it and the owner alone: an agent's pod, by the
// shared token or its own, and the renewal's token are refused.
func TestR10_OnlyTheMeterRaisesACodexRefused(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:    store,
		Tokens:   map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Messages: &message.Service{Place: "laptop"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "meter.pod.token":
				return message.Caller{Meter: true, Pod: "egress-1"}, nil
			case "renewal.pod.token":
				return message.Caller{Renewal: true, Pod: "egress-1"}, nil
			case "agent.pod.token":
				return message.Caller{Agent: "director", Pod: "director-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	refused := `{"id":"codex/refused/2026-12-15T15:20:00Z","type":"model.codex.refused","subject":"codex","data":{"step":"refused","status":401,"since":"2026-12-15T15:20:00Z","asked":"2026-12-15T15:20:00Z"}}`
	for token, want := range map[string]int{"a": 403, "agent.pod.token": 403, "renewal.pod.token": 403, "meter.pod.token": 200, "o": 200} {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(refused))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("model.codex.refused as %s: %d, want %d", token, resp.StatusCode, want)
		}
	}
	if len(store.emitted) != 2 {
		t.Errorf("taken: %+v", store.emitted)
	}
}

// TestR10_OnlyTheMeterRecordsAKeptCredentialsUse (ADR 0168):
// the use of a credential kept for named agents, its refusals and its end
// (kept.*) are the meter's word and the owner's, never an agent's: an
// agent's pod, by the shared token or its own, and the renewal are
// refused; and the meter may write them beside its model.* types.
func TestR10_OnlyTheMeterRecordsAKeptCredentialsUse(t *testing.T) {
	store := &fakeStore{}
	s := &Server{
		Store:    store,
		Tokens:   map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Messages: &message.Service{Place: "laptop"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "meter.pod.token":
				return message.Caller{Meter: true, Pod: "egress-1"}, nil
			case "renewal.pod.token":
				return message.Caller{Renewal: true, Pod: "egress-1"}, nil
			case "agent.pod.token":
				return message.Caller{Agent: "desk", Pod: "desk-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	for _, ev := range []string{
		`{"id":"kept/put/g1","type":"kept.used","subject":"admin","data":{"step":"put","grant":"g1","key":"admin","agent":"desk","method":"PUT","path":"/v1/x"}}`,
		`{"id":"kept/refused/g2","type":"kept.refused","subject":"admin","data":{"key":"admin","why":"not among its routes"}}`,
		`{"id":"kept/ended/admin/2026-12-31T00:00:00Z","type":"kept.ended","subject":"admin","data":{"key":"admin","until":"2026-12-31T00:00:00Z"}}`,
	} {
		before := len(store.emitted)
		for token, want := range map[string]int{"a": 403, "agent.pod.token": 403, "renewal.pod.token": 403, "meter.pod.token": 200, "o": 200} {
			req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(ev))
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%.40s as %s: %d, want %d", ev, token, resp.StatusCode, want)
			}
		}
		if len(store.emitted)-before != 2 {
			t.Errorf("%.40s taken %d times", ev, len(store.emitted)-before)
		}
	}
	// The meter writes nothing else new.
	req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(`{"id":"x","type":"keptx.used"}`))
	req.Header.Set("Authorization", "Bearer meter.pod.token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("another type from the meter: %d", resp.StatusCode)
	}
}

func TestR7TaskViewNeedsNoSessionRead(t *testing.T) {
	// A lifecycle service with no store will panic on any session read.
	s := Server{Lifecycle: &records.Service{}}
	for _, split := range []string{"", "split work -> other"} {
		payload, _ := json.Marshal(map[string]any{"env": map[string]string{"TASK_SESSION": "s1", "TASK_SPLIT": split}})
		st := dispatch.TaskStatus{Spec: dispatch.TaskSpec{ID: "task", Payload: payload}}
		if got := s.taskView(httptest.NewRequest("GET", "/", nil), RoleOwner, st); got.Split != split {
			t.Fatal(got)
		}
	}
}
