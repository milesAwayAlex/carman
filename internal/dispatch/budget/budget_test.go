package budget

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

type log struct {
	mu   sync.Mutex
	recs []dispatch.Record
}

func (l *log) Claim(_ context.Context, e dispatch.Event) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs {
		if r.ID == e.ID {
			return false, nil
		}
	}
	l.recs = append(l.recs, dispatch.Record{Seq: int64(len(l.recs) + 1), Event: e})
	return true, nil
}

func (l *log) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []dispatch.Record
	for _, r := range l.recs {
		for _, t := range types {
			if r.Seq > after && r.Type == t && len(out) < limit {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

var (
	owner = message.Caller{Owner: true}
	place = message.Caller{Host: true, Agent: "laptop"}
	agent = message.Caller{Agent: "desk", Pod: "desk-0"}
)

func service() *Service {
	return &Service{Store: &log{}, Now: func() time.Time { return time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC) }}
}

// The owner names priorities and gives each a share; a priority's part
// is its share of the sum, and one is the default.
func TestPrioritiesAndTheirShares(t *testing.T) {
	ctx := context.Background()
	s := service()
	for _, p := range []Priority{{Name: "platform", Share: 50, Default: true}, {Name: "benchmark", Share: 30}, {Name: "errands", Share: 20, Note: "small things"}} {
		if _, err := s.Set(ctx, owner, p); err != nil {
			t.Fatal(err)
		}
	}
	v, err := s.View(ctx, agent)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Streams) != 3 || v.Streams[0].Name != "platform" || v.Streams[0].Part != 0.5 || v.Streams[2].Part != 0.2 || v.Default() != "platform" {
		t.Fatalf("priorities: %+v", v.Streams)
	}
	// A share is changed from the owner's machine; the note stays, and
	// the parts are of the new sum.
	if v, err = s.Set(ctx, place, Priority{Name: "errands", Share: 70}); err != nil {
		t.Fatal(err)
	}
	if v.Streams[0].Name != "errands" || v.Streams[0].Note != "small things" || v.Streams[0].Part != 70.0/150 || v.Default() != "platform" {
		t.Fatalf("after a change: %+v", v.Streams)
	}
	// The default moves when another is marked.
	if v, err = s.Set(ctx, owner, Priority{Name: "benchmark", Share: 30, Default: true}); err != nil || v.Default() != "benchmark" {
		t.Fatalf("default: %q %v", v.Default(), err)
	}
	// An agent in a pod sets nothing.
	if _, err := s.Set(ctx, agent, Priority{Name: "mine", Share: 90}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent set a priority: %v", err)
	}
	if _, err := s.Set(ctx, owner, Priority{Name: "Bad Name", Share: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bad name: %v", err)
	}
	if _, err := s.View(ctx, message.Caller{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an unknown caller read the priorities: %v", err)
	}
}

// Under a priority, what the owner wants done, in order; an agent says
// what it started and finished and nothing else.
func TestItemsInOrder(t *testing.T) {
	ctx := context.Background()
	s := service()
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	hard := true
	a, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "the planner"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.Change(ctx, place, Change{Priority: "platform", Title: "a second harness", Hard: &hard})
	c, _ := s.Change(ctx, owner, Change{Priority: "platform", Title: "first of all", First: true, Model: "cheap"})
	if a.ID != "platform-1" || b.ID != "platform-2" || !b.Hard || c.Model != "cheap" || a.State != Waiting {
		t.Fatalf("items: %+v %+v %+v", a, b, c)
	}
	v, _ := s.View(ctx, agent)
	if got := v.Streams[0].Items; len(got) != 3 || got[0].ID != c.ID || got[1].ID != a.ID || got[2].ID != b.ID {
		t.Fatalf("order: %+v", got)
	}
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "work of my own"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent added an item: %v", err)
	}
	if _, err := s.Change(ctx, agent, Change{ID: a.ID, State: Dropped}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent dropped an item: %v", err)
	}
	if _, err := s.Change(ctx, agent, Change{ID: a.ID, First: true, State: Started}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent moved an item: %v", err)
	}
	it, err := s.Change(ctx, agent, Change{ID: c.ID, State: Started})
	if err != nil || it.State != Started || it.By != "agent/desk" {
		t.Fatalf("started: %+v %v", it, err)
	}
	if it, err = s.Change(ctx, agent, Change{ID: c.ID, State: Done, Note: "merged"}); err != nil || it.State != Done {
		t.Fatalf("done: %+v %v", it, err)
	}
	v, _ = s.View(ctx, owner)
	if x := v.Streams[0]; len(x.Items) != 2 || x.Done != 1 || x.Items[0].ID != a.ID {
		t.Fatalf("after one is done: %+v", x)
	}
	// A priority with work waiting is not removed from under it.
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Removed: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("removed with items waiting: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "nothing", Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an item under no priority: %v", err)
	}
}

// R2: an agent the installation names may add work to the owner's list,
// on his behalf, as many items a day as it is let; the item says who
// added it and from which session, and the order stays the owner's.
func TestR2AnAgentAddsItemsWhereLet(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	s := &Service{Store: &log{}, Now: func() time.Time { return now }, Adders: map[string]Grant{"desk": {Items: 2, Hard: 1}, "idle": {}}}
	s.Session = func(_ context.Context, c message.Caller, session string) error {
		if session != "s-desk-1" {
			return errors.New("session " + session + " is not agent " + c.Agent + "'s")
		}
		return nil
	}
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	mine, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "the owner's own"})
	if err != nil || mine.AddedBy != message.Owner || mine.AddedOnBehalf() {
		t.Fatalf("the owner's item: %+v %v", mine, err)
	}
	// Not named, or named with no items: refused, as before.
	for _, c := range []message.Caller{{Agent: "other", Pod: "other-0"}, {Agent: "idle", Pod: "idle-0"}} {
		if _, err := s.Change(ctx, c, Change{Priority: "platform", Title: "x"}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s added an item: %v", c.Agent, err)
		}
	}
	// A session that is not its own, and a place before the owner's
	// items, are refused.
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "x", Session: "s-other"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("added from another's session: %v", err)
	}
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "x", First: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent put its item first: %v", err)
	}
	hard := true
	a, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "split the planner", Session: "s-desk-1", Hard: &hard})
	if err != nil || a.AddedBy != "agent/desk" || a.AddedSession != "s-desk-1" || !a.AddedOnBehalf() || !a.Hard || a.State != Waiting {
		t.Fatalf("an agent's item: %+v %v", a, err)
	}
	if got := a.AddedByWords(); got != "agent desk (session s-desk-1)" {
		t.Fatalf("said as %q", got)
	}
	b, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "without a session"})
	if err != nil || b.AddedSession != "" || b.AddedByWords() != "agent desk" {
		t.Fatalf("an item with no session: %+v %v", b, err)
	}
	// Two a day: the third is refused until the first is a day old.
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "a third"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a third in a day: %v", err)
	}
	v, _ := s.View(ctx, owner)
	if got := v.Streams[0].Items; len(got) != 3 || got[0].ID != mine.ID || got[1].ID != a.ID {
		t.Fatalf("order: %+v", got)
	}
	// It may take back its own while it waits, not the owner's, and not
	// one that started.
	if _, err := s.Change(ctx, agent, Change{ID: mine.ID, State: Dropped}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent dropped the owner's item: %v", err)
	}
	if it, err := s.Change(ctx, agent, Change{ID: b.ID, State: Dropped}); err != nil || it.State != Dropped {
		t.Fatalf("taking back its own: %+v %v", it, err)
	}
	if _, err := s.ChangeAs(ctx, "the queue", Change{ID: a.ID, State: Started}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, agent, Change{ID: a.ID, State: Dropped}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent dropped its item that runs: %v", err)
	}
	// A dropped item still counts against the day.
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "again"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a dropped item freed the day: %v", err)
	}
	now = now.Add(24*time.Hour + time.Minute)
	if c, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "next day"}); err != nil || c.AddedBy != "agent/desk" {
		t.Fatalf("the next day: %+v %v", c, err)
	}
	// The owner's machine adds as before: its own, no grant needed, and a
	// session it says is not recorded as an agent's.
	if p, err := s.Change(ctx, place, Change{Priority: "platform", Title: "from the laptop", Session: "s-x"}); err != nil || p.AddedBy != "place/laptop" || p.AddedOnBehalf() || p.AddedSession != "" {
		t.Fatalf("the place's item: %+v %v", p, err)
	}
}

