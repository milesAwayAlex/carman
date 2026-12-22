package main

import (
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/improve"
	"carman/internal/dispatch/message"
)

// The harness's records (ADR new-harness-vetting) are what its state is
// read from after a restart: kept as long as the log is, as the list of
// improvements is.
func TestR1_TheHarnessRecordsAreKeptFromRetention(t *testing.T) {
	by := retentionByType(time.Hour)
	for _, typ := range append(append([]string{}, harnessvet.Types...), improve.Types...) {
		if d, ok := by[typ]; !ok || d != 0 {
			t.Errorf("%s is kept %v (said: %v)", typ, d, ok)
		}
	}
	for _, typ := range append([]string{"message.task"}, message.Types...) {
		if by[typ] != time.Hour {
			t.Errorf("%s is kept %v", typ, by[typ])
		}
	}
}

// A candidate the owner went back from is said to be set aside, not
// promoted beside another version promoted.
func TestR10_HarnessShowSaysASetAsideVersion(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	back := harnessvet.Decision{Build: harnessvet.Build{Version: "2.1.356"}, By: harnessvet.ByOwner, Why: "a regression", At: at}
	x := harnessvet.Build{Version: "2.1.360", Base: "sha256:" + strings.Repeat("ab", 32)}
	v := api.HarnessView{Promoted: "2.1.356"}
	v.State.Promoted = &back
	v.Asides = []harnessvet.Aside{{Version: x.Version, Bases: []string{x.Base}, For: "2.1.356", Why: "a regression", At: at}}
	v.Candidate = &harnessvet.CandidateState{Candidate: harnessvet.Candidate{Build: x, Key: x.Key()}, State: harnessvet.SetAside, Decision: &back}
	got := strings.Join(harnessLines(v), "\n")
	if !strings.Contains(got, "set aside by the owner") || !strings.Contains(got, "on promoting 2.1.356: a regression") || strings.Count(got, "2.1.360") != 1 {
		t.Fatal(got)
	}
	// With another candidate since, it is still said.
	v.Candidate = &harnessvet.CandidateState{Candidate: harnessvet.Candidate{Build: harnessvet.Build{Version: "2.1.361", Base: x.Base}, At: at}, State: harnessvet.Vetting}
	if got := strings.Join(harnessLines(v), "\n"); !strings.Contains(got, "2.1.360 set aside by the owner") || !strings.Contains(got, "candidate 2.1.361") {
		t.Fatal(got)
	}
}
