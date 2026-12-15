package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// roomAt is the moment of the case seen on the installation: account a's
// week at 39% while its line is at 34%.
var roomAt = time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)

// roomWeekEnds puts a week's line at 34% of a 95% target.
var roomWeekEnds = roomAt.Add(108 * time.Hour) // the line at 34% of 95%

func roomStanding(five, week float64) meter.LoggedAccount {
	return meter.LoggedAccount{Stood: meter.Stood{At: roomAt.Add(-5 * time.Minute),
		FiveHour: meter.Window{Utilization: five, ResetsAt: roomAt.Add(2 * time.Hour).Unix()},
		SevenDay: meter.Window{Utilization: week, ResetsAt: roomWeekEnds.Unix()}}}
}

func roomReading(seq int64, account, model, data string) dispatch.Record {
	return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Subject: model, Time: roomAt.Add(-10 * time.Minute),
		Data: json.RawMessage(fmt.Sprintf(`{"model":%q,"account":%q,%s}`, model, account, data))}}
}

// TestR7TheQueueHoldsOnlyWhenNoAccountHasRoom: where sessions are bound
// to accounts (ADR 0088), the queue admits an item while one account a
// new session of its model may be placed on has room (ADR 0108):
// account a ahead of its line holds nothing while c has room. With none,
// it is held, and the reason names each account and why. With bindings
// off, the account held alone is judged, as before.
func TestR7TheQueueHoldsOnlyWhenNoAccountHasRoom(t *testing.T) {
	ctx := context.Background()
	now := func() time.Time { return roomAt }
	pacing := paceConfig{target: 0.95, soon: 3 * time.Hour}
	var all []dispatch.Record
	readingsOn := func(_ context.Context, account string) ([]dispatch.Record, error) {
		if account == "" {
			return all, nil
		}
		return ofAccount(all, account), nil
	}
	l := meter.Logged{Held: "c", Placing: "a", Placeable: []string{"a", "c", "b"}, Accounts: map[string]meter.LoggedAccount{
		"a": roomStanding(0.1, 0.39), "b": roomStanding(0, 0), "c": roomStanding(0, 0)}}
	hold := queueHoldOf(readingsOn, func(context.Context) (meter.Logged, error) { return l, nil }, pacing, 0.85, now, false)

	// As seen: a ahead of its line, c and b at nothing.
	if held, why := hold(ctx, "plain"); held {
		t.Errorf("held while c and b have room: %s", why)
	}
	// Every account over its line, or at the five-hour ceiling.
	l.Accounts["b"], l.Accounts["c"] = roomStanding(0, 0.5), roomStanding(0.9, 0)
	held, why := hold(ctx, "plain")
	for _, want := range []string{
		"no account a new session may be placed on has room: ",
		"the seven-day window of account a is at 39%, ahead of its line",
		"the five-hour window of account c is at 90%, at the ceiling",
		"the seven-day window of account b is at 50%, ahead of its line",
	} {
		if !held || !strings.Contains(why, want) {
			t.Errorf("no account with room: held=%v, %q lacks %q", held, why, want)
		}
	}
	// An account never read does not end the pacing while another's
	// standing is known (its credential may never work); where none is
	// known, nothing is held, as before.
	l.Placeable = []string{"a", "c", "b", "d"}
	if held, why := hold(ctx, "plain"); !held || !strings.Contains(why, "account d has never been read, and is not counted") {
		t.Errorf("d, never read, among accounts known to have no room: held=%v %q", held, why)
	}
	l.Placeable = []string{"d", "e"}
	if held, why := hold(ctx, "plain"); held {
		t.Errorf("no account of the list known: %s", why)
	}
	l.Placeable = []string{"a", "c", "b"}

	// A model refused on one account and not on another: admitted; refused
	// on every one, held, saying where.
	week := roomWeekEnds.Unix()
	refused := fmt.Sprintf(`"rate_limit_info":null,"refused":{"limit":"seven_day_strong","resets_at":%d,"message":"limit"}`, week)
	l.Accounts["b"], l.Accounts["c"] = roomStanding(0, 0), roomStanding(0, 0)
	l.Accounts["a"] = roomStanding(0, 0)
	all = []dispatch.Record{roomReading(1, "a", "strong", refused)}
	if held, why := hold(ctx, "strong"); held {
		t.Errorf("strong refused on a alone: %s", why)
	}
	all = []dispatch.Record{roomReading(1, "a", "strong", refused), roomReading(2, "b", "strong", refused), roomReading(3, "c", "strong", refused)}
	if held, why := hold(ctx, "strong"); !held || !strings.Contains(why, "on account a, strong is refused") || !strings.Contains(why, "on account c, strong is refused") {
		t.Errorf("strong refused everywhere: held=%v %q", held, why)
	}
	// A model whose list the meter gave apart is judged by that list.
	l.PlaceableOf = map[string][]string{"strong": {"b"}}
	all = []dispatch.Record{roomReading(2, "b", "strong", refused)}
	if held, why := hold(ctx, "strong"); !held || strings.Contains(why, "no account") || !strings.Contains(why, "strong is refused") {
		t.Errorf("strong, which may go to b alone: held=%v %q", held, why)
	}
	l.PlaceableOf, all = nil, nil

	// No account has room by the bindings' rule: the one they fall back
	// to is judged and the item held, whatever the queue's own ceiling
	// says (here higher than the bindings'), saying so.
	l.Placeable, l.PlaceableNone = []string{"a"}, []string{""}
	l.Accounts["a"] = roomStanding(0.87, 0.1)
	hold90 := queueHoldOf(readingsOn, func(context.Context) (meter.Logged, error) { return l, nil }, pacing, 0.9, now, false)
	if held, why := hold90(ctx, "plain"); !held || !strings.HasPrefix(why, "no account has room for a new session by the bindings' rule") || !strings.HasSuffix(why, "the one a session would go to is account a") {
		t.Errorf("no room by the bindings, a under the queue's ceiling: held=%v %q", held, why)
	}
	l.Accounts["a"] = roomStanding(0.95, 0.1)
	if held, why := hold90(ctx, "plain"); !held || !strings.Contains(why, "account a: the five-hour window of account a is at 95%") {
		t.Errorf("no room by the bindings, a at the queue's ceiling too: held=%v %q", held, why)
	}
	// Said of a session of any model; a model with a list of its own is
	// judged by its own.
	l.PlaceableOf = map[string][]string{"big": {"b"}}
	if held, why := hold90(ctx, "big"); held {
		t.Errorf("big, which has room on b: %s", why)
	}
	l.PlaceableOf, l.PlaceableNone = nil, nil

	// Bindings off: the account held alone, as before.
	l = meter.Logged{Held: "a", Accounts: map[string]meter.LoggedAccount{"a": roomStanding(0.1, 0.39), "b": roomStanding(0, 0), "c": roomStanding(0, 0)}}
	if held, why := hold(ctx, "plain"); !held || !strings.HasPrefix(why, "the seven-day window of account a is at 39%, ahead of its line to the weekly reset (34% now") {
		t.Errorf("bindings off, holding a: held=%v %q", held, why)
	}
	l.Held = "c"
	if held, why := hold(ctx, "plain"); held {
		t.Errorf("bindings off, holding c: %s", why)
	}
}

