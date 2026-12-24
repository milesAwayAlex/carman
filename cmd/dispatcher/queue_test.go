package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
)

// queueLog is a log in memory, enough for the list and the queue.
type queueLog struct {
	recs  []dispatch.Record
	tasks map[string]dispatch.TaskStatus
	now   time.Time
}

func (l *queueLog) Claim(_ context.Context, e dispatch.Event) (bool, error) {
	for _, r := range l.recs {
		if r.ID == e.ID {
			return false, nil
		}
	}
	if e.Time.IsZero() {
		e.Time = l.now
	}
	l.recs = append(l.recs, dispatch.Record{Seq: int64(len(l.recs) + 1), Event: e})
	return true, nil
}

func (l *queueLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		for _, t := range types {
			if r.Type == t && r.Seq > after && len(out) < limit {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (l *queueLog) Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error) {
	return l.EventsOfTypes(ctx, 0, []string{typ}, n)
}

func (l *queueLog) Explain(_ context.Context, id string) (dispatch.TaskStatus, error) {
	if t, ok := l.tasks[id]; ok {
		return t, nil
	}
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}

// TestR2TheQueueRunsItself: the owner's list is worked through by itself
// (ADR 0079). The next item that waits is sent to the
// agent, as many at once as the installation says; an item runs on its own
// model, the strongest only when hard; one whose model is refused is held
// and does not hold the ones behind it; an item ends done with the first
// line of its run's answer, or failed, saying how, and a failed one is not
// taken again; one begun by somebody's own hand is left alone.
func TestR2TheQueueRunsItself(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 11, 28, 6, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "work", Share: 1, Default: true}); err != nil {
		t.Fatal(err)
	}
	hard := true
	for _, ch := range []budget.Change{{Priority: "work", Title: "one\nmore words", Kind: "review"}, {Priority: "work", Title: "two", Hard: &hard}, {Priority: "work", Title: "three"}, {Priority: "work", Title: "four"}} {
		if _, err := list.Change(ctx, owner, ch); err != nil {
			t.Fatal(err)
		}
	}
	// The strongest model is refused until tonight; nothing else is.
	reset := l.now.Add(6 * time.Hour)
	readings := func(context.Context) ([]dispatch.Record, error) {
		return []dispatch.Record{{Seq: 1, Event: dispatch.Event{Type: TypeUsageObserved, Time: l.now, Data: json.RawMessage(fmt.Sprintf(
			`{"model":"strong","rate_limit_info":null,"refused":{"limit":"seven_day","resets_at":%d,"message":"limit"}}`, reset.Unix()))}}}, nil
	}
	type sent struct{ id, to, model, effort, kind, body string }
	var sends []sent
	statuses := map[string]message.Status{}
	q := &queueRunner{cfg: queueConfig{Agent: "builder", Running: 2, Model: "plain", Strongest: "strong", StrongestEffort: "xhigh"}, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: queueHold(readings, func(context.Context) (meter.Logged, error) { return meter.Logged{}, nil }, paceConfig{target: 1, soon: 3 * time.Hour}, 0.85, now),
		send: func(_ context.Context, id, to, body string, o message.SendOptions) error {
			sends = append(sends, sent{id, to, o.Model, o.Effort, o.Kind, body})
			statuses[id] = message.Status{Message: message.Message{ID: id}}
			return nil
		},
		status: func(_ context.Context, id string) (message.Status, error) {
			st, ok := statuses[id]
			if !ok {
				return st, message.ErrUnknown
			}
			return st, nil
		}}
	list.Held = q.Held
	pass := func() {
		t.Helper()
		l.now = l.now.Add(10 * time.Second)
		if err := q.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	state := func() string {
		v, _ := list.View(ctx, owner)
		var out []string
		for _, it := range v.Streams[0].Items {
			out = append(out, it.ID+"="+it.State)
		}
		for _, it := range v.Streams[0].Recent {
			out = append(out, it.ID+"=done:"+it.Note)
		}
		return strings.Join(out, " ")
	}
	// Two at once: the first, and the third, since the second needs the
	// strongest model, which is refused.
	pass()
	if len(sends) != 2 || sends[0].to != "builder" || sends[0].model != "plain" || !strings.Contains(sends[0].body, "work-1") || !strings.Contains(sends[0].body, "more words") || !strings.Contains(sends[1].body, "work-3") {
		t.Fatalf("the first pass sent %+v", sends)
	}
	if got := state(); got != "work-1=started work-2=waiting work-3=started work-4=waiting" {
		t.Fatalf("after the first pass: %s", got)
	}
	v, _ := list.View(ctx, owner)
	if h := v.Streams[0].Items[1].Held; !strings.Contains(h, "strong is refused (seven_day) until 2026-11-28 12:00 UTC") || v.Streams[0].Items[3].Held != "" {
		t.Errorf("why the hard item is held: %q; the fourth: %q", h, v.Streams[0].Items[3].Held)
	}
	pass() // nothing ended, no room
	if len(sends) != 2 {
		t.Fatalf("a pass with no room sent %d", len(sends))
	}
	// The first run answers and ends; the third's fails with no answer.
	st := statuses[sends[0].id]
	st.Answers = []message.Message{{Body: "\nIt is done: the page is up.\nMore.", Sent: l.now}}
	statuses[sends[0].id] = st
	l.tasks[message.TaskPrefix+sends[0].id] = dispatch.TaskStatus{State: dispatch.Done}
	l.tasks[message.TaskPrefix+sends[1].id] = dispatch.TaskStatus{State: dispatch.Failed}
	pass()
	if got := state(); got != "work-2=waiting work-3=failed work-4=started work-1=done:It is done: the page is up." {
		t.Fatalf("after two ended: %s", got)
	}
	// The fourth stops at the plan's limit; a failed item is not taken
	// again, and the hard one still waits for its model.
	st = statuses[sends[2].id]
	st.Events = []dispatch.Record{{Event: dispatch.Event{Type: message.TypeLimited}}}
	statuses[sends[2].id] = st
	pass()
	pass()
	if got := state(); len(sends) != 3 || got != "work-2=waiting work-3=failed work-4=failed work-1=done:It is done: the page is up." {
		t.Fatalf("after a limit: %d sent, %s", len(sends), got)
	}
	// The model's reset passes: the hard item runs, on the strongest.
	l.now = reset.Add(time.Minute)
	pass()
	// Effort (ADR 0082): a hard item's is
	// the installation's for hard ones; the others said none.
	// A kind an item names goes with its message, for the run's record.
	if sends[0].kind != "review" || sends[1].kind != "" {
		t.Errorf("kinds: %q, %q", sends[0].kind, sends[1].kind)
	}
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "work", Title: "x", Kind: "Not A Word"}); err == nil {
		t.Error("a kind that is not a short lowercase word was added")
	}
	if sends[0].effort != "" || len(sends) != 4 || sends[3].effort != "xhigh" {
		t.Errorf("efforts: the first %q, the hard one %q", sends[0].effort, sends[len(sends)-1].effort)
	}
	if len(sends) != 4 || sends[3].model != "strong" || !strings.Contains(sends[3].body, "work-2") {
		t.Fatalf("after the reset: %+v", sends[len(sends)-1])
	}
	// Put back by the owner, a failed item waits and is taken; one he
	// began by hand is not the queue's to end.
	if _, err := list.Change(ctx, owner, budget.Change{ID: "work-3", State: budget.Waiting}); err != nil {
		t.Fatal(err)
	}
	// An item may name its effort, which comes before any other; one the
	// harness does not take is refused when it is added.
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "work", Title: "x", Effort: "highest"}); err == nil {
		t.Error("an effort the harness does not take was added")
	}
	if e := q.effort(budget.Item{Hard: true, Effort: "low"}); e != "low" {
		t.Errorf("an item's own effort: %q", e)
	}
	it, _ := list.Change(ctx, owner, budget.Change{Priority: "work", Title: "his own"})
	if _, err := list.Change(ctx, owner, budget.Change{ID: it.ID, State: budget.Started}); err != nil {
		t.Fatal(err)
	}
	pass()
	pass()
	if got := state(); len(sends) != 5 || !strings.Contains(got, "work-3=started") || !strings.Contains(got, it.ID+"=started") {
		t.Fatalf("put back, and one begun by hand: %d sent, %s", len(sends), got)
	}
}

