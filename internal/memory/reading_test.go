package memory

import (
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// madeUp adds n entries about unlike things.
func madeUp(t *testing.T, s *Store, n int) (ids []string) {
	t.Helper()
	ep := mustEpisode(t, s, OutcomePassed)
	for range n {
		w := func(k int) string { return fmt.Sprintf("word%dx%d", len(s.entries), k) }
		ids = append(ids, mustAdd(t, s, fmt.Sprintf("%s %s: %s %s with %s.", w(1), w(2), w(3), w(4), w(5)), ep).ID)
	}
	return ids
}

const all = 1 << 30 // bytes: no limit

func part(t *testing.T, s *Store, place string, share, size int) LibraryPart {
	t.Helper()
	p, err := s.LibraryPart(place, true, share, size, 600)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func idsOf(p LibraryPart) (ids []string) {
	for _, e := range p.Entries {
		ids = append(ids, e.ID)
	}
	return ids
}

// night reads until the reading is done.
func night(t *testing.T, s *Store, share, size int) (read []string, last LibraryPart) {
	t.Helper()
	for {
		last = part(t, s, last.Next, share, size)
		if read = append(read, idsOf(last)...); last.Done {
			return read, last
		}
	}
}

func mark(t *testing.T, s *Store, place string) Mark {
	t.Helper()
	m, err := s.MarkRead(place)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func again(t *testing.T, s *Store) *Store {
	t.Helper()
	s, err := Open(s.lib.dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestM4_TheLibraryIsReadInPartsAndEveryEntryOnce(t *testing.T) {
	s := newStore(t)
	// An empty one is read, and marked, like any other.
	if p := part(t, s, "", all, 2000); !p.Done || p.Left != 0 || len(p.Entries) != 0 || mark(t, s, p.Place).Entries != 0 {
		t.Errorf("an empty library: %+v", p)
	}
	ids := madeUp(t, s, 30)
	read, last := night(t, s, all, 2000)
	if !equal(read, ids) || last.Left != 0 || last.Total != 30 {
		t.Fatalf("read %d of %d, left %d", len(read), len(ids), last.Left)
	}
	// An entry larger than a part is a part by itself.
	first := part(t, s, "", all, 1)
	if len(first.Entries) != 1 || first.Left != 29 {
		t.Errorf("a part smaller than an entry: %d entries, %d left", len(first.Entries), first.Left)
	}
	// An answer that was lost is given again, also after a restart, and
	// what it held is not passed over.
	second := part(t, s, first.Next, all, 2000)
	s = again(t, s)
	if lost := part(t, s, first.Next, all, 2000); !equal(idsOf(lost), idsOf(second)) || lost.Next != second.Next || len(second.Entries) < 2 {
		t.Errorf("a part asked for twice: %v, then %v", idsOf(second), idsOf(lost))
	}
}

func TestM4_ANightThatCannotReadItAllIsTakenUpByTheNext(t *testing.T) {
	s := newStore(t)
	ids := madeUp(t, s, 30)
	first, last := night(t, s, 4000, 2000)
	if !equal(first, ids[:len(first)]) || last.Left != 30-len(first) || len(first) < 5 || last.Left < 5 {
		t.Fatalf("the first night read %d, left %d", len(first), last.Left)
	}
	if _, err := s.LibraryPart(strings.Split(last.Place, ".")[0]+".9", true, 4000, 2000, 600); err == nil {
		t.Error("a reading that is done is given more")
	}
	// Not marked: read again.
	if twice, last := night(t, s, 4000, 2000); !equal(twice, first) || last.Since != nil {
		t.Errorf("a night that marked nothing is not read again: %v", twice)
	}
	if m := mark(t, s, last.Place); m.Entries != len(first) || m.Unread != 30-len(first) {
		t.Errorf("the mark says %+v", m)
	}
	s = again(t, s) // the mark outlives the service

	// What was flagged after it was read comes again, with what is unread.
	if err := s.Flag(ids[0], OriginWorker, "out of date"); err != nil {
		t.Fatal(err)
	}
	second, last := night(t, s, all, 2000)
	if want := append(slices.Clone(ids[len(first):]), ids[0]); !equal(second[:len(want)], want) || len(second) != 30 || last.Left != 0 {
		t.Fatalf("the second night read\n%v, first of them\n%v", second, want)
	}
	mark(t, s, last.Place)
	// A mark made late takes nothing back: all are still read.
	if m := mark(t, s, strings.Split(last.Place, ".")[0]+".1"); m.Unread != 0 {
		t.Errorf("an older mark made anew leaves %d unread", m.Unread)
	}
	// All read: what is new first, then those unread the longest.
	fresh := madeUp(t, s, 1)
	third, _ := night(t, s, 4000, 2000)
	if third[0] != fresh[0] {
		t.Errorf("the third night begins with %s, not with the new entry", third[0])
	}
	for _, id := range third[1:] {
		if slices.Index(second, id) > 20 {
			t.Errorf("the third night read %s, among the last the second read", id)
		}
	}
}

// What a run says it was given is what it was given, whatever changes while
// it reads and whoever else reads and marks.
func TestM4_ARunNeverSaysItReadWhatItWasNotGiven(t *testing.T) {
	s := newStore(t)
	ids := madeUp(t, s, 4)
	// Another run marks more than this one was given, in between.
	x := part(t, s, "", all, 1)
	y := part(t, s, "", all, 1)
	y = part(t, s, y.Next, all, 1)
	mark(t, s, y.Place)
	var got []string
	for p := x; ; p = part(t, s, p.Next, all, 1) {
		if got = append(got, idsOf(p)...); p.Done {
			break
		}
	}
	if slices.Sort(got); !equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("with another run between its parts it was given %v of %v", got, ids)
	}
	// Flagged, and written, between two parts.
	x = part(t, s, "", all, 1)
	rest := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == x.Entries[0].ID })
	if err := s.Flag(rest[0], OriginWorker, "wrong"); err != nil {
		t.Fatal(err)
	}
	late := madeUp(t, s, 1)
	p := part(t, s, x.Next, all, all)
	if !p.Done || p.Left != 0 || !slices.Contains(idsOf(p), late[0]) || !slices.Contains(idsOf(p), rest[0]) || len(p.Entries) != 4 {
		t.Errorf("after changes between its parts: %v, %d left", idsOf(p), p.Left)
	}

	rng := rand.New(rand.NewSource(11))
	for nightly := range 25 {
		had := map[string]bool{}
		var last LibraryPart
		for {
			last = part(t, s, last.Next, 2500, 900)
			for _, e := range last.Entries {
				had[e.ID+version(e)] = true
			}
			left := 0
			for _, e := range s.CurrentEntries(time.Time{}) {
				if !had[e.ID+version(e)] {
					left++
				}
			}
			if left != last.Left {
				t.Fatalf("night %d says %d left, and %d are", nightly, last.Left, left)
			}
			if last.Done {
				break
			}
			switch current := s.CurrentEntries(time.Time{}); rng.Intn(5) {
			case 0:
				madeUp(t, s, 1)
			case 1:
				s.Flag(current[rng.Intn(len(current))].ID, OriginWorker, "wrong")
			case 2:
				mark(t, s, part(t, s, "", 1500, 700).Place)
			case 3:
				s = again(t, s)
			}
		}
		if rng.Intn(4) > 0 {
			mark(t, s, last.Place)
		}
	}
	// Left alone, every entry is read within a few nights.
	for range 30 {
		_, last := night(t, s, 2500, 900)
		if mark(t, s, last.Place).Unread == 0 {
			return
		}
	}
	t.Error("some entries are never read")
}

func TestM4_ADuplicateInAnotherPartStandsBesideTheEntry(t *testing.T) {
	s := newStore(t)
	ep := mustEpisode(t, s, OutcomePassed)
	pairs := [][2]string{
		{"Deploys of the billing service need the feature flag ledger-v2 switched off first.", "Switch the ledger-v2 feature flag off before you deploy billing."},
		// A rule, and the same rule with much beside it.
		{"Prefer UTC timestamps.", "Prefer UTC timestamps. This applies to log messages, issue comments, incident reports, calendar invitations, filenames, changelogs, metrics dashboards, nightly builds and backup metadata."},
	}
	want := map[string]string{}
	var firsts, seconds []string
	for _, p := range pairs {
		firsts = append(firsts, mustAdd(t, s, p[0], ep).ID)
	}
	madeUp(t, s, 30)
	for i, p := range pairs {
		seconds = append(seconds, mustAdd(t, s, p[1], ep).ID)
		want[firsts[i]], want[seconds[i]] = seconds[i], firsts[i]
	}
	near := map[string]string{}
	for p := part(t, s, "", all, 2000); ; p = part(t, s, p.Next, all, 2000) {
		for id, close := range p.Near {
			for _, n := range close {
				near[id] += n.ID
			}
		}
		if p.Done {
			break
		}
	}
	if fmt.Sprint(near) != fmt.Sprint(want) {
		t.Errorf("close entries of other parts: %v, want %v", near, want)
	}
	// In one part, neither is said twice.
	if p := part(t, s, "", all, all); len(p.Near) != 0 {
		t.Errorf("in one part: %v", p.Near)
	}
}

func TestM4_APlaceThatWasNotGivenIsRefused(t *testing.T) {
	s := newStore(t)
	madeUp(t, s, 3)
	p := part(t, s, "", all, 1)
	for name, place := range map[string]string{
		"none": "", "words": "the end", "another reading": "aaaaaa.1", "the part after": p.Next, "part 0": p.Place[:7] + "0", "more": p.Place + " x",
	} {
		if _, err := s.MarkRead(place); err == nil {
			t.Errorf("%s (%q) is marked as read", name, place)
		}
	}
	if m := mark(t, s, p.Place); m.Unread != 2 {
		t.Errorf("one of three read leaves %d", m.Unread)
	}
	// A state that cannot be read is said, and all is read again.
	if err := os.WriteFile(s.readingsFile(), []byte(`{"read":`), 0o644); err != nil {
		t.Fatal(err)
	}
	s = again(t, s)
	if p := part(t, s, "", all, all); p.New != 3 || len(s.problems) != 1 {
		t.Errorf("without its state %d are unread, and it says %v", p.New, s.problems)
	}
}

func TestM4_LongEntriesAreListedShortestFirst(t *testing.T) {
	s := newStore(t)
	ep := mustEpisode(t, s, OutcomePassed)
	var want, got []string
	for _, n := range []int{300, 200, 100} {
		want = append([]string{mustAdd(t, s, "Notes. "+strings.Repeat(fmt.Sprintf("line%d of them. ", n), n), ep).ID}, want...)
	}
	madeUp(t, s, 5)
	for from := ""; ; {
		p, err := s.LongEntries(1000, from, all, 1, 600)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, idsOf(p)...)
		if from = p.Next; p.Done {
			break
		}
	}
	if !equal(got, want) {
		t.Errorf("long entries: %v, want %v", got, want)
	}
	// They have a share too, over all the parts.
	p, err := s.LongEntries(1000, "", 2200, 1, 600)
	if err != nil || p.Done || p.Left != 2 {
		t.Fatalf("the first within a share: %+v, %v", p, err)
	}
	if p, err = s.LongEntries(1000, p.Next, 2200, 1, 600); err != nil || !p.Done || p.Left != 1 || p.Next != "" || !equal(idsOf(p), want[1:2]) {
		t.Errorf("the last within a share: %v, %d left, done %v, %v", idsOf(p), p.Left, p.Done, err)
	}
}

// What others list does not push out a run's reading; and a mark for one
// that is no longer kept says what becomes of it, not to read it all again.
func TestM4_OthersListingsLeaveARunsReading(t *testing.T) {
	s := newStore(t)
	madeUp(t, s, 6)
	_, last := night(t, s, all, 300)
	for range 2 * keptReadings {
		if _, err := s.LibraryPart("", false, all, all, 600); err != nil {
			t.Fatal(err)
		}
	}
	if m := mark(t, s, last.Place); m.Entries != 6 || m.Unread != 0 {
		t.Errorf("marked %+v", m)
	}
	if len(s.readings.Open) != 1+keptReadings {
		t.Errorf("%d readings are kept", len(s.readings.Open))
	}
	for range keptReadings {
		part(t, s, "", all, all)
	}
	if _, err := s.MarkRead(last.Place); err == nil || strings.Contains(err.Error(), "begin again") || !strings.Contains(err.Error(), "no longer kept") {
		t.Errorf("a reading no longer kept: %v", err)
	}
}
