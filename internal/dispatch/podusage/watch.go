// Package podusage records what the node's pods use, the nodes' pressure,
// and how long pods waited to be scheduled (ADR new-pod-usage), with no
// model.
//
// Every minute it reads each node's kubelet stats summary (as the disk
// watch of ADR 0124 does, with the same rights) and keeps, for each pod,
// its memory working set and its CPU in cores, and for each node its CPU
// and memory used and had and its pressure stall shares (CPU, memory and
// I/O). It lists the pods of the installation's namespace and of the
// sandbox to say whom each pod is for, from the pod's labels, its
// controller and the dispatcher's records of sessions; where that cannot
// be said, the record says why. A pod of those namespaces that is not
// scheduled a minute after it was made is recorded as pod.unscheduled,
// with the scheduler's reason and message, once.
//
// CPU is the mean over the minute, from the cumulative counters of two
// readings (the kubelet's own rate over its last few seconds for the
// first reading of a pod); pressure the share of the minute stalled,
// from the PSI totals (the 60-second average for the first reading).
// The store rolls minutes into five-minute and hourly rows and lets each
// go after its time.
package podusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
)

// TypeUnscheduled is a pod not scheduled a minute after it was made.
const TypeUnscheduled = "pod.unscheduled"

// Source is the source of the events it records.
const Source = "podusage"

// Unscheduled is a pod.unscheduled's data.
type Unscheduled struct {
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	UID       string    `json:"uid"`
	Owner     Owner     `json:"owner"`
	Created   time.Time `json:"created"`
	Reason    string    `json:"reason,omitempty"`
	Message   string    `json:"message,omitempty"`
	At        time.Time `json:"at"`
}

// NodeSample is one reading of a node.
type NodeSample struct {
	Node string `json:"node"`
	// CPU: cores used (the mean since the last reading), and had.
	CPU         float64 `json:"cpu"`
	CPUCapacity float64 `json:"cpu_capacity"`
	// Memory: the working set, what is available, and what the node has.
	Memory         uint64 `json:"memory"`
	MemoryAvail    uint64 `json:"memory_available"`
	MemoryCapacity uint64 `json:"memory_capacity"`
	// The shares of time stalled (0 to 1) since the last reading.
	CPUSome    float64 `json:"cpu_some"`
	MemorySome float64 `json:"memory_some"`
	MemoryFull float64 `json:"memory_full"`
	IOSome     float64 `json:"io_some"`
	IOFull     float64 `json:"io_full"`
	// Pods with figures in the summary, and of those, sessions' pods.
	Pods     int `json:"pods"`
	Sessions int `json:"sessions"`
}

// PodSample is one reading of a pod.
type PodSample struct {
	Node      string  `json:"node"`
	Namespace string  `json:"namespace"`
	Pod       string  `json:"pod"`
	UID       string  `json:"uid"`
	Owner     Owner   `json:"owner"`
	CPU       float64 `json:"cpu"`    // cores
	Memory    uint64  `json:"memory"` // working set, bytes
}

// Start is when a pod was made and scheduled; while it is not, the
// scheduler's reason.
type Start struct {
	UID       string
	Namespace string
	Pod       string
	Owner     Owner
	Created   time.Time
	Scheduled time.Time // zero while it is not
	Reason    string
	Message   string
	// Gone is when it was found deleted, or ended, before it was
	// scheduled.
	Gone time.Time
}

// Record is one pass's readings.
type Record struct {
	At     time.Time
	Nodes  []NodeSample
	Pods   []PodSample
	Starts []Start
}

// Kubelet is how the nodes are read (disk.Kubelet).
type Kubelet interface {
	Nodes(ctx context.Context) ([]disk.Node, error)
	Get(ctx context.Context, url string, v any) error
}

// Lister lists a namespace's pods that have not ended (the API server
// filters them by phase).
type Lister interface {
	Pods(ctx context.Context, namespace string) ([]Pod, error)
	// Named lists the namespace's pods of the name, whatever their phase:
	// one, or none once it is deleted.
	Named(ctx context.Context, namespace, name string) ([]Pod, error)
}

