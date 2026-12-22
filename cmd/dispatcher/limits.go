package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/limits"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
)

// The measurement of each account's limits and the strongest model's pace
// (ADR 0105).
const (
	// TypeLimitsRate is a window's price of a point, recorded when it
	// moves by a tenth or its confidence changes; subject the account, data
	// a limits.Rate.
	TypeLimitsRate = "limits.rate"
	// TypeLimitsReset is a window's utilization falling with its reset
	// unchanged; data a limits.Reset.
	TypeLimitsReset = "limits.reset"
	// TypeLimitsPace is what the strongest model's pace would allow; data
	// a limits.Pace. Shadow: nothing reads it to decide.
	TypeLimitsPace = "limits.pace"
)

// What the estimate reads of the log: two weeks of readings and of the
// meter's records, with room.
const (
	limitsReadings = 6000
	limitsUsage    = 30000
	limitsBindings = 5000
	limitsChanges  = 500
	limitsRates    = 2000
)

type limitsConfig struct {
	pace   bool
	prices map[string]limits.Price
	cfg    limits.PaceConfig
}

// limitsSettings reads DISPATCHER_LIMITS_PACE (shadow), _PRICES and
// _TARGET. The shadow report uses the dispatcher's tiers on the server
// and the agent's tiers when printed by the client.
func limitsSettings() (limitsConfig, error) {
	c := limitsConfig{cfg: limits.DefaultPace()}
	key := "DISPATCHER_TIERS"
	if os.Getenv(key) == "" {
		key = "AGENT_TIERS"
	}
	tiers, err := modeltier.Parse(os.Getenv(key))
	if err != nil {
		return c, fmt.Errorf("%s: %w", key, err)
	}
	c.cfg.Fallback, _, _ = tiers.Resolve(c.cfg.Fallback)
	switch v := os.Getenv("DISPATCHER_LIMITS_PACE"); v {
	case "", "off":
	case "shadow":
		c.pace = true
	default:
		return c, fmt.Errorf("DISPATCHER_LIMITS_PACE: %q is not off or shadow (live is not built)", v)
	}
	if s := os.Getenv("DISPATCHER_LIMITS_PRICES"); s != "" {
		p, err := limits.ParsePrices(s)
		if err != nil {
			return c, fmt.Errorf("DISPATCHER_LIMITS_PRICES: %w", err)
		}
		c.prices = p
	}
	if s := os.Getenv("DISPATCHER_LIMITS_TARGET"); s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v <= 0 || v > 1 {
			return c, fmt.Errorf("DISPATCHER_LIMITS_TARGET is a utilization between 0 and 1")
		}
		c.cfg.Target = v
	}
	return c, nil
}

// limitsLog is what the estimate reads, each in the log's order.
type limitsLog struct {
	readings, changes, usage, bindings, agents, asides []dispatch.Record
	// rates are the prices recorded, for the watcher's first look.
	rates []dispatch.Record
	// second are the second provider's readings and use (ADR 0148, slice
	// C6), priced apart: none of them is in readings or usage.
	secondReadings, secondUsage []dispatch.Record
}

