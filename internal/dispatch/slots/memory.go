package slots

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

	mu     sync.Mutex
	leases map[string]Lease
	mode   string
	events []dispatch.Event
	ids    map[string]bool
}

// NewMemory is an empty Memory.
func NewMemory() *Memory { return &Memory{leases: map[string]Lease{}, ids: map[string]bool{}} }

// Events are the events appended, in order.
func (m *Memory) Events() []dispatch.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

func (m *Memory) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

type memTx struct {
	m      *Memory
	now    time.Time
	leases map[string]Lease
	mode   string
	events []dispatch.Event
}

func (m *Memory) Update(_ context.Context, fn func(Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memTx{m: m, now: m.now(), leases: maps.Clone(m.leases), mode: m.mode}
	if err := fn(tx); err != nil {
		return err
	}
	m.leases, m.mode = tx.leases, tx.mode
	for _, e := range tx.events {
		if !m.ids[e.ID] {
			m.ids[e.ID] = true
			if e.Time.IsZero() {
				e.Time = tx.now
			}
			m.events = append(m.events, e)
		}
	}
	return nil
}

func (m *Memory) Leases(context.Context) ([]Lease, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ls := slices.Collect(maps.Values(m.leases))
	ordered(ls)
	return ls, m.now(), nil
}

func (m *Memory) Touch(_ context.Context, id, pod string, lease time.Duration) ([]Lease, time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	l, ok := m.leases[id]
	if !ok || l.Pod != pod {
		return nil, now, false, nil
	}
	l.Renewed, l.Expires = now, now.Add(lease)
	m.leases[id] = l
	ls := slices.Collect(maps.Values(m.leases))
	ordered(ls)
	return ls, now, true, nil
}

func (m *Memory) Mode(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mode, nil
}

func (m *Memory) Records(_ context.Context, since time.Time) ([]dispatch.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []dispatch.Event
	for _, e := range m.events {
		if slices.Contains(Types, e.Type) && !e.Time.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (tx *memTx) Leases() ([]Lease, error) {
	ls := slices.Collect(maps.Values(tx.leases))
	ordered(ls)
	return ls, nil
}

func (tx *memTx) Put(l Lease) error {
	l.Behind = slices.Clone(l.Behind)
	tx.leases[l.ID] = l
	return nil
}

func (tx *memTx) Delete(id string) error        { delete(tx.leases, id); return nil }
func (tx *memTx) SetMode(mode string) error     { tx.mode = mode; return nil }
func (tx *memTx) Append(e dispatch.Event) error { tx.events = append(tx.events, e); return nil }
func (tx *memTx) Now() time.Time                { return tx.now }
