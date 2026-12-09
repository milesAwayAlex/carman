package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/budget"
)

// TestR2PriorityAddNamesAnAgentAndABudget: `dispatcher priority add
// --agent A --budget 5M` sends both, and an item's line says them (ADR
// 0117); a budget of none is refused before anything is sent.
func TestR2PriorityAddNamesAnAgentAndABudget(t *testing.T) {
	var got []budget.Change
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ch budget.Change
		if r.Method != http.MethodPost || r.URL.Path != "/v1/budget/items" || json.NewDecoder(r.Body).Decode(&ch) != nil {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		got = append(got, ch)
		_ = json.NewEncoder(w).Encode(budget.Item{ID: "work-1", Priority: ch.Priority, Title: ch.Title, Agent: ch.Agent, Budget: ch.Budget, State: budget.Waiting})
	}))
	defer srv.Close()
	c := &api.Client{URL: srv.URL, Token: "o"}
	t.Setenv("DISPATCHER_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	run := func(args ...string) error {
		pos, flags, err := parse(args)
		if err != nil {
			t.Fatal(err)
		}
		return priorityCmd(context.Background(), c, pos, flags)
	}
	if err := run("add", "work", "lead", "it", "--agent", "lead", "--budget", "5M"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Agent != "lead" || got[0].Budget != 5_000_000 || got[0].Title != "lead it" {
		t.Fatalf("sent: %+v", got)
	}
	for _, bad := range []string{"0", "-1", "lots"} {
		if err := run("add", "work", "x", "--budget", bad); err == nil || !strings.Contains(err.Error(), "--budget") {
			t.Errorf("--budget %s: %v", bad, err)
		}
	}
	if len(got) != 1 {
		t.Errorf("a refused budget was sent: %+v", got[1:])
	}
	line := priorityItemLine(budget.Item{ID: "work-1", Title: "lead it", Agent: "lead", Budget: 5_000_000, State: budget.Waiting})
	if !strings.Contains(line, "(for agent lead) (budget 5.0M)") {
		t.Errorf("the item's line: %s", line)
	}
	if line := priorityItemLine(budget.Item{ID: "work-2", Title: "x", State: budget.Waiting}); strings.Contains(line, "for agent") || strings.Contains(line, "budget") {
		t.Errorf("an item that names neither: %s", line)
	}
}
