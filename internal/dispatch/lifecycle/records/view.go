package records

import (
	"context"
	"fmt"
	"slices"
	"time"

	"carman/internal/dispatch/message"
)

// Node is a task in the tree, as the owner's view shows it.
type Node struct {
	Task
	// TreeUsage is what it and all below it used, weighted.
	TreeUsage int64 `json:"tree_usage,omitempty"`
	// ChildrenDone of ChildrenTotal: its children that finished.
	ChildrenDone  int `json:"children_done"`
	ChildrenTotal int `json:"children_total"`
	// Latest is its latest session's record, if it has one.
	Latest *Session `json:"latest,omitempty"`
	// Stalled: not finished, waiting on nothing (no child unfinished, no
	// child, timer or command its latest session waits on), and nothing
	// has happened to it (a change of its record, a request of its latest
	// session) for StalledAfter.
	Stalled  bool   `json:"stalled,omitempty"`
	Children []Node `json:"children,omitempty"`
}

// Attention orders the owner's view: escalated, failed and stalled
// first, then what runs and waits, then what finished.
func (n Node) Attention() int {
	switch {
	case n.State == Escalated:
		return 0
	case n.State == Failed:
		return 1
	case n.Stalled:
		return 2
	case !Finished(n.State):
		return 3
	}
	return 4
}

// visible says whether a caller may read a task: the owner and his
// machine all of them, an agent those it does or made.
func visible(c message.Caller, t Task) bool {
	return c.Owner || c.Host || t.Agent == c.Agent || t.Creator == "agent/"+c.Agent
}

func readable(c message.Caller) error {
	if c.Owner || c.Host || (c.Agent != "" && c.Pod != "") {
		return nil
	}
	return fmt.Errorf("%w: tasks are read by the owner, his machine and agents in their pods, by the pod's own token", ErrForbidden)
}

// Tree is the tasks not finished, and those finished since a time, as
// trees: each root (a top-level task, or a child handed to the owner, or
// one whose parent the caller may not read) with what is below it,
// roots in the order of Attention and then the oldest first. A finished
// tree is shown only if its root finished since then.
func (s *Service) Tree(ctx context.Context, c message.Caller, since time.Time) ([]Node, error) {
	if err := readable(c); err != nil {
		return nil, err
	}
	ts, err := s.Store.Tasks(ctx, TaskFilter{Since: since})
	if err != nil {
		return nil, err
	}
	byID := map[string]Task{}
	for _, t := range ts {
		byID[t.ID] = t
	}
	// The children of a task shown are shown, finished or not: a tree is
	// whole. Depth is at most MaxDepth, so this ends soon.
	for range MaxDepth {
		grew := false
		for _, t := range slices.Collect(mapValues(byID)) {
			kids, err := s.Store.Tasks(ctx, TaskFilter{Parent: t.ID})
			if err != nil {
				return nil, err
			}
			for _, k := range kids {
				if _, ok := byID[k.ID]; !ok {
					byID[k.ID] = k
					grew = true
				}
			}
		}
		if !grew {
			break
		}
	}
	// So are the ancestors of an open child.
	for _, t := range slices.Collect(mapValues(byID)) {
		for p := t.Parent; p != ""; {
			if _, ok := byID[p]; ok {
				break
			}
			pt, ok, err := s.Store.Task(ctx, p)
			if err != nil {
				return nil, err
			}
			if !ok {
				break
			}
			byID[p] = pt
			p = pt.Parent
		}
	}
	shown := map[string]Task{}
	for id, t := range byID {
		if visible(c, t) {
			shown[id] = t
		}
	}
	kids := map[string][]Task{}
	var roots []Task
	for _, t := range shown {
		if _, ok := shown[t.Parent]; ok && t.Settled != Handed {
			kids[t.Parent] = append(kids[t.Parent], t)
		} else {
			roots = append(roots, t)
		}
	}
	now := s.now()
	build := func(t Task) (Node, error) {
		return s.node(ctx, t, func(id string) ([]Task, error) { return kids[id], nil }, now)
	}
	var out []Node
	for _, r := range roots {
		n, err := build(r)
		if err != nil {
			return nil, err
		}
		if Finished(r.State) && (since.IsZero() || r.Finished.Before(since)) && !anyOpen(n) {
			continue
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b Node) int {
		if d := a.attention() - b.attention(); d != 0 {
			return d
		}
		return a.Created.Compare(b.Created)
	})
	return out, nil
}

// node is a task with what is below it, its children given by kids.
// What it used and how many children finished are of the tasks given:
// an agent's view leaves out what it may not read, and may show less
// spent than the budget's rule counts, which takes them all.
func (s *Service) node(ctx context.Context, t Task, kids func(id string) ([]Task, error), now time.Time) (Node, error) {
	n := Node{Task: t, TreeUsage: t.Usage}
	ks, err := kids(t.ID)
	if err != nil {
		return n, err
	}
	sortTasks(ks)
	for _, k := range ks {
		kn, err := s.node(ctx, k, kids, now)
		if err != nil {
			return n, err
		}
		n.TreeUsage += kn.TreeUsage
		n.ChildrenTotal++
		if Finished(k.State) {
			n.ChildrenDone++
		}
		n.Children = append(n.Children, kn)
	}
	latest, last, err := s.lastHappened(ctx, t)
	if err != nil {
		return n, err
	}
	n.Latest = latest
	n.Stalled = s.stalled(t, latest, last, n.ChildrenDone < n.ChildrenTotal, now) && !s.timerFor(ctx, latest)
	return n, nil
}

