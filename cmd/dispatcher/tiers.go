package main

import (
	"context"
	"log/slog"
	"os"

	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/lifecycle/tiers"
)

// tiersOf starts the session tiers' reconciler (ADR 0099)
// beside the lifecycle's records and runner, and gives the runner the
// volume a wake mounts. Nil when the lifecycle is off.
func tiersOf(work context.Context, svc *records.Service, run *runner.Runner, gate *disk.Gate, logger *slog.Logger) (*tiers.Reconciler, error) {
	if svc == nil || run == nil {
		return nil, nil
	}
	p, err := tiers.FromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	// The CronJob the volume Jobs are made from, and the archive's reduce
	// runs from a bare template of its own (the chart's session-tier and
	// session-reduce; a trial's are prefixed).
	pods := tiers.Pods{Runner: run, Template: os.Getenv("DISPATCHER_SESSION_TIER_TEMPLATE"), ReduceTemplate: os.Getenv("DISPATCHER_SESSION_REDUCE_TEMPLATE")}
	r := &tiers.Reconciler{Store: tiers.Records{Service: svc}, Runner: pods, Params: p, Log: logger}
	if gate != nil {
		// Under the disk's line, copies go first on the store (ADR
		// new-disk-admission).
		r.Pressed = func() bool { _, held := gate.Held(); return held }
	}
	run.Tiers = r
	logger.Info("the session tiers are on", "compact_after", p.CompactAfter.String(), "compact_at", p.CompactAt,
		"cold_after", p.ColdAfter.String(), "archive_after", p.ArchiveAfter.String(), "archive_kept", p.ArchiveKeep.String(), "store", p.Repository != "")
	go r.Run(work)
	return r, nil
}
