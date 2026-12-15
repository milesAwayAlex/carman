package limits

import (
	"math"
	"sort"
	"time"
)

// Reading is one window's utilization on one account, as an answer's
// headers or the reading job said it.
type Reading struct {
	At      time.Time
	Account string
	// Window is its name: five_hour, seven_day, or a model's own.
	Window string
	// Model is the model whose own window it is; empty for a shared one.
	Model  string
	Used   float64 // 0 to 1
	Resets time.Time
	Status string // allowed, allowed_warning, rejected
}

// Spend is what requests of one model cost on one account, in dollars at
// list price, at a time.
type Spend struct {
	At      time.Time
	Account string
	Model   string
	Dollars float64
}

// Rate is the measured price of a point (1% of a window) on one account.
type Rate struct {
	// Provider is the account's provider where it is not the first
	// (ADR 0148, slice C6): each provider's windows are priced on its own
	// readings and spending.
	Provider string `json:"provider,omitempty"`
	Account  string `json:"account"`
	Window   string `json:"window"`
	Model    string `json:"model,omitempty"`
	// PerPoint is dollars a point, pooled over the pieces (zero when no
	// point was seen move).
	PerPoint float64 `json:"per_point"`
	Points   float64 `json:"points"`
	Dollars  float64 `json:"dollars"`
	Pieces   int     `json:"pieces"`
	// Spread is how far the pieces of 5 points or more are from the pooled
	// price at most, as a fraction of it.
	Spread     float64 `json:"spread"`
	Confidence string  `json:"confidence"`
	// ByFamily is a family's own price, from pieces where it spent 90% or
	// more of the dollars; for a shared window, to show where dollars do
	// not weigh models alike.
	ByFamily map[string]float64 `json:"by_family,omitempty"`
	// Since is the start of the earliest piece counted.
	Since time.Time `json:"since"`
}

// Reset is a window's utilization falling with its reset time unchanged:
// the account's plan or usage was changed outside the installation.
type Reset struct {
	Provider string    `json:"provider,omitempty"`
	Account  string    `json:"account"`
	Window   string    `json:"window"`
	Model    string    `json:"model,omitempty"`
	At       time.Time `json:"at"`
	From     float64   `json:"from"`
	To       float64   `json:"to"`
	Resets   time.Time `json:"resets"`
}

// Settings of the estimate.
const (
	// Span is how far back pieces are counted.
	Span = 14 * 24 * time.Hour
	// Capped is the utilization from which a piece ends: spending refused
	// at the limit moves nothing.
	Capped = 0.99
	// dropAt is a fall that is a reset, not the noise of rounding.
	dropAt = 0.025
	// priorPoints is the most that pieces before a mid-window reset count for.
	priorPoints = 20.0
)

type wkey struct{ account, window, model string }

type piece struct {
	from, to   Reading
	dollars    float64
	byFamily   map[string]float64
	beforeDrop bool
}

func sameReset(a, b time.Time) bool { return a.Sub(b).Abs() < 30*time.Minute }

// Spends is a log's spending by account, in time order, for the sums the
// estimate needs.
type Spends struct {
	by map[string][]Spend
}

// NewSpends sorts spending by account and time.
func NewSpends(ss []Spend) Spends {
	by := map[string][]Spend{}
	for _, s := range ss {
		by[s.Account] = append(by[s.Account], s)
	}
	for _, l := range by {
		sort.SliceStable(l, func(i, j int) bool { return l[i].At.Before(l[j].At) })
	}
	return Spends{by: by}
}

// Sum is the dollars spent on account in (from, to], by family; family ""
// in the result is the total.
func (s Spends) Sum(account string, from, to time.Time) map[string]float64 {
	l := s.by[account]
	i := sort.Search(len(l), func(i int) bool { return l[i].At.After(from) })
	out := map[string]float64{}
	for ; i < len(l) && !l[i].At.After(to); i++ {
		out[Family(l[i].Model)] += l[i].Dollars
		out[""] += l[i].Dollars
	}
	return out
}

