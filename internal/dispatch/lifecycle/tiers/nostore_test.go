package tiers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// With no store (copies paused by taking DISPATCHER_SESSION_REPOSITORY
// away), a step on the store in flight whose Job was deleted by hand is
// not made again: it is given up, on record, and the session keeps what
// it had. With the store set, the Job is made again as before.

// lose deletes a Job as the host would, by hand: no record of it is kept.
func (r *fakeRunner) lose(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.jobs, name)
	delete(r.results, name)
}

// noStore is r as a dispatcher restarted with no store.
func noStore(r *Reconciler) *Reconciler {
	p := r.Params
	p.Repository = ""
	return &Reconciler{Store: r.Store, Runner: r.Runner, Params: p, Now: r.Now}
}

func givenUp(t *testing.T, st *store, op string) map[string]any {
	t.Helper()
	d := st.detail(KindGivenUp)
	if d == nil || d["op"] != op {
		t.Fatalf("no %s given up on record: %v %v", op, st.kinds(), d)
	}
	return d
}

func TestNoStoreACopyWhoseJobWentIsGivenUp(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.lose(name)
	r2 := noStore(r)
	tick(t, r2)
	if !slices.Equal(rn.made, []string{name}) {
		t.Fatalf("made with no store: %v", rn.made)
	}
	if d := givenUp(t, st, OpCopy); d["job"] != name {
		t.Fatalf("given up: %v", d)
	}
	s := st.get(t, sid)
	if s.Tier != TierHot || s.Volume != "session-"+sid || s.Tiering != nil || s.Cold != nil || !rn.volumes[s.Volume] {
		t.Fatalf("not kept hot on its volume: %+v %+v", s, s.Tiering)
	}
	// Nothing more is made: with no store no copy is due.
	c.add(time.Hour)
	tick(t, r2)
	if !slices.Equal(rn.made, []string{name}) {
		t.Fatalf("made later with no store: %v", rn.made)
	}
	// A wake finds it hot, on its volume.
	if vol, err := r2.Ensure(context.Background(), sid); err != nil || vol != "session-"+sid {
		t.Fatalf("woken: %q %v", vol, err)
	}
}

// A copy whose Job is still there runs to its end, with no store as with
// one: only a Job that is not there is not made again.
func TestNoStoreACopyWhoseJobRunsIsRead(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	r2 := noStore(r)
	tick(t, r2)
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Op != OpCopy || slices.Contains(st.kinds(), KindGivenUp) {
		t.Fatalf("a running copy given up: %+v %v", s.Tiering, st.kinds())
	}
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r2)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" || !slices.Equal(rn.made, []string{name}) {
		t.Fatalf("its end not recorded: %+v, made %v", s, rn.made)
	}
}

func TestNoStoreAnArchiveIsGivenUp(t *testing.T) {
	cold := func(s *Session) {
		finished(s)
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}
	// Its fetch deleted by hand: not made again.
	r, st, rn, c := setup(hot(cold))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	scratch := rn.job(t, fetch).Scratch
	cp := st.get(t, sid).Tiering.Archive
	rn.lose(fetch)
	r2 := noStore(r)
	tick(t, r2)
	if !slices.Equal(rn.made, []string{fetch}) {
		t.Fatalf("made with no store: %v", rn.made)
	}
	if d := givenUp(t, st, OpArchive); d["job"] != fetch {
		t.Fatalf("given up: %v", d)
	}
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" || s.Archive != nil ||
		s.Tiering == nil || s.Tiering.Op != OpNone || s.Tiering.Archive != cp || s.Tiering.Tries != 0 {
		t.Fatalf("its cold copy not kept: %+v %+v", s, s.Tiering)
	}
	if rn.volumes[scratch] {
		t.Fatalf("its scratch volume left: deleted %v", rn.deleted)
	}

	// Its fetch ended, the next Job (the reduce) is not made either.
	r, st, rn, c = setup(hot(cold))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch = rn.last(t, "archive-")
	rn.finish(fetch, 0, "fetched")
	tick(t, noStore(r))
	if !slices.Equal(rn.made, []string{fetch}) {
		t.Fatalf("made with no store: %v", rn.made)
	}
	if d := givenUp(t, st, OpArchive); d["job"] != strings.TrimSuffix(fetch, "-fetch")+"-reduce" {
		t.Fatalf("given up: %v", d)
	}
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Tiering.Op != OpNone {
		t.Fatalf("its cold copy not kept: %+v %+v", s, s.Tiering)
	}
}

