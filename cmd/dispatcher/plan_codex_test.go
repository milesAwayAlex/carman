package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/limits"
	"carman/internal/dispatch/meter"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// Planning per provider (ADR 0148, decision 3; slice C6): work on a tier of
// the second harness is held on its provider's windows, and other work on
// none of them.

// codexReading is a usage.observed record of the second provider's plan:
// its five-hour and seven-day windows, of the account named, of a model
// or (the plan's usage path) none, refused until refusedUntil where set.
func codexReading(seq int64, at time.Time, account, model string, five, week float64, fiveReset, weekReset time.Time, refusedUntil time.Time) dispatch.Record {
	rd := meter.Reading{Model: model, Account: account, Seen: at, Provider: meter.ProviderCodex, Info: meter.LimitInfo{Status: "allowed",
		Windows: map[string]meter.Window{"five_hour": {Utilization: five, ResetsAt: fiveReset.Unix()}, "seven_day": {Utilization: week, ResetsAt: weekReset.Unix()}}}}
	if !refusedUntil.IsZero() {
		rd.Info.Status = "rejected"
		rd.Refused = &meter.Refusal{Limit: "five_hour", ResetsAt: refusedUntil.Unix(), Message: "the plan's limit"}
	}
	data, _ := json.Marshal(rd)
	return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Source: "meter/x", Time: at, Data: data}}
}

// firstReading is the same of the first provider's (no provider named).
func firstReading(seq int64, at time.Time, model string, five, week float64, fiveReset, weekReset time.Time) dispatch.Record {
	data := fmt.Sprintf(`{"model":%q,"rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":%g,"resetsAt":%d},"seven_day":{"utilization":%g,"resetsAt":%d}}}}`,
		model, five, fiveReset.Unix(), week, weekReset.Unix())
	return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Time: at, Data: json.RawMessage(data)}}
}

