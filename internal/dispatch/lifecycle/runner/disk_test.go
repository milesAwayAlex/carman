package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/lifecycle/records"
)

const gib = uint64(1) << 30

func heldGate(since time.Time) *disk.Gate {
	g := &disk.Gate{}
	g.Set(&disk.Held{Node: "n1", Filesystem: "image", Volumes: true, Free: 20 * gib, Capacity: 200 * gib, Below: 25 * gib, Above: 25*gib + disk.Margin(25*gib), Since: since})
	return g
}

func spec(id, pool string, env map[string]string) dispatch.TaskSpec {
	payload, _ := json.Marshal(map[string]any{"env": env})
	return dispatch.TaskSpec{ID: id, Class: "agent-builder", Pool: pool, Payload: payload}
}

// TestDiskAdmission_NoNewSessionUnderTheLine: while the disk watch holds,
// a task's start and a wake of a session whose volume left the node wait
// "for disk", their session's record saying since when (once); a wake of
// a session whose volume is on the node, a compaction, a person's wake
// at his terminal, the owner's conversations, a hand-over's successor
// that takes its predecessor's volume, and what is no session's, start.
// With no hold, everything starts.
func TestDiskAdmission_NoNewSessionUnderTheLine(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	gate := heldGate(h.now)
	start := h.submitted
	a := h.task("a").Sessions[0]
	start = h.submitted[len(start):]
	if len(start) != 1 {
		t.Fatalf("submitted %+v", start)
	}
	ok, why := h.runner.AdmitDisk(ctx, start[0], gate)
	if ok || !strings.HasPrefix(why, "for disk: ") || !strings.Contains(why, "dispatcher.disk.admitBelow") {
		t.Fatalf("a task's start under the line: %v %q", ok, why)
	}
	first, _, _ := h.records.Session(ctx, a)
	if !first.DiskSince.Equal(h.now) {
		t.Fatalf("the session's record: held since %v", first.DiskSince)
	}
	h.now = h.now.Add(10 * time.Minute)
	if ok, _ := h.runner.AdmitDisk(ctx, start[0], gate); ok {
		t.Fatal("asked again: started")
	}
	if s, _, _ := h.records.Session(ctx, a); !s.DiskSince.Equal(first.DiskSince) {
		t.Errorf("held since moved to %v", s.DiskSince)
	}
	if ok, _ := h.runner.AdmitDisk(ctx, start[0], &disk.Gate{}); !ok {
		t.Error("no hold: held")
	}

	// b's volume is on the node (hot): its wakes start; gone cold, not.
	b := h.task("b").Sessions[0]
	h.pod("pb", b)
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	wake := map[string]string{EnvSession: b}
	Payload(wake)
	if ok, why := h.runner.AdmitDisk(ctx, spec("message-run/m1", Pool, wake), gate); !ok {
		t.Errorf("a wake of a hot session: held (%s)", why)
	}
	for _, kind := range []string{Compact, Attach} {
		if ok, _ := h.runner.AdmitDisk(ctx, spec("x/"+kind, Pool, map[string]string{EnvSession: b, EnvLifecycle: kind}), gate); !ok {
			t.Errorf("a %s: held", kind)
		}
	}
	for _, tier := range []string{records.TierCold, records.TierArchive, records.TierForgotten} {
		if _, err := h.records.SessionEvent(ctx, b, "test", nil, func(x *Session) error { x.Tier, x.Volume = tier, ""; return nil }); err != nil {
			t.Fatal(err)
		}
		if ok, _ := h.runner.AdmitDisk(ctx, spec("message-run/m1", Pool, wake), gate); ok {
			t.Errorf("a wake of a session on the tier %s: started", tier)
		}
		if ok, _ := h.runner.AdmitDisk(ctx, spec("message-run/m1", PoolAttended, wake), gate); !ok {
			t.Errorf("a wake of the owner's conversation on the tier %s: held", tier)
		}
	}
	if _, err := h.records.SessionEvent(ctx, b, "test", nil, func(x *Session) error { x.Profile.Attended = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, _ := h.runner.AdmitDisk(ctx, spec("message-run/m1", Pool, wake), gate); !ok {
		t.Error("an attended session's wake in the sessions' pool: held")
	}
	if ok, _ := h.runner.AdmitDisk(ctx, dispatch.TaskSpec{ID: "nightly@1", Class: "backup"}, gate); !ok {
		t.Error("a job that is no session's: held")
	}
	if NeedsDisk(Session{Tier: records.TierPod, VolumeFrom: []string{"s0"}}, Start) {
		t.Error("a hand-over's successor on its predecessor's volume: held")
	}
	if NeedsDisk(Session{Tier: records.TierHot, PodKind: Start, Profile: Profile{Harness: "claude"}}, Start) {
		t.Error("a start again of a session that had its pod (its volume on the node): held")
	}
}

// TestDiskAdmission_AHeldStartIsToldHowLongItWaited: a start held for
// disk is let go when the hold ends (its record no longer says it waits
// for disk, and keeps how long it did); started later, its session is
// told how long it waited for disk, and apart from that for a place in
// its pool.
func TestDiskAdmission_AHeldStartIsToldHowLongItWaited(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	n := len(h.submitted)
	a := h.task("a").Sessions[0]
	st := h.submitted[n]
	if ok, _ := h.runner.AdmitDisk(ctx, st, heldGate(h.now)); ok {
		t.Fatal("started under the line")
	}
	h.now = h.now.Add(40 * time.Minute)
	if ok, _ := h.runner.AdmitDisk(ctx, st, &disk.Gate{}); !ok {
		t.Fatal("held with no hold")
	}
	if s, _, _ := h.records.Session(ctx, a); !s.DiskSince.IsZero() || s.DiskWaited != 40*time.Minute {
		t.Fatalf("let go: since %v, waited %v", s.DiskSince, s.DiskWaited)
	}
	h.now = h.now.Add(60 * time.Minute) // then for a place in its pool
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: st, Number: 1, Name: dispatch.AttemptName(st.ID, 1)}); err != nil {
		t.Fatal(err)
	}
	s, _, _ := h.records.Session(ctx, a)
	if !s.DiskSince.IsZero() || s.DiskWaited != 0 {
		t.Errorf("held since %v, %v after its start", s.DiskSince, s.DiskWaited)
	}
	if !strings.Contains(s.Waited, "40m0s for disk") || !strings.Contains(s.Waited, "1h0m0s for a place") {
		t.Errorf("what it is told: %q", s.Waited)
	}
}

