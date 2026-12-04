package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
)

type sessionsOnly struct {
	message.Store
	of map[string]string // session: its agent
}

func (s sessionsOnly) GetSession(_ context.Context, id string) (message.Session, bool, error) {
	a, ok := s.of[id]
	return message.Session{ID: id, Agent: a}, ok, nil
}

func (s sessionsOnly) Sessions(context.Context, string, time.Time) ([]message.Session, error) {
	return nil, nil
}

// TestR10TheProofSwitchIsArmedByAWord: the proof switch (ADR 0088) is
// armed through the dispatcher, with no deploy: by the owner and by a pod
// of an agent the installation names for it, for a session that is not
// another agent's, for an hour; the meter is told at its asking; off
// undoes it at once, and it lapses by itself. With no agent named it
// cannot be armed, and the meter's own token arms nothing.
func TestR10TheProofSwitchIsArmedByAWord(t *testing.T) {
	store := &accountStore{}
	now := time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)
	s := &Server{Store: store, Tokens: map[string]Role{"o": RoleOwner, "h": RoleHost, "a": RoleAgent, "m": RoleMeter},
		Now:      func() time.Time { return now },
		Messages: &message.Service{Place: "laptop", Store: sessionsOnly{of: map[string]string{"desk-1": "desk", "platform-1": "platform"}}},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "platform.pod.token":
				return message.Caller{Agent: "platform", Pod: "agent-platform-0"}, nil
			case "desk.pod.token":
				return message.Caller{Agent: "desk", Pod: "agent-desk-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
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
	told := func() string {
		code, body := call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one", "")
		if code != 200 {
			t.Fatalf("the meter asks: %d %s", code, body)
		}
		return body
	}
	arm := `{"session":"throwaway","phase":"past"}`

	// Unset: nobody arms it, the owner neither.
	if code, body := call("o", "POST", "/v1/model/proof", arm); code != 400 || !strings.Contains(body, "proofAgents") {
		t.Fatalf("with no agent named: %d %s", code, body)
	}
	if code, body := call("platform.pod.token", "POST", "/v1/model/proof", arm); code != 403 {
		t.Fatalf("an agent, with none named: %d %s", code, body)
	}
	if len(store.recs) != 0 || strings.Contains(told(), `"proof"`) {
		t.Fatalf("nothing is armed and nothing recorded: %+v", store.recs)
	}

	s.ProofAgents = []string{"platform"}
	// Who may: not another agent, not the shared token, not the owner's
	// machine, not the meter.
	for _, tok := range []string{"desk.pod.token", "a", "h", "m"} {
		if code, body := call(tok, "POST", "/v1/model/proof", arm); code != 403 {
			t.Fatalf("%s arms it: %d %s", tok, code, body)
		}
	}
	// The meter cannot write the word itself either.
	if code, body := call("m", "POST", "/v1/events", `{"id":"model.proof/x","type":"model.proof","subject":"throwaway","data":{"session":"throwaway","phase":"past"}}`); code != 403 {
		t.Fatalf("the meter writes model.proof: %d %s", code, body)
	}
	// What for: never a session known as another agent's, a phase there is,
	// a header of the standing.
	for body, want := range map[string]string{
		`{"session":"desk-1","phase":"past"}`:                                   "a session of desk",
		`{"session":"","phase":"past"}`:                                         "by its harness's id",
		`{"session":"throwaway","phase":"sideways"}`:                            "past, other or withheld",
		`{"session":"throwaway","phase":"past","set":{"Bad Name":"x"}}`:         "no header of the standing",
		`{"session":"throwaway","phase":"past","set":{"status":"a\r\nX-Y: z"}}`: "no value",
	} {
		if code, got := call("o", "POST", "/v1/model/proof", body); code != 400 || !strings.Contains(got, want) {
			t.Fatalf("%s: %d %s", body, code, got)
		}
	}
	if len(store.recs) != 0 {
		t.Fatalf("a refusal records nothing: %+v", store.recs)
	}

	// Armed by the agent named, for an hour, and the meter is told.
	code, body := call("platform.pod.token", "POST", "/v1/model/proof", `{"session":"session/throwaway","phase":"past","set":{"7d_oi-utilization":"1.02"}}`)
	if code != 200 || !strings.Contains(body, `"session":"throwaway"`) || !strings.Contains(body, `"by":"agent/platform"`) || !strings.Contains(body, `"until":"2026-12-04T23:00:00Z"`) {
		t.Fatalf("armed: %d %s", code, body)
	}
	if r := store.recs[len(store.recs)-1]; r.Type != meter.TypeModelProof || r.Subject != "throwaway" || r.Source != "agent/platform" {
		t.Fatalf("recorded: %+v", r)
	}
	if got := told(); !strings.Contains(got, `"proof":{"session":"throwaway","phase":"past","agents":["platform"]`) || !strings.Contains(got, `"7d_oi-utilization":"1.02"`) {
		t.Fatalf("the meter is told: %s", got)
	}
	// A session of the agent's own that is known is allowed too; the next
	// word takes the place of the last: one session at a time.
	if code, body := call("o", "POST", "/v1/model/proof", `{"session":"platform-1","phase":"other"}`); code != 200 || !strings.Contains(body, `"by":"owner"`) {
		t.Fatalf("the owner, another session: %d %s", code, body)
	}
	if got := told(); !strings.Contains(got, `"session":"platform-1","phase":"other"`) || strings.Contains(got, "throwaway") {
		t.Fatalf("one at a time: %s", got)
	}
	// Shown to those who may arm it, and to nobody else.
	if code, body := call("o", "GET", "/v1/model/proof", ""); code != 200 || !strings.Contains(body, `"phase":"other"`) {
		t.Fatalf("shown: %d %s", code, body)
	}
	if code, _ := call("desk.pod.token", "GET", "/v1/model/proof", ""); code != 403 {
		t.Fatalf("shown to another agent: %d", code)
	}

	// It lapses by itself after the hour.
	now = now.Add(59 * time.Minute)
	if !strings.Contains(told(), `"proof"`) {
		t.Fatal("gone before its hour")
	}
	now = now.Add(time.Minute)
	if got := told(); strings.Contains(got, `"proof"`) {
		t.Fatalf("armed past its hour: %s", got)
	}
	if code, body := call("o", "GET", "/v1/model/proof", ""); code != 200 || strings.Contains(body, "armed") {
		t.Fatalf("shown past its hour: %d %s", code, body)
	}

	// Undone at once.
	if code, _ := call("o", "POST", "/v1/model/proof", arm); code != 200 || !strings.Contains(told(), `"proof"`) {
		t.Fatalf("armed again: %d", code)
	}
	if code, body := call("platform.pod.token", "POST", "/v1/model/proof", `{"phase":"off"}`); code != 200 || strings.Contains(body, "armed") {
		t.Fatalf("off: %d %s", code, body)
	}
	if got := told(); strings.Contains(got, `"proof"`) {
		t.Fatalf("armed after off: %s", got)
	}
	// The agents named are taken from the list at the arming: one named no
	// longer arms nothing more, and what was written with a longer life
	// than an hour is not believed.
	s.ProofAgents = nil
	if code, _ := call("o", "POST", "/v1/model/proof", arm); code != 400 {
		t.Fatalf("armed with no agent named: %d", code)
	}
}