// Store keeps the readings.
type Store interface {
	// SessionsOf is each session's agent and task, of those it knows.
	SessionsOf(ctx context.Context, ids []string) (map[string]SessionOf, error)
	RecordUsage(ctx context.Context, r Record) error
	// RollUsage makes the five-minute and hourly rows of the buckets
	// that ended after since (RollBack before now when zero) and by now,
	// and lets go what is past its time.
	RollUsage(ctx context.Context, since, now time.Time) error
}

// Log is where pod.unscheduled is recorded.
type Log interface {
	Emit(ctx context.Context, e dispatch.Event) error
}

// Watch reads the nodes every so often.
type Watch struct {
	Kubelet Kubelet
	Pods    Lister
	// Home is the installation's namespace; Sandbox the agents' sandbox,
	// if there is one. Their pods are listed; other namespaces' pods are
	// recorded with their namespace and no owner.
	Home, Sandbox string
	Store         Store
	Log           Log
	// Every is how often it reads; a minute when zero.
	Every time.Duration
	// UnscheduledAfter is how long a pod may wait to be scheduled before
	// it is recorded; a minute when zero.
	UnscheduledAfter time.Duration
	Logger           *slog.Logger
	Now              func() time.Time

	cpu  map[string]cpuMark   // by pod UID, and "node/NAME"
	psi  map[string]psiMark   // by node and line
	told map[string]bool      // pod.unscheduled recorded, by UID
	done map[string]bool      // scheduled and recorded, by UID
	seen map[string]time.Time // when each mark was last read, to forget
	// waiting: the pods listed unscheduled, by UID, as last recorded.
	waiting map[string]Start
	// rolled is when the rows were last rolled.
	rolled time.Time
}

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
	return time.Minute
}

// Run reads until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	for {
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil && w.Logger != nil {
			w.Logger.Warn("the pods' usage", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.every()):
		}
	}
}

const passTimeout = 30 * time.Second