// held is a log whose claims wait until two changes have read it, so
// that both are made of one reading.
type held struct {
	*log
	mu    sync.Mutex
	reads int
	both  chan struct{}
}

func (h *held) EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	h.mu.Lock()
	if h.reads++; h.reads == 2 {
		close(h.both)
	}
	h.mu.Unlock()
	return h.log.EventsOfTypes(ctx, after, types, limit)
}

func (h *held) Claim(ctx context.Context, e dispatch.Event) (bool, error) {
	select {
	case <-h.both:
	case <-time.After(5 * time.Second):
	}
	return h.log.Claim(ctx, e)
}

// R2: an agent's count for the day is not raced past by two adds made of
// one reading under two priorities: the second is told.
func TestR2AnAgentsDayIsNotRacedPast(t *testing.T) {
	ctx := context.Background()
	base := service()
	base.Adders = map[string]Grant{"desk": {Items: 1}}
	for _, n := range []string{"one", "two"} {
		if _, err := base.Set(ctx, owner, Priority{Name: n, Share: 1}); err != nil {
			t.Fatal(err)
		}
	}
	h := &held{log: base.Store.(*log), both: make(chan struct{})}
	s := &Service{Store: h, Now: base.Now, Adders: base.Adders}
	errs := make(chan error, 2)
	for _, n := range []string{"one", "two"} {
		go func(n string) {
			_, err := s.Change(ctx, agent, Change{Priority: n, Title: "x"})
			errs <- err
		}(n)
	}
	var failed int
	for range 2 {
		if err := <-errs; err != nil {
			// Refused by the guard, or by the day's count when it read after the first.
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrForbidden) {
				t.Fatalf("the second add: %v", err)
			}
			failed++
		}
	}
	v, _ := base.View(ctx, owner)
	if n := len(v.Streams[0].Items) + len(v.Streams[1].Items); failed != 1 || n != 1 {
		t.Fatalf("%d refused, %d items: the day's count of one was raced past", failed, n)
	}
}

