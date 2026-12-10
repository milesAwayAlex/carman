package tiers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Three sessions' IDs, in the order the store lists them.
const (
	sidA = "aaaaaaaa-2222-4333-8444-555555555555"
	sidB = "bbbbbbbb-2222-4333-8444-555555555555"
	sidC = "cccccccc-2222-4333-8444-555555555555"
	sidX = "eeeeeeee-2222-4333-8444-555555555555"
)

func id(v string) func(*Session) {
	return func(s *Session) { s.ID, s.Volume = v, "session-"+v }
}

func coldCopy(s *Session) {
	s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
}

// events of a kind, as "KIND SESSION".
func (st *store) eventsOf(kind string) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []string
	for _, e := range st.events {
		if strings.Fields(e)[0] == kind {
			out = append(out, e)
		}
	}
	return out
}

func jobsOf(rn *fakeRunner, prefix string) []string {
	rn.mu.Lock()
	defer rn.mu.Unlock()
	var out []string
	for _, n := range rn.made {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

// R6 (copies that complete): steps on the store run sessions.tierJobs at
// once (1 by default); one past it waits its turn, said once on its record
// and not counted as a try or a failure, and the one that waited longest
// starts next, whatever order the records are listed in.
func TestR6_CopiesOnTheStoreWaitTheirTurn(t *testing.T) {
	later := func(s *Session) { s.LastRequest = t0 } // due ten minutes after the others
	r, st, rn, c := setup(hot(finished, id(sidA)), hot(finished, id(sidB), later), hot(finished, id(sidC)))
	if r.Params.TierJobs != 1 {
		t.Fatalf("the default: %d at once", r.Params.TierJobs)
	}
	c.add(56 * time.Minute)
	tick(t, r)
	copies := jobsOf(rn, "copy-")
	if len(copies) != 1 || !strings.Contains(copies[0], sidA) {
		t.Fatalf("copies made at once: %v", copies)
	}
	waitedC := c.now()
	if w := st.eventsOf(KindWaiting); !slices.Equal(w, []string{KindWaiting + " " + sidC}) {
		t.Fatalf("waiting: %v", w)
	}
	if d := st.detail(KindWaiting); d["op"] != OpCopy || d["running"] != 1 || d["at_once"] != 1 || !strings.Contains(d["why"].(string), "1 of the 1") {
		t.Fatalf("the wait's event: %v", d)
	}
	got := st.get(t, sidC)
	if got.Tiering == nil || got.Tiering.Op != OpNone || got.Tiering.Wait != OpCopy || !got.Tiering.Waiting.Equal(waitedC) ||
		got.Tiering.Tries != 0 || got.Tiering.LastError != "" {
		t.Fatalf("the waiting copy's record: %+v", got.Tiering)
	}

	// B is due later, and waits behind C; looked at again, nothing more is said.
	c.add(10 * time.Minute)
	tick(t, r)
	tick(t, r)
	if w := st.eventsOf(KindWaiting); len(w) != 2 || w[1] != KindWaiting+" "+sidB {
		t.Fatalf("waiting: %v", w)
	}
	if n := len(jobsOf(rn, "copy-")); n != 1 {
		t.Fatalf("copies made while one runs: %d", n)
	}

	// A's copy ends: C, which waited longer, starts (B is listed first).
	rn.finish(copies[0], 0, saidJSON(copies[0], "5e5e", ""))
	tick(t, r)
	if s := st.get(t, sidA); s.Tier != TierCold {
		t.Fatalf("A: %+v", s)
	}
	copies = jobsOf(rn, "copy-")
	if len(copies) != 2 || !strings.Contains(copies[1], sidC) {
		t.Fatalf("next: %v", copies)
	}
	if s := st.get(t, sidC); s.Tiering == nil || s.Tiering.Op != OpCopy || s.Tiering.Tries != 1 || s.Tiering.Wait != "" {
		t.Fatalf("C started as its first try: %+v", s.Tiering)
	}
	rn.finish(copies[1], 0, saidJSON(copies[1], "5e5f", ""))
	tick(t, r)
	copies = jobsOf(rn, "copy-")
	if len(copies) != 3 || !strings.Contains(copies[2], sidB) {
		t.Fatalf("last: %v", copies)
	}
	if f := st.eventsOf(KindColdFailed); len(f) != 0 {
		t.Fatalf("a wait counted as a failure: %v", f)
	}

	// Two at once, by the value.
	r2, _, rn2, c2 := setup(hot(finished, id(sidA)), hot(finished, id(sidB)), hot(finished, id(sidC)))
	r2.Params.TierJobs = 2
	c2.add(56 * time.Minute)
	tick(t, r2)
	if n := len(jobsOf(rn2, "copy-")); n != 2 {
		t.Fatalf("with tierJobs 2: %d copies", n)
	}
}

// R6: archives and forgets take the store's places too.
func TestR6_ArchivesAndForgetsWaitTheirTurn(t *testing.T) {
	archiving := func(s *Session) {
		finished(s)
		coldCopy(s)
		s.TaskEnded = t0.Add(-15 * 24 * time.Hour)
	}
	r, st, rn, _ := setup(hot(id(sidA), archiving), hot(id(sidB), archived, func(s *Session) { s.Archive.At = t0.Add(-200 * 24 * time.Hour) }))
	tick(t, r)
	if a, f := jobsOf(rn, "archive-"), jobsOf(rn, "forget-"); len(a) != 1 || len(f) != 0 {
		t.Fatalf("archive %v forget %v", a, f)
	}
	if w := st.eventsOf(KindWaiting); !slices.Equal(w, []string{KindWaiting + " " + sidB}) || st.detail(KindWaiting)["op"] != OpForget {
		t.Fatalf("waiting: %v %v", w, st.detail(KindWaiting))
	}
}

// R6: a restore goes first: a wake waits for it. Past the places, a wake's
// restore waits, on record, ahead of every copy that waited longer; the
// wake is told so at once (review S1: the dispatcher starts one task at a
// time), Run starts the restore in its turn, and the wake, asking again,
// has its volume once its restore has run.
func TestR6_ARestoreGoesFirst(t *testing.T) {
	r, st, rn, c := setup(hot(finished, id(sidA)), hot(finished, id(sidB)), hot(finished, id(sidX), coldCopy))
	rn.onResult = func(name string) {
		if strings.HasPrefix(name, "restore-") {
			rn.finish(name, 0, saidJSON("x", "5e5e", ""))
		}
	}
	c.add(56 * time.Minute)
	tick(t, r) // A copies, B waits
	copyA := rn.last(t, "copy-")
	c.add(time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := r.Ensure(ctx, sidX); !errors.Is(err, ErrTurn) || !strings.Contains(err.Error(), "since 2026-12-05T08:57:00Z") {
		t.Fatalf("a wake while the place is taken: %v", err)
	}
	if w := st.eventsOf(KindWaiting); len(w) != 2 {
		t.Fatalf("the restore did not wait: %v", st.kinds())
	}
	if d := st.detail(KindWaiting); d["op"] != OpRestore {
		t.Fatalf("the restore's wait: %v", d)
	}
	if n := len(jobsOf(rn, "restore-")); n != 0 {
		t.Fatalf("a restore started past the places: %d", n)
	}
	if s := st.get(t, sidX); s.Tier != TierCold || s.Tiering == nil || s.Tiering.Wait != OpRestore {
		t.Fatalf("the wake's restore on record: %+v", s.Tiering)
	}
	// Asked again while it waits: said at once, before a poll, and with no
	// session's record but its own read.
	lists := st.lists
	r.Params.Poll = time.Hour
	began := time.Now()
	if _, err := r.Ensure(ctx, sidX); !errors.Is(err, ErrTurn) || time.Since(began) > time.Second || st.lists != lists {
		t.Fatalf("a wake asking again: %v, in %s, %d lists", err, time.Since(began), st.lists-lists)
	}
	r.Params.Poll = time.Millisecond
	if w := st.eventsOf(KindWaiting); len(w) != 2 {
		t.Fatalf("the wait said again: %v", w)
	}

	// A's copy ends: the restore, not B's copy that waited longer.
	rn.finish(copyA, 0, saidJSON(copyA, "5e5e", ""))
	tick(t, r)
	if n := len(jobsOf(rn, "restore-")); n != 1 {
		t.Fatalf("the restore was not started in its turn: %v", rn.made)
	}
	if vol, err := r.Ensure(ctx, sidX); err != nil || vol != "session-"+sidX+"-1" {
		t.Fatalf("the wake: %q %v", vol, err)
	}
	if n := len(jobsOf(rn, "copy-")); n != 1 {
		t.Fatalf("B's copy started before the restore: %v", rn.made)
	}
	if s := st.get(t, sidX); s.Tier != TierHot || s.Tiering != nil {
		t.Fatalf("restored: %+v %+v", s, s.Tiering)
	}
	tick(t, r)
	if copies := jobsOf(rn, "copy-"); len(copies) != 2 || !strings.Contains(copies[1], sidB) {
		t.Fatalf("B after the restore: %v", copies)
	}
}

// R6: a wake that gives up waiting leaves its restore on record, which Run
// starts in its turn, first; a dispatcher started again (a new reconciler
// over the same records) keeps the queue: the restore, then the copy that
// waited longest.
func TestR6_TheQueueOutlivesARestart(t *testing.T) {
	later := func(s *Session) { s.LastRequest = t0 }
	r, st, rn, c := setup(hot(finished, id(sidA)), hot(finished, id(sidB), later), hot(finished, id(sidC)), hot(finished, id(sidX), coldCopy))
	c.add(56 * time.Minute)
	tick(t, r) // A copies, C waits
	c.add(10 * time.Minute)
	tick(t, r) // B waits, behind C
	if _, err := r.Ensure(context.Background(), sidX); !errors.Is(err, ErrTurn) {
		t.Fatalf("a wake while the place is taken: %v", err)
	}
	if s := st.get(t, sidX); s.Tiering == nil || s.Tiering.Wait != OpRestore {
		t.Fatalf("the restore not on record: %+v", s.Tiering)
	}
	copyA := rn.last(t, "copy-")

	r2 := &Reconciler{Store: st, Runner: rn, Params: r.Params, Now: r.Now}
	rn.finish(copyA, 0, saidJSON(copyA, "5e5e", ""))
	tick(t, r2)
	restores := jobsOf(rn, "restore-")
	if len(restores) != 1 || !strings.Contains(restores[0], sidX) || len(jobsOf(rn, "copy-")) != 1 {
		t.Fatalf("after the restart, the restore first: %v", rn.made)
	}
	rn.finish(restores[0], 0, saidJSON("x", "5e5e", ""))
	tick(t, r2)
	if s := st.get(t, sidX); s.Tier != TierHot {
		t.Fatalf("restored by Run: %+v", s)
	}
	copies := jobsOf(rn, "copy-")
	if len(copies) != 2 || !strings.Contains(copies[1], sidC) {
		t.Fatalf("then C, which waited longest: %v", copies)
	}
}

// A restore that waited and cannot have a volume lets go of its place in
// the queue, on record: it does not hold the store's other steps.
func TestR6_AWaitingRestoreWithNoVolumeLetsGo(t *testing.T) {
	r, st, rn, c := setup(hot(finished, id(sidA)), hot(finished, id(sidB)), hot(finished, id(sidX), coldCopy))
	c.add(56 * time.Minute)
	tick(t, r)
	if _, err := r.Ensure(context.Background(), sidX); !errors.Is(err, ErrTurn) {
		t.Fatal(err)
	}
	rn.mu.Lock()
	rn.volumeErr = errors.New("no room for a volume")
	rn.mu.Unlock()
	copyA := rn.last(t, "copy-")
	rn.finish(copyA, 0, saidJSON(copyA, "5e5e", ""))
	if err := r.Tick(context.Background()); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("the tick: %v", err)
	}
	if s := st.get(t, sidX); s.Tiering == nil || s.Tiering.Wait != "" || len(st.eventsOf(KindRestoreFailed)) != 1 {
		t.Fatalf("the restore still waits: %+v %v", s.Tiering, st.kinds())
	}
	tick(t, r)
	if copies := jobsOf(rn, "copy-"); len(copies) != 2 || !strings.Contains(copies[1], sidB) {
		t.Fatalf("B: %v", copies)
	}
}

// R6, review S2: a restore that waits for a session that has ended since
// (its task finished or was cancelled: no wake waits for it) is let go of,
// on record, and not run: it holds no place, and the copy behind it runs.
// The session resumed for a follow-up, its wake asks again.
func TestR6_AnEndedSessionsRestoreLetsGo(t *testing.T) {
	r, st, rn, c := setup(hot(finished, id(sidA)), hot(finished, id(sidB)), hot(finished, id(sidX), coldCopy))
	c.add(56 * time.Minute)
	tick(t, r) // A copies, B waits
	if _, err := r.Ensure(context.Background(), sidX); !errors.Is(err, ErrTurn) {
		t.Fatal(err)
	}
	st.mu.Lock()
	x := st.sessions[sidX]
	x.Ended = true
	st.sessions[sidX] = x
	st.mu.Unlock()
	if !orphanRestore(x) || restoreWanted(x) || Due(x, c.now(), r.Params) == OpRestore {
		t.Fatalf("an ended session's restore still wanted: %+v", x.Tiering)
	}
	if q := newTurns([]Session{x}, 1); len(q.restores) != 0 {
		t.Fatalf("an ended session's restore holds a place: %+v", q)
	}
	if ok, why := newTurns([]Session{x}, 1).may(st.get(t, sidB), OpCopy, c.now()); !ok {
		t.Fatalf("a copy behind an ended session's restore: %q", why)
	}
	copyA := rn.last(t, "copy-")
	rn.finish(copyA, 0, saidJSON(copyA, "5e5e", ""))
	tick(t, r)
	if n := len(jobsOf(rn, "restore-")); n != 0 {
		t.Fatalf("an ended session was restored: %v", rn.made)
	}
	if copies := jobsOf(rn, "copy-"); len(copies) != 2 || !strings.Contains(copies[1], sidB) {
		t.Fatalf("B, not behind the ended session's restore: %v", copies)
	}
	if s := st.get(t, sidX); s.Tier != TierCold || s.Tiering == nil || s.Tiering.Wait != "" || len(st.eventsOf(KindWaitEnded)) != 1 {
		t.Fatalf("the ended session's restore still waits: %+v %v", s.Tiering, st.kinds())
	}
	tick(t, r)
	if n := len(st.eventsOf(KindWaitEnded)); n != 1 {
		t.Fatalf("let go of %d times", n)
	}
	// Resumed for a follow-up: its wake asks anew, and waits behind B.
	st.mu.Lock()
	x = st.sessions[sidX]
	x.Ended = false
	st.sessions[sidX] = x
	st.mu.Unlock()
	if _, err := r.Ensure(context.Background(), sidX); !errors.Is(err, ErrTurn) {
		t.Fatalf("the follow-up's wake: %v", err)
	}
	if s := st.get(t, sidX); !restoreWanted(s) || !s.Tiering.Waiting.Equal(c.now()) {
		t.Fatalf("the follow-up's restore: %+v", s.Tiering)
	}
}

// A restore that waits goes before any other step even where a place is
// free (its wake's Ensure may hold its lock while Run looks), and restores
// go in the order they were asked for.
func TestR6_TurnsPutRestoresFirst(t *testing.T) {
	waiting := func(id string, at time.Time) Session {
		return hot(finished, func(s *Session) { s.ID = id }, coldCopy, func(s *Session) { s.Tiering = &Tiering{Wait: OpRestore, Waiting: at} })
	}
	q := newTurns([]Session{waiting(sidB, t0.Add(time.Minute)), hot(func(s *Session) {
		s.ID, s.Tiering = sidC, &Tiering{Op: OpCopy, Started: t0}
	})}, 2)
	if q.running != 1 || len(q.restores) != 1 {
		t.Fatalf("turns: %+v", q)
	}
	if ok, why := q.may(hot(finished, id(sidA)), OpCopy, t0); ok || !strings.Contains(why, "restore") {
		t.Fatalf("a copy beside a waiting restore: %v %q", ok, why)
	}
	if ok, _ := q.may(waiting(sidA, t0.Add(2*time.Minute)), OpRestore, t0.Add(3*time.Minute)); ok {
		t.Fatal("a restore asked later went first")
	}
	if ok, _ := q.may(waiting(sidX, t0), OpRestore, t0.Add(3*time.Minute)); !ok {
		t.Fatal("the restore asked first waits")
	}
	q.took(waiting(sidB, t0.Add(time.Minute)))
	if ok, why := q.may(hot(finished, id(sidA)), OpCopy, t0); ok || !strings.Contains(why, "2 of the 2") {
		t.Fatalf("past the places: %v %q", ok, why)
	}
	// A copy's wait from before a wake is over: due again, it waits anew.
	s := hot(finished, func(s *Session) {
		s.Tiering = &Tiering{Wait: OpCopy, Waiting: t0}
		s.LastWake = t0.Add(time.Minute)
	})
	if !waitingSince(s, OpCopy).IsZero() {
		t.Fatal("a wait from before a wake still counts")
	}
}

func TestTierJobsFromEnv(t *testing.T) {
	env := map[string]string{"DISPATCHER_SESSION_TIER_JOBS": "3"}
	if p, err := FromEnv(func(k string) string { return env[k] }); err != nil || p.TierJobs != 3 {
		t.Fatalf("%d %v", p.TierJobs, err)
	}
	if p, err := FromEnv(func(string) string { return "" }); err != nil || p.TierJobs != 1 {
		t.Fatalf("the default: %d %v", p.TierJobs, err)
	}
	for _, v := range []string{"0", "-1", "two"} {
		env["DISPATCHER_SESSION_TIER_JOBS"] = v
		if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
			t.Errorf("tierJobs %q taken", v)
		}
	}
}
