// Command tiers is ADR 0148's E2: which model and effort a tier gets. It
// selects the cases from the dispatcher's records, cuts what a run may
// see, collects a run's record, scores runs and reports. scripts/
// bench-tiers.sh runs the arms in trials with it.
package main

import (
	"carman/internal/dispatch/limits"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tiers:", err)
		os.Exit(1)
	}
}

const usage = `tiers select --records FILE --repo HOST/OWNER/NAME=CLONE... --run DIR --score DIR [--seed S] [--branches RE] [--review RE] [--exclude RE]...
tiers cut-mirror --case FILE --source CLONE --out DIR
tiers cut-library --library DIR --at TIME --out DIR
tiers prompt --case FILE --mirror URL [--records-url URL --records-out FILE]
tiers collect --case FILE --arm-json JSON --task FILE --log FILE [--transcripts DIR] [--waited SECONDS] [--limit-stops N] [--prices FILE] --out FILE
tiers waits --log FILE --tasks ID[,ID...]
tiers score --runs DIR --score DIR [--repo HOST/OWNER/NAME=CLONE]... [--judge FAMILY=COMMAND]... [--readings FILE] [--timeout 1h] [--run-checks-here] [--reserve] [--only SCORER,...] --out FILE
tiers score --controls --score DIR --repo HOST/OWNER/NAME=CLONE... --run-checks-here [--case ID,...] [--timeout 1h] --out FILE
tiers report --scores FILE --arms FILE --selection FILE [--margin KIND=POINTS]... [--factors FILE] [--seed S] --out DIR`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func pairs(m multi) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range m {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("%q: say NAME=VALUE", p)
		}
		out[k] = v
	}
	return out, nil
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("say:\n%s", usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var (
		records, runDir, scoreDir, seed, casePath, source, out, library, at, mirror string
		recordsURL, recordsOut                                                      string
		armJSON, taskPath, logPath, transcripts, runsDir, readings, scoresPath      string
		pricesPath                                                                  string
		armsPath, factorsPath                                                       string
		waited, limitStops                                                          int
		reserve, checksHere, controlsOnly                                           bool
		branches, review, selPath, taskIDs, only                                    string
		excludes                                                                    multi
		timeout                                                                     time.Duration
		repos, judges, margins                                                      multi
	)
	fs.StringVar(&records, "records", "", "")
	fs.StringVar(&runDir, "run", "", "")
	fs.StringVar(&scoreDir, "score", "", "")
	fs.StringVar(&seed, "seed", "e2", "")
	fs.StringVar(&casePath, "case", "", "")
	fs.StringVar(&source, "source", "", "")
	fs.StringVar(&out, "out", "", "")
	fs.StringVar(&library, "library", "", "")
	fs.StringVar(&at, "at", "", "")
	fs.StringVar(&mirror, "mirror", "", "")
	fs.StringVar(&recordsURL, "records-url", "", "")
	fs.StringVar(&recordsOut, "records-out", "", "")
	fs.StringVar(&armJSON, "arm-json", "", "")
	fs.StringVar(&taskPath, "task", "", "")
	fs.StringVar(&logPath, "log", "", "")
	fs.StringVar(&transcripts, "transcripts", "", "")
	fs.StringVar(&runsDir, "runs", "", "")
	fs.StringVar(&readings, "readings", "", "")
	fs.StringVar(&pricesPath, "prices", "", "")
	fs.StringVar(&scoresPath, "scores", "", "")
	fs.StringVar(&armsPath, "arms", "", "")
	fs.StringVar(&factorsPath, "factors", "", "")
	fs.IntVar(&waited, "waited", 0, "")
	fs.IntVar(&limitStops, "limit-stops", 0, "")
	fs.DurationVar(&timeout, "timeout", time.Hour, "")
	fs.BoolVar(&reserve, "reserve", false, "")
	fs.BoolVar(&checksHere, "run-checks-here", false, "")
	fs.BoolVar(&controlsOnly, "controls", false, "")
	fs.StringVar(&branches, "branches", defaultBranches, "")
	fs.StringVar(&review, "review", defaultReview, "")
	fs.StringVar(&selPath, "selection", "", "")
	fs.StringVar(&taskIDs, "tasks", "", "")
	fs.StringVar(&only, "only", "", "")
	fs.Var(&excludes, "exclude", "")
	fs.Var(&repos, "repo", "")
	fs.Var(&judges, "judge", "")
	fs.Var(&margins, "margin", "")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	repoDirs, err := pairs(repos)
	if err != nil {
		return err
	}
	switch args[0] {
	case "select":
		if records == "" {
			return fmt.Errorf("select: --records FILE (dispatcher task list --since ... --json)")
		}
		if err := apart(runDir, scoreDir); err != nil {
			return err
		}
		tasks, err := loadRecords(records)
		if err != nil {
			return err
		}
		cfg := selectConfig{Seed: seed, Repos: map[string]*Repo{}}
		if cfg.Branches, err = regexp.Compile(branches); err != nil {
			return fmt.Errorf("--branches: %v", err)
		}
		if cfg.Review, err = regexp.Compile(review); err != nil {
			return fmt.Errorf("--review: %v", err)
		}
		for _, x := range excludes {
			re, err := regexp.Compile(x)
			if err != nil {
				return fmt.Errorf("--exclude: %v", err)
			}
			cfg.Exclude = append(cfg.Exclude, exclusion{re, "the installation's exclusion: " + x})
		}
		for name, dir := range repoDirs {
			r, err := openRepo(strings.ToLower(name), dir)
			if err != nil {
				return err
			}
			cfg.Repos[strings.ToLower(name)] = r
		}
		sel, runs, scores, verdicts := selectCases(tasks, cfg)
		if err := writeCases(runDir, scoreDir, sel, runs, scores, verdicts); err != nil {
			return err
		}
		for _, k := range kinds {
			fmt.Printf("%s: set %d, reserve %d\n", k, len(sel.Set[k]), len(sel.Reserve[k]))
			if len(sel.Reserve[k]) < reserveSize {
				fmt.Fprintf(os.Stderr, "tiers: %s has %d in reserve, not %d: stage 0 has too few of this kind to shake down\n", k, len(sel.Reserve[k]), reserveSize)
			}
		}
		return nil
	case "cut-mirror":
		var c RunCase
		if err := readJSON(casePath, &c); err != nil {
			return err
		}
		return cutMirror(c, source, out)
	case "cut-library":
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return fmt.Errorf("--at: %v", err)
		}
		commit, later, err := cutLibrary(library, t, out)
		if err != nil {
			return err
		}
		fmt.Printf("cut at %s; %d notes written after it taken out\n", or(commit, "nothing (an empty library)"), len(later))
		return nil
	case "prompt":
		var c RunCase
		if err := readJSON(casePath, &c); err != nil {
			return err
		}
		text, recs := prompt(c, mirror, recordsURL)
		if len(text) > briefLimit {
			return fmt.Errorf("%s: its brief is %d bytes with the frame, over the dispatcher's %d even with its records in a file", c.ID, len(text), briefLimit)
		}
		if recs != "" && (recordsURL == "" || recordsOut == "") {
			return fmt.Errorf("%s: its records do not fit in a brief: give --records-url and --records-out", c.ID)
		}
		if recordsOut != "" {
			// Written always, empty when the records fit in the brief, so
			// a case given before leaves nothing behind.
			if err := os.WriteFile(recordsOut, []byte(recs), 0o644); err != nil {
				return err
			}
		}
		fmt.Print(text)
		return nil
	case "waits":
		// The runner's reading, while a run is held at the plan's limit
		// (--wait-limit): its waits so far, whether one is open, and the
		// whole of them, which its deadline does not count.
		if logPath == "" || taskIDs == "" {
			return fmt.Errorf("waits: --log FILE --tasks ID[,ID...]")
		}
		evs, err := readEvents(logPath)
		if err != nil {
			return err
		}
		tasks := map[string]bool{}
		for _, id := range strings.Split(taskIDs, ",") {
			if id = strings.TrimSpace(id); id != "" {
				tasks[id] = true
			}
		}
		ws := limitWaits(evs, tasks, time.Now())
		open, resets := false, time.Time{}
		for _, w := range ws {
			if w.To.IsZero() {
				open = true
				if w.Resets.After(resets) {
					resets = w.Resets
				}
			}
		}
		b, _ := json.Marshal(struct {
			Waits   []LimitWait `json:"waits"`
			Seconds int64       `json:"seconds"`
			Open    bool        `json:"open"`
			Resets  time.Time   `json:"resets,omitzero"`
		}{ws, int64(waitedSeconds(ws)), open, resets})
		fmt.Println(string(b))
		return nil
	case "collect":
		var c RunCase
		if err := readJSON(casePath, &c); err != nil {
			return err
		}
		var a Arm
		if err := json.Unmarshal([]byte(armJSON), &a); err != nil {
			return fmt.Errorf("--arm-json: %v", err)
		}
		var prices map[string]limits.Price
		if pricesPath != "" {
			if err := readJSON(pricesPath, &prices); err != nil {
				return fmt.Errorf("--prices: %v", err)
			}
		}
		r, err := collectRun(a, c, taskPath, logPath, transcripts, time.Duration(waited)*time.Second, limitStops, prices)
		if err != nil {
			return err
		}
		if old, err := os.ReadFile(out); err == nil {
			// What the runner wrote before (the mirror's refs, the bundle, how
			// it was closed) stays.
			var prev Run
			if json.Unmarshal(old, &prev) == nil {
				r.Refs, r.Bundle, r.Transcript, r.Closed, r.Note, r.Work = prev.Refs, prev.Bundle, prev.Transcript, prev.Closed, prev.Note, prev.Work
			}
		}
		return writeJSON(out, r)
	case "score":
		if controlsOnly {
			// The build cases' controls alone, before any run: a case whose
			// check tells no result apart is known before a run is spent on
			// it (E3 stage 1).
			if scoreDir == "" || out == "" || !checksHere {
				return fmt.Errorf("score --controls: --score DIR --repo ... --run-checks-here --out FILE")
			}
			cfg := scoreConfig{ScoreDir: scoreDir, Repos: map[string]string{}, Timeout: timeout, controls: map[string]*Control{}, RunChecksHere: true}
			for k, v := range repoDirs {
				cfg.Repos[strings.ToLower(k)] = v
			}
			var ids []string
			if casePath != "" {
				ids = strings.Split(casePath, ",")
			}
			cs, err := controlsOf(cfg, ids)
			if err != nil {
				return err
			}
			for _, c := range cs {
				fmt.Printf("%s: %s\n", c.Case, or(c.Why, "the control holds"))
			}
			return writeJSON(out, cs)
		}
		if scoreDir == "" || runsDir == "" || out == "" {
			return fmt.Errorf("score: --runs DIR --score DIR --out FILE")
		}
		cfg := scoreConfig{ScoreDir: scoreDir, Repos: map[string]string{}, Timeout: timeout, Readings: map[string]Reading{}}
		for k, v := range repoDirs {
			cfg.Repos[strings.ToLower(k)] = v
		}
		js, err := pairs(judges)
		if err != nil {
			return err
		}
		for fam, cmd := range js {
			cfg.Judges = append(cfg.Judges, Judge{Family: fam, Cmd: strings.Fields(cmd)})
		}
		if len(cfg.Judges) != 0 && len(cfg.Judges) != 2 {
			return fmt.Errorf("score: two judges, one of each family, or none")
		}
		sortJudges(cfg.Judges)
		if readings != "" {
			if err := readJSON(readings, &cfg.Readings); err != nil {
				return err
			}
		}
		cfg.Reserve, cfg.RunChecksHere = reserve, checksHere
		for _, x := range strings.Split(only, ",") {
			if x = strings.TrimSpace(x); x != "" {
				cfg.Only = append(cfg.Only, x)
			}
		}
		rs, dirs, refused, err := loadRuns(runsDir)
		if err != nil {
			return err
		}
		for _, x := range refused {
			fmt.Fprintf(os.Stderr, "tiers: not a run (the meter refused it; counts neither way): %s\n", x)
		}
		// One run that cannot be scored does not stop the others; it is
		// said, and the command fails at the end.
		scores, skipped, failed, err := scoreAll(rs, dirs, cfg)
		if err != nil {
			return err
		}
		for _, x := range skipped {
			fmt.Fprintf(os.Stderr, "tiers: left out: %s\n", x)
		}
		for _, x := range failed {
			fmt.Fprintf(os.Stderr, "tiers: not scored: %s\n", x)
		}
		for _, s := range scores {
			fmt.Printf("%s by %s: %s\n", s.Case, s.Arm, verdictWord(s))
		}
		if err := writeJSON(out, scores); err != nil {
			return err
		}
		if len(failed) > 0 {
			return fmt.Errorf("%d runs not scored: %s", len(failed), strings.Join(failed, "; "))
		}
		return nil
	case "report":
		var scores []Score
		if err := readJSON(scoresPath, &scores); err != nil {
			return err
		}
		cfg := reportConfig{Seed: seed, Margin: map[string]float64{"check": 15, "scoped": 15, "work": 15, "hard": 15}, Factors: map[string]Factor{}}
		if err := readJSON(armsPath, &cfg.Arms); err != nil {
			return err
		}
		ms, err := pairs(margins)
		if err != nil {
			return err
		}
		for k, v := range ms {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("--margin %s: %v", k, err)
			}
			cfg.Margin[k] = f
		}
		if factorsPath != "" {
			if err := readJSON(factorsPath, &cfg.Factors); err != nil {
				return err
			}
		}
		if err := checkArms(cfg.Arms, scores); err != nil {
			return err
		}
		// The set the arms are held to: a kind is decided only where every
		// arm and the reference have a known score of each of its cases.
		if selPath == "" {
			return fmt.Errorf("report: --selection FILE (the set's selection.json), which the rule holds every arm to")
		}
		var sel Selection
		if err := readJSON(selPath, &sel); err != nil {
			return err
		}
		cfg.Set = sel.Set
		if cfg.Set == nil {
			cfg.Set = map[string][]string{}
		}
		krs := report(scores, cfg)
		if err := writeJSON(filepath.Join(out, "report.json"), krs); err != nil {
			return err
		}
		md := markdown(krs)
		fmt.Print(md)
		return os.WriteFile(filepath.Join(out, "report.md"), []byte(md), 0o644)
	}
	return fmt.Errorf("no command %q; say:\n%s", args[0], usage)
}

func sortJudges(js []Judge) {
	if len(js) == 2 && js[0].Family > js[1].Family {
		js[0], js[1] = js[1], js[0]
	}
}

func verdictWord(s Score) string {
	switch {
	case s.Unscorable != "":
		return "unscorable: " + s.Unscorable
	case s.Success == nil:
		return "the judges differ (read it)"
	case *s.Success:
		return "success"
	case !s.BudgetKept:
		return "failure (over its budget)"
	}
	return "failure"
}
