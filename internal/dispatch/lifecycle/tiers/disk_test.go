package tiers

import (
	"strings"
	"testing"
	"time"
)

// TestDiskAdmission_ACopyThatCannotLeaveDoesNotBlockTheRest: a session
// whose copy failed goes after those not tried yet, though it waited
// longer; each failed copy says how many in a row and, where known, the
// volume's size, for the notice at the third (ColdToldAt).
func TestDiskAdmission_ACopyThatCannotLeaveDoesNotBlockTheRest(t *testing.T) {
	failedTwice := func(s *Session) {
		s.Tiering = &Tiering{Started: t0.Add(-2 * time.Hour), Tries: 2, LastError: "the read-back ran out of time"}
		s.VolumeBytes = 4 << 30
	}
	// A failed twice and is listed first; B was never tried.
	r, st, rn, c := setup(hot(finished, id(sidA), failedTwice), hot(finished, id(sidB)))
	c.add(56 * time.Minute)
	tick(t, r)
	copies := jobsOf(rn, "copy-")
	if len(copies) != 1 || !strings.Contains(copies[0], sidB) {
		t.Fatalf("the copy let start first: %v; want B's, not tried yet", copies)
	}
	rn.finish(copies[0], 0, saidJSON(copies[0], "5e5e", ""))
	tick(t, r)
	copies = jobsOf(rn, "copy-")
	if len(copies) != 2 || !strings.Contains(copies[1], sidA) {
		t.Fatalf("then A's: %v", copies)
	}
	rn.finish(copies[1], 1, "session-tier: the read-back ran out of time")
	tick(t, r)
	d := st.detail(KindColdFailed)
	if d["tries"] != ColdToldAt || d["volume_bytes"] != int64(4<<30) || d["agent"] != "platform" || d["task"] != "t1" {
		t.Fatalf("the third failure's event: %v", d)
	}
	if s := st.get(t, sidA); s.Tier != TierHot || s.Volume == "" || s.Tiering.Tries != 3 {
		t.Fatalf("A after its third failure: %+v %+v", s, s.Tiering)
	}
}

// TestDiskAdmission_CopiesGoFirstWhileTheDiskIsPressed: while the disk
// watch holds new sessions, a copy, which frees the node, takes the
// store's place before an archive that waited longer; a restore a wake
// waits for (under the hold, a person's or the owner's) still goes first.
// With the disk not pressed, the archive that waited longer goes before
// the copy, as before.
func TestDiskAdmission_CopiesGoFirstWhileTheDiskIsPressed(t *testing.T) {
	restoreWaits := func(s *Session) {
		coldCopy(s)
		s.Tiering = &Tiering{Wait: OpRestore, Waiting: t0.Add(-time.Hour)}
	}
	archiving := func(s *Session) {
		finished(s)
		coldCopy(s)
		s.TaskEnded = t0.Add(-15 * 24 * time.Hour)
		s.Tiering = &Tiering{Wait: OpArchive, Waiting: t0.Add(-10 * time.Minute)} // after its last wake
	}
	for _, pressed := range []bool{true, false} {
		r, _, rn, c := setup(hot(id(sidA), archiving), hot(id(sidB), finished), hot(id(sidX), restoreWaits))
		r.Pressed = func() bool { return pressed }
		r.Params.TierJobs = 2
		c.add(56 * time.Minute)
		tick(t, r)
		second := "copy-" + sidB
		if !pressed {
			second = "archive-" + sidA
		}
		if len(rn.made) != 2 || !strings.HasPrefix(rn.made[0], "restore-"+sidX) || !strings.HasPrefix(rn.made[1], second) {
			t.Errorf("pressed %v: made %v, want the restore, then %s", pressed, rn.made, second)
		}
	}
}
