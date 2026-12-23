package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// madeUp is a library of n entries about unlike things.
func madeUp(t *testing.T, s *Store, n int) (ids []string) {
	t.Helper()
	ep := mustEpisode(t, s, OutcomePassed)
	for i := range n {
		w := func(k int) string { return fmt.Sprintf("word%c%c%d", 'a'+i%26, 'a'+i/26, k) }
		ids = append(ids, mustAdd(t, s, fmt.Sprintf("%s %s: %s %s with %s.", w(1), w(2), w(3), w(4), w(5)), ep).ID)
	}
	return ids
}

// night reads parts of size until enough of them or the end, and returns
// the entries in the order read and the last part.
func night(t *testing.T, s *Store, size, enough int) (read []string, last LibraryPart) {
	t.Helper()
	from := ""
	for n := 0; n < enough; n++ {
		part, err := s.LibraryPart(from, size, 600)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range part.Entries {
			read = append(read, e.ID)
		}
		last, from = part, part.Place
		if part.Left == 0 {
			break
		}
	}
	return read, last
}

func TestM4_TheLibraryIsReadInPartsAndEveryEntryOnce(t *testing.T) {
	s := newStore(t)
	ids := madeUp(t, s, 30)
	read, last := night(t, s, 2000, 100)
	if !equal(read, ids) || last.Left != 0 || last.Total != 30 {
		t.Fatalf("read %d of %d, left %d", len(read), len(ids), last.Left)
	}
	// Asked again from the end, there is nothing more, not a second round.
	if part, err := s.LibraryPart(last.Place, 2000, 600); err != nil || len(part.Entries) != 0 || part.Left != 0 {
		t.Errorf("after the last part: %d entries, %d left, %v", len(part.Entries), part.Left, err)
	}
	// An entry larger than a part is a part by itself.
	if part, err := s.LibraryPart("", 1, 600); err != nil || len(part.Entries) != 1 {
		t.Errorf("a part smaller than an entry holds %d entries, %v", len(part.Entries), err)
	}
}

func TestM4_ANightThatCannotReadItAllIsTakenUpWhereItStopped(t *testing.T) {
	s := newStore(t)
	ids := madeUp(t, s, 30)
	mark := func(last LibraryPart) {
		t.Helper()
		if _, err := s.MarkRead(last.Place); err != nil {
			t.Fatal(err)
		}
		// The mark outlives the service.
		again, err := Open(s.lib.dir)
		if err != nil {
			t.Fatal(err)
		}
		s = again
	}
	first, last := night(t, s, 2000, 2)
	if !equal(first, ids[:len(first)]) || last.Left != 30-len(first) || last.Since != nil {
		t.Fatalf("the first night read %v, left %d", first, last.Left)
	}
	// Not marked: read again, never passed over.
	if again, _ := night(t, s, 2000, 2); !equal(again, first) {
		t.Errorf("a night that marked nothing is not read again: %v", again)
	}
	mark(last)

	// What was flagged after it was read comes again with what is new. The
	// second night goes on to the end, and then round to what the first read.
	if err := s.Flag(ids[0], OriginWorker, "out of date"); err != nil {
		t.Fatal(err)
	}
	second, last := night(t, s, 2000, 100)
	round := slices.Sorted(slices.Values(ids[1:len(first)])) // the older ones go by ID
	want := append(append(slices.Clone(ids[len(first):]), ids[0]), round...)
	if !equal(second, want) || last.Since == nil {
		t.Fatalf("the second night read\n%v, want\n%v", second, want)
	}
	mark(last)

	// All read and marked: new entries first, then the older ones round and
	// round, a part a night, until each has been read again.
	fresh := madeUp(t, s, 1)
	seen := map[string]bool{}
	for n := 0; len(seen) < 31; n++ {
		if n > 20 {
			t.Fatalf("after %d nights %d of 31 entries were read", n, len(seen))
		}
		read, last := night(t, s, 2000, 1)
		if n == 0 && read[0] != fresh[0] {
			t.Errorf("the new entry is not read first: %v", read)
		}
		for _, id := range read {
			if seen[id] && id != fresh[0] && len(seen) < 25 {
				t.Errorf("night %d read %s a second time before the round was done", n, id)
			}
			seen[id] = true
		}
		mark(last)
	}

	// What comes in while a night reads the older ones is the next night's.
	part, err := s.LibraryPart("", 2000, 600)
	if err != nil {
		t.Fatal(err)
	}
	late := mustAdd(t, s, "Written while the night was reading.", mustEpisode(t, s, OutcomePassed))
	rest, last := night(t, s, 2000, 0)
	for from := part.Place; ; from = last.Place {
		if last, err = s.LibraryPart(from, 2000, 600); err != nil {
			t.Fatal(err)
		}
		rest = append(rest, texts(last.Entries)...)
		if last.Left == 0 {
			break
		}
	}
	if slices.Contains(rest, late.Text) {
		t.Error("an entry written during the older ones is read among them")
	}
	mark(last)
	if part, _ := s.LibraryPart("", 2000, 600); part.Entries[0].ID != late.ID {
		t.Errorf("the next night begins with %s, not with what came in during the last", part.Entries[0].ID)
	}
}

