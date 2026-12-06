package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/notice"
)

// An agent the installation names as a reader reads the log, the tasks and
// the account's standing as the owner does, by its pod's own token; it
// changes nothing by that, sees the words of a message only where it is
// the sender's agent or the addressee, and an agent not named reads none
// of it, nor does the named one with the token all agents share.
func TestNamedReadersReadTheLog(t *testing.T) {
	store := &accountStore{}
	ev := func(typ, subject string, data any) {
		b, _ := json.Marshal(data)
		_ = store.Emit(context.Background(), dispatch.Event{ID: typ + "/" + subject, Type: typ, Subject: subject, Data: b})
	}
	ev("job.ended", "dreamer-1", map[string]any{"job": "dreamer-1", "log_tail": []string{"consolidated 12 entries"}})
	ev(message.TypeSent, "m1", message.Message{ID: "m1", From: "owner", To: "agent/dreamer", Body: "a word for the dreamer alone"})
	ev(message.TypeSent, "m2", message.Message{ID: "m2", From: "session/s9", Agent: "platform", To: "owner", Body: "what platform wrote"})
	ev(message.TypeSent, "m3", message.Message{ID: "m3", From: "owner", To: "agent/platform", Body: "a word for platform"})
	// Notices: of the dreamer's message to the owner, of platform's, and the
	// dreamer's own call of notify-owner.
	ev(message.TypeSent, "m4", message.Message{ID: "m4", From: "session/d1", Agent: "dreamer", To: "owner", Body: "PRIVATE-LINE to the owner"})
	ev(notice.TypeSent, "m4", notice.Given{Notice: notice.Notice{Title: "A message from agent dreamer", Text: "PRIVATE-LINE to the owner"}, About: message.TypeSent,
		RaisedBy: "session/d1 (agent dreamer)", From: "session/d1", Agent: "dreamer"})
	ev(notice.TypeSent, "m2", notice.Given{Notice: notice.Notice{Title: "A message from agent platform", Text: "what platform wrote"}, About: message.TypeSent,
		RaisedBy: "session/s9 (agent platform)", From: "session/s9", Agent: "platform"})
	ev(notice.TypeWithheld, "m0", notice.Notice{Title: "A message from agent dreamer", Text: "OLD-LINE from before the records said who", Event: "message.sent/m0"})
	ev(notice.TypeCalled, "dreamer", notice.Called{Title: "CALLED-TITLE", Text: "CALLED-WORDS", By: "agent/dreamer", Agent: "dreamer"})
	s := &Server{
		Store: store, Readers: []string{"platform"},
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "platform.pod.token":
				return message.Caller{Agent: "platform", Pod: "agent-platform-0"}, nil
			case "surveyor.pod.token":
				return message.Caller{Agent: "surveyor", Pod: "surveyor-1"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// The named reader: a job's end with its output's last lines.
	code, body := call("platform.pod.token", "GET", "/v1/events?type=job.ended&last=5")
	if code != 200 || !strings.Contains(body, "consolidated 12 entries") {
		t.Fatalf("a job's end, as the named reader: %d %s", code, body)
	}
	// Messages: who wrote to whom, and the words of its own only.
	code, body = call("platform.pod.token", "GET", "/v1/events?type=message.sent&last=5")
	if code != 200 || strings.Contains(body, "a word for the dreamer alone") || !strings.Contains(body, "withheld") ||
		!strings.Contains(body, `"to":"agent/dreamer"`) || !strings.Contains(body, "what platform wrote") || !strings.Contains(body, "a word for platform") {
		t.Fatalf("messages, as the named reader: %d %s", code, body)
	}
	// Notices: who raised each, and the words of its own only.
	code, body = call("platform.pod.token", "GET", "/v1/events?type=notice.sent&last=5")
	if code != 200 || strings.Contains(body, "PRIVATE-LINE") || !strings.Contains(body, `"raised_by":"session/d1 (agent dreamer)"`) || !strings.Contains(body, "what platform wrote") {
		t.Fatalf("notices, as the named reader: %d %s", code, body)
	}
	if _, body = call("platform.pod.token", "GET", "/v1/events?type=notice.withheld&last=5"); strings.Contains(body, "OLD-LINE") {
		t.Fatalf("a notice recorded before records said who raised it, as the named reader: %s", body)
	}
	code, body = call("platform.pod.token", "GET", "/v1/events?type=notice.called&last=5")
	if code != 200 || strings.Contains(body, "CALLED-WORDS") || strings.Contains(body, "CALLED-TITLE") || !strings.Contains(body, `"by":"agent/dreamer"`) {
		t.Fatalf("a call of notify-owner, as the named reader: %d %s", code, body)
	}
	if _, body = call("o", "GET", "/v1/events?type=notice.called&last=5"); !strings.Contains(body, "CALLED-WORDS") {
		t.Fatalf("a call of notify-owner, as the owner: %s", body)
	}
	// The owner sees every word.
	if code, body = call("o", "GET", "/v1/events?type=message.sent&last=5"); code != 200 || !strings.Contains(body, "a word for the dreamer alone") {
		t.Fatalf("messages, as the owner: %d %s", code, body)
	}
	// Reading only.
	for _, c := range [][2]string{{"POST", "/v1/tasks"}, {"GET", "/v1/dump"}, {"POST", "/v1/senders/lift"}} {
		if code, _ := call("platform.pod.token", c[0], c[1]); code != 403 {
			t.Errorf("%s %s as the named reader: %d, want 403", c[0], c[1], code)
		}
	}
	// An agent not named, and the token all agents share, read nothing of it.
	for _, tok := range []string{"surveyor.pod.token", "a"} {
		for _, path := range []string{"/v1/events?last=5", "/v1/tasks", "/v1/tasks/x", "/v1/meter/standing"} {
			if code, body := call(tok, "GET", path); code != 403 {
				t.Errorf("GET %s with %s: %d %s, want 403", path, tok, code, body)
			}
		}
	}
	if _, body := call("surveyor.pod.token", "GET", "/v1/events?last=5"); !strings.Contains(body, "dispatcher.readers") {
		t.Errorf("the refusal does not say how a reader is named: %s", body)
	}
}
