package disk

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// twoDisks is a node with the root disk (node, the kubelet's) and the
// state disk (image), where sessions' volumes are; each left out where 0,
// and named without figures where missing.
func twoDisks(node, image uint64, missing ...string) []Reading {
	r := Reading{Node: "n1", Missing: missing}
	if node > 0 {
		r.FS = append(r.FS, FS{Name: "node", Available: node, Capacity: 59 * gib})
	}
	if image > 0 {
		r.FS = append(r.FS, FS{Name: "image", Available: image, Capacity: 189 * gib})
	}
	return []Reading{r}
}

// TestDiskAdmission_TheHoldReadsTheFilesystemItNamesAndNoOther: the hold
// reads the filesystem dispatcher.disk.admitOn names (image: where the
// sessions' volumes are) and no other. A summary that stops naming it
// does not release a hold on the root disk's room, nor start one on the
// root disk's want of it; it is a reading the hold does not have, said
// as the watch's failure to read.
func TestDiskAdmission_TheHoldReadsTheFilesystemItNamesAndNoOther(t *testing.T) {
	log := &fakeLog{}
	r := &scriptReader{}
	gate := &Gate{}
	clock := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 28 * gib, AdmitOn: "image", Gate: gate,
		Filesystems: map[string]Lines{"node": {Below: []uint64{10 * gib, 7 * gib}}}, Now: func() time.Time { return clock }}
	pass := func(rs []Reading) {
		t.Helper()
		r.r = rs
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(5 * time.Minute)
	}

	// Not held: the root disk at 24 GiB, under 28Gi but not the hold's;
	// the state disk gone from the summary.
	pass(twoDisks(24*gib, 0))
	if _, ok := gate.Held(); ok || len(log.of(TypeHeld)) != 0 {
		t.Fatal("held on the root disk, with the state disk unread")
	}
	// Held on the state disk at 12 GiB.
	pass(twoDisks(30*gib, 12*gib))
	h, ok := gate.Held()
	if !ok || h.Filesystem != "image" || !h.Volumes || !strings.Contains(h.UnderWords(), "the disk where sessions' volumes are (image)") {
		t.Fatalf("the hold on the state disk: %v %+v", ok, h)
	}
	// The state disk drops out of the summary while the root disk has
	// room: no release.
	for range 4 {
		pass(twoDisks(30*gib, 0))
	}
	if _, ok := gate.Held(); !ok || len(log.of(TypeReleased)) != 0 {
		t.Fatal("released on the root disk's room, with the state disk unread")
	}
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("%d unread, want the hold's reading told as one", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if !strings.Contains(d.Why, "does not name the image filesystem") || !strings.Contains(d.Why, "dispatcher.disk.admitOn") || d.Held == nil || !d.HoldBlind {
		t.Errorf("the unread: %+v", d)
	}
	// Read again with room: released.
	pass(twoDisks(30*gib, 40*gib))
	if _, ok := gate.Held(); ok || len(log.of(TypeReleased)) != 1 {
		t.Fatal("not released on the state disk's room")
	}
}

// TestDiskAdmission_AHoldWhoseReadingStopsIsToldAndStays: a hold in force
// whose filesystem the watch cannot read stays, and is told once to the
// owner as a hold that stays for that (node.disk.unread with the hold),
// and the held starts' words say so; the root disk's summary lacking its
// figures (not the hold's filesystem) does not keep the hold from ending.
func TestDiskAdmission_AHoldWhoseReadingStopsIsToldAndStays(t *testing.T) {
	log := &fakeLog{}
	r := &scriptReader{}
	gate := &Gate{}
	clock := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 28 * gib, AdmitOn: "image", Gate: gate,
		Filesystems: map[string]Lines{"node": {Below: []uint64{10 * gib, 7 * gib}}}, Now: func() time.Time { return clock }}
	pass := func(rs []Reading) {
		t.Helper()
		r.r = rs
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(5 * time.Minute)
	}
	pass(twoDisks(30*gib, 12*gib))
	// The kubelet names the state disk without its figures, for an hour.
	for range 12 {
		pass(twoDisks(30*gib, 0, "image"))
	}
	h, ok := gate.Held()
	if !ok || h.Blind.IsZero() || !strings.Contains(h.Words(), "the disk watch has not read it on every node since 02:05 UTC, and the hold stays until it does") {
		t.Fatalf("held, blind: %v %q", ok, h.Words())
	}
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("%d unread in an hour, want once", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if d.Held == nil || d.Held.Filesystem != "image" {
		t.Errorf("the unread says no hold: %+v", d)
	}
	// Read again, still under: the words no longer say blind.
	pass(twoDisks(30*gib, 12*gib))
	if h, ok := gate.Held(); !ok || !h.Blind.IsZero() {
		t.Fatalf("read again: %v %+v", ok, h)
	}
	// The root disk without its figures, the state disk with room: the
	// hold ends; the watch's own unread is the root disk's business.
	pass(twoDisks(0, 40*gib, "node"))
	if _, ok := gate.Held(); ok || len(log.of(TypeReleased)) != 1 {
		t.Fatal("not released with the root disk's figures missing")
	}

	// A hold that begins after the watch already told it could not read
	// (the root disk's figures missing, told with no hold) is told again
	// once its own reading stops.
	for range 4 {
		pass(twoDisks(0, 40*gib, "node"))
	}
	if n := len(log.of(TypeUnread)); n != 2 {
		t.Fatalf("%d unread, want a second for the root disk", n)
	}
	d = Unread{}
	json.Unmarshal(log.of(TypeUnread)[1].Data, &d)
	if d.Held != nil || d.HoldBlind {
		t.Errorf("the root disk's unread says the hold: %+v", d)
	}
	pass(twoDisks(0, 12*gib, "node"))
	for range 4 {
		pass(twoDisks(0, 0, "node", "image"))
	}
	if n := len(log.of(TypeUnread)); n != 3 {
		t.Fatalf("%d unread, want a third for the hold whose reading stopped", n)
	}
	d = Unread{}
	json.Unmarshal(log.of(TypeUnread)[2].Data, &d)
	if d.Held == nil {
		t.Errorf("the third unread says no hold: %+v", d)
	}
	for range 4 {
		pass(twoDisks(0, 0, "node", "image"))
	}
	if n := len(log.of(TypeUnread)); n != 3 {
		t.Fatalf("%d unread: told more than once for one hold", n)
	}
}

