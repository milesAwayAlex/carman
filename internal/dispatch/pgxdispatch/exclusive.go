package pgxdispatch

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Exclusive runs fn while this process holds the database's advisory lock
// named key: one holder at a time, whichever goroutine or dispatcher asks
// (messaging's wake of a session: one wake's task per session at once).
// The lock is held by a connection of its own, made for it apart from the
// pool and closed after, so that holders and waiters take none of the
// pool's connections, which fn uses as usual: however many keys are held
// at once, none waits on another for a connection (review of ADR
// new-deadline-not-failure, 1). A wait for the lock ends with ctx. The
// lock is the database's, not the schema's: its key names the schema.
func (d *Dispatcher) Exclusive(ctx context.Context, key string, fn func(context.Context) error) error {
	conn, err := pgx.ConnectConfig(ctx, d.pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// Closed, the connection's session ends, and its lock with it.
		conn.Close(cctx)
	}()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('pgxdispatch exclusive ' || current_schema() || ' ' || $1, 0))`, key); err != nil {
		return err
	}
	return fn(ctx)
}
