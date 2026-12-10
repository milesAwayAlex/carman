package pgxdispatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/slots"
)

func slotService(t *testing.T, n int, lease time.Duration) (*slots.Service, *Dispatcher) {
	t.Helper()
	d := factory(t).(db)
	inst, err := OpenWith(context.Background(), d.url, newFake().config(1), "b1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inst.Kill)
	return &slots.Service{Store: inst.Slots(), Config: slots.Config{Slots: n, Lease: lease}}, inst
}

// TestR6_BuildSlotsOnPostgres: many pods asking at once are given no more
// slots than there are; a holder that stops renewing loses its slot when
// its lease runs out, to the waiter first in line; every grant, give and
// lapse is in the log.
func TestR6_BuildSlotsOnPostgres(t *testing.T) {
	s, d := slotService(t, 2, 1500*time.Millisecond)
	ctx := context.Background()
	answers := make([]slots.Answer, 6)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Go(func() {
			a, err := s.Take(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", i)}, slots.Ask{What: "pnpm run build"})
			if err != nil {
				t.Error(err)
			}
			answers[i] = a
		})
	}
	wg.Wait()
	var held, waiting []int
	for i, a := range answers {
		if a.State == slots.Held {
			held = append(held, i)
		} else {
			waiting = append(waiting, i)
		}
	}
	if len(held) != 2 || len(waiting) != 4 {
		t.Fatalf("held %v, waiting %v", held, waiting)
	}
	v, err := s.View(ctx)
	if err != nil || len(v.Leases) != 6 || v.Leases[0].State != slots.Held {
		t.Fatalf("view: %v %+v", err, v)
	}
	// The first holder gives its slot back; the second stops renewing.
	exit := 2
	if err := s.Give(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", held[0])}, answers[held[0]].ID, slots.Giving{Exit: &exit}); err != nil {
		t.Fatal(err)
	}
	first := v.Leases[2] // the first in line
	keep := func() {
		for _, i := range waiting {
			if _, err := s.Take(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", i)}, slots.Ask{ID: answers[i].ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The waiters ask again as they do, often enough for the dispatcher
	// to know itself heard from: the silent holder's lease runs out.
	for end := time.Now().Add(2500 * time.Millisecond); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		keep()
	}
	v, _ = s.View(ctx)
	holders := map[string]bool{}
	for _, l := range v.Leases {
		if l.State == slots.Held {
			holders[l.Pod] = true
		}
	}
	if len(v.Leases) != 4 || len(holders) != 2 || !holders[first.Pod] {
		t.Fatalf("after a give and a lapse: %+v", v.Leases)
	}
	if _, err := s.Take(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", held[1])}, slots.Ask{ID: answers[held[1]].ID}); !errors.Is(err, slots.ErrLost) {
		t.Fatalf("the lapsed lease: %v", err)
	}
	counts := map[string]int{}
	for _, typ := range []string{slots.TypeTaken, slots.TypeGiven, slots.TypeLapsed} {
		rs, err := d.EventsOf(ctx, 0, typ, 100)
		if err != nil {
			t.Fatal(err)
		}
		counts[typ] = len(rs)
	}
	if counts[slots.TypeTaken] != 4 || counts[slots.TypeGiven] != 1 || counts[slots.TypeLapsed] != 1 {
		t.Fatalf("events: %v", counts)
	}
}

// TestR6_BuildSlotRenewalsTakeNoWriteLockOnPostgres: with two holders and
// eight waiters, a waiter's asking again and a holder's renewal are one
// write of their own row: they go through while another transaction
// holds the dispatcher's write lock (meta), which a new ask waits for.
// It measures them, and says the write rate.
func TestR6_BuildSlotRenewalsTakeNoWriteLockOnPostgres(t *testing.T) {
	s, d := slotService(t, 2, 90*time.Second)
	ctx := context.Background()
	ids := make([]string, 10)
	for i := range ids {
		a, err := s.Take(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", i)}, slots.Ask{What: "go test ./..."})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = a.ID
	}
	renew := func(i int) (slots.Answer, error) {
		c, done := context.WithTimeout(ctx, 3*time.Second)
		defer done()
		return s.Take(c, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", i)}, slots.Ask{ID: ids[i]})
	}
	locked, light := s.Locked.Load(), s.Light.Load()
	const rounds = 20
	start := time.Now()
	for range rounds {
		for i := range ids {
			a, err := renew(i)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{true: slots.Held, false: slots.Waiting}[i < 2]; a.State != want {
				t.Fatalf("p%d: %+v", i, a)
			}
		}
	}
	each := time.Since(start) / (rounds * 10)
	if n := s.Locked.Load() - locked; n != 0 {
		t.Fatalf("%d renewals took the write lock", n)
	}
	if n := s.Light.Load() - light; n != rounds*10 {
		t.Fatalf("%d light renewals, want %d", n, rounds*10)
	}
	// With the write lock held by another transaction, renewals go on.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM meta FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	for i := range ids {
		if _, err := renew(i); err != nil {
			t.Fatalf("a renewal waited for the write lock: %v", err)
		}
	}
	c, done := context.WithTimeout(ctx, 300*time.Millisecond)
	_, err = s.Take(c, slots.Holder{Agent: "lead", Pod: "p-new"}, slots.Ask{What: "tsc"})
	done()
	if err == nil {
		t.Fatal("a new ask did not wait for the write lock (is the test holding it?)")
	}
	tx.Rollback(ctx)
	// The rate: waiters ask every slots.Poll, holders renew every
	// Config.Renew(); each is one row's UPDATE and one read, none under
	// the lock; before, each was a transaction under it.
	perSecond := 8/slots.Poll.Seconds() + 2/s.Config.Renew().Seconds()
	t.Logf("2 holders and 8 waiters: %.1f renewals/s, each one row's UPDATE and one read (%s each here), 0/s under the write lock; "+
		"a lock-taking transaction only to ask, give, grant or let go", perSecond, each.Round(10*time.Microsecond))
}

// TestR6_BuildSlotsModeAndSummaryOnPostgres: the owner's mode is kept in
// the database and read at the next ask; a renewal's time is read back
// as written; the day's summary is read from the log.
func TestR6_BuildSlotsModeAndSummaryOnPostgres(t *testing.T) {
	s, d := slotService(t, 1, 90*time.Second)
	ctx := context.Background()
	if err := s.SetMode(ctx, slots.ModeRecord, "owner"); err != nil {
		t.Fatal(err)
	}
	if m, err := d.Slots().Mode(ctx); err != nil || m != slots.ModeRecord {
		t.Fatalf("mode %q %v", m, err)
	}
	h := slots.Holder{Agent: "lead", Pod: "p"}
	a, err := s.Take(ctx, h, slots.Ask{What: "tsc"})
	if err != nil || a.State != slots.Held || a.Mode != slots.ModeRecord {
		t.Fatalf("%+v %v", a, err)
	}
	ls, now, touched, err := d.Slots().Touch(ctx, a.ID, "p", time.Minute)
	if err != nil || !touched || len(ls) != 1 || !ls[0].Renewed.Equal(now) || !ls[0].Expires.Equal(now.Add(time.Minute)) {
		t.Fatalf("touched %v %v: %+v at %s", touched, err, ls, now)
	}
	if _, _, touched, _ := d.Slots().Touch(ctx, a.ID, "another", time.Minute); touched {
		t.Fatal("another pod's renewal")
	}
	exit := 0
	if err := s.Give(ctx, h, a.ID, slots.Giving{Exit: &exit}); err != nil {
		t.Fatal(err)
	}
	days, err := s.Summary(ctx, 1)
	if err != nil || len(days) != 1 || days[0].Runs != 1 || days[0].Recorded != 1 {
		t.Fatalf("%+v %v", days, err)
	}
	if err := s.SetMode(ctx, "", "owner"); err != nil {
		t.Fatal(err)
	}
	if m, err := d.Slots().Mode(ctx); err != nil || m != "" {
		t.Fatalf("mode %q %v", m, err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'slot.mode'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("slot.mode recorded %d %v", n, err)
	}
}
