package disk

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
)

// The hold's events (ADR new-disk-admission).
const (
	// TypeHeld: a node's free space (or its inodes, as a share of its
	// size) fell under AdmitBelow; no new session starts. Told, with the
	// low notice of the same reading where there is one.
	TypeHeld = "disk.held"
	// TypeReleased: it came back above AdmitBelow by the margin (or the
	// hold was switched off); the sessions held start, in order.
	// Recorded.
	TypeReleased = "disk.released"
)

// Held is a hold, as disk.held records it and the mark keeps it.
type Held struct {
	Node       string `json:"node"`
	Filesystem string `json:"filesystem"`
	// Free is what the filesystem had free when the hold began; with
	// Inodes, it is the inodes that hold (their figures in Inodes).
	Free     uint64        `json:"free"`
	Capacity uint64        `json:"capacity"`
	Inodes   *InodeFigures `json:"inodes,omitempty"`
	// Below is the line (AdmitBelow); Above is where it ends, the line
	// and its margin.
	Below uint64    `json:"below"`
	Above uint64    `json:"above"`
	Since time.Time `json:"since"`
	// Low is the node.disk.low emitted with it, which tells it; empty:
	// disk.held is told on its own.
	Low string `json:"low,omitempty"`
}

// AboveWords is where the hold ends, in words: free space, or the share
// of inodes, back above the line and its margin.
func (h Held) AboveWords() string {
	if h.Inodes != nil && h.Capacity > 0 {
		return fmt.Sprintf("%.1f%% of its inodes free", float64(h.Above)/float64(h.Capacity)*100)
	}
	return gibs(h.Above) + " free"
}

