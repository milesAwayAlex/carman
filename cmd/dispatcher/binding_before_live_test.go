package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

func heldOfTwo(t *testing.T, held string, heldFor map[string]string) *meter.Accounts {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &meter.Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	accounts.Seed(meter.Logged{Held: held, HeldAt: time.Now().Add(-24 * time.Hour), For: heldFor})
	return accounts
}

// TestR10LiveAgainAfterOffMovesNobody: bindings that decided, were off for
// a while and decide again. The last table the log holds is the one they
// kept then (a meter with bindings off keeps none): its bindings have
// lapsed, and the sessions at work, all on the account held, are bound
// where they are and not placed anew by the order. So after a shadow
// between, whose table says only where they would have been.
func TestR10LiveAgainAfterOffMovesNobody(t *testing.T) {
	const model = "claude-fable-5-2"
	ask := func(b *meter.Bindings, session, agent string) string {
		return b.Ask(meter.Asked{Session: session, Agent: agent, Model: model, Message: true, Hour: true, Actual: "b"})
	}
	now := time.Now()
	then := now.Add(-6 * time.Hour)
	active := map[string]api.ActiveSession{
		"at-work": {Last: now.Add(-time.Minute), Agent: "desk", Model: model},
		"its-own": {Last: now.Add(-time.Minute), Agent: "job", Model: model},
		"bound":   {Last: now.Add(-time.Minute), Agent: "desk", Model: model},
	}
	accounts := heldOfTwo(t, "b", map[string]string{"job": "a"})
	var told []meter.Would
	b := &meter.Bindings{Names: accounts.Names, Live: true, Wait: true, Order: []string{"a"}, Told: func(w meter.Would) { told = append(told, w) }}
	takeUp(b, api.KeptBindings{Active: active, Table: &meter.BindingTable{At: then, Live: true, Bindings: []meter.Bound{
		{Session: "then", Account: "a", Model: model, Placed: then, Last: then},
		// One the table binds, and that is at work: it stays where the table has it.
		{Session: "bound", Account: "a", Model: model, Placed: now.Add(-20 * time.Minute), Last: now.Add(-20 * time.Minute)},
	}}}, accounts)
	if to := ask(b, "at-work", "desk"); to != "b" {
		t.Errorf("bindings decide again after six hours off: a session at work on the account held (b) goes out on %s", to)
	}
	if s, _ := b.Bound("its-own"); s.Account != "a" {
		t.Errorf("a session of an agent an account is held for is bound to %q, not that account", s.Account)
	}
	if to := ask(b, "bound", "desk"); to != "a" {
		t.Errorf("a session the table binds goes out on %s", to)
	}
	if to := ask(b, "new", "desk"); to != "a" {
		t.Errorf("a session new after that is placed on %s, not by the order", to)
	}
	kinds := ""
	for _, w := range told {
		kinds += fmt.Sprintf("%s %s>%s (%d); ", w.Kind, w.From, w.To, w.Requests)
	}
	if !strings.HasPrefix(kinds, "adopted >a (1); adopted >b (1); placed") {
		t.Errorf("told: %s", kinds)
	}

	// With a shadow between.
	b = &meter.Bindings{Names: accounts.Names, Live: true, Wait: true, Order: []string{"a"}}
	takeUp(b, api.KeptBindings{Active: active, Table: &meter.BindingTable{At: now.Add(-time.Minute), Bindings: []meter.Bound{
		{Session: "at-work", Account: "a", Model: model, Placed: now.Add(-time.Hour), Last: now.Add(-time.Minute)}}}}, accounts)
	if to := ask(b, "at-work", "desk"); to != "b" {
		t.Errorf("going live after a shadow: a session at work on b goes out on %s", to)
	}

	// In shadow nothing is adopted: the table is taken as it is.
	b = &meter.Bindings{Names: accounts.Names, Wait: true, Order: []string{"a"}}
	takeUp(b, api.KeptBindings{Active: active, Table: &meter.BindingTable{At: then, Bindings: []meter.Bound{{Session: "then", Account: "a", Model: model, Placed: then, Last: then}}}}, accounts)
	if _, bound := b.Bound("at-work"); bound {
		t.Error("a shadow adopted a session")
	}
}

