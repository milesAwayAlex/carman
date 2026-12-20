package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// M8 (ADR 0148, E3 stage 1): a build case's check is one a run from where
// the original started, told only the brief, can pass. Its reference may
// not merge other work, its own change must lay on the start, and its
// tests may not name what only the reference made; the control shows the
// reference's own change on the start passing.

// fairWorld is a made-up repository:
//
//	main:          c0 (h0)  c1 (h2: other.txt, other_test.sh; README changed)
//	slice/merged:  from c0, m1 (h3: b.txt, b_test.sh), main merged in (h4)
//	slice/named:   from c0, n1 (h3: pkg/p.go's Fresh, used by pkg/p_test.go)
//	slice/file:    from c0, t1 (h3: tool/run.sh, run_test.sh calling it)
//	slice/old:     from c0, o1 (h3: d.txt, d_test.sh); its task made after c1
//	slice/clash:   from c0, x1 (h3: README changed, x_test.sh); after c1
//	slice/plain:   from c0, p1 (h3: Old gives two, its tests)
type fairWorld struct {
	f                           *fixture
	c0, c1, o1                  string
	repo                        *Repo
	merged, named, told, file   Task
	fileTold, old, clash, plain Task
	tasks                       []Task
	selection                   Selection
	runs                        map[string]RunCase
	scores                      map[string]ScoreCase
	verdictList                 []Verdict
	verdicts                    map[string]Verdict
}

const fairGoMod = "module code.example/team/app\n\ngo 1.22\n"

