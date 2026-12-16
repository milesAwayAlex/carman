package disk

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
)

// The hold's events (ADR 0141).
const (
	// TypeHeld: a node's free space (or its inodes, as a share of its
	// size) fell under AdmitBelow; no new session starts. Told, with the
	// low notice of the same reading where there is one.
	TypeHeld = "disk.held"
	// TypeReleased: it came back above AdmitBelow by the margin (or the
	// hold was switched off); the sessions held start, in order.
	// Recorded.
	TypeReleased = "disk.released"
	// TypeHeldAfter: the notice of a hold that waited for After
	// (Held.Waiting): told, as it still held (or with the crossing that
	// told it, Low); or withheld, as it ended within After (Withheld).
	TypeHeldAfter = "disk.held.after"
)

// Held is a hold, as disk.held records it and the mark keeps it.
type Held struct {
	Node       string `json:"node"`
	Filesystem string `json:"filesystem"`
	// Volumes: Filesystem is the one the hold reads by name
	// (dispatcher.disk.admitOn), the disk where sessions' volumes are.
	Volumes bool `json:"volumes,omitempty"`
	// Free is what the filesystem had free when the hold began; with
	// Inodes, it is the inodes that hold (their figures in Inodes).
	Free     uint64        `json:"free"`
	Capacity uint64        `json:"capacity"`
	Inodes   *InodeFigures `json:"inodes,omitempty"`
	// InodeLine: the inodes' line is a share of its own
	// (dispatcher.disk.admitInodesBelow), not AdmitBelow taken as one.
	InodeLine bool `json:"inode_line,omitempty"`
	// Below is the line (AdmitBelow, or the inodes' line as bytes at its
	// share of the filesystem's size); Above is where it ends, the line
	// and its margin.
	Below uint64    `json:"below"`
	Above uint64    `json:"above"`
	Since time.Time `json:"since"`
	// Low is the node.disk.low emitted with it, which tells it; empty:
	// disk.held is told on its own.
	Low string `json:"low,omitempty"`
	// Waiting: no crossing was told with it, and its notice waits for
	// After (dispatcher.disk.after), as a line's that is not the last:
	// told with the first crossing told on its filesystem meanwhile, or
	// once it has held that long (disk.held.after), and recorded withheld
	// if it ends sooner. The hold itself acts at once.
	Waiting bool `json:"waiting,omitempty"`
	// On a disk.held.after: After as the watch had it, and when; Now the
	// lowest free space the hold read then (or its inodes, as bytes);
	// Withheld why it is not told.
	After    string    `json:"after,omitempty"`
	At       time.Time `json:"at,omitempty"`
	Now      uint64    `json:"now,omitempty"`
	Withheld string    `json:"withheld,omitempty"`
}

// AboveWords is where the hold ends, in words: free space, or the share
// of inodes, back above the line and its margin.
func (h Held) AboveWords() string {
	if h.Inodes != nil && h.Capacity > 0 {
		return fmt.Sprintf("%.1f%% of its inodes free", float64(h.Above)/float64(h.Capacity)*100)
	}
	return gibs(h.Above) + " free"
}

// FSWords names the filesystem the hold read: the disk where sessions'
// volumes are, where the hold reads one by name.
func (h Held) FSWords() string {
	if h.Volumes {
		return VolumesWords(h.Filesystem)
	}
	if h.Filesystem == "" {
		return "a node's disk"
	}
	return FSWords(h.Filesystem)
}

// UnderWords is what holds, in words: the free space or the inodes of a
// node's disk, under the line.
func (h Held) UnderWords() string {
	if i := h.Inodes; i != nil {
		if h.InodeLine {
			return fmt.Sprintf("the free inodes of %s are under %.1f%% (dispatcher.disk.admitInodesBelow)", h.FSWords(), i.Line)
		}
		return fmt.Sprintf("the free inodes of %s are under %.1f%% (dispatcher.disk.admitBelow, %s of its %s, taken as a share of its inodes)",
			h.FSWords(), i.Line, gibs(h.Below), gibs(h.Capacity))
	}
	return fmt.Sprintf("the free space of %s is under %s (dispatcher.disk.admitBelow)", h.FSWords(), gibs(h.Below))
}

