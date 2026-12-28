package supervisor

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// precious makes a repository of the volume with all an archive keeps one
// as: a commit on no remote, a change and an untracked file.
func (a *archived) precious(rel string) {
	a.Helper()
	r := a.repo(rel, map[string]string{"f": "f\n", "g": "g\n"})
	a.git(r, "remote", "add", "origin", "https://example.invalid/r.git")
	a.write(filepath.Join(r, "f"), "f changed\n")
	a.write(filepath.Join(r, "notes", "n"), "untracked\n")
}

// recover looks in all of dir for the files an archive kept the repository
// at rel as, in one directory, and makes it again from them alone, as the
// session would. It returns where they are.
func (a *archived) recover(dir, rel string) []string {
	a.Helper()
	var at []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "repo.bundle") {
			return err
		}
		end := strings.TrimPrefix(d.Name(), "repo.bundle")
		file := func(name string) string { return filepath.Join(filepath.Dir(p), name+end) }
		r := filepath.Join(a.TempDir(), "r")
		if exec.Command("git", "clone", "-q", p, r).Run() != nil || a.git(r, "log", "-1", "--format=%s") != "first of "+rel {
			return nil
		}
		for _, f := range []string{"changes.patch", "untracked.tar", "remotes", "head"} {
			if !regular(file(f)) {
				a.Logf("beside %s there is no %s", p, f)
				return nil
			}
		}
		a.git(r, "apply", file("changes.patch"))
		if out, err := exec.Command("tar", "-C", r, "-xf", file("untracked.tar")).CombinedOutput(); err != nil {
			a.Errorf("%s: %v: %s", file("untracked.tar"), err, out)
		}
		a.has(filepath.Join(r, "f"), "f changed\n")
		a.has(filepath.Join(r, "notes", "n"), "untracked\n")
		a.has(file("remotes"), "origin\thttps://example.invalid/r.git\n")
		a.has(file("head"), "ref: refs/heads/main\n")
		where, _ := filepath.Rel(dir, p)
		at = append(at, where)
		return nil
	})
	if err != nil {
		a.Error(err)
	}
	return at
}

// R6: what an archive kept a repository as, and the wake from it could not
// put back, is in the next archive, and in those after it, wherever it
// lies: it may be all that is left of the session's commits.
func TestR6_WhatAWakeDidNotPutBackIsArchivedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		rel   string
		make  func(a *archived)             // the volume, beside the repository at rel
		stop  func(a *archived, dir string) // what keeps the first wake from putting it back
		then  func(a *archived, dir string) // what the session does after that wake
		later func(a *archived, dir string) // and after the next
	}{
		"in a directory an outer repository ignores": {
			rel:  "work/b/tools/clones/c",
			make: func(a *archived) { a.repo("work/b", map[string]string{".gitignore": "tools/clones/\n"}) },
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "work/b/tools"), "in the way\n") },
		},
		"under a name its list cannot say": {
			rel:  "work/b/clones/a\tb",
			make: func(a *archived) { a.repo("work/b", map[string]string{".gitignore": "clones/\n"}) },
		},
		"in a directory that is untracked": {
			rel: "work/b/tools/c",
			make: func(a *archived) {
				// Ignored by what no archive keeps, and so not after the wake.
				a.write(filepath.Join(a.repo("work/b", map[string]string{"f": "f\n"}), ".git/info/exclude"), "tools/\n")
			},
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "work/b/tools"), "in the way\n") },
		},
		"in no repository, until the session makes one around it": {
			rel:  "work/b/tools/c",
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "work"), "in the way\n") },
			later: func(a *archived, dir string) {
				r := filepath.Join(dir, "work/b")
				a.git(dir, "init", "-q", "-b", "main", r)
				a.write(filepath.Join(r, ".gitignore"), "tools/\n")
				a.git(r, "add", ".gitignore")
				a.git(r, "commit", "-q", "-m", "around it")
			},
		},
		"where the session made another repository": {
			rel:  "work/c",
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "work"), "in the way\n") },
			then: func(a *archived, dir string) {
				r := filepath.Join(dir, "work/c")
				a.git(dir, "init", "-q", "-b", "main", r)
				a.write(filepath.Join(r, ".gitignore"), "*\n!mine\n")
				a.write(filepath.Join(r, "mine"), "mine\n")
				a.git(r, "add", "mine")
				a.git(r, "commit", "-q", "-m", "the session's new one")
			},
		},
		"as codex at the top, which is no home of Codex's": {
			rel:  "codex",
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "codex"), "in the way\n") },
		},
		"in .archive, which a repository at the top ignores": {
			rel: "work/c",
			make: func(a *archived) {
				a.repo(".", map[string]string{".gitignore": ".*\nwork/\n!.gitignore\n"})
			},
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, "work/c/g"), "another\n") },
		},
		"in .archive, in a repository the session made there": {
			rel:  "work/c",
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, "work/c/g"), "another\n") },
			then: func(a *archived, dir string) {
				r := filepath.Join(dir, ArchiveDir, "work/c")
				a.git(dir, "init", "-q", "-b", "main", r)
				a.write(filepath.Join(r, ".gitignore"), "*\n!mine\n")
				a.write(filepath.Join(r, "mine"), "mine\n")
				a.git(r, "add", "mine")
				a.git(r, "commit", "-q", "-m", "the session's new one")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArchived(t)
			if c.make != nil {
				c.make(a)
			}
			a.precious(c.rel)
			dir := a.reduce()
			if c.stop != nil {
				c.stop(a, dir)
			}
			words := putBack(context.Background(), dir, t.Logf)
			if !strings.Contains(words, "Not put back: ") || there(filepath.Join(dir, c.rel, ".git")) {
				t.Fatalf("the wake put it back: %s", words)
			}
			if c.then != nil {
				c.then(a, dir)
			}
			var files int
			for round := 2; round <= 5; round++ {
				dir = a.again(dir)
				at := a.recover(dir, c.rel)
				if len(at) == 0 {
					t.Fatalf("archive %d has it nowhere", round)
				}
				putBack(context.Background(), dir, t.Logf)
				if at = a.recover(dir, c.rel); len(at) == 0 {
					t.Fatalf("the wake from archive %d left it nowhere", round)
				}
				if round > 3 && len(at) > files {
					t.Errorf("archive %d has it once more than the one before: %q", round, at)
				}
				files = len(at)
				if words := putBack(context.Background(), dir, t.Logf); !strings.Contains(words, "Not put back by an earlier wake, and kept since") ||
					!slices.ContainsFunc(at, func(p string) bool {
						return strings.Contains(words, "/session/"+strings.ReplaceAll(filepath.Dir(p), "\t", "?"))
					}) {
					t.Errorf("after archive %d the session is not told where it is (%q): %s", round, at, words)
				}
				if round == 2 && c.later != nil {
					c.later(a, dir)
				}
			}
		})
	}
}