// TestR10TheAccountHeldIsHeardBeforeWhatWasKeptIsTakenUp: a meter that
// starts while the dispatcher does not answer holds the first account by
// name until it hears the log's word. What was kept is taken up only after
// that word: the sessions at work are bound to the account the log says is
// held, which is the one they are on.
func TestR10TheAccountHeldIsHeardBeforeWhatWasKeptIsTakenUp(t *testing.T) {
	const model = "claude-fable-5-2"
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"b"), []byte("cred-b\n"), 0o600)
	accounts := &meter.Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	if accounts.Held() != "a" {
		t.Fatalf("before the log's word the meter holds %s", accounts.Held())
	}
	answers := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !answers {
			http.Error(w, "not yet", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/v1/meter/accounts":
			json.NewEncoder(w).Encode(meter.Logged{Held: "b", HeldAt: time.Now().Add(-time.Hour)})
		case "/v1/meter/bindings":
			json.NewEncoder(w).Encode(api.KeptBindings{Active: map[string]api.ActiveSession{"at-work": {Last: time.Now().Add(-time.Minute), Agent: "desk", Model: model}}})
		}
	}))
	defer srv.Close()
	dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
	b := &meter.Bindings{Names: accounts.Names, Live: true, Wait: true, Order: []string{"a"}}
	accounts.Told = b.Gather
	heard := func(ctx context.Context) error {
		return seedAccounts(ctx, accounts, dispatcher, "live", nil, nil, b.Seed)
	}
	if _, err := takeUpFrom(context.Background(), b, dispatcher, accounts, heard); err == nil || b.Taken() {
		t.Fatalf("taken up from a dispatcher that does not answer: %v", err)
	}
	answers = true
	if _, err := takeUpFrom(context.Background(), b, dispatcher, accounts, heard); err != nil || !b.Taken() {
		t.Fatalf("not taken up: %v", err)
	}
	if s, _ := b.Bound("at-work"); s.Account != "b" {
		t.Errorf("a session at work on the account the log says is held (b) is bound to %q", s.Account)
	}
}

