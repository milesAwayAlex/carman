package main

import (
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/maintenance"
)

// TestR10MaintenanceShown: dispatcher maintenance says the open window,
// until when, and a window's held failures with whether each came back
// as the dispatcher checked; the closer's word is said as its own.
func TestR10MaintenanceShown(t *testing.T) {
	at := time.Date(2026, 12, 10, 7, 40, 0, 0, time.UTC)
	open := maintenance.Window{Opened: maintenance.Opened{ID: "2", By: "place/host", Reason: "the VM is given 8 CPUs", Expected: "10m0s", At: at, Ends: at.Add(maintenance.Cap)}}
	got := strings.Join(maintenanceLines(api.MaintenanceView{Now: at.Add(5 * time.Minute), Open: &open, Windows: []maintenance.Window{open}, Cap: "30m0s"}, false), "\n")
	if !strings.Contains(got, `OPEN window 2: opened by place/host at 2026-12-10 07:40 UTC for "the VM is given 8 CPUs", expected 10m0s; ends at 2026-12-10 08:10 UTC at the latest (25m0s left)`) || strings.Contains(got, "no maintenance window is open") {
		t.Errorf("open:\n%s", got)
	}
	closed := open
	closed.Closed = &maintenance.Closed{ID: "2", By: "place/host", At: at.Add(9 * time.Minute), Said: "all back"}
	v := api.MaintenanceView{Now: at.Add(10 * time.Minute), Windows: []maintenance.Window{closed}, Held: []maintenance.Held{
		{Event: "job.ended/u1", Title: "agent-platform failed", What: "session s1's pod (agent-platform)", Kind: maintenance.KindJob, Moment: at.Add(4 * time.Minute), Back: maintenance.Back{Back: true, How: "its session has a pod again"}},
		{Event: "job.ended/u2", Title: "agent-platform failed", What: "session s3's pod (agent-platform)", Kind: maintenance.KindJob, Moment: at.Add(4 * time.Minute), Back: maintenance.Back{How: "its session has no pod since"}},
	}}
	got = strings.Join(maintenanceLines(v, true), "\n")
	for _, want := range []string{
		"window 2: opened by place/host at 2026-12-10 07:40 UTC for \"the VM is given 8 CPUs\", expected 10m0s; closed by place/host at 2026-12-10 07:49 UTC, after 9m0s",
		"  the closer said (its word; the dispatcher checks for itself): all back",
		"  what is not back by 2026-12-10 08:04 UTC is told then as usual",
		"  back     job at 07:44:00: session s1's pod (agent-platform) (its session has a pod again)",
		"  NOT BACK job at 07:44:00: session s3's pod (agent-platform) (its session has no pod since)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("shown lacks %q:\n%s", want, got)
		}
	}
	if got := maintenanceLines(api.MaintenanceView{Cap: "30m0s"}, false); !strings.Contains(got[0], "no maintenance window has been opened (one is 30m at most") {
		t.Errorf("none: %q", got)
	}
}
