package pgxdispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// TestR2Retention: with a short period, finished tasks and their events go,
// and so do old events that belong to no task; what belongs to an unfinished
// task stays however old, and a task that waited longer than the period is
// still woken.
func TestR2Retention(t *testing.T) {
	d := factory(t).(db)
	ctx := context.Background()
	s := newFake()
	inst, err := OpenWith(ctx, d.url, s.config(4), "b1", Options{
		Retention:       time.Second,
		RetentionByType: map[string]time.Duration{"usage.reading": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Kill()
	tr := dispatch.TransitionID
	submit(t, inst, "done", 0)
	waitEvent(t, inst, tr(dispatch.TypeStarted, "done", "done#1"))
	finish(t, inst, "done#1", dispatch.OutcomeDone, nil)
	waitEvent(t, inst, tr(dispatch.TypeDone, "done", "done#1"))
	submit(t, inst, "waiter", 0)
	waitEvent(t, inst, tr(dispatch.TypeStarted, "waiter", "waiter#1"))
	finish(t, inst, "waiter#1", dispatch.OutcomeWaiting,
		&dispatch.Wait{Type: "x", Subject: "y", Deadline: time.Now().Add(time.Hour)})
	waitEvent(t, inst, tr(dispatch.TypeWaiting, "waiter", "waiter#1"))
	s.hold("held")
	submit(t, inst, "held", 0)
	emit(t, inst, dispatch.Event{ID: "old", Type: "reading", Source: "test"})
	emit(t, inst, dispatch.Event{ID: "kept", Type: "usage.reading", Source: "test"})

	eventually(t, "the finished task and the old event to go", func() bool {
		_, err := inst.Explain(ctx, "done")
		return errors.Is(err, dispatch.ErrNotFound) && !hasEvent(t, inst, "old") &&
			!hasEvent(t, inst, tr(dispatch.TypeSubmitted, "done", "")) && !hasEvent(t, inst, "finished-done#1")
	})
	time.Sleep(1500 * time.Millisecond) // another round of pruning
	emit(t, inst, dispatch.Event{ID: "fresh", Type: "reading", Source: "test"})
	for _, id := range []string{
		tr(dispatch.TypeSubmitted, "waiter", ""), tr(dispatch.TypeStarted, "waiter", "waiter#1"),
		"finished-waiter#1", tr(dispatch.TypeWaiting, "waiter", "waiter#1"),
		tr(dispatch.TypeSubmitted, "held", ""), "kept", "fresh",
	} {
		if !hasEvent(t, inst, id) {
			t.Errorf("%s was removed", id)
		}
	}
	if k := reason(t, inst, "held"); k != dispatch.ReasonAdmission {
		t.Errorf("held shows %q", k)
	}
	emit(t, inst, dispatch.Event{ID: "wake", Type: "x", Subject: "y", Source: "test"})
	waitEvent(t, inst, tr(dispatch.TypeStarted, "waiter", "waiter#2"))
}

// Open without a periodic pruner so the test can choose the order in which
// the per-type DELETEs run. Age the rows only once the loop has seen them.
func retentionLog(t *testing.T, events ...dispatch.Event) *Dispatcher {
	t.Helper()
	d, err := Open(t.Context(), factory(t).(db).url, newFake().config(1), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Kill)
	for _, e := range events {
		emit(t, d, e)
	}
	eventually(t, "the cursor to catch up", func() bool {
		var caught bool
		if err := d.pool.QueryRow(t.Context(), "SELECT cursor = seq FROM meta").Scan(&caught); err != nil {
			t.Fatal(err)
		}
		return caught
	})
	if _, err := d.pool.Exec(t.Context(), "UPDATE events SET added = now() - interval '31 days'"); err != nil {
		t.Fatal(err)
	}
	return d
}

func pruneType(t *testing.T, d *Dispatcher, typ string) {
	t.Helper()
	if err := d.pruneEvents(t.Context(), 720*time.Hour, "type = $3", typ); err != nil {
		t.Fatal(err)
	}
}

// TestR2RetentionDelivery stops after the mark's DELETE, just where a
// waiter can ask for the next message before message.sent's turn.
func TestR2RetentionDelivery(t *testing.T) {
	d := retentionLog(t,
		dispatch.Event{ID: "message.sent/m", Type: "message.sent", Source: "messages", Subject: "m", Data: []byte(`{"id":"m","to":"session/s"}`)},
		dispatch.Event{ID: "message.delivered/m", Type: "message.delivered", Source: "messages", Subject: "m"},
	)
	pruneType(t, d, "message.delivered")
	recs, err := d.Unmarked(t.Context(), []string{"session/s"}, "delivered", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("waiter offered %s a second time", recs[0].ID)
	}
	pruneType(t, d, "message.sent")
	pruneType(t, d, "message.delivered")
	if hasEvent(t, d, "message.sent/m") || hasEvent(t, d, "message.delivered/m") {
		t.Fatal("expired message or mark left behind")
	}
}

func logEntry(typ, key, subject string) dispatch.Event {
	return dispatch.Event{ID: typ + "/" + key, Type: typ, Subject: subject, Source: "messages"}
}

// A shorter period, a separate batch, or a task pinning only the first
// record must not undo a decision. Exercise the DELETE for the mark alone.
func TestR2RetentionMarks(t *testing.T) {
	sent := logEntry("message.sent", "m", "m")
	limited := logEntry("message.limited", "m", "m")
	routed := logEntry("message.questions.routed", "m", "m")
	owed := logEntry("session.reopen.owed", "s/time", "s")
	window := logEntry("maintenance.opened", "1", "1")
	for _, pair := range [][2]dispatch.Event{
		{sent, logEntry("message.delivered", "m/again", "m")},
		{sent, logEntry("message.undelivered", "m", "m")},
		{sent, logEntry("message.read", "m", "m")},
		{sent, logEntry("message.waiting", "m/host", "m")},
		{sent, logEntry("message.waited", "m", "m")},
		{sent, logEntry("message.stalled", "m", "m")},
		{sent, logEntry("message.lifecycle", "m", "m")},
		{sent, logEntry("message.forwarded", "m", "m")},
		{sent, logEntry("message.run", "m", "agent/a")},
		{sent, logEntry("message.held", "m", "agent/a")},
		{sent, logEntry("message.task", "s/message/m", "session/s")},
		{sent, limited},
		{limited, logEntry("message.resent", "m", "m")},
		{sent, routed},
		{routed, logEntry("message.questions.closed", "m", "m")},
		{routed, logEntry("message.questions.followed", "m", "m")},
		{logEntry("message.timed", "m", "m"), logEntry("message.timed.done", "m", "m")},
		{logEntry("session.watch", "w", "s"), logEntry("session.watched", "w", "s")},
		{owed, logEntry("session.reopen.noted", owed.ID, owed.ID)},
		{owed, logEntry("session.reopen.stalled", owed.ID, owed.ID)},
		{logEntry("client.refused", "pod/time", "pod"), logEntry("client.refused.ended", "pod/time", "pod")},
		{logEntry("task.failed", "notice/job.ended/j/attempt", "notice/job.ended/j"), logEntry("notice.failed", "job.ended/j", "job")},
		{window, logEntry("maintenance.closed", "1", "1")},
		{window, logEntry("maintenance.settled", "1", "1")},
	} {
		base, mark := pair[0], pair[1]
		t.Run(mark.ID, func(t *testing.T) {
			d := retentionLog(t, base, mark)
			pruneType(t, d, mark.Type)
			if !hasEvent(t, d, mark.ID) {
				t.Fatalf("removed %s before %s", mark.ID, base.ID)
			}
			// A mark without its source is ordinary history. In particular,
			// deliveries made in a previous pruning gap do age out.
			if _, err := d.pool.Exec(t.Context(), "DELETE FROM events WHERE id=$1", base.ID); err != nil {
				t.Fatal(err)
			}
			pruneType(t, d, mark.Type)
			if hasEvent(t, d, mark.ID) {
				t.Fatalf("kept orphan %s", mark.ID)
			}
		})
	}
}

func TestR2RetentionPending(t *testing.T) {
	owner := logEntry("message.sent", "o", "o")
	owner.Data = []byte(`{"id":"o","to":"owner"}`)
	d := retentionLog(t, owner, logEntry("session.watch", "w", "s"), logEntry("message.timed", "t", "t"), logEntry("message.sent", "m", "m"),
		logEntry("message.sent", "lost", "lost"), deliveredEvent("lost"), logEntry("message.undelivered", "lost", "lost"))
	pruneType(t, d, "session.watch")
	pruneType(t, d, "message.timed")
	pruneType(t, d, "message.sent")
	for _, id := range []string{"message.sent/o", "session.watch/w", "message.timed/t", "message.sent/m", "message.sent/lost"} {
		if !hasEvent(t, d, id) {
			t.Errorf("lost %s", id)
		}
	}
	emit(t, d, logEntry("message.read", "o", "o"))
	emit(t, d, logEntry("session.watched", "w", "s"))
	emit(t, d, logEntry("message.timed.done", "t", "t"))
	emit(t, d, deliveredEvent("m"))
	emit(t, d, logEntry("message.delivered", "lost/again", "lost"))
	pruneType(t, d, "message.sent")
	for _, id := range []string{"message.sent/m", "message.sent/lost"} {
		if !hasEvent(t, d, id) {
			t.Errorf("lost %s before its late delivery could be answered or a failed wake reported", id)
		}
	}
	if _, err := d.pool.Exec(t.Context(), "UPDATE events SET added=now()-interval '31 days'"); err != nil {
		t.Fatal(err)
	}
	pruneType(t, d, "session.watch")
	pruneType(t, d, "message.timed")
	pruneType(t, d, "message.sent")
	for _, id := range []string{"message.sent/o", "session.watch/w", "message.timed/t", "message.sent/m", "message.sent/lost"} {
		if hasEvent(t, d, id) {
			t.Errorf("kept %s after completion", id)
		}
	}
}

func TestR2RetentionRun(t *testing.T) {
	d := retentionLog(t, logEntry("message.sent", "m", "m"), deliveredEvent("m"))
	submit(t, d, "message/m", 0)
	waitEvent(t, d, dispatch.TransitionID(dispatch.TypeStarted, "message/m", "message/m#1"))
	finish(t, d, "message/m#1", dispatch.OutcomeDone, nil)
	waitEvent(t, d, dispatch.TransitionID(dispatch.TypeDone, "message/m", "message/m#1"))
	if _, err := d.pool.Exec(t.Context(), "UPDATE tasks SET ended_at=now()-interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	p := &Dispatcher{pool: d.pool, schema: d.schema, id: d.id, opts: Options{Retention: 24 * time.Hour, RetentionUnowned: 60 * 24 * time.Hour}}
	if err := p.prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Explain(t.Context(), "message/m"); err != nil {
		t.Fatalf("task ID free for a second run: %v", err)
	}
	pruneType(t, d, "message.sent")
	if err := p.prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Explain(t.Context(), "message/m"); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("task retained past its message: %v", err)
	}
}

// Return the page read just before pruning removed both records, as if
// the reader stopped between that SELECT and the decision to act.
type beforePruning struct {
	message.Store
	page dispatch.Record
}

func (b beforePruning) OfTypeAbout(ctx context.Context, typ, subject string) ([]dispatch.Record, error) {
	if typ == b.page.Type && subject == b.page.Subject {
		return []dispatch.Record{b.page}, nil
	}
	return b.Store.OfTypeAbout(ctx, typ, subject)
}

func (b beforePruning) EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	if len(types) == 1 && types[0] == b.page.Type && after < b.page.Seq {
		return []dispatch.Record{b.page}, nil
	}
	return b.Store.EventsOfTypes(ctx, after, types, limit)
}

func TestR2RetentionStalePage(t *testing.T) {
	ctx := t.Context()
	s, cl, d := messaging(t)
	c := pod("trial", "pod-b")
	start(t, s, cl, c, "s", "beta", message.Busy)
	for _, e := range []dispatch.Event{
		{ID: "message.sent/m", Type: message.TypeSent, Subject: "m", Data: []byte(`{"id":"m","to":"session/s"}`)},
		{ID: "session.watch/w", Type: message.TypeWatch, Subject: "s", Data: []byte(`{"id":"w","by":"owner"}`)},
		{ID: "message.timed/t", Type: message.TypeTimed, Subject: "t", Data: []byte(`{"id":"t","given":"trial"}`)},
	} {
		s.Store = beforePruning{Store: d, page: dispatch.Record{Seq: 1, Event: e}}
		switch e.Type {
		case message.TypeSent:
			got, err := s.Take(ctx, c, "s", "prompt", []string{"m"}, 0)
			if err != nil || len(got.Messages) != 0 {
				t.Errorf("expired delivery: %+v, %v", got, err)
			}
		case message.TypeWatch:
			if n, err := s.HarnessLimited(ctx, c, "s", "stop", "usage limit"); err != nil || n != 0 {
				t.Errorf("told an expired watch about a limit: %d, %v", n, err)
			}
			start(t, s, cl, c, "s", "beta", message.Idle)
			if hasEvent(t, d, "session.watched/w") {
				t.Error("answered expired watch")
			}
		case message.TypeTimed:
			got, err := s.Timed(ctx, message.Caller{Owner: true}, "")
			if err != nil || len(got) != 0 {
				t.Errorf("expired timer: %+v, %v", got, err)
			}
		}
	}
}

// Rule and notice readers save their places after submission. A crash
// between those operations can leave the task ID as the only deduplication.
func TestR2RetentionReaderRestart(t *testing.T) {
	ctx := t.Context()
	d := retentionLog(t, logEntry("job.ended", "j", "job"))
	ids := []string{"rule/start/job.ended/j", "notice/job.ended/j", "notice/job.ended/j/tools", "notice/job.ended/j/again"}
	for _, name := range []string{"rules", "notices"} {
		if err := d.SetMark(ctx, name, map[string]int{"seq": 0}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		submit(t, d, id, 0)
		waitEvent(t, d, dispatch.TransitionID(dispatch.TypeStarted, id, id+"#1"))
		finish(t, d, id+"#1", dispatch.OutcomeDone, nil)
		waitEvent(t, d, dispatch.TransitionID(dispatch.TypeDone, id, id+"#1"))
	}
	if _, err := d.pool.Exec(ctx, "UPDATE tasks SET ended_at=now()-interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	p := &Dispatcher{pool: d.pool, schema: d.schema, id: d.id, opts: Options{Retention: 24 * time.Hour, RetentionUnowned: 60 * 24 * time.Hour}}
	if err := p.prune(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := d.Explain(ctx, id); err != nil {
			t.Errorf("task ID free before checkpoint: %s: %v", id, err)
		}
	}
	for _, name := range []string{"rules", "notices"} {
		if err := d.SetMark(ctx, name, map[string]int{"seq": 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.prune(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := d.Explain(ctx, id); !errors.Is(err, dispatch.ErrNotFound) {
			t.Errorf("task retained past checkpoint: %s: %v", id, err)
		}
	}
}

// A message may wait beyond the last word from its host session. A new
// conversation of the same name must still find and take it (ADR 0049).
func TestR2RetentionAwaitingHost(t *testing.T) {
	ctx := t.Context()
	s, _, d := messaging(t)
	s.Place = "host"
	hostStart(t, s, "old", "project", message.Idle)
	hostStart(t, s, "old", "project", message.Ended)
	m, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/old", "waiting", "")
	if err != nil || m.State == "refused" {
		t.Fatal(m, err)
	}
	now := time.Now().Add(31 * 24 * time.Hour)
	s.Now = func() time.Time { return now }
	if err := d.ForgetSessions(ctx, now.Add(-720*time.Hour)); err != nil {
		t.Fatal(err)
	}
	hostStart(t, s, "new", "project", message.Idle)
	got, err := s.Take(ctx, host, "new", "tool", nil, 0)
	if err != nil || len(got.Messages) != 1 || got.Messages[0].ID != m.ID {
		t.Fatalf("pending message lost: %v, %v", got, err)
	}
}

// The pod can report a lost wake after retention has run. The next take
// must get it exactly once, and must still be able to answer it.
func TestR2RetentionLateWake(t *testing.T) {
	ctx := t.Context()
	s, cl, d := messaging(t)
	a, b := pod("trial", "pod-a"), pod("trial", "pod-b")
	start(t, s, cl, a, "s-a", "alpha", message.Idle)
	start(t, s, cl, b, "s-b", "beta", message.Idle)
	m, err := s.Send(ctx, a, "s-a", "session/s-b", "waiting", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, "UPDATE events SET added=now()-interval '31 days'"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Take(ctx, b, "s-b", "wake", nil, time.Second)
	if err != nil || len(got.Messages) != 1 {
		t.Fatalf("wake: %v, %v", got, err)
	}
	pruneType(t, d, message.TypeSent)
	if err := s.HarnessGone(ctx, b, "s-b", "gone"); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, b, "s-b", "beta", message.Busy)
	got, err = s.Take(ctx, b, "s-b", "prompt", nil, 0)
	if err != nil || len(got.Messages) != 1 || !got.Messages[0].Again {
		t.Fatalf("lost wake: %v, %v", got, err)
	}
	pruneType(t, d, message.TypeSent)
	if _, err := s.Send(ctx, b, "s-b", "", "done", m.ID); err != nil {
		t.Fatal(err)
	}
	got, err = s.Take(ctx, b, "s-b", "prompt", nil, 0)
	if err != nil || len(got.Messages) != 0 {
		t.Fatalf("delivered yet again: %v, %v", got, err)
	}
}

// A hand-over can forward more than once. The recipient answers by the
// first message's ID, so the chain stays until the last copy is taken.
func TestR2RetentionForward(t *testing.T) {
	d := retentionLog(t, logEntry("message.sent", "m", "m"), deliveredEvent("m"),
		logEntry("message.sent", "fwd-m", "fwd-m"), deliveredEvent("fwd-m"),
		logEntry("message.sent", "fwd-fwd-m", "fwd-fwd-m"))
	pruneType(t, d, message.TypeSent)
	if !hasEvent(t, d, "message.sent/m") {
		t.Fatal("cannot answer the pending forward")
	}
	emit(t, d, deliveredEvent("fwd-fwd-m"))
	pruneType(t, d, message.TypeSent)
	if !hasEvent(t, d, "message.sent/m") {
		t.Fatal("cannot answer the late forward")
	}
	if _, err := d.pool.Exec(t.Context(), "UPDATE events SET added=now()-interval '31 days'"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pruneType(t, d, message.TypeSent)
	}
	if msgs, err := d.Last(t.Context(), message.TypeSent, 3); err != nil || len(msgs) != 0 {
		t.Fatalf("expired forward chain retained: %v, %v", msgs, err)
	}
}

// The first thousand marks all have live requests. They must neither
// disappear nor block the next orphan from expiring, even while a writer
// holds the cursor. Seed the rows in bulk in a single transaction.
func TestR2RetentionBatch(t *testing.T) {
	d := retentionLog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Leave the two pool connections for the writer and the pruner.
	d.cancel()
	d.wg.Wait()
	if _, err := d.pool.Exec(ctx, `INSERT INTO events (seq,id,type,source,subject,time,added)
		SELECT i*2-1, 'message.sent/' || i, 'message.sent','messages',i,now(),now()-interval '32 days'
		FROM generate_series(1,1000) i
		UNION ALL
		SELECT i*2, 'message.delivered/' || i, 'message.delivered','messages',i,now(),now()-interval '32 days'
		FROM generate_series(1,1000) i
		UNION ALL
		SELECT 2001,'message.delivered/0','message.delivered','messages',0,now(),now()-interval '31 days'; UPDATE meta SET seq=2001, cursor=2001`); err != nil {
		t.Fatal(err)
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT cursor FROM meta FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	if err := d.pruneEvents(ctx, 720*time.Hour, "type = $3", message.TypeDelivered); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, "SELECT count(*) FROM events WHERE type='message.delivered'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != pruneEvents || hasEvent(t, d, "message.delivered/0") {
		t.Fatalf("kept %d deliveries, want just the %d with live requests", n, pruneEvents)
	}
}
