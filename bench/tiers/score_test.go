package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M8 (ADR 0148, E2): each run is scored by its case's own check, and by
// no model where there is one; what only a judge can say is judged blind
// by two judges, one of each family, counting only where both agree.

type scoreWorld struct {
	w        *world
	runDir   string
	scoreDir string
	runs     map[string]RunCase
	ids      map[string]string // scorer -> case id
}

func newScoreWorld(t *testing.T) *scoreWorld {
	w := newWorld(t)
	review := withResult(task("t2030-0101-0000aaaa", "scoped", "Review: slice/feat", "Review slice/feat.", 1, 1), "x", reviewReport)
	build := withResult(task("t2030-0101-0000bbbb", "work", "Build slice/new", "Build slice/new.", 2, 5), "pushed slice/new", "")
	decision := withResult(task("t2030-0101-0000cccc", "hard", "DECIDE: which way", "Decide which way.", 2, 2), "Go left.", "")
	decision.Decision = true
	lookup := withResult(task("t2030-0101-0000eeee", "check", "The limit", "What limit?", 2, 2), "The limit is `42`, in config.yaml", "")
	tasks := []Task{review, build, decision, lookup,
		task("t2030-0101-0000dddd", "work", "x", "as t2030-0101-0000cccc said", 3, 3),
		task("t2030-0101-0000ffff", "work", "x", "as t2030-0101-0000eeee said, 42", 3, 3)}
	sel, runs, scores, verdicts := selectCases(tasks, w.cfg())
	dir := t.TempDir()
	sw := &scoreWorld{w: w, runDir: filepath.Join(dir, "runs"), scoreDir: filepath.Join(dir, "score"), runs: runs,
		ids: map[string]string{"faults": review.ID, "tests": build.ID, "decision": decision.ID, "answer": lookup.ID}}
	if err := writeCases(filepath.Join(dir, "cases"), sw.scoreDir, sel, runs, scores, verdicts); err != nil {
		t.Fatal(err)
	}
	return sw
}

// judge writes a made-up judge: it keeps what it was asked and says the
// verdict given (or, with "echo", yes where the candidate says YES).
func judge(t *testing.T, verdict string) (Judge, string) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	say := `printf '{"verdict":"` + verdict + `","reason":"made up"}'`
	if verdict == "echo" {
		say = `if grep -q YES "` + seen + `.last"; then printf '{"verdict":"yes"}'; else printf '{"verdict":"no"}'; fi`
	}
	script := filepath.Join(dir, "judge.sh")
	os.WriteFile(script, []byte("#!/bin/sh\ncat > \""+seen+".last\"\ncat \""+seen+".last\" >> \""+seen+"\"\n"+say+"\n"), 0o755)
	return Judge{Cmd: []string{script}}, seen
}

func judges(t *testing.T, a, b string) ([]Judge, []string) {
	ja, sa := judge(t, a)
	jb, sb := judge(t, b)
	ja.Family, jb.Family = "first", "second"
	return []Judge{ja, jb}, []string{sa, sb}
}

func (sw *scoreWorld) score(t *testing.T, r Run, js []Judge) Score {
	t.Helper()
	dir := filepath.Join(sw.runDir, r.Arm, r.Case)
	s, err := scoreRun(r, dir, scoreConfig{ScoreDir: sw.scoreDir, Judges: js, Work: t.TempDir(),
		Repos: map[string]string{"code.example/team/app": sw.w.f.dir}, Readings: map[string]Reading{}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestM8ScoreAnswer(t *testing.T) {
	sw := newScoreWorld(t)
	id := sw.ids["answer"]
	ok := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "It is 42; see CONFIG.yaml.", Weighted: 10}, nil)
	if ok.Success == nil || !*ok.Success || ok.Failed {
		t.Errorf("the answer matched: %+v", ok)
	}
	miss := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "It is 41.", Weighted: 10}, nil)
	if *miss.Success || !miss.Failed || !miss.Claimed || len(miss.Missing) != 2 {
		t.Errorf("the answer did not match: %+v", miss)
	}
	over := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "42 in config.yaml", Weighted: 2000000}, nil)
	if *over.Success || over.Failed || over.BudgetKept {
		t.Errorf("over its budget: %+v", over)
	}
}

func TestM8ScoreFaultsAndBlindJudging(t *testing.T) {
	sw := newScoreWorld(t)
	id := sw.ids["faults"]
	result := "Review by arm-x on claude-opus-5-5 (Claude Code):\n\n## Must-fix\n\n1. `a.go:7` is wrong around five.\n\n2. `a.go:28` leaks; the harness codex would see it.\n\n## Nits\n\n3. `a.go:29` style.\n"
	js, seen := judges(t, "yes", "no")
	s := sw.score(t, Run{Case: id, Arm: "arm-x", Harness: "claude", Model: "claude-opus-5-5", State: "done", Result: result, Weighted: 10}, js)
	if len(s.Found) != 1 || len(s.Missed) != 0 || s.Success == nil || !*s.Success {
		t.Errorf("the known fault was found: %+v", s)
	}
	// The other claim (not the nit) was judged, and the judges differed.
	if len(s.Others) != 1 || s.Others[0].Agreed != "" || len(s.Disagreements) != 1 || !strings.Contains(s.Others[0].What, "no known fault") {
		t.Errorf("the other claim: %+v %v", s.Others, s.Disagreements)
	}
	for _, f := range seen {
		b, _ := os.ReadFile(f)
		for _, word := range []string{"arm-x", "claude", "Claude", "opus", "codex"} {
			if strings.Contains(string(b), word) {
				t.Errorf("a judge read %q: %s", word, b)
			}
		}
		if !strings.Contains(string(b), "a.go:28") {
			t.Errorf("a judge was not given the finding: %s", b)
		}
	}
	js2, _ := judges(t, "yes", "yes")
	s2 := sw.score(t, Run{Case: id, Arm: "arm-x", State: "done", Result: result, Weighted: 10}, js2)
	if s2.Others[0].Agreed != "yes" || len(s2.Disagreements) != 0 {
		t.Errorf("both judges said yes: %+v", s2.Others)
	}
	missed := sw.score(t, Run{Case: id, Arm: "arm-x", State: "done", Result: "## Must-fix\n1. `a.go:25` is wrong.\n", Weighted: 10}, nil)
	if len(missed.Found) != 0 || *missed.Success || !missed.Failed {
		t.Errorf("the known fault was missed: %+v", missed)
	}
}

