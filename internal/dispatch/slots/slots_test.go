package slots

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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
func exit(n int) Giving              { return Giving{Exit: &n} }
func newService(slots int) (*Service, *Memory, *clock) {
	c := &clock{t: time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)}
	m := NewMemory()
	m.Now = c.now
	return &Service{Store: m, Config: Config{Slots: slots, Lease: 90 * time.Second, MaxHold: 2 * time.Hour}}, m, c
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

// poll moves the clock on by d, a waiter's poll at a time, each of the
// waiters asking again at each step; it returns their last answers.
func poll(t *testing.T, s *Service, c *clock, d time.Duration, waiters map[string]string) map[string]Answer {
	t.Helper()
	got := map[string]Answer{}
	for end := c.t.Add(d); c.t.Before(end); {
		c.add(min(Poll, end.Sub(c.t)))
		for p, id := range waiters {
			got[p] = take(t, s, pod(p), again(id))
		}
	}
	return got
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
	poll(t, s, c, 9*time.Second, map[string]string{"c": w.ID, "d": w2.ID})
	c.add(time.Second)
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
// lapsed, and the waiter is given it; a holder that renews keeps it; a
// waiter that stops asking leaves the line.
func TestR6_ADeadPodsSlotIsFreedWithinTheLease(t *testing.T) {
	s, m, c := newService(1)
	dead := take(t, s, pod("dead"), ask("pnpm run typecheck"))
	w := take(t, s, pod("w"), ask("pnpm run lint"))
	if got := poll(t, s, c, 87*time.Second, map[string]string{"w": w.ID}); got["w"].State != Waiting {
		t.Fatalf("the slot was freed before the lease ran out: %+v", got)
	}
	if got := poll(t, s, c, 3*time.Second, map[string]string{"w": w.ID}); got["w"].State != Held {
		t.Fatalf("the dead pod's slot was not freed: %+v", got)
	}
	ev := m.Events()
	lapsed := ev[len(ev)-2]
	if r := data(t, lapsed); lapsed.Type != TypeLapsed || lapsed.Subject != dead.ID || r.State != Held || r.HeldMS != 90_000 || r.Why == "" {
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
	for range 7 {
		c.add(15 * time.Second)
		take(t, s, pod("w"), again(w.ID))
	}
	if _, err := s.Take(context.Background(), pod("gone"), again(gone.ID)); !errors.Is(err, ErrLost) {
		t.Fatalf("a waiter that stopped asking is still in line: %v", err)
	}
}

// TestR6_ALeaseIsNotLostToTheDispatchersOutage: while no call reaches the
// dispatcher (it is down, restarting, or out of reach), its leases do not
// lapse: a holder whose command still runs keeps its slot, a waiter its
// place. A dispatcher that starts again on leases long unrenewed lets go
// of them only a lease's life after it is heard from again.
func TestR6_ALeaseIsNotLostToTheDispatchersOutage(t *testing.T) {
	s, m, c := newService(1)
	h := take(t, s, pod("h"), ask("go test ./..."))
	w := take(t, s, pod("w"), ask("tsc"))
	c.add(5 * time.Minute) // nothing reaches it
	if got := take(t, s, pod("w"), again(w.ID)); got.State != Waiting || len(got.Holding) != 1 || got.Holding[0].ID != h.ID {
		t.Fatalf("after the outage, the waiter: %+v", got)
	}
	if got := take(t, s, pod("h"), again(h.ID)); got.State != Held {
		t.Fatalf("after the outage, the holder lost its slot: %+v", got)
	}
	for _, typ := range types(m) {
		if typ == TypeLapsed {
			t.Fatalf("a lease lapsed in the outage: %v", types(m))
		}
	}
	// A new process (a restart) on the same leases, long unrenewed.
	c.add(10 * time.Minute)
	s2 := &Service{Store: m, Config: s.Config}
	if got := take(t, s2, pod("w"), again(w.ID)); got.State != Waiting {
		t.Fatalf("after a restart: %+v", got)
	}
	if got := take(t, s2, pod("h"), again(h.ID)); got.State != Held {
		t.Fatalf("after a restart, the holder lost its slot: %+v", got)
	}
	// The holder goes for good: its slot is freed a lease's life on.
	if got := poll(t, s2, c, 93*time.Second, map[string]string{"w": w.ID}); got["w"].State != Held {
		t.Fatalf("the holder that went kept its slot: %+v", got)
	}
}

// TestR6_ASlotGoesOnlyToAWaiterHeardFromLately: a waiter whose wrapper
// went (killed, so it said nothing) is passed over for the next that
// still asks; just after an outage the first in line is waited for a few
// polls, so that the first to ask is not the first given.
func TestR6_ASlotGoesOnlyToAWaiterHeardFromLately(t *testing.T) {
	s, _, c := newService(1)
	h := take(t, s, pod("h"), ask("go test ./..."))
	dead := take(t, s, pod("dead"), ask("tsc"))
	c.add(time.Second)
	w := take(t, s, pod("w"), ask("jest"))
	poll(t, s, c, 12*time.Second, map[string]string{"w": w.ID, "h": h.ID})
	if err := s.Give(context.Background(), pod("h"), h.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("w"), again(w.ID)); got.State != Held {
		t.Fatalf("the slot did not go to the waiter that asks: %+v", got)
	}
	v, _ := s.View(context.Background())
	if v.Leases[0].ID != dead.ID || v.Leases[0].State != Waiting {
		t.Fatalf("the silent waiter: %+v", v.Leases)
	}

	s, _, c = newService(1)
	h = take(t, s, pod("h"), ask("go test ./..."))
	first := take(t, s, pod("first"), ask("tsc"))
	c.add(time.Second)
	second := take(t, s, pod("second"), ask("jest"))
	c.add(3 * time.Minute) // nothing reaches the dispatcher
	if err := s.Give(context.Background(), pod("h"), h.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("second"), again(second.ID)); got.State != Waiting {
		t.Fatalf("the second in line, asking first after the outage, went first: %+v", got)
	}
	c.add(2 * time.Second)
	if got := take(t, s, pod("first"), again(first.ID)); got.State != Held {
		t.Fatalf("the first in line: %+v", got)
	}
}

// TestR6_AStoppedWaiterKeepsItsPlace: a waiter stopped while it waits (a
// harness's call that timed out) keeps its place for a minute: the same
// command of the same session run again has it back, ahead of those who
// asked after it; another session's does not; one not run again within
// the minute leaves the line, recorded.
func TestR6_AStoppedWaiterKeepsItsPlace(t *testing.T) {
	s, m, c := newService(1)
	h := take(t, s, pod("h"), ask("go test ./..."))
	me := Holder{Agent: "lead", Pod: "p", Session: "s-1"}
	w := take(t, s, me, ask("pnpm run typecheck"))
	c.add(time.Second)
	later := take(t, s, pod("later"), ask("tsc"))
	if err := s.Give(context.Background(), me, w.ID, Giving{Keep: true}); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("later"), again(later.ID)); got.Ahead != 0 {
		t.Fatalf("a stopped waiter counts ahead: %+v", got)
	}
	c.add(30 * time.Second)
	other := take(t, s, Holder{Agent: "lead", Pod: "p", Session: "s-2"}, ask("pnpm run typecheck"))
	if other.ID == w.ID {
		t.Fatal("another session took the place")
	}
	back := take(t, s, me, ask("pnpm run typecheck"))
	if back.ID != w.ID || !back.Resumed || back.State != Waiting || back.Ahead != 0 {
		t.Fatalf("run again, it did not keep its place: %+v (was %s)", back, w.ID)
	}
	// Stopped again, and not run again within the minute: it leaves.
	if err := s.Give(context.Background(), me, w.ID, Giving{Keep: true}); err != nil {
		t.Fatal(err)
	}
	poll(t, s, c, 61*time.Second, map[string]string{"h": h.ID})
	if !slices.ContainsFunc(m.Events(), func(e dispatch.Event) bool { return e.Type == TypeLeft && e.Subject == w.ID }) {
		t.Fatalf("not recorded as left: %v", types(m))
	}
}

// TestR7_ANewAskNeverTakesALiveWaitersPlace: a waiter that has not asked
// lately (the dispatcher slow to answer it) still waits; the same command
// of the same session asked meanwhile (a second subagent's) has a place
// of its own, and the two are given two slots, not one.
func TestR7_ANewAskNeverTakesALiveWaitersPlace(t *testing.T) {
	s, _, c := newService(1)
	h := take(t, s, pod("h"), ask("go test ./..."))
	me := Holder{Agent: "lead", Pod: "p", Session: "s-1"}
	first := take(t, s, me, ask("go test ./..."))
	c.add(Fresh + 5*time.Second)
	second := take(t, s, me, ask("go test ./..."))
	if second.ID == first.ID || second.Resumed {
		t.Fatalf("a new ask took the place of a waiter that still polls: %+v (first %s)", second, first.ID)
	}
	if second.Ahead != 1 {
		t.Fatalf("the second is not behind the first: %+v", second)
	}
	if err := s.Give(context.Background(), pod("h"), h.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	held := 0
	for _, id := range []string{first.ID, second.ID} {
		if take(t, s, me, again(id)).State == Held {
			held++
		}
	}
	if held != 1 {
		t.Fatalf("%d of the two hold the node's one slot", held)
	}
}

// TestR6_AHoldPastTheLongestIsRecordedNotTakenBack: a command that holds
// its slot past maxHold and still renews (its process lives) keeps it:
// the hold is recorded once and shown, and the waiter goes on waiting
// rather than make the node's heavy commands one more.
func TestR6_AHoldPastTheLongestIsRecordedNotTakenBack(t *testing.T) {
	s, m, c := newService(1)
	h := take(t, s, pod("a"), ask("pnpm run e2e"))
	w := take(t, s, pod("w"), ask("tsc"))
	var last map[string]Answer
	for range 2*60*4 + 4 {
		last = poll(t, s, c, 15*time.Second, map[string]string{"a": h.ID, "w": w.ID})
	}
	if last["a"].State != Held || !last["a"].Overheld || last["w"].State != Waiting {
		t.Fatalf("past the longest hold: %+v", last)
	}
	n := 0
	for _, e := range m.Events() {
		if e.Type == TypeOverheld {
			n++
			if r := data(t, e); r.Lease != h.ID || r.HeldMS != (2*time.Hour).Milliseconds() || r.What != "pnpm run e2e" {
				t.Fatalf("recorded: %+v", r)
			}
		}
	}
	if n != 1 {
		t.Fatalf("recorded %d times: %v", n, types(m))
	}
	if v, _ := s.View(context.Background()); v.Leases[0].Overheld.IsZero() {
		t.Fatalf("not shown: %+v", v.Leases[0])
	}
}

// TestR6_RenewalsTakeNoWriteLock: with two holders and eight waiters, a
// waiter's asking again and a holder's renewal write their own lease and
// nothing else: none takes the store's write lock, until a slot is given
// back.
func TestR6_RenewalsTakeNoWriteLock(t *testing.T) {
	s, _, c := newService(2)
	ids := map[string]string{}
	for i := range 10 {
		p := string(rune('a' + i))
		ids[p] = take(t, s, pod(p), ask("go test ./...")).ID
	}
	locked := s.Locked.Load()
	got := poll(t, s, c, time.Minute, ids)
	if s.Locked.Load() != locked || s.Light.Load() != 20*10 {
		t.Fatalf("locked %d, light %d", s.Locked.Load()-locked, s.Light.Load())
	}
	if got["a"].State != Held || got["c"].State != Waiting || got["j"].Ahead != 7 {
		t.Fatalf("%+v", got)
	}
	if err := s.Give(context.Background(), pod("a"), ids["a"], exit(0)); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("c"), again(ids["c"])); got.State != Held {
		t.Fatalf("%+v", got)
	}
}

// TestR6_ModeRecordRunsAtOnceAndRecordsTheWait: in mode record every
// heavy command holds at once, and its end records how long it would
// have waited for one of the node's slots; the owner's mode, set at run
// time, is read at the next ask: off refuses (the command runs at once,
// with no slot), on waits, and taking his setting away brings back the
// installation's.
func TestR6_ModeRecordRunsAtOnceAndRecordsTheWait(t *testing.T) {
	s, m, c := newService(2)
	s.Config.Mode = ModeRecord
	a := take(t, s, pod("a"), ask("go test ./..."))
	b := take(t, s, pod("b"), ask("tsc"))
	c.add(time.Second)
	x := take(t, s, pod("x"), ask("jest"))
	if a.State != Held || b.State != Held || x.State != Held || x.Mode != ModeRecord {
		t.Fatalf("in mode record, a command waited: %+v %+v %+v", a, b, x)
	}
	c.add(59 * time.Second)
	if err := s.Give(context.Background(), pod("a"), a.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	c.add(30 * time.Second)
	if err := s.Give(context.Background(), pod("x"), x.ID, exit(1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Give(context.Background(), pod("b"), b.ID, exit(0)); err != nil {
		t.Fatal(err)
	}
	var ends []Record
	for _, e := range m.Events() {
		if e.Type == TypeGiven {
			ends = append(ends, data(t, e))
		}
	}
	if len(ends) != 3 || ends[1].What != "jest" || ends[1].WouldWaitMS == nil || *ends[1].WouldWaitMS != 59_000 || ends[1].Mode != ModeRecord ||
		*ends[0].WouldWaitMS != 0 || *ends[2].WouldWaitMS != 0 {
		t.Fatalf("the ends recorded: %+v", ends)
	}
	// A command that ends before it would have had its slot: at least its run.
	a = take(t, s, pod("a"), ask("go test ./..."))
	b = take(t, s, pod("b"), ask("tsc"))
	x = take(t, s, pod("x"), ask("jest"))
	c.add(20 * time.Second)
	s.Give(context.Background(), pod("x"), x.ID, exit(0))
	ev := m.Events()
	if r := data(t, ev[len(ev)-1]); r.WouldWaitMS == nil || *r.WouldWaitMS != 20_000 || !r.AtLeast {
		t.Fatalf("an end before its turn: %+v", r)
	}
	s.Give(context.Background(), pod("a"), a.ID, exit(0))
	s.Give(context.Background(), pod("b"), b.ID, exit(0))

	// The owner's mode, read at the next ask.
	if err := s.SetMode(context.Background(), ModeOff, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(context.Background(), pod("a"), ask("tsc")); !errors.Is(err, ErrOff) || !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("off: %v", err)
	}
	if v, _ := s.View(context.Background()); v.Mode != ModeOff || !v.ModeSet {
		t.Fatalf("the view: %+v", v)
	}
	s.SetMode(context.Background(), ModeOn, "owner")
	take(t, s, pod("a"), ask("tsc"))
	take(t, s, pod("b"), ask("tsc"))
	if got := take(t, s, pod("x"), ask("tsc")); got.State != Waiting || got.Mode != ModeOn {
		t.Fatalf("on: %+v", got)
	}
	if err := s.SetMode(context.Background(), "", "owner"); err != nil {
		t.Fatal(err)
	}
	if got := take(t, s, pod("y"), ask("tsc")); got.State != Held || got.Mode != ModeRecord {
		t.Fatalf("back to the installation's mode: %+v", got)
	}
	if err := s.SetMode(context.Background(), "sometimes", "owner"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a mode that is none: %v", err)
	}
	if got := types(m); !slices.Contains(got, TypeMode) {
		t.Fatalf("the mode's setting not recorded: %v", got)
	}
}

// TestR10_EachDayIsSummed: dispatcher slots' daily lines: how many heavy
// commands ran, their waits' p50, p95 and longest (in mode record, the
// waits they would have had), how many ran without a slot, the longest
// hold.
func TestR10_EachDayIsSummed(t *testing.T) {
	s, _, c := newService(1)
	run := func(p string, hold time.Duration) {
		a := take(t, s, pod(p), ask("tsc"))
		ids := map[string]string{p: a.ID}
		for a.State != Held {
			a = poll(t, s, c, Poll, ids)[p]
		}
		c.add(hold)
		if err := s.Give(context.Background(), pod(p), a.ID, exit(0)); err != nil {
			t.Fatal(err)
		}
	}
	// Day one: two runs, one waits 30s behind the other.
	h := take(t, s, pod("h"), ask("go test ./..."))
	w := take(t, s, pod("w"), ask("tsc"))
	poll(t, s, c, 30*time.Second, map[string]string{"w": w.ID})
	s.Give(context.Background(), pod("h"), h.ID, exit(0))
	w = take(t, s, pod("w"), again(w.ID))
	c.add(10 * time.Minute)
	s.Give(context.Background(), pod("w"), w.ID, exit(0))
	s.Unslotted(context.Background(), pod("u"), Unslotted{What: "tsc", Why: "no answer", RanMS: 1000})
	// Day two, in mode record: four runs, none waits.
	c.t = time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	s.SetMode(context.Background(), ModeRecord, "owner")
	for range 4 {
		run("r", time.Minute)
	}
	days, err := s.Summary(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Day != "2026-12-11" || days[0].Runs != 4 || days[0].Recorded != 4 || days[0].Waited != 0 {
		t.Fatalf("%+v", days)
	}
	d := days[1]
	if d.Day != "2026-12-10" || d.Runs != 2 || d.Waited != 1 || d.WaitP50MS != 0 || d.WaitMaxMS != 30_000 || d.WaitP95MS != 30_000 ||
		d.Unslotted != 1 || d.LongestHoldMS != (10*time.Minute).Milliseconds() {
		t.Fatalf("%+v", d)
	}
	if _, err := s.Summary(context.Background(), 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no days: %v", err)
	}
}

// TestR10_PercentilesByNearestRank: p50 and p95 of a day's waits.
func TestR10_PercentilesByNearestRank(t *testing.T) {
	w := make([]int64, 100)
	for i := range w {
		w[i] = int64(i + 1)
	}
	if rank(w, 50) != 50 || rank(w, 95) != 95 || rank([]int64{7}, 95) != 7 || rank([]int64{1, 2}, 50) != 1 {
		t.Fatal(rank(w, 50), rank(w, 95))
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
	if err := s.Give(context.Background(), pod("b"), a.ID, Giving{}); !errors.Is(err, ErrForbidden) {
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
	if err := s.Give(context.Background(), pod("b"), w.ID, Giving{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Give(context.Background(), pod("b"), w.ID, Giving{}); err != nil {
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
	c.add(3 * time.Minute)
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
