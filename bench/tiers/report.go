package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Arm is one arm of the evaluation: a harness's model at an effort.
type Arm struct {
	Name      string   `json:"name"`
	Harness   string   `json:"harness"`
	Model     string   `json:"model"`
	Effort    string   `json:"effort"`
	Size      int      `json:"size"`                // the model's place by size, smallest first, for the tie rule
	Models    []string `json:"models,omitempty"`    // every model the arm's tiers give (all four tiers); Model is the case's kind's
	Reference []string `json:"reference,omitempty"` // the kinds it is the reference of
}

// checkArms refuses an arm compared on a kind it is not the reference of
// without a known effort and size: the tie rule reads both, and one left
// out would win every tie (review N1).
func checkArms(arms []Arm, scores []Score) error {
	byName := map[string]Arm{}
	for _, a := range arms {
		byName[a.Name] = a
	}
	for _, s := range scores {
		a, ok := byName[s.Arm]
		if !ok {
			return fmt.Errorf("a score of arm %q, which the arms file does not have", s.Arm)
		}
		if slices.Contains(a.Reference, s.Kind) {
			continue
		}
		if _, known := effortOrder[a.Effort]; !known || a.Size <= 0 {
			return fmt.Errorf("arm %q is compared on %s with effort %q and size %d: give its effort (minimal, low, medium, high, xhigh, max) and its size (1 the smallest), which the tie rule reads", a.Name, s.Kind, a.Effort, a.Size)
		}
	}
	return nil
}

// ownModel says whether a model is one the arm's tiers give.
var reDate = regexp.MustCompile(`^\d{8}$`)

func (a Arm) ownModel(m string) bool {
	for _, o := range append([]string{a.Model}, a.Models...) {
		// A dated name of the same model is the same model; a longer
		// name is another model (re-review nit 3).
		if o != "" && (m == o || (strings.HasPrefix(m, o+"-") && reDate.MatchString(m[len(o)+1:]))) {
			return true
		}
	}
	return false
}

// Factor is what a point of an arm's windows costs in list-price dollars,
// as ADR 0105 measures it, with its confidence (low under twenty points).
type Factor struct {
	FiveHour   float64 `json:"five_hour"`
	Week       float64 `json:"week"`
	Confidence string  `json:"confidence"`
}

type reportConfig struct {
	Set       map[string][]string // the selection's set by kind (--selection); nil: the cases scored
	Arms      []Arm
	Margin    map[string]float64 // points, by kind
	Factors   map[string]Factor  // by arm
	Seed      string
	Resamples int
}

// Row is one arm's numbers for one kind.
type Row struct {
	Arm        string  `json:"arm"`
	Reference  bool    `json:"reference,omitempty"`
	Runs       int     `json:"runs"`
	Cases      int     `json:"cases"` // cases paired with the reference
	Rate       float64 `json:"success_rate"`
	Diff       float64 `json:"diff_points"` // paired, arm minus reference, in points
	DiffLo     float64 `json:"diff_lo"`
	DiffHi     float64 `json:"diff_hi"`
	PerSuccess float64 `json:"dollars_per_success"`
	PerLo      float64 `json:"dollars_per_success_lo"`
	PerHi      float64 `json:"dollars_per_success_hi"`
	Points     string  `json:"points"` // of the five-hour window and the week, or why not known
	MedianWall float64 `json:"median_wall_seconds"`
	DoneFailed int     `json:"claimed_done_on_failed_check"`
	RefFailed  int     `json:"reference_claimed_done_on_failed_check"`
	Successes  int     `json:"successes"`           // on the cases paired with the reference
	RefSucc    int     `json:"reference_successes"` // the reference's on the same cases
	Screen     string  `json:"screen,omitempty"`    // stage 1's drop rule: fewer than half the reference's successes
	Eligible   bool    `json:"eligible"`
	Why        string  `json:"why,omitempty"`
	factor     Factor
	arm        Arm
}

// MarshalJSON writes a cost that is not finite (no success, or a resample
// with none) as null: JSON has no infinity.
func (r Row) MarshalJSON() ([]byte, error) {
	type plain Row
	finite := func(x float64) *float64 {
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return nil
		}
		return &x
	}
	return json.Marshal(struct {
		plain
		PerSuccess *float64 `json:"dollars_per_success"`
		PerLo      *float64 `json:"dollars_per_success_lo"`
		PerHi      *float64 `json:"dollars_per_success_hi"`
	}{plain(r), finite(r.PerSuccess), finite(r.PerLo), finite(r.PerHi)})
}