// Pass reads once and records what it read. A node or namespace it could
// not read is in its error, and what it could read is recorded.
func (w *Watch) Pass(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	now := w.now().UTC()
	if w.cpu == nil {
		w.cpu, w.psi, w.told, w.done, w.seen = map[string]cpuMark{}, map[string]psiMark{}, map[string]bool{}, map[string]bool{}, map[string]time.Time{}
		w.waiting = map[string]Start{}
	}
	var errs []error
	nodes, err := w.Kubelet.Nodes(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	type read struct {
		node disk.Node
		s    Summary
	}
	var summaries []read
	for _, n := range nodes {
		var s Summary
		if err := w.Kubelet.Get(ctx, n.Summary, &s); err != nil {
			errs = append(errs, fmt.Errorf("node %s: %w", n.Name, err))
			continue
		}
		summaries = append(summaries, read{n, s})
	}

	// The pods of the namespaces read, by UID.
	listed := map[string]Pod{}
	readNS := map[string]string{} // namespace: "" listed, else why not
	for _, ns := range []string{w.Home, w.Sandbox} {
		if ns == "" {
			continue
		}
		pods, err := w.Pods.Pods(ctx, ns)
		if err != nil {
			errs = append(errs, fmt.Errorf("pods of %s: %w", ns, err))
			readNS[ns] = UnknownNoList
			continue
		}
		readNS[ns] = ""
		for _, p := range pods {
			listed[p.Metadata.UID] = p
		}
	}
	owners := map[string]Owner{}
	var ids []string
	for uid, p := range listed {
		o := ownerOf(p, w.Home, listed)
		owners[uid] = o
		if o.Session != "" {
			ids = append(ids, o.Session)
		}
	}
	sessions := map[string]SessionOf{}
	if len(ids) > 0 {
		slices.Sort(ids)
		if sessions, err = w.Store.SessionsOf(ctx, slices.Compact(ids)); err != nil {
			errs = append(errs, err)
			sessions = map[string]SessionOf{}
		}
	}
	for uid, o := range owners {
		owners[uid] = withRecords(o, sessions)
	}
	ownerOfRef := func(ns, uid string) Owner {
		if o, ok := owners[uid]; ok {
			return o
		}
		why, read := readNS[ns]
		switch {
		case !read:
			return Owner{Kind: KindOther, Unknown: UnknownNotRead}
		case why != "":
			return Owner{Kind: KindOther, Unknown: why}
		}
		return Owner{Kind: KindOther, Unknown: UnknownNotListed}
	}

	rec := Record{At: now}
	for _, r := range summaries {
		ns := w.node(r.node, r.s, now)
		for _, p := range r.s.Pods {
			if p.Memory == nil || p.Memory.WorkingSetBytes == nil {
				continue
			}
			ps := PodSample{Node: r.node.Name, Namespace: p.PodRef.Namespace, Pod: p.PodRef.Name, UID: p.PodRef.UID,
				Owner: ownerOfRef(p.PodRef.Namespace, p.PodRef.UID), Memory: *p.Memory.WorkingSetBytes}
			mark := w.cpu[p.PodRef.UID]
			var before *cpuMark
			if !mark.At.IsZero() {
				before = &mark
			}
			if c, m, ok := cpuCores(p.CPU, before); ok {
				ps.CPU = c
				if !m.At.IsZero() {
					w.cpu[p.PodRef.UID] = m
					w.seen[p.PodRef.UID] = now
				}
			}
			ns.Pods++
			if ps.Owner.Kind == KindSession {
				ns.Sessions++
			}
			rec.Pods = append(rec.Pods, ps)
		}
		rec.Nodes = append(rec.Nodes, ns)
	}

	// When each listed pod was made and scheduled, and the ones left
	// unscheduled too long.
	after := w.UnscheduledAfter
	if after <= 0 {
		after = time.Minute
	}
	uids := slices.Sorted(maps.Keys(listed))
	for _, uid := range uids {
		p := listed[uid]
		if w.done[uid] {
			continue
		}
		at, reason, message := scheduled(p)
		st := Start{UID: uid, Namespace: p.Metadata.Namespace, Pod: p.Metadata.Name, Owner: owners[uid],
			Created: p.Metadata.CreationTimestamp.UTC(), Scheduled: at.UTC(), Reason: reason, Message: message}
		if at.IsZero() {
			st.Scheduled = time.Time{}
		}
		rec.Starts = append(rec.Starts, st)
		if !at.IsZero() || ended(p) {
			if at.IsZero() {
				st.Gone = now // ended unscheduled
			}
			w.done[uid] = true
			delete(w.waiting, uid)
			continue
		}
		w.waiting[uid] = st
		if w.told[uid] || now.Sub(st.Created) < after {
			continue
		}
		d := Unscheduled{Namespace: st.Namespace, Pod: st.Pod, UID: uid, Owner: st.Owner, Created: st.Created,
			Reason: reason, Message: message, At: now}
		b, _ := json.Marshal(d)
		e := dispatch.Event{ID: TypeUnscheduled + "/" + uid, Type: TypeUnscheduled, Source: Source,
			Subject: st.Namespace + "/" + st.Pod, Time: now, Data: b}
		if err := w.Log.Emit(ctx, e); err != nil {
			errs = append(errs, err)
			continue
		}
		w.told[uid] = true
	}
	// A pod listed unscheduled that its namespace's listing no longer has
	// has ended (the listing leaves out ended pods) or was deleted. Read
	// by its name, whatever its phase: one scheduled since is recorded so,
	// one deleted or ended unscheduled as gone; not left waiting.
	for _, uid := range slices.Sorted(maps.Keys(w.waiting)) {
		st := w.waiting[uid]
		if _, ok := listed[uid]; ok {
			continue
		}
		if why, read := readNS[st.Namespace]; !read || why != "" {
			continue
		}
		named, err := w.Pods.Named(ctx, st.Namespace, st.Pod)
		if err != nil {
			errs = append(errs, fmt.Errorf("pod %s/%s: %w", st.Namespace, st.Pod, err))
			continue
		}
		var p *Pod
		for i := range named {
			if named[i].Metadata.UID == uid { // not another pod made since with the name
				p = &named[i]
			}
		}
		if p != nil {
			at, reason, message := scheduled(*p)
			switch {
			case !at.IsZero():
				st.Scheduled, st.Reason, st.Message = at.UTC(), "", ""
			case ended(*p):
				if reason != "" {
					st.Reason, st.Message = reason, message
				}
				st.Gone = now
			default:
				continue // still waiting (out of the listing's selector)
			}
		} else {
			st.Gone = now
		}
		rec.Starts = append(rec.Starts, st)
		delete(w.waiting, uid)
	}
	// Forget what has gone: a pod's marks once it was not read for an
	// hour, and what was told of pods no longer listed.
	for k, t := range w.seen {
		if now.Sub(t) > time.Hour {
			delete(w.cpu, k)
			delete(w.psi, k)
			delete(w.seen, k)
		}
	}
	for uid := range w.done {
		if _, ok := listed[uid]; !ok {
			delete(w.done, uid)
			delete(w.told, uid)
		}
	}
	for uid := range w.told {
		if _, ok := listed[uid]; !ok {
			delete(w.told, uid)
		}
	}
	sort.Slice(rec.Pods, func(i, j int) bool { return rec.Pods[i].UID < rec.Pods[j].UID })
	if len(rec.Nodes) > 0 || len(rec.Starts) > 0 {
		if err := w.Store.RecordUsage(ctx, rec); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	if err := w.Store.RollUsage(ctx, w.rolled, now); err != nil {
		errs = append(errs, err)
	} else {
		w.rolled = now
	}
	return errors.Join(errs...)
}

// ended is whether the pod has ended.
func ended(p Pod) bool { return p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" }

// node is a node's sample from its summary.
func (w *Watch) node(n disk.Node, s Summary, now time.Time) NodeSample {
	out := NodeSample{Node: n.Name}
	if c, err := Cores(n.Capacity["cpu"]); err == nil {
		out.CPUCapacity = c
	}
	if m, err := Bytes(n.Capacity["memory"]); err == nil && m > 0 {
		out.MemoryCapacity = uint64(m)
	}
	key := "node/" + n.Name
	mark := w.cpu[key]
	var before *cpuMark
	if !mark.At.IsZero() {
		before = &mark
	}
	if c, m, ok := cpuCores(s.Node.CPU, before); ok {
		out.CPU = c
		if !m.At.IsZero() {
			w.cpu[key] = m
			w.seen[key] = now
		}
	}
	if mem := s.Node.Memory; mem != nil {
		if mem.WorkingSetBytes != nil {
			out.Memory = *mem.WorkingSetBytes
		}
		if mem.AvailableBytes != nil {
			out.MemoryAvail = *mem.AvailableBytes
		}
	}
	line := func(name string, l PSILine, at time.Time) float64 {
		k := key + "/" + name
		m, ok := w.psi[k]
		var before *psiMark
		if ok {
			before = &m
		}
		v := share(l, at, before)
		w.psi[k] = psiMark{Total: l.Total, At: at}
		w.seen[k] = now
		return v
	}
	if c := s.Node.CPU; c != nil && c.PSI != nil {
		out.CPUSome = line("cpu.some", c.PSI.Some, c.Time)
	}
	if m := s.Node.Memory; m != nil && m.PSI != nil {
		out.MemorySome = line("memory.some", m.PSI.Some, m.Time)
		out.MemoryFull = line("memory.full", m.PSI.Full, m.Time)
	}
	if io := s.Node.IO; io != nil && io.PSI != nil {
		out.IOSome = line("io.some", io.PSI.Some, io.Time)
		out.IOFull = line("io.full", io.PSI.Full, io.Time)
	}
	return out
}