func TestM4_ADuplicateInAnotherPartStandsBesideTheEntry(t *testing.T) {
	s := newStore(t)
	ep := mustEpisode(t, s, OutcomePassed)
	one := mustAdd(t, s, "Deploys of the billing service need the feature flag ledger-v2 switched off first.", ep)
	madeUp(t, s, 30)
	other := mustAdd(t, s, "Switch the ledger-v2 feature flag off before you deploy billing.", ep)
	near := map[string][]string{}
	for from := ""; ; {
		part, err := s.LibraryPart(from, 2000, 600)
		if err != nil {
			t.Fatal(err)
		}
		for id, close := range part.Near {
			for _, n := range close {
				near[id] = append(near[id], n.ID)
			}
		}
		if from = part.Place; part.Left == 0 {
			break
		}
	}
	if !equal(near[one.ID], []string{other.ID}) || !equal(near[other.ID], []string{one.ID}) || len(near) != 2 {
		t.Errorf("close entries of other parts: %v", near)
	}
	// In one part, neither is said twice.
	if part, _ := s.LibraryPart("", 1_000_000, 600); len(part.Near) != 0 {
		t.Errorf("in one part: %v", part.Near)
	}
}

func TestM4_APlaceThatWasNotGivenIsRefused(t *testing.T) {
	s := newStore(t)
	madeUp(t, s, 3)
	_, last := night(t, s, 1, 2)
	good, err := s.parsePlace(last.Place)
	if err != nil {
		t.Fatal(err)
	}
	_, id, _ := strings.Cut(good.New[len("20060102T150405."):], ".")
	for name, at := range map[string]string{
		"no place":              "",
		"words":                 "the end",
		"an unknown entry":      ",20200101-000000-aaaa",
		"another time":          "20991231T235959.999999999." + id + ",",
		"one of no entry":       keyAt(time.Now(), "20200101-000000-aaaa") + ",",
		"a place and something": last.Place + " x",
	} {
		if _, err := s.MarkRead(at); err == nil {
			t.Errorf("%s (%q) is marked as read", name, at)
		}
	}
	if s.reading != nil {
		t.Errorf("a refused place is kept: %v", s.reading)
	}
}

func TestM4_LongEntriesAreListedShortestFirst(t *testing.T) {
	s := newStore(t)
	ep := mustEpisode(t, s, OutcomePassed)
	var want []string
	for _, n := range []int{300, 200, 100} {
		want = append([]string{mustAdd(t, s, "Notes. "+strings.Repeat(fmt.Sprintf("line%d of them. ", n), n), ep).ID}, want...)
	}
	madeUp(t, s, 5)
	var got []string
	for from := ""; ; {
		part, err := s.LongEntries(1000, from, 1, 600)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range part.Entries {
			got = append(got, e.ID)
		}
		if from = part.Place; part.Left == 0 {
			break
		}
	}
	if !equal(got, want) {
		t.Errorf("long entries: %v, want %v", got, want)
	}
}
