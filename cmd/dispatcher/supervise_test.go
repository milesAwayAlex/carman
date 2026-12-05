package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"carman/internal/dispatch/lifecycle/supervisor"
)

// TestR6_StopHookAsksTheSupervisor: in a lifecycle session's pod the Stop
// hook blocks the stop when the supervisor says something still runs, and
// allows it outside such a pod or when the supervisor does not answer.
func TestR6_StopHookAsksTheSupervisor(t *testing.T) {
	t.Setenv("SESSION_SUPERVISOR", "")
	if block, reason := gateAsk("s1", "/x.jsonl"); block || reason != "" {
		t.Errorf("outside a session's pod: block %v, %q", block, reason)
	}
	dir, err := os.MkdirTemp("", "gate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("SESSION_SUPERVISOR", sock)
	if block, _ := gateAsk("s1", "/x.jsonl"); block {
		t.Error("a supervisor that is not there blocked the stop")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	asked := make(chan supervisor.Request, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var req supervisor.Request
		json.NewDecoder(c).Decode(&req)
		asked <- req
		json.NewEncoder(c).Encode(supervisor.Response{Block: true, Reason: "sleep 600 still runs"})
	}()
	block, reason := gateAsk("s1", "/x.jsonl")
	if !block || reason != "sleep 600 still runs" {
		t.Errorf("block %v, %q; want the supervisor's refusal", block, reason)
	}
	if req := <-asked; req.Op != "gate" || req.Transcript != "/x.jsonl" || req.Session != "s1" {
		t.Errorf("the supervisor was asked %+v", req)
	}
}
