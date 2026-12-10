package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
	"carman/internal/dispatch/slots"
)

// The node's build slots (ADR new-build-slots), on the tables of
// migration 7. A change is a write transaction like any other: the leases
// and their events are kept together, and two instances take turns. A
// renewal (a holder's, or a waiter's asking again) is a write of its own
// row alone, outside the dispatcher's write lock.

// schemaSlots is the schema that keeps the build slots' tables
// (0007_slots.sql).
const schemaSlots = 7

// errNoSlots is a refusal, not a failure: a wrapper runs its command at
// once rather than wait for a dispatcher that will not answer otherwise.
var errNoSlots = fmt.Errorf("%w: this dispatcher's schema has no build slots' table yet", dispatch.ErrNotFound)

// Slots is the store of the build slots' leases.
func (d *Dispatcher) Slots() slots.Store { return slotStore{d} }

type slotStore struct{ d *Dispatcher }

type slotTx struct{ w *wtx }

func (s slotStore) Update(ctx context.Context, fn func(slots.Tx) error) error {
	if s.d.schema < schemaSlots {
		return errNoSlots
	}
	return s.d.write(ctx, func(w *wtx) error { return fn(slotTx{w}) })
}

func (s slotStore) Leases(ctx context.Context) ([]slots.Lease, time.Time, error) {
	if s.d.schema < schemaSlots {
		return nil, time.Time{}, errNoSlots
	}
	var now time.Time
	if err := s.d.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, now, err
	}
	ls, err := s.leases(ctx)
	return ls, now.UTC(), err
}

func (s slotStore) leases(ctx context.Context) ([]slots.Lease, error) {
	rows, err := s.d.pool.Query(ctx, `SELECT value FROM build_slots ORDER BY asked, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLease)
}

// Touch renews one lease by one statement of its own: no meta lock, no
// event, no sweep.
func (s slotStore) Touch(ctx context.Context, id, pod string, lease time.Duration) ([]slots.Lease, time.Time, bool, error) {
	if s.d.schema < schemaSlots {
		return nil, time.Time{}, false, errNoSlots
	}
	var now time.Time
	err := s.d.pool.QueryRow(ctx, `WITH c AS (SELECT clock_timestamp() AS t)
		UPDATE build_slots b SET expires = c.t + $3 * interval '1 millisecond',
			value = b.value || jsonb_build_object('renewed', c.t, 'expires', c.t + $3 * interval '1 millisecond')
		FROM c WHERE b.id = $1 AND b.pod = $2 RETURNING c.t`, id, pod, lease.Milliseconds()).Scan(&now)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	ls, err := s.leases(ctx)
	return ls, now.UTC(), err == nil, err
}

func (s slotStore) Mode(ctx context.Context) (string, error) {
	if s.d.schema < schemaSlots {
		return "", errNoSlots
	}
	var m string
	err := s.d.pool.QueryRow(ctx, `SELECT value FROM build_slot_settings WHERE name = 'mode'`).Scan(&m)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return m, err
}

func (s slotStore) Records(ctx context.Context, since time.Time) ([]dispatch.Event, error) {
	if s.d.schema < schemaSlots {
		return nil, errNoSlots
	}
	rows, err := s.d.pool.Query(ctx, `SELECT seq, id, type, source, subject, time, data
		FROM events WHERE type = ANY($1) AND time >= $2 ORDER BY seq`, slots.Types, since)
	if err != nil {
		return nil, err
	}
	recs, err := pgx.CollectRows(rows, scanRecord)
	if err != nil {
		return nil, err
	}
	out := make([]dispatch.Event, len(recs))
	for i, r := range recs {
		out[i] = r.Event
	}
	return out, nil
}

func (x slotTx) Now() time.Time { return x.w.now.UTC() }

func (x slotTx) Append(e dispatch.Event) error {
	if err := validEvent(e); err != nil {
		return err
	}
	return x.w.append(e)
}

func (x slotTx) Leases() ([]slots.Lease, error) {
	rows, err := x.w.tx.Query(x.w.ctx, `SELECT value FROM build_slots ORDER BY asked, id FOR UPDATE`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLease)
}

func (x slotTx) Put(l slots.Lease) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = x.w.exec(`INSERT INTO build_slots (id, pod, asked, expires, value) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET pod = $2, asked = $3, expires = $4, value = $5`, l.ID, l.Pod, l.Asked, l.Expires, string(b))
	return err
}

func (x slotTx) Delete(id string) error {
	_, err := x.w.exec(`DELETE FROM build_slots WHERE id = $1`, id)
	return err
}

func (x slotTx) SetMode(mode string) error {
	if mode == "" {
		_, err := x.w.exec(`DELETE FROM build_slot_settings WHERE name = 'mode'`)
		return err
	}
	_, err := x.w.exec(`INSERT INTO build_slot_settings (name, value, set_at) VALUES ('mode', $1, $2)
		ON CONFLICT (name) DO UPDATE SET value = $1, set_at = $2`, mode, x.w.now)
	return err
}

func scanLease(row pgx.CollectableRow) (slots.Lease, error) {
	var b []byte
	var l slots.Lease
	if err := row.Scan(&b); err != nil {
		return l, err
	}
	return l, json.Unmarshal(b, &l)
}
