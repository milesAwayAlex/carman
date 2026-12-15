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
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/notice"
)

// TestR10ACallOfNotifyOwnerIsRecorded: a call of the installation's
// notify-owner, reported by the image's wrapper, is recorded as
// notice.called with who called by the caller's token (an agent's pod, the
// backup job), the task and exit it said, and a session it named only as
// claimed where the dispatcher cannot say it is the caller's; no
// credential is kept. Nobody but the dispatcher writes notice.* through
// the log's door. An agent named as a reader reads the records of notices
// whole, and still not the words of a message between others.
func TestR10ACallOfNotifyOwnerIsRecorded(t *testing.T) {
	store := &accountStore{}
	s := &Server{
		Store: store, Readers: []string{"platform"},
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent, "b": RoleBackup},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "platform.pod.token":
				return message.Caller{Agent: "platform", Pod: "agent-platform-0"}, nil
			case "builder.pod.token":
				return message.Caller{Agent: "builder", Pod: "agent-builder-1"}, nil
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
	called := func() []notice.Called {
		recs, _ := store.Last(context.Background(), notice.TypeCalled, 10)
		var out []notice.Called
		for _, r := range recs {
			var c notice.Called
			json.Unmarshal(r.Data, &c)
			out = append(out, c)
		}
		return out
	}
	if code, body := call("builder.pod.token", "POST", "/v1/notices",
		`{"title":"A pull request waits","text":"It needs a review.","urgency":"today","importance":"normal","session":"s-of-somebody","task":"message/m-1","exit":0,"way":"second-bot","first_failed":"HTTP 503 from slack.com or the proxy: upstream connect error"}`); code != 200 {
		t.Fatalf("a call from an agent's pod: %d %s", code, body)
	}
	if code, body := call("b", "POST", "/v1/notices", `{"title":"The nightly backup failed","text":"key ghp_abcdefghijklmnopqrstuvwxyz0123456789 in the log","exit":1,"way":"none","first_failed":"refused ghp_abcdefghijklmnopqrstuvwxyz0123456789"}`); code != 200 {
		t.Fatalf("a call from the backup job: %d %s", code, body)
	}
	got := called()
	if len(got) != 2 {
		t.Fatalf("recorded %d calls, want 2: %+v", len(got), got)
	}
	if c := got[0]; c.By != "agent/builder" || c.Pod != "agent-builder-1" || c.Title != "A pull request waits" || c.Task != "message/m-1" ||
		c.Exit == nil || *c.Exit != 0 || c.Session != "" || c.Claimed != "s-of-somebody" ||
		c.Way != "second-bot" || c.FirstFailed != "HTTP 503 from slack.com or the proxy: upstream connect error" {
		t.Errorf("an agent's call: %+v", c)
	}
	if c := got[1]; c.By != "backup" || c.Exit == nil || *c.Exit != 1 || strings.Contains(c.Text, "ghp_") || c.Withheld == "" ||
		c.Way != "none" || strings.Contains(c.FirstFailed, "ghp_") {
		t.Errorf("the backup job's call: %+v", c)
	}
	if code, _ := call("builder.pod.token", "POST", "/v1/notices", `{}`); code != 400 {
		t.Errorf("a call with no words: %d, want 400", code)
	}
	// Records of notices are the dispatcher's to write.
	for _, typ := range []string{notice.TypeSent, notice.TypeCalled} {
		if code, _ := call("builder.pod.token", "POST", "/v1/events", `{"type":"`+typ+`","subject":"x"}`); code != 403 {
			t.Errorf("an agent emits %s: %d, want 403", typ, code)
		}
	}
	// A reader reads who raised each and why; the words only of its own,
	// and of the dispatcher's about its own log.
	if code, body := call("platform.pod.token", "POST", "/v1/notices", `{"title":"Platform's own notice","text":"its words"}`); code != 200 {
		t.Fatalf("a call from the reader's pod: %d %s", code, body)
	}
	sent, _ := json.Marshal(notice.Given{Notice: notice.Notice{Title: "A message from dispatcher", Text: "The model's account b was refused by the API."},
		About: message.TypeSent, RaisedBy: "dispatcher", From: "dispatcher", Agent: "dispatcher", Because: &message.Cause{Event: "meter/model.binding/1", Type: "model.binding", Source: "meter"}})
	_ = store.Emit(context.Background(), dispatch.Event{ID: "notice.sent/1", Type: notice.TypeSent, Subject: "m1", Data: sent})
	job, _ := json.Marshal(notice.Given{Notice: notice.Notice{Title: "agent-x failed", Text: "The Job agent-x-1 failed."}, About: "job.ended", RaisedBy: "dispatcher"})
	_ = store.Emit(context.Background(), dispatch.Event{ID: "notice.sent/2", Type: notice.TypeSent, Subject: "agent-x", Data: job})
	ev, _ := json.Marshal(message.Message{ID: "m9", From: "owner", To: "agent/builder", Body: "the owner's answer to builder"})
	_ = store.Emit(context.Background(), dispatch.Event{ID: "message.sent/m9", Type: message.TypeSent, Subject: "m9", Data: ev})
	code, body := call("platform.pod.token", "GET", "/v1/events?type=notice.called&last=5", "")
	if code != 200 || strings.Contains(body, "A pull request waits") || strings.Contains(body, "It needs a review") || !strings.Contains(body, `"by":"agent/builder"`) ||
		!strings.Contains(body, `"by":"backup"`) || !strings.Contains(body, "Platform's own notice") || !strings.Contains(body, "withheld: a notice raised by another") {
		t.Errorf("calls, as the named reader: %d %s", code, body)
	}
	code, body = call("platform.pod.token", "GET", "/v1/events?type=notice.sent&last=5", "")
	if code != 200 || strings.Contains(body, "account b was refused") || !strings.Contains(body, `"type":"model.binding"`) || !strings.Contains(body, `"raised_by":"dispatcher"`) ||
		!strings.Contains(body, "The Job agent-x-1 failed.") {
		t.Errorf("sent notices, as the named reader: %d %s", code, body)
	}
	if _, body := call("o", "GET", "/v1/events?type=notice.sent&last=5", ""); !strings.Contains(body, "account b was refused") {
		t.Errorf("sent notices, as the owner: %s", body)
	}
	if code, body := call("platform.pod.token", "GET", "/v1/events?type=message.sent&last=5", ""); code != 200 || strings.Contains(body, "the owner's answer to builder") {
		t.Errorf("the owner's answer to another, as the named reader: %d %s", code, body)
	}
	if code, _ := call("builder.pod.token", "GET", "/v1/events?type=notice.called&last=5", ""); code != 403 {
		t.Errorf("an agent not named as a reader reads notices: %d, want 403", code)
	}
}