// TestR10AnItemIsJudgedByTheAccountItsOwnSessionGoesTo: where sessions
// are bound to accounts, a session of a model whose own limit is spent on
// the account the others are placed on goes to another, and the queue's
// holds and the admission rule judge an item of that model by that
// account: its readings, and its windows.
func TestR10AnItemIsJudgedByTheAccountItsOwnSessionGoesTo(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	week := now.Add(100 * time.Hour).Unix()
	reading := func(seq int64, account, model, data string) dispatch.Record {
		return dispatch.Record{Seq: seq, Event: dispatch.Event{Type: TypeUsageObserved, Subject: model, Time: now.Add(-10 * time.Minute),
			Data: json.RawMessage(fmt.Sprintf(`{"model":%q,"account":%q,%s}`, model, account, data))}}
	}
	// Account a refuses strong for its own week; account b answers it.
	all := []dispatch.Record{
		reading(1, "a", "strong", fmt.Sprintf(`"rate_limit_info":null,"refused":{"limit":"seven_day_strong","resets_at":%d,"message":"limit"}`, week)),
		reading(2, "b", "strong", fmt.Sprintf(`"rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.1,"resetsAt":%d}}}`, week)),
		reading(3, "a", "plain", fmt.Sprintf(`"rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.1,"resetsAt":%d}}}`, week)),
	}
	logged := meter.Logged{Held: "b", Placing: "a", PlacingOf: map[string]string{"strong": "b"}, Accounts: map[string]meter.LoggedAccount{
		"a": {Stood: meter.Stood{FiveHour: meter.Window{Utilization: 0.9, ResetsAt: now.Add(2 * time.Hour).Unix()}, SevenDay: meter.Window{Utilization: 0.1, ResetsAt: week}, At: now}},
		"b": {Stood: meter.Stood{SevenDay: meter.Window{Utilization: 0.1, ResetsAt: week}, At: now}, NoFiveHour: true},
	}}
	placing := func(model string) string {
		if to := logged.PlacingOf[model]; to != "" {
			return to
		}
		return logged.Placing
	}
	var asked []string
	readingsOf := func(_ context.Context, model string) ([]dispatch.Record, error) {
		asked = append(asked, model)
		return ofAccount(all, placing(model)), nil
	}
	readingsOn := func(_ context.Context, account string) ([]dispatch.Record, error) {
		return ofAccount(all, account), nil
	}
	hold := queueHoldOf(readingsOn, func(context.Context) (meter.Logged, error) { return logged, nil }, paceConfig{target: 0.95, soon: time.Hour}, 0.85, func() time.Time { return now }, false)
	if held, why := hold(ctx, "strong"); held {
		t.Errorf("an item of strong, whose session goes to b (which answers it, with room): held, %s", why)
	}
	if held, why := hold(ctx, "plain"); !held || !strings.Contains(why, "of account a") {
		t.Errorf("an item of plain, whose session goes to a (five-hour at 90%%): held=%v %q", held, why)
	}
	// Said of no model, strong is judged by a, which refuses it.
	logged.PlacingOf = nil
	if held, why := hold(ctx, "strong"); !held || !strings.Contains(why, "strong is refused") {
		t.Errorf("with nothing said of strong, judged by a: held=%v %q", held, why)
	}

	// The admission rule asks for the readings of its task's first model.
	logged.PlacingOf = map[string]string{"strong": "b"}
	asked = nil
	rule := budgetRule{Below: 50, Above: 0.9, MaxAge: 2 * time.Hour, Now: func() time.Time { return now },
		Readings:   func(ctx context.Context) ([]dispatch.Record, error) { return readingsOf(ctx, "") },
		ReadingsOf: readingsOf,
		Models: func(_ context.Context, task dispatch.TaskSpec) ([]string, error) {
			if task.Class == "no-ladder" {
				return nil, nil
			}
			return []string{task.Class, "plain"}, nil
		}}
	if ok, why := rule.admit(ctx, dispatch.TaskSpec{Class: "strong", Priority: 60}, nil); !ok {
		t.Errorf("a task whose ladder starts with strong, which its account answers: not admitted, %s", why)
	}
	rule.admit(ctx, dispatch.TaskSpec{Class: "no-ladder", Priority: 60}, nil)
	if strings.Join(asked, ",") != "strong," {
		t.Errorf("the readings asked for: %q", asked)
	}
	logged.PlacingOf = nil
	if ok, why := rule.admit(ctx, dispatch.TaskSpec{Class: "strong", Priority: 60}, nil); ok || !strings.Contains(why, "strong, the first model of this task's ladder, is refused") {
		t.Errorf("with nothing said of strong: admitted=%v %q", ok, why)
	}
}