// TestR7TheQueuePacesByTheWeek: the queue holds an item by the line to
// the weekly reset (ADR 0079): the seven-day window, and its model's own
// week where it has one. The five-hour window is a rate limit: ahead of
// a line of its own it holds nothing, and at the ceiling the plan keeps
// for the owner it holds, saying so.
func TestR7TheQueuePacesByTheWeek(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 28, 7, 10, 0, 0, time.UTC)
	now := func() time.Time { return at }
	none := func(context.Context) ([]dispatch.Record, error) { return nil, nil }
	// Half way through the week; the five-hour window resets in three hours.
	five, weekly := at.Add(3*time.Hour).Unix(), at.Add(84*time.Hour).Unix()
	hold := func(fiveUsed, weekUsed float64, own map[string]meter.Window, model string) (bool, string) {
		l := meter.Logged{Held: "b", Accounts: map[string]meter.LoggedAccount{"b": {Own: own,
			Stood: meter.Stood{At: at, FiveHour: meter.Window{Utilization: fiveUsed, ResetsAt: five}, SevenDay: meter.Window{Utilization: weekUsed, ResetsAt: weekly}}}}}
		return queueHold(none, func(context.Context) (meter.Logged, error) { return l, nil }, paceConfig{target: 0.95, soon: 3 * time.Hour}, 0.85, now)(ctx, model)
	}
	// As seen on the installation: five-hour at 47%, two hours into it, the week under its line.
	if held, why := hold(0.47, 0.16, nil, "plain"); held {
		t.Errorf("the five-hour window at 47%% holds the queue: %s", why)
	}
	if held, why := hold(0.84, 0.16, nil, "plain"); held {
		t.Errorf("the five-hour window under its ceiling holds the queue: %s", why)
	}
	if held, why := hold(0.86, 0.16, nil, "plain"); !held || !strings.Contains(why, "the five-hour window is at 86%, at the ceiling of 85% above which only the owner's own work runs; it resets at 10:10 UTC") {
		t.Errorf("the five-hour window at its ceiling: %v, %q", held, why)
	}
	// The week: its line is 47.5% half way.
	if held, why := hold(0.2, 0.47, nil, "plain"); held {
		t.Errorf("a week under its line holds the queue: %s", why)
	}
	if held, why := hold(0.2, 0.6, nil, "plain"); !held || !strings.Contains(why, "the seven-day window is at 60%, ahead of its line to the weekly reset (48% now, 95% at its reset at 2026-12-01 19:10 UTC)") {
		t.Errorf("a week ahead of its line: %v, %q", held, why)
	}
	// A model's own week holds the items that need that model, and no others.
	own := map[string]meter.Window{"strong": {Utilization: 0.7, ResetsAt: weekly}}
	if held, why := hold(0.2, 0.2, own, "strong"); !held || !strings.Contains(why, "strong's own week is at 70%, ahead of its line") {
		t.Errorf("a model's own week ahead of its line: %v, %q", held, why)
	}
	if held, why := hold(0.2, 0.2, own, "plain"); held {
		t.Errorf("another model's week holds this item: %s", why)
	}
}

