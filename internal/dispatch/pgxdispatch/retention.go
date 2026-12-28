package pgxdispatch

import (
	"context"
	"time"
)

const (
	pruneTasks  = 100  // finished tasks removed per statement
	pruneEvents = 1000 // events removed per statement
)

// pruneEvery is how often the leader looks for what retention removes.
func (o Options) pruneEvery() time.Duration {
	shortest := o.Retention
	if o.RetentionUnowned > 0 && (shortest == 0 || o.RetentionUnowned < shortest) {
		shortest = o.RetentionUnowned
	}
	for _, p := range o.RetentionByType {
		if p > 0 && (shortest == 0 || p < shortest) {
			shortest = p
		}
	}
	return min(max(shortest/4, time.Second), time.Minute)
}

func (o Options) prunes() bool {
	if o.Retention > 0 || o.RetentionUnowned > 0 {
		return true
	}
	for _, p := range o.RetentionByType {
		if p > 0 {
			return true
		}
	}
	return false
}

// prune removes what the retention periods let go. Only the instance that
// leads (the live one with the lowest id) does it, in short statements
// that do not take the write lock, so the loops are not held up. An event
// the dispatcher has not yet acted on (above meta.cursor) is never removed.
func (d *Dispatcher) prune(ctx context.Context) error {
	if d.schema < 2 {
		return nil
	}
	var leads bool
	err := d.pool.QueryRow(ctx, `SELECT coalesce(min(id) = $1, false) FROM instances
		i WHERE `+liveInstance(d.schema), d.id).Scan(&leads)
	if err != nil || !leads {
		return err
	}
	if d.opts.Retention > 0 {
		// Tasks a build before 0002 finished have no end time yet.
		_, err := d.pool.Exec(ctx, `UPDATE tasks SET ended_at = clock_timestamp()
			WHERE state IN ('done', 'failed') AND ended_at IS NULL`)
		if err != nil {
			return err
		}
		// A message task is itself the guard against starting a run
		// twice. For rules and notices the reader's saved place takes
		// over once it has passed the event. The marks table is in 0004.
		readers := ""
		if d.schema >= 4 {
			readers = `AND CASE
				WHEN t.id LIKE 'rule/%' THEN NOT EXISTS (
					SELECT 1 FROM events x, marks m WHERE m.name = 'rules'
					AND x.id = regexp_replace(t.id, '^rule/[^/]+/', '')
					AND x.seq > (m.value->>'seq')::bigint)
				WHEN t.id LIKE 'notice/%' THEN NOT EXISTS (
					SELECT 1 FROM events x, marks m WHERE m.name = 'notices'
					AND x.id IN (substr(t.id, length('notice/')+1),
						regexp_replace(substr(t.id, length('notice/')+1), '/(tools|again)$', ''))
					AND x.seq > (m.value->>'seq')::bigint)
				ELSE true END`
		}
		for {
			var n int
			err := d.pool.QueryRow(ctx, `WITH gone AS (
					DELETE FROM tasks WHERE id IN (SELECT id FROM tasks t
						WHERE state IN ('done', 'failed') AND ended_at < statement_timestamp() - $1 * interval '1 millisecond'
						AND (t.id NOT LIKE 'message/%' OR NOT EXISTS
								(SELECT 1 FROM events x WHERE x.id = 'message.sent/' || substr(t.id, length('message/')+1)))
						`+readers+`
						ORDER BY ended_at LIMIT $2)
					RETURNING id),
				evs AS (DELETE FROM events e WHERE subject IN (SELECT id FROM gone)
					AND seq <= (SELECT cursor FROM meta) AND `+canPruneEvent+`)
				SELECT count(*) FROM gone`, d.opts.Retention.Milliseconds(), pruneTasks).Scan(&n)
			if err != nil || n < pruneTasks {
				if err != nil {
					return err
				}
				break
			}
		}
	}
	// Events that belong to no task: a type of their own, or the default.
	listed := []string{}
	for typ, p := range d.opts.RetentionByType {
		listed = append(listed, typ)
		if p > 0 {
			if err := d.pruneEvents(ctx, p, `type = $3`, typ); err != nil {
				return err
			}
		}
	}
	unowned := d.opts.Retention
	if d.opts.RetentionUnowned > 0 {
		unowned = d.opts.RetentionUnowned
	}
	if unowned > 0 {
		return d.pruneEvents(ctx, unowned, `type <> ALL($3)`, listed)
	}
	return nil
}

