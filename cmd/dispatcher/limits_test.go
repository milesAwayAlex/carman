package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/limits"
	"carman/internal/dispatch/meter"
)

func limitsRec(seq int64, typ, subject string, at time.Time, v any) dispatch.Record {
	b, _ := json.Marshal(v)
	return dispatch.Record{Seq: seq, Event: dispatch.Event{ID: fmt.Sprint(typ, seq), Type: typ, Subject: subject, Time: at, Data: b}}
}

// TestR7LimitsFromTheLog: the prices of a point come from the log's own
// records: readings that say their account, the meter's records that say
// theirs, and, for records from before they did, the account held; the
// watch records a price once, again only when it moves, and the pace in
// shadow at most hourly unless its step changes.
func TestR7LimitsFromTheLog(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	week := float64(t0.Add(5 * 24 * time.Hour).Unix())
	read := func(seq int64, h float64, account string, seven, fable float64) dispatch.Record {
		return limitsRec(seq, TypeUsageObserved, "claude-fable-5-2", t0.Add(time.Duration(h*float64(time.Hour))), map[string]any{
			"model": "claude-fable-5-2", "account": account,
			"rate_limit_info": map[string]any{"status": "allowed", "unifiedWindows": map[string]any{
				"seven_day":                  map[string]any{"utilization": seven, "resetsAt": week, "status": "allowed"},
				"seven_day_overage_included": map[string]any{"utilization": fable, "resetsAt": week, "status": "allowed"}}}})
	}
	use := func(seq int64, h float64, account string, out int64) dispatch.Record {
		at := t0.Add(time.Duration(h * float64(time.Hour)))
		return limitsRec(seq, meter.TypeModelUsage, "desk", at, meter.Record{Agent: "desk", Model: "claude-fable-5-2", Account: account,
			Requests: 1, Tokens: map[string]int64{"output_tokens": out}, From: at, To: at})
	}
	l := limitsLog{
		changes: []dispatch.Record{limitsRec(1, TypeModelAccount, "x", t0.Add(-time.Hour), nil)},
		// Desk held on y from 2.4h: its record at 2.5h with no account is y's.
		agents: []dispatch.Record{limitsRec(8, meter.TypeModelAccountAgents, "y", t0.Add(144*time.Minute),
			meter.AgentsChange{Account: "y", Agents: []string{"desk"}})},
		readings: []dispatch.Record{read(2, 1, "x", 0.10, 0.20), read(5, 3, "x", 0.20, 0.40), read(6, 1, "y", 0, 0), read(9, 3, "y", 0.05, 0.10)},
		// $40 a million output tokens: 0.25M ($10) on x, said; 0.25M not
		// said, during desk's hold on y; 0.25M on y, said.
		usage: []dispatch.Record{use(3, 1.5, "x", 250_000), use(4, 2.5, "", 250_000), use(7, 2, "y", 250_000)},
	}
	c := limitsConfig{cfg: limits.DefaultPace(), pace: true}
	now := t0.Add(4 * time.Hour)
	rates, resets, p := limitsOf(l, now, c)
	x, _ := limits.Of(rates, "x", "seven_day", "")
	xf, _ := limits.Of(rates, "x", "seven_day_overage_included", "claude-fable-5-2")
	y, _ := limits.Of(rates, "y", "seven_day", "")
	// x: $10 for 10 points of its week and 20 of its fable week; y: $20 for 5.
	if math.Abs(x.PerPoint-1) > 1e-9 || math.Abs(xf.PerPoint-0.5) > 1e-9 || math.Abs(y.PerPoint-4) > 1e-9 || len(resets) != 0 {
		t.Fatalf("rates: x %+v, x's fable %+v, y %+v", x, xf, y)
	}
	if p == nil || len(p.Accounts) != 2 || p.Step != 0 { // spending fast enough: decisions only
		t.Fatalf("pace: %+v", p)
	}
	var w limitsWatch
	first := w.events(rates, resets, p, now)
	kinds := map[string]int{}
	for _, e := range first {
		kinds[e.Type]++
	}
	if kinds[TypeLimitsRate] != len(rates) || kinds[TypeLimitsPace] != 1 {
		t.Fatalf("first look: %v", kinds)
	}
	if again := w.events(rates, resets, p, now.Add(time.Minute)); len(again) != 0 {
		t.Fatalf("the same prices again: %+v", again)
	}
	// After a restart, the prices the log holds are not recorded again.
	var logged []dispatch.Record
	for i, e := range first {
		if e.Type == TypeLimitsRate {
			logged = append(logged, dispatch.Record{Seq: int64(100 + i), Event: e})
		}
	}
	var restarted limitsWatch
	restarted.seed(logged)
	for _, e := range restarted.events(rates, resets, p, now.Add(10*time.Minute)) {
		if e.Type == TypeLimitsRate {
			t.Fatalf("a price recorded again after a restart: %s", e.ID)
		}
	}
	// The watcher itself, started again, reads them from the log.
	withRates := l
	withRates.rates = logged
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	var emitted []dispatch.Event
	watchLimits(stopped, func(context.Context) (limitsLog, error) { return withRates, nil },
		func(_ context.Context, e dispatch.Event) error { emitted = append(emitted, e); return nil },
		c, func() time.Time { return now.Add(10 * time.Minute) }, time.Hour, slog.New(slog.DiscardHandler))
	for _, e := range emitted {
		if e.Type == TypeLimitsRate {
			t.Fatalf("the watcher, started again, recorded a price again: %s", e.ID)
		}
	}
	moved := append([]limits.Rate(nil), rates...)
	moved[0].PerPoint *= 1.05
	if e := w.events(moved, nil, p, now.Add(2*time.Minute)); len(e) != 0 {
		t.Fatalf("a move under a tenth: %+v", e)
	}
	moved[0].PerPoint *= 1.2
	e := w.events(moved, nil, p, now.Add(3*time.Minute))
	if len(e) != 1 || e[0].Type != TypeLimitsRate {
		t.Fatalf("a move of a fifth: %+v", e)
	}
	// The first price coming back is recorded again, under another id.
	back := w.events(rates, nil, p, now.Add(10*time.Minute))
	if len(back) != 1 || back[0].Type != TypeLimitsRate || back[0].ID == first[0].ID {
		t.Fatalf("a price that comes back: %+v (first %s)", back, first[0].ID)
	}
	if e := w.events(rates, nil, p, now.Add(61*time.Minute)); len(e) != 1 || e[0].Type != TypeLimitsPace {
		t.Fatalf("an hour on: %+v", e)
	}
	q := *p
	q.Step = 3
	if e := w.events(rates, nil, &q, now.Add(62*time.Minute)); len(e) != 1 || e[0].Type != TypeLimitsPace {
		t.Fatalf("a step's change: %+v", e)
	}
}

func TestPaceFallbackFollowsWork(t *testing.T) {
	for _, tt := range []struct{ dispatcher, agent, want string }{
		{"", "", "work"},
		{"", `{"work":{"model":"agent-model"}}`, "agent-model"},
		{`{"work":{"model":"dispatcher-model"}}`, `{"work":{"model":"agent-model"}}`, "dispatcher-model"},
	} {
		t.Setenv("DISPATCHER_TIERS", tt.dispatcher)
		t.Setenv("AGENT_TIERS", tt.agent)
		c, err := limitsSettings()
		if err != nil || c.cfg.Fallback != tt.want {
			t.Fatalf("pace fallback %q, %v, want %s", c.cfg.Fallback, err, tt.want)
		}
	}
}
