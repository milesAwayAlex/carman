package disk

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// clock is a watch's time, moved by the test.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func lows(t *testing.T, log *fakeLog) []Low {
	t.Helper()
	var out []Low
	for _, e := range log.of(TypeLow) {
		var d Low
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func heldAfter(t *testing.T, log *fakeLog) []Held {
	t.Helper()
	var out []Held
	for _, e := range log.of(TypeHeldAfter) {
		var h Held
		if err := json.Unmarshal(e.Data, &h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	return out
}

// TestR10_TheFirstLineIsToldOnlyAfterAnHourUnderIt (ADR 0124): a line
// that is not the last is told only once free space has stayed under it
// for After, with when it fell under; one that came back above the line
// within After is recorded withheld, with the lowest it read and why,
// and a fall after that waits afresh; the last line is told at once, and
// the line that waited goes with it.
func TestR10_TheFirstLineIsToldOnlyAfterAnHourUnderIt(t *testing.T) {
	ctx := context.Background()
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{}}
	c := &clock{time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)}
	w := &Watch{Log: log, Reader: r, Below: []uint64{28 * gib, 15 * gib}, After: time.Hour, Now: c.now}
	t0 := c.t
	type step struct {
		at   time.Duration // from t0
		free uint64
		lows int // node.disk.low so far
	}
	run := func(steps []step) {
		t.Helper()
		for i, s := range steps {
			c.t = t0.Add(s.at)
			r.free["n1"] = s.free
			if err := w.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if n := len(log.of(TypeLow)); n != s.lows {
				t.Fatalf("step %d (%v, %d GiB): %d node.disk.low, want %d", i, s.at, s.free/gib, n, s.lows)
			}
		}
	}
	// Under 28Gi at 18:05, lowest 26 at 18:15, back above at 18:30
	// (the kubelet collected images): recorded withheld, not told.
	run([]step{{0, 40 * gib, 0}, {5 * time.Minute, 27 * gib, 0}, {15 * time.Minute, 26 * gib, 0}, {25 * time.Minute, 27 * gib, 0}, {30 * time.Minute, 29 * gib, 1}})
	d := lows(t, log)[0]
	if d.Withheld == "" || d.Line != 1 || d.Free != 26*gib || d.Back != 29*gib || !d.Since.Equal(t0.Add(5*time.Minute)) || d.After != "1h0m0s" {
		t.Fatalf("the crossing withheld: %+v", d)
	}
	if len(log.of(TypeRecovered)) != 0 {
		t.Errorf("a line never told recovered")
	}
	// Under again at 18:35, and still at 19:30: told at 19:35, an hour
	// after it fell, with its figures then.
	run([]step{{35 * time.Minute, 27 * gib, 1}, {90 * time.Minute, 20 * gib, 1}, {95 * time.Minute, 21 * gib, 2}, {100 * time.Minute, 22 * gib, 2}})
	d = lows(t, log)[1]
	if d.Withheld != "" || d.Line != 1 || d.Last || d.Free != 21*gib || !d.Since.Equal(t0.Add(35*time.Minute)) || !d.At.Equal(t0.Add(95*time.Minute)) {
		t.Fatalf("the crossing told after the hour: %+v", d)
	}
	// Told: once, until it came back above the line by its margin.
	run([]step{{105 * time.Minute, 31 * gib, 2}, {110 * time.Minute, 27 * gib, 2}})
	if len(log.of(TypeRecovered)) != 1 {
		t.Errorf("recovered %d times, want once", len(log.of(TypeRecovered)))
	}
	// Waiting under the first line, it falls under the last: told at
	// once, for the last; the first is not told after the hour.
	run([]step{{120 * time.Minute, 14 * gib, 3}, {200 * time.Minute, 14 * gib, 3}})
	if d = lows(t, log)[2]; d.Line != 2 || !d.Last || !d.Since.IsZero() || d.Withheld != "" {
		t.Fatalf("the last line: %+v", d)
	}
	// Straight past both lines: at once, one event.
	run([]step{{210 * time.Minute, 40 * gib, 3}, {215 * time.Minute, 10 * gib, 4}})
	if d = lows(t, log)[3]; d.Line != 2 {
		t.Fatalf("past both lines: %+v", d)
	}
}

// TestR10_AWaitOutlivesARestartAndAPartialReading (ADR 0124): the wait
// is kept in the mark, so a restarted watch tells the line when the hour
// that began before it is out; a reading that lacks a filesystem does
// not end the wait, even above the line; with After zero the line is
// told at once, as before.
func TestR10_AWaitOutlivesARestartAndAPartialReading(t *testing.T) {
	ctx := context.Background()
	log := &fakeLog{}
	r := &inodeReader{free: 20 * gib}
	c := &clock{time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)}
	t0 := c.t
	lines := []uint64{25 * gib, 15 * gib}
	if err := (&Watch{Log: log, Reader: r, Below: lines, After: time.Hour, Now: c.now}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	c.t, r.free, r.part = t0.Add(20*time.Minute), 26*gib, true
	w := &Watch{Log: log, Reader: r, Below: lines, After: time.Hour, Now: c.now}
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeLow)); n != 0 {
		t.Fatalf("a partial reading above the line: %d node.disk.low", n)
	}
	c.t, r.free, r.part = t0.Add(time.Hour), 21*gib, false
	if err := (&Watch{Log: log, Reader: r, Below: lines, After: time.Hour, Now: c.now}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	ls := lows(t, log)
	if len(ls) != 1 || ls[0].Withheld != "" || !ls[0].Since.Equal(t0) {
		t.Fatalf("after the restart: %+v", ls)
	}

	log = &fakeLog{}
	if err := (&Watch{Log: log, Reader: r, Below: lines, Now: c.now}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if ls := lows(t, log); len(ls) != 1 || !ls[0].Since.IsZero() {
		t.Fatalf("with After zero: %+v", ls)
	}
}

// TestR10_TheHoldIsToldAfterAnHourToo (ADR new-disk-line-after-hour): a
// hold that begins with no crossing told acts at once, and is told with
// the crossing told after the hour, or on its own once it has held that
// long; one that ends sooner is recorded withheld; one whose disk falls
// under the last line meanwhile is told with that crossing.
func TestR10_TheHoldIsToldAfterAnHourToo(t *testing.T) {
	ctx := context.Background()
	c := &clock{time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)}
	t0 := c.t
	lines := []uint64{25 * gib, 15 * gib}
	pass := func(w *Watch, at time.Duration, free uint64) {
		t.Helper()
		c.t = t0.Add(at)
		w.Reader.(*inodeReader).free = free
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Held at the first line: at once, its notice waiting; told with the
	// crossing an hour on.
	log := &fakeLog{}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: &inodeReader{}, Below: lines, AdmitBelow: 25 * gib, After: time.Hour, Gate: gate, Now: c.now}
	pass(w, 0, 24*gib)
	if _, ok := gate.Held(); !ok {
		t.Fatal("the hold waits to act")
	}
	if h := held(t, log, 0); !h.Waiting || h.Low != "" || len(log.of(TypeLow)) != 0 {
		t.Fatalf("the hold at once: %+v", h)
	}
	pass(w, 30*time.Minute, 23*gib)
	if len(log.of(TypeHeldAfter)) != 0 {
		t.Fatal("told within the hour")
	}
	pass(w, time.Hour, 23*gib)
	ls, ha := lows(t, log), heldAfter(t, log)
	if len(ls) != 1 || !ls[0].Holds || len(ha) != 1 || ha[0].Low != log.of(TypeLow)[0].ID || ha[0].Waiting || ha[0].Now != 23*gib {
		t.Fatalf("an hour on: %+v; %+v", ls, ha)
	}
	pass(w, 2*time.Hour, 23*gib)
	if len(log.of(TypeHeldAfter)) != 1 {
		t.Fatal("told twice")
	}

	// Held, and released within the hour: recorded withheld, as is the
	// crossing.
	log = &fakeLog{}
	w = &Watch{Log: log, Reader: &inodeReader{}, Below: lines, AdmitBelow: 25 * gib, After: time.Hour, Now: c.now}
	pass(w, 0, 24*gib)
	pass(w, 25*time.Minute, 28*gib)
	ls, ha = lows(t, log), heldAfter(t, log)
	if len(ls) != 1 || ls[0].Withheld == "" || len(ha) != 1 || ha[0].Withheld == "" || len(log.of(TypeReleased)) != 1 {
		t.Fatalf("released within the hour: %+v; %+v", ls, ha)
	}

	// Held at a line that is none of the watch's: told on its own after
	// the hour.
	log = &fakeLog{}
	w = &Watch{Log: log, Reader: &inodeReader{}, Below: lines, AdmitBelow: 30 * gib, After: time.Hour, Now: c.now}
	pass(w, 0, 28*gib)
	pass(w, time.Hour, 27*gib)
	if ha = heldAfter(t, log); len(ha) != 1 || ha[0].Low != "" || ha[0].Withheld != "" || ha[0].Now != 27*gib || len(log.of(TypeLow)) != 0 {
		t.Fatalf("a hold on its own: %+v", ha)
	}

	// Held, waiting, and under the last line within the hour: told with
	// that crossing, at once.
	log = &fakeLog{}
	w = &Watch{Log: log, Reader: &inodeReader{}, Below: lines, AdmitBelow: 25 * gib, After: time.Hour, Now: c.now}
	pass(w, 0, 24*gib)
	pass(w, 10*time.Minute, 14*gib)
	ls, ha = lows(t, log), heldAfter(t, log)
	if len(ls) != 1 || !ls[0].Last || !ls[0].Holds || len(ha) != 1 || ha[0].Low != log.of(TypeLow)[0].ID {
		t.Fatalf("the last line within the hour: %+v; %+v", ls, ha)
	}
}

