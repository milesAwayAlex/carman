// Package disk watches the free space of the cluster's nodes and tells the
// owner, through the dispatcher's notices, well before the kubelet's
// eviction threshold (ADR 0124). It uses no model.
//
// Each pass reads every node's filesystems as its kubelet counts them (the
// stats summary: the node's filesystem, and the container runtime's image
// and container filesystems where they are others) and takes the lowest.
// The installation names lines (25Gi, 15Gi): crossing one downwards is
// recorded as node.disk.low, which the notices tell, once per crossing. A
// line is crossed again only after free space has come back above it by a
// margin (a tenth of the line, a GiB at least), recorded as
// node.disk.recovered, so that space that wavers about a line is told
// once. Every line but the last is told only once the measure has stayed
// under it for After (dispatcher.disk.after): a filesystem that the
// kubelet's image collection, or a volume leaving, brings back above the
// line within that time is recorded (node.disk.low with Withheld) and not
// told. The last line is told at once. A watch that cannot read for a while is recorded as
// node.disk.unread and told once, until it reads again: a watch that has
// stopped seeing is itself a disk that may fill unseen.
//
// What it has told is kept in a mark of the log, so that a restart tells
// nothing twice; each event's ID is made from the count of crossings, so
// a pass that stops between the event and the mark emits the same event
// again, which the log keeps once.
//
// It reads the filesystems' inodes too, where the kubelet counts them, and
// tells at the same lines taken as shares of each filesystem's size (25Gi
// of 200Gi: 12.5% of its inodes free). And it keeps the hold (ADR
// 0141): under AdmitBelow, of free space or of inodes so
// taken, no new session starts (disk.held) until it is back above the
// line by the margin (disk.released); a Gate says so to the dispatcher's
// admission and the session tiers.
package disk

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	// InodesFree of Inodes, where the kubelet counts them (a filesystem
	// that makes inodes as it needs them has none to count: zero).
	InodesFree uint64 `json:"inodes_free,omitempty"`
	Inodes     uint64 `json:"inodes,omitempty"`
}

// InodesAsBytes is the share of its inodes free, as so many bytes of its
// size: what is compared with the lines, so that a line of 25Gi on a
// filesystem of 200Gi is 12.5% of its inodes free. Zero, false where the
// inodes are not counted.
func (f FS) InodesAsBytes() (uint64, bool) {
	if f.Inodes == 0 || f.Capacity == 0 {
		return 0, false
	}
	return uint64(float64(min(f.InodesFree, f.Inodes)) / float64(f.Inodes) * float64(f.Capacity)), true
}

// Share is n bytes as a percentage of the filesystem's size.
func (f FS) Share(n uint64) float64 {
	if f.Capacity == 0 {
		return 0
	}
	return float64(n) / float64(f.Capacity) * 100
}

