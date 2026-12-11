package main

import (
	"context"
	"log/slog"
	"testing"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
)

// The tiers start only with the lifecycle's records and runner, and refuse
// parameters that cannot run.
func TestTiersOf(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if r, err := tiersOf(ctx, nil, nil, nil, slog.Default()); r != nil || err != nil {
		t.Fatalf("with the lifecycle off: %v %v", r, err)
	}
	svc, run := &records.Service{Store: records.NewMemory()}, &runner.Runner{}
	t.Setenv("DISPATCHER_SESSION_COMPACT_AFTER", "2h")
	if _, err := tiersOf(ctx, svc, run, nil, slog.Default()); err == nil {
		t.Fatal("a compaction point past the lapse is taken")
	}
	t.Setenv("DISPATCHER_SESSION_COMPACT_AFTER", "")
	r, err := tiersOf(ctx, svc, run, nil, slog.Default())
	if err != nil || r == nil || run.Tiers != r {
		t.Fatalf("with the lifecycle on: %v %v, the runner's tiers %v", r, err, run.Tiers)
	}
}
