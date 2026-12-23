package memory

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Consolidation reads the library in parts, and over as many nights as it
// takes (ADR new-library-in-parts). A night reads first what is new since
// the last one (entries written, or flagged, after the last it read), and
// then the older entries from where the last night stopped, round and round.
// Where a night stopped is a place, which it marks as read when it is done:
// what is not marked is read again, so nothing is passed over in silence.

// place is how far the library has been read. New is the newest of the new
// entries read (its newKey), Old the last of the older ones (its ID). While
// a night reads, the place also says that every older entry has been read
// (All: the round ends at the entry it began after, so Old alone does not
// tell), and how many characters the night has been given (Read).
type place struct {
	New, Old string
	All      bool
	Read     int
}

func (p place) String() string {
	if p == (place{}) {
		return ""
	}
	s := p.New + "," + p.Old
	if p.All {
		s += ",all"
	}
	if p.Read > 0 {
		s += "+" + strconv.Itoa(p.Read)
	}
	return s
}

// mark is the place without what only the night that reads needs.
func (p place) mark() place { return place{New: p.New, Old: p.Old} }

var placeForm = regexp.MustCompile(`^(\d{8}T\d{6}\.\d{9}\.(\d{8}-\d{6}-[0-9a-z]+))?,(\d{8}-\d{6}-[0-9a-z]+)?(,all)?(?:\+(\d{1,12}))?$`)

// parsePlace reads a place. One that names an entry the library does not
// have is refused: marked as read, it would pass over whatever lies before.
func (s *Store) parsePlace(text string) (place, error) {
	if text == "" {
		return place{}, nil
	}
	m := placeForm.FindStringSubmatch(text)
	if m == nil {
		return place{}, fmt.Errorf("%w: %q is not a place in the library: give it as `cmem consolidate entries` printed it", ErrInvalid, text)
	}
	if _, ok := s.entries[m[3]]; m[3] != "" && !ok {
		return place{}, fmt.Errorf("%w: %q is not a place in the library: it has no entry %s", ErrInvalid, text, m[3])
	}
	if e, ok := s.entries[m[2]]; m[2] != "" {
		// Its time too: a digit mistyped there would pass over a month.
		known := ok && m[1] == keyAt(e.CreatedAt, e.ID)
		for _, f := range s.flags[m[2]] {
			known = known || ok && m[1] == keyAt(f.CreatedAt, e.ID)
		}
		if !known {
			return place{}, fmt.Errorf("%w: %q is not a place in the library: no entry %s was written or flagged at that time", ErrInvalid, text, m[2])
		}
	}
	read, _ := strconv.Atoi(m[5])
	return place{New: m[1], Old: m[3], All: m[4] != "", Read: read}, nil
}

// newKey orders entries by when they last gave consolidation something to
// look at: when they were written, or last flagged.
func newKey(e Entry) string {
	at := e.CreatedAt
	for _, f := range e.Flags {
		if f.CreatedAt.After(at) {
			at = f.CreatedAt
		}
	}
	return keyAt(at, e.ID)
}

func keyAt(at time.Time, id string) string {
	return at.UTC().Format("20060102T150405.000000000") + "." + id
}

// Reading is a night's mark: the library is read up to Place.
type Reading struct {
	At    time.Time `json:"at"`
	Place string    `json:"place"`
}

// LibraryPart is one part of the library, in the order a night reads it.
type LibraryPart struct {
	Entries []Entry `json:"entries"`
	// Near are, for an entry of the part, the current entries closest to it
	// that are not in the part, closest first, with the opening of each.
	Near map[string][]Entry `json:"near,omitempty"`
	// Place is where this part ends: what the next part begins from, and
	// what a night that stops here marks as read.
	Place string `json:"place"`
	Read  int    `json:"read"` // about how many characters the night has been given, with this part
	// Since is the last night's mark; none where nothing was marked yet.
	Since *Reading `json:"since,omitempty"`
	Total int      `json:"total"` // current entries
	New   int      `json:"new"`   // how many of this part are new since the last mark
	Left  int      `json:"left"`  // how many entries this night has not been given
}

// LibraryPart returns the part of the library that begins at from (empty:
// where the last night stopped), of about size characters as it is listed,
// with at most limit characters of each entry's text; at least one entry,
// where any is left. Beside each stand the closest entries that lie outside
// the part, so that two that say the same thing, or disagree, are seen
// together wherever they are.
func (s *Store) LibraryPart(from string, size, limit int) (LibraryPart, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	at, err := s.parsePlace(from)
	if err != nil {
		return LibraryPart{}, fmt.Errorf("memory: read: %w", err)
	}
	var start place
	out := LibraryPart{Near: map[string][]Entry{}}
	if s.reading != nil {
		start, _ = s.parsePlace(s.reading.Place)
		mark := *s.reading
		out.Since = &mark
	}
	if from == "" {
		at = start
	}
	// Once the older entries are begun, what came in meanwhile is the next
	// night's.
	begun := at.All || at.Old != start.Old
	var fresh, older []Entry
	for _, e := range s.entries {
		if !s.current(e, time.Time{}) {
			continue
		}
		out.Total++
		e = s.view(e)
		switch key := newKey(e); {
		case key <= start.New:
			older = append(older, e)
		case key > at.New && !begun:
			fresh = append(fresh, e)
		}
	}
	slices.SortFunc(fresh, func(a, b Entry) int { return cmp.Compare(newKey(a), newKey(b)) })
	// The older entries begin after the last night's last, and end with it.
	turn := func(id string) string {
		if id > start.Old {
			return "0" + id
		}
		return "1" + id
	}
	slices.SortFunc(older, func(a, b Entry) int { return cmp.Compare(turn(a.ID), turn(b.ID)) })
	if begun {
		older = slices.DeleteFunc(older, func(e Entry) bool { return at.All || turn(e.ID) <= turn(at.Old) })
	}
	queue := append(fresh, older...)
	in := map[string]bool{}
	used := 0
	for i, whole := range queue {
		e := whole.Part(0, limit)
		n := listed(e) + len(s.near(e.ID, nil))*(nearText+90)
		if i > 0 && used+n > size {
			break
		}
		used += n
		in[e.ID] = true
		out.Entries = append(out.Entries, e)
		if i < len(fresh) {
			at.New = newKey(whole)
			out.New++
		} else {
			at.Old = e.ID
		}
	}
	for _, e := range out.Entries {
		for _, n := range s.near(e.ID, in) {
			out.Near[e.ID] = append(out.Near[e.ID], n.Part(0, nearText))
		}
	}
	out.Left = len(queue) - len(out.Entries)
	at.All, at.Read = out.Left == 0, at.Read+used
	out.Place, out.Read = at.String(), at.Read
	return out, nil
}

