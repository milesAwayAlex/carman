package memory

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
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
// takes (ADR 0177). What a night was given is kept, entry
// by entry, as its reading; when the night has dealt with it, it marks the
// reading, and those entries are read. The next night is given what is not
// read first (never given, or written or flagged since), and then the rest,
// the longest unread first. So what is left is always a count of entries
// this night was not given, whatever changed meanwhile and whoever else
// reads.

// version tells an entry as it was given from the same entry flagged since,
// and orders entries by when they last gave consolidation something to look
// at: when they were written, or last flagged.
func version(e Entry) string {
	at := e.CreatedAt
	for _, f := range e.Flags {
		if f.CreatedAt.After(at) {
			at = f.CreatedAt
		}
	}
	return at.UTC().Format("20060102T150405.000000000") + "." + e.ID
}

// given is an entry as a reading was given it.
type given struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// reading is what one night was given, part by part.
type reading struct {
	Parts []readingPart `json:"parts"`
	Size  int           `json:"size"` // about how many bytes, as listed
	Done  bool          `json:"done"` // it is given no more
	Run   bool          `json:"run"`  // the consolidation role reads it
}

type readingPart struct {
	At      time.Time `json:"at"`
	Entries []given   `json:"entries"`
}

// readings is the working file of it all, beside the library as the
// refusals are, and not part of it: it says what was read, not what is
// known. Without it, every entry is unread.
type readings struct {
	Marked *Mark               `json:"marked,omitempty"` // the latest mark
	Read   map[string]seen     `json:"read"`             // by entry
	Open   map[string]*reading `json:"open"`             // by reading, the latest keptReadings of the role and of others
}

// seen is when a marked reading was last given an entry, and as what.
type seen struct {
	At      time.Time `json:"at"`
	Version string    `json:"version"`
}

const keptReadings = 20

// Mark is a reading marked as dealt with.
type Mark struct {
	At      time.Time `json:"at"`
	Place   string    `json:"place"`
	Entries int       `json:"entries"` // how many it was given
	Unread  int       `json:"unread"`  // current entries no marked reading was given, as they are now
	Total   int       `json:"total"`   // current entries
}

// LibraryPart is one part of the library, in the order a night reads it.
type LibraryPart struct {
	Entries []Entry `json:"entries"`
	// Near are, for an entry of the part, the current entries closest to it
	// that are not in the part, closest first, with the opening of each.
	Near map[string][]Entry `json:"near,omitempty"`
	// Place names this part (READING.PART): what is marked once all up to it
	// is dealt with. Next names the part after it; none when Done.
	Place string `json:"place"`
	Next  string `json:"next,omitempty"`
	Done  bool   `json:"done"` // the night is given no more
	Since *Mark  `json:"since,omitempty"`
	Total int    `json:"total"` // current entries
	New   int    `json:"new"`   // how many of this part no marked reading was given, as they are now
	Left  int    `json:"left"`  // current entries this night was not given, as they are now
}

var placeForm = regexp.MustCompile(`^([a-z2-7]{6})\.([1-9][0-9]{0,4})$`)

