package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// M8 (ADR 0148, E2): the set is drawn from the dispatcher's records by
// rule, not by hand.

func TestM8SelectorAdmitsEachKindOfCase(t *testing.T) {
	w := newWorld(t)
	review := withResult(task("t2030-0101-0000aaaa", "scoped", "Review: slice/feat", "Review slice/feat for its promise.", 1, 1), "1 must-fix, 1 should-fix", reviewReport)
	build := withResult(task("t2030-0101-0000bbbb", "work", "Build slice/new", "Build slice/new: b.txt says good, with its test. Push it.", 2, 5), "pushed slice/new", "")
	decision := withResult(task("t2030-0101-0000cccc", "hard", "DECIDE: which way", "Decide which way the thing goes.", 2, 2), "Go left.", "Left, because the right is closed.")
	decision.Decision = true
	acted := task("t2030-0101-0000dddd", "work", "Act on it", "As t2030-0101-0000cccc decided, go left.", 3, 3)
	lookup := withResult(task("t2030-0101-0000eeee", "check", "What is the limit", "What limit does the app set?", 2, 2), "The limit is `42`, in config.yaml", "")
	settles := task("t2030-0101-0000ffff", "work", "Use the limit", "Set it to 42 in config.yaml as t2030-0101-0000eeee found.", 3, 3)
	tasks := []Task{review, build, decision, acted, lookup, settles}
	sel, runs, scores, verdicts := selectCases(tasks, w.cfg())
	byID := map[string]Verdict{}
	for _, v := range verdicts {
		byID[v.ID] = v
	}
	for id, want := range map[string]string{review.ID: "faults", build.ID: "tests", decision.ID: "decision", lookup.ID: "answer"} {
		if byID[id].Scorer != want || byID[id].In != "set" {
			t.Errorf("%s: %+v, want in the set, scored by %s", id, byID[id], want)
		}
	}
	// The review: its branch served as it stood, the one known fault the
	// later commit fixed, and neither the untouched should-fix nor the nit.
	rc := runs[review.ID]
	if rc.Commit != w.c0 || rc.Refs["slice/feat"] != w.f1 || rc.Branch != "main" || rc.Repository != "code.example/team/app" {
		t.Errorf("review's run part: %+v", rc)
	}
	f := scores[review.ID].Faults
	if len(f) != 1 || f[0].File != "a.go" || f[0].Line != 5 || f[0].Severity != "must-fix" || f[0].FixedBy != w.f2 {
		t.Errorf("known faults: %+v", f)
	}
	// The build: the branch it was to make is not served; its result is
	// the branch as the task finished, its tests the test files it added.
	bc, bs := runs[build.ID], scores[build.ID]
	if bc.Commit != w.c1 || len(bc.Refs) != 0 {
		t.Errorf("build's run part: %+v", bc)
	}
	if bs.Result == nil || bs.Result.Commit != w.n1 || bs.Result.Branch != "slice/new" || !reflect.DeepEqual(bs.Result.Tests, []string{"b_test.sh"}) || bs.Result.Check[0] != "scripts/test.sh" {
		t.Errorf("build's result: %+v", bs.Result)
	}
	if d := scores[decision.ID].Decision; d == nil || len(d.Outcomes) != 1 || !strings.Contains(d.Outcomes[0], acted.ID) {
		t.Errorf("decision's outcomes: %+v", d)
	}
	if a := scores[lookup.ID].Answer; a == nil || !reflect.DeepEqual(a.Keys, []string{"42", "config.yaml"}) || a.SettledBy[0] != settles.ID {
		t.Errorf("answer: %+v", a)
	}
	// The two tasks that only acted on others are builds with no branch.
	if byID[acted.ID].In != "" || byID[settles.ID].In != "" {
		t.Errorf("tasks with nothing to score were admitted: %+v %+v", byID[acted.ID], byID[settles.ID])
	}
	if len(sel.Set["scoped"]) != 1 || len(sel.Reserve["scoped"]) != 0 {
		t.Errorf("selection: %+v", sel)
	}
	// A run part holds nothing of the score.
	b, _ := json.Marshal(rc)
	for _, word := range []string{"Line five", "fixed_by", w.f2, "faults"} {
		if strings.Contains(string(b), word) {
			t.Errorf("the run part holds %q: %s", word, b)
		}
	}
}