// KindReport is one kind's rows and what the rule makes of them.
type KindReport struct {
	Kind          string   `json:"kind"`
	Margin        float64  `json:"margin_points"`
	Decided       bool     `json:"decided"` // check and scoped: the rule decides; work and hard: a recommendation
	Reference     string   `json:"reference"`
	Rows          []Row    `json:"rows"`
	Chosen        string   `json:"chosen,omitempty"`
	Tied          []string `json:"tied,omitempty"`
	Verdict       string   `json:"verdict"`
	Disagreements []string `json:"disagreements,omitempty"`
	Open          []string `json:"open,omitempty"`         // runs a probe did not find closed
	Unknown       int      `json:"unknown,omitempty"`      // runs whose score is not known (judges not given or split, no reading)
	Notes         []string `json:"notes,omitempty"`        // what the runner said of an arm's runs
	Missing       []string `json:"missing,omitempty"`      // by arm, the set's cases it has no known score of
	Unscorable    []string `json:"unscorable,omitempty"`   // cases whose check cannot tell a result apart, left out
	OtherModels   []string `json:"other_models,omitempty"` // runs whose usage names a model not the arm's
	Waits         []string `json:"waits,omitempty"`        // runs held at the plan's limit and gone on (ADR 0164)
	RankedBy      string   `json:"ranked_by,omitempty"`
}

// closedAll is what a probe from a trial closed to the world says.
const closedAll = "proxy closed, direct egress closed"

