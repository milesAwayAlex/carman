package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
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

// S8: a pod to compact that finds the session's volume held by another pod
// ends at once and well (no failed Job); any other waits for it, and fails
// only once the wait is over.
func TestS8_AHeldVolume(t *testing.T) {
	dir := t.TempDir()
	held, err := lockVolume(context.Background(), filepath.Join(dir, ".lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	start := time.Now()
	unlock, err := takeVolume(context.Background(), dir, runner.Compact, &log)
	if err != nil || unlock != nil || time.Since(start) > time.Second || !strings.Contains(log.String(), "nothing compacted") {
		t.Fatalf("a compaction's pod on a held volume: %v, unlock %v, after %s, said %q", err, unlock != nil, time.Since(start), log.String())
	}
	defer func(w time.Duration) { lockWait = w }(lockWait)
	lockWait = 3 * time.Second
	release := make(chan struct{})
	go func(free func()) { time.Sleep(time.Second); free(); close(release) }(held)
	unlock, err = takeVolume(context.Background(), dir, runner.Woken, &log)
	<-release
	if err != nil || unlock == nil {
		t.Fatalf("a wake's pod did not wait for the volume: %v", err)
	}
	unlock()
	held, _ = lockVolume(context.Background(), filepath.Join(dir, ".lock"), 0)
	defer held()
	lockWait = 0
	if _, err := takeVolume(context.Background(), dir, runner.Woken, &log); err == nil {
		t.Fatal("a wake's pod that never had the volume did not fail")
	}
}
