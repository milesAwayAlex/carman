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

// TestNoticeReadersReadWhatTheOwnerWasTold (ADR new-notice-readers): a
// reader the installation names also in dispatcher.noticeReaders reads the
// words of every notice to the owner (sent, withheld, a call of
// notify-owner by another) and of every message sent to the owner, which
// a notice of a message is of; not the words of a message between others,
// nor of one the owner sent, nor of one to the owner still timed. A reader
// not so named reads them as before, and a name in noticeReaders that is
// no reader reads nothing.
func TestNoticeReadersReadWhatTheOwnerWasTold(t *testing.T) {
	store := &accountStore{}
	ev := func(typ, subject string, data any) {
		b, _ := json.Marshal(data)
		_ = store.Emit(context.Background(), dispatch.Event{ID: typ + "/" + subject, Type: typ, Subject: subject, Data: b})
	}
	ev(message.TypeSent, "m1", message.Message{ID: "m1", From: "session/b1", Agent: "builder", To: "owner", Body: "BUILDER-TO-OWNER all of it"})
	ev(notice.TypeSent, "m1", notice.Given{Notice: notice.Notice{Title: "A message from agent builder: BUILDER-TITLE", Text: "BUILDER-FIRST-LINE"}, About: message.TypeSent,
		RaisedBy: "session/b1 (agent builder)", From: "session/b1", Agent: "builder"})
	ev(message.TypeSent, "m2", message.Message{ID: "m2", From: message.Dispatcher, To: "owner", Body: "DISPATCHER-TO-OWNER"})
	ev(notice.TypeWithheld, "m2", notice.Given{Notice: notice.Notice{Title: "A message from dispatcher", Text: "DISPATCHER-NOTICE-TEXT"}, About: message.TypeSent,
		RaisedBy: "dispatcher", From: message.Dispatcher})
	ev(notice.TypeCalled, "builder", notice.Called{Title: "CALLED-TITLE", Text: "CALLED-WORDS", Link: "https://example.invalid/pr/1", By: "agent/builder", Agent: "builder"})
	ev(message.TypeSent, "m3", message.Message{ID: "m3", From: "owner", To: "agent/builder", Body: "OWNER-TO-BUILDER"})
	ev(message.TypeSent, "m4", message.Message{ID: "m4", From: "session/b1", Agent: "builder", To: "agent/platform", Body: "BUILDER-TO-PLATFORM"})
	ev(message.TypeTimed, "m5", message.Timed{ID: "m5", From: "session/b1", Agent: "builder", To: "owner", Body: "TIMED-TO-OWNER"})
	// The notice's task carries its words too (ADR 0096).
	payload, _ := json.Marshal(map[string]any{"env": map[string]string{"TASK_TITLE": "TASK-TITLE-WORDS", "TASK_TEXT": "TASK-TEXT-WORDS", "TASK_URGENCY": "today"}})
	tasks := &noticeTasks{accountStore: store, tasks: []dispatch.TaskStatus{{Spec: dispatch.TaskSpec{ID: notice.TaskID("message.sent/m1"), Class: "notice", Payload: payload}}}}
	s := &Server{
		Store: tasks, Readers: []string{"director", "platform"}, NoticeReaders: []string{"director", "surveyor"},
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "director.pod.token":
				return message.Caller{Agent: "director", Pod: "lifecycle-attach-4b0b94b9-k2l9q"}, nil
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
	get := func(token, typ string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+"/v1/events?last=20&type="+typ, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	all := func(token string) string {
		var b strings.Builder
		for _, typ := range []string{notice.TypeSent, notice.TypeWithheld, notice.TypeCalled, message.TypeSent, message.TypeTimed} {
			code, body := get(token, typ)
			if code != 200 && token != "surveyor.pod.token" {
				t.Fatalf("%s as %s: %d %s", typ, token, code, body)
			}
			b.WriteString(body)
		}
		return b.String()
	}
	body := all("director.pod.token")
	for _, want := range []string{"BUILDER-TITLE", "BUILDER-FIRST-LINE", "DISPATCHER-NOTICE-TEXT", "CALLED-TITLE", "CALLED-WORDS", "https://example.invalid/pr/1",
		"BUILDER-TO-OWNER all of it", "DISPATCHER-TO-OWNER", `"raised_by":"session/b1 (agent builder)"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the reader of the notices' words does not read %q: %s", want, body)
		}
	}
	for _, not := range []string{"OWNER-TO-BUILDER", "BUILDER-TO-PLATFORM", "TIMED-TO-OWNER"} {
		if strings.Contains(body, not) {
			t.Errorf("the reader of the notices' words reads %q, which is no notice's: %s", not, body)
		}
	}
	// A reader not named for the notices reads them as before.
	body = all("platform.pod.token")
	for _, not := range []string{"BUILDER-TITLE", "BUILDER-FIRST-LINE", "DISPATCHER-NOTICE-TEXT", "CALLED-WORDS", "BUILDER-TO-OWNER", "DISPATCHER-TO-OWNER"} {
		if strings.Contains(body, not) {
			t.Errorf("a reader not named for the notices reads %q: %s", not, body)
		}
	}
	// Named for the notices and not as a reader: nothing.
	if code, body := get("surveyor.pod.token", notice.TypeSent); code != 403 {
		t.Errorf("a reader of the notices' words that is no reader: %d %s, want 403", code, body)
	}
	// A notice's task: its words for the owner and the reader of the
	// notices' words, withheld from another reader (in the list and alone).
	for _, path := range []string{"/v1/tasks", "/v1/tasks/" + url.PathEscape(notice.TaskID("message.sent/m1"))} {
		for tok, words := range map[string]bool{"o": true, "director.pod.token": true, "platform.pod.token": false} {
			req, _ := http.NewRequest("GET", srv.URL+path, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body := string(b)
			if resp.StatusCode != 200 || strings.Contains(body, "TASK-TITLE-WORDS") != words || strings.Contains(body, "TASK-TEXT-WORDS") != words ||
				!strings.Contains(body, "TASK_URGENCY") {
				t.Errorf("GET %s as %s: %d %s; the words shown: want %v", path, tok, resp.StatusCode, body, words)
			}
		}
	}
}

// noticeTasks is the log with a task list.
type noticeTasks struct {
	*accountStore
	tasks []dispatch.TaskStatus
}

func (n *noticeTasks) Tasks(context.Context, dispatch.State, int) ([]dispatch.TaskStatus, error) {
	return n.tasks, nil
}

func (n *noticeTasks) Explain(_ context.Context, id string) (dispatch.TaskStatus, error) {
	for _, t := range n.tasks {
		if t.Spec.ID == id {
			return t, nil
		}
	}
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}
