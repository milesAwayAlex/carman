package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"carman/internal/dispatch/meter"
)

// codexUsageURL is the plan's usage path at the plan's host, which the
// egress proxy hands to the meter (ADR 0148, decision 3).
const codexUsageURL = "https://chatgpt.com" + meter.CodexUsagePath

// readCodex asks the plan's standing of Codex at its usage path, through
// the egress proxy (the client's), and says what it answered: the
// reading job's part for the second provider (ADR 0148, slice C6). The
// meter answers only the reading job's pod, puts the sign-in on, cuts the
// answer to its windows and records it as usage.observed of the plan
// (provider codex, no model), so no harness, no model and no token of the
// dispatcher's is needed here. It fails where no window was answered.
func readCodex(ctx context.Context, client *http.Client, at string, out io.Writer) error {
	if at == "" {
		at = codexUsageURL
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the plan's standing of Codex: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the plan's standing of Codex: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var body struct {
		RateLimit json.RawMessage `json:"rate_limit"`
	}
	_ = json.Unmarshal(raw, &body)
	li, refusal, ok := meter.CodexUsageStanding(body.RateLimit)
	if !ok {
		return fmt.Errorf("the plan's standing of Codex said no window: %s", strings.TrimSpace(string(raw)))
	}
	var parts []string
	if refusal != nil {
		parts = append(parts, fmt.Sprintf("LIMIT REACHED (%s), until %s", refusal.Limit, time.Unix(refusal.ResetsAt, 0).UTC().Format("2006-01-02 15:04 UTC")))
	}
	for _, n := range sortedKeys(li.Windows) {
		w := li.Windows[n]
		parts = append(parts, fmt.Sprintf("%s %.0f%% (resets %s)", n, w.Utilization*100, time.Unix(w.ResetsAt, 0).UTC().Format("2006-01-02 15:04 UTC")))
	}
	fmt.Fprintf(out, "read the plan's standing of Codex, which the meter records: %s\n", strings.Join(parts, ", "))
	return nil
}
