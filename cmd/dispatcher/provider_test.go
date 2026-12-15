package main

import (
	"encoding/json"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/meter"
)

// TestR10M8FirstProviderPlans: a reading and a record of use of the second
// provider (ADR 0148, decision 3) move nothing of what plans for the
// first: the plan, the limits' inputs and the standing read the same with
// them in the log as without (each provider is planned on its own: slice
// C6, plan_codex_test.go).
func TestR10M8FirstProviderPlans(t *testing.T) {
	now := time.Now()
	reading := func(seq int64, provider string, used float64) dispatch.Record {
		rd := meter.Reading{Model: "m", Seen: now, Provider: provider, Info: meter.LimitInfo{Status: "allowed",
			Windows: map[string]meter.Window{"five_hour": {Utilization: used, ResetsAt: now.Add(time.Hour).Unix()}, "seven_day": {Utilization: used, ResetsAt: now.Add(48 * time.Hour).Unix()}}}}
		if provider == "" {
			rd.Model = "claude-haiku-5-5"
		}
		data, _ := json.Marshal(rd)
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Time: now, Data: data}}
	}
	first := []dispatch.Record{reading(1, "", 0.2)}
	both := []dispatch.Record{reading(1, "", 0.2), reading(2, meter.ProviderCodex, 0.99)}
	got := firstProvider(both)
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("firstProvider kept %d records", len(got))
	}
	a, _ := json.Marshal(planOf(first, nil, now, defaultPlan()))
	b, _ := json.Marshal(planOf(firstProvider(both), nil, now, defaultPlan()))
	if string(a) != string(b) {
		t.Errorf("the plan changed with the second provider's reading:\n%s\n%s", a, b)
	}
	use, _ := json.Marshal(meter.Record{Agent: "a", Model: "gpt-5.5", Provider: meter.ProviderCodex, Account: "plan", Requests: 1, Tokens: map[string]int64{"input_tokens": 9}, From: now, To: now})
	l := limitsLog{readings: firstProvider(both), usage: firstProvider([]dispatch.Record{{Seq: 3, Event: dispatch.Event{Type: meter.TypeModelUsage, Time: now, Data: use}}})}
	if len(l.usage) != 0 || len(l.readings) != 1 {
		t.Errorf("the limits read the second provider's records: %d readings, %d use", len(l.readings), len(l.usage))
	}
}