// TestR7TheQueueJudgesTheAccountHeld: after the proxy changes accounts
// the queue judges by the standing of the account it holds now, as the
// log has it, and not by the latest reading, which may be the other's.
func TestR7TheQueueJudgesTheAccountHeld(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 28, 6, 55, 0, 0, time.UTC)
	now := func() time.Time { return at }
	// The latest reading in the log is account a's: its week nearly spent.
	readings := func(context.Context) ([]dispatch.Record, error) {
		return []dispatch.Record{{Seq: 9, Event: dispatch.Event{Type: TypeUsageObserved, Time: at.Add(-10 * time.Minute), Data: json.RawMessage(fmt.Sprintf(
			`{"model":"plain","account":"a","rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.99,"resetsAt":%d}}}}`, at.Add(6*24*time.Hour).Unix()))}}}, nil
	}
	weekA := meter.Window{Utilization: 0.99, ResetsAt: at.Add(6 * 24 * time.Hour).Unix()}
	weekB := meter.Window{Utilization: 0.1, ResetsAt: at.Add(3 * 24 * time.Hour).Unix()}
	logged := meter.Logged{Held: "b", Accounts: map[string]meter.LoggedAccount{
		"a": {Stood: meter.Stood{At: at.Add(-10 * time.Minute), SevenDay: weekA}},
		"b": {Stood: meter.Stood{At: at.Add(-time.Hour), SevenDay: weekB}}}}
	hold := queueHold(readings, func(context.Context) (meter.Logged, error) { return logged, nil }, paceConfig{target: 0.95, soon: 3 * time.Hour}, 0.85, now)
	if held, why := hold(ctx, "plain"); held {
		t.Errorf("holding account b, the queue is held by account a's week: %s", why)
	}
	logged.Held = "a"
	if held, why := hold(ctx, "plain"); !held || !strings.Contains(why, "the seven-day window of account a is at 99%") {
		t.Errorf("holding account a: %v, %q", held, why)
	}
	// Nothing known of the account held: nothing is held for it.
	logged.Held = "c"
	if held, why := hold(ctx, "plain"); held {
		t.Errorf("an account the log knows nothing of holds the queue: %s", why)
	}
}

