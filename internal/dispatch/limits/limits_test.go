package limits

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"carman/internal/testenv"
)

// TestMain: the tests begin with the variables of the platform's clients
// cleared, so that none reaches the installation they are run beside.
func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

var t0 = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6*math.Max(1, math.Abs(b)) }

func TestR7DollarsAtListPrice(t *testing.T) {
	tok := map[string]int64{"input_tokens": 1_000_000, "output_tokens": 1_000_000, "cache_read_input_tokens": 10_000_000,
		"cache_creation_input_tokens": 3_000_000, "cache_creation.ephemeral_1h_input_tokens": 2_000_000}
	// Opus: 4 + 20 + 1M at the 5m price 5 + 2M at the 1h price 8 + 10M reads at 0.20.
	if got := Dollars("claude-opus-5-5", tok, nil); !near(got, 4+20+5+16+2) {
		t.Fatalf("opus: %v", got)
	}
	// Fable is twice the price except for cache reads, which cost the same.
	if got := Dollars("claude-fable-5-2", tok, nil); !near(got, 8+40+10+32+2) {
		t.Fatalf("fable: %v", got)
	}
	// An id the table does not know is priced as its family, and a family
	// it does not know as the strongest: never as free.
	if a, b := Dollars("claude-fable-9-9", tok, nil), Dollars("claude-fable-5-2", tok, nil); !near(a, b) {
		t.Fatalf("unknown fable: %v, %v", a, b)
	}
	if a, b := Dollars("mystery", tok, nil), Dollars("claude-fable-5-2", tok, nil); !near(a, b) {
		t.Fatalf("unknown family: %v, %v", a, b)
	}
	own, err := ParsePrices("claude-opus-5-5=1/2/3/4/5")
	if err != nil {
		t.Fatal(err)
	}
	if got := Dollars("claude-opus-5-5", map[string]int64{"output_tokens": 1_000_000}, own); !near(got, 2) {
		t.Fatalf("the installation's price: %v", got)
	}
	if _, err := ParsePrices("claude-opus-5-5=1/2/3"); err == nil {
		t.Fatal("a price of three parts was taken")
	}
}

// read makes readings of one window at the given hours and utilizations.
func read(account, window, model string, resets time.Time, at []float64, used []float64) []Reading {
	var out []Reading
	for i := range at {
		out = append(out, Reading{At: t0.Add(time.Duration(at[i] * float64(time.Hour))), Account: account, Window: window, Model: model,
			Used: used[i], Resets: resets, Status: "allowed"})
	}
	return out
}

func spend(account, model string, hour, dollars float64) Spend {
	return Spend{At: t0.Add(time.Duration(hour * float64(time.Hour))), Account: account, Model: model, Dollars: dollars}
}

func TestR7EstimatePricesAPointPerAccountAndModel(t *testing.T) {
	week := t0.Add(5 * 24 * time.Hour)
	var rs []Reading
	// Account x: 40 points of its shared week for $400; its strongest
	// model's own week 50 points for the $300 that model spent.
	rs = append(rs, read("x", "seven_day", "", week, []float64{1, 2, 3}, []float64{0.10, 0.30, 0.50})...)
	rs = append(rs, read("x", "seven_day_overage_included", "claude-fable-5-2", week, []float64{1, 3}, []float64{0.20, 0.70})...)
	// Account y: the same spending moves its week half as much.
	rs = append(rs, read("y", "seven_day", "", week, []float64{1, 3}, []float64{0.10, 0.30})...)
	ss := []Spend{spend("x", "claude-fable-5-2", 1.5, 300), spend("x", "claude-opus-5-5", 2.5, 100), spend("y", "claude-opus-5-5", 2, 400),
		// Before the first reading and on no account: not counted.
		spend("x", "claude-opus-5-5", 0.5, 1000), spend("", "claude-opus-5-5", 2, 1000)}
	rates, resets := Estimate(rs, ss, t0.Add(4*time.Hour))
	if len(resets) != 0 {
		t.Fatalf("resets: %+v", resets)
	}
	x, ok := Of(rates, "x", "seven_day", "")
	if !ok || !near(x.PerPoint, 10) || !near(x.Points, 40) {
		t.Fatalf("x's week: %+v", x)
	}
	f, ok := Of(rates, "x", "seven_day_overage_included", "claude-fable-5-2")
	if !ok || !near(f.PerPoint, 6) {
		t.Fatalf("x's fable week, from fable's dollars alone: %+v", f)
	}
	y, ok := Of(rates, "y", "seven_day", "")
	if !ok || !near(y.PerPoint, 20) {
		t.Fatalf("y's week: %+v", y)
	}
	if x.Confidence != "medium" || y.Confidence != "medium" {
		t.Fatalf("confidence: %s, %s", x.Confidence, y.Confidence)
	}
	if !strings.Contains(x.Line(), "$10.00 a point") {
		t.Fatalf("line: %s", x.Line())
	}
}

