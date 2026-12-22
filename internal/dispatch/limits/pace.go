package limits

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// Uses are what the strongest model may be spent on, opened in this order
// as its weekly room is expected to go unspent (ADR 0105).
var Uses = []string{
	"decisions",                 // a task's decision child (ADR 0102)
	"reviews of costly changes", // a second review on the strongest model
	"hard work",                 // hard queue items, a build the default model failed
	"open",                      // any session, the directing one included
}

// PaceConfig says how the strongest model is paced.
type PaceConfig struct {
	// Family is the paced model's family (fable).
	Family string
	// Fallback is the work tier's model, or the tier name when the
	// installation's tiers are unavailable. This is a shadow report.
	Fallback string
	// Target is the utilization of its own window to reach by the reset.
	Target float64
	// Steps are the shortfalls, in points, that open uses 1, 2 and 3.
	Steps [3]float64
	// Near: use opens fully when the time left is at most Near times the
	// time the room takes to spend at the fastest rate the account allows.
	Near float64
	// Ahead: a window this many points over its line opens no more than
	// reviews, so that some of the week is kept for its later days.
	Ahead float64
	// RateSpan is how far back the window's rate is measured; OthersSpan
	// how far back the other models' spending is.
	RateSpan, OthersSpan time.Duration
}

// DefaultPace is the record's pacing of the strongest model.
func DefaultPace() PaceConfig {
	return PaceConfig{Family: "fable", Fallback: "work", Target: 0.99, Steps: [3]float64{5, 15, 30}, Near: 1.25, Ahead: 10,
		RateSpan: 24 * time.Hour, OthersSpan: week}
}

// AccountPace is where one account's room for the paced model stands.
type AccountPace struct {
	Account string    `json:"account"`
	Window  string    `json:"window"`
	Used    float64   `json:"used"`
	Resets  time.Time `json:"resets"`
	ReadAt  time.Time `json:"read_at"`
	// Line is where the window would be now on a straight line to the
	// target at its reset; Rate its points an hour lately; Projected where
	// it ends at that rate.
	Line      float64 `json:"line"`
	Rate      float64 `json:"rate"`
	Projected float64 `json:"projected"`
	// Shortfall is the target less the projection, in points.
	Shortfall float64 `json:"shortfall"`
	// RoomPoints are the points of its own window to the target.
	RoomPoints float64 `json:"room_points"`
	// PerPoint is the price of a point of its own window; zero unknown.
	PerPoint float64 `json:"per_point,omitempty"`
	// Shared is the dollars of the account's shared seven-day window to
	// the target; negative when not known.
	Shared float64 `json:"shared"`
	// Room is the dollars it can still spend on the account: its own
	// window's room at its price, capped by Shared; zero when neither price
	// is known.
	Room float64 `json:"room"`
	// Fastest is the most it can spend an hour on the account; Near says
	// the room can only just be spent in the time left.
	Fastest float64 `json:"fastest,omitempty"`
	Near    bool    `json:"near,omitempty"`
	Refused bool    `json:"refused,omitempty"`
	// Step is the last use it opens; -1 none (no room).
	Step int    `json:"step"`
	Why  string `json:"why"`
}

// Pace is the strongest model's pace over every account.
type Pace struct {
	At       time.Time     `json:"at"`
	Family   string        `json:"family"`
	Target   float64       `json:"target"`
	Accounts []AccountPace `json:"accounts"`
	// Room and Shortfall in dollars, summed over the accounts priced; the
	// room of those whose shared week is priced capped by SharedLeft.
	Room      float64 `json:"room"`
	Shortfall float64 `json:"shortfall"`
	// Shared is the shared weeks' dollars to the target over the accounts
	// where it is known; Others what the other models are expected to
	// spend by the resets, at their rate over OthersSpan, on whichever
	// account; SharedLeft the difference.
	Shared     float64 `json:"shared"`
	Others     float64 `json:"others"`
	SharedLeft float64 `json:"shared_left"`
	Why        string  `json:"why,omitempty"`
	// Step is the last use open on any account with room (decisions on
	// one not yet priced); -1 none, in which case its work goes to
	// Fallback.
	Step     int      `json:"step"`
	Uses     []string `json:"uses,omitempty"`
	Fallback string   `json:"fallback,omitempty"`
}