// TestR7TheAdmissionRuleAdmitsWhileAnAccountHasRoom: low-priority work
// held by the curve (ADR 0060) is admitted while one account a session of
// its first model may be placed on is on its line, and held, naming each,
// when none is. With one account, the rule is as before.
func TestR7TheAdmissionRuleAdmitsWhileAnAccountHasRoom(t *testing.T) {
	ctx := context.Background()
	week := roomWeekEnds.Unix()
	at := func(seq int64, account string, used float64) dispatch.Record {
		return roomReading(seq, account, "plain", fmt.Sprintf(`"rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":%g,"resetsAt":%d}}}`, used, week))
	}
	on := []accountReadings{{Account: "a", Readings: []dispatch.Record{at(1, "a", 0.39)}}, {Account: "c", Readings: []dispatch.Record{at(2, "c", 0)}}}
	rule := budgetRule{Below: 50, Mode: "curve", Target: 0.95, Soon: 3 * time.Hour, MaxAge: 2 * time.Hour, Now: func() time.Time { return roomAt },
		Readings: func(context.Context) ([]dispatch.Record, error) { return on[0].Readings, nil },
		Models:   func(context.Context, dispatch.TaskSpec) ([]string, error) { return []string{"plain"}, nil },
		Judged:   func(context.Context, string) ([]accountReadings, error) { return on, nil }}
	low := dispatch.TaskSpec{Class: "c", Priority: 10}
	if ok, why := rule.admit(ctx, low, nil); !ok {
		t.Errorf("a ahead of its line, c at nothing: held, %s", why)
	}
	on[1].Readings = []dispatch.Record{at(2, "c", 0.6)}
	if ok, why := rule.admit(ctx, low, nil); ok || !strings.Contains(why, "account a: the seven-day window is at 39%") || !strings.Contains(why, "account c: the seven-day window is at 60%") {
		t.Errorf("both ahead: admitted=%v %q", ok, why)
	}
	// An account with no reading is not counted while another has one.
	on = append(on, accountReadings{Account: "d"})
	if ok, why := rule.admit(ctx, low, nil); ok || !strings.Contains(why, "account d: no reading of it, and it is not counted") {
		t.Errorf("d, never read, beside a and c ahead: admitted=%v %q", ok, why)
	}
	on = on[:2]
	// Nor one read last three hours ago, in either mode.
	old := at(2, "c", 0)
	old.Time = roomAt.Add(-3 * time.Hour)
	on[1].Readings = []dispatch.Record{old}
	for _, mode := range []string{"curve", "threshold"} {
		rule.Mode, rule.Above = mode, 0.3
		if ok, why := rule.admit(ctx, low, nil); ok || !strings.Contains(why, "account c: no reading of it lately") {
			t.Errorf("%s: c long unread beside a ahead: admitted=%v %q", mode, ok, why)
		}
	}
	// Nor one read lately only of a window the rule does not read (another
	// model's own), its shared week three hours old.
	other := roomReading(3, "c", "other", fmt.Sprintf(`"rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day_overage_included":{"utilization":0.1,"resetsAt":%d}}}`, week))
	on[1].Readings = []dispatch.Record{old, other}
	for _, mode := range []string{"curve", "threshold"} {
		rule.Mode = mode
		if ok, why := rule.admit(ctx, low, nil); ok || !strings.Contains(why, "account c: no reading of it lately") {
			t.Errorf("%s: c read lately only of another model's window: admitted=%v %q", mode, ok, why)
		}
	}
	rule.Mode = "curve"
	// One account: as before, its reason as it was.
	on = on[:1]
	if ok, why := rule.admit(ctx, low, nil); ok || !strings.HasPrefix(why, "the seven-day window is at 39%") {
		t.Errorf("one account: admitted=%v %q", ok, why)
	}
}