func (d *Dispatcher) pruneEvents(ctx context.Context, period time.Duration, filter string, arg any) error {
	for {
		tag, err := d.pool.Exec(ctx, `DELETE FROM events WHERE seq IN (SELECT seq FROM events e
				WHERE added < statement_timestamp() - $1 * interval '1 millisecond' AND `+filter+`
				  AND seq <= (SELECT cursor FROM meta)
				  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = e.subject)
				  AND `+canPruneEvent+`
				ORDER BY added LIMIT $2)`, period.Milliseconds(), pruneEvents, arg)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < pruneEvents || ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// A reader treats a missing mark as work to do. Test for its source in
// the DELETE's own snapshot, before LIMIT, on both deletion paths. Even
// when both rows are due, the mark waits for a later statement. Neither
// the order of the types nor the end of a batch is a boundary for readers.
//
// Most message events name the message as subject. Runs and holds name
// the sender, and a session's wake names the session. Several other marks
// are themselves sources (a timed send, a retry after a limit, questions).
const canPruneEvent = `CASE
	WHEN e.type = 'message.timed' THEN
		EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.timed.done/' || e.subject)
	WHEN e.type = 'message.timed.done' THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.timed/' || e.subject)
	WHEN e.type = 'message.sent' THEN
		-- A timed send also proves the send happened if writing done failed.
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.timed/' || e.subject)
		AND NOT EXISTS (SELECT 1 FROM events x WHERE x.type = 'session.reopen.owed'
			AND x.id = e.data->'because'->>'event')
		AND NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.sent/' || (e.data->>'instead'))
		AND (e.subject NOT LIKE 'fwd-%' OR NOT EXISTS
			(SELECT 1 FROM events x WHERE x.id = 'message.sent/' || substr(e.subject, 5)))
		-- A forward is answered by the original's ID, even across
		-- several hand-overs. Each step looks up one unique event ID.
		AND NOT EXISTS (
			WITH RECURSIVE chain(msg) AS (
				SELECT e.subject
				UNION ALL
				SELECT 'fwd-' || chain.msg FROM chain
				JOIN events f ON f.id = 'message.sent/fwd-' || chain.msg
			)
			SELECT 1 FROM chain WHERE NOT (
				-- A late delivery needs time for a reply, or for the pod to
				-- report a lost wake. Count from the last delivery in that case.
				NOT EXISTS (SELECT 1 FROM events x WHERE x.type IN ('message.delivered', 'message.undelivered', 'message.read', 'message.refused')
					AND x.subject = chain.msg AND x.added >= statement_timestamp() - $1 * interval '1 millisecond')
				-- Owner mail has a read mark, no delivery claim. A lost wake
				-- still waits for its second delivery (as in Unmarked).
				AND (EXISTS (SELECT 1 FROM events x WHERE x.id IN
						('message.read/' || chain.msg, 'message.refused/' || chain.msg,
						 'message.sent/own-' || chain.msg))
					OR (EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.delivered/' || chain.msg)
						AND (NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.undelivered/' || chain.msg)
							OR EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.delivered/' || chain.msg || '/again'))))
			))
	WHEN e.type IN ('message.run','message.held') THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.sent/' || substr(e.id, length(e.type)+2))
	WHEN e.type = 'message.task' THEN
		NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = e.data->>'task')
		AND NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.sent/' || split_part(e.id, '/message/', 2))
	WHEN e.type LIKE 'message.%' THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'message.sent/' || e.subject)
		AND (e.type <> 'message.resent' OR NOT EXISTS
			(SELECT 1 FROM events x WHERE x.id = 'message.limited/' || e.subject))
		AND (e.type NOT IN ('message.questions.closed','message.questions.followed') OR NOT EXISTS
			(SELECT 1 FROM events x WHERE x.id = 'message.questions.routed/' || e.subject))
	WHEN e.type = 'session.watch' THEN
		EXISTS (SELECT 1 FROM events x WHERE x.id = 'session.watched/' || substr(e.id, length('session.watch/')+1))
	WHEN e.type = 'session.watched' THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'session.watch/' || substr(e.id, length('session.watched/')+1))
	WHEN e.type IN ('session.reopen.noted','session.reopen.stalled') THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = e.subject)
	WHEN e.type = 'client.refused.ended' THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'client.refused/' || substr(e.id, length('client.refused.ended/')+1))
	WHEN e.type = 'notice.failed' THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.type = 'task.failed'
			AND x.subject = 'notice/' || substr(e.id, length('notice.failed/')+1))
	WHEN e.type IN ('maintenance.closed','maintenance.settled') THEN
		NOT EXISTS (SELECT 1 FROM events x WHERE x.id = 'maintenance.opened/' || e.subject)
	ELSE true END`