// LibraryPart returns a part of the library: with no place, the first of a
// new reading; else the part named, which is the next one, or one given
// before (an answer that was lost is asked for again). A part takes at most
// size bytes as it is listed, and a reading share, with at most limit
// characters of each entry's text; but at least one entry. Run says that the
// consolidation role reads. Beside each
// stand the closest entries that lie outside the part, so that two that say
// the same thing, or disagree, are seen together wherever they are.
func (s *Store) LibraryPart(place string, run bool, share, size, limit int) (LibraryPart, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	id, number, r := "", 1, &reading{Run: run}
	if place != "" {
		var err error
		if id, number, r, err = s.placed(place, 1, "give it as `cmem consolidate entries` printed it, or begin again with that command alone"); err != nil {
			return LibraryPart{}, fmt.Errorf("memory: read: %w", err)
		}
	}
	lib := s.look()
	out := LibraryPart{Total: len(lib.entries), Since: s.readings.Marked, Near: map[string][]Entry{}}
	was := map[given]bool{}
	for _, p := range r.Parts {
		for _, g := range p.Entries {
			was[g] = true
		}
	}
	unread := func(i int) bool { return s.readings.Read[lib.entries[i].ID].Version != lib.versions[i] }
	var part []int // into lib.entries
	if number <= len(r.Parts) {
		for _, g := range r.Parts[number-1].Entries {
			if i, ok := lib.at[g.ID]; ok {
				part = append(part, i)
			}
		}
	} else {
		if r.Done {
			return LibraryPart{}, fmt.Errorf("memory: read: %w: this reading is done; what is left is the next run's", ErrInvalid)
		}
		var queue []int
		for i := range lib.entries {
			if !was[given{lib.entries[i].ID, lib.versions[i]}] {
				queue = append(queue, i)
			}
		}
		slices.SortFunc(queue, func(a, b int) int {
			switch ua, ub := unread(a), unread(b); {
			case ua && ub:
				return cmp.Compare(lib.versions[a], lib.versions[b])
			case ua:
				return -1
			case ub:
				return 1
			}
			ea, eb := lib.entries[a].ID, lib.entries[b].ID
			return cmp.Or(s.readings.Read[ea].At.Compare(s.readings.Read[eb].At), cmp.Compare(ea, eb))
		})
		size, used, now := min(size, share-r.Size), 0, []given{}
		full := false
		for _, i := range queue {
			n := lib.cost(i, limit)
			if used+n > size && len(part) > 0 {
				full = r.Size+used+n > share
				break
			}
			used += n
			part = append(part, i)
			now = append(now, given{lib.entries[i].ID, lib.versions[i]})
		}
		for _, g := range now {
			was[g] = true
		}
		if id == "" {
			b := make([]byte, 6)
			rand.Read(b)
			for i := range b {
				b[i] = "abcdefghijklmnopqrstuvwxyz234567"[b[i]%32]
			}
			id = string(b)
		}
		// The reading is charged for what it is shown, not for the bound.
		used = 0
		in := map[int]bool{}
		for _, i := range part {
			in[i] = true
		}
		for _, i := range part {
			used += listed(lib.entries[i].Part(0, limit))
			for _, j := range lib.beside(i, in) {
				used += nearLine(lib.entries[j])
			}
		}
		next := &reading{Parts: append(slices.Clone(r.Parts), readingPart{At: time.Now().UTC(), Entries: now}), Size: r.Size + used, Run: r.Run}
		next.Done = full || len(part) == len(queue) || next.Size >= share
		r = next
		if err := s.keepReadings(func(st *readings) { st.Open[id] = r }); err != nil {
			return LibraryPart{}, fmt.Errorf("memory: read: %w", err)
		}
	}
	in := map[int]bool{}
	for _, i := range part {
		in[i] = true
	}
	for _, i := range part {
		e := lib.entries[i].Part(0, limit)
		out.Entries = append(out.Entries, e)
		if unread(i) {
			out.New++
		}
		for _, j := range lib.beside(i, in) {
			out.Near[e.ID] = append(out.Near[e.ID], opening(lib.entries[j]))
		}
	}
	for i := range lib.entries {
		if !was[given{lib.entries[i].ID, lib.versions[i]}] {
			out.Left++
		}
	}
	out.Place = id + "." + strconv.Itoa(number)
	if out.Done = r.Done && number == len(r.Parts); !out.Done {
		out.Next = id + "." + strconv.Itoa(number+1)
	}
	return out, nil
}