// InodeShare is the percentage of its inodes free.
func (f FS) InodeShare() float64 {
	if f.Inodes == 0 {
		return 0
	}
	return float64(min(f.InodesFree, f.Inodes)) / float64(f.Inodes) * 100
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

// LowestInodes is the filesystem with the least share of its inodes free,
// of those whose inodes are counted.
func (r Reading) LowestInodes() (FS, bool) {
	var low FS
	var lowBytes uint64
	found := false
	for _, f := range r.FS {
		if b, ok := f.InodesAsBytes(); ok && (!found || b < lowBytes) {
			low, lowBytes, found = f, b, true
		}
	}
	return low, found
}

// Reader reads the nodes. It may return the readings it has together with
// an error for the nodes it could not read.
type Reader interface {
	Read(ctx context.Context) ([]Reading, error)
}

// Low is a node.disk.low's data.
type Low struct {
	Node       string   `json:"node"`
	Filesystem string   `json:"filesystem"`
	Free       uint64   `json:"free"`
	Capacity   uint64   `json:"capacity"`
	Below      uint64   `json:"below"`
	Line       int      `json:"line"` // 1 for the first (highest) line
	Lines      []uint64 `json:"lines"`
	Last       bool     `json:"last"` // the lowest line
	Holders    []Holder `json:"holders,omitempty"`
	// Since is when it fell under the line, on a crossing told only once
	// it had stayed under it for After (dispatcher.disk.after, in
	// After); the figures are then those of the reading that told it.
	Since time.Time `json:"since,omitempty"`
	After string    `json:"after,omitempty"`
	// Withheld: it came back above the line within After, and is not
	// told; the figures are the lowest it read meanwhile, and Back what
	// it had free when it came back.
	Withheld string `json:"withheld,omitempty"`
	Back     uint64 `json:"back,omitempty"`
	// Inodes: it is the filesystem's inodes that fell under the line,
	// taken as a share of its size; Free and Capacity are then its bytes.
	Inodes *InodeFigures `json:"inodes,omitempty"`
	// Setting is the value that gives the lines: dispatcher.disk.below,
	// or the filesystem's own (dispatcher.disk.filesystems.NAME.below).
	Setting string `json:"setting,omitempty"`
	// Volumes: the filesystem is the one the hold reads
	// (dispatcher.disk.admitOn), where sessions' volumes are.
	Volumes bool `json:"volumes,omitempty"`
	// Holds: new sessions are held from this reading on (disk.held, told
	// with this notice): they start again above HoldAbove.
	Holds     bool      `json:"holds,omitempty"`
	HoldAbove string    `json:"hold_above,omitempty"`
	At        time.Time `json:"at"`
}

// InodeFigures are a filesystem's inodes, as a crossing tells them.
type InodeFigures struct {
	Free  uint64 `json:"free"`
	Total uint64 `json:"total"`
	// Share is the percentage free; Line the line's, as a share of the
	// filesystem's size.
	Share float64 `json:"share"`
	Line  float64 `json:"line"`
}

// Recovered is a node.disk.recovered's data.
type Recovered struct {
	Node       string    `json:"node"`
	Free       uint64    `json:"free"`
	Above      uint64    `json:"above"`
	Inodes     bool      `json:"inodes,omitempty"`
	Filesystem string    `json:"filesystem,omitempty"`
	At         time.Time `json:"at"`
}

// Unread is a node.disk.unread's data. Why is the kind of failure in words
// fit for a notice; Error is what was said, kept in the log only.
type Unread struct {
	Why   string    `json:"why"`
	Error string    `json:"error"`
	Since time.Time `json:"since"`
	Read  []string  `json:"read,omitempty"` // the nodes that were read
	// HoldBlind: the hold (dispatcher.disk.admitBelow) cannot read the
	// filesystem it reads on every node either; Held is the hold in
	// force, which then stays until it can.
	HoldBlind bool  `json:"hold_blind,omitempty"`
	Held      *Held `json:"held,omitempty"`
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
	// Below are the lines, in bytes, highest first: of every filesystem
	// not in Filesystems, taken together (the lowest of them).
	Below []uint64
	// Filesystems are those with lines of their own, by the kubelet's
	// name (node, image, container; dispatcher.disk.filesystems): each
	// told apart from the others, at its own lines.
	Filesystems map[string]Lines
	// Every is how often it reads; five minutes when zero.
	Every time.Duration
	// UnreadAfter is how long it fails to read before it tells; fifteen
	// minutes when zero.
	UnreadAfter time.Duration
	// AdmitBelow is the line under which no new session starts
	// (dispatcher.disk.admitBelow), in bytes; zero holds nothing. Gate is
	// told the hold at each pass.
	AdmitBelow uint64
	// AdmitOn is the filesystem the hold reads, by the kubelet's name
	// (dispatcher.disk.admitOn): the disk where sessions' volumes are. It
	// reads no other: a node whose summary does not name it is not read
	// for the hold. Empty: the lowest of each node's filesystems.
	AdmitOn string
	// AdmitInodes is the share of its inodes free, in percent, under which
	// the hold holds too (dispatcher.disk.admitInodesBelow); zero:
	// AdmitBelow taken as a share of the filesystem's size.
	AdmitInodes float64
	// After is how long the measure must stay under a line that is not
	// the last before it is told (dispatcher.disk.after; an hour as the
	// chart ships it): one that comes back above the line within it is
	// recorded and not told. The notice of a hold that does not begin
	// with a crossing told waits as long (TypeHeldAfter). Zero: at once.
	After  time.Duration
	Gate   *Gate
	Logger *slog.Logger
	Now    func() time.Time

	watched bool
}

// Lines are a filesystem's own (ADR 0141): the lines it is
// told at, highest first. Which filesystem the hold reads is not theirs
// to say: Watch.AdmitOn names it.
type Lines struct {
	Below []uint64
}

// FSWords names a filesystem as the kubelet's summary does, in words.
func FSWords(name string) string {
	switch name {
	case "node":
		return "the kubelet's filesystem (node: pods' emptyDirs, logs and writable layers)"
	case "image":
		return "the container images' filesystem (image)"
	case "container":
		return "the containers' filesystem (container)"
	}
	return "a filesystem"
}

// VolumesWords names the filesystem the hold reads (dispatcher.disk.admitOn):
// the disk where sessions' volumes are.
func VolumesWords(name string) string {
	return "the disk where sessions' volumes are (" + name + ")"
}

// own is whether a filesystem has lines of its own.
func (w *Watch) own(name string) bool {
	_, ok := w.Filesystems[name]
	return ok
}

// shared are a reading's filesystems without lines of their own.
func (w *Watch) shared(r Reading) Reading {
	if len(w.Filesystems) == 0 {
		return r
	}
	out := r
	out.FS = slices.DeleteFunc(slices.Clone(r.FS), func(f FS) bool { return w.own(f.Name) })
	return out
}

// fsState is a filesystem with lines of its own, as nodeState is the rest.
type fsState struct {
	Under          []uint64  `json:"under,omitempty"`
	Crossings      int       `json:"crossings"`
	Waiting        []Waiting `json:"waiting,omitempty"`
	InodesUnder    []uint64  `json:"inodes_under,omitempty"`
	InodeCrossings int       `json:"inode_crossings,omitempty"`
	InodesWaiting  []Waiting `json:"inodes_waiting,omitempty"`
}

// Waiting is a line crossed that waits for After before it is told.
type Waiting struct {
	Line  uint64    `json:"line"`
	Since time.Time `json:"since"`
	// Lowest is the lowest reading since, as a crossing would tell it,
	// and Value its measure: free space, or inodes as bytes.
	Lowest Low    `json:"lowest"`
	Value  uint64 `json:"value"`
}

// marks are what the watch keeps of one measure: the lines it was told
// to be under, the crossings, and the lines that wait.
type marks struct {
	under     *[]uint64
	crossings *int
	waiting   *[]Waiting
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
	// Waiting are the lines it fell under that wait for After.
	Waiting []Waiting `json:"waiting,omitempty"`
	// InodesUnder, InodeCrossings and InodesWaiting are the same of its
	// inodes.
	InodesUnder    []uint64  `json:"inodes_under,omitempty"`
	InodeCrossings int       `json:"inode_crossings,omitempty"`
	InodesWaiting  []Waiting `json:"inodes_waiting,omitempty"`
	// Own are its filesystems with lines of their own, by name.
	Own map[string]*fsState `json:"own,omitempty"`
}

type state struct {
	Nodes        map[string]*nodeState `json:"nodes"`
	FailingSince *time.Time            `json:"failing_since,omitempty"`
	UnreadTold   bool                  `json:"unread_told,omitempty"`
	Unread       int                   `json:"unread,omitempty"`
	// LastPass is when a pass last ended: a failure that follows a long
	// gap (the dispatcher was down) is counted from now.
	LastPass time.Time `json:"last_pass,omitempty"`
	// Hold is the hold in force, nil for none; Holds counts them.
	Hold  *Held `json:"hold,omitempty"`
	Holds int   `json:"holds,omitempty"`
	// HoldBlindSince is since when the hold has not read its filesystem
	// of every node whole; UnreadHeld is the count of the hold (Holds)
	// last told in a node.disk.unread as staying for that.
	HoldBlindSince *time.Time `json:"hold_blind_since,omitempty"`
	UnreadHeld     int        `json:"unread_held,omitempty"`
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
			// A line that waits is one it was under too.
			under := slices.Clone(ns.Under)
			for _, wt := range ns.Waiting {
				under = append(under, wt.Line)
			}
			if len(under) > 0 {
				l.Under = slices.Min(under)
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
	if w.Gate != nil && st.Hold != nil {
		// Held from the mark, before the kubelets are read: a pass that
		// fails after this does not open the gate.
		w.Gate.Set(st.Hold)
	}
	emit := func(id, typ, subject string, data any) error {
		b, _ := json.Marshal(data)
		return w.Log.Emit(ctx, dispatch.Event{ID: id, Type: typ, Source: Source, Subject: subject, Time: now, Data: b})
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	readings, rerr := w.Reader.Read(rctx)
	cancel()
	if w.AdmitBelow > 0 && w.AdmitOn != "" {
		// A summary that does not name the filesystem the hold reads is a
		// reading the hold does not have: said as one that fails.
		var absent []error
		for _, r := range readings {
			if _, ok := w.holdFS(r); !ok && !slices.Contains(r.Missing, w.AdmitOn) {
				absent = append(absent, fmt.Errorf("node %s: %w", r.Node, absentError{w.AdmitOn}))
			}
		}
		if len(absent) > 0 {
			rerr = errors.Join(append([]error{rerr}, absent...)...)
		}
	}
	after := w.UnreadAfter
	if after <= 0 {
		after = 15 * time.Minute
	}
	// A gap longer than a pass's own interval allows is the dispatcher
	// having been down, not the watch failing: the failure is counted from
	// now. The gap allowed is the longer of UnreadAfter and two intervals,
	// so that a watch read less often than UnreadAfter still tells.
	gap := now.Sub(st.LastPass) > max(after, 2*w.every())
	if st.FailingSince != nil && !st.UnreadTold && gap {
		st.FailingSince = nil
	}
	ms, whole := w.holdReadings(readings, rerr)
	if blind := w.AdmitBelow > 0 && !whole; !blind {
		st.HoldBlindSince = nil
	} else if st.HoldBlindSince == nil || gap {
		st.HoldBlindSince = &now
	}
	start, release := w.hold(&st, ms, whole, now)
	// The hold told with a crossing of this pass, if one is told: one
	// that begins, or one in force whose notice waits.
	telling := start
	if telling == nil && release == nil && st.Hold != nil && st.Hold.Waiting {
		telling = st.Hold
	}
	// The nodes read whole, and the last reading of the others as it was
	// before this pass, for a notice that it cannot read.
	var wholeNodes []string
	read := map[string]bool{}
	for _, r := range readings {
		if len(r.Missing) == 0 {
			wholeNodes = append(wholeNodes, r.Node)
			read[r.Node] = true
		}
	}
	last := st.last(read)
	for _, r := range readings {
		if len(r.FS) == 0 {
			continue
		}
		ns := st.Nodes[r.Node]
		if ns == nil {
			ns = &nodeState{}
			st.Nodes[r.Node] = ns
		}
		// The filesystems with no lines of their own, together (the lowest
		// of them), as ADR 0124 told them; then each with its own.
		var id string
		if sh := w.shared(r); len(sh.FS) > 0 {
			ids, err := w.measure(sh, w.Below, "", "", marks{&ns.Under, &ns.Crossings, &ns.Waiting},
				marks{&ns.InodesUnder, &ns.InodeCrossings, &ns.InodesWaiting}, telling, now, emit)
			if err != nil {
				return err
			}
			id = ids
			// A reading without some of its filesystems is no last
			// reading (track).
			if len(r.Missing) == 0 {
				ns.Free, ns.At = sh.Lowest().Available, now
			}
		}
		for _, f := range r.FS {
			l, ok := w.Filesystems[f.Name]
			if !ok {
				continue
			}
			if ns.Own == nil {
				ns.Own = map[string]*fsState{}
			}
			fs := ns.Own[f.Name]
			if fs == nil {
				fs = &fsState{}
				ns.Own[f.Name] = fs
			}
			one := r
			one.FS = []FS{f}
			ids, err := w.measure(one, l.Below, "fs/"+f.Name+"/", "dispatcher.disk.filesystems."+f.Name+".below",
				marks{&fs.Under, &fs.Crossings, &fs.Waiting}, marks{&fs.InodesUnder, &fs.InodeCrossings, &fs.InodesWaiting}, telling, now, emit)
			if err != nil {
				return err
			}
			id = cmp.Or(id, ids)
		}
		if telling != nil && r.Node == telling.Node && id != "" && telling.Low == "" {
			telling.Low = id
		}
	}
	if err := w.holdEvents(&st, start, release, ms, now, emit); err != nil {
		return err
	}
	if rerr != nil {
		if st.FailingSince == nil {
			st.FailingSince = &now
		}
		// Told once, until it reads again; and once more for a hold in
		// force that it has not told to stay for it, as the owner may
		// have to act: a hold that cannot read does not end.
		heldBlind := st.Hold != nil && st.HoldBlindSince != nil && st.UnreadHeld != st.Holds && now.Sub(*st.HoldBlindSince) >= after
		if (!st.UnreadTold && now.Sub(*st.FailingSince) >= after) || heldBlind {
			u := Unread{Why: Why(rerr), Error: rerr.Error(), Since: *st.FailingSince, HoldBlind: st.HoldBlindSince != nil, Read: wholeNodes, Last: last, At: now}
			if u.HoldBlind && st.Hold != nil {
				u.Held = st.Hold
			}
			if err := emit(fmt.Sprintf("%s/%d", TypeUnread, st.Unread+1), TypeUnread, "", u); err != nil {
				return err
			}
			st.Unread++
			st.UnreadTold = true
			if u.Held != nil {
				st.UnreadHeld = st.Holds
			}
		}
		if w.Logger != nil {
			w.Logger.Warn("the node disk watch could not read", "error", rerr)
		}
	} else {
		st.FailingSince, st.UnreadTold = nil, false
	}
	if !w.watched && len(readings) > 0 {
		if err := emit(TypeWatched+"/"+now.Format(time.RFC3339Nano), TypeWatched, "", map[string]any{"readings": readings, "lines": w.Below}); err != nil {
			return err
		}
		w.watched = true
	}
	st.LastPass = now
	if w.Gate != nil {
		var blind time.Time
		if st.Hold != nil && st.HoldBlindSince != nil {
			blind = *st.HoldBlindSince
		}
		w.Gate.set(st.Hold, ms, blind, now)
	}
	return w.Log.SetMark(ctx, MarkName, st)
}

// measure tracks a reading's filesystems (the lowest of them) past
// lines, by free space and by inodes. It gives the ID of a low event
// that tells the hold start, if one.
func (w *Watch) measure(r Reading, lines []uint64, group, setting string, bytes, inodes marks,
	start *Held, now time.Time, emit func(id, typ, subject string, data any) error) (string, error) {
	// The hold is told with a crossing of the filesystems it read.
	holds := start != nil && start.Node == r.Node && slices.ContainsFunc(r.FS, func(f FS) bool { return f.Name == start.Filesystem })
	low := r.Lowest()
	id, err := w.track(r, low, low.Available, false, lines, group, setting, bytes, holds, start, now, emit)
	if err != nil {
		return "", err
	}
	if f, ok := r.LowestInodes(); ok {
		eq, _ := f.InodesAsBytes()
		iid, err := w.track(r, f, eq, true, lines, group, setting, inodes, holds, start, now, emit)
		if err != nil {
			return "", err
		}
		id = cmp.Or(id, iid)
	}
	if !holds {
		return "", nil
	}
	return id, nil
}

// track takes one measure of a node (its lowest free space, or its
// inodes free as bytes at their share) past the lines: a crossing told
// once, the lowest line crossed since the last pass; a line told again
// only once the measure came back above it by the margin. A line that is
// not the last waits for After before it is told, and is recorded
// withheld if the measure comes back above it first. It gives the ID of
// the low event it emitted to be told, if one.
func (w *Watch) track(r Reading, f FS, free uint64, inodes bool, lines []uint64, group, setting string, m marks, holds bool, start *Held, now time.Time,
	emit func(id, typ, subject string, data any) error) (string, error) {
	// What it was told of, or waits on, that is no line now is forgotten.
	*m.under = slices.DeleteFunc(*m.under, func(l uint64) bool { return !slices.Contains(lines, l) })
	*m.waiting = slices.DeleteFunc(*m.waiting, func(wt Waiting) bool { return !slices.Contains(lines, wt.Line) || slices.Contains(*m.under, wt.Line) })
	kind := group
	if inodes {
		kind += "inodes/"
	}
	waits := func(l uint64) bool {
		return slices.ContainsFunc(*m.waiting, func(wt Waiting) bool { return wt.Line == l })
	}
	// low is the crossing of a line as this reading has it.
	low := func(line uint64) Low {
		k := slices.Index(lines, line)
		d := Low{Node: r.Node, Filesystem: f.Name, Free: f.Available, Capacity: f.Capacity,
			Below: line, Line: k + 1, Lines: lines, Last: k == len(lines)-1, Holders: r.Holders, Setting: setting, At: now}
		if inodes {
			d.Inodes = &InodeFigures{Free: f.InodesFree, Total: f.Inodes, Share: f.InodeShare(), Line: f.Share(line)}
		}
		d.Volumes = w.AdmitBelow > 0 && w.AdmitOn != "" && f.Name == w.AdmitOn
		return d
	}
	emitLow := func(d Low) (string, error) {
		id := fmt.Sprintf("%s/%s/%s%d/%d", TypeLow, r.Node, kind, d.Below, *m.crossings+1)
		if d.Withheld != "" {
			// An ID of its own: a pass that stopped before its mark, and
			// a crossing told after it at the same count, keep both.
			id += "/withheld"
		}
		if err := emit(id, TypeLow, r.Node, d); err != nil {
			return "", err
		}
		*m.crossings++
		return id, nil
	}
	tell := func(d Low) (string, error) {
		if holds {
			d.Holds, d.HoldAbove = true, start.AboveWords()
		}
		return emitLow(d)
	}
	// A reading without some of its filesystems (Missing) may tell a
	// crossing, for what it has is under the line, but it is no
	// recovery: the filesystem it lacks may be the one still under the
	// line, and the kubelet's own is the one it evicts on.
	whole := len(r.Missing) == 0
	// A line that waits, which the measure came back above: recorded, not
	// told; one record, for the lowest such line.
	if whole {
		var back []Waiting
		*m.waiting = slices.DeleteFunc(*m.waiting, func(wt Waiting) bool {
			if free >= wt.Line {
				back = append(back, wt)
				return true
			}
			return false
		})
		if len(back) > 0 {
			b := slices.MinFunc(back, func(a, b Waiting) int { return cmp.Compare(a.Line, b.Line) })
			d := b.Lowest
			d.Since, d.After, d.At = b.Since, w.After.String(), now
			if !inodes {
				d.Back = f.Available
			}
			// Not "within After": the first reading above the line may
			// come after a time the watch did not read.
			d.Withheld = fmt.Sprintf("it came back above the line before a reading found it under it for %s (dispatcher.disk.after): under it from %s UTC, above it at the reading of %s",
				w.After, b.Since.UTC().Format("2006-01-02 15:04"), now.UTC().Format("2006-01-02 15:04 UTC"))
			if _, err := emitLow(d); err != nil {
				return "", err
			}
		}
	}
	for i := range *m.waiting {
		if wt := &(*m.waiting)[i]; free < wt.Value {
			wt.Lowest, wt.Value = low(wt.Line), free
		}
	}
	var fresh []uint64
	for _, l := range lines {
		if free < l && !slices.Contains(*m.under, l) && !waits(l) {
			fresh = append(fresh, l)
		}
	}
	var told string
	if len(fresh) > 0 {
		line := fresh[len(fresh)-1]
		if w.After <= 0 || line == lines[len(lines)-1] {
			// One event, at once, for the lowest line crossed since the
			// last pass; the lines that waited go with it.
			id, err := tell(low(line))
			if err != nil {
				return "", err
			}
			told = id
			*m.under = append(*m.under, fresh...)
			for _, wt := range *m.waiting {
				*m.under = append(*m.under, wt.Line)
			}
			*m.waiting = nil
		} else {
			for _, l := range fresh {
				*m.waiting = append(*m.waiting, Waiting{Line: l, Since: now, Lowest: low(l), Value: free})
			}
		}
	}
	// The lines it has stayed under for After: told now, one event for
	// the lowest. A line that waits and is now the last (the lines were
	// changed in the values) is told at once, as the last is.
	var ripe []Waiting
	*m.waiting = slices.DeleteFunc(*m.waiting, func(wt Waiting) bool {
		if free < wt.Line && (now.Sub(wt.Since) >= w.After || wt.Line == lines[len(lines)-1]) {
			ripe = append(ripe, wt)
			return true
		}
		return false
	})
	if len(ripe) > 0 {
		b := slices.MinFunc(ripe, func(a, b Waiting) int { return cmp.Compare(a.Line, b.Line) })
		d := low(b.Line)
		d.Since, d.After = b.Since, w.After.String()
		id, err := tell(d)
		if err != nil {
			return "", err
		}
		told = id
		for _, wt := range ripe {
			*m.under = append(*m.under, wt.Line)
		}
	}
	if !whole {
		return told, nil
	}
	// A line told is told again only once free space came back above
	// it by the margin.
	var back []uint64
	for _, l := range *m.under {
		if free >= l+Margin(l) {
			back = append(back, l)
		}
	}
	if len(back) > 0 {
		above := slices.Min(back)
		d := Recovered{Node: r.Node, Free: f.Available, Above: above, Inodes: inodes, Filesystem: f.Name, At: now}
		if err := emit(fmt.Sprintf("%s/%s/%s%d/%d", TypeRecovered, r.Node, kind, above, *m.crossings), TypeRecovered, r.Node, d); err != nil {
			return "", err
		}
		*m.under = slices.DeleteFunc(*m.under, func(l uint64) bool { return slices.Contains(back, l) })
	}
	return told, nil
}