// TestR10_AWaitingLineThatBecomesTheLastIsToldAtOnce (ADR 0124): the
// lines changed in the values while one waits, so that it is now the
// last, tell it at the next reading under it; a crossing withheld has an
// ID of its own, so a crossing told later at the same count is kept.
func TestR10_AWaitingLineThatBecomesTheLastIsToldAtOnce(t *testing.T) {
	ctx := context.Background()
	log := &fakeLog{}
	r := &inodeReader{free: 24 * gib}
	c := &clock{time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)}
	if err := (&Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, After: time.Hour, Now: c.now}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(5 * time.Minute)
	if err := (&Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, After: time.Hour, Now: c.now}).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if ls := lows(t, log); len(ls) != 1 || !ls[0].Last || ls[0].Withheld != "" {
		t.Fatalf("the waiting line, now the last: %+v", ls)
	}

	// Withheld, its mark lost (the pass stopped before it), then under
	// the line again for the hour: both are kept.
	log = &fakeLog{}
	lines := []uint64{25 * gib, 15 * gib}
	w := &Watch{Log: log, Reader: r, Below: lines, After: time.Hour, Now: c.now}
	r.free = 24 * gib
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	mark := log.mark
	c.t, r.free = c.t.Add(10*time.Minute), 26*gib
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	log.mark = mark
	c.t, r.free = c.t.Add(time.Hour), 24*gib
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	ls := lows(t, log)
	if len(ls) != 2 || ls[0].Withheld == "" || ls[1].Withheld != "" {
		t.Fatalf("withheld, then told: %+v", ls)
	}
}
