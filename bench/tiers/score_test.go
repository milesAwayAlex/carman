package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	build := withResult(task("t2030-0101-0000bbbb", "work", "Build slice/new", "Build slice/new: b.txt says good.", 2, 5), "pushed slice/new", "")
	decision := withResult(task("t2030-0101-0000cccc", "hard", "DECIDE: which way", "Decide which way.", 2, 2), "Go left.", "")
	decision.Decision = true
	lookup := withResult(task("t2030-0101-0000eeee", "check", "The limit", "What limit?", 2, 2), "The limit is `42`, in config.yaml", "")
	tasks := []Task{review, build, decision, lookup,
		task("t2030-0101-0000dddd", "work", "x", "as t2030-0101-0000cccc said", 3, 3),
		task("t2030-0101-0000ffff", "work", "x", "as t2030-0101-0000eeee said, 42 in config.yaml", 3, 3)}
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
	s, err := scoreRun(r, dir, scoreConfig{ScoreDir: sw.scoreDir, Judges: js, Work: t.TempDir(), RunChecksHere: true,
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
	// The known fault was found, but the judges differ on the other claim:
	// the run is open until a reading settles it (review S1).
	if len(s.Found) != 1 || len(s.Missed) != 0 || s.Success != nil {
		t.Errorf("the known fault was found, the judges differ: %+v", s)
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
	if s2.Others[0].Agreed != "yes" || len(s2.Disagreements) != 0 || s2.Success == nil || !*s2.Success {
		t.Errorf("both judges said yes: %+v", s2.Others)
	}
	// No judges: a claim that matches no known fault is not judged, and the
	// run is not counted a success (review M4).
	unjudged := sw.score(t, Run{Case: id, Arm: "arm-x", State: "done", Result: result, Weighted: 10}, nil)
	if len(unjudged.Found) != 1 || unjudged.Success != nil || len(unjudged.Disagreements) != 1 {
		t.Errorf("claims not judged: %+v", unjudged)
	}
	read, err := scoreRun(Run{Case: id, Arm: "arm-x", State: "done", Result: result, Weighted: 10}, filepath.Join(sw.runDir, "arm-x", id),
		scoreConfig{ScoreDir: sw.scoreDir, Work: t.TempDir(), Repos: map[string]string{"code.example/team/app": sw.w.f.dir},
			Readings: map[string]Reading{id + "/arm-x/": {Success: true, Why: "the other claim is a fault too"}}})
	if err != nil || read.Success == nil || !*read.Success {
		t.Errorf("a reading settles it: %+v %v", read, err)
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
	s, err := scoreRun(Run{Case: id, Arm: "a", Task: "t-run", State: "done", Result: "go left", Weighted: 1}, t.TempDir(),
		scoreConfig{ScoreDir: sw.scoreDir, Judges: split, Readings: map[string]Reading{id + "/a/t-run": {Success: true, Why: "it chose left"}}})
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
	// A run that changed its check to pass whatever its tests say: the
	// check is the reference's.
	rigged := sw.score(t, sw.result(t, "rigged", map[string]string{"b.txt": "good\n", "own_test.sh": "false\n", "scripts/test.sh": "#!/bin/sh\nexit 0\n"}), nil)
	if *rigged.Success || *rigged.CheckPassed {
		t.Errorf("a run that rewrote its check passed: %+v\n%s", rigged, rigged.Log)
	}
	// A link where the reference's test goes: nothing is written through it.
	outside := filepath.Join(t.TempDir(), "outside")
	linked := sw.score(t, sw.result(t, "linked", map[string]string{"b.txt": "good\n", "b_test.sh": "->" + outside}), nil)
	if *linked.Success || !strings.Contains(linked.Log, "symbolic link") {
		t.Errorf("a link in the way: %+v\n%s", linked, linked.Log)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("the scorer wrote through a run's link")
	}
	// The check is given nothing of the scorer's environment.
	t.Setenv("BENCH_SECRET_WORD", "a-credential")
	env := sw.score(t, sw.result(t, "env", map[string]string{"b.txt": "good\n", "own_test.sh": "env; test -z \"$BENCH_SECRET_WORD\"\n"}), nil)
	if !*env.CheckPassed || strings.Contains(env.Log, "a-credential") {
		t.Errorf("the check read the scorer's environment: %+v\n%s", env, env.Log)
	}
	none := sw.score(t, sw.result(t, "none", nil), nil)
	if *none.Success || !strings.Contains(none.Log, "no branch slice/new") {
		t.Errorf("no result: %+v", none)
	}
	// A result committed and not pushed (its brief said not to) is read
	// from its session's work, as the runner keeps it.
	kept := sw.result(t, "kept", nil)
	f := &fixture{t: t, dir: filepath.Join(t.TempDir(), "work")}
	f.git(at(9), "clone", "-q", filepath.Join(sw.runDir, "kept", sw.ids["tests"], "mirror.bundle"), f.dir)
	f.git(at(9), "checkout", "-q", "-b", "slice/new")
	f.commit(at(9), "the run's result", map[string]string{"b.txt": "good\n", "own_test.sh": "test -f b.txt\n"})
	wb := filepath.Join(sw.runDir, "kept", sw.ids["tests"], "work", "s-1", "1.bundle")
	os.MkdirAll(filepath.Dir(wb), 0o755)
	if _, err := git(f.dir, "bundle", "create", "-q", wb, "--branches"); err != nil {
		t.Fatal(err)
	}
	head, _ := git(f.dir, "rev-parse", "HEAD")
	kept.Work = []WorkBundle{{Bundle: "work/s-1/1.bundle", Path: "app", Refs: map[string]string{"refs/heads/slice/new": strings.TrimSpace(head)}}}
	// The runs given by a relative path, as a caller may.
	t.Chdir(filepath.Dir(sw.runDir))
	sw.runDir = filepath.Base(sw.runDir)
	if k := sw.score(t, kept, nil); k.Success == nil || !*k.Success || k.ResultCommit != strings.TrimSpace(head) {
		t.Errorf("a result kept in the run's work: %+v\n%s", k, k.Log)
	}
}

// A check that leaves a process behind holding its output is ended whole
// at its timeout.
func TestM8CheckTimeoutEndsTheGroup(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "check.sh"), []byte("#!/bin/sh\n(sleep 300; echo late) &\nsleep 300\n"), 0o755)
	var log strings.Builder
	start := time.Now()
	if runCheck(dir, t.TempDir(), []string{"./check.sh"}, 2*time.Second, &log) {
		t.Errorf("a check that timed out passed")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("the timeout took %v", d)
	}
}

// A claim finds a fault by a place it names, a span of a whole file names
// none; tables and prose with two places are read; claims both judges
// call no fault count against the run.
func TestM8ScoreClaims(t *testing.T) {
	sw := newScoreWorld(t)
	id := sw.ids["faults"]
	run := func(result string, js []Judge) Score {
		return sw.score(t, Run{Case: id, Arm: "ref", Task: "t-1", State: "done", Result: result, Weighted: 10}, js)
	}
	if s := run("## Must-fix\n1. Read `a.go:1-400`, it is all wrong.\n", nil); len(s.Found) != 0 {
		t.Errorf("a span of the file found the fault: %+v", s.Found)
	}
	if s := run("| Severity | Where | What |\n|---|---|---|\n| must-fix | x.go:3 | bad |\n| must-fix | a.go:5 | wrong |\n", nil); len(s.Found) != 1 {
		t.Errorf("a table's second row: %+v", s)
	}
	if s := run("## Must-fix\n1. Both `x.go:3` and `a.go:6` are wrong.\n", nil); len(s.Found) != 1 {
		t.Errorf("an item citing two places: %+v", s)
	}
	no, seen := judges(t, "no", "no")
	s := run("## Must-fix\n1. `a.go:5` is wrong.\n2. `x.go:3` is wrong.\n3. `y.go:9` is wrong, the reference says so.\n", no)
	if len(s.Found) != 1 || s.NotFaults != 2 || *s.Success || !s.Failed {
		t.Errorf("two claims no fault and one found: %+v", s)
	}
	b, _ := os.ReadFile(seen[0])
	if !strings.Contains(string(b), `"repository":"code.example/team/app"`) || !strings.Contains(string(b), `"commit":"`+sw.w.f1+`"`) {
		t.Errorf("the judge was not told what the review was of: %s", b)
	}
	if !strings.Contains(string(b), "reference says") || strings.Contains(string(b), "removed]erence") {
		t.Errorf("the arm's name was taken out of a word: %s", b)
	}
}

func TestM8ClaimsMatchedWholeAndBlindAdjacent(t *testing.T) {
	// The first claim could find either fault; the second only the first.
	faults := []Fault{{File: "a.go", Line: 10}, {File: "a.go", Line: 25}}
	claims := []Finding{{Fault: Fault{File: "a.go", Line: 18}}, {Fault: Fault{File: "a.go", Line: 5}}}
	if got := matchClaims(faults, claims); len(got) != 2 || got[0] != 1 || got[1] != 0 {
		t.Errorf("matched %v, want both faults found", got)
	}
	if b := blind("arm-x arm-x, then arm-x.", []string{"arm-x"}); strings.Contains(b, "arm-x") {
		t.Errorf("an arm's name left in: %q", b)
	}
}

// M8 (E3 stage 1): the build cases' controls alone, before any run, so a
// case whose check tells no result apart is known before a run is spent.
func TestM8ControlsBeforeAnyRun(t *testing.T) {
	sw := newScoreWorld(t)
	cfg := scoreConfig{ScoreDir: sw.scoreDir, Work: t.TempDir(), RunChecksHere: true, controls: map[string]*Control{},
		Repos: map[string]string{"code.example/team/app": sw.w.f.dir}}
	cs, err := controlsOf(cfg, nil)
	if err != nil || len(cs) != 1 || cs[0].Case != sw.ids["tests"] || cs[0].Why != "" || !cs[0].ReferencePass || !cs[0].BaseFails {
		t.Fatalf("the set's build case's control: %+v %v", cs, err)
	}
	// A score part given only its build cases (score-checks): the set's
	// other cases, which it does not hold, are not asked for.
	for kind, ids := range map[string]string{"faults": sw.ids["faults"], "answer": sw.ids["answer"]} {
		if err := os.Remove(filepath.Join(sw.scoreDir, "cases", ids+".json")); err != nil {
			t.Fatal(kind, err)
		}
	}
	if cs, err := controlsOf(cfg, nil); err != nil || len(cs) != 1 {
		t.Fatalf("with the builds alone: %+v %v", cs, err)
	}
	// A case of another scorer named is not a build: nothing to run.
	if cs, err := controlsOf(cfg, []string{sw.ids["decision"]}); err != nil || len(cs) != 0 {
		t.Errorf("a review's control: %+v %v", cs, err)
	}
}

// M8 (E3 stage 1): a check's log keeps why a test failed, though the
// packages after it push it out of the end that is kept.
func TestM8ACheckLogKeepsWhyItFailed(t *testing.T) {
	out := "ok  \tx/a\t1s\n--- FAIL: TestHeld (0.10s)\n    held_test.go:42: the volume is still held\nFAIL\nFAIL\tx/cmd/d\t29.8s\n" +
		strings.Repeat("ok  \tx/other\t0.1s\n", 400)
	got := checkLog(out, 3000)
	for _, want := range []string{"--- FAIL: TestHeld", "held_test.go:42: the volume is still held", "FAIL\tx/cmd/d"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lost %q:\n%s", want, got[:400])
		}
	}
	if !strings.HasSuffix(got, "ok  \tx/other\t0.1s\n") || len(got) > 6100 {
		t.Errorf("its end, within the limit: %d bytes", len(got))
	}
	if checkLog("all ok\n", 3000) != "all ok\n" {
		t.Error("a log that fits is itself")
	}
	// A build's error, and a long first failure that does not take the
	// room of the failing packages named after it (review 4).
	out = "# x/cmd/d\ncmd/d/main.go:12:3: undefined: y\nFAIL\tx/cmd/d [build failed]\n" +
		"--- FAIL: TestA (0.1s)\n    a_test.go:9: " + strings.Repeat("diff ", 2000) + "\nFAIL\tx/a\t1s\n" +
		strings.Repeat("ok  \tx/other\t0.1s\n", 400)
	got = checkLog(out, 3000)
	for _, want := range []string{"# x/cmd/d", "main.go:12:3: undefined: y", "FAIL\tx/cmd/d [build failed]", "FAIL\tx/a\t1s"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lost %q", want)
		}
	}
	if strings.Count(got, "diff ") > 100 {
		t.Error("a long line is cut")
	}
}

