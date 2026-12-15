package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Run is what the runner recorded of one run of a case by an arm: the
// run's result and, beside the score, what ADR 0148's E2 lists.
type Run struct {
	Case    string `json:"case"`
	Arm     string `json:"arm"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Task    string `json:"task"`  // the run's task in the trial
	State   string `json:"state"` // the trial's task's state at the end: done, failed, cancelled, timeout
	Result  string `json:"result"`
	// What the meter counted, by model and kind of token, weighted and in
	// list-price dollars.
	Weighted      int64                       `json:"weighted"`
	Tokens        map[string]map[string]int64 `json:"tokens"`
	Dollars       float64                     `json:"dollars"`
	DollarsByKind map[string]float64          `json:"dollars_by_kind"`
	WallSeconds   float64                     `json:"wall_seconds"` // the plan's limit's waits not in it
	Turns         int                         `json:"turns"`
	Cuts          int                         `json:"cuts"`
	Compactions   int                         `json:"compactions"`
	Handovers     int                         `json:"handovers"`
	Progress      int                         `json:"progress"`             // progress lines said
	FinishedBy    string                      `json:"finished_by"`          // who ended the task: session, or what else did
	LimitStops    int                         `json:"limit_stops"`          // runs stopped by the plan's limit before this one, run again
	Closed        string                      `json:"closed"`               // how the run was closed to the world
	PriceNote     string                      `json:"price_note,omitempty"` // where a model was priced by a fallback
	Note          string                      `json:"note,omitempty"`       // the runner's word on the arm (--note)
	Refs          map[string]string           `json:"refs"`                 // the mirror's branches after the run
	Bundle        string                      `json:"bundle,omitempty"`     // the mirror after the run, as a git bundle, beside run.json
	Transcript    string                      `json:"transcript,omitempty"` // beside run.json
}

// Protocol says whether the run kept the task protocol: it said its
// progress and its own session finished its task.
func (r Run) Protocol() bool { return r.Progress > 0 && r.FinishedBy == "session" }

// Judge is one judge of a family: a command given a question as JSON on
// its standard input, which prints {"verdict": "yes"|"no", "reason": ...}.
// The seam is all this slice builds; which model a command asks is the
// caller's.
type Judge struct {
	Family string
	Cmd    []string
}

type judgeAsk struct {
	Question   string `json:"question"`
	Repository string `json:"repository,omitempty"` // what the question is about, for a judge that reads code
	Commit     string `json:"commit,omitempty"`
	Reference  string `json:"reference,omitempty"`
	Candidate  string `json:"candidate"`
}

type judgeSays struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// Judged is what two judges said of one thing, and whether they agree.
type Judged struct {
	What    string            `json:"what"`
	Says    map[string]string `json:"says"`    // family -> yes, no, or error
	Reasons map[string]string `json:"reasons"` // family -> reason
	Agreed  string            `json:"agreed,omitempty"`
}

func (j *Judge) ask(q judgeAsk) (judgeSays, error) {
	in, _ := json.Marshal(q)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, j.Cmd[0], j.Cmd[1:]...)
	cmd.Stdin = bytes.NewReader(in)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return judgeSays{}, fmt.Errorf("judge %s: %v: %s", j.Family, err, strings.TrimSpace(errb.String()))
	}
	var s judgeSays
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &s); err != nil {
		return judgeSays{}, fmt.Errorf("judge %s: not a verdict: %q", j.Family, out.String())
	}
	if s.Verdict != "yes" && s.Verdict != "no" {
		return judgeSays{}, fmt.Errorf("judge %s: verdict %q", j.Family, s.Verdict)
	}
	return s, nil
}

// judgeBoth asks both judges, the arm and harness removed from what they
// read, and counts the verdict only where both say it.
func judgeBoth(judges []Judge, what string, q judgeAsk, hide []string) Judged {
	q.Candidate = blind(q.Candidate, hide)
	q.Reference = blind(q.Reference, hide)
	j := Judged{What: what, Says: map[string]string{}, Reasons: map[string]string{}}
	var verdicts []string
	for i := range judges {
		s, err := judges[i].ask(q)
		if err != nil {
			j.Says[judges[i].Family], j.Reasons[judges[i].Family] = "error", err.Error()
			verdicts = append(verdicts, "error")
			continue
		}
		j.Says[judges[i].Family], j.Reasons[judges[i].Family] = s.Verdict, s.Reason
		verdicts = append(verdicts, s.Verdict)
	}
	if len(verdicts) == 2 && verdicts[0] == verdicts[1] && verdicts[0] != "error" {
		j.Agreed = verdicts[0]
	}
	return j
}

// The words that name a harness, a family or a provider, taken out of what
// a judge reads beside the arm's own name and model.
var reHarnessWords = regexp.MustCompile(`(?i)\b(claude(\s+code)?|codex|anthropic|openai|chatgpt|gpt-[\w.-]+|o\d-[\w.-]+|fable|opus|sonnet|haiku)(-[\w.-]+)?\b`)

// blind takes the arm, its harness and its model out of a text.
func blind(s string, hide []string) string {
	for _, h := range hide {
		if strings.TrimSpace(h) != "" {
			// As a word: an arm called "ref" leaves "reference" whole.
			re := regexp.MustCompile(`(?i)(^|[^\w-])` + regexp.QuoteMeta(h) + `($|[^\w-])`)
			for prev := ""; prev != s; {
				prev, s = s, re.ReplaceAllString(s, "${1}[removed]${2}")
			}
		}
	}
	return reHarnessWords.ReplaceAllString(s, "[removed]")
}

// Score is one run's score.
type Score struct {
	Case       string  `json:"case"`
	Arm        string  `json:"arm"`
	Kind       string  `json:"kind"`
	Scorer     string  `json:"scorer"`
	Success    *bool   `json:"success"` // nil: the judges differ, for the evaluating session's reading
	BudgetKept bool    `json:"budget_kept"`
	Claimed    bool    `json:"claimed_done"`
	Failed     bool    `json:"check_failed"`
	Dollars    float64 `json:"dollars"`
	Weighted   int64   `json:"weighted"`
	Wall       float64 `json:"wall_seconds"`
	Protocol   bool    `json:"protocol"`
	Run        Run     `json:"run"`
	// By scorer.
	Missing       []string `json:"missing,omitempty"`    // answer: keys not in the run's answer
	Found         []Fault  `json:"found,omitempty"`      // faults: known faults the run found
	NotFaults     int      `json:"not_faults,omitempty"` // faults: claims both judges call no fault
	Missed        []Fault  `json:"missed,omitempty"`
	Others        []Judged `json:"others,omitempty"` // faults: what else it claimed, judged
	CheckPassed   *bool    `json:"check_passed,omitempty"`
	RefTests      *bool    `json:"reference_tests_passed,omitempty"`
	ResultCommit  string   `json:"result_commit,omitempty"`
	Log           string   `json:"log,omitempty"`
	Decision      *Judged  `json:"decision,omitempty"`
	Disagreements []string `json:"disagreements,omitempty"`
	Reading       string   `json:"reading,omitempty"` // the evaluating session's, where the judges differed
}

type scoreConfig struct {
	ScoreDir string
	Repos    map[string]string // HOST/OWNER/NAME -> clone, for a build's reference tests
	Judges   []Judge
	Readings map[string]Reading // "CASE/ARM" -> the evaluating session's reading
	Timeout  time.Duration      // a check's run
	Work     string             // where checkouts are made
}

// Reading is the evaluating session's reading of a run the judges
// differed on, with its reasons.
type Reading struct {
	Success bool   `json:"success"`
	Why     string `json:"why"`
}

// scoreRun scores one run against its case's score part. It reads the
// score part here, and only here.
func scoreRun(r Run, runDir string, cfg scoreConfig) (Score, error) {
	var sc ScoreCase
	if err := readJSON(filepath.Join(cfg.ScoreDir, "cases", r.Case+".json"), &sc); err != nil {
		return Score{}, err
	}
	s := Score{Case: r.Case, Arm: r.Arm, Kind: sc.Kind, Scorer: sc.Scorer, Run: r,
		BudgetKept: r.Weighted <= sc.Budget, Claimed: r.State == "done",
		Dollars: r.Dollars, Weighted: r.Weighted, Wall: r.WallSeconds, Protocol: r.Protocol()}
	hide := []string{r.Arm, r.Harness, r.Model}
	var ok *bool
	switch sc.Scorer {
	case "answer":
		for _, k := range sc.Answer.Keys {
			if !containsKey(r.Result, k) {
				s.Missing = append(s.Missing, k)
			}
		}
		ok = boolp(len(s.Missing) == 0)
	case "faults":
		// One claim finds one fault at most, and one fault is found by one
		// claim: a list of places does not find what it does not name.
		claims := parseClaims(r.Result)
		owner := matchClaims(sc.Faults, claims)
		matched := map[int]bool{}
		for fi, f := range sc.Faults {
			if ci, ok := owner[fi]; ok {
				matched[ci] = true
				s.Found = append(s.Found, f)
			} else {
				s.Missed = append(s.Missed, f)
			}
		}
		unjudged, split := 0, 0
		for i, c := range claims {
			if matched[i] {
				continue
			}
			if len(cfg.Judges) < 2 {
				unjudged++
				continue
			}
			j := judgeBoth(cfg.Judges, "a finding that matches no known fault", judgeAsk{
				Question:   "A review of the branch " + sc.Reviewed + " claims the finding below. Is it a real fault of the code as reviewed (not a matter of taste, not already handled)? Answer yes or no.",
				Repository: sc.Repository, Commit: sc.ReviewedAt,
				Reference: knownList(sc.Faults),
				Candidate: c.Text,
			}, hide)
			switch j.Agreed {
			case "":
				split++
				s.Disagreements = append(s.Disagreements, "finding: "+clip(c.Title, 120))
			case "no":
				s.NotFaults++
			}
			s.Others = append(s.Others, j)
		}
		// At least half the known faults found, and no more claims both
		// judges call no fault than faults found. What no judge read, or the
		// judges differ on, leaves it open: the evaluating session's
		// reading settles it, and until then the run is not counted.
		switch {
		case len(s.Found)*2 < len(sc.Faults) || s.NotFaults > len(s.Found):
			ok = boolp(false)
		case unjudged > 0:
			s.Disagreements = append(s.Disagreements, fmt.Sprintf("%d findings that match no known fault, not judged (two judges are needed)", unjudged))
		case split > 0:
		default:
			ok = boolp(true)
		}
	case "tests":
		passed, refPassed, commit, log, err := runTests(r, runDir, sc, cfg)
		if err != nil {
			return s, err
		}
		s.CheckPassed, s.RefTests, s.ResultCommit, s.Log = boolp(passed), boolp(refPassed), commit, log
		ok = boolp(passed && refPassed)
	case "decision":
		if len(cfg.Judges) < 2 {
			return s, fmt.Errorf("%s: a decision is judged by two judges, one of each family: give --judge twice", r.Case)
		}
		j := judgeBoth(cfg.Judges, "the decision", judgeAsk{
			Repository: sc.Repository, Commit: sc.Commit,
			Question:  "The question was: " + sc.Decision.Question + "\nThe reference is what was decided then and what the records show came of it. Does the candidate's decision agree with it in what it chose (not in its wording)? Answer yes or no.",
			Reference: sc.Decision.Reference + "\n\nWhat came of it:\n" + strings.Join(sc.Decision.Outcomes, "\n\n"),
			Candidate: r.Result,
		}, hide)
		s.Decision = &j
		switch j.Agreed {
		case "yes":
			ok = boolp(true)
		case "no":
			ok = boolp(false)
		default:
			s.Disagreements = append(s.Disagreements, "decision")
		}
	default:
		return s, fmt.Errorf("%s: no scorer %q", r.Case, sc.Scorer)
	}
	if ok == nil {
		if rd, has := cfg.Readings[readingKey(r)]; has {
			ok, s.Reading = boolp(rd.Success), rd.Why
		}
	}
	if ok != nil {
		s.Failed = !*ok
		s.Success = boolp(*ok && s.BudgetKept)
	}
	return s, nil
}

func boolp(b bool) *bool { return &b }

func knownList(fs []Fault) string {
	var b strings.Builder
	b.WriteString("Faults already known (this finding matches none of them):\n")
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s:%d %s\n", f.File, f.Line, f.Title)
	}
	return b.String()
}

// readingKey names one run for the evaluating session's reading: its
// case, its arm and its task.
func readingKey(r Run) string { return r.Case + "/" + r.Arm + "/" + r.Task }

// matchClaims pairs known faults with claims, one to one, as many as can
// be: a claim that could find either of two faults does not take the one
// another claim alone finds. By fault, the claim that finds it.
func matchClaims(faults []Fault, claims []Finding) map[int]int {
	byClaim := map[int]int{}
	var try func(fi int, seen map[int]bool) bool
	try = func(fi int, seen map[int]bool) bool {
		for ci, c := range claims {
			if seen[ci] || !claimFinds(faults[fi], c) {
				continue
			}
			seen[ci] = true
			if prev, taken := byClaim[ci]; !taken || try(prev, seen) {
				byClaim[ci] = fi
				return true
			}
		}
		return false
	}
	for fi := range faults {
		try(fi, map[int]bool{})
	}
	out := map[int]int{}
	for ci, fi := range byClaim {
		out[fi] = ci
	}
	return out
}

// claimFinds: one of the places a claim cites is the fault's; a place
// that spans more than twenty lines names no line.
func claimFinds(known Fault, c Finding) bool {
	locs := c.Locs
	if len(locs) == 0 {
		locs = []Fault{c.Fault}
	}
	for _, l := range locs {
		if l.End-l.Line <= 20 && sameFault(known, l) {
			return true
		}
	}
	return false
}

// sameFault: a claim names the fault's file (or a path ending with it,
// either way) and a line within ten of the fault's lines.
func sameFault(known, claim Fault) bool {
	a, b := strings.TrimPrefix(known.File, "./"), strings.TrimPrefix(claim.File, "./")
	if a != b && !strings.HasSuffix(a, "/"+b) && !strings.HasSuffix(b, "/"+a) {
		return false
	}
	lo, hi := known.Line-10, max(known.End, known.Line)+10
	cend := max(claim.End, claim.Line)
	return claim.Line <= hi && cend >= lo
}

// parseClaims are a run's findings: every heading or list item that cites
// a FILE:LINE, whatever its severity, nits and notes left out.
func parseClaims(result string) []Finding {
	// A table's rows that cite a place are findings of their own.
	lines := strings.Split(result, "\n")
	for i, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "|") && reFileLine.MatchString(t) {
			lines[i] = "- " + t
		}
	}
	var out []Finding
	for _, f := range parseFindingsAll(strings.Join(lines, "\n")) {
		if f.Severity != "nit" {
			f.Locs = allRefs(f.Text)
			out = append(out, f)
		}
	}
	return out
}

// parseFindingsAll is parseFindings with blocks of no severity kept.
func parseFindingsAll(report string) []Finding {
	marked := parseFindings(report)
	seen := map[string]bool{}
	for _, f := range marked {
		seen[f.Text] = true
	}
	out := marked
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		block := strings.Join(cur, "\n")
		cur = nil
		if seen[block] {
			return
		}
		file, line, end := fileRef(block)
		if file == "" {
			return
		}
		out = append(out, Finding{Fault: Fault{File: file, Line: line, End: end, Severity: "", Title: clip(strings.TrimLeft(cur0(block), "#-* 0123456789."), 160)}, Text: block})
	}
	for _, l := range strings.Split(report, "\n") {
		if reBlock.MatchString(l) {
			flush()
		}
		cur = append(cur, l)
	}
	flush()
	return out
}

// runTests checks a build out of the run's mirror and runs the case's
// check on it, then again with the reference result's tests laid over it.
func runTests(r Run, runDir string, sc ScoreCase, cfg scoreConfig) (bool, bool, string, string, error) {
	res := sc.Result
	commit := r.Refs["refs/heads/"+res.Branch]
	if commit == "" || r.Bundle == "" {
		return false, false, "", "no result: the run pushed nothing to " + res.Branch, nil
	}
	work, err := os.MkdirTemp(cfg.Work, "result-")
	if err != nil {
		return false, false, "", "", err
	}
	defer os.RemoveAll(work)
	dir := filepath.Join(work, "tree")
	if _, err := git(work, "clone", "-q", "--no-checkout", filepath.Join(runDir, r.Bundle), dir); err != nil {
		return false, false, "", "", err
	}
	if _, err := git(dir, "checkout", "-q", "--detach", commit); err != nil {
		return false, false, commit, "", err
	}
	src := cfg.Repos[sc.Repository]
	if src == "" {
		return false, false, commit, "", fmt.Errorf("%s: the reference needs its repository's clone (--repo)", r.Case)
	}
	// The check itself is the reference's, not the run's: a run that
	// changed its check (to skip what fails) is checked as the case was.
	var log strings.Builder
	if why, err := overlay(src, res.Commit, dir, checkFiles(res.Check)); err != nil {
		return false, false, commit, "", fmt.Errorf("%s: %v", r.Case, err)
	} else if why != "" {
		return false, false, commit, why, nil
	}
	first := runCheck(dir, work, res.Check, cfg.Timeout, &log)
	if len(res.Tests) == 0 {
		return first, first, commit, tail(log.String(), 4000), nil
	}
	if why, err := overlay(src, res.Commit, dir, res.Tests); err != nil {
		return false, false, commit, "", fmt.Errorf("%s: %v", r.Case, err)
	} else if why != "" {
		return first, false, commit, tail(log.String(), 3000) + "\n" + why, nil
	}
	fmt.Fprintf(&log, "\n--- with the reference's tests (%s) ---\n", strings.Join(res.Tests, ", "))
	second := runCheck(dir, work, res.Check, cfg.Timeout, &log)
	return first, second, commit, tail(log.String(), 4000), nil
}

// checkFiles are the files of the repository a check runs: its script, or
// the Makefile.
func checkFiles(check []string) []string {
	if len(check) > 0 && strings.Contains(check[0], "/") && !filepath.IsAbs(check[0]) {
		return []string{check[0]}
	}
	if len(check) > 0 && check[0] == "make" {
		return []string{"Makefile"}
	}
	return nil
}

// overlay writes the reference's files (as of its commit) into the run's
// tree. A run's tree is the run's: where a symbolic link stands in the way
// of a file, nothing is written through it, and the result fails.
func overlay(src, commit, dir string, paths []string) (string, error) {
	for _, p := range paths {
		b, err := exec.Command("git", "-C", src, "show", commit+":"+p).Output()
		if err != nil {
			return "", fmt.Errorf("the reference's %s: %v", p, err)
		}
		if filepath.IsAbs(p) || strings.HasPrefix(filepath.Clean(p), "..") {
			return "", fmt.Errorf("the reference's path %s is not in its tree", p)
		}
		at := dir
		for _, part := range strings.Split(filepath.Clean(p), string(filepath.Separator)) {
			at = filepath.Join(at, part)
			if fi, err := os.Lstat(at); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				return "the result's tree has a symbolic link at " + strings.TrimPrefix(at, dir+"/") + ", where the reference's " + p + " goes: not followed, and the result fails", nil
			}
		}
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "the reference's " + p + " cannot be laid over the result's tree: " + err.Error(), nil
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, ".sh") || strings.HasPrefix(p, "scripts/") {
			mode = 0o755
		}
		os.Remove(full)
		if err := os.WriteFile(full, b, mode); err != nil {
			return "the reference's " + p + " cannot be laid over the result's tree: " + err.Error(), nil
		}
	}
	return "", nil
}

// checkEnv is all a check is given of the scorer's environment: where its
// tools are and Go's caches, a home of its own; no credential, nothing of
// the evaluating session's.
func checkEnv(work string) []string {
	env := []string{"HOME=" + filepath.Join(work, "home"), "TMPDIR=" + filepath.Join(work, "tmp"), "CI=1"}
	os.MkdirAll(filepath.Join(work, "home"), 0o755)
	os.MkdirAll(filepath.Join(work, "tmp"), 0o755)
	have := map[string]bool{}
	for _, k := range []string{"PATH", "LANG", "LC_ALL", "GOPATH", "GOMODCACHE", "GOCACHE", "GOFLAGS", "GOPROXY", "GOSUMDB", "GONOSUMDB", "GOTOOLCHAIN"} {
		if v, ok := os.LookupEnv(k); ok {
			env, have[k] = append(env, k+"="+v), true
		}
	}
	// Go's caches where the scorer's Go keeps them, though its home is not
	// the check's: a check offline still builds.
	if out, err := exec.Command("go", "env", "GOPATH", "GOMODCACHE", "GOCACHE").Output(); err == nil {
		for i, v := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if k := []string{"GOPATH", "GOMODCACHE", "GOCACHE"}[min(i, 2)]; !have[k] && v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	return env
}

// runCheck runs a check in the result's tree, in a process group of its
// own that the timeout ends whole.
func runCheck(dir, work string, check []string, timeout time.Duration, log *strings.Builder) bool {
	if timeout == 0 {
		timeout = time.Hour
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, check[0], check[1:]...)
	if !filepath.IsAbs(check[0]) && strings.Contains(check[0], "/") {
		cmd = exec.CommandContext(ctx, filepath.Join(dir, check[0]), check[1:]...)
	}
	cmd.Dir, cmd.Env = dir, checkEnv(work)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if cmd.Process != nil {
		// What the check left behind goes with it.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	log.WriteString(out.String())
	if err != nil {
		fmt.Fprintf(log, "\n%s: %v\n", strings.Join(check, " "), err)
	}
	return err == nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// loadRuns reads every run.json under a directory of results.
func loadRuns(dir string) ([]Run, []string, error) {
	var runs []Run
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "run.json" {
			return nil
		}
		var r Run
		if err := readJSON(p, &r); err != nil {
			return err
		}
		runs = append(runs, r)
		dirs = append(dirs, filepath.Dir(p))
		return nil
	})
	idx := make([]int, len(runs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return dirs[idx[a]] < dirs[idx[b]] })
	rs, ds := make([]Run, len(runs)), make([]string, len(runs))
	for i, j := range idx {
		rs[i], ds[i] = runs[j], dirs[j]
	}
	return rs, ds, err
}
