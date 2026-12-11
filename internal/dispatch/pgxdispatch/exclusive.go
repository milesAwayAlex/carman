package pgxdispatch

import (
	"context"
	"math/rand/v2"
	"time"
)

// exclusivePoll is how long Exclusive waits between tries of a lock
// another holds (with up to as much again at random).
const exclusivePoll = 20 * time.Millisecond

// Exclusive runs fn while this process holds the database's advisory lock
// named key: one holder at a time, whichever goroutine or dispatcher asks
// (messaging's wake of a session: one wake's task per session at once).
// The lock is a session lock of a connection kept for it while fn runs;
// fn uses the pool's other connections as usual. A lock another holds is
// tried again, its connection given back meanwhile, so that waiters do not
// take the connections the holder needs; ctx bounds the wait. The lock is
// the database's, not the schema's: its key names the schema.
func (d *Dispatcher) Exclusive(ctx context.Context, key string, fn func(context.Context) error) error {
	const lockKey = `hashtextextended('pgxdispatch exclusive ' || current_schema() || ' ' || $1, 0)`
	for {
		conn, err := d.pool.Acquire(ctx)
		if err != nil {
			return err
		}
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+lockKey+`)`, key).Scan(&got); err != nil {
			conn.Release()
			return err
		}
		if got {
			defer func() {
				uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(`+lockKey+`)`, key); err != nil {
					// The lock goes with the connection's session.
					conn.Conn().Close(context.Background())
				}
				conn.Release()
			}()
			return fn(ctx)
		}
		conn.Release()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(exclusivePoll + rand.N(exclusivePoll)):
		}
	}
}