func TestR7EstimateCutsAtResetsAndCaps(t *testing.T) {
	week := t0.Add(5 * 24 * time.Hour)
	var rs []Reading
	// A run to the cap, spending refused after it moves nothing; then the
	// utilization falls with the reset unchanged (a reset outside the
	// installation), and a new run is priced differently.
	rs = append(rs, read("x", "seven_day", "", week, []float64{1, 2, 3, 4}, []float64{0.0, 0.60, 1.0, 1.0})...)
	rs = append(rs, read("x", "seven_day", "", week, []float64{5, 6, 7}, []float64{0.0, 0.50, 1.0})...)
	ss := []Spend{spend("x", "claude-opus-5-5", 1.5, 600), spend("x", "claude-opus-5-5", 2.5, 400),
		spend("x", "claude-opus-5-5", 3.5, 5000), // after the cap: not counted
		spend("x", "claude-opus-5-5", 5.5, 1000), spend("x", "claude-opus-5-5", 6.5, 1000)}
	rates, resets := Estimate(rs, ss, t0.Add(8*time.Hour))
	if len(resets) != 1 || resets[0].From != 1.0 || resets[0].To != 0 || !resets[0].At.Equal(t0.Add(5*time.Hour)) {
		t.Fatalf("resets: %+v", resets)
	}
	r, _ := Of(rates, "x", "seven_day", "")
	// Before the reset: $1000 for 100 points, counted as 20 points ($200);
	// after it: $2000 for 100 points. The spread is of the new plan's
	// pieces only, so a steady new price is high confidence at once.
	if !near(r.Points, 120) || !near(r.Dollars, 2200) || r.Pieces != 2 || r.Spread > 0.1 || r.Confidence != "high" {
		t.Fatalf("rate: %+v", r)
	}
	// A new reset time starts a new run, with no reset recorded.
	rs2 := append(read("x", "five_hour", "", t0.Add(5*time.Hour), []float64{1, 2}, []float64{0.2, 0.9}),
		read("x", "five_hour", "", t0.Add(10*time.Hour), []float64{6, 7}, []float64{0.0, 0.1})...)
	_, resets = Estimate(rs2, nil, t0.Add(8*time.Hour))
	if len(resets) != 0 {
		t.Fatalf("a window's own reset is not a reset outside: %+v", resets)
	}
}

func TestR7EstimateByFamilyShowsWhereDollarsDiffer(t *testing.T) {
	end := t0.Add(5 * time.Hour)
	rs := append(read("x", "five_hour", "", end, []float64{0, 1}, []float64{0, 0.10}),
		read("x", "five_hour", "", end.Add(5*time.Hour), []float64{5, 6}, []float64{0, 0.10})...)
	ss := []Spend{spend("x", "claude-fable-5-2", 0.5, 20), spend("x", "claude-opus-5-5", 5.5, 10)}
	rates, _ := Estimate(rs, ss, t0.Add(7*time.Hour))
	r, _ := Of(rates, "x", "five_hour", "")
	if !near(r.ByFamily["fable"], 2) || !near(r.ByFamily["opus"], 1) || !near(r.PerPoint, 1.5) {
		t.Fatalf("by family: %+v", r)
	}
}