// limitsInputs makes the estimate's readings and spending of the log's
// records. A reading is of the account it names, or that the plan's
// reckoning gives it (accountsOf); a meter's record is of the account it
// names, or, from before records named it, of its session's live binding
// or the account held.
func limitsInputs(l limitsLog, prices map[string]limits.Price) ([]limits.Reading, []limits.Spend) {
	var rs []limits.Reading
	by, _ := accountsOf(l.readings, l.changes)
	for account, recs := range by {
		if account == "" {
			continue
		}
		for _, r := range recs {
			var rd reading
			if json.Unmarshal(r.Data, &rd) != nil {
				continue
			}
			for name, w := range rd.Info.Windows {
				if w.ResetsAt == 0 {
					continue
				}
				model := ""
				if !sharedWindows[name] {
					model = rd.Model
				}
				rs = append(rs, limits.Reading{At: r.Time, Account: account, Window: name, Model: model,
					Used: w.Utilization, Resets: w.resets(), Status: w.Status})
			}
		}
	}
	var held []limits.Held
	for _, c := range l.changes {
		held = append(held, limits.Held{At: c.Time, Account: c.Subject})
	}
	var binds []limits.Binding
	for _, b := range l.bindings {
		var w meter.Would
		if json.Unmarshal(b.Data, &w) != nil || !w.Live {
			continue
		}
		binds = append(binds, limits.Binding{At: b.Time, Kind: w.Kind, Session: w.Session, To: w.To, Model: w.Model})
	}
	var agents []limits.AgentHold
	for _, r := range l.agents {
		var c meter.AgentsChange
		if json.Unmarshal(r.Data, &c) == nil {
			agents = append(agents, limits.AgentHold{At: r.Time, Account: c.Account, Agents: c.Agents, Release: c.Release})
		}
	}
	var asides []limits.Aside
	for _, r := range l.asides {
		var sw meter.Switch
		if json.Unmarshal(r.Data, &sw) == nil && sw.Model != "" {
			asides = append(asides, limits.Aside{At: r.Time, Model: sw.Model, To: sw.To, Held: sw.Held})
		}
	}
	attr := limits.NewAttributor(held, binds, agents, asides)
	var ss []limits.Spend
	for _, u := range l.usage {
		var m meter.Record
		if json.Unmarshal(u.Data, &m) != nil || m.Model == "" || len(m.Tokens) == 0 || m.Agent == "" {
			continue
		}
		at := m.From.Add(m.To.Sub(m.From) / 2)
		if at.IsZero() {
			at = u.Time
		}
		account := m.Account
		if account == "" {
			account = attr.Account(at, m.Agent, m.Model, m.Sessions)
		}
		if account == "" {
			continue
		}
		ss = append(ss, limits.Spend{At: at, Account: account, Model: m.Model, Dollars: limits.Dollars(m.Model, m.Tokens, prices)})
	}
	return rs, ss
}

// secondInputs are the estimate's readings and spending of the second
// provider: of its one account (secondAccount), its use priced as its
// provider's models are (limits.DollarsOf). Its readings name their
// account, as its records of use do: no switch or binding is reckoned.
func secondInputs(l limitsLog, prices map[string]limits.Price) ([]limits.Reading, []limits.Spend) {
	account, recs := secondAccount(l.secondReadings)
	var rs []limits.Reading
	for _, r := range recs {
		var rd reading
		if json.Unmarshal(r.Data, &rd) != nil {
			continue
		}
		for name, w := range rd.Info.Windows {
			if w.ResetsAt == 0 {
				continue
			}
			model := ""
			if !sharedWindows[name] {
				model = rd.Model
			}
			rs = append(rs, limits.Reading{At: r.Time, Account: account, Window: name, Model: model,
				Used: w.Utilization, Resets: w.resets(), Status: w.Status})
		}
	}
	label := account
	if label == meter.ProviderCodex && len(recs) > 0 && accountOf(recs[len(recs)-1]) == "" {
		label = "" // the installation gave the account no label: its use names none
	}
	var ss []limits.Spend
	for _, u := range l.secondUsage {
		var m meter.Record
		if json.Unmarshal(u.Data, &m) != nil || m.Model == "" || len(m.Tokens) == 0 || m.Agent == "" || m.Account != label {
			continue
		}
		at := m.From.Add(m.To.Sub(m.From) / 2)
		if at.IsZero() {
			at = u.Time
		}
		ss = append(ss, limits.Spend{At: at, Account: account, Model: m.Model, Dollars: limits.DollarsOf(m.Provider, m.Model, m.Tokens, prices)})
	}
	return rs, ss
}

// limitsOf is the estimate of the log at now, and the pace where asked:
// each provider's on its own readings and spending (ADR 0148, slice C6);
// the pace is the strongest model's, of the first provider.
func limitsOf(l limitsLog, now time.Time, c limitsConfig) ([]limits.Rate, []limits.Reset, *limits.Pace) {
	rs, ss := limitsInputs(l, c.prices)
	rates, resets := limits.Estimate(rs, ss, now)
	first := rates
	if len(l.secondReadings) > 0 {
		rs2, ss2 := secondInputs(l, c.prices)
		r2, z2 := limits.Estimate(rs2, ss2, now)
		for i := range r2 {
			r2[i].Provider = meter.ProviderCodex
		}
		for i := range z2 {
			z2[i].Provider = meter.ProviderCodex
		}
		rates, resets = append(rates, r2...), append(resets, z2...)
	}
	if !c.pace {
		return rates, resets, nil
	}
	p := limits.PaceOf(rs, ss, first, now, c.cfg)
	return rates, resets, &p
}

