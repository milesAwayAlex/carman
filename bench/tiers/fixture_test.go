package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A made-up repository with dated history, and made-up records: nothing
// here is an installation's.

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func at(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }

type fixture struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "src")
	f := &fixture{t: t, dir: dir}
	f.git(at(0), "init", "-q", "-b", "main", dir)
	return f
}

func (f *fixture) git(when time.Time, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	if args[0] != "init" && args[0] != "clone" {
		cmd = exec.Command("git", append([]string{"-C", f.dir}, args...)...)
	}
	d := when.Format(time.RFC3339)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+d, "GIT_COMMITTER_DATE="+d,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes the files (a file's content "" removes it) and commits.
func (f *fixture) commit(when time.Time, msg string, files map[string]string) string {
	f.t.Helper()
	for p, c := range files {
		full := filepath.Join(f.dir, p)
		if c == "" {
			os.Remove(full)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		if target, ok := strings.CutPrefix(c, "->"); ok {
			os.Remove(full)
			if err := os.Symlink(target, full); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(full, []byte(c), mode); err != nil {
			f.t.Fatal(err)
		}
	}
	f.git(when, "add", "-A")
	f.git(when, "commit", "-q", "--allow-empty", "-m", msg)
	return f.git(when, "rev-parse", "HEAD")
}

func lines(n int, tag string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(tag)
		b.WriteString(" line\n")
	}
	return b.String()
}

// check is the made-up repository's check: every *_test.sh passes.
const check = "#!/bin/sh\nset -e\ncd \"$(dirname \"$0\")/..\"\nfor t in $(find . -name '*_test.sh' -not -path './.git/*' | sort); do sh \"$t\"; done\n"

// world is the made-up repository and the records about it:
//
//	main:  c0 (h0)  c1 (h2)  merge feat (h4)  merge new (h6)
//	feat:  from c0, f1 (h1: a.go), f2 (h3: line 5 changed)
//	new:   from c1, n1 (h5: b.txt and b_test.sh)
type world struct {
	f                   *fixture
	c0, c1, f1, f2, n1  string
	mergeFeat, mergeNew string
	repo                *Repo
}

func newWorld(t *testing.T) *world {
	f := newRepo(t)
	w := &world{f: f}
	w.c0 = f.commit(at(0), "start", map[string]string{"README": "a repository\n", "scripts/test.sh": check, "docs/adr/0001-first.md": "# 0001\n"})
	f.git(at(0), "checkout", "-q", "-b", "slice/feat")
	w.f1 = f.commit(at(1), "feat", map[string]string{"a.go": lines(30, "a")})
	f.git(at(1), "checkout", "-q", "main")
	w.c1 = f.commit(at(2), "more", map[string]string{"README": "a repository, more\n"})
	f.git(at(3), "checkout", "-q", "slice/feat")
	fixed := lines(4, "a") + "five fixed\n" + lines(25, "a")
	w.f2 = f.commit(at(3), "fix line 5", map[string]string{"a.go": fixed})
	f.git(at(4), "checkout", "-q", "main")
	f.git(at(4), "merge", "-q", "--no-ff", "-m", "Merge slice/feat: a feature", "slice/feat")
	w.mergeFeat = f.git(at(4), "rev-parse", "HEAD")
	f.git(at(4), "checkout", "-q", "-b", "slice/new", w.c1)
	w.n1 = f.commit(at(5), "new", map[string]string{"b.txt": "good\n", "b_test.sh": "grep -qx good b.txt\n"})
	f.git(at(6), "checkout", "-q", "main")
	f.git(at(6), "merge", "-q", "--no-ff", "-m", "Merge slice/new: new things", "slice/new")
	w.mergeNew = f.git(at(6), "rev-parse", "HEAD")
	// The branches are gone, as after a merge: only main is left.
	f.git(at(6), "branch", "-q", "-D", "slice/feat", "slice/new")
	r, err := openRepo("code.example/team/app", f.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.repo = r
	return w
}

const scope = "repo:code.example/team/app"

// task is a made-up record, finished done and collected unless changed.
func task(id, kind, title, brief string, made, finished int) Task {
	t := Task{ID: id, Title: title, Brief: brief, Done: "a report", State: "done", Settled: "collected",
		TierAsked: kind, Budget: 1000000, Created: at(made).Add(30 * time.Minute), Finished: at(finished).Add(45 * time.Minute), Scope: scope}
	return t
}

func withResult(t Task, first, report string) Task {
	t.Result = &struct {
		First  string `json:"first"`
		Report string `json:"report"`
	}{first, report}
	return t
}

const reviewReport = `# Review of slice/feat

## Must-fix

1. **Line five is wrong.** ` + "`a.go:5`" + `: it says a where it should say five.

## Should-fix

2. **Line fifteen is odd.** ` + "`a.go:15`" + `: nothing later changed it.

## Nits

3. ` + "`a.go:6`" + `: a nit near a fixed line, never a known fault.
`

func (w *world) cfg() selectConfig {
	return selectConfig{Seed: "test", Repos: map[string]*Repo{"code.example/team/app": w.repo}}
}
