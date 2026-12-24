package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
)

// rd is a reading of a model, refused until a time where until is not zero.
func rd(model, limit string, until time.Time, source string) dispatch.Record {
	data := fmt.Sprintf(`{"model":%q,"rate_limit_info":{"status":"allowed"}}`, model)
	if !until.IsZero() {
		data = fmt.Sprintf(`{"model":%q,"rate_limit_info":{"status":"rejected","rateLimitType":%q,"resetsAt":%d}}`, model, limit, until.Unix())
	}
	return dispatch.Record{Event: dispatch.Event{Source: source, Data: []byte(data)}}
}

// M8 (ADR 0148, decision 12, slice C8): an account refuses a model by its
// latest reading of it, or by a refusal of a window every model shares that
// no answer came after; a refusal past its time, or answered on extra
// usage, refuses nothing.
func TestM8AAnAccountRefusesAModelByItsReadings(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	later := now.Add(3 * time.Hour)
	for _, c := range []struct {
		name string
		rs   []dispatch.Record
		want bool
	}{
		{"nothing read", nil, false},
		{"its own week", []dispatch.Record{rd("opus", "", time.Time{}, "usage"), rd("opus", "seven_day_opus", later, "usage")}, true},
		{"its own week, then an answer of it", []dispatch.Record{rd("opus", "seven_day_opus", later, "usage"), rd("opus", "", time.Time{}, "usage")}, false},
		{"another model's own week", []dispatch.Record{rd("haiku", "seven_day_haiku", later, "usage")}, false},
		{"a shared window refused on another model", []dispatch.Record{rd("opus", "", time.Time{}, "usage"), rd("haiku", "five_hour", later, "usage")}, true},
		{"a shared window refused, then another model answered", []dispatch.Record{rd("haiku", "five_hour", later, "usage"), rd("sonnet", "", time.Time{}, "usage")}, false},
		{"a refusal past its time", []dispatch.Record{rd("opus", "seven_day_opus", now.Add(-time.Minute), "usage")}, false},
		{"a shared window refused, then another model refused with no time", []dispatch.Record{rd("haiku", "five_hour", later, "usage"), {Event: dispatch.Event{Source: "usage", Data: []byte(`{"model":"sonnet","rate_limit_info":{"status":"rejected"}}`)}}}, true},
		{"a dated name of the model", []dispatch.Record{rd("opus-20261201", "seven_day_opus", later, "usage")}, true},
	} {
		if until, _, got := refusedIn(c.rs, "opus", now); got != c.want || (got && !until.Equal(later)) {
			t.Errorf("%s: refused %v until %v, want %v", c.name, got, until, c.want)
		}
	}
}

// M8 (slice C8): a tier of the first provider is refused while every
// account the log knows refuses its model, until the earliest reset; one
// account that answers, or has no reading, refuses nothing. A Codex tier
// is refused by its plan's latest reading.
func TestM8ATiersProviderRefusesOnEveryAccount(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	set := modeltier.Set{"work": {Model: "opus", Harness: "claude", Else: "work-codex"}, "work-codex": {Model: "gpt", Harness: "codex"}}
	byAccount := map[string][]dispatch.Record{}
	var placeable []string
	accounts := func(context.Context) (meter.Logged, error) {
		l := meter.Logged{Accounts: map[string]meter.LoggedAccount{}, Placeable: placeable}
		for n := range byAccount {
			if n != "" {
				l.Accounts[n] = meter.LoggedAccount{}
			}
		}
		return l, nil
	}
	readingsOn := func(_ context.Context, n string) ([]dispatch.Record, error) { return byAccount[n], nil }
	var second []dispatch.Record
	refuses := tierRefusal(set, firstRefusal(accounts, readingsOn, func() time.Time { return now }),
		secondRefusal(func(context.Context) ([]dispatch.Record, error) { return second, nil }, func() time.Time { return now }))
	ctx := context.Background()

	byAccount[""] = []dispatch.Record{rd("opus", "seven_day_opus", now.Add(time.Hour), "usage")}
	if x, ok := refuses(ctx, "work"); !ok || !x.Until.Equal(now.Add(time.Hour)) || !strings.Contains(x.Why, "refuses opus on every account (seven_day_opus until 2026-12-15 13:00 UTC)") {
		t.Fatalf("one account refusing: %v %+v", ok, x)
	}
	byAccount = map[string][]dispatch.Record{
		"first":  {rd("opus", "seven_day_opus", now.Add(2*time.Hour), "usage")},
		"second": {rd("opus", "", time.Time{}, "usage")},
	}
	if _, ok := refuses(ctx, "work"); ok {
		t.Fatal("refused while one account answers")
	}
	byAccount["second"] = nil
	if _, ok := refuses(ctx, "work"); ok {
		t.Fatal("refused while one account has no reading")
	}
	// An account the log does not know, that the bindings may place work
	// on, answers (review R1).
	delete(byAccount, "second")
	placeable = []string{"first", "third"}
	if _, ok := refuses(ctx, "work"); ok {
		t.Fatal("refused while an account the bindings may place work on has no reading")
	}
	placeable = nil
	byAccount["second"] = []dispatch.Record{rd("haiku", "seven_day", now.Add(time.Hour), "usage")}
	if x, ok := refuses(ctx, "work"); !ok || !x.Until.Equal(now.Add(time.Hour)) || !strings.Contains(x.Why, "account first: seven_day_opus until") || !strings.Contains(x.Why, "account second: seven_day until") {
		t.Fatalf("every account refusing: %v %+v", ok, x)
	}
	if _, ok := refuses(ctx, "work-codex"); ok {
		t.Fatal("Codex refused with no reading")
	}
	second = []dispatch.Record{{Event: dispatch.Event{Data: []byte(fmt.Sprintf(`{"provider":"codex","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":%d}}`, now.Add(time.Hour).Unix()))}}}
	if x, ok := refuses(ctx, "work-codex"); !ok || !strings.Contains(x.Why, "Codex's plan refuses (five_hour)") {
		t.Fatalf("Codex's plan refusing: %v %+v", ok, x)
	}
	if _, ok := refuses(ctx, "nope"); ok {
		t.Fatal("no tier refused")
	}
}