// R7: an agent's item for the strongest model (marked hard, or naming the
// model of the strongest tier) is let only
// within the hard items its grant gives, and counts against both counts;
// any other model it may name.
func TestR7AnAgentsHardItemsAreCounted(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.Strongest = "strong-1"
	s.Adders = map[string]Grant{"desk": {Items: 3, Hard: 1}, "plain": {Items: 5}}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	hard := true
	plain := message.Caller{Agent: "plain", Pod: "plain-0"}
	for _, ch := range []Change{{Hard: &hard}, {Model: "strong-1"}, {Model: "-strong-1"}, {Model: "strong-1-20261201"}, {Model: "strong-1[1m]"}} {
		ch.Priority, ch.Title = "work", "x"
		if _, err := s.Change(ctx, plain, ch); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsHardItems") {
			t.Fatalf("an agent with no hard items added %+v: %v", ch, err)
		}
	}
	if it, err := s.Change(ctx, plain, Change{Priority: "work", Title: "x", Model: "cheap-1"}); err != nil || it.Model != "cheap-1" {
		t.Fatalf("another model: %+v %v", it, err)
	}
	// A family's word is no longer hard (ADR 0148, decision 1): only the
	// strongest's model is.
	if it, err := s.Change(ctx, plain, Change{Priority: "work", Title: "x", Model: "claude-fable-5-2"}); err != nil || it.Model != "claude-fable-5-2" {
		t.Fatalf("a model of the family once taken for the strongest: %+v %v", it, err)
	}
	// One hard item; a second, by any of the ways, is refused, and a plain
	// one still goes until the day's three.
	if _, err := s.Change(ctx, agent, Change{Priority: "work", Title: "hard", Model: "strong-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, agent, Change{Priority: "work", Title: "again", Hard: &hard}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsHardItems: 1") {
		t.Fatalf("a second hard item: %v", err)
	}
	for range 2 {
		if _, err := s.Change(ctx, agent, Change{Priority: "work", Title: "plain"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Change(ctx, agent, Change{Priority: "work", Title: "a fourth"}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsItems: 3") {
		t.Fatalf("the hard one did not count against the day: %v", err)
	}
	// The owner's items are as before.
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "his", Hard: &hard}); err != nil {
		t.Fatal(err)
	}
}

// TestR7AnItemRecordsTheTierItWasAddedFor (ADR 0106): a tier's
// name, as the tier or the model, gives an item its model and effort and
// is recorded; an effort said stands; a model named after it takes the
// tier away; an agent's item for the hard tier is an item for the
// strongest model; an unknown tier is refused.
func TestR7AnItemRecordsTheTierItWasAddedFor(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.Strongest = "strong"
	s.Tiers = modeltier.Set{"work": {Model: "plain", Effort: "high"}, "hard": {Model: "strong", Effort: "high"}}
	s.Adders = map[string]Grant{"desk": {Items: 5}}
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "a", Tier: "work"})
	if err != nil || a.Model != "plain" || a.Effort != "high" || a.EffortOverride || a.Tier != "work" {
		t.Fatalf("by --tier: %+v %v", a, err)
	}
	b, _ := s.Change(ctx, owner, Change{Priority: "platform", Title: "b", Model: "work", Effort: "low"})
	if b.Model != "plain" || b.Effort != "low" || !b.EffortOverride || b.Tier != "work" {
		t.Fatalf("a tier's name as the model: %+v", b)
	}
	if a, err = s.Change(ctx, owner, Change{ID: a.ID, Model: "other"}); err != nil || a.Model != "other" || a.Tier != "" {
		t.Fatalf("a model named after: %+v %v", a, err)
	}
	if c, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "c", Tier: "work", Model: "plain"}); err != nil || c.Tier != "work" {
		t.Fatalf("a tier with its own model: %+v %v", c, err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "c", Tier: "work", Model: "strong"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a tier and another model: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "c", Tier: "huge"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown tier: %v", err)
	}
	if _, err := s.Change(ctx, agent, Change{Priority: "platform", Title: "d", Tier: "hard"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent's hard-tier item with no hard grant: %v", err)
	}
}

// TestR4AnItemNamesTheRepositoryItIsAbout (ADR 0111): an item
// added with a scope records it in its canonical form; a scope that is no
// repository's tag is refused, and so is one named after the item was added.
func TestR4AnItemNamesTheRepositoryItIsAbout(t *testing.T) {
	ctx := context.Background()
	s := service()
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "a", Scope: " repo:GitHub.com/Acme/Billing"})
	if err != nil || a.Scope != "repo:github.com/acme/billing" {
		t.Fatalf("an item with a scope: %+v %v", a, err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "b", Scope: "repo:work"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a scope that is no repository's: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{ID: a.ID, Scope: "repo:github.com/acme/ledger"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a scope named after: %v", err)
	}
	b, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "b"})
	if err != nil || b.Scope != "" {
		t.Fatalf("an item with none: %+v %v", b, err)
	}
	if a, err = s.Change(ctx, owner, Change{ID: a.ID, State: Started}); err != nil || a.Scope != "repo:github.com/acme/billing" {
		t.Fatalf("the scope after a change: %+v %v", a, err)
	}
}