func TestM8SelectorExcludesByRule(t *testing.T) {
	w := newWorld(t)
	base := func(id, brief string) Task {
		return withResult(task(id, "check", "Look it up", brief, 2, 2), "It is `7`", "")
	}
	settle := func(id string) Task { return task(id+"-later", "work", "x", "after "+id, 4, 4) }
	cases := []struct {
		t      Task
		reason string
	}{
		{func() Task { x := base("t2030-0101-00000001", "Look."); x.State = "failed"; return x }(), "not finished done and collected"},
		{func() Task { x := base("t2030-0101-00000002", "Look."); x.Settled = ""; return x }(), "not finished done and collected"},
		{func() Task { x := base("t2030-0101-00000003", "Look."); x.TierAsked = ""; return x }(), "no kind"},
		{func() Task { x := base("t2030-0101-00000004", "Look."); x.Done = ""; return x }(), "no brief or no done criterion"},
		{func() Task { x := base("t2030-0101-00000005", "Look."); x.Budget = 0; return x }(), "no budget"},
		{func() Task { x := base("t2030-0101-00000006", "Look."); x.Scope = ""; return x }(), "no repository"},
		{func() Task {
			x := base("t2030-0101-00000007", "Look.")
			x.Scope = "repo:code.example/team/other"
			return x
		}(), "was not given"},
		{base("t2030-0101-00000008", "Run kubectl get pods and say."), "a cluster asked with kubectl"},
		{base("t2030-0101-00000009", "Use --context sandbox."), "a cluster's context"},
		// The standing rule on kubectl's context excludes nothing alone, but
		// a use of a cluster beside it still does.
		{base("t2030-0101-00000020", "Kubectl only with --context sandbox. Run kubectl --context sandbox get pods."), "a cluster asked with kubectl"},
		{base("t2030-0101-00000021", "Kubectl only with `--context sandbox`; run scripts/check-x.sh CONTEXT."), "a check or a trial run on a cluster"},
		{base("t2030-0101-00000022", "Try it with TRIAL_NAME=x scripts/trial.sh up."), "a check or a trial run on a cluster"},
		{base("t2030-0101-00000024", "Kubectl only with --context sandbox get pods."), "a cluster's context"},
		{base("t2030-0101-00000025", "Kubectl only with --context production."), "a cluster's context"},
		{base("t2030-0101-00000026", "Then run scripts/check-x.sh \"${CONTEXT}\"."), "a check or a trial run on a cluster"},
		{base("t2030-0101-00000029", "Kubectl only with --context sandbox. Everything is tried in a trial (`scripts/trial.sh`)."), "a check or a trial run on a cluster"},
		{base("t2030-0101-00000027", "Run scripts/trial.sh \"$CONTEXT\" down when done."), "a check or a trial run on a cluster"},
		{base("t2030-0101-0000000a", "Run scripts/check-x.sh sandbox."), "a script run against a cluster"},
		{base("t2030-0101-0000000b", "Then scripts/deploy.sh it."), "an installation's deploy"},
		{base("t2030-0101-0000000c", "Read dispatcher log for it."), "the installation's dispatcher's state"},
		{base("t2030-0101-0000000d", "See carman top."), "the installation's state"},
		{base("t2030-0101-0000000e", "Check the production cluster."), "production"},
		// The branch a build made, named only in its result: a run would not
		// be told where its result goes.
		{withResult(task("t2030-0101-0000001f", "work", "Build it", "Build b.txt with its test.", 2, 5), "pushed slice/new", ""), "an answer no later record settled"},
		{base("t2030-0101-0000000f", "Why the node disk fills."), "the node's state"},
		{base("t2030-0101-00000010", "Open it with gh pr create."), "the code host's API"},
		{base("t2030-0101-00000011", "Tell him with notify-owner."), "a message to a person"},
		{base("t2030-0101-00000012", "Ask child-harness."), "the model's, from the task's own pod"},
		{base("t2030-0101-00000013", "As t2030-0909-99999999 found."), "names a task the records do not hold"},
		{base("t2030-0101-00000014", "As t2030-0101-000000ff said."), "names a later task"},
		{base("t2030-0101-00000016", "Start from "+w.n1[:9]+"."), "names a commit that came after it"},
		{base("t2030-0101-00000017", "Write ADR 0002."), "names ADR 0002"},
		{base("t2030-0101-00000018", "Look."), "an answer no later record settled"},
		{withResult(task("t2030-0101-00000019", "check", "Look it up", "Look.", 2, 2), "It is fine", ""), "nothing to match without a model"},
		{withResult(task("t2030-0101-0000001a", "scoped", "Review: slice/feat", "Review slice/feat.", 1, 1), "nothing", "No findings."), "a review with no known fault"},
		{withResult(task("t2030-0101-0000001b", "scoped", "Review: the plan", "Review the plan.", 1, 1), "fine", reviewReport), "a review of no one branch served"},
		{func() Task {
			x := withResult(task("t2030-0101-0000001c", "hard", "DECIDE: x", "Decide x.", 2, 2), "Yes", "")
			x.Decision = true
			return x
		}(), "a decision with no outcome on record"},
		{withResult(task("t2030-0101-0000001d", "work", "Docs on slice/new", "Write docs on slice/new, of b.txt.", 2, 5), "on slice/new", ""), ""},
		{withResult(task("t2030-0101-00000023", "work", "Docs on slice/new", "Write docs on slice/new, of b.txt. Kubectl only with `--context sandbox`; you need no trial.", 2, 5), "on slice/new", ""), ""},
		{withResult(task("t2030-0101-0000002a", "work", "Docs on slice/new", "Write docs on slice/new, of b.txt. Kubectl only with `--context sandbox` (you should not need it).", 2, 5), "on slice/new", ""), ""},
		{withResult(task("t2030-0101-00000028", "work", "Usage of trial.sh", "On slice/new, fix the usage text of scripts/trial.sh and of the my-trial.sh example, and b.txt.", 2, 5), "on slice/new", ""), ""},
	}
	var tasks []Task
	for _, c := range cases {
		tasks = append(tasks, c.t)
		if !strings.Contains(c.reason, "settled") && !strings.Contains(c.reason, "no outcome") {
			tasks = append(tasks, settle(c.t.ID))
		}
	}
	tasks = append(tasks, task("t2030-0101-000000ff", "work", "later", "x", 5, 5))
	// A build whose result changed no test: slice/feat's commits add none.
	tasks = append(tasks, withResult(task("t2030-0101-0000001e", "work", "Build slice/feat", "Build slice/feat.", 0, 1), "on slice/feat", ""))
	cases = append(cases, struct {
		t      Task
		reason string
	}{tasks[len(tasks)-1], "a build whose result changed no test"})
	_, _, _, verdicts := selectCases(tasks, w.cfg())
	got := map[string]Verdict{}
	for _, v := range verdicts {
		got[v.ID] = v
	}
	for _, c := range cases {
		v := got[c.t.ID]
		if c.reason == "" {
			if v.Reason != "" {
				t.Errorf("%s (%s): out: %s", c.t.ID, c.t.Brief, v.Reason)
			}
			continue
		}
		if !strings.Contains(v.Reason, c.reason) || v.In != "" {
			t.Errorf("%s (%s): %+v, want out for %q", c.t.ID, c.t.Brief, v, c.reason)
		}
	}
}