const week = 7 * 24 * time.Hour

// PaceOf works out the paced model's pace from the readings, the spending
// and the prices. It allows nothing: it says what would be allowed.
func PaceOf(rs []Reading, ss []Spend, rates []Rate, now time.Time, c PaceConfig) Pace {
	p := Pace{At: now, Family: c.Family, Target: c.Target, Step: -1}
	sp := NewSpends(ss)
	// The latest reading of each account's own window of the family, and
	// of its shared windows.
	type wk struct{ account, window string }
	own := map[string][]Reading{}
	latest := map[wk]Reading{}
	for _, r := range rs {
		if r.At.After(now) || r.Account == "" {
			continue
		}
		if r.Model != "" && Family(r.Model) == c.Family {
			own[r.Account] = append(own[r.Account], r)
		}
		if r.Model == "" {
			k := wk{r.Account, r.Window}
			if l, ok := latest[k]; !ok || !r.At.Before(l.At) {
				latest[k] = r
			}
		}
	}
	accounts := make([]string, 0, len(own))
	for a := range own {
		accounts = append(accounts, a)
	}
	sort.Strings(accounts)
	for _, a := range accounts {
		l := own[a]
		sort.SliceStable(l, func(i, j int) bool { return l[i].At.Before(l[j].At) })
		ap := paceAccount(a, l, latest[wk{a, "seven_day"}], latest[wk{a, "five_hour"}], sp, rates, now, c)
		p.Accounts = append(p.Accounts, ap)
	}
	sort.SliceStable(p.Accounts, func(i, j int) bool { return p.Accounts[i].Resets.Before(p.Accounts[j].Resets) })
	// The accounts whose shared week is priced are capped together by
	// what the other models leave of those weeks; the others, apart.
	var hours, capped, apart float64
	n := 0
	stepCapped, stepApart := -1, -1
	unshared := map[string]bool{}
	for _, ap := range p.Accounts {
		if ap.PerPoint > 0 {
			p.Shortfall += math.Min(ap.Shortfall*ap.PerPoint, ap.Room)
		}
		if ap.Shared < 0 {
			apart += ap.Room
			stepApart = max(stepApart, ap.Step)
			unshared[ap.Account] = true
			continue
		}
		capped += ap.Room
		stepCapped = max(stepCapped, ap.Step)
		p.Shared += ap.Shared
		if s7 := latest[wk{ap.Account, "seven_day"}]; s7.Resets.After(now) {
			hours += s7.Resets.Sub(now).Hours()
			n++
		}
	}
	// The other models' work can go to any account, so what they are
	// expected to spend is taken off the shared weeks together; not what
	// they spend on an account whose shared week is not counted.
	if n > 0 {
		others := slices.DeleteFunc(slices.Clone(ss), func(s Spend) bool { return unshared[s.Account] })
		p.Others = othersRate(others, c.Family, now, c.OthersSpan) * hours / float64(n)
		p.SharedLeft = math.Max(0, p.Shared-p.Others)
		capped = math.Min(capped, p.SharedLeft)
		if p.SharedLeft == 0 && stepCapped > 0 {
			stepCapped = 0
			if stepApart <= 0 {
				p.Why = fmt.Sprintf("the shared weeks' $%.0f to the target are expected to go to the other models' $%.0f: only decisions", p.Shared, p.Others)
			}
		}
	}
	p.Room = capped + apart
	p.Shortfall = math.Min(p.Shortfall, p.Room)
	p.Step = max(stepCapped, stepApart)
	if len(p.Accounts) == 0 {
		p.Why = "no reading of its own window on any account yet"
	}
	if p.Step < 0 {
		p.Fallback = c.Fallback
	} else {
		p.Uses = Uses[:p.Step+1]
	}
	return p
}

