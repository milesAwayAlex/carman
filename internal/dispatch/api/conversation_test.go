package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

type lifeOpener struct{ lifeStarter }

func (o lifeOpener) Open(ctx context.Context, task, _ string) (records.Session, error) {
	return o.s.StartSession(ctx, task, records.Profile{})
}

// R1 (ADR 0118): the owner opens a conversation with an attended agent
// through the API, and an agent's pod may not; the conversation's session
// is told how it lives as its harness starts, and no other session is.
func TestR1AConversationIsOpenedThroughTheAPI(t *testing.T) {
	l := &records.Service{Store: records.NewMemory(), Attended: map[string][]string{"aide": nil}}
	l.Starter = lifeOpener{lifeStarter{l}}
	s := &Server{Store: &fakeStore{}, Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Messages: &message.Service{Place: "laptop"}, Lifecycle: l,
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			return message.Caller{Agent: "aide", Pod: "agent-aide-0"}, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, body string, out any) (int, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/lifecycle/open", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if out != nil && resp.StatusCode == 200 {
			json.Unmarshal(b, out)
		}
		return resp.StatusCode, string(b)
	}
	if code, body := call("x.y.z", `{"agent":"aide","name":"plan"}`, nil); code != 403 {
		t.Errorf("an agent's pod opening one: %d %s", code, body)
	}
	if code, body := call("o", `{"agent":"aide","name":"a plan"}`, nil); code != 400 {
		t.Errorf("a name with a space: %d %s", code, body)
	}
	var opened Opened
	if code, body := call("o", `{"agent":"aide","name":"plan","dir":"app"}`, &opened); code != 200 || opened.Session == "" || opened.Task.Name != "plan" || opened.Task.Dir != "/session/work/app" {
		t.Fatalf("the owner opens one: %d %s", code, body)
	}
	ctx := context.Background()
	aide := message.Caller{Agent: "aide", Pod: "agent-aide-0"}
	words := s.conversationWords(ctx, aide, message.Presence{Session: opened.Session})
	if !strings.Contains(words, "owner's conversation plan") || !strings.Contains(words, opened.Task.ID) || !strings.Contains(words, "/session/work/app") {
		t.Errorf("its words: %q", words)
	}
	if w := s.conversationWords(ctx, message.Caller{Agent: "other", Pod: "agent-other-0"}, message.Presence{Session: opened.Session}); w != "" {
		t.Errorf("another agent's pod is told: %q", w)
	}
	plain, err := l.CreateAs(ctx, message.Owner, "", records.NewTask{Title: "x", Done: "d", Agent: "aide", Brief: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if w := s.conversationWords(ctx, aide, message.Presence{Session: plain.Sessions[0]}); w != "" {
		t.Errorf("a session of another task is told: %q", w)
	}
}
