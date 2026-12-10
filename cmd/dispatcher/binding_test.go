package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

func recordOf(typ string, at time.Time, v any) api.Record {
	b, _ := json.Marshal(v)
	return api.Record{Event: dispatch.Event{Type: typ, Time: at, Data: b}}
}

// TestR10TheLogsRefusalsThroughTheRule: `dispatcher account replay` reads
// the readings as the meter recorded them and says what each refusal
// would do to sessions bound to accounts. The two the installation's log
// holds: the five-hour window of an account refused, to nine calls of
// four models, is one rest of the account and one move a session; one
// model's own limit refused rests the account for that model alone, and
// that rest ends eight minutes on, when the account answers the model
// allowed again, not at the reset the refusal named three days later. A
// call refused for what is no window moves nothing.
func TestR10TheLogsRefusalsThroughTheRule(t *testing.T) {
	reading := func(at time.Time, account, model, info string) api.Record {
		var li meter.LimitInfo
		if err := json.Unmarshal([]byte(info), &li); err != nil {
			t.Fatal(err)
		}
		rd := meter.Reading{Model: model, Info: li, Account: account, Seen: at}
		if li.Status == "rejected" {
			rd.Refused = &meter.Refusal{Limit: li.RateLimitType}
		}
		return recordOf(TypeUsageObserved, at, rd)
	}
	const (
		five    = `{"status":"rejected","resetsAt":1796256000,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796256000,"status":"rejected"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"}}}`
		own     = `{"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","unifiedWindows":{"five_hour":{"utilization":0.21,"resetsAt":1796126400,"status":"allowed"},"seven_day":{"utilization":0.57,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796407200,"status":"rejected"}}}`
		allowed = `{"status":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.97,"resetsAt":1796256000,"status":"allowed"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"}}}`
		again   = `{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.01,"resetsAt":1796128200,"status":"allowed"},"seven_day":{"utilization":0,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0,"resetsAt":1796407200,"status":"allowed"}}}`
		other   = `{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.01,"resetsAt":1796128200,"status":"allowed"},"seven_day":{"utilization":0.57,"resetsAt":1796407200,"status":"allowed"}}}`
		overage = `{"status":"rejected","rateLimitType":"overage","unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":1796256000,"status":"allowed"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"}}}`
	)
	at := time.Date(2026, 12, 2, 20, 37, 51, 0, time.UTC)
	rs := []api.Record{
		reading(time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC), "a", "claude-fable-5-2", own),
		reading(time.Date(2026, 12, 1, 7, 33, 0, 0, time.UTC), "a", "claude-haiku-5-5", other), // another model's answer says nothing of that limit
		reading(time.Date(2026, 12, 1, 7, 35, 0, 0, time.UTC), "b", "claude-fable-5-2", again), // nor does another account's
		reading(time.Date(2026, 12, 1, 7, 37, 17, 0, time.UTC), "a", "claude-fable-5-2", again),
		reading(at.Add(-4*time.Second), "a", "claude-fable-5-2", allowed),
		reading(at, "a", "claude-fable-5-2", five),
		reading(at.Add(8*time.Second), "a", "claude-haiku-5-5", five),
		reading(at.Add(13*time.Minute), "a", "claude-opus-5-5", five),
		reading(at.Add(20*time.Minute), "b", "claude-haiku-5-5", overage),
	}
	got := strings.Join(replayLines(rs), "\n")
	for _, want := range []string{
		"the log's refused calls (5 readings)",
		"2026-12-01 07:29:46: account a refused claude-fable-5-2 for its own limit (seven_day_overage_included): it rests for that model until 12-01 07:37:17 UTC, when its own answer showed the limit allowed again (the refusal named 12-04 18:00 UTC)",
		"2026-12-02 20:37:51 to 20:50:51, 3 refusals: account a refused for five_hour (asked on claude-fable-5-2, claude-haiku-5-5, claude-opus-5-5): it rests until 12-03 00:00 UTC. Every session bound there moves, once each",
		"1 refused calls move nothing: refused for \"overage\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if len(replayLines(rs)) != 4 {
		t.Errorf("more is said than three verdicts:\n%s", got)
	}
}

