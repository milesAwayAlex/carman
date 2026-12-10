package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/podusage"
)

// What the node's pods use (ADR 0132): the store of
// podusage.Watch and its reads. Rows are written each minute at step 60
// and rolled into steps 300 and 3600 as their buckets end; each step's
// rows go after podusage.Keep.

var _ podusage.Store = (*Dispatcher)(nil)

// ErrNoUsage is a read of what the pods use on a schema without it.
var ErrNoUsage = errors.New("the database's schema does not keep the pods' usage yet (0006)")

// SessionsOf is each session's agent and task, from the lifecycle's records.
func (d *Dispatcher) SessionsOf(ctx context.Context, ids []string) (map[string]podusage.SessionOf, error) {
	out := map[string]podusage.SessionOf{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, agent, task FROM lifecycle_sessions WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var s podusage.SessionOf
		if err := rows.Scan(&id, &s.Agent, &s.Task); err != nil {
			return nil, err
		}
		out[id] = s
	}
	return out, rows.Err()
}

// RecordUsage keeps one pass's readings as minute rows; a second pass in
// the same minute adds to its rows.
func (d *Dispatcher) RecordUsage(ctx context.Context, r podusage.Record) error {
	if d.schema < schemaUsage {
		return ErrNoUsage
	}
	at := r.At.UTC().Truncate(time.Minute)
	b := &pgx.Batch{}
	for _, n := range r.Nodes {
		b.Queue(`INSERT INTO usage_nodes (step, at, node, samples, cpu_sum, cpu_max, cpu_capacity, mem_sum, mem_max,
				mem_capacity, mem_avail_min, cpu_some, cpu_some_max, mem_some, mem_full, mem_full_max, io_some, io_full,
				pods_sum, sessions_sum)
			VALUES (60, $1, $2, 1, $3, $3, $4, $5, $6, $7, $8, $9, $9, $10, $11, $11, $12, $13, $14, $15)
			ON CONFLICT (step, at, node) DO UPDATE SET samples = usage_nodes.samples + 1,
				cpu_sum = usage_nodes.cpu_sum + excluded.cpu_sum, cpu_max = greatest(usage_nodes.cpu_max, excluded.cpu_max),
				cpu_capacity = excluded.cpu_capacity,
				mem_sum = usage_nodes.mem_sum + excluded.mem_sum, mem_max = greatest(usage_nodes.mem_max, excluded.mem_max),
				mem_capacity = excluded.mem_capacity, mem_avail_min = least(usage_nodes.mem_avail_min, excluded.mem_avail_min),
				cpu_some = usage_nodes.cpu_some + excluded.cpu_some, cpu_some_max = greatest(usage_nodes.cpu_some_max, excluded.cpu_some_max),
				mem_some = usage_nodes.mem_some + excluded.mem_some, mem_full = usage_nodes.mem_full + excluded.mem_full,
				mem_full_max = greatest(usage_nodes.mem_full_max, excluded.mem_full_max),
				io_some = usage_nodes.io_some + excluded.io_some, io_full = usage_nodes.io_full + excluded.io_full,
				pods_sum = usage_nodes.pods_sum + excluded.pods_sum, sessions_sum = usage_nodes.sessions_sum + excluded.sessions_sum`,
			at, n.Node, n.CPU, n.CPUCapacity, float64(n.Memory), int64(n.Memory), int64(n.MemoryCapacity), int64(n.MemoryAvail),
			n.CPUSome, n.MemorySome, n.MemoryFull, n.IOSome, n.IOFull, n.Pods, n.Sessions)
	}
	for _, p := range r.Pods {
		o := p.Owner
		b.Queue(`INSERT INTO usage_pods (step, at, uid, node, namespace, pod, kind, agent, session, task, trial, object, unknown,
				samples, cpu_sum, cpu_max, mem_sum, mem_max)
			VALUES (60, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 1, $13, $13, $14, $15)
			ON CONFLICT (step, at, uid) DO UPDATE SET samples = usage_pods.samples + 1,
				cpu_sum = usage_pods.cpu_sum + excluded.cpu_sum, cpu_max = greatest(usage_pods.cpu_max, excluded.cpu_max),
				mem_sum = usage_pods.mem_sum + excluded.mem_sum, mem_max = greatest(usage_pods.mem_max, excluded.mem_max),
				kind = excluded.kind, agent = excluded.agent, session = excluded.session, task = excluded.task,
				trial = excluded.trial, object = excluded.object, unknown = excluded.unknown`,
			at, p.UID, p.Node, p.Namespace, p.Pod, o.Kind, o.Agent, o.Session, o.Task, o.Trial, o.Object, o.Unknown,
			p.CPU, float64(p.Memory), int64(p.Memory))
	}
	for _, s := range r.Starts {
		var sched any
		if !s.Scheduled.IsZero() {
			sched = s.Scheduled
		}
		var gone any
		if !s.Gone.IsZero() {
			gone = s.Gone
		}
		b.Queue(`INSERT INTO usage_starts (uid, namespace, pod, kind, agent, session, created, scheduled, reason, message, gone)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (uid) DO UPDATE SET scheduled = excluded.scheduled, reason = excluded.reason, message = excluded.message,
				kind = excluded.kind, agent = excluded.agent, session = excluded.session, gone = excluded.gone
			WHERE usage_starts.scheduled IS NULL AND usage_starts.gone IS NULL`,
			s.UID, s.Namespace, s.Pod, s.Owner.Kind, s.Owner.Agent, s.Owner.Session, s.Created, sched,
			s.Reason, truncate(s.Message, 2000), gone)
	}
	return d.pool.SendBatch(ctx, b).Close()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// RollUsage makes the five-minute rows from the minute rows, and the
// hourly ones from the five-minute rows, for the buckets that ended after
// since and by now (podusage.RollBack before now for a zero since), and
// lets go what is past podusage.Keep. A bucket made again is made whole
// from the step below, whose rows are still kept.
func (d *Dispatcher) RollUsage(ctx context.Context, since, now time.Time) error {
	if d.schema < schemaUsage {
		return ErrNoUsage
	}
	now = now.UTC()
	if since.IsZero() || now.Sub(since) > podusage.RollBack {
		since = now.Add(-podusage.RollBack)
	}
	for _, s := range [][2]int{{podusage.StepMinute, podusage.StepFive}, {podusage.StepFive, podusage.StepHour}} {
		from, to := s[0], s[1]
		step := time.Duration(to) * time.Second
		end := now.Truncate(step) // buckets before it have ended
		begin := since.UTC().Truncate(step)
		if !begin.Before(end) {
			continue
		}
		bucket := fmt.Sprintf(`to_timestamp(floor(extract(epoch FROM at) / %d) * %d)`, to, to)
		_, err := d.pool.Exec(ctx, `INSERT INTO usage_pods (step, at, uid, node, namespace, pod, kind, agent, session, task,
				trial, object, unknown, samples, cpu_sum, cpu_max, mem_sum, mem_max)
			SELECT $1, `+bucket+`, uid, max(node), max(namespace), max(pod), max(kind), max(agent), max(session), max(task),
				max(trial), max(object), max(unknown), sum(samples), sum(cpu_sum), max(cpu_max), sum(mem_sum), max(mem_max)
			FROM usage_pods WHERE step = $2 AND at >= $3 AND at < $4
			GROUP BY `+bucket+`, uid
			ON CONFLICT (step, at, uid) DO UPDATE SET node = excluded.node, namespace = excluded.namespace, pod = excluded.pod,
				kind = excluded.kind, agent = excluded.agent, session = excluded.session, task = excluded.task,
				trial = excluded.trial, object = excluded.object, unknown = excluded.unknown, samples = excluded.samples,
				cpu_sum = excluded.cpu_sum, cpu_max = excluded.cpu_max, mem_sum = excluded.mem_sum, mem_max = excluded.mem_max`,
			to, from, begin, end)
		if err != nil {
			return err
		}
		_, err = d.pool.Exec(ctx, `INSERT INTO usage_nodes (step, at, node, samples, cpu_sum, cpu_max, cpu_capacity, mem_sum,
				mem_max, mem_capacity, mem_avail_min, cpu_some, cpu_some_max, mem_some, mem_full, mem_full_max, io_some, io_full,
				pods_sum, sessions_sum)
			SELECT $1, `+bucket+`, node, sum(samples), sum(cpu_sum), max(cpu_max), max(cpu_capacity), sum(mem_sum), max(mem_max),
				max(mem_capacity), min(mem_avail_min), sum(cpu_some), max(cpu_some_max), sum(mem_some), sum(mem_full),
				max(mem_full_max), sum(io_some), sum(io_full), sum(pods_sum), sum(sessions_sum)
			FROM usage_nodes WHERE step = $2 AND at >= $3 AND at < $4
			GROUP BY `+bucket+`, node
			ON CONFLICT (step, at, node) DO UPDATE SET samples = excluded.samples, cpu_sum = excluded.cpu_sum,
				cpu_max = excluded.cpu_max, cpu_capacity = excluded.cpu_capacity, mem_sum = excluded.mem_sum,
				mem_max = excluded.mem_max, mem_capacity = excluded.mem_capacity, mem_avail_min = excluded.mem_avail_min,
				cpu_some = excluded.cpu_some, cpu_some_max = excluded.cpu_some_max, mem_some = excluded.mem_some,
				mem_full = excluded.mem_full, mem_full_max = excluded.mem_full_max, io_some = excluded.io_some,
				io_full = excluded.io_full, pods_sum = excluded.pods_sum, sessions_sum = excluded.sessions_sum`,
			to, from, begin, end)
		if err != nil {
			return err
		}
	}
	for step, keep := range podusage.Keep {
		for _, table := range []string{"usage_pods", "usage_nodes"} {
			if _, err := d.pool.Exec(ctx, `DELETE FROM `+table+` WHERE step = $1 AND at < $2`, step, now.Add(-keep)); err != nil {
				return err
			}
		}
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM usage_starts WHERE created < $1`, now.Add(-podusage.Keep[podusage.StepHour]))
	return err
}

// PodUsage is the pods' use over [since, until), grouped by by
// (podusage.By), from the finest rows that cover the window.
func (d *Dispatcher) PodUsage(ctx context.Context, since, until time.Time, by []string) (podusage.PodsReport, error) {
	out := podusage.PodsReport{Since: since.UTC(), Until: until.UTC(), By: by}
	if d.schema < schemaUsage {
		return out, ErrNoUsage
	}
	for _, b := range by {
		if !slices.Contains(podusage.By, b) {
			return out, fmt.Errorf("cannot group by %q", b)
		}
	}
	out.Step = podusage.StepFor(since, time.Now())
	cols := strings.Join(by, ", ")
	// Where the group does not say who, why not: a group of pods of no
	// known agent is told apart by the reason.
	unknown := `CASE WHEN agent = '' AND session = '' AND trial = '' THEN unknown ELSE '' END`
	rows, err := d.pool.Query(ctx, `SELECT `+cols+`, `+unknown+` AS why, count(DISTINCT uid), count(*),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY mem_sum / samples),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mem_sum / samples), max(mem_max),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY cpu_sum / samples),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY cpu_sum / samples), max(cpu_max)
		FROM usage_pods WHERE step = $1 AND at >= $2 AND at < $3
		GROUP BY `+cols+`, why ORDER BY max(mem_max) DESC`, out.Step, since, until)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		vals := make([]string, len(by))
		var r podusage.PodRow
		var memMax int64
		dest := []any{}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		dest = append(dest, &r.Unknown, &r.Pods, &r.Samples, &r.MemP50, &r.MemP95, &memMax, &r.CPUP50, &r.CPUP95, &r.CPUMax)
		if err := rows.Scan(dest...); err != nil {
			return out, err
		}
		r.MemMax = float64(memMax)
		r.Group = map[string]string{}
		for i, b := range by {
			r.Group[b] = vals[i]
		}
		out.Rows = append(out.Rows, r)
	}
	return out, rows.Err()
}

// Pressure is each node's hours over [since, until): means over the
// samples and the worst of them.
func (d *Dispatcher) Pressure(ctx context.Context, since, until time.Time) (podusage.PressureReport, error) {
	out := podusage.PressureReport{Since: since.UTC(), Until: until.UTC()}
	if d.schema < schemaUsage {
		return out, ErrNoUsage
	}
	out.Step = podusage.StepFor(since, time.Now())
	rows, err := d.pool.Query(ctx, `SELECT node, date_trunc('hour', at, 'UTC'), sum(samples),
			sum(cpu_sum) / sum(samples), max(cpu_max), max(cpu_capacity),
			sum(mem_sum) / sum(samples), max(mem_max), max(mem_capacity), min(mem_avail_min),
			sum(cpu_some) / sum(samples), max(cpu_some_max), sum(mem_some) / sum(samples), sum(mem_full) / sum(samples),
			max(mem_full_max), sum(io_some) / sum(samples), sum(io_full) / sum(samples),
			sum(pods_sum)::float8 / sum(samples), sum(sessions_sum)::float8 / sum(samples)
		FROM usage_nodes WHERE step = $1 AND at >= $2 AND at < $3
		GROUP BY node, date_trunc('hour', at, 'UTC') ORDER BY 2, 1`, out.Step, since, until)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r podusage.HourRow
		var memMax, memCap, avail int64
		if err := rows.Scan(&r.Node, &r.Hour, &r.Samples, &r.CPU, &r.CPUMax, &r.CPUCapacity, &r.Memory, &memMax, &memCap,
			&avail, &r.CPUSome, &r.CPUSomeMax, &r.MemorySome, &r.MemoryFull, &r.MemoryFullMax, &r.IOSome, &r.IOFull,
			&r.Pods, &r.Sessions); err != nil {
			return out, err
		}
		r.Hour = r.Hour.UTC()
		r.MemoryMax, r.MemoryCapacity, r.MemoryAvailMin = float64(memMax), float64(memCap), float64(avail)
		out.Rows = append(out.Rows, r)
	}
	return out, rows.Err()
}

// percentiles is the SQL of n, p50, p95 and max of an expression in
// seconds.
func percentiles(x string) string {
	return `count(*), coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY ` + x + `), 0),
		coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY ` + x + `), 0), coalesce(max(` + x + `), 0)`
}

// Waits are the waits over [since, until): for a place in a pool (each
// task.started that says), for room among an agent's sessions with a pod
// (each lifecycle.session.starting that says), to be scheduled (each pod made, of the
// namespaces read), and for a build slot (slot.taken, slot.left; not a
// slot given in mode record, which waits for nothing: what it would have
// waited is the build slots' own summary, dispatcher slots).
func (d *Dispatcher) Waits(ctx context.Context, since, until time.Time) (podusage.WaitsReport, error) {
	out := podusage.WaitsReport{Since: since.UTC(), Until: until.UTC()}
	if d.schema < schemaUsage {
		return out, ErrNoUsage
	}
	place := `((data->'queued'->>'place_ms')::float8 / 1000)`
	pending := `((data->'queued'->>'pending_ms')::float8 / 1000)`
	started := `FROM events WHERE type = 'task.started' AND time >= $1 AND time < $2 AND data->'queued' IS NOT NULL`
	rows, err := d.pool.Query(ctx, `SELECT coalesce(data->'queued'->>'pool', ''), `+percentiles(place)+`,
			count(*) FILTER (WHERE `+place+` > 0), `+percentiles(pending)+`
		`+started+` GROUP BY 1 ORDER BY 1`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r podusage.PlaceRow
		if err := rows.Scan(&r.Pool, &r.N, &r.P50, &r.P95, &r.Max, &r.Waited, &r.Pending.N, &r.Pending.P50, &r.Pending.P95, &r.Pending.Max); err != nil {
			rows.Close()
			return out, err
		}
		r.Pending.Of = r.Pool
		out.Place = append(out.Place, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows, err = d.pool.Query(ctx, `SELECT subject, coalesce(data->'queued'->>'pool', ''), `+place+`, `+pending+`, time
		`+started+` AND `+place+` > 0 ORDER BY 3 DESC, time LIMIT 5`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var l podusage.Longest
		if err := rows.Scan(&l.Task, &l.Pool, &l.Place, &l.Pending, &l.Started); err != nil {
			rows.Close()
			return out, err
		}
		l.Started = l.Started.UTC()
		out.Longest = append(out.Longest, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	room := `((data->'detail'->>'room_ms')::float8 / 1000)`
	rows, err = d.pool.Query(ctx, `SELECT coalesce(data->'detail'->>'agent', ''), `+percentiles(room)+`,
			count(*) FILTER (WHERE `+room+` >= 1)
		FROM events WHERE type = $3 AND time >= $1 AND time < $2 AND data->'detail'->'room_ms' IS NOT NULL
		GROUP BY 1 ORDER BY 1`, since, until, records.SessionPrefix+"starting")
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r podusage.RoomRow
		if err := rows.Scan(&r.Agent, &r.N, &r.P50, &r.P95, &r.Max, &r.Waited); err != nil {
			rows.Close()
			return out, err
		}
		out.Room = append(out.Room, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	wait := `extract(epoch FROM scheduled - created)`
	rows, err = d.pool.Query(ctx, `SELECT kind, `+percentiles(wait)+` FROM usage_starts
		WHERE created >= $1 AND created < $2 AND scheduled IS NOT NULL GROUP BY kind ORDER BY kind`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r podusage.WaitRow
		if err := rows.Scan(&r.Of, &r.N, &r.P50, &r.P95, &r.Max); err != nil {
			rows.Close()
			return out, err
		}
		out.Scheduling = append(out.Scheduling, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE gone IS NULL), count(*) FILTER (WHERE gone IS NOT NULL)
		FROM usage_starts WHERE created >= $1 AND created < $2 AND scheduled IS NULL AND reason <> ''`,
		since, until).Scan(&out.NotYet, &out.Gone); err != nil {
		return out, err
	}
	rows, err = d.pool.Query(ctx, `SELECT e.data, s.scheduled, s.gone FROM events e LEFT JOIN usage_starts s ON s.uid = e.data->>'uid'
		WHERE e.type = $3 AND e.time >= $1 AND e.time < $2 ORDER BY e.time DESC LIMIT 20`, since, until, podusage.TypeUnscheduled)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var raw []byte
		var sched, gone *time.Time
		if err := rows.Scan(&raw, &sched, &gone); err != nil {
			rows.Close()
			return out, err
		}
		var u podusage.UnscheduledRow
		if err := json.Unmarshal(raw, &u.Unscheduled); err != nil {
			continue
		}
		if sched != nil {
			u.Scheduled = sched.UTC()
		}
		if gone != nil {
			u.Gone = gone.UTC()
		}
		out.Unscheduled = append(out.Unscheduled, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	slot := `(coalesce((data->>'waited_ms')::float8, 0) / 1000)`
	rows, err = d.pool.Query(ctx, `SELECT coalesce(data->>'what', ''), `+percentiles(slot)+` FROM events
		WHERE type = 'slot.taken' AND time >= $1 AND time < $2 AND coalesce(data->>'mode', '') <> 'record' GROUP BY 1 ORDER BY 2 DESC`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r podusage.WaitRow
		if err := rows.Scan(&r.Of, &r.N, &r.P50, &r.P95, &r.Max); err != nil {
			rows.Close()
			return out, err
		}
		out.SlotsTaken += r.N
		out.Slots = append(out.Slots, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	err = d.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'slot.left' AND time >= $1 AND time < $2`,
		since, until).Scan(&out.SlotsLeft)
	return out, err
}
