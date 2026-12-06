package tiers

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// archived is a session whose cold copy was archived, its task finished.
func archived(s *Session) {
	finished(s)
	s.Tier, s.Volume, s.Cold = TierArchive, "", nil
	s.Archive = &Copy{Repository: "r", Snapshot: "a4a4a4a4", At: t0.Add(-time.Hour), Kept: "work/x(commits)"}
}

// R6 (ADR new-session-resume): an archive is forgotten from the store at
// its age (sessions.archiveDays), only that snapshot, by a Job that checks
// it is the session's archive; the record is kept, the tier forgotten.
// Kept for ever at 0; a failure is tried again later.
func TestR6AnArchiveIsForgottenAtItsAge(t *testing.T) {
	p := Defaults()
	p.Repository = "r"
	s := hot(archived)
	if got := Due(s, t0.Add(179*24*time.Hour), p); got != OpNone {
		t.Fatalf("forgotten before its age: %q", got)
	}
	if got := Due(s, t0.Add(180*24*time.Hour), p); got != OpForget {
		t.Fatalf("at its age: %q", got)
	}
	p.ArchiveKeep = 0
	if got := Due(s, t0.Add(9000*24*time.Hour), p); got != OpNone {
		t.Fatalf("archiveDays 0 forgot: %q", got)
	}

	r, st, rn, c := setup(hot(archived))
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	name := rn.last(t, "forget-")
	j := rn.job(t, name)
	if j.Volume != "" || j.Session != sid || strings.Join(j.Command, " ") != "session-tier forget "+sid+" a4a4a4a4" {
		t.Fatalf("the forget's Job: %+v", j)
	}
	tick(t, r) // not ended yet: nothing more
	if got := st.get(t, sid); got.Tier != TierArchive || got.Tiering == nil || got.Tiering.Op != OpForget {
		t.Fatalf("while it runs: %+v", got)
	}
	rn.finish(name, 1, "session-tier: restic did not forget a4a4a4a4")
	tick(t, r)
	got := st.get(t, sid)
	if got.Tier != TierArchive || got.Tiering == nil || got.Tiering.Op != OpNone || !strings.Contains(got.Tiering.LastError, "forget ended with code 1") {
		t.Fatalf("after a failed forget: %+v %+v", got, got.Tiering)
	}
	tick(t, r)
	if n := rn.last(t, "forget-"); n != name {
		t.Fatalf("tried again at once: %s", n)
	}
	c.add(backoff(1))
	tick(t, r)
	name = rn.last(t, "forget-")
	rn.finish(name, 0, saidJSON("", "a4a4a4a4", `,"forgot":"a4a4a4a4"`))
	tick(t, r)
	got = st.get(t, sid)
	if got.Tier != TierForgotten || got.Tiering != nil || got.Archive == nil || got.Archive.Snapshot != "a4a4a4a4" || !got.Archive.Forgotten.Equal(c.now()) {
		t.Fatalf("forgotten: %+v %+v", got, got.Archive)
	}
	want := []string{KindForgetting, KindForgetFailed, KindForgetting, KindForgotten}
	if kinds := st.kinds(); !slices.Equal(kinds, want) {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	// Two Jobs: the try that failed, and the one that forgot.
	if n := len(rn.made); n != 2 {
		t.Fatalf("Jobs made: %v", rn.made)
	}
}

// R6: a forgotten session is still resumed: woken on a new, empty volume,
// which its next pod is told (RestoredFrom forgotten).
func TestR6AForgottenSessionIsWokenOnANewVolume(t *testing.T) {
	r, st, rn, c := setup(hot(archived, func(s *Session) {
		s.Tier = TierForgotten
		s.Archive.Forgotten = t0
	}))
	c.add(time.Hour)
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || vol != "session-"+sid+"-1" || !rn.volumes[vol] {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	got := st.get(t, sid)
	if got.Tier != TierHot || got.Volume != vol || got.RestoredFrom != TierForgotten || got.RestoredCopy == nil || got.RestoredCopy.Forgotten.IsZero() {
		t.Fatalf("woken: %+v", got)
	}
	if len(rn.made) != 0 {
		t.Fatalf("a Job was made for a session with nothing to restore: %v", rn.made)
	}
}

// R6: a session restored from its archive is marked so, for its next pod
// to put back what the archive kept.
func TestR6ARestoreFromTheArchiveIsMarked(t *testing.T) {
	r, st, rn, _ := setup(hot(archived))
	rn.onResult = func(n string) { rn.finish(n, 0, saidJSON("x", "a4a4a4a4", "")) }
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	got := st.get(t, sid)
	if got.Tier != TierHot || got.Volume != vol || got.RestoredFrom != TierArchive || got.RestoredCopy == nil || got.RestoredCopy.Snapshot != "a4a4a4a4" {
		t.Fatalf("restored: %+v", got)
	}
}

// N5: the volume of a session whose task is held after its hand-over is
// not taken cold, however long the owner takes; a session that took its
// task over is restored from the cold copy of the one before, selected by
// that session's tag, and does not archive that copy as its own.
func TestN5AHeldSessionsVolumeIsKeptAndASuccessorRestoredFromTheOneBefore(t *testing.T) {
	p := Defaults()
	p.Repository = "r"
	held := hot(func(s *Session) { s.Ended, s.HeldOver, s.TaskState = true, true, "escalated" })
	if got := Due(held, t0.Add(30*24*time.Hour), p); got != OpNone {
		t.Fatalf("a held session's volume went: %q", got)
	}
	held.HeldOver = false
	if got := Due(held, t0.Add(2*time.Hour), p); got != OpCopy {
		t.Fatalf("an ended session not held: %q", got)
	}

	const before = "99999999-2222-4333-8444-555555555555"
	r, st, rn, _ := setup(hot(func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "c01d", Session: before}
	}))
	rn.onResult = func(n string) { rn.finish(n, 0, saidJSON("x", "c01d", "")) }
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	if j := rn.job(t, rn.last(t, "restore-")); j.Volume != vol || strings.Join(j.Command, " ") != "session-tier restore "+before+" c01d /session" {
		t.Fatalf("the restore: %+v", j)
	}
	if got := st.get(t, sid); got.Tier != TierHot || got.Volume != vol {
		t.Fatalf("restored: %+v", got)
	}
	// Finished before its pod came: the copy is the session before's to archive.
	r2, _, rn2, _ := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "c01d", Session: before}
	}))
	r2.Now = func() time.Time { return t0.Add(30 * 24 * time.Hour) }
	tick(t, r2)
	if len(rn2.made) != 0 {
		t.Fatalf("the session before's copy was archived as this one's: %v", rn2.made)
	}
}

