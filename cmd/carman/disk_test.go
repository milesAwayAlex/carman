package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/disk"
)

// TestDiskAdmission_TopShowsTheHold: while new sessions are held for disk
// (ADR new-disk-admission), carman top's running pane says since when,
// how many starts wait for disk, why, and when they start; with no hold,
// nothing of it.
func TestDiskAdmission_TopShowsTheHold(t *testing.T) {
	since := time.Date(2026, 12, 10, 21, 40, 0, 0, time.UTC)
	h := disk.Held{Node: "n1", Filesystem: "image", Volumes: true, Free: 24 << 30, Capacity: 188 << 30, Below: 25 << 30, Above: 27<<30 + 1<<29, Since: since}
	d := topData{At: since.Add(time.Hour), DiskHold: &h, Tasks: []api.Task{
		{ID: "lifecycle-start/a", Class: "agent-lead", State: dispatch.Pending, Reason: "admission", Detail: "for disk: new sessions wait while ..."},
		{ID: "lifecycle-start/b", Class: "agent-lead", State: dispatch.Pending, Reason: "limit"},
	}}
	got := strings.Join(d.runningLines(), "\n")
	for _, want := range []string{
		"disk: new sessions held since 12-10 21:40 UTC, 1 wait for disk",
		"  as the free space of the disk where sessions' volumes are (image) is under 25.0 GiB",
		"    (dispatcher.disk.admitBelow)",
		"  they start, in order, once it is back above 27.5 GiB free",
		"  pending  agent-lead               lifecycle-start/a (kind unknown, effort unknown): for disk: new sessions wait while ...",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the running pane lacks %q:\n%s", want, got)
		}
	}
	for _, l := range strings.Split(got, "\n")[:4] {
		if utf8.RuneCountInString(l) > 100 {
			t.Errorf("a line of %d columns: %q", utf8.RuneCountInString(l), l)
		}
	}
	d.DiskHold = nil
	if got := strings.Join(d.runningLines(), "\n"); strings.Contains(got, "disk: new sessions held") {
		t.Errorf("no hold, and yet: %s", got)
	}
}