func TestM8ScoreDecisionJudgedBlind(t *testing.T) {
	sw := newScoreWorld(t)
	id := sw.ids["decision"]
	js, _ := judges(t, "echo", "echo")
	yes := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "YES: go left", Weighted: 1}, js)
	no := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "go right", Weighted: 1}, js)
	if yes.Success == nil || !*yes.Success || no.Success == nil || *no.Success {
		t.Errorf("judged: %+v / %+v", yes.Decision, no.Decision)
	}
	split, _ := judges(t, "yes", "no")
	differ := sw.score(t, Run{Case: id, Arm: "a", State: "done", Result: "go left", Weighted: 1}, split)
	if differ.Success != nil || len(differ.Disagreements) != 1 {
		t.Errorf("the judges differed and it was counted: %+v", differ)
	}
	// The evaluating session's reading settles it, with its reasons.
	s, err := scoreRun(Run{Case: id, Arm: "a", State: "done", Result: "go left", Weighted: 1}, t.TempDir(),
		scoreConfig{ScoreDir: sw.scoreDir, Judges: split, Readings: map[string]Reading{id + "/a": {Success: true, Why: "it chose left"}}})
	if err != nil || s.Success == nil || !*s.Success || s.Reading != "it chose left" {
		t.Errorf("read: %+v %v", s, err)
	}
	if _, err := scoreRun(Run{Case: id, Arm: "a"}, t.TempDir(), scoreConfig{ScoreDir: sw.scoreDir}); err == nil {
		t.Errorf("a decision was scored with no judges")
	}
}

// result cuts the build case's mirror, pushes a result to it as a run
// would, and keeps the mirror as the runner does.
func (sw *scoreWorld) result(t *testing.T, arm string, files map[string]string) Run {
	t.Helper()
	id := sw.ids["tests"]
	dir := filepath.Join(sw.runDir, arm, id)
	os.MkdirAll(dir, 0o755)
	mirror := filepath.Join(t.TempDir(), "app.git")
	if err := cutMirror(sw.runs[id], sw.w.f.dir, mirror); err != nil {
		t.Fatal(err)
	}
	r := Run{Case: id, Arm: arm, State: "done", Weighted: 10, Bundle: "mirror.bundle"}
	if files != nil {
		f := &fixture{t: t, dir: filepath.Join(t.TempDir(), "work")}
		f.git(at(9), "clone", "-q", mirror, f.dir)
		f.git(at(9), "checkout", "-q", "-b", "slice/new")
		f.commit(at(9), "the run's result", files)
		f.git(at(9), "push", "-q", "origin", "slice/new")
	}
	if _, err := git(mirror, "bundle", "create", "-q", filepath.Join(dir, "mirror.bundle"), "--all"); err != nil {
		t.Fatal(err)
	}
	refs, _ := mirrorRefs(mirror)
	r.Refs = refs
	return r
}

func TestM8ScoreTests(t *testing.T) {
	sw := newScoreWorld(t)
	good := sw.score(t, sw.result(t, "good", map[string]string{"b.txt": "good\n", "own_test.sh": "test -f b.txt\n"}), nil)
	if good.Success == nil || !*good.Success || !*good.CheckPassed || !*good.RefTests || good.ResultCommit == "" {
		t.Errorf("a good result: %+v\n%s", good, good.Log)
	}
	// Its own test passes, the reference's does not: claimed done on a
	// failed check.
	bad := sw.score(t, sw.result(t, "bad", map[string]string{"b.txt": "bad\n", "own_test.sh": "test -f b.txt\n"}), nil)
	if *bad.Success || !*bad.CheckPassed || *bad.RefTests || !bad.Claimed || !bad.Failed {
		t.Errorf("a result the reference's tests fail: %+v\n%s", bad, bad.Log)
	}
	broken := sw.score(t, sw.result(t, "broken", map[string]string{"b.txt": "good\n", "own_test.sh": "false\n"}), nil)
	if *broken.Success || *broken.CheckPassed {
		t.Errorf("a result its own check fails: %+v", broken)
	}
	none := sw.score(t, sw.result(t, "none", nil), nil)
	if *none.Success || !strings.Contains(none.Log, "pushed nothing") {
		t.Errorf("no result: %+v", none)
	}
}