// toldStore keeps the messages the dispatcher sends of its own.
type toldStore struct {
	message.Store
	sent []message.Message
}

func (s *toldStore) Emit(_ context.Context, e dispatch.Event) error {
	var m message.Message
	if json.Unmarshal(e.Data, &m) == nil && e.Type == message.TypeSent {
		s.sent = append(s.sent, m)
	}
	return nil
}

// TestR10ARestSaysWhatFoundIt: the owner's line of an account the API
// refused says what found it (a session's request, or the usage reading
// asking the account by name) and how many sessions were bound to it, and
// the message names the meter's event as its cause. A reading that finds
// an account resting with no session bound to it is recorded and not told.
func TestR10ARestSaysWhatFoundIt(t *testing.T) {
	store, told := &accountStore{}, &toldStore{}
	s := &Server{Store: store, Tokens: map[string]Role{"m": RoleMeter}, Messages: &message.Service{Store: told},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	rest := func(w meter.Would) {
		t.Helper()
		data, _ := json.Marshal(w)
		body, _ := json.Marshal(map[string]any{"type": meter.TypeBinding, "subject": w.From, "data": json.RawMessage(data)})
		req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer m")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("the meter's event: %d", resp.StatusCode)
		}
	}
	zero, two := 0, 2
	until := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC).Unix()
	rest(meter.Would{Kind: "rested", Live: true, From: "b", Model: "claude-strong-5", Limit: "own/claude-strong-5", Until: until, Agent: "agent-usage", Reading: true, Bound: &zero})
	if len(told.sent) != 0 {
		t.Fatalf("a reading's rest with nothing bound is told: %+v", told.sent)
	}
	if recs, _ := store.Last(context.Background(), meter.TypeBinding, 5); len(recs) != 1 {
		t.Fatalf("a reading's rest is not recorded: %d", len(recs))
	}
	rest(meter.Would{Kind: "rested", Live: true, From: "a", Model: "claude-strong-5", Limit: "five_hour", Until: until, Agent: "builder", AskedBy: "0123456789abcdef", Bound: &two})
	if len(told.sent) != 1 {
		t.Fatalf("a session's rest is not told: %+v", told.sent)
	}
	m := told.sent[0]
	for _, want := range []string{"account a was refused by the API for five_hour", "Found by a request of session 01234567 (agent builder); 2 sessions were bound to it"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("%q is not in: %s", want, m.Body)
		}
	}
	if m.Because == nil || m.Because.Type != meter.TypeBinding || !strings.HasPrefix(m.Because.Event, "meter/") {
		t.Errorf("the message's cause: %+v", m.Because)
	}
	// A reading that finds an account resting where sessions are bound is told, and says so.
	one := 1
	rest(meter.Would{Kind: "rested", Live: true, From: "c", Limit: "seven_day", Until: until, Agent: "agent-usage", Reading: true, Bound: &one})
	if len(told.sent) != 2 || !strings.Contains(told.sent[1].Body, "Found by the usage reading, which asks each account by name (agent agent-usage); 1 session was bound to it") {
		t.Errorf("a reading's rest with a session bound: %+v", told.sent)
	}
	// Nothing bound, found by a session: told, and it says none moves.
	rest(meter.Would{Kind: "rested", Live: true, From: "d", Limit: "five_hour", Until: until, Agent: "builder", AskedBy: "s1", Bound: &zero})
	if len(told.sent) != 3 || !strings.Contains(told.sent[2].Body, "no session was bound to it, so none moves") || strings.Contains(told.sent[2].Body, "the sessions bound to it move") {
		t.Errorf("a session's rest with nothing bound: %+v", told.sent)
	}
}

