package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
)

// The session lifecycle's records (ADR new-session-lifecycle), on the
// tables of migration 5. A change is a write transaction like any other:
// the records and their events are kept together.

var errNoLifecycle = errors.New("pgxdispatch: this schema has no lifecycle tables yet")

// Lifecycle is the store of the lifecycle's task and session records.
func (d *Dispatcher) Lifecycle() records.Store { return lifecycleStore{d} }

type lifecycleStore struct{ d *Dispatcher }

type lifecycleTx struct{ w *wtx }

func (l lifecycleStore) Update(ctx context.Context, fn func(records.Tx) error) error {
	if l.d.schema < 5 {
		return errNoLifecycle
	}
	err := l.d.write(ctx, func(w *wtx) error { return fn(lifecycleTx{w}) })
	l.d.poke()
	return err
}

func (x lifecycleTx) Now() time.Time { return x.w.now.UTC() }

func (x lifecycleTx) Append(e dispatch.Event) error {
	if err := validEvent(e); err != nil {
		return err
	}
	return x.w.append(e)
}

func (x lifecycleTx) Task(id string) (records.Task, bool, error) {
	return oneTask(x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_tasks WHERE id = $1 FOR UPDATE`, id))
}

func (x lifecycleTx) PutTask(t records.Task) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = x.w.exec(`INSERT INTO lifecycle_tasks (id, parent, agent, state, created, finished, value)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET parent = $2, agent = $3, state = $4, finished = $6, value = $7`,
		t.ID, nullText(t.Parent), t.Agent, t.State, t.Created, nullTime(t.Finished), string(b))
	return err
}

func (x lifecycleTx) Children(id string) ([]records.Task, error) {
	rows, err := x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_tasks WHERE parent = $1 ORDER BY created, id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTask)
}

func (x lifecycleTx) MadeBy(creator string, since time.Time) ([]records.Task, error) {
	rows, err := x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_tasks
		WHERE parent IS NULL AND value->>'creator' = $1 AND created > $2`, creator, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTask)
}

func (x lifecycleTx) ChildrenMadeBy(creator string, since time.Time) ([]records.Task, error) {
	rows, err := x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_tasks
		WHERE parent IS NOT NULL AND value->>'creator' = $1 AND created > $2`, creator, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTask)
}

func (x lifecycleTx) LiveSessions(agent string) ([]records.Session, error) {
	rows, err := x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_sessions
		WHERE agent = $1 AND ended IS NULL ORDER BY created, id`, agent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLifecycleSession)
}

func (x lifecycleTx) Session(id string) (records.Session, bool, error) {
	return oneSession(x.w.tx.Query(x.w.ctx, `SELECT value FROM lifecycle_sessions WHERE id = $1 FOR UPDATE`, id))
}

func (x lifecycleTx) PutSession(s records.Session) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = x.w.exec(`INSERT INTO lifecycle_sessions (id, task, agent, tier, created, ended, value)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET task = $2, agent = $3, tier = $4, ended = $6, value = $7`,
		s.ID, s.Task, s.Agent, s.Tier, s.Created, nullTime(s.Ended), string(b))
	return err
}

func (l lifecycleStore) Task(ctx context.Context, id string) (records.Task, bool, error) {
	if l.d.schema < 5 {
		return records.Task{}, false, errNoLifecycle
	}
	return oneTask(l.d.pool.Query(ctx, `SELECT value FROM lifecycle_tasks WHERE id = $1`, id))
}

func (l lifecycleStore) Tasks(ctx context.Context, f records.TaskFilter) ([]records.Task, error) {
	if l.d.schema < 5 {
		return nil, errNoLifecycle
	}
	var rows pgx.Rows
	var err error
	if f.Parent != "" {
		rows, err = l.d.pool.Query(ctx, `SELECT value FROM lifecycle_tasks WHERE parent = $1 ORDER BY created, id`, f.Parent)
	} else {
		var since any
		if !f.Since.IsZero() {
			since = f.Since
		}
		rows, err = l.d.pool.Query(ctx, `SELECT value FROM lifecycle_tasks
			WHERE (finished IS NULL OR ($1::timestamptz IS NOT NULL AND finished >= $1))
			AND ($2 = '' OR agent = $2) ORDER BY created, id`, since, f.Agent)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTask)
}

func (l lifecycleStore) Session(ctx context.Context, id string) (records.Session, bool, error) {
	if l.d.schema < 5 {
		return records.Session{}, false, errNoLifecycle
	}
	return oneSession(l.d.pool.Query(ctx, `SELECT value FROM lifecycle_sessions WHERE id = $1`, id))
}

func (l lifecycleStore) Sessions(ctx context.Context, f records.SessionFilter) ([]records.Session, error) {
	if l.d.schema < 5 {
		return nil, errNoLifecycle
	}
	rows, err := l.d.pool.Query(ctx, `SELECT value FROM lifecycle_sessions
		WHERE ($1 = '' OR tier = $1) AND ($2 = '' OR agent = $2) AND ($3 = '' OR task = $3) AND ($4 OR ended IS NULL)
		ORDER BY created, id`, f.Tier, f.Agent, f.Task, f.Ended)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLifecycleSession)
}

func scanTask(row pgx.CollectableRow) (records.Task, error) {
	var b []byte
	var t records.Task
	if err := row.Scan(&b); err != nil {
		return t, err
	}
	return t, json.Unmarshal(b, &t)
}

func scanLifecycleSession(row pgx.CollectableRow) (records.Session, error) {
	var b []byte
	var s records.Session
	if err := row.Scan(&b); err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func oneTask(rows pgx.Rows, err error) (records.Task, bool, error) {
	if err != nil {
		return records.Task{}, false, err
	}
	ts, err := pgx.CollectRows(rows, scanTask)
	if err != nil || len(ts) == 0 {
		return records.Task{}, false, err
	}
	return ts[0], true, nil
}

func oneSession(rows pgx.Rows, err error) (records.Session, bool, error) {
	if err != nil {
		return records.Session{}, false, err
	}
	ss, err := pgx.CollectRows(rows, scanLifecycleSession)
	if err != nil || len(ss) == 0 {
		return records.Session{}, false, err
	}
	return ss[0], true, nil
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