// TestR7TheGateAndTheBindingsAgree: what the meter's bindings say of where
// a new session may go reaches the queue and the admission rule as the
// same accounts, by model, and the account a session is placed on is
// always among them; an account the bindings would not use (its week
// spent) is not judged.
func TestR7TheGateAndTheBindingsAgree(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		os.WriteFile(filepath.Join(dir, meter.AccountPrefix+n), []byte("cred-"+n+"\n"), 0o600)
	}
	accounts := &meter.Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	now := roomAt
	b := &meter.Bindings{Names: accounts.Names, Live: true, Order: []string{"a"}, Now: func() time.Time { return now }}
	b.Restore(nil, nil)
	read := func(account, model string, five, week float64, own map[string]float64) {
		li := meter.LimitInfo{Status: "allowed", Windows: map[string]meter.Window{
			"five_hour": {Utilization: five, ResetsAt: now.Add(2 * time.Hour).Unix(), Status: "allowed"},
			"seven_day": {Utilization: week, ResetsAt: roomWeekEnds.Unix(), Status: "allowed"}}}
		for n, u := range own {
			li.Windows[n] = meter.Window{Utilization: u, ResetsAt: roomWeekEnds.Unix(), Status: "allowed"}
		}
		b.Answered(meter.Answered{Model: model, Actual: account, Status: 200, Info: li, Said: true, Sent: b.Sent()})
	}
	read("a", "plain", 0.1, 0.39, nil)
	read("b", "plain", 0, 0, nil)
	read("c", "big", 0, 0, map[string]float64{"seven_day_big": 0.99})
	read("d", "plain", 0, 0.99, nil) // its week spent: the bindings place nothing there

	s := &api.Server{Store: emptyLog{}, Tokens: map[string]api.Role{"m": api.RoleMeter}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
	if err := seedAccounts(context.Background(), accounts, dispatcher, "live", b.Placement, nil); err != nil {
		t.Fatal(err)
	}
	var l meter.Logged
	withPlacement(s, &l)
	p := b.Placement()
	for _, model := range []string{"", "plain", "big"} {
		gate, bound := judgedAccounts(l, model)
		rule, live := s.PlaceableOf(model)
		if !bound || !live || !slices.Equal(gate, rule) {
			t.Errorf("%q: the queue judges %v, the admission rule %v", model, gate, rule)
		}
		if slices.Contains(gate, "d") {
			t.Errorf("%q: d, where the bindings place nothing, is judged: %v", model, gate)
		}
		to := p.To
		if o := p.Of[model]; o != "" {
			to = o
		}
		if len(gate) == 0 || gate[0] != to {
			t.Errorf("%q: placed on %s, judged %v", model, to, gate)
		}
	}
	if gate, _ := judgedAccounts(l, "big"); slices.Contains(gate, "c") {
		t.Errorf("big, whose own limit is spent on c: %v", gate)
	}
	if l.PlaceableNone != nil {
		t.Errorf("no room said while a, b and c have it: %v", l.PlaceableNone)
	}
	// Every account full: said, and reaches the queue.
	read("a", "plain", 0.9, 0.39, nil)
	read("b", "plain", 0.9, 0, nil)
	read("c", "plain", 0.9, 0, nil)
	if err := seedAccounts(context.Background(), accounts, dispatcher, "live", b.Placement, nil); err != nil {
		t.Fatal(err)
	}
	l = meter.Logged{}
	withPlacement(s, &l)
	if !meter.NoRoomFor("plain", l.PlaceableOf, l.PlaceableNone) || len(l.Placeable) != 1 || l.Placeable[0] != l.Placing {
		t.Errorf("every account full: %+v", l)
	}
}

// emptyLog is a log with nothing in it, of which only Last is asked.
type emptyLog struct{ api.Store }

func (emptyLog) Last(context.Context, string, int) ([]dispatch.Record, error) { return nil, nil }