// UnderWords is what holds, in words: the free space or the inodes of a
// node, under the line.
func (h Held) UnderWords() string {
	if i := h.Inodes; i != nil {
		return fmt.Sprintf("a node's free inodes are under %.1f%% (dispatcher.disk.admitBelow, %s of its %s, taken as a share of its inodes)",
			i.Line, gibs(h.Below), gibs(h.Capacity))
	}
	return fmt.Sprintf("a node's free disk space is under %s (dispatcher.disk.admitBelow)", gibs(h.Below))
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

// lowest is the least of the readings: free space, or inodes free as
// bytes at their share of a filesystem's size.
type lowest struct {
	node   string
	fs     FS
	free   uint64
	inodes bool
}

// lowestOf is the lowest of the filesystems the hold reads (admits; all
// where nil). A node with none of those (a summary that names only the
// kubelet's) is read whole: one disk holds everything there.
func lowestOf(readings []Reading, admits func(string) bool) (lowest, bool) {
	var out lowest
	found := false
	for _, r := range readings {
		if admits != nil {
			if fs := slices.DeleteFunc(slices.Clone(r.FS), func(f FS) bool { return !admits(f.Name) }); len(fs) > 0 {
				r.FS = fs
			}
		}
		if len(r.FS) == 0 {
			continue
		}
		f := r.Lowest()
		if !found || f.Available < out.free {
			out, found = lowest{node: r.Node, fs: f, free: f.Available}, true
		}
		if f, ok := r.LowestInodes(); ok {
			if eq, _ := f.InodesAsBytes(); eq < out.free {
				out = lowest{node: r.Node, fs: f, free: eq, inodes: true}
			}
		}
	}
	return out, found
}

// hold says whether a hold begins at this pass, or ends. One begins when
// any reading, whole or not, of a filesystem the hold reads (all but
// those whose own lines say NoAdmit) is under AdmitBelow; it ends only at a pass
// that read every node whole, each above AdmitBelow by its margin. A
// pass that cannot read keeps what was: held stays held.
func (w *Watch) hold(st *state, readings []Reading, rerr error, now time.Time) (*Held, *Released) {
	if w.AdmitBelow == 0 {
		if st.Hold != nil {
			return nil, &Released{Since: st.Hold.Since, Off: true, At: now}
		}
		return nil, nil
	}
	lo, ok := lowestOf(readings, w.admits)
	if !ok {
		return nil, nil
	}
	if st.Hold == nil {
		if lo.free >= w.AdmitBelow {
			return nil, nil
		}
		h := &Held{Node: lo.node, Filesystem: lo.fs.Name, Free: lo.fs.Available, Capacity: lo.fs.Capacity,
			Below: w.AdmitBelow, Above: w.AdmitBelow + Margin(w.AdmitBelow), Since: now}
		if lo.inodes {
			h.Inodes = &InodeFigures{Free: lo.fs.InodesFree, Total: lo.fs.Inodes, Share: lo.fs.InodeShare(), Line: lo.fs.Share(w.AdmitBelow)}
		}
		return h, nil
	}
	if rerr != nil {
		return nil, nil
	}
	for _, r := range readings {
		if len(r.Missing) > 0 {
			return nil, nil
		}
	}
	if lo.free < w.AdmitBelow+Margin(w.AdmitBelow) {
		return nil, nil
	}
	return nil, &Released{Node: lo.node, Free: lo.fs.Available, Above: w.AdmitBelow + Margin(w.AdmitBelow), Since: st.Hold.Since, At: now}
}

// holdEvents records a hold that began or ended, and keeps it in the
// mark. Each event's ID is the count of holds: a pass that stopped before
// its mark emits the same one again, which the log keeps once.
func (w *Watch) holdEvents(st *state, start *Held, release *Released, now time.Time, emit func(id, typ, subject string, data any) error) error {
	switch {
	case start != nil:
		if err := emit(fmt.Sprintf("%s/%d", TypeHeld, st.Holds+1), TypeHeld, start.Node, start); err != nil {
			return err
		}
		st.Holds++
		st.Hold = start
	case release != nil:
		if err := emit(fmt.Sprintf("%s/%d", TypeReleased, st.Holds), TypeReleased, release.Node, release); err != nil {
			return err
		}
		st.Hold = nil
	}
	return nil
}

// Gate is the hold as the dispatcher's admission and the session tiers
// read it, between the watch's passes. Before the watch's first pass it
// holds nothing.
type Gate struct {
	mu   sync.Mutex
	hold *Held
	// now is the lowest of the last pass's readings, for the words.
	now    lowest
	nowAt  time.Time
	nowSet bool
}

// Hold is the hold in force and the last reading: what a session held
// for disk is told.
type Hold struct {
	Held
	// Now is the lowest free space (or inodes, as Held says) at the last
	// pass that read; At when.
	Now       uint64
	NowShare  float64
	NowInodes bool
	At        time.Time
}

// Held says whether new sessions are held, and the hold.
func (g *Gate) Held() (Hold, bool) {
	if g == nil {
		return Hold{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hold == nil {
		return Hold{}, false
	}
	h := Hold{Held: *g.hold}
	if g.nowSet {
		h.Now, h.NowInodes, h.At = g.now.fs.Available, g.now.inodes, g.nowAt
		if g.now.inodes {
			h.NowShare = g.now.fs.InodeShare()
		}
	}
	return h, true
}

// Set sets the hold, as a pass would (for a check of what reads the gate).
func (g *Gate) Set(h *Held) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = h
}

func (g *Gate) set(h *Held, readings []Reading, admits func(string) bool, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = h
	if lo, ok := lowestOf(readings, admits); ok {
		g.now, g.nowAt, g.nowSet = lo, now, true
	}
}

// Words is why a session's start waits, as the dispatcher's status, the
// session's task and its pod say it: "for disk: ...".
func (h Hold) Words() string {
	s := fmt.Sprintf("for disk: new sessions wait while %s; held since %s", h.UnderWords(), h.Since.UTC().Format("15:04 UTC"))
	switch {
	case h.At.IsZero():
	case h.NowInodes:
		s += fmt.Sprintf(", %.1f%% of a node's inodes free at the last reading", h.NowShare)
	default:
		s += fmt.Sprintf(", %s free at the last reading", gibs(h.Now))
	}
	return s + fmt.Sprintf("; they start, in order, once it is back above %s", h.AboveWords())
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
