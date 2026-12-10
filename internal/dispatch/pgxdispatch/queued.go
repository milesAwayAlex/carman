package pgxdispatch

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
)

// schemaUsage is the schema that keeps how long a task waited and what
// the pods use (0006_usage.sql): renumbered with that file if it moves.
const schemaUsage = 6

// How long a task waited before its attempt started (ADR new-pod-usage):
// pending_since is set where a task is made pending (submitted, woken);
// limit_since when a round finds its pool full (whatever its reason says:
// admission's word stands while the pool is full, and the pool is still
// full), cleared when a round finds room for it or it is claimed; and
// limited_us adds up the times its pool was full. A build older than the
// schema leaves them; a start then says nothing of its wait.

// fullSince is the candidates' column that says limit_since is set.
func (d *Dispatcher) fullSince() string {
	if d.schema < schemaUsage {
		return "false"
	}
	return "limit_since IS NOT NULL"
}

// pendingFrom is the SET clause for a task made pending now.
func (w *wtx) pendingFrom() string {
	if w.schema < schemaUsage {
		return ""
	}
	return `, pending_since = clock_timestamp(), limit_since = NULL, limited_us = 0`
}

// limitEnds is the SET clause that adds up the time the task's pool has
// been full until now, and clears limit_since.
func (w *wtx) limitEnds() string {
	if w.schema < schemaUsage {
		return ""
	}
	return `, limited_us = limited_us + ` + heldUS + `, limit_since = NULL`
}

// pendingEnds is the SET clause for a task that starts.
func (w *wtx) pendingEnds() string {
	if w.schema < schemaUsage {
		return ""
	}
	return `, pending_since = NULL, limit_since = NULL, limited_us = 0`
}

// heldUS is the microseconds since limit_since, as SQL.
const heldUS = `CASE WHEN limit_since IS NOT NULL
	THEN greatest((extract(epoch FROM clock_timestamp() - limit_since) * 1e6)::bigint, 0) ELSE 0 END`

// placeFound adds up the time a task's pool was full, until the round
// that found room for it read the tasks (at).
func (d *Dispatcher) placeFound(ctx context.Context, c candidate, at time.Time) error {
	return d.write(ctx, func(w *wtx) error {
		_, err := w.exec(`UPDATE tasks SET limited_us = limited_us +
				greatest((extract(epoch FROM $3::timestamptz - limit_since) * 1e6)::bigint, 0), limit_since = NULL
			WHERE id = $1 AND attempt = $2 AND state = 'pending' AND limit_since IS NOT NULL`, c.spec.ID, c.attempt, at)
		return err
	})
}

// queued says how long the attempt about to be recorded as started
// waited: nil before the schema, or for a task made pending by a build
// that did not record when.
func (w *wtx) queued(a dispatch.Attempt, pool string) (*dispatch.Queued, error) {
	if w.schema < schemaUsage {
		return nil, nil
	}
	var since *time.Time
	var held int64
	err := w.tx.QueryRow(w.ctx, `SELECT pending_since, limited_us + `+heldUS+`
		FROM tasks WHERE id = $1 AND attempt = $2 AND state = 'pending'`, a.Task.ID, a.Number).Scan(&since, &held)
	if err == pgx.ErrNoRows || since == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pending := max(w.now.Sub(*since).Milliseconds(), 0)
	return &dispatch.Queued{Pool: pool, PendingMS: pending, PlaceMS: min(held/1000, pending)}, nil
}