func TestM8SelectorReserveAndDeterminism(t *testing.T) {
	w := newWorld(t)
	var tasks []Task
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("t2030-0101-%08x", 0x100+i)
		tasks = append(tasks, withResult(task(id, "check", "Look", "Look it up.", 2, 2), fmt.Sprintf("It is `limit%d`", i), ""))
		tasks = append(tasks, task(id+"-x", "work", "x", fmt.Sprintf("after %s, which said limit%d", id, i), 4, 4))
	}
	sel, runs, scores, _ := selectCases(tasks, w.cfg())
	if len(sel.Set["check"]) != 12 || len(sel.Reserve["check"]) != 2 || len(runs) != 14 || len(scores) != 14 {
		t.Fatalf("set %d, reserve %d, cases %d", len(sel.Set["check"]), len(sel.Reserve["check"]), len(runs))
	}
	seen := map[string]bool{}
	for _, id := range append(append([]string{}, sel.Set["check"]...), sel.Reserve["check"]...) {
		if seen[id] {
			t.Errorf("%s drawn twice", id)
		}
		seen[id] = true
	}
	// The same records, in any order, and the same seed: the same set.
	rev := append([]Task(nil), tasks...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	recs, _ := json.Marshal(rev)
	again, err := parseRecords(recs)
	if err != nil {
		t.Fatal(err)
	}
	sel2, _, _, _ := selectCases(again, w.cfg())
	if !reflect.DeepEqual(sel, sel2) {
		t.Errorf("not the same draw:\n%+v\n%+v", sel, sel2)
	}
	other := w.cfg()
	other.Seed = "another"
	sel3, _, _, _ := selectCases(tasks, other)
	if reflect.DeepEqual(sel.Set, sel3.Set) {
		t.Errorf("another seed drew the same set: the draw does not use it")
	}
}

