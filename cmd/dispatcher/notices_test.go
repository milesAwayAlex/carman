package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/notice"
)

// TestR10NoticesAreListedWithWhoRaisedThem: the client records a call of
// notify-owner with the session and task of its environment, and lists the
// records of notices, the latest last, each with who raised it and why.
func TestR10NoticesAreListedWithWhoRaisedThem(t *testing.T) {
	at := time.Date(2026, 12, 5, 9, 7, 0, 0, time.UTC)
	exit := 0
	called, _ := json.Marshal(notice.Called{Title: "A pull request waits", By: "agent/builder", Session: "0123456789ab", Task: "message/m-1", Exit: &exit,
		Way: "second-bot", FirstFailed: "HTTP 503 from slack.com or the proxy:\nupstream connect error"})
	sent, _ := json.Marshal(notice.Given{Notice: notice.Notice{Title: "A message from dispatcher"}, About: message.TypeSent, RaisedBy: "dispatcher",
		Because: &message.Cause{Event: "meter/model.binding/7", Type: "model.binding", Source: "meter/agent-egress-0"}})
	byType := map[string][]api.Record{
		notice.TypeSent:   {{Seq: 4, Event: dispatch.Event{Type: notice.TypeSent, Time: at, Data: sent}}},
		notice.TypeCalled: {{Seq: 2, Event: dispatch.Event{Type: notice.TypeCalled, Time: at.Add(-time.Hour), Data: called}}},
	}
	var posted api.NoticeCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/notices" {
			json.NewDecoder(r.Body).Decode(&posted)
			json.NewEncoder(w).Encode(map[string]string{"id": "notice.called/x"})
			return
		}
		json.NewEncoder(w).Encode(byType[r.URL.Query().Get("type")])
	}))
	defer srv.Close()
	c := &api.Client{URL: srv.URL, Token: "t"}
	t.Setenv("DISPATCHER_SESSION", "s-1")
	t.Setenv("TASK_ID", "nightly-1")
	if err := noticeCmd(context.Background(), c, []string{"The nightly backup failed", "Not copied."}, map[string][]string{"urgency": {"today"}, "exit": {"1"}, "way": {"slack-app"}, "first-failed": {"no answer"}}); err != nil {
		t.Fatal(err)
	}
	if posted.Title != "The nightly backup failed" || posted.Text != "Not copied." || posted.Urgency != "today" || posted.Session != "s-1" || posted.Task != "nightly-1" ||
		posted.Exit == nil || *posted.Exit != 1 || posted.Way != "slack-app" || posted.FirstFailed != "no answer" {
		t.Errorf("posted %+v", posted)
	}
	var out bytes.Buffer
	if err := noticesCmd(context.Background(), c, map[string][]string{}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 ||
		lines[0] != "2026-12-05 08:07  called    by agent/builder, session 01234567, task message/m-1 (notify-owner, exit 0, by second-bot, the first way failed: HTTP 503 from slack.com or the proxy: upstream connect error): A pull request waits" ||
		lines[1] != "2026-12-05 09:07  sent      raised by dispatcher, on model.binding from meter/agent-egress-0 (meter/model.binding/7): A message from dispatcher" {
		t.Errorf("listed:\n%s", out.String())
	}
}

// TestR10_ANoticeThatDidNotGoOutIsListedAsFailed: `dispatcher notices`
// says of a notice handed on that did not go out that it failed, after how
// many attempts and why, and whether it may have gone; and of the notice
// that named it, that it did (ADR 0152).
func TestR10_ANoticeThatDidNotGoOutIsListedAsFailed(t *testing.T) {
	at := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
	given := notice.Given{Notice: notice.Notice{Title: "agent-warm failed"}, About: "job.ended", RaisedBy: "dispatcher",
		Because: &message.Cause{Event: "job.ended/7e529747", Type: "job.ended", Source: "job-watcher"}, Task: "notice/job.ended/7e529747"}
	failed, _ := json.Marshal(notice.Failed{Given: given, Attempts: 6, Why: "job notice-x failed: BackoffLimitExceeded, exit code 75"})
	killed, _ := json.Marshal(notice.Failed{Given: given, Attempts: 1, Why: "killed for its deadline", MayHaveGone: true})
	carrier := given
	carrier.Title, carrier.Carries = "agent-other failed", []string{"notice/job.ended/7e529747"}
	sent, _ := json.Marshal(carrier)
	byType := map[string][]api.Record{
		notice.TypeFailed: {{Seq: 1, Event: dispatch.Event{Type: notice.TypeFailed, Time: at, Data: failed}},
			{Seq: 2, Event: dispatch.Event{Type: notice.TypeFailed, Time: at, Data: killed}}},
		notice.TypeSent: {{Seq: 3, Event: dispatch.Event{Type: notice.TypeSent, Time: at, Data: sent}}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(byType[r.URL.Query().Get("type")])
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := noticesCmd(context.Background(), &api.Client{URL: srv.URL, Token: "t"}, map[string][]string{}, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"2026-12-15 08:30  failed    raised by dispatcher, on job.ended from job-watcher (job.ended/7e529747): agent-warm failed (did not go out after 6 attempts: job notice-x failed: BackoffLimitExceeded, exit code 75)",
		"2026-12-15 08:30  failed    raised by dispatcher, on job.ended from job-watcher (job.ended/7e529747): agent-warm failed (did not go out after 1 attempt: killed for its deadline; it may have gone, killed while it ran)",
		"2026-12-15 08:30  sent      raised by dispatcher, on job.ended from job-watcher (job.ended/7e529747): agent-other failed (naming 1 earlier that did not go out)",
	}
	if got := strings.Split(strings.TrimSpace(out.String()), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("listed:\n%s\nwant:\n%s", out.String(), strings.Join(want, "\n"))
	}
}

func TestR10DirectRoutineNotice(t *testing.T) {
	for _, session := range []string{"", "abc12345-0000"} {
		got := routineNotice("abc12345", session, "t1", "test-1", false)
		want := "carman go abc12345"
		if session == "" {
			want = "carman why pod/test-1"
		}
		if !strings.HasSuffix(got, want) || strings.Contains(got, "scripts/deploy.sh") || strings.Contains(got, "kubectl") {
			t.Errorf("short: %s", got)
		}
		if got := routineNotice("abc12345", session, "t1", "test-1", true); !strings.Contains(got, "scripts/deploy.sh CONTEXT") {
			t.Errorf("checkout: %s", got)
		}
	}
	if got := routineNotice("", "", "", "test-1", false); !strings.Contains(got, "carman why pod/test-1") || strings.Contains(got, "answer") || strings.Contains(got, "carman go") {
		t.Errorf("no conversation: %s", got)
	}
}