func TestArchiveDaysFromEnv(t *testing.T) {
	env := map[string]string{"DISPATCHER_SESSION_ARCHIVE_DAYS": "0"}
	p, err := FromEnv(func(k string) string { return env[k] })
	if err != nil || p.ArchiveKeep != 0 {
		t.Fatalf("0: %v %v", p.ArchiveKeep, err)
	}
	env["DISPATCHER_SESSION_ARCHIVE_DAYS"] = "30"
	if p, err = FromEnv(func(k string) string { return env[k] }); err != nil || p.ArchiveKeep != 30*24*time.Hour {
		t.Fatalf("30: %v %v", p.ArchiveKeep, err)
	}
	delete(env, "DISPATCHER_SESSION_ARCHIVE_DAYS")
	if p, err = FromEnv(func(k string) string { return env[k] }); err != nil || p.ArchiveKeep != 180*24*time.Hour {
		t.Fatalf("the default: %v %v", p.ArchiveKeep, err)
	}
	env["DISPATCHER_SESSION_ARCHIVE_DAYS"] = "-1"
	if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Error("a negative age is taken")
	}
}

// R6, the review of new-session-resume: a wake while the archive is being
// forgotten waits for the forget, then wakes the session on a new volume
// if it went through, or restores from the archive if it failed; it never
// restores from a snapshot being forgotten.
func TestR6AWakeWaitsForAForgetInFlight(t *testing.T) {
	for _, forgot := range []bool{true, false} {
		r, st, rn, c := setup(hot(archived))
		c.add(180 * 24 * time.Hour)
		tick(t, r)
		forget := rn.last(t, "forget-")
		var restored bool
		rn.onResult = func(n string) {
			switch {
			case n == forget && forgot:
				rn.finish(n, 0, saidJSON("", "a4a4a4a4", `,"forgot":"a4a4a4a4"`))
			case n == forget:
				rn.finish(n, 1, "session-tier: restic did not forget a4a4a4a4")
			case strings.HasPrefix(n, "restore-"):
				restored = true
				rn.finish(n, 0, saidJSON("x", "a4a4a4a4", ""))
			}
		}
		vol, err := r.Ensure(context.Background(), sid)
		if err != nil {
			t.Fatalf("forgot %v: %v", forgot, err)
		}
		got := st.get(t, sid)
		want := TierArchive
		if forgot {
			want = TierForgotten
		}
		if got.Tier != TierHot || got.Volume != vol || got.RestoredFrom != want || restored == forgot {
			t.Fatalf("forgot %v: %+v (restored %v)", forgot, got, restored)
		}
	}
}