// A wake that waits for an archive in flight fails, with why, when the
// archive is given up for no store; no restore is made for it.
func TestNoStoreAWakeWaitingOnAnArchiveFails(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	rn.lose(fetch)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	vol, err := noStore(r).Ensure(ctx, sid)
	if !errors.Is(err, ErrNoStore) || vol != "" || !strings.Contains(err.Error(), "archive in flight was given up") ||
		!strings.Contains(err.Error(), "DISPATCHER_SESSION_REPOSITORY") || !strings.Contains(err.Error(), "cold copy is kept") {
		t.Fatalf("the wake: %q %v", vol, err)
	}
	if !slices.Equal(rn.made, []string{fetch}) {
		t.Fatalf("made: %v", rn.made)
	}
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" {
		t.Fatalf("its cold copy not kept: %+v", s)
	}
	givenUp(t, st, OpArchive)
}

func TestNoStoreAForgetIsGivenUp(t *testing.T) {
	// By the tick.
	r, st, rn, c := setup(hot(archived))
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	forget := rn.last(t, "forget-")
	rn.lose(forget)
	tick(t, noStore(r))
	if !slices.Equal(rn.made, []string{forget}) {
		t.Fatalf("made with no store: %v", rn.made)
	}
	givenUp(t, st, OpForget)
	if s := st.get(t, sid); s.Tier != TierArchive || s.Archive == nil || s.Archive.Snapshot != "a4a4a4a4" || !s.Archive.Forgotten.IsZero() || s.Tiering != nil {
		t.Fatalf("its archive not kept: %+v %+v", s, s.Tiering)
	}

	// By a wake that waits for it: it fails, with why.
	r, st, rn, c = setup(hot(archived))
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	forget = rn.last(t, "forget-")
	rn.lose(forget)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := noStore(r).Ensure(ctx, sid); !errors.Is(err, ErrNoStore) || !strings.Contains(err.Error(), "forget in flight was given up") ||
		!strings.Contains(err.Error(), "archive is kept") {
		t.Fatalf("the wake: %v", err)
	}
	if !slices.Equal(rn.made, []string{forget}) {
		t.Fatalf("made: %v", rn.made)
	}
	if s := st.get(t, sid); s.Tier != TierArchive || s.Archive == nil {
		t.Fatalf("its archive not kept: %+v", s)
	}
}

// With the store set, a Job deleted by hand is made again, for each step
// (a copy's: TestR6_CopyJobLostIsMadeAgain).
func TestWithAStoreAJobDeletedByHandIsMadeAgain(t *testing.T) {
	r, st, rn, c := setup(hot(archived))
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	forget := rn.last(t, "forget-")
	rn.lose(forget)
	tick(t, r)
	if !slices.Equal(rn.made, []string{forget, forget}) || slices.Contains(st.kinds(), KindGivenUp) {
		t.Fatalf("a forget's Job not made again: %v %v", rn.made, st.kinds())
	}

	r, st, rn, c = setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	rn.lose(fetch)
	tick(t, r)
	if !slices.Equal(rn.made, []string{fetch, fetch}) || slices.Contains(st.kinds(), KindGivenUp) {
		t.Fatalf("an archive's Job not made again: %v %v", rn.made, st.kinds())
	}
}

// A copy given up with no store (its Job stopped by hand while copies were
// paused), after a try that kept a copy it could not read back, is copied
// again once the store is set: under a new name, its Job made at once (the
// given-up step leaves no backoff).
func TestNoStoreACopyGivenUpIsCopiedAgainWithTheStore(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	first := rn.last(t, "copy-")
	rn.finish(first, 1, "session-tier: the copy abc cannot be read back; restic said: context canceled")
	tick(t, r)
	c.add(15 * time.Minute)
	tick(t, r)
	second := rn.last(t, "copy-")
	if second == first {
		t.Fatalf("not tried again: %v", rn.made)
	}
	rn.lose(second)
	tick(t, noStore(r))
	givenUp(t, st, OpCopy)
	c.add(time.Minute)
	tick(t, r)
	third := rn.last(t, "copy-")
	if third == second || len(rn.made) != 3 {
		t.Fatalf("not copied again with the store: %v", rn.made)
	}
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Op != OpCopy || s.Tiering.Ref != third || s.Tiering.Copy != third {
		t.Fatalf("the copy after the given-up one: %+v", s.Tiering)
	}
	rn.finish(third, 0, saidJSON(third, "5e5e", ""))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil {
		t.Fatalf("not cold after the copy made again: %+v", s)
	}
}
