package records

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"carman/internal/dispatch"
)

// Memory is a Store in memory, for tests: one transaction at a time.
type Memory struct {
	Now func() time.Time

	mu       sync.Mutex
	tasks    map[string]Task
	sessions map[string]Session
	events   []dispatch.Event
	ids      map[string]bool
}

// NewMemory is an empty Memory.
func NewMemory() *Memory {
	return &Memory{tasks: map[string]Task{}, sessions: map[string]Session{}, ids: map[string]bool{}}
}

// Events are the events appended, in order.
func (m *Memory) Events() []dispatch.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

type memTx struct {
	m        *Memory
	now      time.Time
	tasks    map[string]Task
	sessions map[string]Session
	events   []dispatch.Event
}

func (m *Memory) Update(ctx context.Context, fn func(Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	if m.Now != nil {
		now = m.Now().UTC()
	}
	tx := &memTx{m: m, now: now, tasks: map[string]Task{}, sessions: map[string]Session{}}
	if err := fn(tx); err != nil {
		return err
	}
	for id, t := range tx.tasks {
		m.tasks[id] = t
	}
	for id, s := range tx.sessions {
		m.sessions[id] = s
	}
	for _, e := range tx.events {
		if !m.ids[e.ID] {
			m.ids[e.ID] = true
			m.events = append(m.events, e)
		}
	}
	return nil
}

func (tx *memTx) Now() time.Time { return tx.now }

func (tx *memTx) Task(id string) (Task, bool, error) {
	if t, ok := tx.tasks[id]; ok {
		return clone(t), true, nil
	}
	t, ok := tx.m.tasks[id]
	return clone(t), ok, nil
}

func (tx *memTx) PutTask(t Task) error { tx.tasks[t.ID] = clone(t); return nil }

func (tx *memTx) Children(id string) ([]Task, error) {
	seen := map[string]Task{}
	for _, t := range tx.m.tasks {
		seen[t.ID] = t
	}
	for _, t := range tx.tasks {
		seen[t.ID] = t
	}
	var out []Task
	for _, t := range seen {
		if t.Parent == id {
			out = append(out, clone(t))
		}
	}
	sortTasks(out)
	return out, nil
}

func (tx *memTx) MadeBy(creator string, since time.Time) ([]Task, error) {
	seen := map[string]Task{}
	for _, t := range tx.m.tasks {
		seen[t.ID] = t
	}
	for _, t := range tx.tasks {
		seen[t.ID] = t
	}
	var out []Task
	for _, t := range seen {
		if t.Creator == creator && t.Parent == "" && t.Created.After(since) {
			out = append(out, clone(t))
		}
	}
	return out, nil
}

func (tx *memTx) ChildrenMadeBy(creator string, since time.Time) ([]Task, error) {
	seen := map[string]Task{}
	for _, t := range tx.m.tasks {
		seen[t.ID] = t
	}
	for _, t := range tx.tasks {
		seen[t.ID] = t
	}
	var out []Task
	for _, t := range seen {
		if t.Creator == creator && t.Parent != "" && t.Created.After(since) {
			out = append(out, clone(t))
		}
	}
	return out, nil
}

func (tx *memTx) LiveSessions(agent string) ([]Session, error) {
	seen := map[string]Session{}
	for _, s := range tx.m.sessions {
		seen[s.ID] = s
	}
	for _, s := range tx.sessions {
		seen[s.ID] = s
	}
	var out []Session
	for _, s := range seen {
		if s.Agent == agent && s.Ended.IsZero() {
			out = append(out, cloneSession(s))
		}
	}
	return out, nil
}

func (tx *memTx) Session(id string) (Session, bool, error) {
	if s, ok := tx.sessions[id]; ok {
		return cloneSession(s), true, nil
	}
	s, ok := tx.m.sessions[id]
	return cloneSession(s), ok, nil
}

func (tx *memTx) PutSession(s Session) error { tx.sessions[s.ID] = cloneSession(s); return nil }

func (tx *memTx) Append(e dispatch.Event) error { tx.events = append(tx.events, e); return nil }

func (m *Memory) Task(ctx context.Context, id string) (Task, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	return clone(t), ok, nil
}

func (m *Memory) Tasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Task
	for _, t := range m.tasks {
		if f.Match(t) {
			out = append(out, clone(t))
		}
	}
	sortTasks(out)
	return out, nil
}

func (m *Memory) Session(ctx context.Context, id string) (Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	return cloneSession(s), ok, nil
}

func (m *Memory) Sessions(ctx context.Context, f SessionFilter) ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Session
	for _, s := range m.sessions {
		if f.Match(s) {
			out = append(out, cloneSession(s))
		}
	}
	slices.SortFunc(out, func(a, b Session) int { return a.Created.Compare(b.Created) })
	return out, nil
}

// Match says whether a filter chooses a task.
func (f TaskFilter) Match(t Task) bool {
	if f.Parent != "" {
		return t.Parent == f.Parent
	}
	if f.Agent != "" && t.Agent != f.Agent {
		return false
	}
	return !Finished(t.State) || (!f.Since.IsZero() && !t.Finished.Before(f.Since))
}

// Match says whether a filter chooses a session.
func (f SessionFilter) Match(s Session) bool {
	switch {
	case f.Tier != "" && s.Tier != f.Tier,
		f.Agent != "" && s.Agent != f.Agent,
		f.Task != "" && s.Task != f.Task,
		!f.Ended && !s.Ended.IsZero():
		return false
	}
	return true
}

func sortTasks(ts []Task) {
	slices.SortFunc(ts, func(a, b Task) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return compareStrings(a.ID, b.ID)
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func clone(t Task) Task {
	if t.Split != nil {
		choice := *t.Split
		choice.Weights = maps.Clone(choice.Weights)
		choice.Prior = maps.Clone(choice.Prior)
		t.Split = &choice
	}
	t.Sessions = slices.Clone(t.Sessions)
	t.Interventions = slices.Clone(t.Interventions)
	t.Handovers = slices.Clone(t.Handovers)
	if t.Result != nil {
		r := *t.Result
		r.Links = slices.Clone(r.Links)
		t.Result = &r
	}
	return t
}

func cloneSession(s Session) Session {
	if s.Profile.Split != nil {
		choice := *s.Profile.Split
		choice.Weights = maps.Clone(choice.Weights)
		choice.Prior = maps.Clone(choice.Prior)
		s.Profile.Split = &choice
	}
	s.Wakes = slices.Clone(s.Wakes)
	s.Commands = slices.Clone(s.Commands)
	s.Profile.Flags = slices.Clone(s.Profile.Flags)
	s.Profile.MCP = slices.Clone(s.Profile.MCP)
	if s.Cold != nil {
		c := *s.Cold
		s.Cold = &c
	}
	if s.Archive != nil {
		c := *s.Archive
		s.Archive = &c
	}
	if s.Tiering != nil {
		c := *s.Tiering
		s.Tiering = &c
	}
	if s.HandoverAsked != nil {
		c := *s.HandoverAsked
		s.HandoverAsked = &c
	}
	return s
}