// Estimate prices a point of each account's windows from the readings
// and the spending, over the Span before now, and says the mid-window
// resets it saw.
func Estimate(rs []Reading, ss []Spend, now time.Time) ([]Rate, []Reset) {
	sp := NewSpends(ss)
	by := map[wkey][]Reading{}
	for _, r := range rs {
		if r.Account == "" || r.Window == "" || r.At.After(now) {
			continue
		}
		k := wkey{r.Account, r.Window, r.Model}
		by[k] = append(by[k], r)
	}
	var rates []Rate
	var resets []Reset
	keys := make([]wkey, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.account != b.account {
			return a.account < b.account
		}
		if a.window != b.window {
			return a.window < b.window
		}
		return a.model < b.model
	})
	for _, k := range keys {
		l := by[k]
		sort.SliceStable(l, func(i, j int) bool { return l[i].At.Before(l[j].At) })
		ps, rz := pieces(k, l)
		resets = append(resets, rz...)
		var lastDrop time.Time
		if len(rz) > 0 {
			lastDrop = rz[len(rz)-1].At
		}
		var kept []piece
		for _, p := range ps {
			if p.to.At.Before(now.Add(-Span)) {
				continue
			}
			sum := sp.Sum(k.account, p.from.At, p.to.At)
			p.byFamily = sum
			if k.model != "" {
				p.dollars = sum[Family(k.model)]
			} else {
				p.dollars = sum[""]
			}
			p.beforeDrop = !lastDrop.IsZero() && !p.to.At.After(lastDrop)
			kept = append(kept, p)
		}
		if len(kept) == 0 {
			continue
		}
		rates = append(rates, rateOf(k, kept))
	}
	return rates, resets
}

// pieces cuts one window's readings into runs over which the utilization
// only rose: at each new reset time, at each fall (a mid-window reset when
// the reset time is the same), and at the first reading at the cap, after
// which the run's readings are left out until it falls or resets.
func pieces(k wkey, l []Reading) ([]piece, []Reset) {
	var out []piece
	var resets []Reset
	var cur []Reading
	var prev Reading
	capped := false
	flush := func() {
		if len(cur) >= 2 {
			out = append(out, piece{from: cur[0], to: cur[len(cur)-1]})
		}
		cur = nil
	}
	for i, r := range l {
		if i > 0 {
			switch {
			case !sameReset(r.Resets, prev.Resets):
				flush()
				capped = false
			case r.Used < prev.Used-dropAt:
				resets = append(resets, Reset{Account: k.account, Window: k.window, Model: k.model, At: r.At, From: prev.Used, To: r.Used, Resets: r.Resets})
				flush()
				capped = false
			}
		}
		prev = r
		if capped {
			continue
		}
		if len(cur) > 0 && r.Used < cur[len(cur)-1].Used {
			// Rounding noise: keep the higher reading's level.
			r.Used = cur[len(cur)-1].Used
		}
		cur = append(cur, r)
		if r.Used >= Capped {
			flush()
			capped = true
		}
	}
	flush()
	return out, resets
}

func rateOf(k wkey, ps []piece) Rate {
	r := Rate{Account: k.account, Window: k.window, Model: k.model, Since: ps[0].from.At}
	var priorPts, priorDollars, pts, dollars float64
	fam := map[string][2]float64{}
	for _, p := range ps {
		d := (p.to.Used - p.from.Used) * 100
		if p.beforeDrop {
			priorPts += d
			priorDollars += p.dollars
		} else {
			pts += d
			dollars += p.dollars
		}
		r.Pieces++
		if d >= 5 && k.model == "" && p.byFamily[""] > 0 {
			for f, v := range p.byFamily {
				if f != "" && v >= 0.9*p.byFamily[""] {
					x := fam[f]
					fam[f] = [2]float64{x[0] + v, x[1] + d}
				}
			}
		}
	}
	if priorPts > priorPoints {
		priorDollars *= priorPoints / priorPts
		priorPts = priorPoints
	}
	r.Points, r.Dollars = pts+priorPts, dollars+priorDollars
	if r.Points > 0 {
		r.PerPoint = r.Dollars / r.Points
	}
	for _, p := range ps {
		d := (p.to.Used - p.from.Used) * 100
		// The pieces before a mid-window reset were at another plan's price.
		if d >= 5 && r.PerPoint > 0 && !p.beforeDrop {
			r.Spread = math.Max(r.Spread, math.Abs(p.dollars/d/r.PerPoint-1))
		}
	}
	for f, v := range fam {
		if v[1] >= 5 {
			if r.ByFamily == nil {
				r.ByFamily = map[string]float64{}
			}
			r.ByFamily[f] = v[0] / v[1]
		}
	}
	r.Confidence = confidence(r)
	return r
}

func confidence(r Rate) string {
	switch {
	case r.Points < 20 || r.PerPoint <= 0:
		return "low"
	case r.Points < 100 || r.Spread > 0.3:
		return "medium"
	}
	return "high"
}

// Of finds the rate of an account's window.
func Of(rates []Rate, account, window, model string) (Rate, bool) {
	for _, r := range rates {
		if r.Account == account && r.Window == window && r.Model == model {
			return r, true
		}
	}
	return Rate{}, false
}
