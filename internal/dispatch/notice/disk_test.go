package notice

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
)

// TestDiskAdmission_TheOwnerIsToldOfHoldsInodesAndCopiesThatCannotLeave:
// a hold that begins with a crossing is told in the crossing's notice,
// and not again by disk.held; one that begins at a line not told is told
// on its own; a release is recorded, not told; a crossing of the inodes
// says their share and the line as a share of the filesystem's size; the
// third failed copy in a row of a session's volume is told once, with
// its size, and the first, second and fourth are not.
func TestDiskAdmission_TheOwnerIsToldOfHoldsInodesAndCopiesThatCannotLeave(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := time.Date(2026, 12, 10, 21, 40, 0, 0, time.UTC)
	const g = uint64(1) << 30
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "node", Free: 24 * g, Capacity: 188 * g, Below: 25 * g, Line: 1, At: at,
		Holds: true, HoldAbove: "27.5 GiB free"})
	f.add(disk.TypeHeld, "node-a", disk.Held{Node: "node-a", Filesystem: "node", Free: 24 * g, Capacity: 188 * g, Below: 25 * g, Above: 27*g + g/2, Since: at, Low: "node.disk.low/node-a/x/1"})
	f.add(disk.TypeReleased, "node-a", disk.Released{Node: "node-a", Free: 28 * g, Above: 27*g + g/2, Since: at, At: at.Add(time.Hour)})
	f.add(disk.TypeHeld, "node-a", disk.Held{Node: "node-a", Filesystem: "node", Free: 29 * g, Capacity: 188 * g, Below: 30 * g, Above: 33 * g, Since: at.Add(2 * time.Hour)})
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "node", Free: 100 * g, Capacity: 188 * g, Below: 25 * g, Line: 1, At: at,
		Inodes: &disk.InodeFigures{Free: 1_200_000, Total: 12_580_000, Share: 9.5, Line: 13.3}})
	for tries := 1; tries <= 4; tries++ {
		f.add(TypeColdFailed, "806579fd-1111-2222-3333-444444444444", map[string]any{"detail": map[string]any{"copy": "copy-x", "error": "rest:https://user:pw@store/ ran out",
			"tries": tries, "agent": "lead", "task": "t1210-1939-aaaa", "volume_bytes": int64(4_617_089_843)}})
	}
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var got []map[string]string
	for _, s := range f.submitted {
		p, err := kube.ParsePayload(s.Payload)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Env)
		t.Logf("%s [%s, %s]\n%s", p.Env["TASK_TITLE"], p.Env["TASK_URGENCY"], p.Env["TASK_IMPORTANCE"], p.Env["TASK_TEXT"])
	}
	if len(got) != 4 {
		t.Fatalf("%d notices, want the low with its hold, the hold at a line not told, the inodes' low and the copy at its third failure", len(got))
	}
	low, held, inodes, stuck := got[0], got[1], got[2], got[3]
	if !strings.Contains(low["TASK_TEXT"], "New sessions are held: a task's start and a wake of a session whose volume left the node wait for disk") ||
		!strings.Contains(low["TASK_TEXT"], "once a node has 27.5 GiB free again") {
		t.Errorf("the low with its hold: %q", low["TASK_TEXT"])
	}
	if held["TASK_TITLE"] != "New sessions are held: a node of the cluster has 29.0 GiB of disk free" || held["TASK_URGENCY"] != "now" ||
		!strings.Contains(held["TASK_TEXT"], "under 30.0 GiB, under which no new session starts (dispatcher.disk.admitBelow)") ||
		!strings.Contains(held["TASK_TEXT"], "once a node has 33.0 GiB free again") || strings.Contains(held["TASK_TEXT"], "node-a") {
		t.Errorf("the hold on its own: %q", held)
	}
	if inodes["TASK_TITLE"] != "A node of the cluster has 9.5% of its inodes free" ||
		!strings.Contains(inodes["TASK_TEXT"], "9.5% of its inodes free (1.2 million of 12.6 million) on the kubelet's filesystem (node: pods' emptyDirs, logs and writable layers), under 13.3%: the line of 25.0 GiB as a share of its 188.0 GiB") {
		t.Errorf("the inodes' low: %q", inodes)
	}
	if stuck["TASK_TITLE"] != "A session's volume of 4.3 GiB cannot leave the node" || stuck["TASK_URGENCY"] != "today" ||
		!strings.Contains(stuck["TASK_TEXT"], "session 806579fd (agent lead, task t1210-1939-aaaa) failed 3 times in a row, so its volume, 4.3 GiB when its last pod ended, stays on the node") ||
		!strings.Contains(stuck["TASK_TEXT"], "after the copies not yet tried") || strings.Contains(stuck["TASK_TEXT"], "pw@") {
		t.Errorf("the copy that cannot leave: %q", stuck)
	}
}

// TestDiskAdmission_ALowNamesItsFilesystemAndItsLinesSetting: a crossing
// of a filesystem with lines of its own (the root disk, at
// dispatcher.disk.filesystems.node.below) names the filesystem in its
// title and text, and the setting of its lines.
func TestDiskAdmission_ALowNamesItsFilesystemAndItsLinesSetting(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	const g = uint64(1) << 30
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "node", Free: 9 * g, Capacity: 59 * g, Below: 10 * g, Line: 1,
		Setting: "dispatcher.disk.filesystems.node.below", At: time.Date(2026, 12, 10, 22, 52, 0, 0, time.UTC)})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.submitted) != 1 {
		t.Fatalf("%d notices", len(f.submitted))
	}
	p, err := kube.ParsePayload(f.submitted[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s\n%s", p.Env["TASK_TITLE"], p.Env["TASK_TEXT"])
	if p.Env["TASK_TITLE"] != "A node of the cluster has 9.0 GiB of disk free on its node filesystem" ||
		!strings.Contains(p.Env["TASK_TEXT"], "9.0 GiB free of 59.0 GiB on the kubelet's filesystem (node: pods' emptyDirs, logs and writable layers), under the line of 10.0 GiB (dispatcher.disk.filesystems.node.below)") {
		t.Errorf("the root disk's low: %q", p.Env)
	}
}
