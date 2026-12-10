package disk

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestDiskAdmission_EachFilesystemAtItsOwnLines: a filesystem with lines
// of its own (dispatcher.disk.filesystems: the node's root disk, with the
// kubelet's emptyDirs, at 10Gi and 7Gi) is told at those, apart from the
// others, which keep the shared lines (25Gi, 15Gi) as before; each low
// names its filesystem and the setting of its lines. The hold reads only
// the filesystems it admits: the root disk under 25Gi holds nothing, the
// state disk under it holds, and that crossing tells the hold.
func TestDiskAdmission_EachFilesystemAtItsOwnLines(t *testing.T) {
	log := &fakeLog{}
	r := &scriptReader{}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 25 * gib, Gate: gate,
		Filesystems: map[string]Lines{"node": {Below: []uint64{10 * gib, 7 * gib}, NoAdmit: true}}}
	read := func(node, image uint64) {
		r.r = []Reading{{Node: "n1", FS: []FS{{Name: "node", Available: node, Capacity: 59 * gib}, {Name: "image", Available: image, Capacity: 189 * gib}}}}
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	lows := func() []Low {
		var out []Low
		for _, e := range log.of(TypeLow) {
			var l Low
			if err := json.Unmarshal(e.Data, &l); err != nil {
				t.Fatal(err)
			}
			out = append(out, l)
		}
		return out
	}

	// The root disk at 20 GiB of 59 (once told under 25Gi): nothing.
	read(20*gib, 40*gib)
	if n := len(lows()); n != 0 {
		t.Fatalf("the root disk above its own lines: %d lows", n)
	}
	if _, ok := gate.Held(); ok {
		t.Fatal("held for a filesystem the hold does not read")
	}
	// Under its first line: told as itself, at its own setting.
	read(9*gib, 40*gib)
	l := lows()
	if len(l) != 1 || l[0].Filesystem != "node" || l[0].Below != 10*gib || l[0].Setting != "dispatcher.disk.filesystems.node.below" || l[0].Holds {
		t.Fatalf("the root disk under 10Gi: %+v", l)
	}
	if _, ok := gate.Held(); ok {
		t.Fatal("held for the root disk")
	}
	// The state disk under 25Gi: its own low, at the shared lines, tells
	// the hold.
	read(9*gib, 24*gib)
	l = lows()
	if len(l) != 2 || l[1].Filesystem != "image" || l[1].Below != 25*gib || l[1].Setting != "" || !l[1].Holds {
		t.Fatalf("the state disk under 25Gi: %+v", l)
	}
	h, ok := gate.Held()
	if !ok || h.Filesystem != "image" {
		t.Fatalf("the hold: %v %+v", ok, h)
	}
	if hs := log.of(TypeHeld); len(hs) != 1 || h.Low == "" || h.Low != log.of(TypeLow)[1].ID {
		t.Fatalf("disk.held %d, told with %q", len(hs), h.Low)
	}
	// Each recovers by itself: the root disk back above 10Gi and its
	// margin, the state disk not yet.
	read(12*gib, 24*gib)
	rec := log.of(TypeRecovered)
	if len(rec) != 1 || !strings.Contains(rec[0].ID, "/fs/node/") {
		t.Fatalf("recovered: %+v", rec)
	}
	if _, ok := gate.Held(); !ok {
		t.Fatal("released by the root disk's room")
	}
	if !strings.Contains(FSWords("node"), "emptyDirs") || !strings.Contains(FSWords("image"), "images") {
		t.Errorf("the filesystems' words: %q, %q", FSWords("node"), FSWords("image"))
	}
}

// TestDiskAdmission_ANodeWithOneDiskIsHeldOnIt: where the kubelet names
// only its own filesystem (one disk holds everything), the hold reads it
// though its lines say admit: false.
func TestDiskAdmission_ANodeWithOneDiskIsHeldOnIt(t *testing.T) {
	gate := &Gate{}
	w := &Watch{Log: &fakeLog{}, Reader: &scriptReader{r: []Reading{{Node: "n1", FS: []FS{{Name: "node", Available: 20 * gib, Capacity: 100 * gib}}}}},
		Below: []uint64{25 * gib}, AdmitBelow: 25 * gib, Gate: gate,
		Filesystems: map[string]Lines{"node": {Below: []uint64{10 * gib}, NoAdmit: true}}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h, ok := gate.Held(); !ok || h.Filesystem != "node" {
		t.Fatalf("one disk under the line: held %v %+v", ok, h)
	}
}