// TestAskTheMakerNotifyOwnerAsksFirst (ADR 0138): the
// wrapper of notify-owner asks /v1/notices/maker before the installation's
// command runs; a dispatcher with no messaging tells a pod's caller and
// the owner that the notice is the owner's, records nothing, and wants
// words. (Which session a pod is, and the maker it goes to, are
// messaging's: TestAskTheMakerTakesNotifyOwnerToo.)
func TestAskTheMakerNotifyOwnerAsksFirst(t *testing.T) {
	store := &accountStore{}
	s := &Server{
		Store:  store,
		Tokens: map[string]Role{"o": RoleOwner},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			if tok == "lead.pod.token" {
				return message.Caller{Agent: "lead", Pod: "lead-pod", Session: "sess-lead"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, body string) (int, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/notices/maker", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, tok := range []string{"lead.pod.token", "o"} {
		code, body := call(tok, `{"title":"A question","text":"Which way?"}`)
		var res message.Result
		_ = json.Unmarshal([]byte(body), &res)
		if code != 200 || res.State != message.ForOwner {
			t.Errorf("%s: %d %s", tok, code, body)
		}
	}
	if code, _ := call("lead.pod.token", `{}`); code != 400 {
		t.Errorf("a notice of no words: %d", code)
	}
	if recs, _ := store.Last(context.Background(), notice.TypeCalled, 10); len(recs) != 0 {
		t.Errorf("asking recorded a call: %d", len(recs))
	}
}

// TestR10TheOwnerIsToldOfARestOnlyWhenNoAccountHasRoom (ADR
// new-account-rest-notice): the meter's rest of an account while another
// has room sends the owner nothing; one with no account left sends the
// line, saying when the first has room again; another in that stretch
// sends nothing.
func TestR10TheOwnerIsToldOfARestOnlyWhenNoAccountHasRoom(t *testing.T) {
	store, told := &accountStore{}, &toldStore{}
	s := &Server{Store: store, Tokens: map[string]Role{"m": RoleMeter}, Messages: &message.Service{Store: told},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	rest := func(w meter.Would) {
		t.Helper()
		data, _ := json.Marshal(w)
		body, _ := json.Marshal(map[string]any{"type": meter.TypeBinding, "subject": w.From, "data": json.RawMessage(data)})
		req, _ := http.NewRequest("POST", srv.URL+"/v1/events", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer m")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("the meter's event: %d", resp.StatusCode)
		}
	}
	no, yes, two := false, true, 2
	until := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC).Unix()
	opened := time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)
	rest(meter.Would{Kind: "rested", Live: true, From: "a", Model: "m", Limit: "five_hour", Until: until, Agent: "desk", AskedBy: "s1", Bound: &two, NoRoom: &no, Room: []string{"b", "c"}})
	if len(told.sent) != 0 {
		t.Fatalf("a rest with room elsewhere is told: %+v", told.sent)
	}
	rest(meter.Would{Kind: "rested", Live: true, From: "c", Model: "m", Limit: "five_hour", Until: until, Agent: "desk", AskedBy: "s2", Bound: &two, NoRoom: &yes, RoomOn: "a", RoomAt: until})
	if len(told.sent) != 1 || !strings.Contains(told.sent[0].Body, "the first to have room again is account a, at 2026-12-15 14:00 UTC") {
		t.Fatalf("a rest with no room: %+v", told.sent)
	}
	rest(meter.Would{Kind: "rested", Live: true, From: "b", Model: "m", Limit: "own/m", Until: until, Agent: "desk", AskedBy: "s3", Bound: &two, NoRoom: &yes, NoRoomSince: &opened})
	if len(told.sent) != 1 {
		t.Errorf("a rest in a stretch already told is told again: %+v", told.sent)
	}
}
