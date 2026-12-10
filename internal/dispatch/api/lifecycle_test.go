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

type lifeStarter struct{ s *records.Service }

func (st lifeStarter) Begin(ctx context.Context, task string) (records.Session, error) {
	return st.s.StartSession(ctx, task, records.Profile{})
}

// The lifecycle's tasks through the API: the owner makes one, its session
// makes a child, finishing is refused until the child is settled, and
// nobody writes a lifecycle event by hand (ADR 0099).
func TestR2LifecycleTasksThroughTheAPI(t *testing.T) {
	l := &records.Service{Store: records.NewMemory()}
	l.Starter = lifeStarter{l}
	s := &Server{Store: &fakeStore{}, Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Messages: &message.Service{Place: "laptop"}, Lifecycle: l,
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			return message.Caller{Agent: "platform", Pod: "agent-platform-0"}, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string, out any) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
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
	var root records.Task
	if code, body := call("o", "POST", "/v1/lifecycle/tasks", `{"title":"root","done":"d","agent":"platform"}`, &root); code != 200 || len(root.Sessions) != 1 {
		t.Fatalf("the owner makes a task: %d %s", code, body)
	}
	const pod = "x.y.z"
	if code, body := call(pod, "POST", "/v1/lifecycle/tasks", `{"title":"top","done":"d","agent":"platform"}`, nil); code != 403 || !strings.Contains(body, "addsItems") {
		t.Fatalf("an agent with no grant makes a top-level task: %d %s", code, body)
	}
	var kid records.Task
	if code, body := call(pod, "POST", "/v1/lifecycle/tasks", `{"title":"kid","done":"d","session":"`+root.Sessions[0]+`"}`, &kid); code != 200 || kid.Parent != root.ID {
		t.Fatalf("its session makes a child: %d %s", code, body)
	}
	if code, body := call(pod, "POST", "/v1/lifecycle/tasks/"+root.ID, `{"action":"finish","state":"done","session":"`+root.Sessions[0]+`","result":{"first":"x"}}`, nil); code != 400 || !strings.Contains(body, kid.ID) {
		t.Fatalf("finishing with a child unsettled: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/lifecycle/tasks/"+kid.ID, `{"action":"settle","how":"cancel","words":"not now"}`, nil); code != 200 {
		t.Fatalf("the owner cancels the child: %d %s", code, body)
	}
	if code, body := call(pod, "POST", "/v1/lifecycle/tasks/"+root.ID, `{"action":"progress","session":"`+root.Sessions[0]+`","words":"half way"}`, nil); code != 200 {
		t.Fatalf("progress: %d %s", code, body)
	}
	var trees []records.Node
	if code, body := call("o", "GET", "/v1/lifecycle/tasks?since=24h", "", &trees); code != 200 || len(trees) != 1 || trees[0].ChildrenTotal != 1 || trees[0].Progress != "half way" {
		t.Fatalf("the tree: %d %s", code, body)
	}
	var shown records.Shown
	if code, body := call(pod, "GET", "/v1/lifecycle/tasks/"+root.ID, "", &shown); code != 200 || len(shown.Sessions) != 1 {
		t.Fatalf("show: %d %s", code, body)
	}
	if code, body := call("a", "GET", "/v1/lifecycle/tasks", "", nil); code != 403 {
		t.Fatalf("the shared agent token, no pod: %d %s", code, body)
	}
	if code, body := call(pod, "POST", "/v1/events", `{"id":"x","type":"lifecycle.task.finished","source":"me","subject":"`+root.ID+`"}`, nil); code != 403 {
		t.Fatalf("a lifecycle event emitted by an agent: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/events", `{"id":"y","type":"lifecycle.session.cold","source":"me","subject":"x"}`, nil); code != 403 {
		t.Fatalf("a lifecycle event emitted by the owner: %d %s", code, body)
	}
	// R6 (ADR 0101): nobody reopens a finished task, the owner
	// neither; he is told what to do instead.
	if code, body := call("o", "POST", "/v1/lifecycle/tasks/"+kid.ID, `{"action":"reopen","words":"look again","budget":5000}`, nil); code != 400 ||
		!strings.Contains(body, "follow-up") || !strings.Contains(body, "--follows "+kid.ID) {
		t.Fatalf("the owner reopens: %d %s", code, body)
	}
	s.Lifecycle = nil
	if code, _ := call("o", "GET", "/v1/lifecycle/tasks", "", nil); code != 403 {
		t.Fatalf("a dispatcher with no lifecycle: %d", code)
	}
}

// R6 (ADR 0104): only the owner, or his machine, goes into a
// session; an agent's pod may not, and a dispatcher that runs no
// lifecycle sessions says so.
func TestR6AttachIsTheOwners(t *testing.T) {
	s := &Server{Store: &fakeStore{}, Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Messages: &message.Service{Place: "laptop"},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			return message.Caller{Agent: "platform", Pod: "agent-platform-0"}, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	var callAt func(token, path, body string) (int, string)
	call := func(token string) (int, string) { return callAt(token, "/v1/lifecycle/attach", `{"session":"s1"}`) }
	callAt = func(token, path, body string) (int, string) {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := call("x.y.z"); code != 403 {
		t.Errorf("an agent's pod: %d %s", code, body)
	}
	if code, body := call("o"); code != 403 || !strings.Contains(body, "runs no lifecycle sessions") {
		t.Errorf("the owner, with no runner: %d %s", code, body)
	}
	// Only his terminal, or his machine's, says a key at a session's
	// terminal (ADR new-root-giver): never a pod.
	if code, body := callAt("x.y.z", "/v1/lifecycle/key", `{"session":"s1","pod":"p1"}`); code != 403 {
		t.Errorf("a pod says a key: %d %s", code, body)
	}
}