const (
	nearBar     = 0.15 // how alike two entries' openings are, at least
	nearLimit   = 3    // how many close entries are shown beside one
	nearText    = 200  // how much of each
	nearListed  = 90   // the rest of its line
	entryListed = 250  // an entry's heading and sources
)

// near returns the current entries closest to one, closest first, but for
// those in without. The bar is under the one a new note is held at (similar):
// there a needless question costs an agent a turn, here a line; and two
// entries that disagree share their subject and not all their words. Scope
// does not count: the same lesson in two repositories is one of the things
// consolidation looks for.
func (s *Store) near(id string, without map[string]bool) []Entry {
	type hit struct {
		entry Entry
		score float64
	}
	var hits []hit
	for other, e := range s.entries {
		if other == id || without[other] || !s.current(e, time.Time{}) {
			continue
		}
		if score := s.corpus.alike(id, other); score >= nearBar {
			hits = append(hits, hit{e, score})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		if a.score != b.score {
			return cmp.Compare(b.score, a.score)
		}
		return newestFirst(a.entry, b.entry)
	})
	var out []Entry
	for _, h := range hits[:min(nearLimit, len(hits))] {
		out = append(out, s.view(h.entry))
	}
	return out
}

// LongEntries returns, in parts, the current entries of more than over
// characters, shortest first: the documents distilling chooses from. A part
// begins after the entry from, and is of about size characters as listed.
func (s *Store) LongEntries(over int, from string, size, limit int) (LibraryPart, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	after, ok := s.entries[from]
	if from != "" && !ok {
		return LibraryPart{}, fmt.Errorf("memory: read: %w: there is no entry %s", ErrInvalid, from)
	}
	order := func(a, b Entry) int {
		if d := cmp.Compare(utf8.RuneCountInString(a.Text), utf8.RuneCountInString(b.Text)); d != 0 {
			return d
		}
		return cmp.Compare(a.ID, b.ID)
	}
	var out LibraryPart
	var long []Entry
	for _, e := range s.entries {
		if s.current(e, time.Time{}) && utf8.RuneCountInString(e.Text) > over {
			out.Total++
			if from == "" || order(e, after) > 0 {
				long = append(long, s.view(e))
			}
		}
	}
	slices.SortFunc(long, order)
	for i, e := range long {
		e = e.Part(0, limit)
		if out.Read += listed(e); i > 0 && out.Read > size {
			break
		}
		out.Entries = append(out.Entries, e)
		out.Place = e.ID
	}
	out.Left = len(long) - len(out.Entries)
	return out, nil
}

// listed is about how many characters an entry takes in a listing.
func listed(e Entry) int {
	n := utf8.RuneCountInString(e.Text) + 250 // its heading and sources
	for _, f := range e.Flags {
		n += utf8.RuneCountInString(f.Reason) + 80
	}
	return n
}

// The marks are a working file beside the library, as the refusals are, and
// not part of it: they say what was read, not what is known. Without the
// file, reading begins at the oldest entry.
func (s *Store) readingLog() string { return filepath.Join(s.lib.dir, ".cmem", "readings.jsonl") }

// MarkRead records that the library is read up to a place.
func (s *Store) MarkRead(at string) (Reading, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.parsePlace(at)
	if err == nil && p.mark() == (place{}) {
		err = fmt.Errorf("%w: give the place `cmem consolidate entries` printed at the end of the last part read", ErrInvalid)
	}
	if err != nil {
		return Reading{}, fmt.Errorf("memory: mark as read: %w", err)
	}
	r := Reading{At: time.Now().UTC(), Place: p.mark().String()}
	if err := os.MkdirAll(filepath.Dir(s.readingLog()), 0o755); err != nil {
		return Reading{}, fmt.Errorf("memory: mark as read: %w", err)
	}
	f, err := os.OpenFile(s.readingLog(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		err = json.NewEncoder(f).Encode(r)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return Reading{}, fmt.Errorf("memory: mark as read: %w", err)
	}
	s.reading = &r
	return r, nil
}

func (s *Store) loadReading() {
	data, err := os.ReadFile(s.readingLog())
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		var r Reading
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if _, err := s.parsePlace(r.Place); err == nil && r.Place != "" {
			s.reading = &r
		}
	}
}