// placed finds the reading a place names, and the part: one it was given,
// or up to beyond after the last. Where there is none, what to do is said.
func (s *Store) placed(place string, beyond int, otherwise string) (string, int, *reading, error) {
	if m := placeForm.FindStringSubmatch(place); m != nil {
		number, _ := strconv.Atoi(m[2])
		if r := s.readings.Open[m[1]]; r != nil && number <= len(r.Parts)+beyond {
			return m[1], number, r, nil
		}
	}
	return "", 0, nil, fmt.Errorf("%w: %q is not a place in a reading of the library: %s", ErrInvalid, place, otherwise)
}

// MarkRead records that a reading was dealt with, up to and with the part
// the place names. Marked again, or after a later reading, it takes nothing
// back.
func (s *Store) MarkRead(place string) (Mark, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	_, number, r, err := s.placed(place, 0, "give it as `cmem consolidate entries` printed it. If it is so given, the reading is no longer kept and cannot be marked: leave it, say so in the report, and the next run is given those entries again")
	if err != nil {
		return Mark{}, fmt.Errorf("memory: mark as read: %w", err)
	}
	lib := s.look()
	mark := Mark{At: time.Now().UTC(), Place: place, Total: len(lib.entries)}
	err = s.keepReadings(func(st *readings) {
		for _, p := range r.Parts[:number] {
			for _, g := range p.Entries {
				mark.Entries++
				if !p.At.Before(st.Read[g.ID].At) {
					st.Read[g.ID] = seen{p.At, g.Version}
				}
			}
		}
		for i, e := range lib.entries {
			if st.Read[e.ID].Version != lib.versions[i] {
				mark.Unread++
			}
		}
		st.Marked = &mark
	})
	if err != nil {
		return Mark{}, fmt.Errorf("memory: mark as read: %w", err)
	}
	return mark, nil
}

func (s *Store) readingsFile() string { return filepath.Join(s.lib.dir, ".cmem", "readings.json") }

// keepReadings changes the state and writes it, whole and in one step, so
// that a stop in the middle leaves the one before. A change that could not
// be written is not made.
func (s *Store) keepReadings(change func(*readings)) error {
	next := readings{Marked: s.readings.Marked, Read: maps.Clone(s.readings.Read), Open: maps.Clone(s.readings.Open)}
	change(&next)
	last := func(id string) time.Time { p := next.Open[id].Parts; return p[len(p)-1].At }
	// Counted apart: what others list does not push out a run's.
	for _, run := range []bool{true, false} {
		var ids []string
		for id, r := range next.Open {
			if r.Run == run {
				ids = append(ids, id)
			}
		}
		slices.SortFunc(ids, func(a, b string) int { return last(a).Compare(last(b)) })
		for _, id := range ids[:max(0, len(ids)-keptReadings)] {
			delete(next.Open, id)
		}
	}
	data, err := json.Marshal(next)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(s.readingsFile()), 0o755)
	}
	if err == nil {
		err = os.WriteFile(s.readingsFile()+".new", data, 0o644)
	}
	if err == nil {
		err = os.Rename(s.readingsFile()+".new", s.readingsFile())
	}
	if err == nil {
		s.readings = next
	}
	return err
}

// loadReadings reads the state. A file that cannot be read is said, and
// taken as none: everything is then read again.
func (s *Store) loadReadings() {
	st := readings{}
	data, err := os.ReadFile(s.readingsFile())
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.problems = append(s.problems, fmt.Sprintf("how far consolidation read (%s) cannot be read, so it begins again: %v", s.readingsFile(), err))
		}
		st = readings{}
	}
	if st.Read == nil {
		st.Read = map[string]seen{}
	}
	if st.Open == nil {
		st.Open = map[string]*reading{}
	}
	maps.DeleteFunc(st.Open, func(_ string, r *reading) bool { return r == nil || len(r.Parts) == 0 })
	s.readings = st
}

const (
	nearLimit = 3   // how many close entries are shown beside one
	nearText  = 200 // how much of each
	// Two entries are close when their openings share this much of all
	// either says, or this much of what the shorter says (a rule, and the
	// same rule with its reasons), in at least so many words. The bars are
	// under the one a new note is held at (closeEnough): there a needless
	// question costs an agent a turn, here a line; and two entries that
	// disagree share their subject and not all their words.
	nearShare    = 0.15
	nearCovered  = 0.6
	nearCoveredN = 3
)

