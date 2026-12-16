package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
// answer or fails of its own; a refusal is not, nor what would fail the
// same way again; a service away longer than the run waits is still the
// run's failure; and a message's run recording its use asks once, as
// before. An event sent again carries the same id, which the dispatcher
// keeps once (dispatchtest's R2_Duplicates holds the store to that).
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
	const stated = "Published today's issue and told the owner."

	// What the services do, under mu: memory's /v1/runs drops the
	// connection with no answer, then answers 503, while memoryAway is
	// more than 1 and 1; memoryRefuses answers it 403. The dispatcher
	// drops the connection while dispatcherAway, answers 503 while
	// dispatcherFails, and keeps each event once by its id, counting each
	// sending; cutAfterStoring drops the connection after keeping the
	// next one (its answer lost).
	var mu sync.Mutex
	var memoryAway, dispatcherAway, dispatcherFails int
	var memoryRefuses, cutAfterStoring bool
	kept, sent := map[string]api.EmitRequest{}, map[string]int{}
	set := func(f func()) { mu.Lock(); defer mu.Unlock(); f() }

	real, _ := url.Parse(dreamer.env["CMEM_URL"])
	forward := httputil.NewSingleHostReverseProxy(real)
	memory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		away, refuses := 0, memoryRefuses
		if r.URL.Path == "/v1/runs" && memoryAway > 0 {
			away = memoryAway
			memoryAway--
		}
		mu.Unlock()
		switch {
		case r.URL.Path == "/v1/runs" && refuses:
			http.Error(w, `{"error":"not yours"}`, http.StatusForbidden)
		case away > 1:
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		case away == 1:
			http.Error(w, `{"error":"starting"}`, http.StatusServiceUnavailable)
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	defer memory.Close()
	dreamer.env["CMEM_URL"] = memory.URL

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
		if dispatcherFails > 0 {
			dispatcherFails--
			http.Error(w, `{"error":"its database is away"}`, http.StatusServiceUnavailable)
			return
		}
		var e api.EmitRequest
		json.NewDecoder(r.Body).Decode(&e)
		sent[e.ID]++
		if _, ok := kept[e.ID]; !ok {
			kept[e.ID] = e
		}
		if cutAfterStoring {
			cutAfterStoring = false
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		w.Write([]byte(`{"id":"x"}`))
	}))
	defer dispatcher.Close()
	dreamer.env["DISPATCHER_URL"], dreamer.env["DISPATCHER_TOKEN"] = dispatcher.URL, "agent-token"

	// The clock moves by the pauses alone.
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var waits []time.Duration
	defer func(real func(*command, time.Duration), clock func() time.Time) { pause, serviceNow = real, clock }(pause, serviceNow)
	serviceNow = func() time.Time { return now }
	pause = func(_ *command, d time.Duration) { waits = append(waits, d); now = now.Add(d) }
	total := func() (d time.Duration) {
		for _, w := range waits {
			d += w
		}
		return d
	}
	defer func(real func(*command, string, string) attempt) { runHarness = real }(runHarness)
	runHarness = func(c *command, model, p string) attempt {
		sh := shell{t, map[string]string{"CMEM_ROUTINE_RESULT": c.resultFile}}
		sh.ok(stated+"\n\n## Questions for the owner\n- Keep the Friday issue?", "routine-result")
		return attempt{report: "Done.", cost: 1}
	}
	reset := func() {
		waits = nil
		set(func() { kept, sent = map[string]api.EmitRequest{}, map[string]int{} })
	}

	// Both restart as the routine ends (memory: no answer twice, then its
	// own failure; the dispatcher: no answer, then its own failure, then
	// the usage kept with its answer lost): it is done, its result the one
	// it stated, each record kept once.
	set(func() { memoryAway, dispatcherAway, dispatcherFails, cutAfterStoring = 3, 1, 1, true })
	out := dreamer.ok("", "routine", "--models", "small", file)
	if got := left(); !strings.HasPrefix(got, stated) || strings.Contains(got, "did not finish") {
		t.Errorf("the result left: %q", got)
	}
	expectContains(t, out, "the memory service did not answer", "the dispatcher did not answer", "Done in 1 attempt(s)", "Usage recorded")
	if strings.Contains(out, "Not finished") {
		t.Errorf("told unfinished: %s", out)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second}
	if len(waits) != len(want) || !slices.Equal(waits, want) {
		t.Errorf("the waits: %v, want %v", waits, want)
	}
	mu.Lock()
	var usage runUsage
	var usageID string
	for id, e := range kept {
		if strings.HasPrefix(id, "run.usage/assistant/newsletter/") {
			usageID = id
			json.Unmarshal(e.Data, &usage)
		}
	}
	// The usage was sent twice (its first answer lost), the same event.
	if len(kept) != 2 || sent[usageID] != 2 || usage.Outcome != "done" || usage.Error != "" {
		t.Errorf("the dispatcher's events: kept %d, sent %v, usage %+v", len(kept), sent, usage)
	}
	mu.Unlock()

	// A refusal, of either, is not asked again: the dispatcher's is a
	// line, memory's the run's failure.
	reset()
	dreamer.env["DISPATCHER_TOKEN"] = "wrong"
	_, errs, code := dreamer.run("", "routine", "--models", "small", file)
	if code != 0 || len(waits) != 0 || !strings.Contains(errs, "usage is not recorded") {
		t.Errorf("the dispatcher's refusal: exit %d, waits %v, %q", code, waits, errs)
	}
	dreamer.env["DISPATCHER_TOKEN"] = "agent-token"
	set(func() { memoryRefuses = true })
	_, _, code = dreamer.run("", "routine", "--models", "small", file)
	if code == 0 || len(waits) != 0 || !strings.Contains(left(), "The run did not finish: not yours") {
		t.Errorf("memory's refusal: exit %d, waits %v, report %q", code, waits, left())
	}
	set(func() { memoryRefuses = false })

	// What would fail the same way again is not asked again: a
	// dispatcher's address with no scheme.
	reset()
	dreamer.env["DISPATCHER_URL"] = strings.TrimPrefix(dispatcher.URL, "http://")
	if _, errs, code = dreamer.run("", "routine", "--models", "small", file); code != 0 || len(waits) != 0 || !strings.Contains(errs, "usage is not recorded") {
		t.Errorf("an address with no scheme: exit %d, waits %v, %q", code, waits, errs)
	}
	dreamer.env["DISPATCHER_URL"] = dispatcher.URL

	// The memory service away for longer than the run waits: not
	// finished, said why; the waits, and the records' after them with the
	// dispatcher away too, within the bound from the first that failed.
	reset()
	gone := httptest.NewServer(http.NotFoundHandler())
	dreamer.env["CMEM_URL"] = gone.URL
	gone.Close()
	set(func() { dispatcherAway = 1000 })
	_, errs, code = dreamer.run("", "routine", "--models", "small", file)
	if code == 0 || !strings.Contains(left(), "The run did not finish: cannot reach the memory service") || !strings.HasPrefix(left(), stated) {
		t.Errorf("memory away for good: exit %d, report %q", code, left())
	}
	if d := total(); d > serviceRetry || d < serviceRetry-time.Minute {
		t.Errorf("waited %s in all (%v), for a bound of %s", d, waits, serviceRetry)
	}
	mu.Lock()
	if len(kept) != 0 || !strings.Contains(errs, "usage is not recorded") {
		t.Errorf("the records past the wait: %d kept, %q", len(kept), errs)
	}
	mu.Unlock()
	dreamer.env["CMEM_URL"] = memory.URL

	// A message's run recording its use (not a routine's) asks once.
	reset()
	set(func() { dispatcherAway = 1 })
	var o, e bytes.Buffer
	c := &command{ctx: context.Background(), getenv: func(k string) string { return dreamer.env[k] }, stdout: &o, stderr: &e}
	c.emitUsage(runUsage{Agent: "assistant", Routine: "message", Started: time.Now(), Tokens: map[string]int64{}})
	if len(waits) != 0 || !strings.Contains(e.String(), "usage is not recorded") {
		t.Errorf("a message's run: waits %v, %q", waits, e.String())
	}
	set(func() { dispatcherAway = 0 })
}