// R6: a wake that moved only some of a repository's files aside leaves the
// rest in its place: the next archive has them all.
func TestR6_WhatAWakeHalfMovedAsideIsArchivedAgain(t *testing.T) {
	a := newArchived(t)
	rel := "work/b/tools/clones/c"
	a.repo("work/b", map[string]string{".gitignore": "tools/clones/\n"})
	a.precious(rel)
	dir := a.reduce()
	want := map[string]string{}
	for _, f := range keptAs {
		if b := readFile(filepath.Join(dir, rel, f)); b != "" {
			want[f] = b
		}
	}
	// Where one of them goes there is a directory with something in it.
	a.write(filepath.Join(dir, ArchiveDir, rel, "head", "x"), "in the way\n")
	if words := putBack(context.Background(), dir, t.Logf); !strings.Contains(words, "Not put back: "+rel) || !regular(filepath.Join(dir, rel, "head")) || regular(filepath.Join(dir, rel, "repo.bundle")) {
		t.Fatalf("the wake moved all of it or none: %s", words)
	}
	for range 3 {
		dir = a.again(dir)
		putBack(context.Background(), dir, t.Logf)
		for f, s := range want {
			if readFile(filepath.Join(dir, ArchiveDir, rel, f)) != s && readFile(filepath.Join(dir, ArchiveDir, "not-put-back.1", rel, f)) != s {
				t.Errorf("its %s is lost", f)
			}
		}
		if there(filepath.Join(dir, ArchiveDir, "not-put-back.2")) {
			t.Error("it is kept once more at each archive")
		}
	}
}

// R6: a repository put back is not said to be left, and an archive after
// says what the one before kept.
func TestR6_WhatAWakePutBackIsNotSaidToBeLeft(t *testing.T) {
	a := newArchived(t)
	a.nest()
	dir := a.reduce()
	for range 2 {
		a.wake(dir)
		list := readFile(filepath.Join(dir, "kept.tsv"))
		dir = a.again(dir)
		if kept := readFile(filepath.Join(dir, "kept.tsv")); strings.Contains(kept, notBack) {
			t.Errorf("a repository put back is said not to be: %s", kept)
		}
		if n, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "kept.tsv.*")); len(n) == 0 || readFile(n[len(n)-1]) != list {
			t.Errorf("the list of the archive before is not kept: %q", n)
		}
		a.nested(func() string { a.wake(dir); return dir }())
	}
}

// R6: an archive from before a repository at the volume's top was kept
// whole has its bundle there, which no wake puts back.
func TestR6_AnOldArchiveOfTheVolumesTopIsArchivedAgain(t *testing.T) {
	a := newArchived(t)
	a.precious("work/c")
	made := a.reduce()
	dir := filepath.Join(a.TempDir(), "session")
	for _, f := range keptAs {
		if p := filepath.Join(made, "work/c", f); regular(p) {
			a.write(filepath.Join(dir, f), readFile(p))
		}
	}
	a.write(filepath.Join(dir, "kept.tsv"), ".\tcommits changes untracked\n")
	for range 2 {
		putBack(context.Background(), dir, t.Logf)
		// The session makes a repository there again, which ignores them.
		if !there(filepath.Join(dir, ".git")) {
			a.git(dir, "init", "-q", "-b", "main", ".")
			a.write(filepath.Join(dir, ".gitignore"), "*\n")
			a.git(dir, "add", "-f", ".gitignore")
			a.git(dir, "commit", "-q", "-m", "again")
		}
		dir = a.again(dir)
		at := a.recover(dir, "work/c")
		if words := putBack(context.Background(), dir, t.Logf); len(at) != 1 || !strings.Contains(words, "/session/"+filepath.Dir(at[0])) {
			t.Fatalf("the archive has it at %q, and the session is told: %s", at, words)
		}
	}
}
