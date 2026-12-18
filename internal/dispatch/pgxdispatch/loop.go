package pgxdispatch

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch"
)

// react acts on the log from meta.cursor on, then on the clock. Any
// instance may run it; the lock on meta makes them take turns.
func (d *Dispatcher) react(ctx context.Context) error {
	var seq, cursor int64
	if err := d.pool.QueryRow(ctx, `SELECT seq, cursor FROM meta`).Scan(&seq, &cursor); err != nil {
		return err
	}
	for seq > cursor {
		more := false
		err := d.write(ctx, func(w *wtx) error {
			rows, err := w.tx.Query(ctx, `SELECT seq, id, type, source, subject, time, data
				FROM events WHERE seq > $1 ORDER BY seq LIMIT $2`, w.cursor, batch)
			if err != nil {
				return err
			}
			rs, err := pgx.CollectRows(rows, scanRecord)
			if err != nil {
				return err
			}
			more = len(rs) == batch
			for _, r := range rs {
				if err := w.actOn(r); err != nil {
					return err
				}
				w.cursor = r.Seq
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !more {
			break
		}
	}
	return nil
}

// round does what there is to do and says how long the loop may sleep.
// due is when the clock next has something to do, from the previous round.
func (d *Dispatcher) round(due *time.Time) time.Duration {
	ctx := d.ctx
	if err := d.react(ctx); err != nil {
		return retry
	}
	if !time.Now().Before(*due) {
		if err := d.write(ctx, func(w *wtx) error { return w.actOnTime() }); err != nil {
			return retry
		}
	}
	sleep, err := d.startWhatCan(ctx)
	if err != nil {
		return retry
	}
	in, err := d.nextDue(ctx)
	if err != nil {
		return retry
	}
	*due = time.Now().Add(in)
	return max(min(sleep, in), 20*time.Millisecond)
}

// nextDue is how long until a deadline passes (an attempt's limit, a wait's
// deadline, a start-by time) or a schedule ticks, by the database's clock.
func (d *Dispatcher) nextDue(ctx context.Context) (time.Duration, error) {
	var secs *float64
	err := d.pool.QueryRow(ctx, `SELECT extract(epoch FROM least(
			(SELECT min(`+limit(d.schema)+`) FROM tasks WHERE state = 'running'),
			(SELECT min(wait_deadline) FROM tasks WHERE state = 'waiting'),
			(SELECT min(start_by) FROM tasks t
				WHERE state = 'pending' AND attempt <= 1 AND NOT not_started AND NOT `+live(d.schema)+`),
			(SELECT min(`+afterUntil+`) FROM tasks t
				WHERE state = 'pending' AND attempt <= 1 AND NOT `+lapsed+` AND `+blocker+` IS NOT NULL)
		) - clock_timestamp())::float8`).Scan(&secs)
	if err != nil {
		return idlePoll, err
	}
	// A schedule's next tick is computed here, not in SQL: a cron
	// expression's is not arithmetic.
	if next, err := d.nextTick(ctx); err != nil {
		return idlePoll, err
	} else if next != nil && (secs == nil || *next < *secs) {
		secs = next
	}
	if secs == nil {
		return idlePoll, nil
	}
	// The checks are strict (after the limit, not at it): a little past it.
	return time.Duration(*secs*float64(time.Second)) + 2*time.Millisecond, nil
}

func (w *wtx) actOn(r dispatch.Record) error {
	if r.Type == dispatch.TypeFinished {
		if err := w.finished(r); err != nil {
			return err
		}
	}
	if r.Type == dispatch.TypeOverdue {
		if err := w.overdue(r); err != nil {
			return err
		}
	}
	rows, err := w.tx.Query(w.ctx, `SELECT id, attempt, wait FROM tasks
		WHERE state = 'waiting' AND wait_type = $1 AND wait_subject = $2 AND wait_after < $3`,
		r.Type, r.Subject, r.Seq)
	if err != nil {
		return err
	}
	ws, err := pgx.CollectRows(rows, scanWaiter)
	if err != nil {
		return err
	}
	for _, t := range ws {
		ev := r.Event
		if err := w.wake(t, dispatch.Wake{Wait: t.wait, Event: &ev}); err != nil {
			return err
		}
	}
	return nil
}

type waiter struct {
	id      string
	attempt int
	wait    dispatch.Wait
}

func scanWaiter(row pgx.CollectableRow) (waiter, error) {
	var t waiter
	var wait []byte
	if err := row.Scan(&t.id, &t.attempt, &wait); err != nil {
		return t, err
	}
	return t, json.Unmarshal(wait, &t.wait)
}

// overdue holds a running attempt's limit to a task.overdue's Until: it
// is not overrun before then.
func (w *wtx) overdue(r dispatch.Record) error {
	var o dispatch.Overdue
	if w.schema < schemaOverdue || json.Unmarshal(r.Data, &o) != nil || o.Until.IsZero() {
		return nil
	}
	i := strings.LastIndex(o.Attempt, "#")
	if i < 0 || o.Attempt[:i] != r.Subject {
		return nil
	}
	n, err := strconv.Atoi(o.Attempt[i+1:])
	if err != nil {
		return nil
	}
	_, err = w.exec(`UPDATE tasks SET held_until = $3
		WHERE id = $1 AND attempt = $2 AND state = 'running' AND (held_until IS NULL OR held_until < $3)`, r.Subject, n, o.Until)
	return err
}

// finished acts on a task.finished event for the task's current attempt,
// recording its start first when the task was still pending.
func (w *wtx) finished(r dispatch.Record) error {
	var f dispatch.Finished
	if json.Unmarshal(r.Data, &f) != nil {
		return nil
	}
	var state dispatch.State
	var attempt int
	var specJSON []byte
	err := w.tx.QueryRow(w.ctx, `SELECT state, attempt, spec FROM tasks WHERE id = $1`, r.Subject).Scan(&state, &attempt, &specJSON)
	if err == pgx.ErrNoRows {
		return nil
	} else if err != nil {
		return err
	}
	id := r.Subject
	attempt = max(attempt, 1)
	name := dispatch.AttemptName(id, attempt)
	if f.Attempt != name || (state != dispatch.Running && state != dispatch.Pending) {
		return nil
	}
	if state == dispatch.Pending {
		if err := w.transition(dispatch.TypeStarted, id, name, dispatch.Transition{Attempt: name}); err != nil {
			return err
		}
	}
	tr := dispatch.Transition{Attempt: name, Event: r.ID}
	switch {
	case f.Outcome == dispatch.OutcomeDone:
		_, err = w.exec(`UPDATE tasks SET state = 'done', attempt = $2, starting_by = NULL, wake = NULL,
			reason = '', reason_detail = ''`+w.ended()+` WHERE id = $1`, id, attempt)
		if err == nil {
			err = w.transition(dispatch.TypeDone, id, name, tr)
		}
	case f.Outcome == dispatch.OutcomeWaiting && f.Wait != nil:
		tr.Wait = f.Wait
		_, err = w.exec(`UPDATE tasks SET state = 'waiting', attempt = $2, starting_by = NULL, wake = NULL,
			wait = $3, wait_type = $4, wait_subject = $5, wait_deadline = $6, wait_after = $7,
			reason = '', reason_detail = '' WHERE id = $1`,
			id, attempt, mustJSON(f.Wait), f.Wait.Type, f.Wait.Subject, f.Wait.Deadline, r.Seq)
		if err == nil {
			err = w.transition(dispatch.TypeWaiting, id, name, tr)
		}
	default: // failed, or a malformed outcome
		var spec dispatch.TaskSpec
		_ = json.Unmarshal(specJSON, &spec)
		retried := 0
		if f.MayHaveWorked || f.Refused {
			retried = spec.Retries // its work may be done, or would be refused again: not again
		} else if spec.Retries > 0 {
			err = w.tx.QueryRow(w.ctx, `SELECT count(*) FROM events WHERE type = $1 AND subject = $2`,
				dispatch.TypeRetrying, id).Scan(&retried)
			if err != nil {
				return err
			}
		}
		if retried < spec.Retries {
			spec.ID = id
			wait := dispatch.RetryWait(spec, w.now, retried)
			tr.Wait = &wait
			_, err = w.exec(`UPDATE tasks SET state = 'waiting', attempt = $2, starting_by = NULL, wake = NULL,
				wait = $3, wait_type = $4, wait_subject = $5, wait_deadline = $6, wait_after = $7,
				reason = '', reason_detail = '' WHERE id = $1`,
				id, attempt, mustJSON(wait), wait.Type, wait.Subject, wait.Deadline, r.Seq)
			if err == nil {
				err = w.transition(dispatch.TypeRetrying, id, name, tr)
			}
			return err
		}
		_, err = w.exec(`UPDATE tasks SET state = 'failed', attempt = $2, starting_by = NULL, wake = NULL,
			reason = '', reason_detail = ''`+w.ended()+` WHERE id = $1`, id, attempt)
		if err == nil {
			err = w.transition(dispatch.TypeFailed, id, name, tr)
		}
	}
	return err
}

// wake makes a waiting task pending for its next attempt.
func (w *wtx) wake(t waiter, wk dispatch.Wake) error {
	name := dispatch.AttemptName(t.id, t.attempt)
	_, err := w.exec(`UPDATE tasks SET state = 'pending', attempt = attempt + 1, wake = $2,
		wait = NULL, wait_type = NULL, wait_subject = NULL, wait_deadline = NULL, wait_after = NULL,
		reason = '', reason_detail = ''`+w.pendingFrom()+` WHERE id = $1`, t.id, mustJSON(wk))
	if err != nil {
		return err
	}
	return w.transition(dispatch.TypeWoken, t.id, name, dispatch.Transition{Attempt: name, Wake: &wk})
}

// schemaOverdue is the schema that keeps a task.overdue's hold
// (held_until, 0008); before it a hold is not kept.
const schemaOverdue = 8

// limit is when a running attempt is overrun: its own limit, or a
// task.overdue's hold when later (GREATEST passes over a NULL), where the
// schema keeps it.
func limit(schema int) string {
	own := `started_at + timeout_us * interval '1 microsecond'`
	if schema < schemaOverdue {
		return own
	}
	return `greatest(` + own + `, held_until)`
}

// heldEnds clears a hold as an attempt starts, where the schema keeps it.
func (w *wtx) heldEnds() string {
	if w.schema < schemaOverdue {
		return ""
	}
	return ", held_until = NULL"
}

// actOnTime handles overruns, wait deadlines, late starts and schedules.
func (w *wtx) actOnTime() error {
	rows, err := w.tx.Query(w.ctx, `SELECT id, attempt FROM tasks
		WHERE state = 'running' AND $1 > `+limit(w.schema), w.now)
	if err != nil {
		return err
	}
	type over struct {
		id      string
		attempt int
	}
	overs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (over, error) {
		var o over
		return o, row.Scan(&o.id, &o.attempt)
	})
	if err != nil {
		return err
	}
	for _, o := range overs {
		name := dispatch.AttemptName(o.id, o.attempt)
		if _, err := w.exec(`UPDATE tasks SET state = 'failed'`+w.ended()+` WHERE id = $1`, o.id); err != nil {
			return err
		}
		if err := w.transition(dispatch.TypeOverran, o.id, name, dispatch.Transition{Attempt: name}); err != nil {
			return err
		}
		if err := w.transition(dispatch.TypeFailed, o.id, name, dispatch.Transition{Attempt: name, Overran: true}); err != nil {
			return err
		}
	}

	rows, err = w.tx.Query(w.ctx, `SELECT id, attempt, wait FROM tasks
		WHERE state = 'waiting' AND wait_deadline <= $1`, w.now)
	if err != nil {
		return err
	}
	ws, err := pgx.CollectRows(rows, scanWaiter)
	if err != nil {
		return err
	}
	for _, t := range ws {
		if err := w.wake(t, dispatch.Wake{Wait: t.wait}); err != nil {
			return err
		}
	}

	// A pending task at attempt 0 or 1 has never started.
	rows, err = w.tx.Query(w.ctx, `SELECT id, start_by FROM tasks t
		WHERE state = 'pending' AND attempt <= 1 AND NOT not_started AND start_by < $1 AND NOT `+live(w.schema), w.now)
	if err != nil {
		return err
	}
	type late struct {
		id      string
		startBy time.Time
	}
	lates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (late, error) {
		var l late
		return l, row.Scan(&l.id, &l.startBy)
	})
	if err != nil {
		return err
	}
	for _, l := range lates {
		if _, err := w.exec(`UPDATE tasks SET not_started = true WHERE id = $1`, l.id); err != nil {
			return err
		}
		if err := w.transition(dispatch.TypeNotStarted, l.id, "", dispatch.Transition{StartBy: &l.startBy}); err != nil {
			return err
		}
	}
	// A task held after another past its AfterWithin is let go, once.
	rows, err = w.tx.Query(w.ctx, `SELECT id, `+blocker+` FROM tasks t
		WHERE state = 'pending' AND attempt <= 1 AND NOT `+lapsed+` AND `+afterUntil+` <= $1`, w.now)
	if err != nil {
		return err
	}
	type lapse struct{ id, after string }
	lapses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (lapse, error) {
		var l lapse
		var b *string
		err := row.Scan(&l.id, &b)
		if b != nil {
			l.after = *b
		}
		return l, err
	})
	if err != nil {
		return err
	}
	for _, l := range lapses {
		if l.after == "" {
			continue
		}
		if err := w.transition(dispatch.TypeAfterLapsed, l.id, "", dispatch.Transition{After: l.after}); err != nil {
			return err
		}
	}
	return w.fireSchedules()
}