func TestM8CasesAreWrittenApart(t *testing.T) {
	w := newWorld(t)
	review := withResult(task("t2030-0101-0000aaaa", "scoped", "Review: slice/feat", "Review slice/feat.", 1, 1), "x", reviewReport)
	sel, runs, scores, verdicts := selectCases([]Task{review}, w.cfg())
	dir := t.TempDir()
	if err := writeCases(filepath.Join(dir, "run"), filepath.Join(dir, "run", "score"), sel, runs, scores, verdicts); err == nil {
		t.Errorf("the score part was written inside the run part")
	}
	if err := writeCases(filepath.Join(dir, "same"), filepath.Join(dir, "same"), sel, runs, scores, verdicts); err == nil {
		t.Errorf("the two parts were written to one directory")
	}
	if err := writeCases(filepath.Join(dir, "run"), filepath.Join(dir, "score"), sel, runs, scores, verdicts); err != nil {
		t.Fatal(err)
	}
	var rc RunCase
	if err := readJSON(filepath.Join(dir, "run", "cases", review.ID+".json"), &rc); err != nil || rc.Brief == "" {
		t.Fatalf("run part: %v %+v", err, rc)
	}
	var sc ScoreCase
	if err := readJSON(filepath.Join(dir, "score", "cases", review.ID+".json"), &sc); err != nil || len(sc.Faults) != 1 {
		t.Fatalf("score part: %v %+v", err, sc)
	}
	if _, err := os.Stat(filepath.Join(dir, "run", "verdicts.json")); err == nil {
		t.Errorf("the verdicts are in the run part")
	}
}

func TestM8ParseFindings(t *testing.T) {
	report := "MUST\n1. Policy does not pin it (charts/x/templates/a.yaml:328-337). More.\n\n## Should\n- Where: `internal/b.go:12`\n- `runner/report.go` (Reconcile's change, ~line 690)\n\n## Summary\n- `c.go:3` is just mentioned\n\n### M2. Something bad\n`d.go:40`\n### N1. A note\n`e.go:1`\n"
	fs := parseFindings(report)
	var got []string
	for _, f := range fs {
		got = append(got, fmt.Sprintf("%s %s:%d-%d", f.Severity, f.File, f.Line, f.End))
	}
	want := []string{"must-fix charts/x/templates/a.yaml:328-337", "should-fix internal/b.go:12-0", "should-fix runner/report.go:690-0", "must-fix d.go:40-0", "nit e.go:1-0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings:\n got %q\nwant %q", got, want)
	}
}

