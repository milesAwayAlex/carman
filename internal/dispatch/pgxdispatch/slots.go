package pgxdispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
	"carman/internal/dispatch/slots"
)

// The node's build slots (ADR new-build-slots), on the table of
// migration 6. A change is a write transaction like any other: the leases
// and their events are kept together, and two instances take turns.

// errNoSlots is a refusal, not a failure: a wrapper runs its command at
// once rather than wait for a dispatcher that will not answer otherwise.
var errNoSlots = fmt.Errorf("%w: this dispatcher's schema has no build slots' table yet", dispatch.ErrNotFound)

// Slots is the store of the build slots' leases.
func (d *Dispatcher) Slots() slots.Store { return slotStore{d} }

type slotStore struct{ d *Dispatcher }

type slotTx struct{ w *wtx }

func (s slotStore) Update(ctx context.Context, fn func(slots.Tx) error) error {
	if s.d.schema < 6 {
		return errNoSlots
	}
	return s.d.write(ctx, func(w *wtx) error { return fn(slotTx{w}) })
}

func (s slotStore) Leases(ctx context.Context) ([]slots.Lease, time.Time, error) {
	if s.d.schema < 6 {
		return nil, time.Time{}, errNoSlots
	}
	var now time.Time
	if err := s.d.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, now, err
	}
	rows, err := s.d.pool.Query(ctx, `SELECT value FROM build_slots ORDER BY asked, id`)
	if err != nil {
		return nil, now, err
	}
	ls, err := pgx.CollectRows(rows, scanLease)
	return ls, now.UTC(), err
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
	_, err = x.w.exec(`INSERT INTO build_slots (id, asked, expires, value) VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET asked = $2, expires = $3, value = $4`, l.ID, l.Asked, l.Expires, string(b))
	return err
}

func (x slotTx) Delete(id string) error {
	_, err := x.w.exec(`DELETE FROM build_slots WHERE id = $1`, id)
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
