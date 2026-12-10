package pgxdispatch

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/podusage"
)

func started(t *testing.T, d *Dispatcher, attempt string) *dispatch.Queued {
	t.Helper()
	task := attempt[:len(attempt)-2]
	waitEvent(t, d, dispatch.TransitionID(dispatch.TypeStarted, task, attempt))
	var raw []byte
	if err := d.pool.QueryRow(context.Background(), `SELECT data FROM events WHERE id = $1`,
		dispatch.TransitionID(dispatch.TypeStarted, task, attempt)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var tr dispatch.Transition
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatal(err)
	}
	return tr.Queued
}

// Each start says how long its task waited since it was made pending, and
// of that how long its pool was full; a wait for admission is not a wait
// for a place, and a woken task's wait counts from its waking.
func TestR10_AStartSaysHowLongItWaitedForAPlace(t *testing.T) {
	db := factory(t).(db)
	s := newFake()
	d, err := Open(context.Background(), db.url, s.config(1), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Kill()
	submit(t, d, "a", 5)
	q := started(t, d, "a#1")
	if q == nil || q.PlaceMS != 0 || q.PendingMS > 2000 || q.Pool != "" {
		t.Fatalf("a: %+v", q)
	}
	submit(t, d, "b", 5)
	eventually(t, "b to wait for a place", func() bool { return reason(t, d, "b") == dispatch.ReasonLimit })
	time.Sleep(400 * time.Millisecond)
	finish(t, d, "a#1", dispatch.OutcomeWaiting, &dispatch.Wait{Type: "x", Subject: "y", Deadline: time.Now().Add(time.Hour)})
	q = started(t, d, "b#1")
	if q == nil || q.PlaceMS < 400 || q.PendingMS < q.PlaceMS || q.PendingMS > q.PlaceMS+1000 {
		t.Fatalf("b: %+v", q)
	}

	// Held by admission with the pool free: no wait for a place.
	finish(t, d, "b#1", dispatch.OutcomeDone, nil)
	s.hold("c")
	submit(t, d, "c", 9)
	eventually(t, "c to be held", func() bool { return reason(t, d, "c") == dispatch.ReasonAdmission })
	time.Sleep(300 * time.Millisecond)
	s.release("c")
	q = started(t, d, "c#1")
	if q == nil || q.PlaceMS != 0 || q.PendingMS < 300 {
		t.Fatalf("c: %+v", q)
	}

	// a, woken while c runs, waits for a place from its waking.
	time.Sleep(300 * time.Millisecond)
	emit(t, d, dispatch.Event{ID: "wake-a", Type: "x", Subject: "y", Source: "test"})
	eventually(t, "a to wait for a place", func() bool { return reason(t, d, "a") == dispatch.ReasonLimit })
	time.Sleep(200 * time.Millisecond)
	finish(t, d, "c#1", dispatch.OutcomeDone, nil)
	q = started(t, d, "a#2")
	if q == nil || q.PlaceMS < 200 || q.PendingMS > q.PlaceMS+1000 {
		t.Fatalf("a woken: %+v", q)
	}

	// Held by admission, and then its pool full: the time it was full is
	// a wait for a place, whatever its reason says.
	finish(t, d, "a#2", dispatch.OutcomeDone, nil)
	s.hold("e")
	submit(t, d, "e", 5)
	eventually(t, "e to be held", func() bool { return reason(t, d, "e") == dispatch.ReasonAdmission })
	submit(t, d, "f", 5)
	if q := started(t, d, "f#1"); q == nil || q.PlaceMS != 0 {
		t.Fatalf("f: %+v", q)
	}
	time.Sleep(300 * time.Millisecond)
	s.release("e")
	finish(t, d, "f#1", dispatch.OutcomeDone, nil)
	q = started(t, d, "e#1")
	if q == nil || q.PlaceMS < 300 || q.PendingMS < q.PlaceMS {
		t.Fatalf("e: %+v", q)
	}

	w, err := d.Waits(context.Background(), time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Place) != 1 || w.Place[0].N != 6 || w.Place[0].Waited != 3 || w.Place[0].Max < 0.4 || w.Place[0].Pending.Max < 0.4 {
		t.Errorf("place: %+v", w.Place)
	}
	var longest []string
	for _, l := range w.Longest {
		longest = append(longest, l.Task)
	}
	if slices.Sort(longest); strings.Join(longest, ",") != "a,b,e" {
		t.Errorf("longest: %+v", w.Longest)
	}
}

// A task made pending by a build before the schema says nothing of its
// wait, and is started as ever.
func TestR10_AWaitNotRecordedIsNotMadeUp(t *testing.T) {
	db := factory(t).(db)
	s := newFake()
	ctx := context.Background()
	old, err := OpenWith(ctx, db.url, s.config(1), "old", Options{schemaVersion: schemaUsage - 1})
	if err != nil {
		t.Fatal(err)
	}
	s.hold("a")
	submit(t, old, "a", 5)
	eventually(t, "a to be held", func() bool { return reason(t, old, "a") == dispatch.ReasonAdmission })
	old.Kill()
	d, err := Open(ctx, db.url, s.config(1), "new")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Kill()
	s.release("a")
	if q := started(t, d, "a#1"); q != nil {
		t.Errorf("a: %+v", q)
	}
}

func f64(v float64) float64 { return math.Round(v*1000) / 1000 }

// What the pods use is kept each minute, rolled into five minutes and
// hours, let go after its time, and read as percentiles by agent and
// kind, pressure by hour, and waits.
func TestR10_UsageIsKeptRolledAndRead(t *testing.T) {
	db := factory(t).(db)
	s := newFake()
	ctx := context.Background()
	d, err := Open(ctx, db.url, s.config(1), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Kill()
	now := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour) // the hour before this one
	lead := podusage.Owner{Kind: podusage.KindSession, Agent: "lead", Session: "s1", Task: "t1"}
	dir := podusage.Owner{Kind: podusage.KindSession, Agent: "director", Session: "s2", Task: "t2"}
	stack := podusage.Owner{Kind: podusage.KindSandbox, Object: "Deployment/api", Unknown: podusage.UnknownNoMaker}
	for i := range 20 {
		at := now.Add(time.Duration(i) * time.Minute)
		r := podusage.Record{At: at,
			Nodes: []podusage.NodeSample{{Node: "n", CPU: 4 + float64(i%2), CPUCapacity: 6, Memory: 10 << 30,
				MemoryAvail: 8 << 30, MemoryCapacity: 20 << 30, CPUSome: 0.5, MemorySome: 0.1, MemoryFull: float64(i) / 100,
				IOSome: 0.02, IOFull: 0.01, Pods: 30, Sessions: 6}},
			Pods: []podusage.PodSample{
				{Node: "n", Namespace: "agents", Pod: "lead-1", UID: "u1", Owner: lead, CPU: float64(i) / 10, Memory: uint64(i+1) << 28},
				{Node: "n", Namespace: "agents", Pod: "dir-1", UID: "u2", Owner: dir, CPU: 0.1, Memory: 200 << 20},
				{Node: "n", Namespace: "sandbox", Pod: "api-1", UID: "u3", Owner: stack, CPU: 0.5, Memory: 1 << 30},
			}}
		if err := d.RecordUsage(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// A minute and a five-minute row past their time.
	old := podusage.Record{At: now.Add(-26 * time.Hour), Pods: []podusage.PodSample{{Node: "n", Namespace: "agents", Pod: "x", UID: "old", Owner: lead, Memory: 1}}}
	if err := d.RecordUsage(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO usage_pods (step, at, uid, node, namespace, pod, kind, samples, cpu_sum, cpu_max, mem_sum, mem_max)
		VALUES (300, $1, 'older', 'n', 'agents', 'x', 'session', 1, 0, 0, 1, 1)`, now.Add(-9*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Rolled each minute as a watch does, after a start; and once more
	// over the same time, which makes the same rows.
	var since time.Time
	for at := now.Add(-time.Hour); !at.After(now.Add(2 * time.Hour)); at = at.Add(time.Minute) {
		if err := d.RollUsage(ctx, since, at); err != nil {
			t.Fatal(err)
		}
		since = at
	}
	if err := d.RollUsage(ctx, time.Time{}, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := d.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM usage_pods WHERE step = 300`); n != 12 {
		t.Errorf("five-minute rows: %d, want 12 (three pods, four buckets)", n)
	}
	if n := count(`SELECT count(*) FROM usage_pods WHERE step = 3600`); n != 3 {
		t.Errorf("hourly rows: %d", n)
	}
	if n := count(`SELECT count(*) FROM usage_pods WHERE uid IN ('old', 'older')`); n != 0 {
		t.Errorf("rows past their time are kept: %d", n)
	}
	var samples int
	var memSum float64
	var memMax int64
	if err := d.pool.QueryRow(ctx, `SELECT samples, mem_sum, mem_max FROM usage_pods WHERE step = 3600 AND uid = 'u1'`).
		Scan(&samples, &memSum, &memMax); err != nil {
		t.Fatal(err)
	}
	if samples != 20 || memSum != float64(210<<28) || memMax != 20<<28 {
		t.Errorf("hour of u1: %d samples, sum %.0f, max %d", samples, memSum, memMax)
	}
	var nodeSamples int
	var fullMax, cpuSum float64
	if err := d.pool.QueryRow(ctx, `SELECT samples, mem_full_max, cpu_sum FROM usage_nodes WHERE step = 3600`).
		Scan(&nodeSamples, &fullMax, &cpuSum); err != nil {
		t.Fatal(err)
	}
	if nodeSamples != 20 || f64(fullMax) != 0.19 || cpuSum != 90 {
		t.Errorf("node's hour: %d samples, worst full %.2f, cpu sum %.1f", nodeSamples, fullMax, cpuSum)
	}

	rep, err := d.PodUsage(ctx, now.Add(-time.Hour), now.Add(time.Hour), []string{"kind", "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Step != 60 || len(rep.Rows) != 3 {
		t.Fatalf("report: %+v", rep)
	}
	byAgent := map[string]podusage.PodRow{}
	for _, r := range rep.Rows {
		byAgent[r.Group["agent"]] = r
	}
	l := byAgent["lead"]
	// 0.25 GiB to 5 GiB in steps of 0.25: the median 2.625 GiB, the 95th
	// percentile 4.7625 (interpolated), the max 5.
	if l.Pods != 1 || l.Samples != 20 || f64(l.MemP50/(1<<30)) != 2.625 || f64(l.MemP95/(1<<30)) != 4.763 || l.MemMax != 5<<30 ||
		f64(l.CPUP50) != 0.95 || f64(l.CPUMax) != 1.9 || l.Group["kind"] != "session" {
		t.Errorf("lead: %+v", l)
	}
	if u := byAgent[""]; u.Unknown != podusage.UnknownNoMaker || u.Group["kind"] != "sandbox" || u.MemMax != 1<<30 {
		t.Errorf("the sandbox's: %+v", u)
	}
	if byAgent["director"].Unknown != "" {
		t.Errorf("director: %+v", byAgent["director"])
	}
	if _, err := d.PodUsage(ctx, now, now, []string{"kind; DROP TABLE tasks"}); err == nil {
		t.Error("a grouping that is no column")
	}

	pr, err := d.Pressure(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Rows) != 1 {
		t.Fatalf("pressure: %+v", pr)
	}
	h := pr.Rows[0]
	if !h.Hour.Equal(now) || h.Samples != 20 || h.CPU != 4.5 || h.CPUMax != 5 || h.CPUSome != 0.5 || f64(h.MemoryFull) != 0.095 ||
		f64(h.MemoryFullMax) != 0.19 || h.Pods != 30 || h.Sessions != 6 || h.MemoryCapacity != 20<<30 || h.MemoryAvailMin != 8<<30 {
		t.Errorf("hour: %+v", h)
	}

	// Waits: starts of pods and their scheduling, an unscheduled pod,
	// slots.
	st := []podusage.Start{
		{UID: "p1", Namespace: "agents", Pod: "a", Owner: lead, Created: now, Scheduled: now.Add(2 * time.Second)},
		{UID: "p2", Namespace: "agents", Pod: "b", Owner: lead, Created: now, Scheduled: now.Add(4 * time.Second)},
		{UID: "p3", Namespace: "agents", Pod: "c", Owner: dir, Created: now, Reason: "Unschedulable", Message: "0/1 nodes are available: 1 Insufficient memory."},
	}
	if err := d.RecordUsage(ctx, podusage.Record{At: now, Starts: st}); err != nil {
		t.Fatal(err)
	}
	st[2].Scheduled, st[2].Reason, st[2].Message = now.Add(3*time.Minute), "", ""
	st[0].Scheduled = now.Add(time.Hour) // recorded once scheduled: not changed
	if err := d.RecordUsage(ctx, podusage.Record{At: now, Starts: st[:1]}); err != nil {
		t.Fatal(err)
	}
	u := podusage.Unscheduled{Namespace: "agents", Pod: "c", UID: "p3", Owner: dir, Created: now, Reason: "Unschedulable", At: now.Add(time.Minute)}
	b, _ := json.Marshal(u)
	emit(t, d, dispatch.Event{ID: "pod.unscheduled/p3", Type: podusage.TypeUnscheduled, Source: podusage.Source, Subject: "agents/c",
		Time: now.Add(time.Minute), Data: b})
	w, err := d.Waits(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Scheduling) != 1 || w.Scheduling[0].Of != "session" || w.Scheduling[0].N != 2 || w.Scheduling[0].P50 != 3 || w.Scheduling[0].Max != 4 || w.NotYet != 1 {
		t.Errorf("scheduling: %+v, not yet %d", w.Scheduling, w.NotYet)
	}
	if len(w.Unscheduled) != 1 || w.Unscheduled[0].Pod != "c" || !w.Unscheduled[0].Scheduled.IsZero() {
		t.Errorf("unscheduled: %+v", w.Unscheduled)
	}
	if err := d.RecordUsage(ctx, podusage.Record{At: now, Starts: st[2:]}); err != nil {
		t.Fatal(err)
	}
	// A slot given at once has no waited_ms (slots.Record's omitempty):
	// a wait of 0, not left out of the percentiles.
	for i, ms := range []int{0, 0, 1000, 30000} {
		data := map[string]any{"agent": "lead", "what": "pnpm run build", "waited_ms": ms}
		if ms == 0 {
			delete(data, "waited_ms")
		}
		b, _ := json.Marshal(data)
		emit(t, d, dispatch.Event{ID: "slot-" + string(rune('a'+i)), Type: "slot.taken", Source: "test", Time: now.Add(time.Minute), Data: b})
	}
	// One given in mode record (ADR new-build-slots) waited for nothing,
	// as it would not in mode on: not a wait at all.
	emit(t, d, dispatch.Event{ID: "slot-record", Type: "slot.taken", Source: "test", Time: now.Add(time.Minute),
		Data: []byte(`{"agent":"lead","what":"go test ./...","mode":"record","running":3}`)})
	emit(t, d, dispatch.Event{ID: "slot-left", Type: "slot.left", Source: "test", Time: now.Add(time.Minute), Data: []byte(`{}`)})
	// Waits for room, as the runner records them on a session's start or
	// wake; one that says nothing of it (a compaction, an older build) is
	// not counted.
	for i, detail := range []string{
		`{"job":"j","lifecycle":"start","agent":"director","room_ms":1500000}`,
		`{"job":"j","lifecycle":"wake","agent":"director","room_ms":0}`,
		`{"job":"j","lifecycle":"wake","agent":"director","room_ms":200}`,
		`{"job":"j","lifecycle":"wake","agent":"lead","room_ms":60000}`,
		`{"job":"j","lifecycle":"compact"}`,
	} {
		emit(t, d, dispatch.Event{ID: "starting-" + string(rune('a'+i)), Type: records.SessionPrefix + "starting", Source: "test",
			Subject: "s" + string(rune('a'+i)), Time: now.Add(time.Minute), Data: []byte(`{"task":"t","detail":` + detail + `}`)})
	}
	w, err = d.Waits(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Unscheduled) != 1 || !w.Unscheduled[0].Scheduled.Equal(now.Add(3*time.Minute)) || w.NotYet != 0 {
		t.Errorf("unscheduled, then scheduled: %+v", w.Unscheduled)
	}
	if len(w.Scheduling) != 1 || w.Scheduling[0].N != 3 || w.Scheduling[0].Max != 180 {
		t.Errorf("scheduling: %+v", w.Scheduling)
	}
	if len(w.Room) == 2 {
		w.Room[0].P50, w.Room[0].P95 = f64(w.Room[0].P50), f64(w.Room[0].P95)
	}
	if len(w.Room) != 2 || w.Room[0] != (podusage.RoomRow{Agent: "director", N: 3, Waited: 1, P50: 0.2, P95: 1350.02, Max: 1500}) ||
		w.Room[1] != (podusage.RoomRow{Agent: "lead", N: 1, Waited: 1, P50: 60, P95: 60, Max: 60}) {
		t.Errorf("room: %+v", w.Room)
	}
	if len(w.Slots) != 1 || w.Slots[0].N != 4 || w.Slots[0].P50 != 0.5 || w.Slots[0].Max != 30 || w.SlotsLeft != 1 || w.SlotsTaken != 4 {
		t.Errorf("slots: %+v, left %d", w.Slots, w.SlotsLeft)
	}
}