// TestR2AnItemPutBackIsToldFirst: an item that ran, put back to wait or
// dropped, is told to Stopping before the change is recorded; where it
// fails, the change is refused and nothing is recorded.
func TestR2AnItemPutBackIsToldFirst(t *testing.T) {
	ctx := context.Background()
	s := service()
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	it, err := s.Change(ctx, owner, Change{Priority: "work", Title: "a"})
	if err != nil {
		t.Fatal(err)
	}
	var told []string
	refuse := errors.New("its task could not be cancelled")
	s.Stopping = func(_ context.Context, it Item, to, by string) error {
		told = append(told, it.ID+" "+it.State+">"+to+" by "+by)
		return refuse
	}
	// Waiting, it never ran: nothing is told.
	if _, err := s.Change(ctx, owner, Change{ID: it.ID, State: Dropped}); err != nil || len(told) != 0 {
		t.Fatalf("a waiting item dropped: %v, told %v", err, told)
	}
	if _, err := s.Change(ctx, owner, Change{ID: it.ID, State: Started}); err != nil {
		t.Fatal(err)
	}
	n := len(s.Store.(*log).recs)
	if _, err := s.Change(ctx, owner, Change{ID: it.ID, State: Waiting}); !errors.Is(err, refuse) {
		t.Fatalf("put back, its task not cancelled: %v", err)
	}
	if got := len(s.Store.(*log).recs); got != n || len(told) != 1 || told[0] != it.ID+" started>waiting by owner" {
		t.Fatalf("records %d, then %d; told %v", n, got, told)
	}
	v, _ := s.View(ctx, owner)
	if st := v.Streams[0].Items[0].State; st != Started {
		t.Fatalf("the item after a refused change: %s", st)
	}
	s.Stopping = func(context.Context, Item, string, string) error { return nil }
	if _, err := s.Change(ctx, owner, Change{ID: it.ID, State: Dropped}); err != nil {
		t.Fatal(err)
	}
}

