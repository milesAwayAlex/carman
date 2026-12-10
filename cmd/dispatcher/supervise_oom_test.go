package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/memwatch"
)

// TestR10_ThePodWatchesItsMemoryOnlyWhereAKillLeavesItAlive: a pod whose
// container is killed whole at its limit (memory.oom.group 1) does not
// watch and says why; one with no cgroup to read says so; any other
// watches, and a rise of oom_kill is found (ADR new-oom-contain).
func TestR10_ThePodWatchesItsMemoryOnlyWhereAKillLeavesItAlive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cg := t.TempDir()
	os.WriteFile(filepath.Join(cg, "memory.events"), []byte("oom 0\noom_kill 0\noom_group_kill 0\n"), 0o644)
	os.WriteFile(filepath.Join(cg, "memory.max"), []byte("8589934592\n"), 0o644)
	os.WriteFile(filepath.Join(cg, "memory.oom.group"), []byte("1\n"), 0o644)
	var log bytes.Buffer
	watchMemory(ctx, cg, &memwatch.Watcher{Proc: t.TempDir()}, &log) // returns at once
	if !strings.Contains(log.String(), "memory not watched: a kill for memory ends the whole pod here (memory.oom.group 1; the node lacks singleProcessOOMKill), limit 8.0 GiB") {
		t.Fatalf("grouped: %q", log.String())
	}
	log.Reset()
	watchMemory(ctx, t.TempDir(), &memwatch.Watcher{Proc: t.TempDir()}, &log)
	if !strings.Contains(log.String(), "memory not watched: no cgroup v2 memory.events") {
		t.Fatalf("no cgroup: %q", log.String())
	}
	os.WriteFile(filepath.Join(cg, "memory.oom.group"), []byte("0\n"), 0o644)
	var found atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchMemory(ctx, cg, &memwatch.Watcher{Proc: t.TempDir(), Every: 10 * time.Millisecond,
			Found: func(k memwatch.Kill) { found.Add(k.Kills) }}, &bytes.Buffer{})
	}()
	time.Sleep(50 * time.Millisecond)
	os.WriteFile(filepath.Join(cg, "memory.events"), []byte("oom 1\noom_kill 1\noom_group_kill 0\n"), 0o644)
	deadline := time.Now().Add(5 * time.Second)
	for found.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the rise was not found")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}