// TestDiskAdmission_APodSaysItsVolumesSizeAsItEnds: the size a session's
// pod measured of its volume as it ended goes on the session's record,
// with when; a pod that measured nothing leaves the last size as it was.
func TestDiskAdmission_APodSaysItsVolumesSizeAsItEnds(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := h.task("a").Sessions[0]
	h.pod("pa", a)
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot, VolumeBytes: 4 << 30}); err != nil {
		t.Fatal(err)
	}
	s, _, _ := h.records.Session(ctx, a)
	if s.VolumeBytes != 4<<30 || !s.VolumeMeasured.Equal(h.now) {
		t.Fatalf("on record: %d at %v", s.VolumeBytes, s.VolumeMeasured)
	}
	h.now = h.now.Add(time.Hour)
	h.pod("pb", a)
	if _, err := h.records.SessionEvent(ctx, a, "test", nil, func(x *Session) error { x.Tier, x.Pod = records.TierPod, "pb"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, a); s.VolumeBytes != 4<<30 || s.VolumeMeasured.Equal(h.now) {
		t.Errorf("not measured, the last size stays: %d at %v", s.VolumeBytes, s.VolumeMeasured)
	}
}

// TestDiskAdmission_ATaskWaitingForDiskIsNotStalled: a task whose
// session's start waits for disk waits on something that comes by
// itself (or is told): the owner's view does not show it stalled.
func TestDiskAdmission_ATaskWaitingForDiskIsNotStalled(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a")
	if ok, _ := h.runner.AdmitDisk(ctx, h.submitted[len(h.submitted)-1], heldGate(h.now)); ok {
		t.Fatal("started under the line")
	}
	h.now = h.now.Add(24 * time.Hour)
	if stalled, _, err := h.records.Stalled(ctx, task); err != nil || stalled {
		t.Errorf("a day waiting for disk: stalled %v (%v)", stalled, err)
	}
	if _, err := h.records.SessionEvent(ctx, task.Sessions[0], "test", nil, func(x *Session) error { x.DiskSince = time.Time{}; return nil }); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(24 * time.Hour)
	if stalled, _, err := h.records.Stalled(ctx, task); err != nil || !stalled {
		t.Errorf("no longer waiting for disk, nothing for a day: stalled %v (%v)", stalled, err)
	}
}

// TestDiskAdmission_AStartBeforeTheFirstReadingWaits: after the
// dispatcher starts, until the disk watch's first pass has read, a new
// session's start waits for disk (the gate from disk.NewGate), and is not
// recorded as held: the wait is seconds; once the pass found room, it
// starts.
func TestDiskAdmission_AStartBeforeTheFirstReadingWaits(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	start := h.submitted
	a := h.task("a").Sessions[0]
	start = h.submitted[len(start):]
	gate := disk.NewGate()
	ok, why := h.runner.AdmitDisk(ctx, start[0], gate)
	if ok || !strings.HasPrefix(why, "for disk: the disk watch has not yet read the nodes") {
		t.Fatalf("before the first reading: %v %q", ok, why)
	}
	if s, _, _ := h.records.Session(ctx, a); !s.DiskSince.IsZero() {
		t.Errorf("recorded as held for disk since %v", s.DiskSince)
	}
	gate.Set(nil)
	if ok, why := h.runner.AdmitDisk(ctx, start[0], gate); !ok {
		t.Errorf("after a reading with room: held (%s)", why)
	}
}