// R7: an agent says it started or finished its own work, not another's:
// where a queue runs, it starts only an item it added; it finishes one it
// started, or the queue sent it; never one that waits, at once; and one
// another agent started, the queue sent another, or that is done,
// dropped or failed stays as it is.
func TestR7AnAgentMarksOnlyItsOwnWork(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.QueueAgent = "worker"
	s.Adders = map[string]Grant{"other": {Items: 5}}
	// Its items go to the queue's agent, which it may write to (ADR 0115).
	s.Writers = map[string][]string{"worker": {"other"}}
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	add := func(by message.Caller, title string) Item {
		it, err := s.Change(ctx, by, Change{Priority: "platform", Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	other := message.Caller{Agent: "other", Pod: "other-0"}
	worker := message.Caller{Agent: "worker", Pod: "worker-0"}
	sent, waits, finished, failed := add(owner, "sent to the worker"), add(owner, "the owner's, waiting"), add(owner, "done"), add(owner, "failed")
	theirs, theirsWaiting := add(other, "other's own"), add(other, "other's own, waiting")
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: sent.ID, State: Started}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, other, Change{ID: theirs.ID, State: Started}); err != nil {
		t.Fatalf("an agent starting an item it added: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{ID: finished.ID, State: Done}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: failed.ID, State: Failed}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what string
		by   message.Caller
		id   string
		to   string
	}{
		{"started the owner's item that waits, with a queue", agent, waits.ID, Started},
		{"finished the owner's item that waits", agent, waits.ID, Done},
		{"finished at once an item it added that waits", other, theirsWaiting.ID, Done},
		{"finished an item the queue sent another agent", agent, sent.ID, Done},
		{"finished an item another agent started", agent, theirs.ID, Done},
		{"started again an item that is done", agent, finished.ID, Started},
		{"started an item that failed", agent, failed.ID, Started},
		{"finished an item that failed", agent, failed.ID, Done},
	} {
		if _, err := s.Change(ctx, c.by, Change{ID: c.id, State: c.to}); !errors.Is(err, ErrForbidden) {
			t.Errorf("an agent %s: %v; want forbidden", c.what, err)
		}
	}
	if it, err := s.Change(ctx, worker, Change{ID: sent.ID, State: Done, Note: "merged"}); err != nil || it.State != Done {
		t.Errorf("the queue's agent finishing the item it was sent: %+v %v", it, err)
	}
	if it, err := s.Change(ctx, other, Change{ID: theirs.ID, State: Done}); err != nil || it.State != Done {
		t.Errorf("an agent finishing the item it started: %+v %v", it, err)
	}
	// Where no queue runs, an agent takes the owner's item that waits.
	s.QueueAgent = ""
	if it, err := s.Change(ctx, agent, Change{ID: waits.ID, State: Started}); err != nil || it.State != Started {
		t.Errorf("an agent taking an item where no queue runs: %+v %v", it, err)
	}
}

// TestR2AnItemNamesItsAgentAndBudget (ADR 0117): an item may name one of
// the queue's agents and a budget, both when it is added. An agent adds
// one only for itself or an agent whose writtenBy names it (ADR 0115),
// whether it names the agent or the queue's default takes it. The queue
// records the agent it sends an item to, and that agent finishes it while
// the queue still sends to it.
func TestR2AnItemNamesItsAgentAndBudget(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.QueueAgent, s.QueueAgents = "assistant", []string{"assistant", "lead"}
	s.Writers = map[string][]string{"assistant": {"platform"}, "lead": {"desk"}}
	s.Adders = map[string]Grant{"desk": {Items: 5}, "platform": {Items: 5}}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	led, err := s.Change(ctx, owner, Change{Priority: "work", Title: "lead it", Agent: "lead", Budget: 5_000_000})
	if err != nil || led.Agent != "lead" || led.Budget != 5_000_000 {
		t.Fatalf("the owner's item for the lead: %+v %v", led, err)
	}
	plain, err := s.Change(ctx, owner, Change{Priority: "work", Title: "the default's"})
	if err != nil || plain.Agent != "" || plain.Budget != 0 {
		t.Fatalf("the owner's item for the default: %+v %v", plain, err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Agent: "builder"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "assistant, lead") {
		t.Fatalf("an item for an agent the queue does not send to: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Budget: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a budget below zero: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", SentTo: "lead"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an item added saying where the queue sent it: %v", err)
	}
	desk := message.Caller{Agent: "desk", Pod: "agent-desk-0"}
	platform := message.Caller{Agent: "platform", Pod: "agent-platform-0"}
	if _, err := s.Change(ctx, desk, Change{Priority: "work", Title: "x", Agent: "lead", SentTo: "lead"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an agent's item added saying where the queue sent it: %v", err)
	}
	desks, err := s.Change(ctx, desk, Change{Priority: "work", Title: "for the lead", Agent: "lead", Budget: 8_000_000})
	if err != nil || desks.Agent != "lead" || desks.Budget != 8_000_000 || desks.AddedBy != "agent/desk" {
		t.Fatalf("the desk's item for the lead, which it may write to: %+v %v", desks, err)
	}
	for _, c := range []struct {
		what string
		by   message.Caller
		ch   Change
	}{
		{"the desk, for the default it may not write to", desk, Change{Priority: "work", Title: "x"}},
		{"the platform, for the lead it may not write to", platform, Change{Priority: "work", Title: "x", Agent: "lead"}},
	} {
		if _, err := s.Change(ctx, c.by, c.ch); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "writtenBy") {
			t.Errorf("%s: %v; want forbidden", c.what, err)
		}
	}
	// An agent's item that names none is for the agent its grant was
	// checked for, the default then: not for whatever the default is when
	// it starts.
	platforms, err := s.Change(ctx, platform, Change{Priority: "work", Title: "for the default"})
	if err != nil || platforms.Agent != "assistant" {
		t.Fatalf("the platform's item for the default it may write to: %+v %v", platforms, err)
	}
	// Named when added, and not after: by the owner neither; and only the
	// queue says where it sent one.
	for _, ch := range []Change{{ID: plain.ID, Agent: "lead"}, {ID: plain.ID, Budget: 1}, {ID: plain.ID, State: Started, Agent: "lead"}, {ID: plain.ID, State: Started, SentTo: "lead"}} {
		if _, err := s.Change(ctx, owner, ch); !errors.Is(err, ErrInvalid) {
			t.Errorf("changed after it was added: %+v: %v", ch, err)
		}
	}
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: plain.ID, State: Started, Agent: "lead"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("the queue changed the agent an item named: %v", err)
	}
	// The queue records where it sends each, apart from what it named;
	// that agent finishes it, the other does not.
	for id, to := range map[string]string{led.ID: "lead", desks.ID: "lead", plain.ID: "assistant"} {
		if it, err := s.ChangeAs(ctx, ByQueue, Change{ID: id, State: Started, SentTo: to}); err != nil || it.SentTo != to || it.State != Started {
			t.Fatalf("the queue starting %s for %s: %+v %v", id, to, it, err)
		}
	}
	if it := itemOf(t, s, plain.ID); it.Agent != "" {
		t.Errorf("the owner's item that named no agent names %q once started", it.Agent)
	}
	lead := message.Caller{Agent: "lead", Pod: "lead-0"}
	assistant := message.Caller{Agent: "assistant", Pod: "assistant-0"}
	if _, err := s.Change(ctx, assistant, Change{ID: led.ID, State: Done}); !errors.Is(err, ErrForbidden) {
		t.Errorf("the default finished the lead's item: %v", err)
	}
	if it, err := s.Change(ctx, lead, Change{ID: led.ID, State: Done}); err != nil || it.State != Done {
		t.Errorf("the lead finishing the item it was sent: %+v %v", it, err)
	}
	// Taken off the list: the agent no longer finishes what it was sent.
	s.QueueAgents = []string{"assistant"}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Agent: "lead"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an item for an agent taken off the list: %v", err)
	}
	if _, err := s.Change(ctx, lead, Change{ID: desks.ID, State: Done}); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent taken off the list finished what it was sent: %v", err)
	}
	if it, err := s.Change(ctx, assistant, Change{ID: plain.ID, State: Done}); err != nil || it.State != Done {
		t.Errorf("the default finishing the item it was sent: %+v %v", it, err)
	}
	// Where no queue runs, nothing sends an item to an agent.
	s.QueueAgent, s.QueueAgents = "", nil
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Agent: "lead"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an item for an agent where no queue runs: %v", err)
	}
}