func limitsEvent(typ, id, subject string, at time.Time, v any) dispatch.Event {
	b, _ := json.Marshal(v)
	return dispatch.Event{ID: typ + "/" + id, Type: typ, Source: "dispatcher", Subject: subject, Time: at, Data: b}
}

// rateID names a price by what it says and when: a price that comes back
// after another is recorded again, and the same look after a restart is not.
func rateID(r limits.Rate, at time.Time) string {
	return fmt.Sprintf("%s%s/%s/%s/%.3g/%s/%d", providerKey(r.Provider), r.Account, r.Window, r.Model, r.PerPoint, r.Confidence, at.Unix()/300)
}

// providerKey is a provider's part of a key of a price: none for the
// first provider's, as before there was a second.
func providerKey(provider string) string {
	if provider == "" {
		return ""
	}
	return provider + ":"
}

// limitsWatch is what has been recorded, so that only a change is.
type limitsWatch struct {
	rates    map[string]limits.Rate
	paceStep int
	paceAt   time.Time
}

// seed takes the latest price recorded of each window as recorded, so that
// a restart records again only what moved.
func (w *limitsWatch) seed(recs []dispatch.Record) {
	w.rates, w.paceStep = map[string]limits.Rate{}, -2
	seq := map[string]int64{}
	for _, rec := range recs {
		var r limits.Rate
		if json.Unmarshal(rec.Data, &r) != nil {
			continue
		}
		k := providerKey(r.Provider) + r.Account + "/" + r.Window + "/" + r.Model
		if s, ok := seq[k]; !ok || rec.Seq > s {
			w.rates[k], seq[k] = r, rec.Seq
		}
	}
}

// events are the records of what changed since the last look.
func (w *limitsWatch) events(rates []limits.Rate, resets []limits.Reset, p *limits.Pace, now time.Time) []dispatch.Event {
	if w.rates == nil {
		w.rates = map[string]limits.Rate{}
		w.paceStep = -2
	}
	var out []dispatch.Event
	for _, z := range resets {
		out = append(out, limitsEvent(TypeLimitsReset, fmt.Sprintf("%s%s/%s/%s/%d", providerKey(z.Provider), z.Account, z.Window, z.Model, z.At.Unix()), z.Account, z.At, z))
	}
	for _, r := range rates {
		k := providerKey(r.Provider) + r.Account + "/" + r.Window + "/" + r.Model
		last, seen := w.rates[k]
		if seen && last.Confidence == r.Confidence && (last.PerPoint == r.PerPoint ||
			last.PerPoint > 0 && math.Abs(r.PerPoint/last.PerPoint-1) < 0.1) {
			continue
		}
		w.rates[k] = r
		out = append(out, limitsEvent(TypeLimitsRate, rateID(r, now), r.Account, now, r))
	}
	if p != nil && (p.Step != w.paceStep || now.Sub(w.paceAt) >= time.Hour) {
		w.paceStep, w.paceAt = p.Step, now
		out = append(out, limitsEvent(TypeLimitsPace, strconv.FormatInt(now.Unix()/60, 10), p.Family, now, p))
	}
	return out
}

