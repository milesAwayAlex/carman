package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
)

// TestR10_ARoutineOutlastsARestartOfMemoryAndTheDispatcherAtItsEnd (R10,
// R6): a routine that did its work and stated its result is done when the
// memory service and the dispatcher restart as it ends (a deploy rolling
// them), not told as failed: its check of what memory refused, and its
// records at the dispatcher, are asked again while the service does not
// answer or fails of its own, a refusal is not, and a service away longer
// than the run waits in all is still the run's failure.
func TestR10_ARoutineOutlastsARestartOfMemoryAndTheDispatcherAtItsEnd(t *testing.T) {
	_, _, dreamer := newService(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "newsletter.md")
	os.WriteFile(file, []byte("Write and publish the newsletter."), 0o644)
	report := filepath.Join(dir, "report.md")
	dreamer.env["HOME"] = dir
	dreamer.env["CMEM_ROUTINE_REPORT"] = report
	dreamer.env["AGENT_NAME"] = "assistant"
	left := func() string { b, _ := os.ReadFile(report); return strings.TrimSpace(string(b)) }

	// The memory service, in front of which its restart is played: the
	// connection dropped with no answer, then its own failure, then back.
	real, _ := url.Parse(dreamer.env["CMEM_URL"])
	forward := httputil.NewSingleHostReverseProxy(real)
	var mu sync.Mutex
	memoryAway := 0
	memory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		away := memoryAway
		if away > 0 && r.URL.Path == "/v1/runs" {
			memoryAway--
		}
		mu.Unlock()
		switch {
		case away > 1 && r.URL.Path == "/v1/runs":
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		case away == 1 && r.URL.Path == "/v1/runs":
			http.Error(w, `{"error":"starting"}`, http.StatusServiceUnavailable)
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	defer memory.Close()
	dreamer.env["CMEM_URL"] = memory.URL

	// The dispatcher: away for its first asks, then taking each event once.
	dispatcherAway := 0
	events := map[string]api.EmitRequest{}
	dispatcher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer agent-token" {
			http.Error(w, `{"error":"no"}`, http.StatusForbidden)
			return
		}
		if dispatcherAway > 0 {
			dispatcherAway--
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		events[e.ID] = e
		w.Write([]byte(`{"id":"x"}`))
	}))
	defer dispatcher.Close()
	dreamer.env["DISPATCHER_URL"], dreamer.env["DISPATCHER_TOKEN"] = dispatcher.URL, "agent-token"

	var waits []time.Duration
	defer func(real func(*command, time.Duration)) { pause = real }(pause)
	pause = func(_ *command, d time.Duration) { waits = append(waits, d) }
	defer func(real func(*command, string, string) attempt) { runHarness = real }(runHarness)
	runHarness = func(c *command, model, p string) attempt {
		sh := shell{t, map[string]string{"CMEM_ROUTINE_RESULT": c.resultFile}}
		sh.ok("Published today's issue and told the owner.\n\n## Questions for the owner\n- Keep the Friday issue?", "routine-result")
		return attempt{report: "Done.", cost: 1}
	}
	total := func() (d time.Duration) {
		for _, w := range waits {
			d += w
		}
		return d
	}

	// Both restart as the routine ends: it is done, its result the one it
	// stated, its records given once each.
	memoryAway, dispatcherAway = 3, 2
	out := dreamer.ok("", "routine", "--models", "small", file)
	if got := left(); !strings.HasPrefix(got, "Published today's issue and told the owner.") || strings.Contains(got, "did not finish") {
		t.Errorf("the result left: %q", got)
	}
	expectContains(t, out, "the memory service did not answer", "the dispatcher did not answer", "Done in 1 attempt(s)", "Usage recorded")
	if strings.Contains(out, "Not finished") {
		t.Errorf("told unfinished: %s", out)
	}
	if len(waits) != 5 || waits[0] != 5*time.Second || waits[1] != 10*time.Second || waits[2] != 20*time.Second {
		t.Errorf("the waits: %v", waits)
	}
	var usage runUsage
	for id, e := range events {
		if strings.HasPrefix(id, "run.usage/assistant/newsletter/") {
			json.Unmarshal(e.Data, &usage)
		}
	}
	// Each once: the usage, and the report's questions.
	if len(events) != 2 || usage.Outcome != "done" || usage.Error != "" {
		t.Errorf("the dispatcher's events: %d, usage %+v", len(events), usage)
	}

	// A refusal of the dispatcher's is not asked again.
	waits, events = nil, map[string]api.EmitRequest{}
	dreamer.env["DISPATCHER_TOKEN"] = "wrong"
	_, errs, code := dreamer.run("", "routine", "--models", "small", file)
	if code != 0 || len(waits) != 0 || !strings.Contains(errs, "usage is not recorded") {
		t.Errorf("a refusal: exit %d, waits %v, %q", code, waits, errs)
	}
	dreamer.env["DISPATCHER_TOKEN"] = "agent-token"

	// The memory service away for longer than the run waits in all: not
	// finished, said why, and the waits, with the records' after it (the
	// dispatcher away too), within the bound.
	waits, events = nil, map[string]api.EmitRequest{}
	gone := httptest.NewServer(http.NotFoundHandler())
	dreamer.env["CMEM_URL"] = gone.URL
	gone.Close()
	dispatcherAway = 100
	_, errs, code = dreamer.run("", "routine", "--models", "small", file)
	if code == 0 || !strings.Contains(left(), "The run did not finish: cannot reach the memory service") ||
		!strings.HasPrefix(left(), "Published today's issue and told the owner.") {
		t.Errorf("memory away for good: exit %d, report %q", code, left())
	}
	if d := total(); d > serviceRetry || d < serviceRetry-time.Minute {
		t.Errorf("waited %s in all (%v), for a bound of %s", d, waits, serviceRetry)
	}
	if len(events) != 0 || !strings.Contains(errs, "usage is not recorded") {
		t.Errorf("the records after the wait was spent: %d events, %q", len(events), errs)
	}
	dispatcherAway = 0
}