// TestR10ARejectedStandingThatWasAnswered: what the installation's log
// holds of 2026-12-03. The proxy's readings of account a said rejected
// from 18:40 to 18:55 (the five-hour window) and from 20:01 (one model's
// weekly allowance), and none carried the mark of a refusal (a 429): the
// API answered each, on extra usage. The replay says so, the rule rests
// the account all the same, and the standing reads "over its limit", not
// "refused". A reading the proxy marked as refused, and one a job
// recorded of a refused call, are refusals as before.
func TestR10ARejectedStandingThatWasAnswered(t *testing.T) {
	const (
		five = `{"status":"rejected","resetsAt":1796324400,"rateLimitType":"five_hour","utilization":1,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796324400,"status":"rejected"},"seven_day":{"utilization":0.48,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":0.77,"resetsAt":1796407200,"status":"allowed_warning"}}}`
		own  = `{"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","utilization":1,"unifiedWindows":{"five_hour":{"utilization":0.72,"resetsAt":1796342400,"status":"allowed"},"seven_day":{"utilization":0.6,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796407200,"status":"rejected"}}}`
	)
	// As the log has them: the proxy's, with no status and no mark.
	logged := func(at time.Time, model, info string, more string) api.Record {
		data := fmt.Sprintf(`{"model":%q,"rate_limit_info":%s,"agent":"desk","account":"a","seen":%q%s}`, model, info, at.Format(time.RFC3339Nano), more)
		return api.Record{Event: dispatch.Event{Type: TypeUsageObserved, Subject: model, Source: "meter/proxy", Time: at, Data: json.RawMessage(data)}}
	}
	day := func(h, m, s int) time.Time { return time.Date(2026, 12, 3, h, m, s, 0, time.UTC) }
	rs := []api.Record{
		logged(day(18, 40, 3), "claude-fable-5-2", five, ""),
		logged(day(18, 45, 5), "claude-fable-5-2", five, ""),
		logged(day(18, 55, 17), "claude-fable-5-2", five, ""),
		logged(day(20, 1, 20), "claude-fable-5-2", own, ""),
		logged(day(20, 34, 14), "claude-fable-5-2", own, ""),
	}
	out := strings.Join(replayLines(rs), "\n")
	for _, want := range []string{
		"2026-12-03 18:40:03 to 18:55:17, 3 such readings: account a answered past its limit, on extra usage, for five_hour",
		"2026-12-03 20:01:20 to 20:34:14, 2 such readings: account a answered past its limit, on extra usage, claude-fable-5-2 for its own limit (seven_day_overage_included): it rests for that model until 12-04 18:00 UTC",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the replay does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "account a refused") {
		t.Errorf("the replay calls an answer a refusal:\n%s", out)
	}
	// The same as the proxy records them now, and a real refusal beside them.
	rs = []api.Record{
		logged(day(18, 40, 3), "claude-fable-5-2", five, `,"code":200,"over":true`),
		logged(day(20, 1, 20), "claude-opus-5-5", five, `,"code":429,"refused":{"limit":"five_hour","resets_at":1796324400}`),
	}
	out = strings.Join(replayLines(rs), "\n")
	if !strings.Contains(out, "account a answered past its limit, on extra usage, for five_hour") {
		t.Errorf("a reading that says it was an answer:\n%s", out)
	}

	// An episode that ends in a real refusal, as the log has that day's
	// last: answered on extra usage from 20:01 and, at 21:58:13, refused
	// (the proxy's mark of a 429). The replay says both parts and when it
	// turned; it is one rest.
	refused := `,"refused":{"limit":"seven_day_overage_included","resets_at":1796407200,"message":"refused by the model's API (429), as seen at the egress proxy"}`
	rs = []api.Record{
		logged(day(20, 1, 20), "claude-fable-5-2", own, ""),
		logged(day(20, 34, 14), "claude-fable-5-2", own, ""),
		logged(day(21, 58, 7), "claude-fable-5-2", own, ""),
		logged(day(21, 58, 13), "claude-fable-5-2", own, refused),
	}
	lines := replayLines(rs)
	out = strings.Join(lines, "\n")
	if want := "2026-12-03 20:01:20 to 21:58:13, 4 readings: account a answered past its limit, on extra usage, 3 times, and refused from 21:58:13 (1 refusal), claude-fable-5-2 for its own limit (seven_day_overage_included): it rests for that model until 12-04 18:00 UTC"; len(lines) != 2 || !strings.Contains(out, want) {
		t.Errorf("an episode that ends in a refusal: want %q in\n%s", want, out)
	}
	// One that goes on into the next day says the day where it ended and
	// where it turned.
	rs = []api.Record{
		logged(day(20, 1, 20), "claude-fable-5-2", own, ""),
		logged(day(24+15, 7, 5), "claude-fable-5-2", own, refused),
	}
	if out, want := strings.Join(replayLines(rs), "\n"), "2026-12-03 20:01:20 to 12-04 15:07:05, 2 readings: account a answered past its limit, on extra usage, once, and refused from 12-04 15:07:05 (1 refusal),"; !strings.Contains(out, want) {
		t.Errorf("an episode that ends the day after: want %q in\n%s", want, out)
	}
	// Answered, refused, answered again (the spend cap raised mid-rest):
	// not "refused from", which would say it stayed so.
	rs = []api.Record{
		logged(day(20, 1, 20), "claude-fable-5-2", own, ""),
		logged(day(21, 58, 13), "claude-fable-5-2", own, refused),
		logged(day(22, 10, 0), "claude-fable-5-2", own, ""),
	}
	if out, want := strings.Join(replayLines(rs), "\n"), "account a answered past its limit, on extra usage, 2 times, and refused first at 21:58:13 (1 refusal),"; !strings.Contains(out, want) {
		t.Errorf("an episode answered again after a refusal: want %q in\n%s", want, out)
	}
	// And the other way about: refused, then answered (extra usage turned on).
	rs = []api.Record{
		logged(day(20, 1, 20), "claude-fable-5-2", own, refused),
		logged(day(20, 34, 14), "claude-fable-5-2", own, `,"code":200,"over":true`),
		logged(day(20, 40, 0), "claude-fable-5-2", own, `,"code":200,"over":true`),
	}
	if out, want := strings.Join(replayLines(rs), "\n"), "2026-12-03 20:01:20 to 20:40:00, 3 readings: account a refused once, and answered past its limit, on extra usage, from 20:34:14 (2 such readings), claude-fable-5-2 for its own limit"; !strings.Contains(out, want) {
		t.Errorf("an episode that begins with a refusal: want %q in\n%s", want, out)
	}

	// The standing, as dispatcher status says it.
	now := day(18, 50, 0)
	line := func(r api.Record) string {
		return strings.Join(modelLines(map[string]dispatch.Record{r.Subject: {Event: r.Event}}, now), "\n")
	}
	if got := line(logged(day(18, 45, 5), "claude-fable-5-2", five, "")); !strings.Contains(got, "OVER ITS LIMIT, answered on extra usage: five_hour, until 2026-12-03 19:00 UTC") {
		t.Errorf("a rejected standing of an answer: %s", got)
	}
	if got := line(logged(day(18, 45, 5), "claude-fable-5-2", five, `,"code":200,"over":true`)); !strings.Contains(got, "OVER ITS LIMIT") {
		t.Errorf("a reading that says it was an answer: %s", got)
	}
	if got := line(logged(day(18, 45, 5), "claude-fable-5-2", five, `,"code":429,"refused":{"limit":"five_hour","resets_at":1796324400}`)); !strings.Contains(got, "REFUSED: five_hour") {
		t.Errorf("a refusal: %s", got)
	}
	job := logged(day(18, 45, 5), "claude-fable-5-2", five, `,"refused":{"limit":"five_hour","resets_at":1796324400,"message":"limit"}`)
	job.Source = "agent/usage-reading"
	if got := line(job); !strings.Contains(got, "REFUSED: five_hour") {
		t.Errorf("a refused call a job recorded: %s", got)
	}

	// Whether the account has extra usage, and that it is in use, in the
	// standing and in the plan.
	records := func(rs ...api.Record) []dispatch.Record {
		var out []dispatch.Record
		for i, r := range rs {
			out = append(out, dispatch.Record{Seq: int64(i + 1), Event: r.Event})
		}
		return out
	}
	const room = `{"status":"allowed","overageStatus":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":1796324400,"status":"allowed"},"seven_day":{"utilization":0.39,"resetsAt":1796407200,"status":"allowed"}}}`
	before := records(logged(day(18, 7, 3), "claude-haiku-5-5", room, ""))
	if got := strings.Join(usageLines(before, now), "\n"); !strings.Contains(got, "extra usage: allowed (past a limit the API answers all the same, paid for apart from the plan)") {
		t.Errorf("an account with extra usage, under its limits:\n%s", got)
	}
	during := records(logged(day(18, 7, 3), "claude-haiku-5-5", room, ""), logged(day(18, 45, 5), "claude-fable-5-2", five, ""))
	if got := strings.Join(usageLines(during, now), "\n"); !strings.Contains(got, "EXTRA USAGE IN USE (paid for apart from the plan): past five-hour until 12-03 19:00 UTC, and answered all the same") {
		t.Errorf("an account past its five-hour window, answered:\n%s", got)
	}
	if got := strings.Join(usageLines(during, day(19, 0, 30)), "\n"); strings.Contains(got, "IN USE") || !strings.Contains(got, "extra usage: allowed") {
		t.Errorf("after the window's reset:\n%s", got)
	}
	off := records(logged(day(18, 7, 3), "claude-haiku-5-5", strings.Replace(room, `"overageStatus":"allowed"`, `"overageStatus":"rejected"`, 1), ""))
	if got := strings.Join(usageLines(off, now), "\n"); !strings.Contains(got, "extra usage: rejected (past a limit the API refuses)") {
		t.Errorf("an account without extra usage:\n%s", got)
	}
	if got := strings.Join(usageLines(records(logged(day(18, 7, 3), "claude-haiku-5-5", strings.Replace(room, `"overageStatus":"allowed",`, "", 1), "")), now), "\n"); strings.Contains(got, "extra usage") {
		t.Errorf("readings that say nothing of extra usage:\n%s", got)
	}
	// The queue's hold agrees: an item whose session would go to an
	// account past its limit and answered is held, as for one refused.
	held, why := queueHold(func(context.Context) ([]dispatch.Record, error) { return during, nil },
		func(context.Context) (meter.Logged, error) { return meter.Logged{}, nil }, paceConfig{target: 0.95, soon: time.Hour}, 0.85, func() time.Time { return now })(context.Background(), "claude-fable-5-2")
	if !held || !strings.Contains(why, "claude-fable-5-2 is past its limit (five_hour) and answered only on extra usage until 2026-12-03 19:00 UTC") {
		t.Errorf("an item of a model past its limit on the account it would go to: held=%v %q", held, why)
	}
	a := standingOf("a", records(logged(day(18, 7, 3), "claude-haiku-5-5", room, ""), logged(day(20, 1, 20), "claude-fable-5-2", own, "")), day(20, 30, 0), defaultPlan())
	if a.Extra != "allowed" || len(a.Past) != 1 || a.Past[0].String() != "claude-fable-5-2's own limit until 12-04 18:00 UTC" {
		t.Errorf("the plan's account: extra usage %q, past %v", a.Extra, a.Past)
	}
}