// looked is the current library as it stood at one moment, for reading it
// and finding what is close without holding up who writes to it. Scope does
// not count: the same lesson in two repositories is one of the things
// consolidation looks for.
type looked struct {
	entries  []Entry
	versions []string
	at       map[string]int // by ID
	heads    []map[string]int
	weight   map[string]float64 // of a stem: more, the rarer it is
	total    []float64          // of each head
	holds    map[string][]int   // the entries whose head has a stem
	nears    map[int][]int
}

func (s *Store) look() *looked {
	l := &looked{at: map[string]int{}, weight: map[string]float64{}, holds: map[string][]int{}, nears: map[int][]int{}}
	s.mu.RLock()
	for _, e := range s.entries {
		if s.current(e, time.Time{}) {
			l.entries = append(l.entries, s.view(e))
			l.heads = append(l.heads, s.corpus.documents[e.ID].head)
		}
	}
	frequency, n := maps.Clone(s.corpus.frequency), float64(len(s.corpus.documents))
	s.mu.RUnlock()
	for i, e := range l.entries {
		l.at[e.ID] = i
		l.versions = append(l.versions, version(e))
		total := 0.0
		for stem := range l.heads[i] {
			w, ok := l.weight[stem]
			if !ok {
				df := float64(frequency[stem])
				w = math.Log(1 + (n-df+0.5)/(df+0.5))
				l.weight[stem] = w
			}
			total += w
			l.holds[stem] = append(l.holds[stem], i)
		}
		l.total = append(l.total, total)
	}
	return l
}

// near returns the entries close to one, the closest first.
func (l *looked) near(i int) []int {
	if hits, ok := l.nears[i]; ok {
		return hits
	}
	shared, words := map[int]float64{}, map[int]int{}
	for stem := range l.heads[i] {
		for _, j := range l.holds[stem] {
			if j != i {
				shared[j] += l.weight[stem]
				words[j]++
			}
		}
	}
	score := map[int]float64{}
	hits := []int{}
	for j, both := range shared {
		how := both / (l.total[i] + l.total[j] - both) / nearShare
		if words[j] >= nearCoveredN {
			how = max(how, both/min(l.total[i], l.total[j])/nearCovered)
		}
		if how >= 1 {
			score[j] = how
			hits = append(hits, j)
		}
	}
	slices.SortFunc(hits, func(a, b int) int {
		return cmp.Or(cmp.Compare(score[b], score[a]), newestFirst(l.entries[a], l.entries[b]))
	})
	l.nears[i] = hits
	return hits
}

// beside returns the entries shown beside one: the closest that are not in
// the part.
func (l *looked) beside(i int, in map[int]bool) (out []int) {
	for _, j := range l.near(i) {
		if len(out) < nearLimit && !in[j] {
			out = append(out, j)
		}
	}
	return out
}

// cost is the most bytes an entry takes in a part, with what is close
// to it: which of those lie in the part is not known yet, so the longest
// lines are counted.
func (l *looked) cost(i, limit int) int {
	var lines []int
	for _, j := range l.near(i) {
		lines = append(lines, nearLine(l.entries[j]))
	}
	slices.SortFunc(lines, func(a, b int) int { return b - a })
	n := listed(l.entries[i].Part(0, limit))
	for _, line := range lines[:min(nearLimit, len(lines))] {
		n += line
	}
	return n
}

// opening is as much of a close entry as is shown of it, and a character
// more where there is more, by which who shows it knows.
func opening(e Entry) Entry {
	if runes := []rune(e.Text); len(runes) > nearText {
		e.Text = string(runes[:nearText+1])
	}
	return e
}