// TestR7M8EachProviderHoldsItsOwnItems: the queue holds an item on a
// Codex tier on Codex's windows and not on the first provider's, and the
// reverse: with the first provider's week ahead of its line a Codex item
// runs and a first-provider item waits, and with Codex's week ahead of its
// line the other way round; a refusal of Codex's plan holds every Codex
// item, whatever model it was read of, until its reset.
func TestR7M8EachProviderHoldsItsOwnItems(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	five, week := at.Add(3*time.Hour), at.Add(84*time.Hour) // half way through each week: its line is 47.5%
	tiers, err := modeltier.Parse(`{"work":{"model":"claude-haiku-5-5","effort":"low"},"work-codex":{"model":"gpt-5.6-luna","effort":"low","harness":"codex"}}`)
	if err != nil {
		t.Fatal(err)
	}
	qc, _, err := parseQueue(`{"agent":"worker","model":"work"}`, tiers)
	if err != nil {
		t.Fatal(err)
	}
	pacing := paceConfig{target: 0.95, soon: 3 * time.Hour}
	var first, second []dispatch.Record
	firstLogged := func(context.Context) (meter.Logged, error) {
		held := []dispatch.Record{{Seq: 0, Event: dispatch.Event{Type: TypeModelAccount, Subject: "a", Time: at.Add(-time.Hour)}}}
		return loggedAccounts(planOf(first, held, at, defaultPlan())), nil
	}
	secondLog := func(context.Context) (meter.Logged, error) {
		return secondLogged(secondPlanOf(second, at, defaultPlan(), false)), nil
	}
	q := &queueRunner{cfg: qc,
		hold: queueHoldOf(func(context.Context, string) ([]dispatch.Record, error) { return first, nil }, firstLogged, pacing, 0.85, now, false),
		holdSecond: queueHoldOf(func(context.Context, string) ([]dispatch.Record, error) {
			_, rs := secondAccount(second)
			return rs, nil
		},
			secondLog, pacing, 0.85, now, true)}
	plain := budget.Item{ID: "work-1", Title: "plain"}
	onCodex := budget.Item{ID: "work-2", Title: "on Codex", Model: "gpt-5.6-luna", Tier: "work-codex"}
	if q.provider(plain) != "" || q.provider(onCodex) != meter.ProviderCodex {
		t.Fatalf("the items' providers: %q %q", q.provider(plain), q.provider(onCodex))
	}

	// The first provider's week ahead of its line; Codex's under it.
	first = []dispatch.Record{firstReading(1, at.Add(-time.Minute), "claude-haiku-5-5", 0.2, 0.7, five, week)}
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "", 0.1, 0.2, five, week, time.Time{})}
	if held, why := q.held(ctx, plain); !held || !strings.Contains(why, "the seven-day window is at 70%") || strings.Contains(why, "Codex") {
		t.Errorf("a first-provider item while that provider's week is ahead of its line: %v %q", held, why)
	}
	if held, why := q.held(ctx, onCodex); held {
		t.Errorf("a Codex item is held by the first provider's week: %s", why)
	}

	// The reverse.
	first = []dispatch.Record{firstReading(1, at.Add(-time.Minute), "claude-haiku-5-5", 0.2, 0.2, five, week)}
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "gpt-5.6-luna", 0.1, 0.7, five, week, time.Time{})}
	if held, why := q.held(ctx, plain); held {
		t.Errorf("a first-provider item is held by Codex's week: %s", why)
	}
	if held, why := q.held(ctx, onCodex); !held || !strings.Contains(why, "on Codex's plan, the seven-day window is at 70%") {
		t.Errorf("a Codex item while Codex's week is ahead of its line: %v %q", held, why)
	}
	// Codex's five-hour window at the ceiling the plan keeps for the owner.
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "", 0.9, 0.2, five, week, time.Time{})}
	if held, why := q.held(ctx, onCodex); !held || !strings.Contains(why, "the five-hour window is at 90%") {
		t.Errorf("a Codex item at its five-hour ceiling: %v %q", held, why)
	}

	// A refusal of Codex's plan, read of another model, holds the item
	// until its reset; an answer after it lifts it.
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "gpt-other", 0.5, 0.2, five, week, at.Add(2*time.Hour))}
	if held, why := q.held(ctx, onCodex); !held || !strings.Contains(why, "the plan's limit (five_hour) is reached until 2026-12-15 14:00 UTC") {
		t.Errorf("a Codex item while the plan refuses: %v %q", held, why)
	}
	if held, why := q.held(ctx, plain); held {
		t.Errorf("Codex's refusal holds a first-provider item: %s", why)
	}
	second = append(second, codexReading(3, at, "plan", "", 0.5, 0.2, five, week, time.Time{}))
	if held, why := q.held(ctx, onCodex); held {
		t.Errorf("the plan answered again and the item is still held: %s", why)
	}

	// Nothing read of Codex: nothing is held for it.
	second = nil
	if held, why := q.held(ctx, onCodex); held {
		t.Errorf("nothing known of Codex holds its item: %s", why)
	}
	// No rule for the second provider: its items wait for nothing.
	q.holdSecond = nil
	if held, _ := q.held(ctx, onCodex); held {
		t.Error("with no rule of its own a Codex item is held")
	}
}