// TestR2AnAgentsItemIsSentAsItsOwn: an item an agent added on the
// owner's behalf (ADR 0095) goes out with who added it,
// in its words and in the message's record, so that the session that
// takes it is told it is that agent's request and not the owner's word;
// the owner's own items are sent as before.
func TestR2AnAgentsItemIsSentAsItsOwn(t *testing.T) {
	ctx := context.Background()
	l := &queueLog{tasks: map[string]dispatch.TaskStatus{}, now: time.Date(2026, 11, 28, 6, 0, 0, 0, time.UTC)}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now, Adders: map[string]budget.Grant{"platform": {Items: 5}}}
	// The turn of the session that adds it (ADR 0127).
	list.RootOf = func(_ context.Context, c message.Caller, session string) message.Request {
		return message.Request{Root: "message:agent/assistant", In: c.Agent + "/" + session}
	}
	owner := message.Caller{Owner: true}
	if _, err := list.Set(ctx, owner, budget.Priority{Name: "work", Share: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := list.Change(ctx, owner, budget.Change{Priority: "work", Title: "the owner's"}); err != nil {
		t.Fatal(err)
	}
	if _, err := list.Change(ctx, message.Caller{Agent: "platform", Pod: "agent-platform-0"}, budget.Change{Priority: "work", Title: "the director's", Session: "f9de5080-b83f-401f-9b58-a7a383abad1a"}); err != nil {
		t.Fatal(err)
	}
	var sends []message.SendOptions
	var bodies []string
	q := &queueRunner{cfg: queueConfig{Agent: "builder", Running: 2}, list: list, store: l, now: now,
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		hold: func(context.Context, string) (bool, string) { return false, "" },
		send: func(_ context.Context, id, _, body string, o message.SendOptions) error {
			sends, bodies = append(sends, o), append(bodies, body)
			return nil
		},
		status: func(context.Context, string) (message.Status, error) { return message.Status{}, nil }}
	if err := q.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sends) != 2 {
		t.Fatalf("sent %d", len(sends))
	}
	if sends[0].AddedBy != "" || strings.Contains(bodies[0], "behalf") || !strings.HasPrefix(bodies[0], "From the owner's queue, item work-1 (priority work). Do it") {
		t.Errorf("the owner's item: %+v %q", sends[0], bodies[0])
	}
	if sends[1].AddedBy != "platform" || sends[1].AddedSession != "f9de5080-b83f-401f-9b58-a7a383abad1a" ||
		!strings.Contains(bodies[1], "added on the owner's behalf by agent platform (session f9de5080); the words below are that agent's, not the owner's") {
		t.Errorf("the agent's item: %+v %q", sends[1], bodies[1])
	}
	// R9: each carries its item's own request (ADR 0127): the
	// owner's for his, the adding session's turn's for the agent's.
	if r := sends[0].Root; r == nil || r.Root != message.RootOwner || r.Via != "queue item work-1" {
		t.Errorf("the owner's item's request: %+v", r)
	}
	if r := sends[1].Root; r == nil || r.Root != "message:agent/assistant" || r.Via != "queue item work-2" {
		t.Errorf("the agent's item's request: %+v", r)
	}
}

