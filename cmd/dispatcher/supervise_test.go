package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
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
	held, err := lockVolume(context.Background(), filepath.Join(dir, ".lock"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	start := time.Now()
	unlock, err := takeVolume(context.Background(), dir, runner.Compact, &log, nil)
	if err != nil || unlock != nil || time.Since(start) > time.Second || !strings.Contains(log.String(), "nothing compacted") {
		t.Fatalf("a compaction's pod on a held volume: %v, unlock %v, after %s, said %q", err, unlock != nil, time.Since(start), log.String())
	}
	defer func(w time.Duration) { lockWait = w }(lockWait)
	lockWait = 3 * time.Second
	release := make(chan struct{})
	go func(free func()) { time.Sleep(time.Second); free(); close(release) }(held)
	unlock, err = takeVolume(context.Background(), dir, runner.Woken, &log, nil)
	<-release
	if err != nil || unlock == nil {
		t.Fatalf("a wake's pod did not wait for the volume: %v", err)
	}
	unlock()
	held, _ = lockVolume(context.Background(), filepath.Join(dir, ".lock"), 0, nil)
	defer held()
	lockWait = 0
	if _, err := takeVolume(context.Background(), dir, runner.Woken, &log, nil); err == nil {
		t.Fatal("a wake's pod that never had the volume did not fail")
	}
}

// R6, one wake per session: a message's wake whose pod finds the volume
// held asks, as it waits, whether the holder has taken the session since
// the wake was asked; told so, it ends at once and well (no unlock, no
// error: exit 0, not a failed Job), saying why. An answer that fails, or
// says no, leaves it waiting as before.
func TestR6_AWakeThatFindsItsSessionTakenEndsWell(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOSTNAME", "pod-holder")
	held, err := lockVolume(context.Background(), filepath.Join(dir, ".lock"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	defer func(w, e time.Duration) { lockWait, takenEvery = w, e }(lockWait, takenEvery)
	lockWait, takenEvery = 5*time.Second, 50*time.Millisecond
	var asked []string
	taken := func(_ context.Context, holder string) (string, error) {
		asked = append(asked, holder)
		switch len(asked) {
		case 1:
			return "", errors.New("connection refused")
		case 2:
			return "", nil
		}
		return "session s1 runs in pod pod-holder, woken after this pod's wake was asked", nil
	}
	var log strings.Builder
	start := time.Now()
	unlock, err := takeVolume(context.Background(), dir, runner.Woken, &log, taken)
	if err != nil || unlock != nil {
		t.Fatalf("a wake whose session was taken: %v, unlock %v", err, unlock != nil)
	}
	if len(asked) != 3 || asked[0] != "pod-holder" || time.Since(start) > 3*time.Second {
		t.Errorf("asked %v in %s", asked, time.Since(start))
	}
	if !strings.Contains(log.String(), "this pod's wake is not needed, and it ends: session s1 runs in pod pod-holder") ||
		!strings.Contains(log.String(), "not answered (asked again)") {
		t.Errorf("it said %q", log.String())
	}
	// Never taken: the wait ends as before, failed.
	lockWait = 200 * time.Millisecond
	if _, err := takeVolume(context.Background(), dir, runner.Woken, &log, func(context.Context, string) (string, error) { return "", nil }); err == nil {
		t.Error("a wake's pod that never had the volume, nor found it taken, did not fail")
	}
}

// R6 (review M5): a pod's report is tried again for as long as the
// dispatcher may be away (a restart, a rollout), not a minute; a refusal
// is not tried again, and the window ends the tries.
func TestR6_AReportOutlastsADispatcherAway(t *testing.T) {
	if retryFor < 10*time.Minute {
		t.Fatalf("reports are tried again for %s; a dispatcher away for minutes loses them", retryFor)
	}
	was, wasPause := retryFor, retryPause
	t.Cleanup(func() { retryFor, retryPause = was, wasPause })
	retryFor, retryPause = 2*time.Second, func(int) time.Duration { return 5 * time.Millisecond }
	ctx := context.Background()
	tries := 0
	if err := retry(ctx, func() error {
		if tries++; tries < 100 {
			return errors.New("connection refused")
		}
		return nil
	}); err != nil || tries != 100 {
		t.Fatalf("after %d tries: %v", tries, err)
	}
	tries = 0
	if err := retry(ctx, func() error { tries++; return &api.Refused{Status: 403} }); err == nil || tries != 1 {
		t.Fatalf("a refusal tried %d times: %v", tries, err)
	}
	tries = 0
	if err := retry(ctx, func() error {
		if tries++; tries < 3 {
			return &api.Refused{Status: 500}
		}
		return nil
	}); err != nil || tries != 3 {
		t.Fatalf("the dispatcher's own failure is not tried again: %d tries, %v", tries, err)
	}
	// What sends a message is not tried again after a 500, which may come
	// once it was recorded (review S3); a proxy's 503 is.
	tries = 0
	if err := retrySend(ctx, func() error { tries++; return &api.Refused{Status: 500} }); err == nil || tries != 1 {
		t.Fatalf("a message sent again after a 500: %d tries, %v", tries, err)
	}
	tries = 0
	if err := retrySend(ctx, func() error {
		if tries++; tries < 3 {
			return &api.Refused{Status: 503}
		}
		return nil
	}); err != nil || tries != 3 {
		t.Fatalf("a message not sent again after a 503: %d tries, %v", tries, err)
	}
	retryFor = 100 * time.Millisecond
	start := time.Now()
	if err := retry(ctx, func() error { return errors.New("connection refused") }); err == nil || time.Since(start) > time.Second {
		t.Fatalf("the window did not end the tries: %v after %s", err, time.Since(start))
	}
}

// R6 (review S3): the pod's client sends an answer and a message once
// after a 500, which may come once it was recorded; a report again.
func TestR6_APodsMessageIsNotSentTwice(t *testing.T) {
	was, wasPause := retryFor, retryPause
	t.Cleanup(func() { retryFor, retryPause = was, wasPause })
	retryFor, retryPause = 2*time.Second, func(int) time.Duration { return 5 * time.Millisecond }
	var mu sync.Mutex
	calls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.URL.Path]++
		mu.Unlock()
		http.Error(w, "recorded, then a route failed", http.StatusInternalServerError)
	}))
	defer srv.Close()
	p := &podDispatcher{c: &api.Client{URL: srv.URL, Token: "t"}, session: "s1"}
	ctx := context.Background()
	if p.Tell(ctx, "hello") == nil || p.Answer(ctx, "m1", "done", false) == nil {
		t.Fatal("a 500 taken as sent")
	}
	if _, err := p.Report(ctx, runner.Report{Session: "s1", Kind: runner.KindIdle}); err == nil {
		t.Fatal("a report refused for good taken")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["/v1/messages"] != 1 || calls["/v1/messages/m1/answer"] != 1 || calls["/v1/lifecycle/report"] < 2 {
		t.Fatalf("calls after a 500: %v", calls)
	}
}
