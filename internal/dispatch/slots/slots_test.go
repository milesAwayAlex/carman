package slots

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"carman/internal/dispatch"
)

// clock is a test's time, moved by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func pod(name string) Holder         { return Holder{Agent: "lead", Pod: name, PodUID: name + "-uid"} }
func ask(what string) Ask            { return Ask{What: what} }
func again(id string) Ask            { return Ask{ID: id} }
func exit(n int) *int                { return &n }
func newService(slots int) (*Service, *Memory, *clock) {
	c := &clock{t: time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)}
	m := NewMemory()
	m.Now = c.now
	return &Service{Store: m, Config: Config{Slots: slots, Lease: 45 * time.Second, MaxHold: 2 * time.Hour}}, m, c
}

func take(t *testing.T, s *Service, h Holder, a Ask) Answer {
	t.Helper()
	ans, err := s.Take(context.Background(), h, a)
	if err != nil {
		t.Fatalf("take %+v for %s: %v", a, h.Pod, err)
	}
	return ans
}

func types(m *Memory) []string {
	var ts []string
	for _, e := range m.Events() {
		ts = append(ts, e.Type)
	}
	return ts
}

func data(t *testing.T, e dispatch.Event) Record {
	t.Helper()
	var r Record
	if err := json.Unmarshal(e.Data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestR6_SlotsAreTwoAndTheThirdWaitsItsTurn: two heavy commands hold the
// node's two slots, the third waits, and is given the first slot freed;
// a fourth that asked later waits behind it.
func TestR6_SlotsAreTwoAndTheThirdWaitsItsTurn(t *testing.T) {
	s, m, c := newService(2)
	a := take(t, s, pod("a"), ask("pnpm run build"))
	b := take(t, s, pod("b"), ask("go test ./..."))
	if a.State != Held || b.State != Held {
		t.Fatalf("the first two wait: %+v %+v", a, b)
	}
	c.add(time.Second)
	w := take(t, s, pod("c"), ask("tsc"))
	c.add(time.Second)
	w2 := take(t, s, pod("d"), ask("vitest run"))
	if w.State != Waiting || w.Ahead != 0 || len(w.Holding) != 2 || w2.State != Waiting || w2.Ahead != 1 {
		t.Fatalf("the third and fourth are not waiting in order: %+v %+v", w, w2)
	}
	if w.AgainMS != Poll.Milliseconds() || a.AgainMS != (15*time.Second).Milliseconds() {
		t.Fatalf("again: waiter %d, holder %d", w.AgainMS, a.AgainMS)
	}
	// The fourth asks again first: it is still behind the third.
	if got := take(t, s, pod("d"), again(w2.ID)); got.State != Waiting || got.Ahead != 1 {
		t.Fatalf("the fourth went past the third: %+v", got)
	}
	c.add(10 * time.Second)
	if err := s.Give(context.Background(), pod("a"), a.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("c"), again(w.ID)); got.State != Held {
		t.Fatalf("the third was not given the freed slot: %+v", got)
	}
	if got := take(t, s, pod("d"), again(w2.ID)); got.State != Waiting || got.Ahead != 0 {
		t.Fatalf("the fourth: %+v", got)
	}
	var taken []Record
	for _, e := range m.Events() {
		if e.Type == TypeTaken {
			taken = append(taken, data(t, e))
		}
	}
	if len(taken) != 3 || taken[2].What != "tsc" || taken[2].WaitedMS != 11_000 || taken[2].Pod != "c" || taken[0].WaitedMS != 0 {
		t.Fatalf("the grants recorded: %+v", taken)
	}
	given := m.Events()[2]
	if r := data(t, given); given.Type != TypeGiven || r.HeldMS != 12_000 || r.Exit == nil || *r.Exit != 0 || r.What != "pnpm run build" {
		t.Fatalf("the give recorded: %s %+v", given.Type, r)
	}
}

// TestR6_ADeadPodsSlotIsFreedWithinTheLease: a holder that stops renewing
// (its pod killed) loses its slot when its lease runs out, recorded as
// lapsed, and the waiter is given it; a holder that renews keeps it.
func TestR6_ADeadPodsSlotIsFreedWithinTheLease(t *testing.T) {
	s, m, c := newService(1)
	dead := take(t, s, pod("dead"), ask("pnpm run typecheck"))
	w := take(t, s, pod("w"), ask("pnpm run lint"))
	for range 2 {
		c.add(20 * time.Second)
		if got := take(t, s, pod("w"), again(w.ID)); got.State != Waiting {
			t.Fatalf("the slot was freed before the lease ran out: %+v", got)
		}
	}
	c.add(6 * time.Second) // 46s since the dead holder last renewed
	if got := take(t, s, pod("w"), again(w.ID)); got.State != Held {
		t.Fatalf("the dead pod's slot was not freed: %+v", got)
	}
	ev := m.Events()
	lapsed := ev[len(ev)-2]
	if r := data(t, lapsed); lapsed.Type != TypeLapsed || lapsed.Subject != dead.ID || r.State != Held || r.HeldMS != 46_000 || r.Why == "" {
		t.Fatalf("the lapse recorded: %s %+v", lapsed.Type, r)
	}
	if _, err := s.Take(context.Background(), pod("dead"), again(dead.ID)); !errors.Is(err, ErrLost) {
		t.Fatalf("the lapsed lease renewed: %v", err)
	}
	// The new holder renews every 15s and keeps its slot.
	for range 10 {
		c.add(15 * time.Second)
		if got := take(t, s, pod("w"), again(w.ID)); got.State != Held {
			t.Fatalf("a renewed lease lost its slot: %+v", got)
		}
	}
	// A waiter that stops asking is let go of as well.
	gone := take(t, s, pod("gone"), ask("tsc"))
	c.add(20 * time.Second)
	take(t, s, pod("w"), again(w.ID))
	c.add(26 * time.Second)
	take(t, s, pod("w"), again(w.ID))
	if _, err := s.Take(context.Background(), pod("gone"), again(gone.ID)); !errors.Is(err, ErrLost) {
		t.Fatalf("a waiter that stopped asking is still in line: %v", err)
	}
}

// TestR6_ASlotIsNotHeldPastTheLongestHold: a command that holds its slot
// past maxHold (a watcher, a hung test) loses it, recorded.
func TestR6_ASlotIsNotHeldPastTheLongestHold(t *testing.T) {
	s, m, c := newService(1)
	h := take(t, s, pod("a"), ask("jest"))
	for c.t.Before(time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)) {
		c.add(15 * time.Second)
		if _, err := s.Take(context.Background(), pod("a"), again(h.ID)); err != nil {
			break
		}
	}
	if _, err := s.Take(context.Background(), pod("a"), again(h.ID)); !errors.Is(err, ErrLost) {
		t.Fatalf("held past the longest hold: %v", err)
	}
	ev := m.Events()
	if r := data(t, ev[len(ev)-1]); ev[len(ev)-1].Type != TypeLapsed || r.HeldMS != (2*time.Hour).Milliseconds() {
		t.Fatalf("not recorded: %s %+v", ev[len(ev)-1].Type, r)
	}
}

// TestR6_SlotsAreCountedPerNode: a node's slots are its own.
func TestR6_SlotsAreCountedPerNode(t *testing.T) {
	s, _, _ := newService(1)
	a := take(t, s, pod("a"), Ask{What: "tsc", Node: "one"})
	b := take(t, s, pod("b"), Ask{What: "tsc", Node: "two"})
	w := take(t, s, pod("c"), Ask{What: "tsc", Node: "one"})
	if a.State != Held || b.State != Held || w.State != Waiting || len(w.Holding) != 1 || w.Holding[0].Pod != "a" {
		t.Fatalf("%+v %+v %+v", a, b, w)
	}
}

// TestR6_OnlyTheHoldersPodGivesOrRenewsItsLease: another pod cannot give
// or renew a lease; only an agent's pod, known by its own token, takes
// one; a give of a lease that is no more is not an error; a waiter that
// gives up is recorded as having left.
func TestR6_OnlyTheHoldersPodGivesOrRenewsItsLease(t *testing.T) {
	s, m, _ := newService(1)
	a := take(t, s, pod("a"), ask("tsc"))
	if err := s.Give(context.Background(), pod("b"), a.ID, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another pod gave it: %v", err)
	}
	if _, err := s.Take(context.Background(), pod("b"), again(a.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another pod renewed it: %v", err)
	}
	if _, err := s.Take(context.Background(), Holder{Agent: "lead"}, ask("tsc")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a caller with no pod took one: %v", err)
	}
	if _, err := s.Take(context.Background(), pod("b"), Ask{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a slot for nothing: %v", err)
	}
	w := take(t, s, pod("b"), ask("go build ./..."))
	if err := s.Give(context.Background(), pod("b"), w.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Give(context.Background(), pod("b"), w.ID, nil); err != nil {
		t.Fatalf("a second give: %v", err)
	}
	if got := types(m); len(got) != 2 || got[1] != TypeLeft {
		t.Fatalf("events: %v", got)
	}
}

// TestR10_SlotsAreShownWithWhoHoldsThemAndForWhat: the view lists every
// live lease with its agent, pod, session and command, and not one that
// has lapsed; no slots configured is said as not found.
func TestR10_SlotsAreShownWithWhoHoldsThemAndForWhat(t *testing.T) {
	s, _, c := newService(1)
	take(t, s, Holder{Agent: "lead", Pod: "p1", PodUID: "u", Session: "s-1"}, Ask{What: "pnpm run build\x07", Session: "ignored"})
	take(t, s, Holder{Agent: "desk", Pod: "desk-0"}, Ask{What: "tsc", Session: "from-shell"})
	v, err := s.View(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.Slots != 1 || len(v.Leases) != 2 || v.Leases[0].State != Held || v.Leases[0].Session != "s-1" || v.Leases[0].What != "pnpm run build" ||
		v.Leases[0].PodUID != "" || v.Leases[1].State != Waiting || v.Leases[1].Session != "from-shell" {
		t.Fatalf("view: %+v", v)
	}
	c.add(time.Minute)
	if v, _ := s.View(context.Background()); len(v.Leases) != 0 {
		t.Fatalf("lapsed leases shown: %+v", v.Leases)
	}
	off := &Service{Store: NewMemory()}
	if _, err := off.View(context.Background()); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("no slots: %v", err)
	}
	if _, err := off.Take(context.Background(), pod("a"), ask("tsc")); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("no slots: %v", err)
	}
}

// TestR10_ACommandRunWithoutASlotIsRecorded: the wrapper's word that a
// heavy command ran unslotted (the dispatcher did not answer) is kept.
func TestR10_ACommandRunWithoutASlotIsRecorded(t *testing.T) {
	s, m, _ := newService(2)
	if err := s.Unslotted(context.Background(), pod("a"), Unslotted{What: "tsc", Why: "the dispatcher did not answer for 30s", RanMS: 5000}); err != nil {
		t.Fatal(err)
	}
	ev := m.Events()
	if r := data(t, ev[0]); len(ev) != 1 || ev[0].Type != TypeUnslotted || r.What != "tsc" || r.RanMS != 5000 || r.Pod != "a" {
		t.Fatalf("%+v", ev)
	}
}