// stalled is the rule: a task not finished nor with the owner, that waits
// on nothing that will happen by itself (a child of its unfinished, a
// child or command its latest session waits on, or a message it asked
// for at a time: timerFor, by the caller), and to which nothing has
// happened for StalledAfter.
func (s *Service) stalled(t Task, latest *Session, last time.Time, openChild bool, now time.Time) bool {
	if Finished(t.State) || t.State == Escalated || openChild || now.Sub(last) < s.stalledAfter() {
		return false
	}
	if latest != nil {
		// Its session's start waits for disk (ADR new-disk-admission),
		// which comes back as copies leave the node, or is told.
		if !latest.DiskSince.IsZero() && latest.Ended.IsZero() {
			return false
		}
		for _, w := range latest.Wakes {
			switch w.Kind {
			case "child", "command":
				return false
			}
		}
	}
	return true
}

// lastHappened is a task's latest session, if it has one, and when
// something last happened to the task: a change of its record or a
// request of that session.
func (s *Service) lastHappened(ctx context.Context, t Task) (*Session, time.Time, error) {
	last := t.Changed
	if len(t.Sessions) == 0 {
		return nil, last, nil
	}
	ss, ok, err := s.Store.Session(ctx, t.Sessions[len(t.Sessions)-1])
	if err != nil || !ok {
		return nil, last, err
	}
	if ss.LastRequest.After(last) {
		last = ss.LastRequest
	}
	return &ss, last, nil
}

// Stalled says whether a task is stalled, as the owner's view shows it,
// and for how long nothing has happened to it.
func (s *Service) Stalled(ctx context.Context, t Task) (bool, time.Duration, error) {
	latest, last, err := s.lastHappened(ctx, t)
	if err != nil {
		return false, 0, err
	}
	kids, err := s.Children(ctx, t.ID)
	if err != nil {
		return false, 0, err
	}
	open := slices.ContainsFunc(kids, func(k Task) bool { return !Finished(k.State) })
	now := s.now()
	return s.stalled(t, latest, last, open, now) && !s.timerFor(ctx, latest), now.Sub(last), nil
}

// timerFor says a session waits on a message it asked for at a time
// (dispatcher send --at), not yet sent: that will happen by itself. A
// failure to ask says no: the task shows as it would without it.
func (s *Service) timerFor(ctx context.Context, latest *Session) bool {
	if latest == nil || s.Waits == nil {
		return false
	}
	w, err := s.Waits(ctx, latest.ID)
	return err == nil && !w.Timer.IsZero()
}

// attention of a tree is the most urgent of its nodes.
func (n Node) attention() int {
	m := n.Attention()
	for _, k := range n.Children {
		m = min(m, k.attention())
	}
	return m
}

func anyOpen(n Node) bool {
	if !Finished(n.State) {
		return true
	}
	for _, k := range n.Children {
		if anyOpen(k) {
			return true
		}
	}
	return false
}

func mapValues(m map[string]Task) func(func(Task) bool) {
	return func(yield func(Task) bool) {
		for _, v := range m {
			if !yield(v) {
				return
			}
		}
	}
}

// Shown is one task with its children and its sessions.
type Shown struct {
	Node
	Sessions []Session `json:"sessions,omitempty"`
}

// Show is one task as its tree has it, with all its sessions' records.
func (s *Service) Show(ctx context.Context, c message.Caller, id string) (Shown, error) {
	if err := readable(c); err != nil {
		return Shown{}, err
	}
	t, ok, err := s.Store.Task(ctx, id)
	if err != nil {
		return Shown{}, err
	}
	if !ok || !visible(c, t) {
		return Shown{}, fmt.Errorf("%w: no task %s", ErrNotFound, id)
	}
	// Its subtree only, at most MaxDepth deep; a handed child stays
	// below it here, as its record says.
	n, err := s.node(ctx, t, func(id string) ([]Task, error) {
		ks, err := s.Store.Tasks(ctx, TaskFilter{Parent: id})
		var out []Task
		for _, k := range ks {
			if visible(c, k) {
				out = append(out, k)
			}
		}
		return out, err
	}, s.now())
	if err != nil {
		return Shown{}, err
	}
	out := Shown{Node: n}
	for _, sid := range t.Sessions {
		ss, ok, err := s.Store.Session(ctx, sid)
		if err != nil {
			return Shown{}, err
		}
		if ok {
			out.Sessions = append(out.Sessions, ss)
		}
	}
	return out, nil
}