var effortOrder = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// report sets each arm against its kind's reference, as ADR 0148's E2
// writes the rule before any run.
func report(scores []Score, cfg reportConfig) []KindReport {
	if cfg.Resamples == 0 {
		cfg.Resamples = 10000
	}
	arms := map[string]Arm{}
	for _, a := range cfg.Arms {
		arms[a.Name] = a
	}
	var out []KindReport
	for _, k := range kinds {
		var ks []Score
		unscorable := map[string]bool{}
		outside := 0
		for _, s := range scores {
			switch {
			case s.Kind != k:
			case cfg.Set != nil && !slices.Contains(cfg.Set[k], s.Case):
				outside++
			case s.Unscorable != "":
				unscorable[s.Case] = true
			default:
				ks = append(ks, s)
			}
		}
		if len(ks) == 0 && len(unscorable) == 0 {
			continue
		}
		kr := KindReport{Kind: k, Margin: cfg.Margin[k], Decided: k == "check" || k == "scoped"}
		for c := range unscorable {
			kr.Unscorable = append(kr.Unscorable, c)
		}
		sort.Strings(kr.Unscorable)
		if outside > 0 {
			kr.Notes = append(kr.Notes, fmt.Sprintf("%d runs of cases not in the set (the reserve's, or another selection's) left out", outside))
		}
		for _, a := range cfg.Arms {
			for _, r := range a.Reference {
				if r == k {
					kr.Reference = a.Name
				}
			}
		}
		for _, a := range cfg.Arms {
			if a.Harness != "codex" || !slices.ContainsFunc(ks, func(s Score) bool { return s.Arm == a.Name }) {
				continue
			}
			kr.Notes = append(kr.Notes, "Arm "+a.Name+" (codex): search use not observable in full: the meter counts no hosted search of the second provider's, so only what its harness's own conversation keeps is seen, not a request a run sends the model's API itself")
		}
		for _, s := range ks {
			if n := "Arm " + s.Arm + ": " + s.Run.Note; s.Run.Note != "" && !slices.Contains(kr.Notes, n) {
				kr.Notes = append(kr.Notes, n)
			}
			if s.Run.Closed != closedAll {
				kr.Open = append(kr.Open, fmt.Sprintf("%s by %s: %s", s.Case, s.Arm, or(s.Run.Closed, "not probed")))
			}
			if len(s.Run.ServerTools) > 0 {
				kr.Open = append(kr.Open, fmt.Sprintf("%s by %s: its answers used the model provider's server tools (%s)", s.Case, s.Arm, toolList(s.Run.ServerTools)))
			}
			if len(s.Run.OtherModels) > 0 {
				kr.OtherModels = append(kr.OtherModels, fmt.Sprintf("%s by %s: %s", s.Case, s.Arm, strings.Join(s.Run.OtherModels, ", ")))
			}
			if len(s.Run.LimitWaits) > 0 {
				kr.Waits = append(kr.Waits, waitWords(s))
			}
			if s.Success == nil {
				kr.Disagreements = append(kr.Disagreements, fmt.Sprintf("%s by %s: the judges differ on %s (a reading of it: %q in --readings)", s.Case, s.Arm, strings.Join(s.Disagreements, "; "), readingKey(s.Run)))
			} else if s.Reading != "" {
				kr.Disagreements = append(kr.Disagreements, fmt.Sprintf("%s by %s: read as %v: %s", s.Case, s.Arm, *s.Success, s.Reading))
			} else if len(s.Disagreements) > 0 {
				kr.Disagreements = append(kr.Disagreements, fmt.Sprintf("%s by %s: the judges differ on %s (not part of the score)", s.Case, s.Arm, strings.Join(s.Disagreements, "; ")))
			}
		}
		// A run that may have read the world decides nothing; nor does a
		// kind with runs whose score is not known, nor one where an arm
		// compared, or the reference, has no known score of a case of the
		// set (review S11).
		unknown := 0
		known := map[string]map[string]bool{}
		for _, s := range ks {
			if s.Success == nil {
				unknown++
				continue
			}
			if known[s.Arm] == nil {
				known[s.Arm] = map[string]bool{}
			}
			known[s.Arm][s.Case] = true
		}
		set := cfg.Set[k]
		if cfg.Set == nil {
			seen := map[string]bool{}
			for _, s := range ks {
				if !seen[s.Case] {
					seen[s.Case] = true
					set = append(set, s.Case)
				}
			}
			sort.Strings(set)
		}
		var armsHere []string
		for _, a := range cfg.Arms {
			if a.Name == kr.Reference || known[a.Name] != nil || slices.ContainsFunc(ks, func(s Score) bool { return s.Arm == a.Name }) {
				armsHere = append(armsHere, a.Name)
			}
		}
		for _, a := range armsHere {
			var miss []string
			for _, c := range set {
				if !unscorable[c] && !known[a][c] {
					miss = append(miss, c)
				}
			}
			if len(miss) > 0 {
				kr.Missing = append(kr.Missing, fmt.Sprintf("%s: %s", a, strings.Join(miss, ", ")))
			}
		}
		if len(kr.Open) > 0 || unknown > 0 || len(kr.Missing) > 0 {
			kr.Decided = false
		}
		kr.Unknown = unknown
		if kr.Reference == "" {
			kr.Verdict = "no reference arm for this kind: nothing is compared"
			out = append(out, kr)
			continue
		}
		byArm := map[string]map[string][]Score{}
		var names []string
		for _, s := range ks {
			if s.Success == nil {
				continue
			}
			if byArm[s.Arm] == nil {
				byArm[s.Arm] = map[string][]Score{}
				names = append(names, s.Arm)
			}
			byArm[s.Arm][s.Case] = append(byArm[s.Arm][s.Case], s)
		}
		sort.Strings(names)
		ref := byArm[kr.Reference]
		for _, n := range names {
			row := rowFor(n, byArm[n], ref, cfg, k)
			row.arm, row.factor = arms[n], cfg.Factors[n]
			row.Reference = n == kr.Reference
			if !row.Reference && row.Cases > 0 && 2*row.Successes < row.RefSucc {
				row.Screen = fmt.Sprintf("dropped at the screen: %d successes, under half the reference's %d", row.Successes, row.RefSucc)
			}
			kr.Rows = append(kr.Rows, row)
		}
		decide(&kr, cfg)
		out = append(out, kr)
	}
	return out
}