// TestR10WhatTheShadowWouldHaveDone: `dispatcher account` says the last
// day of the shadow from its records: where sessions would have been
// placed and by taking turns, what would have gone out on each account
// against what did, the moves and the prompt cache they would have cost;
// and nothing at all where there is no record of it.
func TestR10WhatTheShadowWouldHaveDone(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	if got := bindingLines(nil, nil, nil, now); got != nil {
		t.Errorf("with no record: %v", got)
	}
	would := func(at time.Time, w meter.Would) api.Record {
		w.At = at
		return recordOf(meter.TypeBindingWould, at, w)
	}
	told := []api.Record{
		would(now.Add(-30*time.Hour), meter.Would{Kind: "placed", Session: "old", To: "a", Turns: "a"}),
		would(now.Add(-3*time.Hour), meter.Would{Kind: "placed", Session: "11111111-aaaa", To: "a", Turns: "a"}),
		would(now.Add(-3*time.Hour), meter.Would{Kind: "placed", Session: "22222222-bbbb", To: "a", Turns: "b"}),
		would(now.Add(-2*time.Hour), meter.Would{Kind: "moved", Session: "11111111-aaaa", Agent: "desk", Model: "claude-fable-5-2", From: "a", To: "b", Limit: "five_hour", Until: now.Add(time.Hour).Unix(), CacheTokens: 41000}),
		would(now.Add(-time.Hour), meter.Would{Kind: "diverted", Session: "22222222-bbbb", From: "a", To: "b"}),
		would(now.Add(-time.Hour), meter.Would{Kind: "lapsed", Session: "22222222-bbbb", From: "a"}),
	}
	rows := func(rs ...meter.BoundTally) api.Record {
		return recordOf(meter.TypeBindingTally, now.Add(-time.Hour), map[string]any{"rows": rs})
	}
	tallies := []api.Record{rows(
		meter.BoundTally{Would: "a", Turns: "a", Actual: "b", Requests: 10, Tokens: map[string]int64{"input_tokens": 1000, "cache_read_input_tokens": 1_200_000, "output_tokens": 4000}},
		meter.BoundTally{Would: "b", Turns: "b", Actual: "b", Requests: 5, Tokens: map[string]int64{"cache_read_input_tokens": 500_000}},
		meter.BoundTally{Would: meter.Unbound, Actual: "b", Requests: 2, Tokens: map[string]int64{"input_tokens": 37}},
	)}
	table := []api.Record{recordOf(meter.TypeBindingTable, now.Add(-time.Minute), meter.BindingTable{At: now.Add(-time.Minute),
		Bindings: []meter.Bound{{Session: "11111111-aaaa", Account: "b", Last: now.Add(-10 * time.Minute)}, {Session: "gone", Account: "a", Last: now.Add(-2 * time.Hour)}},
		Rests:    map[string]map[string]int64{"a": {"five_hour": now.Add(time.Hour).Unix(), "own/claude-fable-5-2": now.Add(-time.Hour).Unix()}}})}
	got := strings.Join(bindingLines(told, tallies, table, now), "\n")
	for _, want := range []string{
		"sessions bound to accounts, in shadow (what would have been done; every request went out as held), the last 24 hours:",
		"bound now (as kept 11:59 UTC): b 1; resting: a for five_hour until 12-03 13:00 UTC",
		"sessions placed: a 2; plain taking turns would have placed: a 1, b 1",
		"would have gone out on: (as held) 37 tokens in 2 requests, a 1.2M tokens in 10 requests, b 500k tokens in 5 requests",
		"went out on:            b 1.7M tokens in 17 requests",
		"moves on the API's refusal: 1, which would have had 41k tokens of prompt cache written again; side requests sent elsewhere: 1; bindings lapsed: 1",
		"12-03 10:00 session 11111111 (desk, claude-fable-5-2) from a to b: five_hour refused, resting until 12-03 13:00 UTC",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// TestR10WhatLiveBindingsDid: where the bindings decide (the table as
// last kept says), `dispatcher account` says what was done, from the
// records of what was done and not from a shadow's: where things went,
// the sessions kept where they were when it began, a hold that gathered
// them, and the moves; and where the other placement rule would have put
// the sessions placed (ADR 0109).
func TestR10WhatLiveBindingsDid(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	did := func(at time.Time, w meter.Would) api.Record {
		w.At, w.Live = at, true
		return recordOf(meter.TypeBinding, at, w)
	}
	told := []api.Record{
		recordOf(meter.TypeBindingWould, now.Add(-5*time.Hour), meter.Would{Kind: "placed", Session: "shadowed", To: "b", Turns: "b", At: now.Add(-5 * time.Hour)}),
		did(now.Add(-4*time.Hour), meter.Would{Kind: "adopted", To: "b", Requests: 6}),
		did(now.Add(-3*time.Hour), meter.Would{Kind: "placed", Session: "11111111-aaaa", To: "a", Turns: "b", Rule: meter.RuleFiveHourFirst, OtherRule: meter.RuleSoonestReset, OtherTo: "b"}),
		did(now.Add(-2*time.Hour), meter.Would{Kind: "rested", From: "a", Limit: "five_hour", Until: now.Add(time.Hour).Unix()}),
		did(now.Add(-2*time.Hour), meter.Would{Kind: "moved", Session: "11111111-aaaa", Agent: "desk", Model: "claude-fable-5-2", From: "a", To: "b", Limit: "five_hour", Until: now.Add(time.Hour).Unix(), CacheTokens: 41000}),
		did(now.Add(-time.Hour), meter.Would{Kind: "held", To: "a", Requests: 4}),
	}
	tally := func(live bool, rs ...meter.BoundTally) api.Record {
		return recordOf(meter.TypeBindingTally, now.Add(-time.Hour), map[string]any{"live": live, "rows": rs})
	}
	tallies := []api.Record{
		tally(false, meter.BoundTally{Would: "b", Turns: "b", Actual: "b", Requests: 99, Tokens: map[string]int64{"input_tokens": 99_000_000}}),
		tally(true, meter.BoundTally{Would: "a", Turns: "b", Actual: "a", Requests: 10, Tokens: map[string]int64{"cache_read_input_tokens": 1_200_000}},
			meter.BoundTally{Would: meter.Unbound, Actual: "b", Requests: 2, Tokens: map[string]int64{"input_tokens": 37}}),
	}
	table := []api.Record{recordOf(meter.TypeBindingTable, now.Add(-time.Minute), meter.BindingTable{At: now.Add(-time.Minute), Live: true,
		Bindings: []meter.Bound{{Session: "11111111-aaaa", Account: "a", Last: now.Add(-10 * time.Minute)}}})}
	got := strings.Join(bindingLines(told, tallies, table, now), "\n")
	for _, want := range []string{
		"sessions bound to accounts (each session's requests go out on its account; one with no session on the account held), the last 24 hours:",
		"bound now (as kept 11:59 UTC): a 1",
		"12-03 08:00: bindings began to decide; the 6 sessions at work stayed on account b",
		"12-03 11:00: the proxy was told to hold account a; 4 sessions bound elsewhere came to it",
		"sessions placed: a 1; plain taking turns would have placed: b 1",
		"by the rule soonest-reset they would have been placed: b 1 (0 of 1 on the same account)",
		"went out on:            a 1.2M tokens in 10 requests, b 37 tokens in 2 requests",
		"moves on the API's refusal: 1, which had 41k tokens of prompt cache written again",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "would have gone out") || strings.Contains(got, "99") {
		t.Errorf("a shadow's records are said as done:\n%s", got)
	}
}

// TestR10TheOtherRuleIsSaidByRule: in the day after the placement setting
// changes, the records carry both rules as the other one; each is said on
// its own line with its own counts, not one line naming the last (ADR 0109).
func TestR10TheOtherRuleIsSaidByRule(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	placed := func(at time.Time, to, rule, other, otherTo string) api.Record {
		return recordOf(meter.TypeBindingWould, at, meter.Would{Kind: "placed", At: at, To: to, Turns: to, Rule: rule, OtherRule: other, OtherTo: otherTo})
	}
	told := []api.Record{
		placed(now.Add(-5*time.Hour), "a", meter.RuleFiveHourFirst, meter.RuleSoonestReset, "b"),
		placed(now.Add(-4*time.Hour), "a", meter.RuleFiveHourFirst, meter.RuleSoonestReset, "a"),
		placed(now.Add(-3*time.Hour), "a", meter.RuleFiveHourFirst, meter.RuleSoonestReset, "b"),
		// The owner set placement: soonest-reset.
		placed(now.Add(-2*time.Hour), "b", meter.RuleSoonestReset, meter.RuleFiveHourFirst, "a"),
	}
	got := strings.Join(bindingLines(told, nil, nil, now), "\n")
	for _, want := range []string{
		"by the rule five-hour-first they would have been placed: a 1 (0 of 1 on the same account)",
		"by the rule soonest-reset they would have been placed: a 1, b 2 (1 of 3 on the same account)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// TestR10AReadingIsOfTheAccountItNames: where sessions are bound to
// accounts the reading job's own session is placed as any other, so its
// reading may be of another account than the one held. Its record names
// no account (it sees no headers); the meter's reading of the same answer
// does. Once readings name their account, one that names none is not
// taken for the held account's: not by the plan, the pace, the queue's
// holds, nor what the meter is seeded with. Where no reading names an
// account (one credential, or no meter), they are the held account's as
// before.
func TestR10AReadingIsOfTheAccountItNames(t *testing.T) {
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	week := now.Add(100 * time.Hour)
	change := func(seq int64, at time.Time, name string) dispatch.Record {
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeModelAccount, Subject: name, Time: at}}
	}
	read := func(seq int64, at time.Time, account string, windows map[string]any) dispatch.Record {
		d := map[string]any{"model": "claude-haiku-5-5", "rate_limit_info": map[string]any{"status": "allowed", "unifiedWindows": windows}}
		if account != "" {
			d["account"] = account
		}
		b, _ := json.Marshal(d)
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Subject: "claude-haiku-5-5", Time: at, Data: b}}
	}
	ofA := map[string]any{
		"five_hour": map[string]any{"utilization": 0.9, "resetsAt": now.Add(2 * time.Hour).Unix()},
		"seven_day": map[string]any{"utilization": 0.5, "resetsAt": week.Unix()}}
	ofB := map[string]any{"seven_day": map[string]any{"utilization": 0.1, "resetsAt": week.Add(50 * time.Hour).Unix()}}
	changes := []dispatch.Record{change(1, now.Add(-10*time.Hour), "b")}
	readings := []dispatch.Record{
		read(2, now.Add(-30*time.Minute), "a", ofA),
		read(3, now.Add(-20*time.Minute), "b", ofB),
		// The reading job's own record: its session was placed on a, and it names no account.
		read(4, now.Add(-10*time.Minute), "", ofA),
	}
	l := loggedAccounts(planOf(readings, changes, now, defaultPlan()))
	b := l.Accounts["b"]
	if !b.NoFiveHour || b.FiveHour.Utilization != 0 || b.SevenDay.Utilization != 0.1 {
		t.Errorf("account b, held, has no five-hour window and its week at 10%%; by the log it stands at five-hour %.0f%% (no five-hour window: %v), week %.0f%%: the reading job's record of account a was taken for b's",
			b.FiveHour.Utilization*100, b.NoFiveHour, b.SevenDay.Utilization*100)
	}
	if a := l.Accounts["a"]; a.FiveHour.Utilization != 0.9 || a.SevenDay.Utilization != 0.5 {
		t.Errorf("account a by the log: %+v", a)
	}
	if got := sinceAccount(readings, changes); len(got) != 1 || got[0].Seq != 3 {
		t.Errorf("the readings of the account held: %d of them, the first %d", len(got), got[0].Seq)
	}
	if got := ofAccount(readings, "a"); len(got) != 1 || got[0].Seq != 2 {
		t.Errorf("the readings that say they are of a: %+v", got)
	}
	// No reading names an account: all since the change are the held one's.
	unnamed := []dispatch.Record{read(2, now.Add(-30*time.Minute), "", ofB), read(3, now.Add(-20*time.Minute), "", ofB)}
	if got := sinceAccount(unnamed, changes); len(got) != 2 {
		t.Errorf("with no account named anywhere: %d readings", len(got))
	}
	if l := loggedAccounts(planOf(unnamed, changes, now, defaultPlan())); l.Accounts["b"].SevenDay.Utilization != 0.1 {
		t.Errorf("with no account named anywhere, the plan's b: %+v", l.Accounts["b"])
	}

	// The queue's holds judge the account a run started now goes out on:
	// the one held, or the one the meter says a new session is placed on.
	logged := func(placing string) func(context.Context) (meter.Logged, error) {
		return func(context.Context) (meter.Logged, error) {
			l := loggedAccounts(planOf(readings, changes, now, defaultPlan()))
			l.Placing = placing
			return l, nil
		}
	}
	none := func(context.Context) ([]dispatch.Record, error) { return nil, nil }
	if held, why := queueHold(none, logged(""), paceConfig{target: 0.95, soon: 3 * time.Hour}, 0.85, func() time.Time { return now })(context.Background(), ""); held {
		t.Errorf("judged by the account held, which has room: held, %s", why)
	}
	if held, why := queueHold(none, logged("a"), paceConfig{target: 0.95, soon: 3 * time.Hour}, 0.85, func() time.Time { return now })(context.Background(), ""); !held || !strings.Contains(why, "account a") {
		t.Errorf("judged by the account a new session is placed on, at 90%% of its five-hour window: held %v, %s", held, why)
	}
}