// afterUntil is when the task t is no longer held after another, and lapsed
// whether it was let go; both are read from the log, so as to need no
// columns.
const (
	afterUntil = `(SELECT e.time + ((t.spec->>'after_within')::bigint / 1000) * interval '1 microsecond'
		FROM events e WHERE e.id = 'task.submitted/' || t.id || '/')`
	lapsed = `EXISTS (SELECT 1 FROM events e WHERE e.id = 'task.after-lapsed/' || t.id || '/')`
)

// poolOf is, for the task t, the pool it is counted in ($8: the pools the
// config gives a limit), as Config.PoolOf says.
const poolOf = `(CASE WHEN COALESCE(t.spec->>'pool', '') = ANY($8::text[]) THEN t.spec->>'pool' ELSE '' END)`

// poolNames are the pools the config gives a limit.
func (d *Dispatcher) poolNames() []string {
	names := []string{}
	for name := range d.cfg.Pools {
		names = append(names, name)
	}
	return names
}

// blocker is, for the task t, the latest task submitted before it of the
// class it is after that has not ended, or NULL.
const blocker = `(SELECT b.id FROM tasks b WHERE t.spec->>'after' IS NOT NULL
		AND b.state IN ('pending', 'running', 'waiting') AND b.ord < t.ord
		AND b.spec->>'class' = t.spec->>'after' ORDER BY b.ord DESC LIMIT 1)`