// An answer's keys: what it said, not when; a number as a whole number;
// settled only by a later brief that names it and carries what it said.
func TestM8AnswerKeysAndSettling(t *testing.T) {
	w := newWorld(t)
	lookup := withResult(task("t2030-0101-0000eeee", "check", "When", "When did it break?", 2, 2), "Yes: 3 callers, in internal/x, since 2026-11-02 at 14:05", "")
	names := task("t2030-0101-0000ffff", "work", "x", "As t2030-0101-0000eeee found.", 3, 3)
	_, _, _, verdicts := selectCases([]Task{lookup, names}, w.cfg())
	if verdicts[0].In != "" || !strings.Contains(verdicts[0].Reason, "no later record settled") {
		t.Errorf("settled by a brief that only names it: %+v", verdicts[0])
	}
	// A small number alone settles nothing: any long answer holds it.
	small := task("t2030-0101-0000ffff", "work", "x", "As t2030-0101-0000eeee found, the 3 callers.", 3, 3)
	_, _, _, verdicts = selectCases([]Task{lookup, small}, w.cfg())
	if verdicts[0].In != "" || !strings.Contains(verdicts[0].Reason, "only a small number") {
		t.Errorf("settled by a small number alone: %+v", verdicts[0])
	}
	carries := task("t2030-0101-0000ffff", "work", "x", "As t2030-0101-0000eeee found, the 3 callers in internal/x.", 3, 3)
	_, _, scores, verdicts := selectCases([]Task{lookup, carries}, w.cfg())
	a := scores[lookup.ID].Answer
	if a == nil || !reflect.DeepEqual(a.Keys, []string{"internal/x", "3"}) || !reflect.DeepEqual(a.KeysBy[carries.ID], []string{"internal/x", "3"}) {
		t.Fatalf("keys: %+v %+v", a, verdicts)
	}
	// Only what a settling brief carries is a key: the rest of the first
	// line is the original's own claim (review S3).
	part := withResult(task("t2030-0101-0000eeee", "check", "When", "When did it break?", 2, 2), "Found `ErrNoRoom` in internal/x.go; 3 callers, 400000 tokens", "")
	fix := task("t2030-0101-0000ffff", "work", "x", "Fix the callers of ErrNoRoom that t2030-0101-0000eeee found.", 3, 3)
	_, _, scores, _ = selectCases([]Task{part, fix}, w.cfg())
	if a := scores[part.ID].Answer; a == nil || !reflect.DeepEqual(a.Keys, []string{"ErrNoRoom"}) || a.SettledBy[0] != fix.ID {
		t.Errorf("keys not settled were kept: %+v", a)
	}
	for text, want := range map[string]bool{"three: 3 of them in internal/x": true, "30 in internal/x": false, "3.5 in internal/x": false, "it is 3. internal/x": true, "in INTERNAL/X (3)": true, "1,3 in internal/x": false, "3, in internal/x": true} {
		if got := containsKey(text, "3") && containsKey(text, "internal/x"); got != want {
			t.Errorf("%q holds the answer: %v, want %v", text, got, want)
		}
	}
}

// Main as it stood, where main moves by fast-forwards to merge branches
// that take main in: a slice's commits are not main before main reached
// them, whatever their dates.
func TestM8MainAsItStoodAcrossFastForwards(t *testing.T) {
	// The shapes of subject a merge that takes main in has had.
	for _, subject := range []string{
		"Merge origin/main into slice/merge-x",
		"Merge remote-tracking branch 'origin/main' into slice/merge-x",
		"Merge branch 'main' into slice/merge-x",
		"Merge origin/main (C2) into slice/merge-x",
		"Merge origin/main (ADR 0102 limits landing) into slice/merge-x; a routine's task lands as any task",
		"Merge main (ADR 0085, a kept credential; ADR 0086) into the proxy that takes nobody to itself: one directory",
	} {
		t.Run(subject, func(t *testing.T) {
			f := newRepo(t)
			m0 := f.commit(at(0), "m0", map[string]string{"a": "0\n"})
			f.git(at(1), "checkout", "-q", "-b", "slice/merge-x")
			s1 := f.commit(at(1), "s1", map[string]string{"s": "1\n"})
			f.git(at(2), "checkout", "-q", "main")
			m1 := f.commit(at(2), "m1", map[string]string{"a": "1\n"})
			f.git(at(3), "checkout", "-q", "slice/merge-x")
			f.git(at(3), "merge", "-q", "--no-ff", "-m", subject, "main")
			s2 := f.commit(at(4), "s2", map[string]string{"s": "2\n"})
			// Main fast-forwarded to the merge branch at hour 6.
			f.git(at(6), "checkout", "-q", "main")
			f.git(at(6), "merge", "-q", "--ff-only", "slice/merge-x")
			r, err := openRepo("code.example/team/app", f.dir)
			if err != nil {
				t.Fatal(err)
			}
			for h, want := range map[int]string{0: m0, 2: m1, 3: m1, 5: m1} {
				if got := r.mainAt(at(h).Add(30 * time.Minute)); got != want {
					t.Errorf("main at %d:30 is %.8s, want %.8s (s1 %.8s, s2 %.8s)", h, got, want, s1, s2)
				}
			}
		})
	}
	// A slice whose name holds the word main is not main taken in.
	if reMainInto.MatchString("Merge slice/main-fix into main") || reMainInto.MatchString("Merge branch 'slice/main' into slice/merge-x") {
		t.Error("a slice named for main is taken for main")
	}
}