const (
	flagText = 1500 // how many characters of a flag's reason a part shows
	flagLine = 80   // what is printed around it, in bytes
	flagsAll = 6000 // and how many bytes of an entry's flags, the newest's first
)

// ListedFlags are the flags a part of the library shows of an entry's: the
// newest, as many as fit and at least one, long reasons cut; and how many
// earlier ones it leaves out. Flags are never taken away, so an entry's
// could else outgrow a part.
func ListedFlags(flags []Flag) (shown []Flag, earlier int) {
	used := 0
	for i := len(flags) - 1; i >= 0; i-- {
		f := flags[i]
		if runes := []rune(f.Reason); len(runes) > flagText {
			f.Reason = string(runes[:flagText]) + " … (cut here; `cmem get` shows it whole)"
		}
		if used += len(f.Reason) + flagLine; used > flagsAll && len(shown) > 0 {
			return shown, i + 1
		}
		shown = slices.Insert(shown, 0, f)
	}
	return shown, 0
}

// heading, listed and nearLine are how many bytes `cmem consolidate
// entries` takes for an entry's first line, for all of the entry, and for
// the line of one that is close; never fewer than it takes (held to it by
// TestM4_APartIsNoLongerThanItSays, in internal/cli). Bytes, since that is
// what the harness counts of a command's output, and since a text of other
// letters than Latin ones takes more tokens a character.
func heading(e Entry) int {
	n := len(e.ID) + len(e.Kind) + 45 + len(strings.Join(e.Scope, ", "))
	if e.Status == StatusUnverified {
		n += 12
	}
	if len(e.Flags) > 0 {
		n += 20
	}
	return n
}

func nearLine(e Entry) int {
	return 45 + heading(e) + len(opening(e).Text)
}

func listed(e Entry) int {
	n := heading(e) + len(e.Text) + 25
	flags, earlier := ListedFlags(e.Flags)
	if earlier > 0 {
		n += 80
	}
	for _, f := range flags {
		n += len(f.Reason) + flagLine
		if f.Relabelled != nil {
			n += 80
		}
	}
	for _, src := range e.Sources {
		if n += 10 + len(src.Human); src.Human == "" {
			n += 45
		}
	}
	if e.Supersedes != nil {
		n += 40 + 22*len(e.Absorbs)
	}
	if len(e.From) > 0 {
		n += 60 + 22*len(e.From)
	}
	return n
}

// LongEntries returns, in parts, the current entries of more than over
// characters, shortest first: the documents distilling chooses from. A part
// begins after the entry from, and takes at most size bytes as listed,
// but at least one entry; the parts together take at most share.
func (s *Store) LongEntries(over int, from string, share, size, limit int) (LibraryPart, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	after, ok := s.entries[from]
	if from != "" && !ok {
		return LibraryPart{}, fmt.Errorf("memory: read: %w: there is no entry %s", ErrInvalid, from)
	}
	order := func(a, b Entry) int {
		return cmp.Or(cmp.Compare(utf8.RuneCountInString(a.Text), utf8.RuneCountInString(b.Text)), cmp.Compare(a.ID, b.ID))
	}
	var out LibraryPart
	var long []Entry
	for _, e := range s.entries {
		if s.current(e, time.Time{}) && utf8.RuneCountInString(e.Text) > over {
			out.Total++
			long = append(long, s.view(e))
		}
	}
	slices.SortFunc(long, order)
	used, whole := 0, 0 // of this part, and of all from the shortest
	for _, e := range long {
		n := listed(e.Part(0, limit))
		whole += n
		switch {
		case from != "" && order(e, after) <= 0:
		case out.Left > 0:
			out.Left++
		case len(out.Entries) > 0 && (used+n > size || whole > share):
			out.Left, out.Done = 1, whole > share
		default:
			used += n
			out.Entries = append(out.Entries, e.Part(0, limit))
			out.Place = e.ID
		}
	}
	if out.Done = out.Done || out.Left == 0; !out.Done {
		out.Next = out.Place
	}
	return out, nil
}