// TestR10ThePlanAdvisesNoAccountOnExtraUsage: an account that is past a
// limit and answered all the same is none to hold, however much room its
// week has: what goes out on it is paid for apart from the plan. The plan
// does not advise switching to it, advises leaving it where it is the one
// held and another has room, and counts it again after the limit's reset.
func TestR10ThePlanAdvisesNoAccountOnExtraUsage(t *testing.T) {
	now := time.Date(2026, 12, 3, 21, 22, 0, 0, time.UTC)
	c := defaultPlan()
	a := accountPlan{Name: "a", Known: true, Admits: true, Goes: true, Urgency: 0.116,
		Five: winAt{Used: 0.74, Reset: now.Add(3 * time.Hour)}, Week: winAt{Used: 0.6, Reset: now.Add(21 * time.Hour)},
		Extra: "allowed", Past: []pastLimit{{Limit: "claude-fable-5-2's own limit", Until: now.Add(21 * time.Hour)}}}
	b := accountPlan{Name: "b", Known: true, Admits: true, Goes: true, Urgency: 0.091, NoFive: true, Week: winAt{Used: 0.21, Reset: now.Add(69 * time.Hour)}}
	// As the installation stood: b held, a with more room an hour.
	if adv := choose([]accountPlan{a, b}, "b", 24*time.Hour, c); adv.Switch || adv.Account != "b" {
		t.Errorf("b held, a on extra usage: %+v", adv)
	}
	// a held: leave it.
	adv := choose([]accountPlan{a, b}, "a", 24*time.Hour, c)
	if !adv.Switch || adv.Account != "b" || adv.Rule != 4 || !strings.Contains(adv.Why, "account a is past claude-fable-5-2's own limit until 12-04 18:22 UTC and answered on extra usage") {
		t.Errorf("a held, on extra usage: %+v", adv)
	}
	// No other account to go to: it stays, and says why.
	full := b
	full.NoFive, full.Five = false, winAt{Used: 0.9, Reset: now.Add(time.Hour)}
	adv = choose([]accountPlan{a, full}, "a", 24*time.Hour, c)
	if adv.Switch || adv.Account != "a" || !strings.Contains(adv.Why, "answered on extra usage") {
		t.Errorf("a held on extra usage, b at its ceiling: %+v", adv)
	}
	// Without the mark it is as it was: a, by its room.
	a.Past = nil
	if adv := choose([]accountPlan{a, b}, "b", 24*time.Hour, c); !adv.Switch || adv.Account != "a" {
		t.Errorf("a not on extra usage: %+v", adv)
	}
}

