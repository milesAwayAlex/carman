package notice

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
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

// TestDiskAdmission_TheDiskNoticesFitWithARealContext: the disk's
// notices, at their longest (a low that holds, of inodes, of the kubelet's
// filesystem the hold reads, with three pods named at the most their
// names are given; an unread with a hold in force), fit within the
// bound with a context name as long as a cluster's often is, their
// pointer to the readings whole; the volumes' disk is named as where
// sessions' volumes are.
func TestDiskAdmission_TheDiskNoticesFitWithARealContext(t *testing.T) {
	ctx := context.Background()
	long := "gke_an-installation-project-name_europe-west4_its-cluster-name1"
	n := &Notifier{Log: &fakeLog{}, Enabled: true, Class: "notify", Context: long, Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	at := time.Date(2026, 12, 10, 21, 40, 0, 0, time.UTC)
	const g = uint64(1) << 30
	pod := strings.Repeat("p", 70)
	holders := []disk.Holder{{Namespace: strings.Repeat("n", 50), Name: pod, Bytes: 11 * g}, {Namespace: strings.Repeat("n", 50), Name: pod, Bytes: 9 * g}, {Namespace: strings.Repeat("n", 50), Name: pod, Bytes: 7 * g}}
	held := &disk.Held{Node: "node-a", Filesystem: "image", Volumes: true, Free: 120 * g, Capacity: 189 * g, Below: 189 * g / 5, Above: 189*g/5 + 189*g/50, Since: at, InodeLine: true,
		Inodes: &disk.InodeFigures{Free: 2_400_000, Total: 12_580_000, Share: 19.1, Line: 20}}
	for _, c := range []struct {
		name string
		typ  string
		data any
		want []string
	}{
		{"a low of the root disk that holds, of inodes, with pods", disk.TypeLow, disk.Low{Node: "node-a", Filesystem: "node", Volumes: true, Free: 20 * g, Capacity: 59 * g, Below: 25 * g, Line: 1, Lines: []uint64{25 * g, 15 * g},
			Holders: holders, Setting: "dispatcher.disk.filesystems.node.below", Holds: true, HoldAbove: "22.0% of its inodes free", At: at,
			Inodes: &disk.InodeFigures{Free: 1_200_000, Total: 12_580_000, Share: 9.5, Line: 13.3}},
			[]string{"the disk where sessions' volumes are (node)", "New sessions are held", "scripts/deploy.sh " + long + " dispatch log --type node.disk.low."}},
		{"a low of the volumes' disk", disk.TypeLow, disk.Low{Node: "node-a", Filesystem: "image", Volumes: true, Free: 24 * g, Capacity: 189 * g, Below: 25 * g, Line: 1, At: at, Holders: holders},
			[]string{"the disk where sessions' volumes are (image)", "What fills it: sessions' volumes"}},
		{"an unread with the hold in force", disk.TypeUnread, disk.Unread{Why: strings.Repeat("w", 140), Since: at, HoldBlind: true, Held: held, At: at.Add(time.Hour),
			Last: &disk.LastReading{Node: "node-a", Free: 20 * g, At: at, Under: 25 * g}, Read: []string{"node-b"}},
			[]string{"New sessions, held since 2026-12-10 21:40 UTC as", "stay held until it reads 22.0% of its inodes free again on every node", "set dispatcher.disk.admitBelow to null and deploy",
				"the free inodes of the disk where sessions' volumes are (image) are under 20.0% (dispatcher.disk.admitInodesBelow)"}},
		{"a hold told on its own, of inodes at their own line", disk.TypeHeld, *held,
			[]string{"19.1% of its inodes free (2.4 million of 12.6 million) on the disk where sessions' volumes are (image), under 20.0%, under which no new session starts (dispatcher.disk.admitInodesBelow)"}},
	} {
		b, _ := json.Marshal(c.data)
		no, ok := n.Compose(ctx, dispatch.Record{Seq: 1, Event: dispatch.Event{ID: c.typ + "/x", Type: c.typ, Data: b}})
		if !ok {
			t.Fatalf("%s: not told", c.name)
		}
		t.Logf("%s (%d)\n%s\n%s", c.name, utf8.RuneCountInString(no.Text), no.Title, no.Text)
		if l := utf8.RuneCountInString(no.Text); l > Most {
			t.Errorf("%s: %d characters, over %d", c.name, l, Most)
		}
		if !strings.Contains(no.Text, "scripts/deploy.sh "+long+" dispatch log --type "+c.typ+".") {
			t.Errorf("%s: the pointer to the readings is not whole", c.name)
		}
		for _, w := range c.want {
			if !strings.Contains(no.Text, w) {
				t.Errorf("%s: lacks %q", c.name, w)
			}
		}
	}
}

// TestR10_TheFirstDiskLineIsToldAfterAnHourOrWithheld (ADR 0124, ADR
// new-disk-line-after-hour): a crossing told after it stayed under the
// line says since when and for how long; one that came back within
// dispatcher.disk.after is recorded withheld, with why, as is a hold that
// ended within it; a hold whose notice waits is not told at its start,
// and is told by its disk.held.after, unless a crossing told it.
func TestR10_TheFirstDiskLineIsToldAfterAnHourOrWithheld(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	since := time.Date(2026, 12, 15, 18, 24, 0, 0, time.UTC)
	const g = uint64(1) << 30
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "image", Free: 27 * g, Capacity: 202 * g, Below: 28 * g, Line: 1,
		Since: since, After: "1h0m0s", At: since.Add(time.Hour)})
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "image", Free: 27 * g, Capacity: 202 * g, Below: 28 * g, Line: 1,
		Since: since, After: "1h0m0s", Back: 35 * g, At: since.Add(25 * time.Minute), Withheld: "it came back above the line within 1h0m0s"})
	held := disk.Held{Node: "node-a", Filesystem: "image", Volumes: true, Free: 27 * g, Capacity: 202 * g, Below: 28 * g, Above: 30*g + g, Since: since}
	waiting := held
	waiting.Waiting = true
	f.add(disk.TypeHeld, "node-a", waiting)
	after := held
	after.After, after.At, after.Now = "1h0m0s", since.Add(time.Hour), 26*g
	f.add(disk.TypeHeldAfter, "node-a", after)
	withLow := after
	withLow.Low = "node.disk.low/node-a/x/2"
	f.add(disk.TypeHeldAfter, "node-a", withLow)
	ended := after
	ended.Withheld = "it ended within 1h0m0s"
	f.add(disk.TypeHeldAfter, "node-a", ended)
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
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
	if len(got) != 2 {
		t.Fatalf("%d notices, want the crossing after the hour and the hold on its own after it", len(got))
	}
	if low := got[0]; low["TASK_TITLE"] != "A node of the cluster has 27.0 GiB of disk free on its image filesystem" ||
		!strings.Contains(low["TASK_TEXT"], "Since 2026-12-15 18:24 UTC a node of the cluster has had less free than the line of 28.0 GiB (dispatcher.disk.below) on the container images' filesystem (image), for longer than 1h00 (dispatcher.disk.after): at 2026-12-15 19:24 UTC it had 27.0 GiB free of 202.0 GiB.") {
		t.Errorf("the crossing after the hour: %q", low)
	}
	if h := got[1]; h["TASK_TITLE"] != "New sessions have been held for 1h00: a node of the cluster has 26.0 GiB of disk free" ||
		!strings.Contains(h["TASK_TEXT"], "At 2026-12-15 18:24 UTC a node of the cluster had 27.0 GiB free") ||
		!strings.Contains(h["TASK_TEXT"], "It still held at 2026-12-15 19:24 UTC, with 26.0 GiB free, after 1h00 (dispatcher.disk.after).") {
		t.Errorf("the hold after the hour: %q", h)
	}
	var withheld []Given
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			var g Given
			json.Unmarshal(r.Data, &g)
			withheld = append(withheld, g)
		}
	}
	if len(withheld) != 2 || withheld[0].About != disk.TypeLow || withheld[0].CameBack != "it came back above the line within 1h0m0s" ||
		withheld[1].About != disk.TypeHeldAfter || withheld[1].CameBack != "it ended within 1h0m0s" || withheld[0].Title == "" {
		t.Errorf("withheld: %+v", withheld)
	}
}
