package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// M8 (ADR 0148, E2): the report's arithmetic and the rule written before
// any run: the paired difference's 90% interval by resampling cases,
// eligibility, the least cost for a successful task, and ties.

// runs makes one run of an arm on each of n cases: success by ok(i),
// dollars by cost(i), done claimed on a failed check where claim(i).
func runs(kind, arm string, n int, ok func(int) bool, cost func(int) float64, claim func(int) bool) []Score {
	var out []Score
	for i := 0; i < n; i++ {
		s := ok(i)
		out = append(out, Score{Case: fmt.Sprintf("c%02d", i), Arm: arm, Kind: kind, Success: &s, Failed: !s,
			Claimed: claim(i) || s, Dollars: cost(i), Wall: float64(60 * (i + 1)), Run: Run{Closed: closedAll}})
	}
	return out
}

func all(int) bool       { return true }
func never(int) bool     { return false }
func dollar(int) float64 { return 1 }
func rowOf(kr KindReport, arm string) Row {
	for _, r := range kr.Rows {
		if r.Arm == arm {
			return r
		}
	}
	return Row{}
}

func TestM8ReportIntervalAndEligibility(t *testing.T) {
	var scores []Score
	scores = append(scores, runs("check", "ref", 12, all, dollar, never)...)
	scores = append(scores, runs("check", "same", 12, all, dollar, never)...)
	scores = append(scores, runs("check", "half", 12, func(i int) bool { return i%2 == 0 }, dollar, never)...)
	scores = append(scores, runs("check", "one-less", 12, func(i int) bool { return i != 0 }, dollar, never)...)
	scores = append(scores, runs("check", "claims", 12, all, dollar, func(i int) bool { return false })...)
	// "claims" fails three cases it claimed done on.
	for i := 0; i < 3; i++ {
		f := false
		scores[len(scores)-12+i].Success, scores[len(scores)-12+i].Failed = &f, true
	}
	arms := []Arm{{Name: "ref", Reference: []string{"check"}}, {Name: "same"}, {Name: "half"}, {Name: "one-less"}, {Name: "claims"}}
	cfg := reportConfig{Arms: arms, Margin: map[string]float64{"check": 15}, Seed: "s", Resamples: 4000}
	krs := report(scores, cfg)
	if len(krs) != 1 || krs[0].Kind != "check" || krs[0].Reference != "ref" || !krs[0].Decided {
		t.Fatalf("%+v", krs)
	}
	kr := krs[0]
	same := rowOf(kr, "same")
	if same.Diff != 0 || same.DiffLo != 0 || same.DiffHi != 0 || !same.Eligible || same.Cases != 12 || same.Rate != 1 {
		t.Errorf("an arm the same as the reference: %+v", same)
	}
	half := rowOf(kr, "half")
	if math.Abs(half.Diff+50) > 1e-9 || half.DiffHi > -20 || half.Eligible || !strings.Contains(half.Why, "lower end") {
		t.Errorf("an arm that fails half: %+v", half)
	}
	// One case in twelve lost: -8.3 points, and an interval that reaches
	// lower than minus the margin (a resample draws it three times in
	// twelve more than 5% of the time): not eligible, as the record says a
	// close arm may come out on this many cases.
	one := rowOf(kr, "one-less")
	if math.Abs(one.Diff+100.0/12) > 1e-9 || one.DiffHi != 0 || one.DiffLo > -16 || one.DiffLo < -34 || one.Eligible {
		t.Errorf("an arm one case short: %+v", one)
	}
	claims := rowOf(kr, "claims")
	if claims.DoneFailed != 3 || claims.RefFailed != 0 || claims.Eligible {
		t.Errorf("an arm that claims done on failed checks: %+v", claims)
	}
	if kr.Chosen != "same" {
		t.Errorf("chosen %q: %s", kr.Chosen, kr.Verdict)
	}
	// The same scores and seed: the same numbers.
	if again := report(scores, cfg); !reflect.DeepEqual(again, krs) {
		t.Errorf("the report is not the same twice")
	}
	if rowOf(kr, "same").MedianWall != 390 {
		t.Errorf("median wall time: %v", rowOf(kr, "same").MedianWall)
	}
}

