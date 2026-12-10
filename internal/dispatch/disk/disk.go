// Package disk watches the free space of the cluster's nodes and tells the
// owner, through the dispatcher's notices, well before the kubelet's
// eviction threshold (ADR new-disk-guard). It uses no model.
//
// Each pass reads every node's filesystems as its kubelet counts them (the
// stats summary: the node's filesystem, and the container runtime's image
// and container filesystems where they are others) and takes the lowest.
// The installation names lines (25Gi, 15Gi): crossing one downwards is
// recorded as node.disk.low, which the notices tell, once per crossing. A
// line is crossed again only after free space has come back above it by a
// margin (a tenth of the line, a GiB at least), recorded as
// node.disk.recovered, so that space that wavers about a line is told
// once. A watch that cannot read for a while is recorded as
// node.disk.unread and told once, until it reads again: a watch that has
// stopped seeing is itself a disk that may fill unseen.
//
// What it has told is kept in a mark of the log, so that a restart tells
// nothing twice; each event's ID is made from the count of crossings, so
// a pass that stops between the event and the mark emits the same event
// again, which the log keeps once.
package disk

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch"
)

// The events the watch records.
const (
	// TypeLow: a node's free space fell under a line. Told.
	TypeLow = "node.disk.low"
	// TypeRecovered: it came back above a line by the margin. Recorded.
	TypeRecovered = "node.disk.recovered"
	// TypeUnread: the watch could not read for UnreadAfter. Told.
	TypeUnread = "node.disk.unread"
	// TypeWatched: the first reading after the dispatcher started, as a
	// record that the watch reads, and what. Recorded.
	TypeWatched = "node.disk.watched"

	Source   = "disk"
	MarkName = "node-disk"
)

// FS is one filesystem of a node as its kubelet counts it.
type FS struct {
	// Name: node (the kubelet's own, which holds pods' writable layers,
	// logs and emptyDir volumes), image (the runtime's images) or
	// container (the runtime's containers' layers), as the summary names
	// them.
	Name      string `json:"name"`
	Available uint64 `json:"available"`
	Capacity  uint64 `json:"capacity"`
}

// Holder is a pod and what the kubelet counts as its own storage: its
// writable layer, its logs and its emptyDir volumes (not its claims).
type Holder struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Bytes     uint64 `json:"bytes"`
}

// Reading is one node's.
type Reading struct {
	Node    string   `json:"node"`
	FS      []FS     `json:"fs"`
	Holders []Holder `json:"holders,omitempty"`
	// Missing are the filesystems the summary named without their free
	// space or size (node, image, container): the reading is of the others
	// only, and the watch counts the node as not read.
	Missing []string `json:"missing,omitempty"`
}

// Lowest is the filesystem with the least free space.
func (r Reading) Lowest() FS {
	var low FS
	for i, f := range r.FS {
		if i == 0 || f.Available < low.Available {
			low = f
		}
	}
	return low
}

// Reader reads the nodes. It may return the readings it has together with
// an error for the nodes it could not read.
type Reader interface {
	Read(ctx context.Context) ([]Reading, error)
}

// Low is a node.disk.low's data.
type Low struct {
	Node       string    `json:"node"`
	Filesystem string    `json:"filesystem"`
	Free       uint64    `json:"free"`
	Capacity   uint64    `json:"capacity"`
	Below      uint64    `json:"below"`
	Line       int       `json:"line"` // 1 for the first (highest) line
	Lines      []uint64  `json:"lines"`
	Last       bool      `json:"last"` // the lowest line
	Holders    []Holder  `json:"holders,omitempty"`
	At         time.Time `json:"at"`
}

// Recovered is a node.disk.recovered's data.
type Recovered struct {
	Node  string    `json:"node"`
	Free  uint64    `json:"free"`
	Above uint64    `json:"above"`
	At    time.Time `json:"at"`
}

// Unread is a node.disk.unread's data. Why is the kind of failure in words
// fit for a notice; Error is what was said, kept in the log only.
type Unread struct {
	Why   string    `json:"why"`
	Error string    `json:"error"`
	Since time.Time `json:"since"`
	Read  []string  `json:"read,omitempty"` // the nodes that were read
	// Last is the lowest of the last readings the watch had of the nodes
	// it cannot read now, if it had one: a watch that goes blind near a
	// line is as urgent as a crossing.
	Last *LastReading `json:"last,omitempty"`
	At   time.Time    `json:"at"`
}

