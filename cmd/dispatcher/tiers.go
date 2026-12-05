package main

import (
	"context"
	"log/slog"
	"os"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/lifecycle/tiers"
)

// tiersOf starts the session tiers' reconciler (ADR new-session-lifecycle)
// beside the lifecycle's records and runner, and gives the runner the
// volume a wake mounts. Nil when the lifecycle is off.
func tiersOf(work context.Context, svc *records.Service, run *runner.Runner, logger *slog.Logger) (*tiers.Reconciler, error) {
	if svc == nil || run == nil {
		return nil, nil
	}
	p, err := tiers.FromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	// The CronJob the volume Jobs are made from (a trial's has its prefix).
	r := &tiers.Reconciler{Store: tiers.Records{Service: svc}, Runner: tiers.Pods{Runner: run, Template: os.Getenv("DISPATCHER_SESSION_TIER_TEMPLATE")}, Params: p, Log: logger}
	run.Tiers = r
	logger.Info("the session tiers are on", "compact_after", p.CompactAfter.String(), "compact_at", p.CompactAt,
		"cold_after", p.ColdAfter.String(), "archive_after", p.ArchiveAfter.String(), "store", p.Repository != "")
	go r.Run(work)
	return r, nil
}
