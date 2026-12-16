package main

import (
	"context"
	"strings"
	"testing"
)

// M8, ADR 0148 and ADR new-parity-check-models: the comparison of the
// stand-in with the API asks the model it is told, and names none of its
// own. A name written here was refused by the meter for trials once the
// installation's list moved on (gpt-5.6-luna, 2026-12-16); the check
// takes the first model of the harness's provider the meter allows.
func TestM8_TheComparisonAsksOnlyAModelItIsTold(t *testing.T) {
	for _, harness := range []string{"claude", "codex"} {
		flags := map[string][]string{"api": {"http://127.0.0.1:9"}, "stand-in": {"http://127.0.0.1:9"}, "harness": {harness}}
		err := standInCompare(context.Background(), flags)
		if err == nil || !strings.Contains(err.Error(), "--model M") || !strings.Contains(err.Error(), "allowance") {
			t.Fatalf("%s: a comparison with no model said %v, not that it needs one the door allows", harness, err)
		}
	}
}