// TestR10TheLogSaysWhenEachModelsOwnLimitWasRead: the usage reading reads
// some models less often than the week; what the meter is seeded with
// says when each model's own limit was read, not the week's time.
func TestR10TheLogSaysWhenEachModelsOwnLimitWasRead(t *testing.T) {
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	week := now.Add(100 * time.Hour)
	read := func(seq int64, at time.Time, model string, windows map[string]any) dispatch.Record {
		b, _ := json.Marshal(map[string]any{"model": model, "account": "b", "rate_limit_info": map[string]any{"status": "allowed", "unifiedWindows": windows}})
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Subject: model, Time: at, Data: b}}
	}
	weekOf := map[string]any{"utilization": 0.2, "resetsAt": week.Unix()}
	readings := []dispatch.Record{
		read(1, now.Add(-5*time.Hour), "claude-fable-5-2", map[string]any{"seven_day": weekOf,
			"seven_day_opus": map[string]any{"utilization": 0.96, "resetsAt": week.Unix()}}),
		read(2, now.Add(-10*time.Minute), "claude-haiku-5-5", map[string]any{"seven_day": weekOf}),
	}
	b := loggedAccounts(planOf(readings, nil, now, defaultPlan())).Accounts["b"]
	if !b.At.Equal(now.Add(-10*time.Minute)) || b.Own["claude-fable-5-2"].Utilization != 0.96 || !b.OwnAt["claude-fable-5-2"].Equal(now.Add(-5*time.Hour)) {
		t.Errorf("account b by the log: week read at %s, its own limit for Fable %+v read at %s", b.At, b.Own["claude-fable-5-2"], b.OwnAt["claude-fable-5-2"])
	}
}