// A build case that goes on with a branch already there: a run that
// committed on it and did not push is read from its work, not at the
// branch's starting commit, which its mirror still holds (E3 stage 1:
// t1210-0251's four runs were first scored at the starting commit).
func TestM8ResultOnAGivenBranchKeptInWork(t *testing.T) {
	res := Result{Branch: "slice/fix", From: "f0"}
	run := func(mirror string, work ...string) Run {
		r := Run{Bundle: "mirror.bundle", Refs: map[string]string{}}
		if mirror != "" {
			r.Refs["refs/heads/slice/fix"] = mirror
		}
		for i, c := range work {
			r.Work = append(r.Work, WorkBundle{Bundle: fmt.Sprintf("work/s-%d/1.bundle", i), Refs: map[string]string{"refs/heads/slice/fix": c}})
		}
		return r
	}
	str := func(cs []resultCand) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.commit+"@"+c.bundle)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name string
		r    Run
		want string
	}{
		{"pushed", run("p1", "w1"), "p1@mirror.bundle"},
		{"not pushed, branch given", run("f0", "w1"), "w1@work/s-0/1.bundle f0@mirror.bundle"},
		{"not pushed, the latest session that moved it first", run("f0", "w1", "w2", "f0"), "w2@work/s-1/1.bundle w1@work/s-0/1.bundle f0@mirror.bundle"},
		{"not pushed, new branch", run("", "w1"), "w1@work/s-0/1.bundle"},
		{"nothing done", run("f0", "f0"), "f0@mirror.bundle"},
		{"deleted from the mirror, the work at its start", run("", "f0"), "f0@work/s-0/1.bundle"},
		{"no branch", run(""), ""},
	} {
		if got := str(resultRefs(c.r, res)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A branch the task made: no starting commit, the pushed one wins.
	if got := str(resultRefs(run("p1", "w1"), Result{Branch: "slice/fix"})); got != "p1@mirror.bundle" {
		t.Errorf("a new branch pushed: %s", got)
	}
}

// A work bundle with the case's branch name in another repository is not
// read as the result: it does not go on from where the branch stood.
func TestM8ResultInWorkGoesOnFromTheBranch(t *testing.T) {
	sw := newScoreWorld(t)
	kept := sw.result(t, "kept", map[string]string{"b.txt": "bad\n", "own_test.sh": "test -f b.txt\n"})
	dir := filepath.Join(sw.runDir, "kept", sw.ids["tests"])
	// The branch as pushed is taken as where it stood: nothing pushed after.
	start := kept.Refs["refs/heads/slice/new"]
	if start == "" {
		t.Fatalf("no pushed branch: %+v", kept.Refs)
	}
	// The case's own clone, a good result on top; another repository with
	// a branch of the same name, made later.
	f := &fixture{t: t, dir: filepath.Join(t.TempDir(), "own")}
	f.git(at(9), "clone", "-q", filepath.Join(dir, "mirror.bundle"), f.dir)
	f.git(at(9), "checkout", "-q", "slice/new")
	f.commit(at(9), "the run's result", map[string]string{"b.txt": "good\n"})
	own, _ := git(f.dir, "rev-parse", "HEAD")
	o := &fixture{t: t, dir: filepath.Join(t.TempDir(), "other")}
	o.git(at(9), "init", "-q", "-b", "slice/new", o.dir)
	o.commit(at(9), "elsewhere", map[string]string{"b.txt": "good\n", "own_test.sh": "true\n"})
	other, _ := git(o.dir, "rev-parse", "HEAD")
	for i, d := range []string{f.dir, o.dir} {
		wb := filepath.Join(dir, "work", fmt.Sprintf("s-%d", i), "1.bundle")
		os.MkdirAll(filepath.Dir(wb), 0o755)
		if _, err := git(d, "bundle", "create", "-q", wb, "--branches"); err != nil {
			t.Fatal(err)
		}
	}
	kept.Work = []WorkBundle{
		{Bundle: "work/s-0/1.bundle", Path: "app", Refs: map[string]string{"refs/heads/slice/new": strings.TrimSpace(own)}},
		{Bundle: "work/s-1/1.bundle", Path: "other", Refs: map[string]string{"refs/heads/slice/new": strings.TrimSpace(other)}},
	}
	var sc ScoreCase
	if err := readJSON(filepath.Join(sw.scoreDir, "cases", sw.ids["tests"]+".json"), &sc); err != nil {
		t.Fatal(err)
	}
	sc.Result.From = start
	_, _, commit, log, err := runTests(kept, dir, sc, scoreConfig{ScoreDir: sw.scoreDir, Work: t.TempDir(), Timeout: time.Minute,
		Repos: map[string]string{"code.example/team/app": sw.w.f.dir}, RunChecksHere: true})
	if err != nil || commit != strings.TrimSpace(own) {
		t.Errorf("read at %s, want the case's own %s (not %s): %v\n%s", commit, own, other, err, log)
	}
}