// R6 with N7: an archived session that holds its predecessors' volume is
// resumed from its own archive alone. Neither the restore nor the forget
// at its age names the predecessors (their copies went with the archive);
// once resumed, its next cold copy names them again, and leaves alone a
// predecessor with no copy on record.
func TestR6AnArchivedSuccessorIsResumedFromItsOwnArchive(t *testing.T) {
	const p1 = "22222222-2222-4333-8444-555555555555"
	from := func(s *Session) { s.From = []string{p1} }
	passed := Session{ID: p1, Agent: "platform", Task: "t1", Tier: "passed", Ended: true, Created: t0.Add(-2 * time.Hour)}

	r, st, rn, c := setup(hot(archived, from), passed)
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	if j := rn.job(t, rn.last(t, "forget-")); j.Env["SESSION_FROM"] != "" || strings.Join(j.Command, " ") != "session-tier forget "+sid+" a4a4a4a4" {
		t.Fatalf("the forget at its age reaches past its own archive: %+v", j)
	}

	r, st, rn, c = setup(hot(archived, from), passed)
	rn.onResult = func(n string) {
		if strings.HasPrefix(n, "restore-") {
			rn.finish(n, 0, saidJSON("x", "a4a4a4a4", ""))
		}
	}
	if _, err := r.Ensure(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	restore := rn.job(t, rn.last(t, "restore-"))
	if restore.Env["SESSION_FROM"] != "" || strings.Join(restore.Command, " ") != "session-tier restore "+sid+" a4a4a4a4 /session" {
		t.Fatalf("the restore from the archive: %+v", restore)
	}
	got := st.get(t, sid)
	if got.Tier != TierHot || got.RestoredFrom != TierArchive {
		t.Fatalf("not restored from its archive: %+v", got)
	}
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	if j := rn.job(t, name); j.Env["SESSION_FROM"] != p1 {
		t.Fatalf("the copy after the resumption does not name the predecessor: %+v", j)
	}
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" {
		t.Fatalf("not cold again: %+v", s)
	}
	if p := st.get(t, p1); p.Tier != "passed" || p.Cold != nil {
		t.Fatalf("the predecessor: %+v", p)
	}
	if k := st.kinds(); slices.Contains(k, KindColdForgotten) {
		t.Fatalf("a predecessor with no copy was forgotten: %v", k)
	}
}