// itemOf is an item as the owner's view shows it.
func itemOf(t *testing.T, s *Service, id string) Item {
	t.Helper()
	v, err := s.View(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range v.Streams {
		for _, it := range st.Items {
			if it.ID == id {
				return it
			}
		}
	}
	t.Fatalf("no item %s", id)
	return Item{}
}

// An owner's item that named no agent follows the default each time the
// queue starts it, though it was sent elsewhere before; and a budget is
// for an agent whose runs are tasks (ADR 0117).
func TestR2AnUnnamedItemFollowsTheDefault(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.QueueAgent, s.QueueAgents = "assistant", []string{"assistant", "lead"}
	s.Tasks = func(a string) bool { return a != "builder" }
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	it, err := s.Change(ctx, owner, Change{Priority: "work", Title: "the weekly report"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: it.ID, State: Started, SentTo: "assistant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: it.ID, State: Failed}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, owner, Change{ID: it.ID, State: Waiting}); err != nil {
		t.Fatal(err)
	}
	if got := itemOf(t, s, it.ID); got.Agent != "" || got.State != Waiting {
		t.Fatalf("put back, it names %q (%s); want none, so that the default takes it", got.Agent, got.State)
	}
	// The default changes, the old one off the list: the new one takes it
	// and finishes it.
	s.QueueAgent, s.QueueAgents = "lead", []string{"lead"}
	if _, err := s.ChangeAs(ctx, ByQueue, Change{ID: it.ID, State: Started, SentTo: "lead"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Change(ctx, message.Caller{Agent: "lead", Pod: "lead-0"}, Change{ID: it.ID, State: Done}); err != nil || got.State != Done {
		t.Fatalf("the new default finishing it: %+v %v", got, err)
	}
	// A budget bounds a task: refused for an agent whose runs are not.
	s.QueueAgents = []string{"lead", "builder"}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Agent: "builder", Budget: 5_000_000}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "not tasks") {
		t.Errorf("a budget for a job agent: %v", err)
	}
	if _, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Agent: "builder"}); err != nil {
		t.Errorf("an item for a job agent with no budget: %v", err)
	}
	if got, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Budget: 5_000_000}); err != nil || got.Budget != 5_000_000 {
		t.Errorf("a budget for the default, whose runs are tasks: %+v %v", got, err)
	}
}