func TestR7AttributorFallsBackToBindingOrHeld(t *testing.T) {
	a := NewAttributor([]Held{{t0, "a"}, {t0.Add(10 * time.Hour), "b"}},
		[]Binding{{At: t0.Add(2 * time.Hour), Kind: "placed", Session: "s1", To: "c"},
			{At: t0.Add(4 * time.Hour), Kind: "held", To: "a"},
			{At: t0.Add(6 * time.Hour), Kind: "lapsed", Session: "s1"}},
		// Trial's agents on b from 1h to 3h; fable aside on c from 7h to 8h.
		[]AgentHold{{At: t0.Add(time.Hour), Account: "b", Agents: []string{"trial"}},
			{At: t0.Add(3 * time.Hour), Agents: []string{"trial"}, Release: true}},
		[]Aside{{At: t0.Add(7 * time.Hour), Model: "claude-fable-5-2", To: "c", Held: "a"},
			{At: t0.Add(8 * time.Hour), Model: "claude-fable-5-2", To: "a", Held: "a"},
			{At: t0.Add(9 * time.Hour), Model: "claude-fable-5-2", To: "c", Held: "a"}})
	for _, c := range []struct {
		h            float64
		agent, model string
		s            []string
		want         string
	}{{1, "desk", "", []string{"s1"}, "a"}, {3, "desk", "", []string{"s1"}, "c"}, {5, "desk", "", []string{"s1"}, "a"},
		{7, "desk", "", []string{"s1"}, "a"}, {3, "desk", "", []string{"s2"}, "a"}, {11, "desk", "", nil, "b"}, {-1, "desk", "", nil, ""},
		// An account held for named agents, by the first part of the name.
		{2, "trial/t1/agent", "", []string{"s1"}, "b"}, {3.5, "trial/t1/agent", "", nil, "a"},
		// A model sent aside, until it comes back or the account held changes.
		{7.5, "desk", "claude-fable-5-2", nil, "c"}, {7.5, "desk", "claude-opus-5-5", nil, "a"},
		{8.5, "desk", "claude-fable-5-2", nil, "a"}, {9.5, "desk", "claude-fable-5-2", nil, "c"}, {10.5, "desk", "claude-fable-5-2", nil, "b"}} {
		if got := a.Account(t0.Add(time.Duration(c.h*float64(time.Hour))), c.agent, c.model, c.s); got != c.want {
			t.Fatalf("at %vh, %s %s %v: %q, want %q", c.h, c.agent, c.model, c.s, got, c.want)
		}
	}
	// A session's requests of one model diverted to another account, and
	// back; a move of the session ends a diversion.
	d := NewAttributor([]Held{{t0, "a"}},
		[]Binding{{At: t0.Add(time.Hour), Kind: "placed", Session: "s1", To: "a"},
			{At: t0.Add(2 * time.Hour), Kind: "diverted", Session: "s1", Model: "claude-fable-5-2", To: "c"},
			{At: t0.Add(3 * time.Hour), Kind: "diverted", Session: "s1", Model: "claude-fable-5-2", To: "a"},
			{At: t0.Add(4 * time.Hour), Kind: "diverted", Session: "s1", Model: "claude-fable-5-2", To: "c"},
			{At: t0.Add(5 * time.Hour), Kind: "moved", Session: "s1", To: "b"}}, nil, nil)
	for _, c := range []struct {
		h     float64
		model string
		want  string
	}{{1.5, "claude-fable-5-2", "a"}, {2.5, "claude-fable-5-2", "c"}, {2.5, "claude-opus-5-5", "a"}, {3.5, "claude-fable-5-2", "a"},
		{4.5, "claude-fable-5-2", "c"}, {5.5, "claude-fable-5-2", "b"}} {
		if got := d.Account(t0.Add(time.Duration(c.h*float64(time.Hour))), "desk", c.model, []string{"s1"}); got != c.want {
			t.Fatalf("diverted, at %vh, %s: %q, want %q", c.h, c.model, got, c.want)
		}
	}
}