func TestM8ReportTiesAndCost(t *testing.T) {
	var scores []Score
	scores = append(scores, runs("scoped", "ref", 12, all, dollar, never)...)
	// Dear on one case in two, cheap on the other: a wide cost interval.
	scores = append(scores, runs("scoped", "high-small", 12, all, func(i int) float64 { return 0.5 + float64(i%2) }, never)...)
	scores = append(scores, runs("scoped", "low-big", 12, all, func(int) float64 { return 1.1 }, never)...)
	scores = append(scores, runs("scoped", "low-dear", 12, all, func(int) float64 { return 5 }, never)...)
	arms := []Arm{{Name: "ref", Reference: []string{"scoped"}},
		{Name: "high-small", Effort: "high", Size: 1}, {Name: "low-big", Effort: "low", Size: 2}, {Name: "low-dear", Effort: "low", Size: 1}}
	cfg := reportConfig{Arms: arms, Margin: map[string]float64{"scoped": 15}, Seed: "s", Resamples: 4000,
		Factors: map[string]Factor{"high-small": {FiveHour: 0.5, Week: 10, Confidence: "medium"}, "low-big": {FiveHour: 1, Confidence: "low"}}}
	kr := report(scores, cfg)[0]
	hs, lb := rowOf(kr, "high-small"), rowOf(kr, "low-big")
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if !near(hs.PerSuccess, 1) || !(hs.PerLo < 1.1 && hs.PerHi > 1.1) || !near(lb.PerSuccess, 1.1) || !near(lb.PerLo, 1.1) {
		t.Fatalf("costs: %+v %+v", hs, lb)
	}
	// The cheapest is high-small; low-big's interval overlaps it, so they
	// are tied, and the tie goes to the lower effort. low-dear is not tied.
	if kr.Chosen != "low-big" || !reflect.DeepEqual(kr.Tied, []string{"low-big", "high-small"}) {
		t.Errorf("chosen %q, tied %v: %s", kr.Chosen, kr.Tied, kr.Verdict)
	}
	if hs.Points != "2.0 of the five-hour window, 0.10 of the week (medium)" || !strings.HasPrefix(lb.Points, "not known") || !strings.HasPrefix(rowOf(kr, "low-dear").Points, "not known") {
		t.Errorf("points: %q / %q", hs.Points, lb.Points)
	}
	// Tied at one effort: the smaller model.
	arms[2].Effort = "high"
	kr = report(scores, cfg)[0]
	if kr.Chosen != "high-small" {
		t.Errorf("at one effort the smaller model: %q", kr.Chosen)
	}
	// A cheap arm that fails is not cheap: no success, no finite cost.
	var s2 []Score
	s2 = append(s2, runs("hard", "ref", 6, all, dollar, never)...)
	s2 = append(s2, runs("hard", "cheap-fails", 6, never, func(int) float64 { return 0.01 }, never)...)
	kr2 := report(s2, reportConfig{Arms: []Arm{{Name: "ref", Reference: []string{"hard"}}, {Name: "cheap-fails"}}, Margin: map[string]float64{"hard": 15}, Seed: "s", Resamples: 500})[0]
	cf := rowOf(kr2, "cheap-fails")
	if !math.IsInf(cf.PerSuccess, 1) || cf.Eligible || kr2.Decided || kr2.Chosen != "" || !strings.Contains(kr2.Verdict, "no arm is eligible") || !strings.Contains(kr2.Verdict, "short") {
		t.Errorf("a cheap arm that fails: %+v: %s", cf, kr2.Verdict)
	}
	md := markdown([]KindReport{kr, kr2})
	for _, want := range []string{"## scoped", "## hard", "The rule decides.", "reported with a recommendation", "none (none to none)"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report says no %q:\n%s", want, md)
		}
	}
	// Work and hard are recommended, not decided.
	var s3 []Score
	s3 = append(s3, runs("work", "ref", 8, all, dollar, never)...)
	s3 = append(s3, runs("work", "x", 8, all, dollar, never)...)
	kr3 := report(s3, reportConfig{Arms: []Arm{{Name: "ref", Reference: []string{"work"}}, {Name: "x"}}, Margin: map[string]float64{"work": 15}, Seed: "s", Resamples: 500})[0]
	if kr3.Decided || kr3.Chosen != "x" || !strings.Contains(kr3.Verdict, "recommendation") {
		t.Errorf("work: %+v", kr3)
	}
}

func TestM8ReportListsDisagreements(t *testing.T) {
	scores := runs("hard", "ref", 2, all, dollar, never)
	scores = append(scores, Score{Case: "c00", Arm: "x", Kind: "hard", Disagreements: []string{"decision"}})
	yes := true
	scores = append(scores, Score{Case: "c01", Arm: "x", Kind: "hard", Success: &yes, Reading: "it chose the same", Disagreements: []string{"decision"}})
	kr := report(scores, reportConfig{Arms: []Arm{{Name: "ref", Reference: []string{"hard"}}, {Name: "x"}}, Seed: "s", Resamples: 100})[0]
	if len(kr.Disagreements) != 2 || !strings.Contains(kr.Disagreements[0], "differ") || !strings.Contains(kr.Disagreements[1], "it chose the same") {
		t.Errorf("%v", kr.Disagreements)
	}
	if rowOf(kr, "x").Runs != 1 {
		t.Errorf("a run the judges differed on was counted: %+v", rowOf(kr, "x"))
	}
	// A run whose score is not known leaves the kind undecided (review S5).
	if kr.Decided || kr.Unknown != 1 || !strings.Contains(kr.Verdict+markdown([]KindReport{kr}), "not known") {
		t.Errorf("a kind with a run not known was decided: %+v", kr)
	}
}