// TestR10ThePlanAdvisesNoSwitchToAnAccountThatRefuses: as the installation
// stood on 2026-12-03 after 21:58 UTC. Account a had more room an hour
// than b, which was held, and a refused the strongest model until its
// week's reset (a real refusal, a 429, not an answer on extra usage). A
// refusal of one model's own week leaves a one to switch to (that model's
// sessions go out elsewhere) and the advice says it; a refusal of a shared
// window leaves it out until its reset, and says why. The account held is
// judged as before, refused or not.
func TestR10ThePlanAdvisesNoSwitchToAnAccountThatRefuses(t *testing.T) {
	now := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	c := defaultPlan()
	const own = `{"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","utilization":1,"unifiedWindows":{"five_hour":{"utilization":0.74,"resetsAt":1796342400,"status":"allowed"},"seven_day":{"utilization":0.6,"resetsAt":1796407200,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796407200,"status":"rejected"}}}`
	logged := func(at time.Time, more string) dispatch.Record {
		data := fmt.Sprintf(`{"model":"claude-fable-5-2","rate_limit_info":%s,"agent":"platform","account":"a","seen":%q%s}`, own, at.Format(time.RFC3339Nano), more)
		return dispatch.Record{Event: dispatch.Event{Type: TypeUsageObserved, Subject: "claude-fable-5-2", Source: "meter/proxy", Time: at, Data: json.RawMessage(data)}}
	}
	refusal := `,"refused":{"limit":"seven_day_overage_included","resets_at":1796407200,"message":"refused by the model's API (429), as seen at the egress proxy"}`
	// The readings as the log has them: answered at 21:58:07, refused at 21:58:13.
	read := standingOf("a", []dispatch.Record{logged(now.Add(-113*time.Second), ""), logged(now.Add(-107*time.Second), refusal)}, now, c)
	if len(read.Past) != 0 || len(read.Refused) != 1 || read.Refused[0].String() != "claude-fable-5-2's own limit until 12-04 18:00 UTC" {
		t.Fatalf("the plan's account after the refusal: past %v, refused %v", read.Past, read.Refused)
	}
	// Before the refusal it was answered: past, not refused.
	if was := standingOf("a", []dispatch.Record{logged(now.Add(-113*time.Second), "")}, now, c); len(was.Past) != 1 || len(was.Refused) != 0 {
		t.Errorf("the plan's account before the refusal: past %v, refused %v", was.Past, was.Refused)
	}
	// After the reset the refusal says nothing of now.
	if later := standingOf("a", []dispatch.Record{logged(now.Add(-107*time.Second), refusal)}, time.Unix(1796407200, 0).Add(time.Minute), c); len(later.Refused) != 0 {
		t.Errorf("after the reset: refused %v", later.Refused)
	}

	// An account whose answers carry no five-hour window, as the log has
	// account b on 2026-12-05: the model's own week is its latest
	// reading's all the same (it stood at an old reading's 24% while the
	// account refused the model at 100%), and the plan's line says refused.
	const noFive = `{"status":"rejected","resetsAt":1796580000,"rateLimitType":"seven_day_overage_included","utilization":1,"unifiedWindows":{"seven_day":{"utilization":0.54,"resetsAt":1796580000,"status":"allowed"},"seven_day_overage_included":{"utilization":1,"resetsAt":1796580000,"status":"rejected"}},"overageStatus":"rejected"}`
	early := time.Date(2026, 12, 5, 2, 21, 40, 0, time.UTC)
	withFive := strings.Replace(strings.Replace(own, `"utilization":1,"resetsAt":1796407200,"status":"rejected"}`, `"utilization":0.24,"resetsAt":1796580000,"status":"allowed"}`, 1), `"status":"rejected","resetsAt":1796407200,"rateLimitType":"seven_day_overage_included","utilization":1`, `"status":"allowed","resetsAt":1796580000,"rateLimitType":"seven_day","utilization":0.6`, 1)
	rb := func(at time.Time, info, more string) dispatch.Record {
		data := fmt.Sprintf(`{"model":"claude-fable-5-2","rate_limit_info":%s,"agent":"platform","account":"b","seen":%q%s}`, info, at.Format(time.RFC3339Nano), more)
		return dispatch.Record{Event: dispatch.Event{Type: TypeUsageObserved, Subject: "claude-fable-5-2", Source: "meter/proxy", Time: at, Data: json.RawMessage(data)}}
	}
	sb := standingOf("b", []dispatch.Record{rb(early.Add(-30*time.Hour), withFive, `,"code":200`),
		rb(early, noFive, `,"code":429,"refused":{"limit":"seven_day_overage_included","resets_at":1796580000}`)}, early.Add(time.Hour), c)
	if got := sb.Own["claude-fable-5-2"]; got.Used != 1 || !sb.NoFive || len(sb.Refused) != 1 {
		t.Errorf("an account with no five-hour window: the model's own week %+v, refused %v", got, sb.Refused)
	}
	sb.Held = true
	if got := strings.Join(planLines(budgetPlan{At: early.Add(time.Hour), Config: c, Accounts: []accountPlan{sb}}), "\n"); !strings.Contains(got, "claude-fable-5-2's own week 100%; REFUSED at claude-fable-5-2's own limit until 12-06 18:00 UTC") {
		t.Errorf("the plan's line of it:\n%s", got)
	}

	a := accountPlan{Name: "a", Known: true, Admits: true, Goes: true, Urgency: 0.116,
		Five: winAt{Used: 0.74, Reset: now.Add(3 * time.Hour)}, Week: winAt{Used: 0.6, Reset: now.Add(20 * time.Hour)}, Refused: read.Refused}
	b := accountPlan{Name: "b", Known: true, Admits: true, Goes: true, Urgency: 0.091, NoFive: true, Week: winAt{Used: 0.22, Reset: now.Add(68 * time.Hour)}}
	// b held: a refuses only Fable's own week. Its other models are
	// answered and Fable's sessions go out elsewhere, so a is still one to
	// switch to by its room, and the advice says what it refuses.
	adv := choose([]accountPlan{a, b}, "b", 24*time.Hour, c)
	if !adv.Switch || adv.Account != "a" || !strings.Contains(adv.Why, "account a refuses claude-fable-5-2's own limit until 12-04 18:00 UTC (that model's sessions go out elsewhere)") {
		t.Errorf("b held, a refusing one model's own week: %+v", adv)
	}
	// Without the refusal it is as it was, and nothing is said of one.
	free := a
	free.Refused = nil
	if adv := choose([]accountPlan{free, b}, "b", 24*time.Hour, c); !adv.Switch || adv.Account != "a" || strings.Contains(adv.Why, "refuse") {
		t.Errorf("a not refusing: %+v", adv)
	}
	// a held and refusing: judged as before, and nothing is said of it.
	if adv := choose([]accountPlan{a, b}, "a", 24*time.Hour, c); adv.Switch || adv.Account != "a" || strings.Contains(adv.Why, "refuse") {
		t.Errorf("a held, refusing: %+v", adv)
	}
	// A shared window refused: nothing is answered on a, so it is none to
	// switch to until its reset, whatever its room, and the advice says so.
	shared := a
	shared.Refused = []pastLimit{{Limit: "five-hour", Until: now.Add(3 * time.Hour)}}
	adv = choose([]accountPlan{shared, b}, "b", 24*time.Hour, c)
	if adv.Switch || adv.Account != "b" || adv.Rule != 3 || !strings.Contains(adv.Why, "account a is at five-hour until 12-04 01:00 UTC and refused there: none to switch to until then") {
		t.Errorf("b held, a refusing its five-hour window: %+v", adv)
	}
	// b held at its ceiling and a refusing a shared window: nowhere to go, said once.
	full := b
	full.NoFive, full.Five = false, winAt{Used: 0.9, Reset: now.Add(time.Hour)}
	adv = choose([]accountPlan{shared, full}, "b", 24*time.Hour, c)
	if adv.Switch || adv.Account != "b" || adv.Rule != 4 || strings.Count(adv.Why, "refused there") != 1 || !strings.Contains(adv.Why, "only work that cannot wait") {
		t.Errorf("b at its ceiling, a refusing its five-hour window: %+v", adv)
	}
	// b at its ceiling and a refusing only Fable's own week: a, by rule 4.
	if adv := choose([]accountPlan{a, full}, "b", 24*time.Hour, c); !adv.Switch || adv.Account != "a" || adv.Rule != 4 || !strings.Contains(adv.Why, "refuses claude-fable-5-2's own limit") {
		t.Errorf("b at its ceiling, a refusing one model's own week: %+v", adv)
	}
}