// An agent's item that names none goes to the agent its grant was checked
// for, though the default changes before it starts (ADR 0115, 0117).
func TestR7AnAgentsItemKeepsTheAgentItWasLetGiveTo(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.QueueAgent, s.QueueAgents = "assistant", []string{"assistant", "lead"}
	s.Writers = map[string][]string{"assistant": {"platform"}, "lead": {"desk"}}
	s.Adders = map[string]Grant{"platform": {Items: 5}}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	it, err := s.Change(ctx, message.Caller{Agent: "platform", Pod: "platform-0"}, Change{Priority: "work", Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	s.QueueAgent = "lead"
	if got := itemOf(t, s, it.ID); got.Agent != "assistant" {
		t.Fatalf("the platform's item, the default now the lead: for %q; want assistant, which it was let give to", got.Agent)
	}
}

// TestR7AnAgentsItemIsWithinItsCeiling (ADR 0117, ADR
// 0120): an agent's item names a budget at most its
// addsBudget, and one that names none is given that ceiling; for a job
// agent, none. An agent with no ceiling gives what it names, or none, the
// task then taking the message budget. The owner's items are not capped.
func TestR7AnAgentsItemIsWithinItsCeiling(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.QueueAgent, s.QueueAgents = "lead", []string{"lead", "builder"}
	s.Tasks = func(a string) bool { return a == "lead" }
	s.Writers = map[string][]string{"lead": {"desk", "platform"}, "builder": {"desk"}}
	s.Adders = map[string]Grant{"desk": {Items: 10, Budget: 100_000_000}, "platform": {Items: 10}}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	desk := message.Caller{Agent: "desk", Pod: "agent-desk-0"}
	if _, err := s.Change(ctx, desk, Change{Priority: "work", Title: "x", Budget: 120_000_000}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "addsBudget: 100000000") {
		t.Errorf("past the ceiling: %v", err)
	}
	if it, err := s.Change(ctx, desk, Change{Priority: "work", Title: "x"}); err != nil || it.Budget != 100_000_000 {
		t.Errorf("none named, the ceiling: %+v %v", it, err)
	}
	platform := message.Caller{Agent: "platform", Pod: "agent-platform-0"}
	if it, err := s.Change(ctx, platform, Change{Priority: "work", Title: "x"}); err != nil || it.Budget != 0 {
		t.Errorf("no ceiling, none named: %+v %v", it, err)
	}
	if it, err := s.Change(ctx, desk, Change{Priority: "work", Title: "x", Budget: 30_000_000}); err != nil || it.Budget != 30_000_000 {
		t.Errorf("one named within: %+v %v", it, err)
	}
	if it, err := s.Change(ctx, desk, Change{Priority: "work", Title: "x", Agent: "builder"}); err != nil || it.Budget != 0 {
		t.Errorf("for a job agent: %+v %v", it, err)
	}
	if it, err := s.Change(ctx, owner, Change{Priority: "work", Title: "x", Budget: 200_000_000}); err != nil || it.Budget != 200_000_000 {
		t.Errorf("the owner's: %+v %v", it, err)
	}
}

// TestR9AnItemRecordsWhoseWordsItTracesTo (ADR 0127): the
// owner's item is his; one an agent or his machine adds has the current
// turn of the session it names, where that session is its own, and its
// caller's word else; whatever a change says of it is not taken, nor is
// it changed after.
func TestR9AnItemRecordsWhoseWordsItTracesTo(t *testing.T) {
	ctx := context.Background()
	s := &Service{Store: &log{}, Now: func() time.Time { return time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC) }, Adders: map[string]Grant{"desk": {Items: 3}}}
	s.Session = func(_ context.Context, c message.Caller, session string) error {
		if session != "s-"+c.Agent {
			return errors.New("not its own")
		}
		return nil
	}
	s.RootOf = func(_ context.Context, c message.Caller, session string) message.Request {
		if session == "" {
			return message.Unknown("no session")
		}
		return message.Request{Root: "message:agent/assistant", In: c.Agent + "/" + session}
	}
	owner := message.Caller{Owner: true}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	claim := &message.Request{Root: message.RootOwner}
	his, _ := s.Change(ctx, owner, Change{Priority: "work", Title: "his"})
	desk := message.Caller{Agent: "desk", Pod: "agent-desk-0"}
	own, _ := s.Change(ctx, desk, Change{Priority: "work", Title: "the desk's", Session: "s-desk", Root: claim})
	if _, err := s.Change(ctx, desk, Change{Priority: "work", Title: "another's session", Session: "s-other"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent naming a session not its own: %v", err)
	}
	place := message.Caller{Host: true, Agent: "laptop"}
	other, _ := s.Change(ctx, place, Change{Priority: "work", Title: "his machine's, another's session", Session: "s-other", Root: claim})
	if his.Root == nil || his.Root.Root != message.RootOwner {
		t.Errorf("his: %+v", his.Root)
	}
	if own.Root == nil || own.Root.Root != "message:agent/assistant" || own.Root.In != "desk/s-desk" {
		t.Errorf("an agent's, from its session: %+v", own.Root)
	}
	if other.Root == nil || other.Root.Root != message.RootUnknown {
		t.Errorf("his machine's, naming a session not its own: %+v", other.Root)
	}
	if _, err := s.Change(ctx, owner, Change{ID: own.ID, Title: "renamed", Root: claim}); err != nil {
		t.Fatal(err)
	}
	v, err := s.View(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range v.Streams {
		for _, it := range st.Items {
			if it.ID == own.ID && (it.Root == nil || it.Root.Root != "message:agent/assistant") {
				t.Errorf("changed after it was added: %+v", it.Root)
			}
		}
	}
	// His machine rewrites his item's words in a turn a peer's message
	// began: the item is the peer's now. His own rewording leaves it so.
	if _, err := s.Change(ctx, place, Change{ID: his.ID, Title: "his, reworded", Session: "s-laptop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, owner, Change{ID: his.ID, Title: "his, reworded again"}); err != nil {
		t.Fatal(err)
	}
	// Moving it, its words unchanged, does not.
	if _, err := s.Change(ctx, place, Change{ID: other.ID, First: true}); err != nil {
		t.Fatal(err)
	}
	if v, err = s.View(ctx, owner); err != nil {
		t.Fatal(err)
	}
	for _, st := range v.Streams {
		for _, it := range st.Items {
			switch {
			case it.ID == his.ID && (it.Root == nil || it.Root.Root != "message:agent/assistant"):
				t.Errorf("his item, reworded by his machine in a peer's turn: %+v", it.Root)
			case it.ID == other.ID && (it.Root == nil || it.Root.Root != message.RootUnknown):
				t.Errorf("an item moved: %+v", it.Root)
			}
		}
	}
}

// M8: an item records its tier's harness (ADR 0148, decision 1), the
// first harness where it names none or a model; an item on a Codex tier
// is made, for an agent whose runs are tasks (B3b) or message runs (B4),
// and when its model is changed to one.
func TestM8AnItemOnACodexTierRecordsItsHarness(t *testing.T) {
	ctx := context.Background()
	s := service()
	s.Tiers = modeltier.Set{"work": {Model: "plain", Effort: "high"}, "work-codex": {Model: "gpt-6.3-astra", Effort: "high", Harness: "codex"}}
	if _, err := s.Set(ctx, owner, Priority{Name: "platform", Share: 1}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []Change{{Tier: "work"}, {Model: "other"}, {}} {
		ch.Priority, ch.Title = "platform", "x"
		if it, err := s.Change(ctx, owner, ch); err != nil || it.HarnessName != "claude" {
			t.Fatalf("%+v: %+v %v", ch, it, err)
		}
	}
	for _, ch := range []Change{{Tier: "work-codex"}, {Model: "work-codex"}} {
		ch.Priority, ch.Title = "platform", "x"
		if it, err := s.Change(ctx, owner, ch); err != nil || it.HarnessName != "codex" {
			t.Fatalf("%+v: %+v %v", ch, it, err)
		}
	}
	a, _ := s.Change(ctx, owner, Change{Priority: "platform", Title: "a", Tier: "work"})
	if b, err := s.Change(ctx, owner, Change{ID: a.ID, Tier: "work-codex"}); err != nil || b.HarnessName != "codex" {
		t.Fatalf("a model changed to a Codex tier's: %+v %v", b, err)
	}
	if b, err := s.Change(ctx, owner, Change{ID: a.ID, Title: "renamed"}); err != nil || b.HarnessName != "codex" {
		t.Fatalf("a change that names no model keeps the harness: %+v %v", b, err)
	}
	s.Tasks = func(agent string) bool { return agent == "lead" }
	s.QueueAgent, s.QueueAgents = "lead", []string{"lead", "builder"}
	for _, agent := range []string{"builder", ""} {
		if it, err := s.Change(ctx, owner, Change{Priority: "platform", Title: "b", Tier: "work-codex", Agent: agent}); err != nil || it.HarnessName != "codex" {
			t.Fatalf("an item for agent %q on a Codex tier: %+v %v", agent, it, err)
		}
	}
}

func TestR7QueueSplitHardAndFixed(t *testing.T) {
	s := service()
	s.QueueAgent, s.HardTier, s.Strongest = "worker", "hard", "strong"
	s.Tiers = modeltier.Set{"hard": {Model: "strong", Split: &modeltier.Split{Tier: "other", Share: .5}}, "other": {Model: "gpt-example", Harness: "codex", Effort: "high"}}
	s.Router = &modeltier.Router{Tiers: s.Tiers,
		Entry: func(context.Context, string) (map[string]string, error) {
			return map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions"}, nil
		},
		Held: func(context.Context, string) (bool, string) { return false, "" },
		Counts: func(_ context.Context, asked, _ string, _ int) (map[string]int, error) {
			return map[string]int{asked: 1}, nil
		}}
	if _, err := s.Set(t.Context(), owner, Priority{Name: "jobs", Share: 1}); err != nil {
		t.Fatal(err)
	}
	hard := true
	for _, ch := range []Change{{Hard: &hard}, {Tier: "hard"}, {Model: "strong"}, {Tier: "hard", FixedTier: true}} {
		ch.Title, ch.Priority = "job", "jobs"
		it, err := s.Change(t.Context(), owner, ch)
		if err != nil {
			t.Fatal(err)
		}
		if ch.FixedTier {
			if it.Split != nil || it.Tier != "hard" {
				t.Fatal(it)
			}
		} else if !it.Hard || it.TierAsked != "hard" || it.TierAnswered != "other" || !it.Split.Hard || it.Split.Share != .5 || it.Model != "gpt-example" || it.Effort != "high" {
			t.Fatal(it)
		}
	}

	s.QueueAgent = agent.Agent
	s.Adders = map[string]Grant{agent.Agent: {Items: 4, Hard: 1}}
	s.DefaultTier = "hard"
	for _, own := range []int{0, 1} {
		s.Router.Counts = func(_ context.Context, asked, _ string, _ int) (map[string]int, error) {
			return map[string]int{asked: own}, nil
		}
		if it, err := s.Change(t.Context(), agent, Change{Title: "default", Priority: "jobs"}); err != nil || it.Split == nil || it.Split.Hard || it.Hard {
			t.Errorf("default item: %+v %v", it, err)
		}
	}
	ch := Change{Title: "hard", Priority: "jobs", Hard: &hard}
	if it, err := s.Change(t.Context(), agent, ch); err != nil || !it.Split.Hard || it.Tier != "other" {
		t.Fatal(it, err)
	}
	if _, err := s.Change(t.Context(), agent, ch); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a second hard item: %v", err)
	}
}

func TestR7QueueStrongestRenameKeepsCharge(t *testing.T) {
	ctx := t.Context()
	s := service()
	s.Strongest = "strong-1"
	s.Tiers = modeltier.Set{"hard": {Model: s.Strongest}}
	s.Adders = map[string]Grant{"desk": {Items: 3, Hard: 1}}
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	ch := Change{Priority: "work", Title: "one", Tier: "hard", FixedTier: true, HardRequest: new(false)}
	it, err := s.Change(ctx, agent, ch)
	if err != nil || it.HardRequest == nil || !*it.HardRequest {
		t.Fatal(it, err)
	}
	s.Strongest = "strong-2"
	s.Tiers["hard"] = modeltier.Tier{Model: s.Strongest}
	if _, err := s.Change(ctx, agent, ch); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a second hard item: %v", err)
	}
	// An edit replaces the assignment, but it cannot return the maker's slot.
	edited, err := s.Change(ctx, owner, Change{ID: it.ID, Model: "plain", HardRequest: new(true)})
	if err != nil || edited.HardRequest == nil || *edited.HardRequest {
		t.Fatal(edited, err)
	}
	if _, err := s.Change(ctx, agent, ch); !errors.Is(err, ErrForbidden) {
		t.Fatalf("edit refunded a hard item: %v", err)
	}
}

func TestR7OldQueueEffortEvidence(t *testing.T) {
	s := service()
	ctx := t.Context()
	if _, err := s.Set(ctx, owner, Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	// Replay changes from before effort_override. A tier could have
	// supplied its default, but an effort-only edit had no such source.
	for i, raw := range []string{
		`{"id":"work-1","priority":"work","title":"one","effort":"low"}`,
		`{"id":"work-2","priority":"work","title":"two","tier":"work","model":"old","effort":"high"}`,
		`{"id":"work-2","effort":"max"}`,
	} {
		if _, err := s.Store.Claim(ctx, dispatch.Event{ID: raw, Type: TypeItem, Data: []byte(raw)}); err != nil {
			t.Fatal(err)
		}
		if i == 1 && itemOf(t, s, "work-2").EffortOverride {
			t.Fatal("ambiguous old effort became a pin")
		}
	}
	for _, id := range []string{"work-1", "work-2"} {
		if it := itemOf(t, s, id); !it.EffortOverride {
			t.Fatal(it)
		}
	}
}