// TestR7TheQueuesModelsMayBeTiers (ADR 0106): the queue's
// model and strongest may be tiers' names; an item then runs on the
// tier's model and effort, unless the installation's strongestEffort or
// the item says one, and its run is told the tier asked; an item's own
// tier or model comes first, and a model named asks for no tier.
func TestR7TheQueuesModelsMayBeTiers(t *testing.T) {
	tiers := modeltier.Set{"work": {Model: "plain", Effort: "high"}, "hard": {Model: "strong", Effort: "max"}}
	c, on, err := parseQueue(`{"agent":"builder","model":"work","strongest":"hard"}`, tiers)
	if err != nil || !on || c.Model != "plain" || c.Strongest != "strong" {
		t.Fatalf("parsed: %+v %v %v", c, on, err)
	}
	if _, _, err := parseQueue(`{"agent":"builder","model":"work","strongest":"plain"}`, tiers); err == nil {
		t.Fatal("a queue whose model is its strongest, by a tier's name")
	}
	q := &queueRunner{cfg: c}
	for _, x := range []struct {
		it                  budget.Item
		model, effort, tier string
	}{
		{budget.Item{}, "plain", "high", "work"},
		{budget.Item{Hard: true}, "strong", "max", "hard"},
		{budget.Item{Effort: "low"}, "plain", "low", "work"},
		{budget.Item{Model: "other"}, "other", "", ""},
		{budget.Item{Model: "strong", Effort: "max", Tier: "hard"}, "strong", "max", "hard"},
	} {
		if m, e, tr := q.model(x.it), q.effort(x.it), q.tier(x.it); m != x.model || e != x.effort || tr != x.tier {
			t.Errorf("%+v: %s %s %s", x.it, m, e, tr)
		}
	}
	q.cfg.StrongestEffort = "xhigh"
	if e := q.effort(budget.Item{Hard: true}); e != "xhigh" {
		t.Errorf("strongestEffort said: %s", e)
	}
	// With no tiers the names are models, as before.
	if c, _, _ := parseQueue(`{"agent":"builder","model":"work"}`, nil); c.Model != "work" || (&queueRunner{cfg: c}).effort(budget.Item{}) != "" {
		t.Errorf("no tiers: %+v", c)
	}
}

// TestR7TheStrongestIsATiersModel (ADR 0148, decision 1): the strongest
// model is the one of the tier the chart names (DISPATCHER_STRONGEST),
// whether or not the queue runs; a chart that names none leaves the
// queue's.
func TestR7TheStrongestIsATiersModel(t *testing.T) {
	tiers := modeltier.Set{"work": {Model: "plain", Effort: "high"}, "hard": {Model: "strong", Effort: "max"}}
	for _, c := range []struct {
		raw  string
		qc   queueConfig
		want string
	}{
		{"hard", queueConfig{}, "strong"},
		{" hard ", queueConfig{Strongest: "other"}, "strong"},
		{"some-model", queueConfig{}, "some-model"},
		{"", queueConfig{Strongest: "strong"}, "strong"},
		{"", queueConfig{}, ""},
	} {
		if got := strongestOf(c.raw, tiers, c.qc); got != c.want {
			t.Errorf("%q, queue %q: %q, want %q", c.raw, c.qc.Strongest, got, c.want)
		}
	}
}

func TestR7SplitItemKeepsTheSidesEffort(t *testing.T) {
	q := queueRunner{cfg: queueConfig{StrongestEffort: "max"}}
	it := budget.Item{Hard: true, Model: "gpt-example", Tier: "other", Split: &modeltier.Choice{Asked: "hard", Answered: "other", Hard: true}}
	if got := q.effort(it); got != "" {
		t.Fatalf("a split item with no effort took %s", got)
	}
	it.Split = nil
	if got := q.effort(it); got != "max" {
		t.Fatalf("an unsplit hard item took %s", got)
	}
}

// An item assigned while Codex had room can still be waiting when the
// sign-in fails. Check again on every pass, even without a split.
func TestR7QueueWaitsForCodexSignIn(t *testing.T) {
	ctx := t.Context()
	l := &queueLog{now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	tiers := modeltier.Set{"work-codex": {Model: "gpt-example", Harness: "codex"}}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now, Tiers: tiers}
	if _, err := list.Set(ctx, queueOwner, budget.Priority{Name: "work", Share: 1, Default: true}); err != nil {
		t.Fatal(err)
	}
	it, err := list.Change(ctx, queueOwner, budget.Change{Priority: "work", Title: "already queued", Tier: "work-codex"})
	if err != nil {
		t.Fatal(err)
	}
	var refusal time.Time
	refused := func(context.Context) (time.Time, error) { return refusal, nil }
	second := func(context.Context) ([]dispatch.Record, error) { return nil, nil }
	q := providerHolds(tiers, nil, nil, second, refused, paceConfig{target: .95}, .85, now)
	q.cfg.Agent, q.cfg.Running = "worker", 1
	q.list, q.store, q.now, q.log = list, l, now, slog.Default()
	var sent []string
	q.send = func(_ context.Context, _, _, _ string, o message.SendOptions) error {
		sent = append(sent, o.Tier)
		return nil
	}
	if q.Held(ctx, it) != "" {
		t.Fatal("held before refusal")
	}
	refusal = l.now
	if err := q.Pass(ctx); err != nil || len(sent) != 0 || !strings.Contains(q.Held(ctx, it), "sign-in") {
		t.Fatalf("during refusal: sent %v, held %q, error %v", sent, q.Held(ctx, it), err)
	}
	refusal = time.Time{}
	if err := q.Pass(ctx); err != nil || len(sent) != 1 || sent[0] != "work-codex" {
		t.Fatalf("after renewal: sent %v, error %v", sent, err)
	}
}