type sched struct {
	spec dispatch.Schedule
	last time.Time
}

func scanSched(row pgx.CollectableRow) (sched, error) {
	var s sched
	var spec []byte
	if err := row.Scan(&spec, &s.last); err != nil {
		return s, err
	}
	return s, json.Unmarshal(spec, &s.spec)
}

// nextTick is the seconds until the soonest schedule's next tick, by the
// database's clock; nil when nothing is declared.
func (d *Dispatcher) nextTick(ctx context.Context) (*float64, error) {
	var now time.Time
	if err := d.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	rows, err := d.pool.Query(ctx, `SELECT spec, last_tick FROM schedules`)
	if err != nil {
		return nil, err
	}
	ss, err := pgx.CollectRows(rows, scanSched)
	if err != nil {
		return nil, err
	}
	var soonest *float64
	for _, s := range ss {
		next := s.spec.Next(s.last)
		if next.IsZero() {
			continue
		}
		if secs := next.Sub(now).Seconds(); soonest == nil || secs < *soonest {
			soonest = &secs
		}
	}
	return soonest, nil
}

func (w *wtx) fireSchedules() error {
	rows, err := w.tx.Query(w.ctx, `SELECT spec, last_tick FROM schedules`)
	if err != nil {
		return err
	}
	ss, err := pgx.CollectRows(rows, scanSched)
	if err != nil {
		return err
	}
	type due struct {
		s       sched
		latest  time.Time
		skipped int
	}
	var dues []due
	for _, s := range ss {
		latest, skipped := s.spec.Due(s.last, w.now)
		if !latest.IsZero() {
			dues = append(dues, due{s, latest, skipped})
		}
	}
	// The earliest tick first, so that a task after another is submitted
	// after it when both were missed.
	sort.SliceStable(dues, func(i, j int) bool { return dues[i].latest.Before(dues[j].latest) })
	for _, dd := range dues {
		s, latest, skipped := dd.s, dd.latest, dd.skipped
		if _, err := w.exec(`UPDATE schedules SET last_tick = $2 WHERE name = $1`, s.spec.Name, latest); err != nil {
			return err
		}
		t := s.spec.Template
		t.ID = dispatch.ScheduledTaskID(s.spec.Name, latest)
		t.StartBy = time.Time{}
		if s.spec.StartWithin > 0 {
			t.StartBy = latest.Add(s.spec.StartWithin)
		}
		if err := w.submit(t); err != nil {
			return err
		}
		if skipped > 0 {
			err := w.transition(dispatch.TypeMissed, s.spec.Name, latest.Format(time.RFC3339),
				dispatch.Transition{Tick: &latest, Skipped: skipped})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// refused is admission's no, carried as an error through call.
type refused string

func (r refused) Error() string { return string(r) }

type candidate struct {
	spec    dispatch.TaskSpec
	attempt int
	reason  dispatch.ReasonKind
	// full: its pool was full when last seen (limit_since is set).
	full bool
}

// startWhatCan offers pending tasks, in order, to the limit, admission and
// the starter. Admission and the starter are called outside any
// transaction; a start is guarded by a claim on the task's row. It returns
// how soon it wants to look again: idlePoll when only an event or a
// deadline can change what it would do.
func (d *Dispatcher) startWhatCan(ctx context.Context) (time.Duration, error) {
	again := idlePoll
	// This instance starts one task at a time, so a claim of its own found
	// now is left from a start whose outcome was not recorded: not live.
	rows, err := d.pool.Query(ctx, `SELECT spec, payload, attempt, reason, state = 'running',
			state = 'running' OR (t.starting_by <> $1 AND `+live(d.schema)+`),
			CASE WHEN state = 'pending' AND attempt <= 1 AND NOT `+lapsed+` THEN `+blocker+` END,
			`+d.fullSince()+`, clock_timestamp()
		FROM tasks t WHERE state IN ('pending', 'running')
		ORDER BY priority DESC, ord`, d.id)
	if err != nil {
		return again, err
	}
	var cands []candidate
	var running []dispatch.TaskSpec
	var seen time.Time // the database's clock when the tasks were read
	var held []candidate
	var heldAfter []string
	for rows.Next() {
		var spec, payload []byte
		var c candidate
		var isRunning, busy bool
		var after *string
		if err := rows.Scan(&spec, &payload, &c.attempt, &c.reason, &isRunning, &busy, &after, &c.full, &seen); err != nil {
			rows.Close()
			return again, err
		}
		if c.spec, err = decodeSpec(spec, payload); err != nil {
			rows.Close()
			return again, err
		}
		if busy {
			running = append(running, c.spec)
			if !isRunning {
				again = recheck // another instance's start, which may have died
			}
		} else if after != nil {
			held = append(held, c)
			heldAfter = append(heldAfter, *after)
		} else {
			cands = append(cands, c)
		}
	}
	if err := rows.Err(); err != nil {
		return again, err
	}
	for i, c := range held {
		if err := d.setReason(ctx, c, dispatch.ReasonAfter, heldAfter[i]); err != nil {
			return again, err
		}
	}

	// Each pool is counted apart: one that is full holds its own tasks
	// only, which admission is then not asked about.
	runningIn := map[string][]dispatch.TaskSpec{}
	for _, t := range running {
		p := d.cfg.PoolOf(t)
		runningIn[p] = append(runningIn[p], t)
	}
	var limited, full []string
	for _, c := range cands {
		pool := d.cfg.PoolOf(c.spec)
		if len(runningIn[pool]) >= d.cfg.Limit(pool) {
			// Admission was not asked again; what it said last stands.
			if c.reason != dispatch.ReasonAdmission && c.reason != dispatch.ReasonLimit {
				limited = append(limited, c.spec.ID)
			}
			if !c.full {
				full = append(full, c.spec.ID)
			}
			continue
		}
		if c.full {
			// Its pool has room now: the time it was full is added up.
			if err := d.placeFound(ctx, c, seen); err != nil {
				return again, err
			}
		}
		if d.cfg.Admission != nil {
			err := d.call(ctx, func(ctx context.Context) error {
				if ok, why := d.cfg.Admission(ctx, c.spec, runningIn[pool]); !ok {
					return refused(why)
				}
				return nil
			})
			if ctx.Err() != nil {
				return again, ctx.Err()
			}
			if err != nil {
				why := "admission " + err.Error()
				if r, ok := err.(refused); ok {
					why = string(r)
				}
				again = min(again, retry)
				if err := d.setReason(ctx, c, dispatch.ReasonAdmission, why); err != nil {
					return again, err
				}
				continue
			}
		}
		a, ok, err := d.claim(ctx, c)
		if err != nil {
			return again, err
		}
		if !ok {
			again = min(again, recheck)
			continue
		}
		serr := d.call(ctx, func(ctx context.Context) error { return d.cfg.Starter.Start(ctx, a) })
		if ctx.Err() != nil {
			return again, ctx.Err() // killed: the claim ends with the instance
		}
		if err := d.recordStart(ctx, a, serr); err != nil {
			return again, err
		}
		if serr == nil {
			runningIn[pool] = append(runningIn[pool], c.spec)
		} else {
			again = min(again, retry)
		}
	}
	if len(limited) == 0 && (len(full) == 0 || d.schema < schemaUsage) {
		return again, nil
	}
	return again, d.write(ctx, func(w *wtx) error {
		if len(full) > 0 && w.schema >= schemaUsage {
			// Full since the tasks were read, whatever its reason says.
			if _, err := w.exec(`UPDATE tasks SET limit_since = $2
				WHERE id = ANY($1) AND state = 'pending' AND limit_since IS NULL`, full, seen); err != nil {
				return err
			}
		}
		if len(limited) == 0 {
			return nil
		}
		_, err := w.exec(`UPDATE tasks SET reason = 'limit', reason_detail = ''
			WHERE id = ANY($1) AND state = 'pending'`, limited)
		return err
	})
}

func (d *Dispatcher) setReason(ctx context.Context, c candidate, kind dispatch.ReasonKind, detail string) error {
	return d.write(ctx, func(w *wtx) error {
		_, err := w.exec(`UPDATE tasks SET reason = $3, reason_detail = $4
			WHERE id = $1 AND state = 'pending' AND attempt = $2
			  AND (reason, reason_detail) IS DISTINCT FROM ($3, $4)`, c.spec.ID, c.attempt, string(kind), detail)
		return err
	})
}

// claim marks c as being started by this instance, if it is still pending
// at the same attempt, nobody else is starting it, the limit allows, and no
// task.finished for the attempt is in the log.
func (d *Dispatcher) claim(ctx context.Context, c candidate) (dispatch.Attempt, bool, error) {
	n := max(c.attempt, 1)
	pool := d.cfg.PoolOf(c.spec)
	a := dispatch.Attempt{Number: n, Name: dispatch.AttemptName(c.spec.ID, n)}
	var spec, payload, wake []byte
	found := false
	err := d.write(ctx, func(w *wtx) error {
		err := w.tx.QueryRow(ctx, `UPDATE tasks t SET starting_by = $3, attempt = $4`+w.limitEnds()+`
			WHERE id = $1 AND state = 'pending' AND attempt = $2
			  AND (t.starting_by IS NULL OR t.starting_by = $3 OR NOT `+live(d.schema)+`)
			  AND (SELECT count(*) FROM tasks t WHERE (state = 'running'
			         OR (state = 'pending' AND t.starting_by <> $3 AND `+live(d.schema)+`))
			         AND `+poolOf+` = $7) < $5
			  AND NOT EXISTS (SELECT 1 FROM events e WHERE e.type = 'task.finished' AND e.subject = $1
			         AND CASE WHEN json_typeof(e.data) = 'object' THEN e.data->>'attempt' = $6 END)
			RETURNING spec, payload, wake`,
			c.spec.ID, c.attempt, d.id, n, d.cfg.Limit(pool), a.Name, pool, d.poolNames()).Scan(&spec, &payload, &wake)
		if err == pgx.ErrNoRows {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil || !found {
		return a, false, err
	}
	if a.Task, err = decodeSpec(spec, payload); err != nil {
		return a, false, err
	}
	if len(wake) > 0 {
		a.Wake = new(dispatch.Wake)
		if err := json.Unmarshal(wake, a.Wake); err != nil {
			return a, false, err
		}
	}
	return a, true, nil
}

// recordStart records how a start call went, if this instance's claim
// still stands: the task may have finished meanwhile, or another instance
// may have taken over a claim whose lease ran out.
func (d *Dispatcher) recordStart(ctx context.Context, a dispatch.Attempt, serr error) error {
	return d.write(ctx, func(w *wtx) error {
		if serr != nil {
			_, err := w.exec(`UPDATE tasks SET starting_by = NULL, reason = 'start-failed', reason_detail = $4`+w.limitEnds()+`
				WHERE id = $1 AND attempt = $2 AND state = 'pending' AND starting_by = $3`,
				a.Task.ID, a.Number, d.id, serr.Error())
			return err
		}
		queued, err := w.queued(a, d.cfg.PoolOf(a.Task))
		if err != nil {
			return err
		}
		n, err := w.exec(`UPDATE tasks SET state = 'running', starting_by = NULL, started_at = $4`+w.heldEnds()+`, wake = NULL,
				reason = '', reason_detail = ''`+w.pendingEnds()+`
			WHERE id = $1 AND attempt = $2 AND state = 'pending' AND starting_by = $3`,
			a.Task.ID, a.Number, d.id, w.now)
		if err != nil || n == 0 {
			return err
		}
		return w.transition(dispatch.TypeStarted, a.Task.ID, a.Name, dispatch.Transition{Attempt: a.Name, Queued: queued})
	})
}
