package pgxdispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
)

// These reads are not in the contract: they are what the service shows its
// owner. They take no lock and change nothing.

// Tasks returns up to limit tasks in state, with the reason each is not
// running. Open tasks come in the order they would start (priority, then
// submission); finished ones latest first.
func (d *Dispatcher) Tasks(ctx context.Context, state dispatch.State, limit int) ([]dispatch.TaskStatus, error) {
	order := `priority DESC, ord`
	switch state {
	case dispatch.Pending, dispatch.Running, dispatch.Waiting:
	case dispatch.Done, dispatch.Failed:
		order = `ord DESC`
		if d.schema >= 2 {
			order = `ended_at DESC NULLS FIRST, ord DESC`
		}
	default:
		return nil, fmt.Errorf("%w: no state %q", dispatch.ErrInvalid, state)
	}
	rows, err := d.pool.Query(ctx, `SELECT id FROM tasks WHERE state = $1 ORDER BY `+order+` LIMIT $2`, string(state), limit)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make([]dispatch.TaskStatus, 0, len(ids))
	for _, id := range ids {
		st, err := d.Explain(ctx, id)
		if err == dispatch.ErrNotFound {
			continue // removed by retention since the list was read
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// EventsOf is Events restricted to one type, with the same read order.
func (d *Dispatcher) EventsOf(ctx context.Context, after int64, typ string, limit int) ([]dispatch.Record, error) {
	rows, err := d.pool.Query(ctx, `SELECT seq, id, type, source, subject, time, data
		FROM events WHERE seq > $1 AND type = $2 ORDER BY seq LIMIT $3`, after, typ, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRecord)
}

// Last returns the last n records of the log, of type typ when it is not
// empty, in log order.
func (d *Dispatcher) Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error) {
	rows, err := d.pool.Query(ctx, `SELECT * FROM (SELECT seq, id, type, source, subject, time, data
		FROM events WHERE $1 = '' OR type = $1 ORDER BY seq DESC LIMIT $2) last ORDER BY seq`, typ, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRecord)
}

// Event returns the event with the ID id, and whether there is one.
func (d *Dispatcher) Event(ctx context.Context, id string) (dispatch.Record, bool, error) {
	rows, err := d.pool.Query(ctx, `SELECT seq, id, type, source, subject, time, data FROM events WHERE id = $1`, id)
	if err != nil {
		return dispatch.Record{}, false, err
	}
	recs, err := pgx.CollectRows(rows, scanRecord)
	if err != nil || len(recs) == 0 {
		return dispatch.Record{}, false, err
	}
	return recs[0], true, nil
}

// Before lists up to n events of one type about one subject that came
// before seq before, the latest first.
func (d *Dispatcher) Before(ctx context.Context, typ, subject string, before int64, n int) ([]dispatch.Record, error) {
	rows, err := d.pool.Query(ctx, `SELECT seq, id, type, source, subject, time, data
		FROM events WHERE type = $1 AND subject = $2 AND seq < $3 ORDER BY seq DESC LIMIT $4`, typ, subject, before, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRecord)
}

// SplitCounts reads one window across both creation paths. A queue
// item's task carries its choice but makes no second assignment.
func (d *Dispatcher) SplitCounts(ctx context.Context, asked, pool string, limit int) (map[string]int, error) {
	rows, err := d.pool.Query(ctx, `SELECT side, count(*)
 FROM (SELECT data->'split'->>'answered' AS side FROM events
 WHERE type IN ('budget.item','lifecycle.task.created') AND source='dispatcher'
 AND data->'split'->>'why'='share'
 AND data->'split'->>'asked'=$1
 AND COALESCE(data->'split'->>'pool',data->'split'->>'tier')=$2
 ORDER BY seq DESC LIMIT $3) recent GROUP BY side`, asked, pool, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var side string
		var count int
		if err := rows.Scan(&side, &count); err != nil {
			return nil, err
		}
		counts[side] = count
	}
	return counts, rows.Err()
}

// CodexSignInRefused returns the most recent unresolved refusal. The
// meter can retry delivery after the sign-in changed, so compare event
// times. Asking for another renewal does not end a refusal.
func (d *Dispatcher) CodexSignInRefused(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := d.pool.QueryRow(ctx, `SELECT time FROM (
 SELECT type,time FROM events WHERE subject='codex' AND
 (type IN ('model.codex.refused','model.codex.unanswered','renewal.failed')
 OR (type='model.codex.refresh' AND data->>'step' IN ('passed','renewed')))
 ORDER BY time DESC,seq DESC LIMIT 1) last WHERE type <> 'model.codex.refresh'`).Scan(&at)
	if err == pgx.ErrNoRows {
		return time.Time{}, nil
	}
	return at, err
}
