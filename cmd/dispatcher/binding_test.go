package main

import (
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
// the readings of refused calls as the meter recorded them and says what
// each would do to sessions bound to accounts. The two the installation's
// log holds: the five-hour window of an account refused, to nine calls of
// four models, is one rest of the account and one move a session; one
// model's own limit refused rests the account for that model alone.
// Readings that are no refusal are passed over, and a call refused for
// what is no window moves nothing.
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
		overage = `{"status":"rejected","rateLimitType":"overage","unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":1796256000,"status":"allowed"},"seven_day":{"utilization":0.3,"resetsAt":1796407200,"status":"allowed"}}}`
	)
	at := time.Date(2026, 12, 2, 20, 37, 51, 0, time.UTC)
	rs := []api.Record{
		reading(time.Date(2026, 12, 1, 7, 29, 46, 0, time.UTC), "a", "claude-fable-5-2", own),
		reading(at.Add(-4*time.Second), "a", "claude-fable-5-2", allowed),
		reading(at, "a", "claude-fable-5-2", five),
		reading(at.Add(8*time.Second), "a", "claude-haiku-5-5", five),
		reading(at.Add(13*time.Minute), "a", "claude-opus-5-5", five),
		reading(at.Add(20*time.Minute), "b", "claude-haiku-5-5", overage),
	}
	got := strings.Join(replayLines(rs), "\n")
	for _, want := range []string{
		"the log's refused calls (5 readings)",
		"2026-12-01 07:29:46: account a refused claude-fable-5-2 for its own limit (seven_day_overage_included): it rests for that model until 12-04 18:00 UTC",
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
// them, and the moves.
func TestR10WhatLiveBindingsDid(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	did := func(at time.Time, w meter.Would) api.Record {
		w.At, w.Live = at, true
		return recordOf(meter.TypeBinding, at, w)
	}
	told := []api.Record{
		recordOf(meter.TypeBindingWould, now.Add(-5*time.Hour), meter.Would{Kind: "placed", Session: "shadowed", To: "b", Turns: "b", At: now.Add(-5 * time.Hour)}),
		did(now.Add(-4*time.Hour), meter.Would{Kind: "adopted", To: "b", Requests: 6}),
		did(now.Add(-3*time.Hour), meter.Would{Kind: "placed", Session: "11111111-aaaa", To: "a", Turns: "b"}),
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