// TestR7M8TheAdmissionRuleJudgesEachProvider: a task whose first attempt
// is on a Codex tier is judged on Codex's readings alone, its refusals
// the plan's; any other task on the first provider's alone.
func TestR7M8TheAdmissionRuleJudgesEachProvider(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	five, week := at.Add(3*time.Hour), at.Add(84*time.Hour)
	var first, second []dispatch.Record
	base := budgetRule{Below: 50, Above: 0.9, MaxAge: 2 * time.Hour, Now: func() time.Time { return at },
		Models: func(_ context.Context, task dispatch.TaskSpec) ([]string, error) {
			if task.Class == "codex" {
				return []string{"gpt-5.6-luna"}, nil
			}
			return []string{"claude-haiku-5-5"}, nil
		}}
	a, b := base, base
	a.Readings = func(context.Context) ([]dispatch.Record, error) { return first, nil }
	b.Readings = func(context.Context) ([]dispatch.Record, error) { return second, nil }
	b.PlanWide = true
	rule := providerRule{first: a, second: b, Provider: func(_ context.Context, task dispatch.TaskSpec) string {
		if task.Class == "codex" {
			return meter.ProviderCodex
		}
		return ""
	}}
	low := func(class string) dispatch.TaskSpec { return dispatch.TaskSpec{Class: class, Priority: 10} }

	first = []dispatch.Record{firstReading(1, at.Add(-time.Minute), "claude-haiku-5-5", 0.95, 0.2, five, week)}
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "", 0.1, 0.2, five, week, time.Time{})}
	if ok, why := rule.admit(ctx, low("job"), nil); ok || !strings.Contains(why, "five-hour window is at 95%") {
		t.Errorf("a first-provider task at that provider's 95%%: %v %q", ok, why)
	}
	if ok, why := rule.admit(ctx, low("codex"), nil); !ok {
		t.Errorf("a Codex task is held by the first provider's window: %s", why)
	}
	first = []dispatch.Record{firstReading(1, at.Add(-time.Minute), "claude-haiku-5-5", 0.1, 0.2, five, week)}
	second = []dispatch.Record{codexReading(2, at.Add(-time.Minute), "plan", "gpt-other", 0.5, 0.2, five, week, at.Add(time.Hour))}
	if ok, why := rule.admit(ctx, dispatch.TaskSpec{Class: "codex", Priority: 90}, nil); ok || !strings.Contains(why, "on Codex's plan, the plan's limit (five_hour) is reached until") {
		t.Errorf("a Codex task of any priority while the plan refuses: %v %q", ok, why)
	}
	if ok, why := rule.admit(ctx, low("job"), nil); !ok {
		t.Errorf("Codex's refusal holds a first-provider task: %s", why)
	}
	// A class with no ladder (an agent whose entry names one model): the
	// plan's refusal holds it all the same.
	noLadder := b
	noLadder.Models = nil
	if ok, _ := noLadder.admit(ctx, dispatch.TaskSpec{Class: "codex", Priority: 90}, nil); ok {
		t.Error("a Codex task whose class has no ladder is admitted while the plan refuses")
	}
}

// TestR7M8CodexReadingsAreReadOnceInAWhile: the queue's hold and the
// admission rule read the second provider's readings once in a while,
// not at each item.
func TestR7M8CodexReadingsAreReadOnceInAWhile(t *testing.T) {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reads := 0
	c := &cachedRecords{Every: 10 * time.Second, Now: func() time.Time { return at },
		Read: func(context.Context) ([]dispatch.Record, error) { reads++; return nil, nil }}
	for i := 0; i < 5; i++ {
		_, _ = c.Get(context.Background())
	}
	at = at.Add(11 * time.Second)
	_, _ = c.Get(context.Background())
	if reads != 2 {
		t.Errorf("read %d times, want 2", reads)
	}
}

// TestR7M8ThePlanOfEachProvider: dispatcher plan reckons Codex's account
// on its own readings, beside the first provider's and choosing nothing
// for it; the priorities divide its room too.
func TestR7M8ThePlanOfEachProvider(t *testing.T) {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	five, week := at.Add(3*time.Hour), at.Add(84*time.Hour)
	first := []dispatch.Record{firstReading(1, at.Add(-time.Minute), "claude-haiku-5-5", 0.2, 0.3, five, week)}
	codex := []dispatch.Record{
		codexReading(2, at.Add(-2*time.Hour), "old-label", "", 0.9, 0.9, five, week, time.Time{}),
		codexReading(3, at.Add(-time.Minute), "", "gpt-5.6-luna", 0.1, 0.4, five, week, time.Time{}),
	}
	p := planOf(first, nil, at, defaultPlan())
	p.Providers = append(p.Providers, secondPlanOf(codex, at, defaultPlan(), true))
	if len(p.Accounts) != 1 || p.Accounts[0].Week.Used != 0.3 {
		t.Fatalf("the first provider's plan: %+v", p.Accounts)
	}
	pp := p.Providers[0]
	if len(pp.Accounts) != 1 || pp.Accounts[0].Name != "codex" || !pp.Accounts[0].Held || pp.Accounts[0].Week.Used != 0.4 || len(pp.Blocks) == 0 {
		t.Fatalf("Codex's plan (an account with no label, the latest's alone): %+v", pp)
	}
	p.divide(budget.View{Streams: []budget.Stream{{Priority: budget.Priority{Name: "work"}, Part: 0.5}}})
	if w := p.Shares[0].Windows["codex:codex"]; w <= 0 || w != 0.5*pp.Accounts[0].Windows {
		t.Errorf("Codex's room divided: %v of %v", w, pp.Accounts[0].Windows)
	}
	text := strings.Join(planLines(p), "\n")
	for _, want := range []string{"the plan of Codex's plan (its own windows", "account codex (held by the proxy, read 12-15 11:59): five-hour 10%", "seven-day 40%", "on Codex's plan (account codex)"} {
		if !strings.Contains(text, want) {
			t.Errorf("the plan does not say %q:\n%s", want, text)
		}
	}
	// Codex alone read: its plan is said all the same.
	p = planOf(nil, nil, at, defaultPlan())
	p.Providers = append(p.Providers, secondPlanOf(codex, at, defaultPlan(), true))
	if text := strings.Join(planLines(p), "\n"); !strings.Contains(text, "no usage has been read yet") || !strings.Contains(text, "seven-day 40%") {
		t.Errorf("with Codex alone read:\n%s", text)
	}
}