func paceAccount(account string, l []Reading, seven, five Reading, sp Spends, rates []Rate, now time.Time, c PaceConfig) AccountPace {
	last := l[len(l)-1]
	ap := AccountPace{Account: account, Window: last.Window, Used: last.Used, Resets: last.Resets, ReadAt: last.At, Shared: -1, Step: -1}
	if now.Sub(last.At) > week {
		// Not read for a whole window: out of use, not a new week's room.
		ap.Why = fmt.Sprintf("not read on %s since %s: not counted", account, last.At.UTC().Format("01-02 15:04"))
		return ap
	}
	if !last.Resets.After(now) {
		// Reset since the latest reading: a new window, not yet read.
		ap.Used, ap.Rate = 0, 0
		for !ap.Resets.After(now) {
			ap.Resets = ap.Resets.Add(week)
		}
	} else {
		ap.Refused = last.Status == "rejected"
		ap.Rate = rateOver(l, now, c.RateSpan)
	}
	left := ap.Resets.Sub(now).Hours()
	ap.Line = c.Target * math.Min(1, math.Max(0, 1-left/week.Hours()))
	ap.Projected = math.Min(1, ap.Used+ap.Rate*left/100)
	ap.Shortfall = math.Max(0, c.Target-ap.Projected) * 100
	ap.RoomPoints = math.Max(0, c.Target-ap.Used) * 100
	if r, ok := Of(rates, account, last.Window, last.Model); ok && r.PerPoint > 0 {
		ap.PerPoint = r.PerPoint
	}
	// The shared week's points to the target at its price.
	if r, ok := Of(rates, account, "seven_day", ""); ok && r.PerPoint > 0 && seven.Resets.After(now) {
		ap.Shared = math.Max(0, (c.Target-seven.Used)*100*r.PerPoint)
	}
	switch {
	case ap.PerPoint > 0 && ap.Shared >= 0:
		ap.Room = math.Min(ap.RoomPoints*ap.PerPoint, ap.Shared)
	case ap.PerPoint > 0:
		ap.Room = ap.RoomPoints * ap.PerPoint
	case ap.Shared >= 0:
		ap.Room = ap.Shared
	}
	ap.Fastest = fastest(account, five, sp, rates, now)
	if ap.Room > 0 && ap.Fastest > 0 && left <= c.Near*ap.Room/ap.Fastest {
		ap.Near = true
	}
	switch {
	case ap.Refused:
		ap.Why = fmt.Sprintf("refused on %s until %s: its work goes to another account with room, or to %s at once", account, ap.Resets.UTC().Format("01-02 15:04"), c.Fallback)
		ap.Room = 0
	case ap.RoomPoints <= 0:
		ap.Why = fmt.Sprintf("at its target on %s", account)
	case ap.Shared == 0:
		ap.Why = fmt.Sprintf("the shared week on %s is at its target", account)
	case ap.PerPoint == 0 && ap.Shared < 0:
		// Its room is not known: no more than decisions.
		ap.Step = 0
		ap.Why = fmt.Sprintf("no price of its windows on %s yet: decisions only", account)
	case ap.Near:
		ap.Step = 3
		ap.Why = fmt.Sprintf("%.0f points left and %.0fh to the reset: it takes about %.0fh to spend at the fastest rate, so use opens fully", ap.RoomPoints, left, ap.Room/ap.Fastest)
	default:
		ap.Step = 0
		for i, s := range c.Steps {
			if ap.Shortfall >= s {
				ap.Step = i + 1
			}
		}
		ap.Why = fmt.Sprintf("at %.0f%% (line %.0f%%), %.2f points an hour: it ends near %.0f%%, %.0f points short of %.0f%%", ap.Used*100, ap.Line*100, ap.Rate, ap.Projected*100, ap.Shortfall, c.Target*100)
		if ahead := (ap.Used - ap.Line) * 100; ahead >= c.Ahead && ap.Step > 1 {
			ap.Step = 1
			ap.Why += fmt.Sprintf("; %.0f points over its line, so no more than reviews until the line comes up", ahead)
		}
	}
	return ap
}

// othersRate is the dollars an hour the models other than family spent
// over the span before now, on every account, measured from the first
// spending in it where that is later.
func othersRate(ss []Spend, family string, now time.Time, span time.Duration) float64 {
	sum := 0.0
	first := now
	for _, s := range ss {
		if s.At.After(now.Add(-span)) && !s.At.After(now) && Family(s.Model) != family {
			sum += s.Dollars
			if s.At.Before(first) {
				first = s.At
			}
		}
	}
	h := math.Max(now.Sub(first).Hours(), 24)
	return sum / h
}