func newFairWorld(t *testing.T) *fairWorld {
	f := newRepo(t)
	w := &fairWorld{f: f}
	w.c0 = f.commit(at(0), "start", map[string]string{"README": "a repository\n", "scripts/test.sh": check,
		"go.mod": fairGoMod, "pkg/p.go": "package pkg\n\nfunc Old() int { return 1 }\n"})
	branch := func(name string, when int, msg string, files map[string]string) string {
		f.git(at(when), "checkout", "-q", "-b", name, w.c0)
		c := f.commit(at(when), msg, files)
		f.git(at(when), "checkout", "-q", "main")
		return c
	}
	// Another slice's work, on main after c0.
	f.git(at(2), "checkout", "-q", "main")
	w.c1 = f.commit(at(2), "other", map[string]string{"other.txt": "other\n", "other_test.sh": "grep -qx other other.txt\n", "README": "a repository, more\n"})
	// A branch that took main in: its check asks for other.txt.
	branch("slice/merged", 3, "b", map[string]string{"b.txt": "good\n", "b_test.sh": "grep -qx good b.txt\n"})
	f.git(at(4), "checkout", "-q", "slice/merged")
	f.git(at(4), "merge", "-q", "--no-ff", "-m", "Merge main into slice/merged", "main")
	f.git(at(4), "checkout", "-q", "main")
	branch("slice/named", 3, "fresh", map[string]string{
		"pkg/p.go":      "package pkg\n\nfunc Old() int { return 1 }\n\nfunc Fresh() int { return 2 }\n",
		"pkg/p_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestFresh(t *testing.T) {\n\tif Fresh()+Old() != 3 {\n\t\tt.Fatal(\"no\")\n\t}\n}\n",
		"fresh_test.sh": "grep -q 'func Fresh' pkg/p.go\n",
	})
	branch("slice/file", 3, "tool", map[string]string{"tool/run.sh": "#!/bin/sh\necho ran\n", "run_test.sh": "sh tool/run.sh | grep -qx ran\n"})
	w.o1 = branch("slice/old", 3, "d", map[string]string{"d.txt": "good\n", "d_test.sh": "grep -qx good d.txt\n"})
	branch("slice/clash", 3, "x", map[string]string{"README": "a repository, changed here\n", "x_test.sh": "grep -q here README\n"})
	// A build that changes only what is there: its test names no new thing.
	branch("slice/plain", 3, "old is two", map[string]string{
		"pkg/p.go":      "package pkg\n\nfunc Old() int { return 2 }\n",
		"pkg/p_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) {\n\tif Old() != 2 {\n\t\tt.Fatal(\"no\")\n\t}\n}\n",
		"old_test.sh":   "grep -q 'return 2' pkg/p.go\n",
	})
	r, err := openRepo("code.example/team/app", f.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.repo = r
	build := func(id, branch, brief string, made int) Task {
		return withResult(task(id, "work", "Build "+branch, "Build "+branch+": "+brief, made, 5), "pushed "+branch, "")
	}
	// Made at h1 (main at c0) or, for the old and the clash, at h2 (main at c1).
	w.merged = build("t2030-0101-0000f001", "slice/merged", "b.txt says good.", 1)
	w.named = build("t2030-0101-0000f002", "slice/named", "a second number in pkg.", 1)
	w.told = build("t2030-0101-0000f003", "slice/named", "a second number in pkg, `Fresh()`.", 1)
	w.file = build("t2030-0101-0000f004", "slice/file", "a tool that says ran.", 1)
	w.fileTold = build("t2030-0101-0000f005", "slice/file", "a tool that says ran, tool/run.sh.", 1)
	w.old = build("t2030-0101-0000f006", "slice/old", "d.txt says good.", 2)
	w.clash = build("t2030-0101-0000f007", "slice/clash", "README says here.", 2)
	w.plain = build("t2030-0101-0000f008", "slice/plain", "Old gives two.", 1)
	w.tasks = []Task{w.merged, w.named, w.told, w.file, w.fileTold, w.old, w.clash, w.plain}
	w.selection, w.runs, w.scores, w.verdictList = selectCases(w.tasks, selectConfig{Seed: "test", Repos: map[string]*Repo{"code.example/team/app": r}})
	w.verdicts = map[string]Verdict{}
	for _, v := range w.verdictList {
		w.verdicts[v.ID] = v
	}
	return w
}

func TestM8SelectorLeavesOutBuildsNoRunCanPass(t *testing.T) {
	w := newFairWorld(t)
	for _, c := range []struct {
		t      Task
		reason string
	}{
		{w.merged, "a build whose reference merges other work (1 merges"},
		{w.named, "name what only the reference made (Fresh)"},
		{w.told, ""},
		{w.file, "name what only the reference made (tool/run.sh)"},
		{w.fileTold, ""},
		{w.old, ""},
		{w.clash, "cannot be laid on where it started: the reference's own change does not apply"},
		{w.plain, ""},
	} {
		v := w.verdicts[c.t.ID]
		if c.reason == "" {
			if v.Reason != "" || v.Scorer != "tests" {
				t.Errorf("%s (%s): %+v, want a build case", c.t.ID, c.t.Brief, v)
			}
			continue
		}
		if !strings.Contains(v.Reason, c.reason) {
			t.Errorf("%s (%s): %q, want out for %q", c.t.ID, c.t.Brief, v.Reason, c.reason)
		}
	}
	// The old branch starts at main as its task found it (c1), not where
	// the branch began.
	if r := w.scores[w.old.ID].Result; r == nil || r.Base != w.c1 || r.Commit != w.o1 {
		t.Errorf("the old branch's result: %+v", r)
	}
}

func TestM8SelectorWritesNothingIntoItsClone(t *testing.T) {
	w := newFairWorld(t)
	before := w.f.git(at(6), "count-objects")
	selectCases(w.tasks, selectConfig{Seed: "test", Repos: map[string]*Repo{"code.example/team/app": w.repo}})
	if after := w.f.git(at(6), "count-objects"); after != before {
		t.Errorf("the selector wrote objects into its clone: %s, then %s", before, after)
	}
}

func TestM8GoNamesTheReferenceMade(t *testing.T) {
	uses := goUses("package pkg\n\nimport (\n\t\"testing\"\n\tx \"code.example/team/app/other\"\n)\n\n" +
		"type fake struct{ n int }\n\nfunc (f fake) Started() bool { return true }\n\n" +
		"func helper() int { return 1 }\n\nfunc TestIt(t *testing.T) {\n\tv := Config{Limit: 2}\n\tn := helper() + v.Count() + x.Far\n\t_ = n\n\t_ = fake{}\n}\n")
	got := strings.Join(uses, " ")
	for _, want := range []string{"Config", "Limit", "Count", "Far", "Started"} {
		if !strings.Contains(" "+got+" ", " "+want+" ") {
			t.Errorf("uses %q: no %s", got, want)
		}
	}
	for _, not := range []string{"helper", "fake", "testing", "x", "n", "v", "t"} {
		if strings.Contains(" "+got+" ", " "+not+" ") {
			t.Errorf("uses %q: has %s, which the file declares or imports", got, not)
		}
	}
}

func TestM8ControlLaysTheReferencesOwnChangeOnTheStart(t *testing.T) {
	w := newFairWorld(t)
	dir := t.TempDir()
	scoreDir := filepath.Join(dir, "score")
	if err := writeCases(filepath.Join(dir, "cases"), scoreDir, w.selection, w.runs, w.scores, w.verdictList); err != nil {
		t.Fatal(err)
	}
	cfg := scoreConfig{ScoreDir: scoreDir, Work: t.TempDir(), RunChecksHere: true, controls: map[string]*Control{},
		Repos: map[string]string{"code.example/team/app": w.f.dir}}
	cs, err := controlsOf(cfg, []string{w.old.ID, w.plain.ID, w.told.ID})
	if err != nil || len(cs) != 3 {
		t.Fatalf("controls: %+v %v", cs, err)
	}
	by := map[string]*Control{}
	for _, c := range cs {
		by[c.Case] = c
	}
	// The old branch began before c1: its own change is laid on c1, where
	// main's other_test.sh runs too, and passes.
	if c := by[w.old.ID]; c.Why != "" || !c.OwnPass || c.Own != "laid on the start and checked" || !strings.Contains(c.Log, "the reference's own change on the starting commit") {
		t.Errorf("the old branch's control: %+v", c)
	}
	// A branch that goes on from its start: its own tree is the reference's.
	if c := by[w.plain.ID]; c.Why != "" || !c.OwnPass || !strings.Contains(c.Own, "the reference's own tree") {
		t.Errorf("the plain branch's control: %+v", c)
	}
	if c := by[w.told.ID]; c.Why != "" || !c.OwnPass {
		t.Errorf("the told branch's control: %+v", c)
	}

	// Where the start's own work breaks the reference's change (main's
	// other_test.sh asks for other.txt, which the branch takes away), the
	// own change fails the check on the start, and the case is unscorable.
	sc := w.scores[w.old.ID]
	w.f.git(at(5), "checkout", "-q", "slice/old")
	gone := w.f.commit(at(5), "other is gone", map[string]string{"d_test.sh": "grep -qx good d.txt && ! test -e other.txt || exit 1\n"})
	w.f.git(at(5), "checkout", "-q", "main")
	sc.Result = &Result{Branch: "slice/old", Commit: gone, Base: w.c1, Tests: []string{"d_test.sh"}, Check: []string{"scripts/test.sh"}}
	c, err := control(sc, scoreConfig{Work: t.TempDir(), Repos: cfg.Repos})
	if err != nil {
		t.Fatal(err)
	}
	if !c.ReferencePass || !c.BaseFails || c.OwnPass || !strings.Contains(c.Why, "the reference's own change laid on the starting commit fails the check") {
		t.Errorf("a reference whose own change fails on its start: %+v", c)
	}
}