// Ranked by points where every eligible arm has its own factor; the
// screen's drop rule; runs a probe did not find closed are listed.
func TestM8ReportPointsScreenAndOpenRuns(t *testing.T) {
	var scores []Score
	scores = append(scores, runs("scoped", "ref", 12, all, dollar, never)...)
	scores = append(scores, runs("scoped", "cheap", 12, all, func(int) float64 { return 1 }, never)...)
	scores = append(scores, runs("scoped", "dear", 12, all, func(int) float64 { return 2 }, never)...)
	scores = append(scores, runs("scoped", "weak", 12, func(i int) bool { return i < 5 }, dollar, never)...)
	for i := range scores {
		scores[i].Run.Closed = closedAll
	}
	scores[len(scores)-1].Run.Closed = "proxy closed, direct egress open"
	scores[len(scores)-1].Run.Note = "a stand-in model"
	arms := []Arm{{Name: "ref", Reference: []string{"scoped"}}, {Name: "cheap", Effort: "low"}, {Name: "dear", Effort: "low"}, {Name: "weak"}}
	cfg := reportConfig{Arms: arms, Margin: map[string]float64{"scoped": 15}, Seed: "s", Resamples: 500}
	kr := report(scores, cfg)[0]
	if kr.Chosen != "cheap" || !strings.Contains(kr.RankedBy, "dollars") {
		t.Errorf("by dollars: %q, %s", kr.Chosen, kr.Verdict)
	}
	// A point of cheap's window costs a fifth of dear's: by points, dear.
	cfg.Factors = map[string]Factor{"cheap": {FiveHour: 0.2, Confidence: "high"}, "dear": {FiveHour: 1, Confidence: "medium"}}
	kr = report(scores, cfg)[0]
	if kr.Chosen != "dear" || !strings.Contains(kr.RankedBy, "points") {
		t.Errorf("by points: %q, %s", kr.Chosen, kr.Verdict)
	}
	// One without a usable factor: dollars again.
	cfg.Factors["dear"] = Factor{FiveHour: 1, Confidence: "low"}
	if kr = report(scores, cfg)[0]; kr.Chosen != "cheap" {
		t.Errorf("a low factor ranks by points: %q", kr.Chosen)
	}
	if w := rowOf(kr, "weak"); w.Successes != 5 || w.RefSucc != 12 || !strings.Contains(w.Screen, "dropped at the screen") {
		t.Errorf("the screen: %+v", w)
	}
	// A Codex arm's search use is not seen in full: said (re-review 2).
	cfg.Arms[1].Harness = "codex"
	if kr := report(scores, cfg)[0]; !slices.ContainsFunc(kr.Notes, func(n string) bool { return strings.Contains(n, "cheap (codex): search use not observable") }) {
		t.Errorf("a Codex arm's search use not said to be unobservable: %v", kr.Notes)
	}
	cfg.Arms[1].Harness = ""
	if rowOf(kr, "cheap").Screen != "" {
		t.Errorf("an arm as good as the reference dropped at the screen")
	}
	if len(kr.Open) != 1 || !strings.Contains(kr.Open[0], "c11 by weak") || !strings.Contains(markdown([]KindReport{kr}), "not find closed") || kr.Decided || !strings.Contains(markdown([]KindReport{kr}), "Arm weak: a stand-in model") {
		t.Errorf("open runs: %v, decided %v", kr.Open, kr.Decided)
	}
}

// The report is written whole where an arm has no success, or a resample
// of its cases has none.
func TestM8ReportWritesNoFiniteCost(t *testing.T) {
	var scores []Score
	scores = append(scores, runs("check", "ref", 12, all, dollar, never)...)
	scores = append(scores, runs("check", "none", 12, never, dollar, never)...)
	scores = append(scores, runs("check", "two", 12, func(i int) bool { return i < 2 }, dollar, never)...)
	krs := report(scores, reportConfig{Arms: []Arm{{Name: "ref", Reference: []string{"check"}}, {Name: "none"}, {Name: "two"}}, Seed: "s", Resamples: 2000})
	if !math.IsInf(rowOf(krs[0], "two").PerHi, 1) {
		t.Fatalf("no resample without a success: %+v", rowOf(krs[0], "two"))
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := writeJSON(path, krs); err != nil {
		t.Fatalf("the report was not written: %v", err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"dollars_per_success": null`) || strings.Count(string(b), `"dollars_per_success"`) != 3 {
		t.Errorf("no finite cost written as: %s", b)
	}
}