func rowFor(name string, mine, ref map[string][]Score, cfg reportConfig, kind string) Row {
	row := Row{Arm: name}
	var walls []float64
	var cases []string
	for c, runs := range mine {
		for _, s := range runs {
			row.Runs++
			if *s.Success {
				row.Rate++
			}
			walls = append(walls, s.Wall)
		}
		if len(ref[c]) > 0 {
			cases = append(cases, c)
		}
	}
	if row.Runs > 0 {
		row.Rate /= float64(row.Runs)
	}
	row.MedianWall = median(walls)
	sort.Strings(cases)
	row.Cases = len(cases)
	// Each case: the arm's mean success, the reference's, the arm's dollars
	// and successes; the claims of done on a failed check, both sides.
	type pc struct{ a, r, dollars, succ float64 }
	var per []pc
	for _, c := range cases {
		var p pc
		for _, s := range mine[c] {
			p.a += b2f(*s.Success)
			p.dollars += s.Dollars
			p.succ += b2f(*s.Success)
			if s.Claimed && s.Failed {
				row.DoneFailed++
			}
		}
		p.a /= float64(len(mine[c]))
		for _, s := range ref[c] {
			p.r += b2f(*s.Success)
			if s.Claimed && s.Failed {
				row.RefFailed++
			}
		}
		p.r /= float64(len(ref[c]))
		for _, s := range ref[c] {
			row.RefSucc += int(b2f(*s.Success))
		}
		row.Successes += int(p.succ)
		per = append(per, p)
	}
	if len(per) == 0 {
		row.Why = "no case run by both this arm and the reference"
		row.Points = "not known"
		return row
	}
	diff := func(ix []int) float64 {
		var d float64
		for _, i := range ix {
			d += per[i].a - per[i].r
		}
		return 100 * d / float64(len(ix))
	}
	cost := func(ix []int) float64 {
		var d, s float64
		for _, i := range ix {
			d += per[i].dollars
			s += per[i].succ
		}
		if s == 0 {
			return math.Inf(1)
		}
		return d / s
	}
	all := make([]int, len(per))
	for i := range all {
		all[i] = i
	}
	row.Diff, row.PerSuccess = diff(all), cost(all)
	rng := seeded(cfg.Seed, kind+"\x00"+name)
	ds, cs := make([]float64, cfg.Resamples), make([]float64, cfg.Resamples)
	ix := make([]int, len(per))
	for b := 0; b < cfg.Resamples; b++ {
		for i := range ix {
			ix[i] = rng.IntN(len(per))
		}
		ds[b], cs[b] = diff(ix), cost(ix)
	}
	row.DiffLo, row.DiffHi = percentile(ds, 5), percentile(ds, 95)
	row.PerLo, row.PerHi = percentile(cs, 5), percentile(cs, 95)
	row.Points = pointsOf(row.PerSuccess, cfg.Factors[name])
	return row
}

// pointsOf is a successful task's cost in points of the windows, only as
// finely as the factor allows, or why it is not known.
func pointsOf(dollars float64, f Factor) string {
	switch {
	case f.FiveHour == 0 && f.Week == 0:
		return "not known: no factor measured for this arm"
	case f.Confidence == "low" || f.Confidence == "":
		return "not known: the factor's confidence is low (under twenty points moved)"
	case math.IsInf(dollars, 0):
		return "not known: no success"
	}
	var parts []string
	if f.FiveHour > 0 {
		parts = append(parts, fmt.Sprintf("%.1f of the five-hour window", dollars/f.FiveHour))
	}
	if f.Week > 0 {
		parts = append(parts, fmt.Sprintf("%.2f of the week", dollars/f.Week))
	}
	return strings.Join(parts, ", ") + " (" + f.Confidence + ")"
}

