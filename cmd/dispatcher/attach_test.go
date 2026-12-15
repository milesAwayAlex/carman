package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/supervisor"
)

// answering is a supervisor's socket that gives the answers in turn, the
// last for ever.
func answering(t *testing.T, answers ...supervisor.Response) string {
	dir, err := os.MkdirTemp("", "att")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for i := 0; ; i++ {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			var req supervisor.Request
			json.NewDecoder(bufio.NewReader(conn)).Decode(&req)
			a := answers[min(i, len(answers)-1)]
			if req.Op != "attach" || req.Session != "s1" {
				a = supervisor.Response{Error: "asked " + req.Op + " " + req.Session}
			}
			json.NewEncoder(conn).Encode(a)
			conn.Close()
		}
	}()
	return sock
}

// R6 (ADR 0104): dispatcher attach, in a session's
// pod, waits until the supervisor has opened the session at the terminal,
// saying what it waits for once each time that changes, what a
// follow-up's first turn would be told, and what the pod's set-up could not
// install (ADR 0118); a refusal ends it with the status
// agent-view gives when there is nothing to show.
func TestR6AttachWaitsForTheSupervisor(t *testing.T) {
	turn := supervisor.Response{Attach: &supervisor.AttachInfo{Waiting: "a turn of the session runs"}}
	sock := answering(t, turn, turn, turn, supervisor.Response{Attach: &supervisor.AttachInfo{Ready: true, Note: "You were resumed for a follow-up.", Missing: []string{"tracker@example"}}})
	var out bytes.Buffer
	if code := attachWait(sock, "s1", &out, time.Millisecond, time.Second); code != 0 {
		t.Fatalf("status %d: %s", code, out.String())
	}
	if strings.Count(out.String(), "a turn of the session runs") != 1 || !strings.Contains(out.String(), "You were resumed for a follow-up.") ||
		!strings.Contains(out.String(), "could not put in place tracker@example") {
		t.Errorf("said:\n%s", out.String())
	}
	out.Reset()
	sock = answering(t, supervisor.Response{Error: "this pod is ending"})
	if code := attachWait(sock, "s1", &out, time.Millisecond, time.Second); code != attachRefused || !strings.Contains(out.String(), "this pod is ending") {
		t.Errorf("a refusal: %d %s", code, out.String())
	}
}
