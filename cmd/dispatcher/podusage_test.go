package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/podusage"
)

// dispatcher usage pods|pressure|waits says what was read, for a person:
// sizes in GiB, cores, shares as percentages, waits in minutes and
// seconds, and why an owner is not known where it is not.
func TestR10_UsageIsWrittenForAPerson(t *testing.T) {
	since := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path+"?"+r.URL.RawQuery)
		var v any
		switch r.URL.Path {
		case "/v1/usage/pods":
			v = podusage.PodsReport{Since: since, Until: until, Step: 60, By: []string{"kind", "agent"}, Rows: []podusage.PodRow{
				{Group: map[string]string{"kind": "session", "agent": "lead"}, Pods: 4, Samples: 960, MemP50: 0.5 * (1 << 30), MemP95: 1.95 * (1 << 30), MemMax: 7.9 * (1 << 30), CPUP50: 0.12, CPUP95: 1.5, CPUMax: 2},
				{Group: map[string]string{"kind": "sandbox", "agent": ""}, Unknown: podusage.UnknownNoMaker, Pods: 10, Samples: 2400, MemMax: 1 << 30},
			}}
		case "/v1/usage/pressure":
			v = podusage.PressureReport{Since: since, Until: until, Step: 60, Rows: []podusage.HourRow{{Node: "node-1", Hour: since.Add(23 * time.Hour),
				Samples: 60, CPU: 5.2, CPUMax: 5.96, CPUCapacity: 6, Memory: 12 << 30, MemoryMax: 13 << 30, MemoryCapacity: 19.4 * (1 << 30),
				MemoryAvailMin: 6 << 30, CPUSome: 0.51, CPUSomeMax: 0.94, MemorySome: 0.01, MemoryFull: 0.004, MemoryFullMax: 0.04, IOSome: 0.02, Pods: 38, Sessions: 7}}}
		case "/v1/usage/waits":
			v = podusage.WaitsReport{Since: since, Until: until,
				Place:      []podusage.PlaceRow{{Pool: "sessions", N: 60, Waited: 12, P50: 0, P95: 130, Max: 1980, Pending: podusage.WaitRow{N: 60, P95: 140, Max: 2000}}},
				Longest:    []podusage.Longest{{Task: "lifecycle-start-x", Pool: "sessions", Place: 1980, Pending: 2000, Started: since.Add(23 * time.Hour)}},
				Scheduling: []podusage.WaitRow{{Of: "session", N: 58, P50: 3, P95: 9, Max: 672}},
				Unscheduled: []podusage.UnscheduledRow{{Unscheduled: podusage.Unscheduled{Namespace: "agents", Pod: "lifecycle-start-y",
					Owner: podusage.Owner{Kind: "session", Agent: "director", Task: "t1"}, Created: since.Add(time.Hour), Reason: "Unschedulable",
					Message: "0/1 nodes are available: 1 Insufficient memory."}, Scheduled: since.Add(time.Hour + 672*time.Second)}},
			}
		}
		json.NewEncoder(w).Encode(v)
	}))
	defer srv.Close()
	c := &api.Client{URL: srv.URL, Token: "o"}
	run := func(args ...string) string {
		pos, flags, err := parse(args)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := usageCmd(context.Background(), c, pos, flags, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out := run("pods", "--window", "24h")
	for _, want := range []string{"2026-12-09 06:00 to 2026-12-10 06:00 UTC (24h), from each minute's readings", "session  lead", "0.50", "1.95", "7.90",
		"sandbox  -", podusage.UnknownNoMaker} {
		if !strings.Contains(out, want) {
			t.Errorf("pods: no %q in\n%s", want, out)
		}
	}
	out = run("pressure")
	for _, want := range []string{"12-10 05:00", "node-1", "38.0", "7.0", "5.2/6 (6.0)", "51% (94%)", "12.00/19.40 (13.00)", "6.00", "0% (4%)"} {
		if !strings.Contains(out, want) {
			t.Errorf("pressure: no %q in\n%s", want, out)
		}
	}
	out = run("waits")
	for _, want := range []string{"sessions  60", "2m10s", "33m00s", "lifecycle-start-x  33m00s for a place (33m20s pending)",
		"session  58", "11m12s", "Insufficient memory.; scheduled after 11m12s", "session director t1", "None recorded"} {
		if !strings.Contains(out, want) {
			t.Errorf("waits: no %q in\n%s", want, out)
		}
	}
	if testing.Verbose() {
		t.Log(run("pods") + run("pressure") + run("waits"))
	}
	if asked[0] != "/v1/usage/pods?window=24h" {
		t.Errorf("asked %v", asked)
	}
	if err := usageCmd(context.Background(), c, []string{"colours"}, nil, &bytes.Buffer{}); err == nil {
		t.Error("an unknown read")
	}
}