// watchLimits records, every so often, the prices that moved, the resets
// seen and, in shadow, the strongest model's pace. It enforces nothing.
func watchLimits(ctx context.Context, load func(context.Context) (limitsLog, error), emit func(context.Context, dispatch.Event) error,
	c limitsConfig, now func() time.Time, every time.Duration, log *slog.Logger) {
	var w limitsWatch
	for {
		if l, err := load(ctx); err != nil {
			log.Warn("reading the log for the limits' prices", "error", err)
		} else {
			if w.rates == nil {
				w.seed(l.rates)
			}
			t := now()
			rates, resets, p := limitsOf(l, t, c)
			for _, e := range w.events(rates, resets, p, t) {
				if err := emit(ctx, e); err != nil {
					log.Warn("recording the limits' prices", "error", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// loadLimits reads what the estimate needs from the dispatcher's own log.
func loadLimits(last func(context.Context, string, int) ([]dispatch.Record, error)) func(context.Context) (limitsLog, error) {
	return func(ctx context.Context) (limitsLog, error) {
		var l limitsLog
		var err error
		for _, f := range []struct {
			typ string
			n   int
			to  *[]dispatch.Record
		}{{TypeUsageObserved, limitsReadings, &l.readings}, {TypeModelAccount, limitsChanges, &l.changes},
			{meter.TypeModelUsage, limitsUsage, &l.usage}, {meter.TypeBinding, limitsBindings, &l.bindings},
			{meter.TypeModelAccountAgents, limitsChanges, &l.agents}, {meter.TypeModelAccountFor, limitsChanges, &l.asides},
			{TypeLimitsRate, limitsRates, &l.rates}} {
			if f.typ == TypeUsageObserved || f.typ == meter.TypeModelUsage {
				*f.to, err = lastOfFirst(ctx, last, f.typ, f.n)
			} else {
				*f.to, err = last(ctx, f.typ, f.n)
			}
			if err != nil {
				return l, err
			}
		}
		if l.secondReadings, err = lastOf(ctx, last, TypeUsageObserved, meter.ProviderCodex, limitsReadings); err != nil {
			return l, err
		}
		if l.secondUsage, err = lastOf(ctx, last, meter.TypeModelUsage, meter.ProviderCodex, limitsUsage); err != nil {
			return l, err
		}
		return l, nil
	}
}

// limitsCmd prints each account's prices and, with the pace on or
// --pace, the strongest model's pace, from the log as the client reads it.
func limitsCmd(ctx context.Context, c *api.Client, flags map[string][]string) error {
	cfg, err := limitsSettings()
	if err != nil {
		return err
	}
	if _, ok := flags["pace"]; ok {
		cfg.pace = true
	}
	since := time.Now().Add(-limits.Span - 24*time.Hour)
	all := func(typ string) ([]dispatch.Record, error) {
		var out []dispatch.Record
		after := int64(0)
		for {
			var page []api.Record
			q := url.Values{"type": {typ}, "after": {strconv.FormatInt(after, 10)}, "limit": {"1000"}}
			if err := c.Do(ctx, http.MethodGet, "/v1/events", q, nil, &page); err != nil {
				return nil, err
			}
			for _, r := range page {
				if !r.Time.Before(since) || typ == TypeModelAccount || typ == meter.TypeModelAccountAgents || typ == meter.TypeModelAccountFor || typ == meter.TypeBinding {
					out = append(out, dispatch.Record{Seq: r.Seq, Event: r.Event})
				}
			}
			if len(page) < 1000 {
				return out, nil
			}
			after = page[len(page)-1].Seq
		}
	}
	var l limitsLog
	for _, f := range []struct {
		typ string
		to  *[]dispatch.Record
	}{{TypeUsageObserved, &l.readings}, {TypeModelAccount, &l.changes}, {meter.TypeModelUsage, &l.usage}, {meter.TypeBinding, &l.bindings},
		{meter.TypeModelAccountAgents, &l.agents}, {meter.TypeModelAccountFor, &l.asides}} {
		if *f.to, err = all(f.typ); err != nil {
			return err
		}
	}
	l.secondReadings, l.secondUsage = ofProvider(l.readings, meter.ProviderCodex), ofProvider(l.usage, meter.ProviderCodex)
	l.readings, l.usage = firstProvider(l.readings), firstProvider(l.usage)
	rates, resets, p := limitsOf(l, time.Now(), cfg)
	if _, ok := flags["json"]; ok {
		b, _ := json.MarshalIndent(struct {
			Rates  []limits.Rate  `json:"rates"`
			Resets []limits.Reset `json:"resets,omitempty"`
			Pace   *limits.Pace   `json:"pace,omitempty"`
		}{rates, resets, p}, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Println("the price of a point (1% of a window), in list-price dollars, by what was spent on each account as its readings moved:")
	if len(rates) == 0 {
		fmt.Println("  none yet: no window has been read moving with spending under it")
	}
	for _, r := range rates {
		fmt.Println(r.Line())
	}
	for _, z := range resets {
		w := z.Window
		if z.Model != "" {
			w += " (" + z.Model + ")"
		}
		account := z.Account
		if z.Provider != "" {
			account = z.Provider + " account " + z.Account
		}
		fmt.Printf("reset outside the installation: %s %s fell from %.0f%% to %.0f%% at %s, its reset still %s\n", account, w, z.From*100, z.To*100,
			z.At.UTC().Format("01-02 15:04"), z.Resets.UTC().Format("01-02 15:04"))
	}
	if p != nil {
		fmt.Println("the strongest model's pace (shadow: nothing is allowed or refused by it):")
		for _, line := range p.Lines() {
			fmt.Println(line)
		}
	}
	return nil
}