// M8 (slice C8, its trial): an account's readings for the rule are every
// reading that names it, those taken before the meter moved its hold to it
// too, and for the account held, those that name none since it was held
// (where the log's readings name no account).
func TestM8AnAccountsReadingsOutliveAChangeOfHold(t *testing.T) {
	rec := func(seq int64, account string) dispatch.Record {
		data := `{"model":"opus"}`
		if account != "" {
			data = `{"model":"opus","account":"` + account + `"}`
		}
		return dispatch.Record{Event: dispatch.Event{Type: TypeUsageObserved, Data: []byte(data)}, Seq: seq}
	}
	rs := []dispatch.Record{rec(1, "second"), rec(2, "first"), rec(4, "first"), rec(5, ""), rec(6, "second")}
	changed := []dispatch.Record{{Event: dispatch.Event{Type: TypeModelAccount, Subject: "second"}, Seq: 3}}
	seqs := func(rs []dispatch.Record) (out []int64) {
		for _, r := range rs {
			out = append(out, r.Seq)
		}
		return out
	}
	if got := seqs(ruleReadings(rs, changed, "second")); !slices.Equal(got, []int64{1, 6}) {
		t.Errorf("the held account's readings: %v", got)
	}
	// A meter's readings that name no account are the held one's since.
	if got := seqs(ruleReadings([]dispatch.Record{rec(1, ""), rec(4, "")}, changed, "second")); !slices.Equal(got, []int64{4}) {
		t.Errorf("the held account's readings that name none: %v", got)
	}
	if got := seqs(ruleReadings(rs, changed, "first")); !slices.Equal(got, []int64{2, 4}) {
		t.Errorf("an account not held: %v", got)
	}
	if got := seqs(ruleReadings(rs, nil, "second")); !slices.Equal(got, []int64{1, 6}) {
		t.Errorf("no change of hold: %v", got)
	}
	// No change of hold, and readings that name no account: no account's,
	// so that none of them makes an account that answers refuse.
	if got := seqs(ruleReadings([]dispatch.Record{rec(1, ""), rec(4, "")}, nil, "second")); len(got) != 0 {
		t.Errorf("no change of hold, readings that name none: %v", got)
	}
}

// M8 (slice C8, its trial): the meter's probe of an account it does not
// hold says its answer's status, so that an account refused (429) refuses
// for the rule, and one answered past its limit (2xx) is on extra usage.
func TestM8AProbeOfAnAccountSaysItsStatus(t *testing.T) {
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	li := meter.LimitInfo{Status: "rejected", ResetsAt: now.Add(time.Hour).Unix(), RateLimitType: "seven_day_haiku"}
	record := func(code int) []dispatch.Record {
		data, err := json.Marshal(probeReading("claude-haiku-5-5", "second", li, code, now))
		if err != nil {
			t.Fatal(err)
		}
		return []dispatch.Record{{Event: dispatch.Event{Type: TypeUsageObserved, Source: "meter/proxy", Data: data}}}
	}
	if until, _, refused := refusedIn(record(429), "claude-haiku-5-5", now); !refused || !until.Equal(now.Add(time.Hour)) {
		t.Errorf("a probe refused (429) does not refuse: %v %v", refused, until)
	}
	if _, _, refused := refusedIn(record(200), "claude-haiku-5-5", now); refused {
		t.Error("a probe answered past its limit (200) refuses")
	}
}

func TestM8SessionAdmissionFollowsHarness(t *testing.T) {
	rec := &records.Service{Store: records.NewMemory()}
	w := &sessionRunning{}
	w.records.Store(rec)
	for _, kind := range []string{"claude", "codex", ""} {
		err := rec.Store.Update(t.Context(), func(tx records.Tx) error {
			return tx.PutSession(records.Session{ID: "s", Profile: records.Profile{TierAsked: "work", HarnessName: kind}})
		})
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]any{"env": map[string]string{runner.EnvSession: "s"}})
		p, ok := sessionProvider(t.Context(), w, dispatch.TaskSpec{Payload: payload})
		if !ok || (p == meter.ProviderCodex) != (kind == "codex") {
			t.Fatal(kind, p, ok)
		}
	}
	if _, ok := sessionProvider(t.Context(), w, dispatch.TaskSpec{}); ok {
		t.Fatal("non-session admission ignored the class")
	}
}
