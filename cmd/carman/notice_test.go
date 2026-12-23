package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"carman/internal/dispatch/api"
)

func TestR10ShowAsOwner(t *testing.T) {
	c := config{URL: "http://test", Dispatcher: "client", Token: "machine", OwnerTokenFile: filepath.Join(t.TempDir(), "token")}
	if _, _, err := viewCommand(c, "show", []string{"m1"}, nil); err == nil {
		t.Fatal("show used the machine's token")
	}
	if err := os.WriteFile(c.OwnerTokenFile, []byte("owner\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"m1": "message m1", "task t1": "task show t1", "maintenance 1": "maintenance show 1", "notices": "notices", "improvements": "improve list"} {
		argv, env, err := viewCommand(c, "show", strings.Fields(args), []string{"CODEX_THREAD_ID=stale", "DISPATCHER_SESSION=old"})
		if err != nil || strings.Join(argv, " ") != "client "+want || !slices.Contains(env, "DISPATCHER_TOKEN=owner") || strings.Contains(strings.Join(env, " "), "stale") {
			t.Errorf("show %s: %q %q %v", args, argv, env, err)
		}
	}
	for _, args := range []string{"", "--read", "task --json", "maintenance close now", "send owner"} {
		if _, err := showAsk(strings.Fields(args)); err == nil {
			t.Errorf("accepted show %s", args)
		}
	}
}

func TestR10WhyAndReply(t *testing.T) {
	const body = "--at 2h\nDon't start another."
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer owner" {
			t.Error("wrong identity")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /v1/events?last=10&type=job.ended":
			fmt.Fprint(w, `[{"seq":40,"type":"job.ended"},{"seq":42,"type":"job.ended","data":{"job":"test-1","why":{"log_tail":["first line"]}}}]`)
		case "GET /v1/events?after=41&limit=1":
			fmt.Fprint(w, `[{"seq":42,"type":"job.ended","data":{"job":"test-1","why":{"log_tail":["first line","last line"]}}}]`)
		case "GET /v1/events?after=40&limit=1":
			fmt.Fprint(w, `[{"seq":42,"type":"job.ended","data":{"job":"wrong job"}}]`)
		case "POST /v1/messages":
			var req api.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Session != "" || req.To != "" || req.Body != body || req.At != "" {
				t.Errorf("reply: %+v %v", req, err)
			}
			switch req.Answers {
			case "m1":
				fmt.Fprint(w, `{"id":"a1","state":"delivered"}`)
			case "m2":
				fmt.Fprint(w, `{"id":"a2","state":"refused","detail":"no answer"}`)
			default:
				t.Errorf("answers %q", req.Answers)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	t.Setenv("CARMAN_DISPATCHER_URL", srv.URL)
	t.Setenv("CARMAN_DISPATCHER_TOKEN", "machine")
	t.Setenv("CARMAN_OWNER_TOKEN_FILE", file)
	t.Setenv("DISPATCHER_SESSION", "stale")
	var out bytes.Buffer
	check := func(code int, want, word string, args ...string) {
		t.Helper()
		out.Reset()
		if got := noticeCmd(word, args, &out, &out); got != code || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "wrong job") {
			t.Errorf("%s %q: exit %d: %s", word, args, got, &out)
		}
	}
	check(exitError, "token", "reply", "m1", body)
	check(exitError, "token", "why", "42")
	if err := os.WriteFile(file, []byte("owner\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check(exitLeft, "last line", "why", "42")
	check(exitLeft, "first line", "why", "job.ended")
	check(exitError, "no record", "why", "41")
	check(exitLeft, "a1 delivered", "reply", "m1", body)
	check(4, "refused: no answer", "reply", "m2", body)
	check(exitNoMatch, "say:", "reply", "m2", " ")
	check(exitNoMatch, "say:", "why")
}

func TestR10WhyDirectRoutine(t *testing.T) {
	program := filepath.Join(t.TempDir(), "cluster")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARMAN_KUBECTL", program)
	t.Setenv("CARMAN_CONTEXT", "test")
	t.Setenv("CARMAN_NAMESPACE", "ns")
	t.Setenv("CARMAN_OWNER_TOKEN_FILE", "")
	var out bytes.Buffer
	if code := noticeCmd("why", []string{"pod/test-1"}, &out, &out); code != exitLeft || out.String() != "--context test --namespace ns logs pod/test-1\n" {
		t.Fatalf("exit %d: %s", code, &out)
	}
	if code := noticeCmd("why", []string{"pod/one/two"}, &out, &out); code != exitNoMatch {
		t.Fatal(code)
	}
}
