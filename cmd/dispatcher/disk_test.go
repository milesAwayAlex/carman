package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/lifecycle/records"
)

// TestDiskAdmission_StatusSaysTheHoldAndWhatWaits: dispatcher status says
// the hold in force (the last disk.held, with no disk.released after it),
// and how many starts wait for disk; each such start reads "waiting for
// disk: ..."; a hold released says nothing.
func TestDiskAdmission_StatusSaysTheHoldAndWhatWaits(t *testing.T) {
	since := time.Date(2026, 12, 10, 21, 40, 0, 0, time.UTC)
	h := disk.Held{Node: "n1", Filesystem: "image", Volumes: true, Free: 17 << 30, Capacity: 188 << 30, Below: 25 << 30, Above: 27<<30 + 1<<29, Since: since}
	b, _ := json.Marshal(h)
	held := []api.Record{{Seq: 10, Event: dispatch.Event{ID: "disk.held/1", Type: disk.TypeHeld, Data: b}}}
	var released []api.Record
	words := disk.Hold{Held: h}.Words()
	pending := []api.Task{
		{ID: "lifecycle-start/a", State: dispatch.Pending, Reason: string(dispatch.ReasonAdmission), Detail: words},
		{ID: "lifecycle-start/b", State: dispatch.Pending, Reason: string(dispatch.ReasonAdmission), Detail: words},
		{ID: "general@1", State: dispatch.Pending, Reason: string(dispatch.ReasonAdmission), Detail: "the five-hour window is high"},
	}
	events := func(typ string, _ int) ([]api.Record, error) {
		if typ == disk.TypeHeld {
			return held, nil
		}
		return released, nil
	}
	line, err := diskHoldLine(context.Background(), events, func() ([]api.Task, error) { return pending, nil })
	if err != nil || line != "disk: new sessions held since 2026-12-10 21:40 UTC, as the free space of the disk where sessions' volumes are (image) is under 25.0 GiB (dispatcher.disk.admitBelow), "+
		"17.0 GiB free then; they start, in order, once it is back above 27.5 GiB free; 2 wait for disk" {
		t.Errorf("the line: %q %v", line, err)
	}
	if d := describe(pending[0]); !strings.HasPrefix(d, "pending: waiting for disk: new sessions wait while the free space of the disk where sessions' volumes are (image) is under 25.0 GiB") {
		t.Errorf("a start held for disk: %q", d)
	}
	released = []api.Record{{Seq: 11, Event: dispatch.Event{ID: "disk.released/1", Type: disk.TypeReleased}}}
	if line, err := diskHoldLine(context.Background(), events, func() ([]api.Task, error) { return pending, nil }); line != "" || err != nil {
		t.Errorf("released: %q %v", line, err)
	}
}

// TestDiskAdmission_TheRuleIsAskedOnlyOnceTheRunnerIsThere: before the
// session runner is wired, and with no gate, the disk's rule admits.
func TestDiskAdmission_TheRuleIsAskedOnlyOnceTheRunnerIsThere(t *testing.T) {
	var none *sessionRunning
	if none.admitDisk(&disk.Gate{}) != nil {
		t.Error("no lifecycle: a rule")
	}
	w := &sessionRunning{}
	if w.admitDisk(nil) != nil {
		t.Error("no gate: a rule")
	}
	g := &disk.Gate{}
	g.Set(&disk.Held{Below: 25 << 30, Above: 27 << 30, Since: time.Now()})
	if ok, why := w.admitDisk(g)(context.Background(), dispatch.TaskSpec{ID: "lifecycle-start/a", Pool: "sessions"}, nil); !ok {
		t.Errorf("before the runner: held (%s)", why)
	}
}

// TestDiskAdmission_TheTaskSaysItWaitsForDiskAndHowLargeItsVolumeIs: a
// task whose session's start is held for disk says so in task show and
// the list (and is not stalled for it: records); a session whose volume
// is on the node shows its size as its pod left it, so that the largest
// are seen; one gone cold, not.
func TestDiskAdmission_TheTaskSaysItWaitsForDiskAndHowLargeItsVolumeIs(t *testing.T) {
	now := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	held := records.Session{ID: "aaaa1111-0000", Seq: 1, Tier: records.TierPod, Activity: records.NoHarn, Volume: "session-aaaa", DiskSince: now.Add(-20 * time.Minute)}
	task := records.Task{ID: "t1", Title: "a change", State: records.Open, Agent: "lead", Created: now.Add(-25 * time.Minute)}
	var out strings.Builder
	printShown(&out, records.Shown{Node: records.Node{Task: task, Latest: &held}, Sessions: []records.Session{held}}, now)
	for _, want := range []string{
		"  now: waits for disk since 21:40 UTC: no new session starts while the disk where sessions' volumes are is under dispatcher.disk.admitBelow (dispatcher status says how much is free)",
		"its start waits for disk since 21:40 UTC",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("task show lacks %q:\n%s", want, out.String())
		}
	}
	big := records.Session{ID: "bbbb2222-0000", Seq: 1, Tier: records.TierHot, Activity: records.NoHarn, Volume: "session-bbbb",
		VolumeBytes: 4_617_089_843, VolumeMeasured: now.Add(-2 * time.Hour)}
	done := records.Task{ID: "t2", Title: "a lead task", State: records.Done, Agent: "lead", Created: now.Add(-3 * time.Hour), Result: &records.Result{First: "done"}}
	out.Reset()
	printTrees(&out, []records.Node{{Task: done, Latest: &big}}, now)
	if !strings.Contains(out.String(), "lead, 3h old, hot, 4.3 GiB on the node, ") {
		t.Errorf("the list does not name the volume's size:\n%s", out.String())
	}
	out.Reset()
	printShown(&out, records.Shown{Node: records.Node{Task: done, Latest: &big}, Sessions: []records.Session{big}}, now)
	if !strings.Contains(out.String(), "4.3 GiB on the node (as its pod ended 2h ago)") {
		t.Errorf("task show does not name the volume's size:\n%s", out.String())
	}
	big.Tier, big.Volume = records.TierCold, ""
	if v := volumeOnNode(big); v != "" {
		t.Errorf("a cold session's volume: %q", v)
	}
}

// TestDiskAdmission_TheFilesystemsLinesAreRead: DISPATCHER_DISK_FILESYSTEMS
// gives a filesystem its own lines; what is not a filesystem of the
// kubelet's or not a size is refused, and so is the noadmit of before:
// the hold names the filesystem it reads itself (DISPATCHER_DISK_ADMIT_ON).
func TestDiskAdmission_TheFilesystemsLinesAreRead(t *testing.T) {
	fs, err := diskFilesystems("node:7Gi,10Gi image:30Gi")
	if err != nil {
		t.Fatal(err)
	}
	if n := fs["node"]; len(n.Below) != 2 || n.Below[0] != 10<<30 || n.Below[1] != 7<<30 {
		t.Errorf("node: %+v", n)
	}
	if i := fs["image"]; len(i.Below) != 1 {
		t.Errorf("image: %+v", i)
	}
	if fs, err := diskFilesystems(""); err != nil || fs != nil {
		t.Errorf("none: %v %v", fs, err)
	}
	for _, bad := range []string{"root:10Gi", "node:lots", "node:10Gi:noadmit", "node", ":10Gi"} {
		if _, err := diskFilesystems(bad); err == nil {
			t.Errorf("%q: read", bad)
		}
	}
}