// paced is the readings and prices of one account's strongest-model week.
func paced(account string, used float64, resets time.Time, status string) ([]Reading, []Rate) {
	rs := []Reading{
		{At: t0.Add(-time.Hour), Account: account, Window: "seven_day_overage_included", Model: "claude-fable-5-2", Used: used, Resets: resets, Status: status},
		{At: t0.Add(-time.Hour), Account: account, Window: "seven_day", Used: used / 2, Resets: resets, Status: "allowed"},
	}
	rates := []Rate{{Account: account, Window: "seven_day_overage_included", Model: "claude-fable-5-2", PerPoint: 4},
		{Account: account, Window: "seven_day", PerPoint: 10}}
	return rs, rates
}

func TestR7PaceOpensUseAsTheWeekWouldGoUnspent(t *testing.T) {
	c := DefaultPace()
	// Early in the week, nothing spent: every use opens.
	rs, rates := paced("x", 0, t0.Add(6*24*time.Hour), "allowed")
	p := PaceOf(rs, nil, rates, t0, c)
	if p.Step != 3 || len(p.Uses) != 4 || !near(p.Accounts[0].Room, 99*4) || p.Fallback != "" {
		t.Fatalf("idle week: %+v", p)
	}
	// Far over its line: no more than reviews, though it would end short.
	rs, rates = paced("x", 0.70, t0.Add(6*24*time.Hour), "allowed")
	p = PaceOf(rs, nil, rates, t0, c)
	if p.Step != 1 || !strings.Contains(p.Accounts[0].Why, "over its line") {
		t.Fatalf("ahead of the line: %+v", p.Accounts[0])
	}
	// Near the reset with room it cannot spend in the time left at the
	// fastest rate (its five-hour window's price): open.
	rs, rates = paced("x", 0.70, t0.Add(3*time.Hour), "allowed")
	rs = append(rs, Reading{At: t0.Add(-time.Hour), Account: "x", Window: "five_hour", Used: 0.1, Resets: t0.Add(2 * time.Hour)})
	rates = append(rates, Rate{Account: "x", Window: "five_hour", PerPoint: 1})
	p = PaceOf(rs, nil, rates, t0, c)
	if p.Step != 3 || !p.Accounts[0].Near {
		t.Fatalf("near the reset: %+v", p.Accounts[0])
	}
	// Spending at a pace that reaches the target: decisions only.
	rs, rates = paced("x", 0.50, t0.Add(48*time.Hour), "allowed")
	rs = append([]Reading{{At: t0.Add(-25 * time.Hour), Account: "x", Window: "seven_day_overage_included", Model: "claude-fable-5-2",
		Used: 0.26, Resets: t0.Add(48 * time.Hour), Status: "allowed"}}, rs...)
	p = PaceOf(rs, nil, rates, t0, c)
	if p.Accounts[0].Step != 0 || p.Accounts[0].Shortfall >= c.Steps[0] {
		t.Fatalf("on pace: %+v", p.Accounts[0])
	}
}

func TestR7PaceFallsBackWhenRefused(t *testing.T) {
	c := DefaultPace()
	rs, rates := paced("x", 1.0, t0.Add(48*time.Hour), "rejected")
	p := PaceOf(rs, nil, rates, t0, c)
	if p.Step != -1 || p.Fallback != "claude-opus-5-5" || p.Room != 0 || !strings.Contains(p.Accounts[0].Why, "at once") || p.Why != "" {
		t.Fatalf("refused: %+v", p)
	}
	// No reading at all is said apart from no room.
	if q := PaceOf(nil, nil, nil, t0, c); q.Step != -1 || !strings.Contains(q.Why, "no reading") {
		t.Fatalf("no reading: %+v", q)
	}
	if l := strings.Join(p.Lines(), "\n"); !strings.Contains(l, "its work goes to claude-opus-5-5") {
		t.Fatalf("lines: %s", l)
	}
	// Another account with room keeps use open.
	rs2, rates2 := paced("y", 0, t0.Add(6*24*time.Hour), "allowed")
	p = PaceOf(append(rs, rs2...), nil, append(rates, rates2...), t0, c)
	if p.Step != 3 || p.Fallback != "" || p.Accounts[0].Account != "x" {
		t.Fatalf("one refused, one with room: %+v", p)
	}
	// A reset since the latest reading: a new window, with room.
	rs, rates = paced("x", 1.0, t0.Add(-30*time.Minute), "rejected")
	p = PaceOf(rs, nil, rates, t0, c)
	if p.Step != 3 || p.Accounts[0].Used != 0 || !p.Accounts[0].Resets.After(t0) {
		t.Fatalf("reset since: %+v", p.Accounts[0])
	}
}