// TestDiskAdmission_InodesHoldAtTheirOwnShare: with
// dispatcher.disk.admitInodesBelow (20%), the hold holds under that
// share of the inodes free, whatever free space says, and ends above it
// by its margin (a tenth: 22%); the words name that setting.
func TestDiskAdmission_InodesHoldAtTheirOwnShare(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 100 * gib, share: 30}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 28 * gib, AdmitInodes: 20, Gate: gate}
	pass := func() {
		t.Helper()
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if _, ok := gate.Held(); ok {
		t.Fatal("held at 30% of inodes free")
	}
	r.share = 19 // over 14% (28Gi of 200Gi as a share), under 20%
	pass()
	h, ok := gate.Held()
	if !ok || h.Inodes == nil || !h.InodeLine || h.Inodes.Line != 20 {
		t.Fatalf("held at 19%%: %v %+v", ok, h)
	}
	if words := h.Words(); !strings.Contains(words, "are under 20.0% (dispatcher.disk.admitInodesBelow)") || !strings.Contains(words, "back above 22.0% of its inodes free") {
		t.Errorf("the words: %q", words)
	}
	if n := len(log.of(TypeLow)); n != 0 {
		t.Errorf("%d lows at 19%%: the lines are 25Gi and 15Gi as shares", n)
	}
	r.share = 21.5
	pass()
	if _, ok := gate.Held(); !ok {
		t.Fatal("released within the margin")
	}
	r.share = 22.5
	pass()
	if _, ok := gate.Held(); ok || len(log.of(TypeReleased)) != 1 {
		t.Fatal("not released at 22.5%")
	}
	// Free space under its line holds as before.
	r.free = 27 * gib
	pass()
	if h, ok := gate.Held(); !ok || h.Inodes != nil || h.Below != 28*gib {
		t.Fatalf("held on free space: %v %+v", ok, h)
	}
}

// TestDiskAdmission_ARestartedDispatcherHoldsUntilItHasRead: a gate made
// for the watch (NewGate) holds before the watch's first pass, with words
// that say so; that pass, reading room, opens it; a first pass that
// cannot read opens it on the mark's word (no hold in it).
func TestDiskAdmission_ARestartedDispatcherHoldsUntilItHasRead(t *testing.T) {
	gate := NewGate()
	h, ok := gate.Held()
	if !ok || !h.Pending || !strings.HasPrefix(h.Words(), "for disk: the disk watch has not yet read the nodes since the dispatcher started") {
		t.Fatalf("before the first pass: %v %+v %q", ok, h, h.Words())
	}
	w := &Watch{Log: &fakeLog{}, Reader: &inodeReader{free: 100 * gib}, Below: []uint64{25 * gib}, AdmitBelow: 28 * gib, Gate: gate}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.Held(); ok {
		t.Fatal("held after a pass with room")
	}
	gate = NewGate()
	w = &Watch{Log: &fakeLog{}, Reader: &fakeReader{err: errors.New("dial tcp: connection refused")}, Below: []uint64{25 * gib}, AdmitBelow: 28 * gib, Gate: gate}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.Held(); ok {
		t.Fatal("held after a first pass that could not read, with no hold in the mark")
	}
}