// Released is a disk.released's data.
type Released struct {
	Node string `json:"node,omitempty"`
	// Free is the lowest free space of the reading that ended it.
	Free  uint64    `json:"free,omitempty"`
	Above uint64    `json:"above,omitempty"`
	Since time.Time `json:"since"` // when the hold began
	// Off: the hold was switched off (dispatcher.disk.admitBelow unset),
	// not ended by a reading.
	Off bool      `json:"off,omitempty"`
	At  time.Time `json:"at"`
}

// measure is one of what the hold reads: a node's free space on the
// filesystem it reads, or its inodes free as bytes at their share of the
// filesystem's size; with its line, in the same terms.
type measure struct {
	node   string
	fs     FS
	inodes bool
	value  uint64
	line   uint64
}

func (m measure) under() bool { return m.value < m.line }
func (m measure) above() bool { return m.value >= m.line+Margin(m.line) }

// lower is whether m is nearer its line (or further under it) than o.
func (m measure) lower(o measure) bool {
	return float64(m.value)/float64(m.line) < float64(o.value)/float64(o.line)
}

// holdFS is what the hold reads of a node: the filesystem AdmitOn names
// (where sessions' volumes are), or every one where it names none; and
// whether that was read whole. A node whose summary does not name the
// filesystem, or names it without its figures, is not read for the hold,
// whatever its other filesystems say: the hold never reads another disk
// in its place.
func (w *Watch) holdFS(r Reading) ([]FS, bool) {
	if w.AdmitOn == "" {
		return r.FS, len(r.Missing) == 0
	}
	for _, f := range r.FS {
		if f.Name == w.AdmitOn {
			return []FS{f}, true
		}
	}
	return nil, false
}

// inodeLine is the inodes' line of a filesystem, as bytes at its share
// of its size: AdmitInodes percent, or AdmitBelow taken as a share.
func (w *Watch) inodeLine(f FS) uint64 {
	if w.AdmitInodes > 0 {
		return uint64(w.AdmitInodes / 100 * float64(f.Capacity))
	}
	return w.AdmitBelow
}

// holdReadings are the measures the hold reads, and whether it read
// every node whole: the filesystem it reads, of every node, with its
// figures, and no node left unread (an error other than a summary that
// lacks a filesystem's figures).
func (w *Watch) holdReadings(readings []Reading, rerr error) ([]measure, bool) {
	whole := len(readings) > 0 && partialOnly(rerr)
	var out []measure
	for _, r := range readings {
		fs, ok := w.holdFS(r)
		whole = whole && ok
		if len(fs) == 0 {
			continue
		}
		one := Reading{Node: r.Node, FS: fs}
		f := one.Lowest()
		out = append(out, measure{node: r.Node, fs: f, value: f.Available, line: w.AdmitBelow})
		if f, ok := one.LowestInodes(); ok {
			eq, _ := f.InodesAsBytes()
			if line := w.inodeLine(f); line > 0 {
				out = append(out, measure{node: r.Node, fs: f, inodes: true, value: eq, line: line})
			}
		}
	}
	return out, whole
}

// lowestOf is the measure nearest its line, or furthest under it.
func lowestOf(ms []measure) (measure, bool) {
	var out measure
	for i, m := range ms {
		if i == 0 || m.lower(out) {
			out = m
		}
	}
	return out, len(ms) > 0
}

