package main

import (
	"context"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// firstProvider is the records of the first provider among rs: what plans,
// paces, places and switches accounts reads no other provider's readings
// or use (ADR 0148, decision 3; per provider in slice C6).
func firstProvider(rs []dispatch.Record) []dispatch.Record {
	out := rs[:0:0]
	for _, r := range rs {
		if meter.OfProvider(r.Data) == "" {
			out = append(out, r)
		}
	}
	return out
}

// firstProviderAPI is firstProvider for records as the client reads them.
func firstProviderAPI(rs []api.Record) []api.Record {
	out := rs[:0:0]
	for _, r := range rs {
		if meter.OfProvider(r.Data) == "" {
			out = append(out, r)
		}
	}
	return out
}

// lastOfFirst is the last n records of type typ of the first provider, as
// meter.LastOfFirst reads them from the dispatcher's log.
func lastOfFirst(ctx context.Context, last func(context.Context, string, int) ([]dispatch.Record, error), typ string, n int) ([]dispatch.Record, error) {
	return meter.LastOfFirst(n, func(n int) ([]dispatch.Record, error) { return last(ctx, typ, n) },
		func(r dispatch.Record) []byte { return r.Data })
}
