package pgxdispatch

import (
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
)

// schemaUsage is the schema that keeps how long a task waited and what
// the pods use (0006_usage.sql): renumbered with that file if it moves.
const schemaUsage = 6

// How long a task waited before its attempt started (ADR new-pod-usage):
// pending_since is set where a task is made pending (submitted, woken),
// limit_since while its pool is full (reason limit), and limited_us adds
// up the times its pool was full before now. A build older than the
// schema leaves them; a start then says what there is.

// pendingFrom is the SET clause for a task made pending now.
func (w *wtx) pendingFrom() string {
	if w.schema < schemaUsage {
		return ""
	}
	return `, pending_since = clock_timestamp(), limit_since = NULL, limited_us = 0`
}

// limitFrom is the SET clause for a task its pool's limit holds: from
// now, unless it was held so already.
func (w *wtx) limitFrom() string {
	if w.schema < schemaUsage {
		return ""
	}
	return `, limit_since = CASE WHEN reason = 'limit' AND limit_since IS NOT NULL THEN limit_since ELSE clock_timestamp() END`
}

// limitEnds is the SET clause for a task held now for another reason, or
// none: the time it was held by the limit is added up.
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

// heldUS is the microseconds a task has been held by its pool's limit
// since limit_since, as SQL.
const heldUS = `CASE WHEN reason = 'limit' AND limit_since IS NOT NULL
	THEN greatest((extract(epoch FROM clock_timestamp() - limit_since) * 1e6)::bigint, 0) ELSE 0 END`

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