// TestR7M8LimitsPerProvider: the price of a point of Codex's windows is
// measured on Codex's readings and use alone, priced as its provider's
// models, and recorded under its provider; the first provider's prices
// are as they would be without it.
func TestR7M8LimitsPerProvider(t *testing.T) {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	five, week := at.Add(4*time.Hour), at.Add(84*time.Hour)
	var l limitsLog
	use := func(seq int64, t0 time.Time, provider, account string, in int64) dispatch.Record {
		data, _ := json.Marshal(meter.Record{Agent: "worker", Model: "gpt-5.6-luna", Provider: provider, Account: account, Requests: 1,
			Tokens: map[string]int64{"input_tokens": in}, From: t0, To: t0.Add(time.Minute)})
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: meter.TypeModelUsage, Time: t0, Data: data}}
	}
	seq := int64(0)
	for i := 0; i < 8; i++ {
		t0 := at.Add(time.Duration(i-8) * 15 * time.Minute)
		seq++
		l.secondReadings = append(l.secondReadings, codexReading(seq, t0, "plan", "", 0.1+0.05*float64(i), 0.1+0.01*float64(i), five, week, time.Time{}))
		seq++
		l.secondUsage = append(l.secondUsage, use(seq, t0.Add(time.Minute), meter.ProviderCodex, "plan", 2_000_000))
	}
	cfg := limitsConfig{}
	rates, _, _ := limitsOf(l, at, cfg)
	var five5 *struct{ per float64 }
	for _, r := range rates {
		if r.Provider != meter.ProviderCodex || r.Account != "plan" {
			t.Errorf("a rate not of Codex's account: %+v", r)
		}
		if r.Window == "five_hour" && r.PerPoint > 0 {
			five5 = &struct{ per float64 }{r.PerPoint}
		}
	}
	if five5 == nil {
		t.Fatalf("no price of Codex's five-hour window: %+v", rates)
	}
	if !strings.HasPrefix(strings.TrimSpace(rates[0].Line()), "codex account plan ") {
		t.Errorf("a Codex rate's line: %s", rates[0].Line())
	}
	// Recorded under its provider: the same window of a first-provider
	// account of the same name is another price.
	var w limitsWatch
	evs := w.events(append(rates, limitsRate("plan", "five_hour")), nil, nil, at)
	ids := map[string]bool{}
	for _, e := range evs {
		ids[e.ID[:strings.LastIndex(e.ID, "/")]] = true
	}
	if len(evs) != len(rates)+1 || len(ids) != len(evs) {
		t.Errorf("each provider's price is recorded apart: %d events of %d rates", len(evs), len(rates)+1)
	}
	// The first provider's estimate reads none of it.
	l2 := limitsLog{}
	r1, _, _ := limitsOf(l2, at, cfg)
	if len(r1) != 0 {
		t.Errorf("the first provider's prices with no first-provider records: %+v", r1)
	}
}

func limitsRate(account, window string) limits.Rate {
	return limits.Rate{Account: account, Window: window, PerPoint: 1, Confidence: "low"}
}