func TestR7QueueHoldsChangedHarness(t *testing.T) {
	q := &queueRunner{cfg: queueConfig{Agent: "builder", tiers: modeltier.Set{"work": {Model: "new"}}}}
	it := budget.Item{Agent: "builder", Tier: "work", HarnessName: "codex", Model: "old"}
	if q.unsent(it) == "" {
		t.Fatal("would silently change providers")
	}
	q.cfg.tiers["work"] = modeltier.Tier{Model: "next", Harness: "codex"}
	if why := q.unsent(it); why != "" {
		t.Fatal(why)
	}
}

func TestR7QueuePreHarnessTierStaysOnClaude(t *testing.T) {
	q := &queueRunner{cfg: queueConfig{Agent: "builder", tiers: modeltier.Set{"work": {Model: "next", Harness: "codex"}}}}
	it := budget.Item{Tier: "work", Model: "old"}
	if why := q.unsent(it); !strings.Contains(why, "claude") {
		t.Fatal(why)
	}
	q.cfg.tiers["work"] = modeltier.Tier{Model: "next"}
	if why := q.unsent(it); why != "" {
		t.Fatal(why)
	}
}

// Capture the stored message before it is routed.
type queueCapture struct {
	message.Store
	msg message.Message
}

var errCaptured = errors.New("captured")

func (c *queueCapture) Emit(_ context.Context, e dispatch.Event) error {
	c.msg = message.Message{}
	if err := json.Unmarshal(e.Data, &c.msg); err != nil {
		return err
	}
	return errCaptured
}

func TestR7QueueCarriesHardRequestOnlyFromDispatcher(t *testing.T) {
	ctx := t.Context()
	l := &queueLog{now: time.Now()}
	now := func() time.Time { return l.now }
	list := &budget.Service{Store: l, Now: now, Strongest: "strong-1", Tiers: modeltier.Set{"hard": {Model: "strong-1"}}}
	if _, err := list.Set(ctx, queueOwner, budget.Priority{Name: "jobs", Share: 1}); err != nil {
		t.Fatal(err)
	}
	it, err := list.Change(ctx, queueOwner, budget.Change{Priority: "jobs", Title: "task", Tier: "hard"})
	if err != nil {
		t.Fatal(err)
	}
	c := &queueCapture{}
	m := message.Service{Store: c}
	if _, err := m.SendWith(ctx, queueOwner, "", message.Owner, "ordinary", "", message.SendOptions{HardRequest: new(true)}); !errors.Is(err, errCaptured) || c.msg.HardRequest != nil {
		t.Fatal(err, c.msg)
	}
	list.Strongest = "strong-2"
	list.Tiers["hard"] = modeltier.Tier{Model: list.Strongest}
	q := queueRunner{list: list, store: l, now: now, cfg: queueConfig{Agent: "worker", tiers: list.Tiers}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	q.send = func(ctx context.Context, id, to, body string, o message.SendOptions) error {
		if _, err := m.SendQueued(ctx, id, message.Owner, body, o); !errors.Is(err, errCaptured) {
			t.Fatal(err)
		}
		return nil
	}
	if err := q.start(ctx, it, it.Model); err != nil {
		t.Fatal(err)
	}
	w := &sessionRunning{}
	rec := &records.Service{Store: records.NewMemory(), Tiers: list.Tiers, Strong: func(m string) bool { return m == list.Strongest }}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)
	sid, _, err := w.FromMessage(ctx, c.msg, "worker")
	if err != nil {
		t.Fatal(err)
	}
	ss, _, _ := rec.Session(ctx, sid)
	if !ss.Profile.HardRequest {
		t.Fatal(c.msg, ss.Profile)
	}
}