// LastReading is a node's free space when it was last read.
type LastReading struct {
	Node string    `json:"node"`
	Free uint64    `json:"free"`
	At   time.Time `json:"at"`
	// Under is the lowest line it was under then; zero for none.
	Under uint64 `json:"under,omitempty"`
}

// Log is what the watch needs of the dispatcher.
type Log interface {
	Emit(ctx context.Context, e dispatch.Event) error
	Mark(ctx context.Context, name string, v any) (bool, error)
	SetMark(ctx context.Context, name string, v any) error
}

// Watch reads the nodes every so often.
type Watch struct {
	Log    Log
	Reader Reader
	// Below are the lines, in bytes, highest first.
	Below []uint64
	// Every is how often it reads; five minutes when zero.
	Every time.Duration
	// UnreadAfter is how long it fails to read before it tells; fifteen
	// minutes when zero.
	UnreadAfter time.Duration
	Logger      *slog.Logger
	Now         func() time.Time

	watched bool
}

type nodeState struct {
	// Under are the lines it was told to be under, in bytes: lines and not
	// a count of them, so that lines changed in the values between two
	// passes mean what they meant.
	Under []uint64 `json:"under,omitempty"`
	// Crossings counts the times it was told to have crossed a line.
	Crossings int       `json:"crossings"`
	Free      uint64    `json:"free"`
	At        time.Time `json:"at"`
}

type state struct {
	Nodes        map[string]*nodeState `json:"nodes"`
	FailingSince *time.Time            `json:"failing_since,omitempty"`
	UnreadTold   bool                  `json:"unread_told,omitempty"`
	Unread       int                   `json:"unread,omitempty"`
	// LastPass is when a pass last ended: a failure that follows a long
	// gap (the dispatcher was down) is counted from now.
	LastPass time.Time `json:"last_pass,omitempty"`
}

// last is the lowest last reading of a node not in read.
func (st *state) last(read map[string]bool) *LastReading {
	var out *LastReading
	for name, ns := range st.Nodes {
		if read[name] || ns.At.IsZero() {
			continue
		}
		if out == nil || ns.Free < out.Free {
			l := &LastReading{Node: name, Free: ns.Free, At: ns.At}
			if len(ns.Under) > 0 {
				l.Under = slices.Min(ns.Under)
			}
			out = l
		}
	}
	return out
}

// ParseLines reads the lines as the chart writes them (25Gi,15Gi), and
// gives them highest first.
func ParseLines(spec string, parse func(string) (int64, error)) ([]uint64, error) {
	var out []uint64
	for _, f := range strings.Split(spec, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		n, err := parse(f)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("a line of free space: %q is not a size", f)
		}
		out = append(out, uint64(n))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no line of free space in %q", spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] > out[j] })
	return out, nil
}

// Margin is how far above a line free space must come back before the line
// may be told again.
func Margin(line uint64) uint64 {
	return max(line/10, 1<<30)
}

// readTimeout bounds a pass's reading: a kubelet that does not answer is
// a failure to read, not a watch that stops.
const readTimeout = 30 * time.Second

func (w *Watch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Watch) every() time.Duration {
	if w.Every > 0 {
		return w.Every
	}
	return 5 * time.Minute
}