func TestR7PaceLeavesTheSharedWeekToOtherModels(t *testing.T) {
	c := DefaultPace()
	rs, rates := paced("x", 0, t0.Add(6*24*time.Hour), "allowed")
	// Other models spent $100 an hour over the last day: over six days,
	// more than the shared week's $990 to the target.
	var ss []Spend
	for h := -24; h < 0; h++ {
		ss = append(ss, spend("x", "claude-opus-5-5", float64(h)+0.5, 100))
	}
	p := PaceOf(rs, ss, rates, t0, c)
	if p.Step != 0 || p.Room != 0 || p.SharedLeft != 0 || !strings.Contains(p.Why, "only decisions") {
		t.Fatalf("shared week spoken for: %+v", p)
	}
}

// An account whose shared week is not priced is not capped by the others'
// shared weeks, and the other models' spending on it is not taken off
// theirs (ADR 0105).
func TestR7PaceKeepsAnAccountWithoutASharedPriceApart(t *testing.T) {
	c := DefaultPace()
	rs, rates := paced("x", 0, t0.Add(6*24*time.Hour), "allowed")
	ry, ratesY := paced("y", 0, t0.Add(6*24*time.Hour), "allowed")
	// y's own window is priced, its shared week not.
	ratesY = ratesY[:1]
	var ss []Spend
	for h := -24; h < 0; h++ {
		ss = append(ss, spend("y", "claude-opus-5-5", float64(h)+0.5, 10))
	}
	p := PaceOf(append(rs, ry...), ss, append(rates, ratesY...), t0, c)
	if !near(p.Others, 0) || !near(p.Room, 2*99*4) || p.Step != 3 {
		t.Fatalf("y's spending taken off x, or y's room capped by x's week: room %v, others %v, step %d (%s)", p.Room, p.Others, p.Step, p.Why)
	}
}

// An account not read for a whole window is not counted, and one with no
// price opens no more than decisions: neither opens a use on room it does
// not show (ADR 0105).
func TestR7PaceCountsNoRoomItCannotSee(t *testing.T) {
	c := DefaultPace()
	rs, rates := paced("x", 1.0, t0.Add(48*time.Hour), "rejected")
	stale := Reading{At: t0.Add(-20 * 24 * time.Hour), Account: "z", Window: "seven_day_overage_included", Model: "claude-fable-5-2",
		Used: 0.5, Resets: t0.Add(-15 * 24 * time.Hour), Status: "allowed"}
	p := PaceOf(append(rs, stale), nil, rates, t0, c)
	if p.Step != -1 || p.Fallback != "claude-opus-5-5" || p.Room != 0 {
		t.Fatalf("x refused, z long unread: step %d, fallback %q, room %v", p.Step, p.Fallback, p.Room)
	}
	if z := p.Accounts[0]; z.Account != "z" || z.Step != -1 || !strings.Contains(z.Why, "not read") {
		t.Fatalf("z: %+v", z)
	}
	// Read lately, with no price: decisions, not every use.
	fresh, _ := paced("z", 0, t0.Add(6*24*time.Hour), "allowed")
	p = PaceOf(append(rs, fresh...), nil, rates, t0, c)
	if p.Step != 0 || p.Room != 0 {
		t.Fatalf("x refused, z with no price: step %d, room %v", p.Step, p.Room)
	}
}