// TestR7M8TheReadingAsksCodexsPlan: dispatcher reading --codex asks the
// plan's usage path through the proxy and says the windows it answered;
// an answer with none, or a refusal, fails.
func TestR7M8TheReadingAsksCodexsPlan(t *testing.T) {
	var asked string
	answer := `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":12,"limit_window_seconds":18000,"reset_at":1765000000},"secondary_window":{"used_percent":40,"limit_window_seconds":604800,"reset_at":1765500000}}}`
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.Path
		w.WriteHeader(code)
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := readCodex(context.Background(), srv.Client(), srv.URL+meter.CodexUsagePath, &out); err != nil {
		t.Fatal(err)
	}
	if asked != "GET /backend-api/wham/usage" || !strings.Contains(out.String(), "five_hour 12% (resets 2025-12-06 05:46 UTC), seven_day 40%") {
		t.Errorf("asked %q, said %q", asked, out.String())
	}
	answer = `{}`
	if err := readCodex(context.Background(), srv.Client(), srv.URL+meter.CodexUsagePath, &out); err == nil || !strings.Contains(err.Error(), "no window") {
		t.Errorf("an answer with no window: %v", err)
	}
	code, answer = 403, `{"error":{"code":"inference_hook_denied","message":"the plan's standing is the reading job's to ask"}}`
	if err := readCodex(context.Background(), srv.Client(), srv.URL+meter.CodexUsagePath, &out); err == nil || !strings.Contains(err.Error(), "reading job's to ask") {
		t.Errorf("a refusal: %v", err)
	}
}

// The queue waits when ahead of pace. Assignment still draws at the
// configured share on both providers until a refusal or ceiling.
func TestR7SplitRoom(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	five, week := at.Add(3*time.Hour), at.Add(84*time.Hour)
	tiers := modeltier.Set{"hard": {Model: "strong", Split: &modeltier.Split{Tier: "other", Share: .5}}, "other": {Model: "gpt-example", Harness: "codex"}}
	first := meter.Logged{Held: "a", Accounts: map[string]meter.LoggedAccount{"a": {Stood: meter.Stood{At: at, FiveHour: meter.Window{Utilization: .2, ResetsAt: five.Unix()}, SevenDay: meter.Window{Utilization: .6, ResetsAt: week.Unix()}}}}}
	var second []dispatch.Record
	secondRead := func(context.Context) ([]dispatch.Record, error) { return second, nil }
	var refusal time.Time
	refused := func(context.Context) (time.Time, error) { return refusal, nil }
	holds := func(p paceConfig) *queueRunner {
		return providerHolds(tiers, func(context.Context, string) ([]dispatch.Record, error) { return nil, nil }, func(context.Context) (meter.Logged, error) { return first, nil }, secondRead, p, .85, func() time.Time { return at })
	}
	room := holds(paceConfig{})
	paced := holds(paceConfig{target: .95, soon: time.Hour})
	own, away := 0, 0
	r := modeltier.Router{Tiers: tiers, Entry: func(context.Context, string) (map[string]string, error) {
		return map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions"}, nil
	},
		Held:   func(ctx context.Context, n string) (bool, string) { return room.splitHeld(ctx, n, refused, secondRead) },
		Counts: func(context.Context, string, string, int) (int, int, error) { return own, away, nil }}
	if held, _ := paced.held(ctx, budget.Item{Tier: "hard", Model: "strong"}); !held {
		t.Fatal("queue no longer paces")
	}
	for range 20 {
		c, release, err := r.Choose(ctx, "worker", "hard", "", harness.TaskSession, "")
		release()
		if err != nil || c == nil || c.Why != "share" {
			t.Fatal(c, err)
		}
		if c.Answered == "other" {
			away++
		} else {
			own++
		}
	}
	if away != 10 {
		t.Fatalf("paced week: %d of 20 went away", away)
	}
	check := func(want string) {
		t.Helper()
		held, why := r.Held(ctx, "other")
		if held != (want != "") || !strings.Contains(why, want) {
			t.Fatalf("held %v (%s), want %q", held, why, want)
		}
	}
	second = []dispatch.Record{codexReading(1, at, "plan", "", .2, .7, five, week, time.Time{})}
	check("")
	refusal = at
	check("sign-in")
	if held, _ := r.Held(ctx, "hard"); held {
		t.Fatal("Codex sign-in held first provider")
	}
	// A fresh successful turn after the meter restarted.
	rd := meter.Reading{Seen: at.Add(time.Minute), Model: "gpt-example", Code: 200, Provider: meter.ProviderCodex}
	data, _ := json.Marshal(rd)
	second = append(second, dispatch.Record{Event: dispatch.Event{Data: data}})
	check("")
	refusal = time.Time{}
	second = []dispatch.Record{codexReading(2, at, "plan", "", .9, .2, five, week, time.Time{})}
	check("ceiling")
	second = []dispatch.Record{codexReading(3, at, "plan", "", .2, .2, five, week, five)}
	check("limit")
}