// Run reads until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	every := w.every()
	for {
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil && w.Logger != nil {
			w.Logger.Warn("the node disk watch", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Pass reads once, and records and tells what crossed. Its error is the
// log's: a reading that fails is the watch's own business.
func (w *Watch) Pass(ctx context.Context) error {
	now := w.now().UTC()
	var st state
	if _, err := w.Log.Mark(ctx, MarkName, &st); err != nil {
		return err
	}
	if st.Nodes == nil {
		st.Nodes = map[string]*nodeState{}
	}
	emit := func(id, typ, subject string, data any) error {
		b, _ := json.Marshal(data)
		return w.Log.Emit(ctx, dispatch.Event{ID: id, Type: typ, Source: Source, Subject: subject, Time: now, Data: b})
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	readings, rerr := w.Reader.Read(rctx)
	cancel()
	after := w.UnreadAfter
	if after <= 0 {
		after = 15 * time.Minute
	}
	// A gap longer than a pass's own interval allows is the dispatcher
	// having been down, not the watch failing: the failure is counted from
	// now. The gap allowed is the longer of UnreadAfter and two intervals,
	// so that a watch read less often than UnreadAfter still tells.
	if st.FailingSince != nil && !st.UnreadTold && now.Sub(st.LastPass) > max(after, 2*w.every()) {
		st.FailingSince = nil
	}
	if rerr != nil {
		if st.FailingSince == nil {
			st.FailingSince = &now
		}
		if !st.UnreadTold && now.Sub(*st.FailingSince) >= after {
			u := Unread{Why: Why(rerr), Error: rerr.Error(), Since: *st.FailingSince, At: now}
			read := map[string]bool{}
			for _, r := range readings {
				if len(r.Missing) == 0 {
					u.Read = append(u.Read, r.Node)
					read[r.Node] = true
				}
			}
			u.Last = st.last(read)
			if err := emit(fmt.Sprintf("%s/%d", TypeUnread, st.Unread+1), TypeUnread, "", u); err != nil {
				return err
			}
			st.Unread++
			st.UnreadTold = true
		}
		if w.Logger != nil {
			w.Logger.Warn("the node disk watch could not read", "error", rerr)
		}
	} else {
		st.FailingSince, st.UnreadTold = nil, false
	}
	for _, r := range readings {
		if len(r.FS) == 0 {
			continue
		}
		low := r.Lowest()
		ns := st.Nodes[r.Node]
		if ns == nil {
			ns = &nodeState{}
			st.Nodes[r.Node] = ns
		}
		// What it was told of that is no line now is forgotten.
		ns.Under = slices.DeleteFunc(ns.Under, func(l uint64) bool { return !slices.Contains(w.Below, l) })
		var fresh []uint64
		for _, l := range w.Below {
			if low.Available < l && !slices.Contains(ns.Under, l) {
				fresh = append(fresh, l)
			}
		}
		if len(fresh) > 0 {
			// One event for the lowest line crossed since the last pass.
			line := fresh[len(fresh)-1]
			k := slices.Index(w.Below, line)
			d := Low{Node: r.Node, Filesystem: low.Name, Free: low.Available, Capacity: low.Capacity,
				Below: line, Line: k + 1, Lines: w.Below, Last: k == len(w.Below)-1, Holders: r.Holders, At: now}
			if err := emit(fmt.Sprintf("%s/%s/%d/%d", TypeLow, r.Node, line, ns.Crossings+1), TypeLow, r.Node, d); err != nil {
				return err
			}
			ns.Crossings++
			ns.Under = append(ns.Under, fresh...)
		}
		// A reading without some of its filesystems (Missing) may tell a
		// crossing, for what it has is under the line, but it is no
		// recovery and no last reading: the filesystem it lacks may be the
		// one still under the line, and the kubelet's own is the one it
		// evicts on.
		if len(r.Missing) > 0 {
			continue
		}
		// A line told is told again only once free space came back above
		// it by the margin.
		var back []uint64
		for _, l := range ns.Under {
			if low.Available >= l+Margin(l) {
				back = append(back, l)
			}
		}
		if len(back) > 0 {
			above := slices.Min(back)
			d := Recovered{Node: r.Node, Free: low.Available, Above: above, At: now}
			if err := emit(fmt.Sprintf("%s/%s/%d/%d", TypeRecovered, r.Node, above, ns.Crossings), TypeRecovered, r.Node, d); err != nil {
				return err
			}
			ns.Under = slices.DeleteFunc(ns.Under, func(l uint64) bool { return slices.Contains(back, l) })
		}
		ns.Free, ns.At = low.Available, now
	}
	if !w.watched && len(readings) > 0 {
		if err := emit(TypeWatched+"/"+now.Format(time.RFC3339Nano), TypeWatched, "", map[string]any{"readings": readings, "lines": w.Below}); err != nil {
			return err
		}
		w.watched = true
	}
	st.LastPass = now
	return w.Log.SetMark(ctx, MarkName, st)
}