// decide applies the rule: eligible where the interval's lower end is
// above minus the margin and done was claimed on a failed check in no more
// runs than the reference's plus one; the least cost for a successful
// task among the eligible, arms whose cost intervals overlap tied, the tie
// to the lower effort, then to the smaller model.
func decide(kr *KindReport, cfg reportConfig) {
	var eligible []Row
	best := -1
	for i := range kr.Rows {
		r := &kr.Rows[i]
		if r.Reference {
			continue
		}
		switch {
		case r.Cases == 0:
		case math.IsInf(r.PerSuccess, 1):
			r.Why = "no success: no cost for a successful task"
		case r.DiffLo <= -kr.Margin:
			r.Why = fmt.Sprintf("the interval's lower end, %.1f points, is not above minus the margin (%.0f)", r.DiffLo, -kr.Margin)
		case r.DoneFailed > r.RefFailed+1:
			r.Why = fmt.Sprintf("claimed done on a failed check in %d runs, the reference in %d", r.DoneFailed, r.RefFailed)
		default:
			r.Eligible = true
			eligible = append(eligible, *r)
		}
		if r.Cases > 0 && r.DiffLo <= -kr.Margin && (best < 0 || r.DiffLo > kr.Rows[best].DiffLo) {
			best = i
		}
	}
	what := "the rule decides"
	if !kr.Decided {
		what = "a recommendation; the owner decides on the whole result"
	}
	if len(eligible) == 0 {
		kr.Verdict = "no arm is eligible: none is proposed, and the tier stays as the installation had it"
		if best >= 0 {
			r := kr.Rows[best]
			kr.Verdict += fmt.Sprintf("; on the interval the nearest, %s, was %.1f points short (lower end %.1f against %.0f)", r.Arm, -kr.Margin-r.DiffLo, r.DiffLo, -kr.Margin)
		}
		return
	}
	// By points where every eligible arm has a factor of medium or high
	// confidence (a model whose dollars a point differ gets its own, and
	// the ranking is then by points); else by list-price dollars.
	byPoints := true
	for _, r := range eligible {
		byPoints = byPoints && r.factor.FiveHour > 0 && (r.factor.Confidence == "medium" || r.factor.Confidence == "high")
	}
	kr.RankedBy = "list-price dollars for a successful task"
	if byPoints {
		kr.RankedBy = "points of the five-hour window for a successful task"
		for i := range eligible {
			f := eligible[i].factor.FiveHour
			eligible[i].PerSuccess, eligible[i].PerLo, eligible[i].PerHi = eligible[i].PerSuccess/f, eligible[i].PerLo/f, eligible[i].PerHi/f
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool { return eligible[i].PerSuccess < eligible[j].PerSuccess })
	cheapest := eligible[0]
	tied := []Row{cheapest}
	for _, r := range eligible[1:] {
		if r.PerLo <= cheapest.PerHi && cheapest.PerLo <= r.PerHi {
			tied = append(tied, r)
		}
	}
	sort.SliceStable(tied, func(i, j int) bool {
		ei, ej := effortOrder[tied[i].arm.Effort], effortOrder[tied[j].arm.Effort]
		if ei != ej {
			return ei < ej
		}
		return tied[i].arm.Size < tied[j].arm.Size
	})
	kr.Chosen = tied[0].Arm
	if len(tied) > 1 {
		for _, r := range tied {
			kr.Tied = append(kr.Tied, r.Arm)
		}
	}
	kr.Verdict = fmt.Sprintf("%s (%s; ranked by %s)", kr.Chosen, what, kr.RankedBy)
	if len(tied) > 1 {
		kr.Verdict += fmt.Sprintf("; tied on cost with %s, the tie to the lower effort, then the smaller model", strings.Join(kr.Tied[1:], ", "))
	}
}

func toolList(m map[string]int64) string {
	var ks []string
	for k, v := range m {
		ks = append(ks, fmt.Sprintf("%s %d", k, v))
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

func seeded(seed, what string) *rand.Rand {
	h := sha256.Sum256([]byte(seed + "\x00" + what))
	return rand.New(rand.NewPCG(binary.BigEndian.Uint64(h[:8]), binary.BigEndian.Uint64(h[8:16])))
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// percentile by the nearest rank, Inf kept in its place.
func percentile(xs []float64, p float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	if len(s) == 0 {
		return math.NaN()
	}
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	return s[max(0, min(i, len(s)-1))]
}

// markdown is the report as a person reads it.
func markdown(krs []KindReport) string {
	var b strings.Builder
	b.WriteString("# Which model and effort a tier gets (ADR 0148, E2)\n\n")
	b.WriteString("Success is the case's own check (and both judges where one is judged); the difference is the arm's minus the reference's, paired by case, with a 90% interval from resampling the cases. Dollars are list-price dollars for a successful task. A run stopped by the plan's limit is neither: it was run again after the reset, or, held at the limit, went on after it (listed below).\n")
	for _, kr := range krs {
		how := "The rule decides."
		switch {
		case len(kr.Open) > 0:
			how = "Runs a probe did not find closed (below): reported with a recommendation, not decided."
		case kr.Unknown > 0:
			how = fmt.Sprintf("%d runs whose score is not known (below): reported with a recommendation, not decided.", kr.Unknown)
		case len(kr.Missing) > 0:
			how = "Not every arm has a known score of every case of the set (below): reported with a recommendation, not decided."
		case !kr.Decided:
			how = "Too few cases for the rule to decide: reported with a recommendation."
		}
		fmt.Fprintf(&b, "\n## %s\n\nReference: %s. Margin: %.0f points. %s\n\n", kr.Kind, or(kr.Reference, "none"), kr.Margin, how)
		b.WriteString("| Arm | Runs | Cases | Success | Difference (90%) | $ a success (90%) | Points | Median wall | Done on a failed check | Eligible |\n|---|---|---|---|---|---|---|---|---|---|\n")
		for _, r := range kr.Rows {
			diff := "reference"
			if !r.Reference {
				diff = fmt.Sprintf("%+.1f (%+.1f to %+.1f)", r.Diff, r.DiffLo, r.DiffHi)
			}
			elig := "-"
			if !r.Reference {
				elig = map[bool]string{true: "yes", false: "no: " + r.Why}[r.Eligible]
				if r.Screen != "" {
					elig += "; " + r.Screen
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %.0f%% | %s | %s (%s to %s) | %s | %.0fs | %d (reference %d) | %s |\n",
				r.Arm, r.Runs, r.Cases, 100*r.Rate, diff, money(r.PerSuccess), money(r.PerLo), money(r.PerHi), r.Points, r.MedianWall, r.DoneFailed, r.RefFailed, elig)
		}
		fmt.Fprintf(&b, "\n%s\n", kr.Verdict)
		for _, n := range kr.Notes {
			fmt.Fprintf(&b, "\n%s\n", n)
		}
		if len(kr.Missing) > 0 {
			b.WriteString("\nCases of the set an arm has no known score of:\n\n")
			for _, m := range kr.Missing {
				fmt.Fprintf(&b, "- %s\n", m)
			}
		}
		if len(kr.Unscorable) > 0 {
			fmt.Fprintf(&b, "\nCases left out, their check telling no result apart (the reference fails it, or the starting commit passes it): %s\n", strings.Join(kr.Unscorable, ", "))
		}
		if len(kr.Waits) > 0 {
			b.WriteString("\nRuns held at the plan's limit and gone on after its reset (their waits are in no wall time; the first call after each wait, which reads the run's context with the provider's cache gone, is said apart):\n\n")
			for _, w := range kr.Waits {
				fmt.Fprintf(&b, "- %s\n", w)
			}
		}
		if len(kr.OtherModels) > 0 {
			b.WriteString("\nRuns whose usage names a model that is not the arm's (a child on another tier, or the harness's own):\n\n")
			for _, o := range kr.OtherModels {
				fmt.Fprintf(&b, "- %s\n", o)
			}
		}
		if len(kr.Open) > 0 {
			b.WriteString("\nRuns that may have read the world: a probe did not find their trial closed, or their answers used the provider's server tools (what they read may not be what the case held):\n\n")
			for _, o := range kr.Open {
				fmt.Fprintf(&b, "- %s\n", o)
			}
		}
		if len(kr.Disagreements) > 0 {
			b.WriteString("\nWhere the judges differed (the evaluating session's reading, where it gave one):\n\n")
			for _, d := range kr.Disagreements {
				fmt.Fprintf(&b, "- %s\n", d)
			}
		}
	}
	return b.String()
}

func money(x float64) string {
	if math.IsInf(x, 0) || math.IsNaN(x) {
		return "none"
	}
	return fmt.Sprintf("$%.2f", x)
}

func or(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// waitWords says a run's waits at the plan's limit and the first call
// after each.
func waitWords(s Score) string {
	var parts []string
	for _, w := range s.Run.LimitWaits {
		p := fmt.Sprintf("%.0f minutes from %s", w.Seconds/60, w.From.UTC().Format("01-02 15:04"))
		if f := w.First; f != nil {
			p += fmt.Sprintf(", first call after it %d weighted (%d uncached input, %d cache read, %d cache write, %d output)",
				f.Weighted, f.Tokens["input_tokens"], f.Tokens["cache_read_input_tokens"], f.Tokens["cache_creation_input_tokens"], f.Tokens["output_tokens"])
			if f.FiveHour != nil {
				p += fmt.Sprintf(", the five-hour window at %.0f%% with it", *f.FiveHour)
				if f.FiveHourNext != nil {
					p += fmt.Sprintf(" and %.0f%% with the next answer", *f.FiveHourNext)
				}
			}
		} else if w.To.IsZero() {
			p += ", not woken before the run ended"
		} else {
			p += ", no call after it in its conversation"
		}
		parts = append(parts, p)
	}
	return fmt.Sprintf("%s by %s (task %s): %d waits, %.0f minutes in all: %s", s.Case, s.Arm, s.Run.Task, len(s.Run.LimitWaits), s.Run.WaitSeconds/60, strings.Join(parts, "; "))
}
