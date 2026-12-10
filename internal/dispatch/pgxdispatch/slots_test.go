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
	if err := s.Give(ctx, slots.Holder{Agent: "lead", Pod: fmt.Sprintf("p%d", held[0])}, answers[held[0]].ID, &exit); err != nil {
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
	keep()
	time.Sleep(time.Second)
	keep()
	time.Sleep(time.Second)
	keep()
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