// partialOnly says whether a reading's error is nothing, or only
// summaries that lack a filesystem (theirs to say per filesystem): no
// node left unread.
func partialOnly(err error) bool {
	switch e := err.(type) {
	case nil, missingError, absentError:
		return true
	case interface{ Unwrap() []error }:
		for _, x := range e.Unwrap() {
			if !partialOnly(x) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return partialOnly(e.Unwrap())
	}
	return false
}

// hold says whether a hold begins at this pass, or ends. One begins when
// any reading, whole or not, of the filesystem the hold reads is under
// its line (AdmitBelow, or the inodes' line); it ends only at a pass that
// read that filesystem of every node whole, each above its lines by their
// margins. A pass that cannot read keeps what was: held stays held.
func (w *Watch) hold(st *state, ms []measure, whole bool, now time.Time) (*Held, *Released) {
	if w.AdmitBelow == 0 {
		if st.Hold != nil {
			return nil, &Released{Since: st.Hold.Since, Off: true, At: now}
		}
		return nil, nil
	}
	lo, ok := lowestOf(ms)
	if !ok {
		return nil, nil
	}
	if st.Hold == nil {
		if !lo.under() {
			return nil, nil
		}
		h := &Held{Node: lo.node, Filesystem: lo.fs.Name, Volumes: w.AdmitOn != "", Free: lo.fs.Available, Capacity: lo.fs.Capacity,
			Below: lo.line, Above: lo.line + Margin(lo.line), Since: now}
		if lo.inodes {
			h.Inodes = &InodeFigures{Free: lo.fs.InodesFree, Total: lo.fs.Inodes, Share: lo.fs.InodeShare(), Line: lo.fs.Share(lo.line)}
			h.InodeLine = w.AdmitInodes > 0
		}
		return h, nil
	}
	if !whole {
		return nil, nil
	}
	for _, m := range ms {
		if !m.above() {
			return nil, nil
		}
	}
	bytes := lo
	for _, m := range ms {
		if !m.inodes && (bytes.inodes || m.value < bytes.value) {
			bytes = m
		}
	}
	return nil, &Released{Node: bytes.node, Free: bytes.fs.Available, Above: w.AdmitBelow + Margin(w.AdmitBelow), Since: st.Hold.Since, At: now}
}

// holdEvents records a hold that began or ended, and keeps it in the
// mark; and the notice of a hold that waited, once it is told or ends.
// Each event's ID is the count of holds: a pass that stopped before its
// mark emits the same one again, which the log keeps once.
func (w *Watch) holdEvents(st *state, start *Held, release *Released, ms []measure, now time.Time, emit func(id, typ, subject string, data any) error) error {
	after := func(h Held) error {
		h.Waiting, h.After, h.At = false, w.After.String(), now
		if lo, ok := lowestOf(ms); ok {
			h.Now = lo.value
		}
		return emit(fmt.Sprintf("%s/%d", TypeHeldAfter, st.Holds), TypeHeldAfter, h.Node, h)
	}
	switch {
	case start != nil:
		// Not told with a crossing: its notice waits as a line's does.
		start.Waiting = start.Low == "" && w.After > 0
		if err := emit(fmt.Sprintf("%s/%d", TypeHeld, st.Holds+1), TypeHeld, start.Node, start); err != nil {
			return err
		}
		st.Holds++
		st.Hold = start
	case release != nil:
		if h := st.Hold; h != nil && h.Waiting {
			h.Withheld = fmt.Sprintf("it was released before a reading found it still held after %s (dispatcher.disk.after): held from %s UTC, released at the reading of %s",
				w.After, h.Since.UTC().Format("2006-01-02 15:04"), now.UTC().Format("2006-01-02 15:04 UTC"))
			if err := after(*h); err != nil {
				return err
			}
		}
		if err := emit(fmt.Sprintf("%s/%d", TypeReleased, st.Holds), TypeReleased, release.Node, release); err != nil {
			return err
		}
		st.Hold = nil
	case st.Hold != nil && st.Hold.Waiting && (st.Hold.Low != "" || now.Sub(st.Hold.Since) >= w.After):
		// Told with a crossing of this pass (Low), or on its own.
		if err := after(*st.Hold); err != nil {
			return err
		}
		st.Hold.Waiting = false
	}
	return nil
}

// Gate is the hold as the dispatcher's admission and the session tiers
// read it, between the watch's passes. A zero Gate holds nothing before
// the watch's first pass; one from NewGate holds until that pass has
// read (or, failing, found the hold in force in the watch's mark), so
// that a restarted dispatcher starts nothing new on no reading.
type Gate struct {
	mu      sync.Mutex
	pending bool
	hold    *Held
	// now is the lowest of the last pass's readings, for the words.
	now    measure
	nowAt  time.Time
	nowSet bool
	// blind is since when the hold in force has not read its filesystem
	// of every node whole; zero while it reads.
	blind time.Time
}

// NewGate is a gate that holds until the watch's first pass.
func NewGate() *Gate { return &Gate{pending: true} }

// Hold is the hold in force and the last reading: what a session held
// for disk is told.
type Hold struct {
	Held
	// Pending: no pass has read since the dispatcher started; it holds
	// until one has (seconds).
	Pending bool
	// Now is the lowest free space (or inodes, as Held says) at the last
	// pass that read; At when.
	Now       uint64
	NowShare  float64
	NowInodes bool
	At        time.Time
	// Blind is since when the watch has not read the hold's filesystem
	// of every node whole: the hold stays until it does.
	Blind time.Time
}

// Held says whether new sessions are held, and the hold.
func (g *Gate) Held() (Hold, bool) {
	if g == nil {
		return Hold{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending && g.hold == nil {
		return Hold{Pending: true}, true
	}
	if g.hold == nil {
		return Hold{}, false
	}
	h := Hold{Held: *g.hold, Blind: g.blind}
	if g.nowSet {
		h.Now, h.NowInodes, h.At = g.now.fs.Available, g.now.inodes, g.nowAt
		if g.now.inodes {
			h.NowShare = g.now.fs.InodeShare()
		}
	}
	return h, true
}

// Set sets the hold, as a pass would (for a check of what reads the
// gate, and from the watch's mark before a pass reads).
func (g *Gate) Set(h *Held) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = h
	g.pending = false
}

func (g *Gate) set(h *Held, ms []measure, blind time.Time, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold, g.pending, g.blind = h, false, blind
	if lo, ok := lowestOf(ms); ok {
		g.now, g.nowAt, g.nowSet = lo, now, true
	}
}

// Words is why a session's start waits, as the dispatcher's status, the
// session's task and its pod say it: "for disk: ...".
func (h Hold) Words() string {
	if h.Pending {
		return "for disk: the disk watch has not yet read the nodes since the dispatcher started (dispatcher.disk.admitBelow); new sessions start once it has, if there is room"
	}
	s := fmt.Sprintf("for disk: new sessions wait while %s; held since %s", h.UnderWords(), h.Since.UTC().Format("15:04 UTC"))
	switch {
	case h.At.IsZero():
	case h.NowInodes:
		s += fmt.Sprintf(", %.1f%% of its inodes free at the last reading", h.NowShare)
	default:
		s += fmt.Sprintf(", %s free at the last reading", gibs(h.Now))
	}
	s += fmt.Sprintf("; they start, in order, once it is back above %s", h.AboveWords())
	if !h.Blind.IsZero() {
		s += fmt.Sprintf("; the disk watch has not read it on every node since %s, and the hold stays until it does (or dispatcher.disk.admitBelow is set to null)",
			h.Blind.UTC().Format("15:04 UTC"))
	}
	return s
}

func gibs(n uint64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}

// LastHold is the hold in force as the log has it: the latest disk.held,
// unless a disk.released came after it.
func LastHold(held, released []dispatch.Record) (Held, bool) {
	if len(held) == 0 {
		return Held{}, false
	}
	last := held[len(held)-1]
	for _, r := range released {
		if r.Seq > last.Seq {
			return Held{}, false
		}
	}
	var h Held
	if json.Unmarshal(last.Data, &h) != nil {
		return Held{}, false
	}
	return h, true
}

// HoldLine is the hold as the dispatcher's status and carman top show it,
// with how many starts wait for it.
func HoldLine(h Held, waiting int) string {
	then := gibs(h.Free) + " free then"
	if h.Inodes != nil {
		then = fmt.Sprintf("%.1f%% of its inodes free then", h.Inodes.Share)
	}
	return fmt.Sprintf("disk: new sessions held since %s, as %s, %s; they start, in order, once it is back above %s; %d wait for disk",
		h.Since.UTC().Format("2006-01-02 15:04 UTC"), h.UnderWords(), then, h.AboveWords(), waiting)
}

// WaitsForDisk says whether a reason the dispatcher gives a pending task
// is the hold's (Hold.Words).
func WaitsForDisk(detail string) bool { return strings.HasPrefix(detail, "for disk: ") }
