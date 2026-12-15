package main

import (
	"context"
	"sync"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// What plans reckons per provider (ADR 0148, decision 3; slice C6): work on
// a tier of the second harness is held on its provider's windows and not
// on the first provider's, and the reverse, so that the queue goes on with
// one provider's work while the other's week is spent. A model named with
// no tier is the first provider's, as it runs on the first harness.

// providerOfTier is the provider whose windows hold work asked for on a
// tier (or a model, which is no tier): the second provider's for a tier of
// Codex, otherwise the first's ("").
func providerOfTier(set modeltier.Set, tier string) string {
	if tier != "" && set.Harness(tier) == harness.Codex {
		return meter.ProviderCodex
	}
	return ""
}

// providerName is a provider as a reason says it.
func providerName(provider string) string {
	if provider == meter.ProviderCodex {
		return "Codex's plan"
	}
	return "the model's API"
}

// ofProvider is the records of one provider among rs ("" the first's).
func ofProvider(rs []dispatch.Record, provider string) []dispatch.Record {
	out := rs[:0:0]
	for _, r := range rs {
		if meter.OfProvider(r.Data) == provider {
			out = append(out, r)
		}
	}
	return out
}

// firstProvider is the records of the first provider among rs: what
// places sessions on accounts and switches them reads no other provider's
// readings or use (the second has one account; ADR 0148).
func firstProvider(rs []dispatch.Record) []dispatch.Record { return ofProvider(rs, "") }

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
	return lastOf(ctx, last, typ, "", n)
}

// lastOf is lastOfFirst of any provider.
func lastOf(ctx context.Context, last func(context.Context, string, int) ([]dispatch.Record, error), typ, provider string, n int) ([]dispatch.Record, error) {
	return meter.LastOf(provider, n, func(n int) ([]dispatch.Record, error) { return last(ctx, typ, n) },
		func(r dispatch.Record) []byte { return r.Data })
}

// secondAccount is the account of the second provider's readings that
// plans: the one its latest reading names (one Codex account at first, its
// label the installation's), and those of its readings that name it. An
// account the label once had and has no more is not read. An account the
// installation gave no label is named for its provider.
func secondAccount(rs []dispatch.Record) (string, []dispatch.Record) {
	if len(rs) == 0 {
		return meter.ProviderCodex, nil
	}
	account := accountOf(rs[len(rs)-1])
	out := rs[:0:0]
	for _, r := range rs {
		if accountOf(r) == account {
			out = append(out, r)
		}
	}
	if account == "" {
		account = meter.ProviderCodex
	}
	return account, out
}

// secondKept is how many of the second provider's readings the queue's
// hold and the admission rule read: its standing is its latest readings'.
const secondKept = 200

// cachedRecords is what Read gives, read again once Every has passed.
type cachedRecords struct {
	Every time.Duration
	Read  func(context.Context) ([]dispatch.Record, error)
	Now   func() time.Time

	mu   sync.Mutex
	at   time.Time
	recs []dispatch.Record
}

func (c *cachedRecords) Get(ctx context.Context) ([]dispatch.Record, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && now().Sub(c.at) < c.Every {
		return c.recs, nil
	}
	rs, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	c.at, c.recs = now(), rs
	return rs, nil
}