// rateOver is the window's points an hour over the span before now, within
// its latest run (same reset, no fall); zero when the run is under an hour.
func rateOver(l []Reading, now time.Time, span time.Duration) float64 {
	last := l[len(l)-1]
	from := last
	for i := len(l) - 2; i >= 0; i-- {
		r := l[i]
		if !sameReset(r.Resets, last.Resets) || r.Used > from.Used+dropAt {
			break
		}
		from = r
		if !r.At.After(now.Add(-span)) {
			break
		}
	}
	h := last.At.Sub(from.At).Hours()
	if h < 1 {
		return 0
	}
	return math.Max(0, (last.Used-from.Used)*100/h)
}

// fastest is the most an account can spend an hour: its five-hour window's
// full price every five hours where it has one, else twice its busiest
// hour of the span.
func fastest(account string, five Reading, sp Spends, rates []Rate, now time.Time) float64 {
	if r, ok := Of(rates, account, "five_hour", ""); ok && r.PerPoint > 0 && five.Resets.After(now.Add(-5*time.Hour)) {
		return 100 * r.PerPoint / 5
	}
	busiest := 0.0
	l := sp.by[account]
	hour := map[int64]float64{}
	for _, s := range l {
		if s.At.After(now.Add(-Span)) && !s.At.After(now) {
			hour[s.At.Unix()/3600] += s.Dollars
		}
	}
	for _, v := range hour {
		busiest = math.Max(busiest, v)
	}
	return 2 * busiest
}

// Lines is the pace as a person reads it.
func (p Pace) Lines() []string {
	var out []string
	if len(p.Accounts) == 0 {
		return []string{fmt.Sprintf("%s: no reading of its own window yet", p.Family)}
	}
	for _, a := range p.Accounts {
		price := "price unknown"
		if a.PerPoint > 0 {
			price = fmt.Sprintf("$%.2f a point", a.PerPoint)
		}
		room := "room unknown"
		if a.Room > 0 || a.PerPoint > 0 || a.Shared >= 0 {
			room = fmt.Sprintf("room $%.0f", a.Room)
		}
		step := "none"
		if a.Step >= 0 {
			step = Uses[a.Step]
		}
		out = append(out, fmt.Sprintf("  %s: %s %.0f%%, resets %s; %s, %s; opens: %s. %s", a.Account, a.Window, a.Used*100,
			a.Resets.UTC().Format("Mon 01-02 15:04"), price, room, step, a.Why))
	}
	head := fmt.Sprintf("%s, to %.0f%% of its own week by each reset: room $%.0f, expected to go unspent $%.0f", p.Family, p.Target*100, p.Room, p.Shortfall)
	if p.Shared > 0 || p.Others > 0 {
		head += fmt.Sprintf(" (the shared weeks have $%.0f to the target; the other models are expected to spend $%.0f of it)", p.Shared, p.Others)
	}
	if p.Why != "" {
		head += "; " + p.Why
	}
	if p.Step < 0 {
		head += "; no account has room: its work goes to " + p.Fallback
	} else {
		head += "; would open: " + strings.Join(p.Uses, ", ")
	}
	return append([]string{head}, out...)
}

// Line is a rate as a person reads it.
func (r Rate) Line() string {
	w := r.Window
	if r.Model != "" {
		w += " (" + r.Model + ")"
	}
	price := "no point moved yet"
	if r.PerPoint > 0 {
		price = fmt.Sprintf("$%.2f a point, a whole window $%.0f", r.PerPoint, 100*r.PerPoint)
	}
	account := r.Account
	if r.Provider != "" {
		account = r.Provider + " account " + r.Account
	}
	s := fmt.Sprintf("  %s %s: %s (%.0f points over %d pieces since %s, confidence %s", account, w, price, r.Points, r.Pieces,
		r.Since.UTC().Format("01-02"), r.Confidence)
	if r.Spread > 0 {
		s += fmt.Sprintf(", pieces within %.0f%%", r.Spread*100)
	}
	s += ")"
	if len(r.ByFamily) > 0 {
		var fs []string
		for _, f := range familyOrder {
			if v, ok := r.ByFamily[f]; ok {
				fs = append(fs, fmt.Sprintf("%s $%.2f", f, v))
			}
		}
		s += "; by the model that spent it: " + strings.Join(fs, ", ")
	}
	return s
}
