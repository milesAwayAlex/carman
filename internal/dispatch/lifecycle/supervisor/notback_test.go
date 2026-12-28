package supervisor

import (
	"context"
	"io/fs"
	"os"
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
		"in what only looks like a git directory": {
			rel: "work/b/fix/logs/x",
			make: func(a *archived) {
				a.repo("work/b", map[string]string{".gitignore": "/fix/logs/x\n", "fix/HEAD": "ref: refs/heads/main\n", "fix/objects/o": "o\n"})
			},
			stop: func(a *archived, dir string) { a.write(filepath.Join(dir, ArchiveDir, "work/b/fix"), "in the way\n") },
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

// kept is the files an archive kept a repository as in dir, by name.
func (a *archived) kept(dir string) map[string]string {
	a.Helper()
	files := map[string]string{}
	for _, f := range keptAs {
		if p := filepath.Join(dir, f); regular(p) {
			files[f] = readFile(p)
		}
	}
	if len(files) == 0 {
		a.Fatalf("nothing is kept in %s", dir)
	}
	return files
}

// together says in which directories under dir all of files are, with the
// names an archive gives them.
func (a *archived) together(dir string, files map[string]string) (at []string) {
	a.Helper()
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		for _, end := range []string{"", ".1", ".2"} {
			all := true
			for f, s := range files {
				b := filepath.Join(p, f+end)
				all = all && regular(b) && readFile(b) == s
			}
			if all {
				rel, _ := filepath.Rel(dir, p)
				at = append(at, rel)
			}
		}
		return nil
	})
	return at
}

// mine makes a new repository of the session's where dir/rel is, which
// ignores all else there.
func (a *archived) mine(dir, rel string) {
	a.Helper()
	r := filepath.Join(dir, rel)
	a.git(dir, "init", "-q", "-b", "main", r)
	a.write(filepath.Join(r, ".git/info/exclude"), "*\n")
	a.write(filepath.Join(r, "mine"), "mine\n")
	a.git(r, "add", "-f", "mine")
	a.git(r, "commit", "-q", "-m", "mine in "+rel)
	a.write(filepath.Join(r, "mine"), "mine, changed\n")
}

// R6: two sets of files of one place, each where the session made another
// repository since, are each kept whole, apart from the other and from the
// new repositories' own.
func TestR6_TwoSetsOfOnePlaceAreKeptApart(t *testing.T) {
	a := newArchived(t)
	rel := "work/b/tools/clones/c"
	a.repo("work/b", map[string]string{".gitignore": "tools/clones/\n"})
	a.precious(rel)
	dir := a.reduce()
	first := a.kept(filepath.Join(dir, rel))
	a.write(filepath.Join(dir, ArchiveDir, "work/b/tools"), "in the way\n")
	putBack(context.Background(), dir, t.Logf)
	a.mine(dir, rel)
	dir = a.again(dir)
	second := a.kept(filepath.Join(dir, rel))
	putBack(context.Background(), dir, t.Logf)
	a.mine(dir, ArchiveDir+"/not-put-back.1/"+rel)
	dir = a.again(dir)
	third := a.kept(filepath.Join(dir, ArchiveDir, "not-put-back.1", rel))
	for range 3 {
		for name, files := range map[string]map[string]string{"first": first, "second": second, "third": third} {
			// The third's are put back, and moved to .archive by each wake.
			if at := a.together(dir, files); len(at) == 0 || len(at) != 1 && name != "third" {
				t.Errorf("the %s repository's files are at %q", name, at)
			}
		}
		putBack(context.Background(), dir, t.Logf)
		dir = a.again(dir)
		third = a.kept(filepath.Join(dir, ArchiveDir, "not-put-back.1", rel)) // archived as itself again
	}
}

// R6: files of an earlier archive are not put among those of a repository
// the session made from them in .archive: the wake would take them for its.
func TestR6_ARepositoryMadeInArchiveIsBackAsItWas(t *testing.T) {
	a := newArchived(t)
	r := filepath.Join(a.scratch, "whole/work/x")
	a.git(a.scratch, "init", "-q", "-b", "main", r) // no commit: a patch
	a.write(filepath.Join(r, "a.txt"), "a\n")
	a.git(r, "add", "a.txt")
	dir := a.reduce()
	files := a.kept(filepath.Join(dir, "work/x"))
	a.write(filepath.Join(dir, "work/x/a.txt"), "in the way\n")
	putBack(context.Background(), dir, t.Logf)
	r = filepath.Join(dir, ArchiveDir, "work/x")
	a.git(dir, "init", "-q", "-b", "main", r)
	a.git(r, "apply", "--index", "changes.patch")
	a.git(r, "commit", "-q", "-m", "recovered")
	for range 2 {
		dir = a.again(dir)
		if words := putBack(context.Background(), dir, t.Logf); strings.Contains(words, "Not put back: ") {
			t.Error(words)
		}
		r = filepath.Join(dir, ArchiveDir, "work/x")
		a.has(filepath.Join(r, "a.txt"), "a\n")
		if got := a.git(r, "log", "--format=%s"); got != "recovered" {
			t.Errorf("its commits: %q", got)
		}
		if at := a.together(dir, files); len(at) == 0 {
			t.Error("the files it was made from are lost")
		}
	}
}

// R6: files an archive kept that have no bundle, or no head, are known in
// their place too, where the session made another repository around them.
func TestR6_AnArchivesFilesAreKnownInTheirPlace(t *testing.T) {
	const rel = "work/c"
	for name, c := range map[string]struct {
		make func(a *archived)
		then func(a *archived, dir string)
	}{
		"no commits": {
			make: func(a *archived) {
				r := filepath.Join(a.scratch, "whole", rel)
				a.git(a.scratch, "init", "-q", "-b", "main", r)
				a.write(filepath.Join(r, "new"), "untracked\n")
			},
		},
		"from before head was kept": {
			make: func(a *archived) { a.precious(rel) },
			then: func(a *archived, dir string) { removed(filepath.Join(dir, rel, "head")) },
		},
		"head alone, the rest moved aside": {
			make: func(a *archived) { a.precious(rel) },
			then: func(a *archived, dir string) {
				for f, s := range a.kept(filepath.Join(dir, rel)) {
					if f != "head" {
						a.write(filepath.Join(dir, ArchiveDir, rel, f), s)
						removed(filepath.Join(dir, rel, f))
					}
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArchived(t)
			c.make(a)
			dir := a.reduce()
			if c.then != nil {
				c.then(a, dir)
			}
			removed(filepath.Join(dir, UnfinishedFile))
			files := a.kept(filepath.Join(dir, rel))
			a.mine(dir, rel)
			// Not an archive's: ignored, and so dropped.
			a.write(filepath.Join(dir, rel, "build/repo.bundle"), "# v2 git bundle\n")
			a.write(filepath.Join(dir, rel, "build/head"), "PASSWORD=secret\n")
			for range 2 {
				dir = a.again(dir)
				if at := a.together(filepath.Join(dir, ArchiveDir), files); len(at) == 0 || there(filepath.Join(dir, ArchiveDir, "not-put-back.2")) {
					t.Errorf("its files are at %q, or kept twice", at)
				}
				if at := a.together(dir, map[string]string{"head": "PASSWORD=secret\n"}); len(at) != 0 {
					t.Errorf("an ignored file that is no archive's is kept, at %q", at)
				}
				putBack(context.Background(), dir, t.Logf)
			}
		})
	}
}

// R6: all .archive has from archives before is kept where a repository at
// the volume's top ignores it: what NAME.1 is, and the lists.
func TestR6_EarlierSetsAndListsAreKeptUnderARepositoryAtTheTop(t *testing.T) {
	a := newArchived(t)
	top := a.repo(".", map[string]string{".gitignore": ".archive/\n"})
	want := map[string]string{"work/c/repo.bundle.1": "one\n", "work/c/head.1": "one\n", "kept.tsv.1": "work/c\tcommits\n", "pushed.tsv.2": "x\n", "ignored.tsv.1": "y\n"}
	for f, s := range want {
		a.write(filepath.Join(top, ArchiveDir, f), s)
	}
	a.write(filepath.Join(top, ArchiveDir, "junk"), "ignored\n")
	dir := a.reduce()
	for range 2 {
		for f, s := range want {
			a.has(filepath.Join(dir, ArchiveDir, f), s)
		}
		if there(filepath.Join(dir, ArchiveDir, "junk")) {
			t.Error("another ignored file is kept")
		}
		a.wake(dir)
		dir = a.again(dir)
	}
}

// R6: an archive that cannot keep what one before kept is refused; and no
// list that is a link is read, or written through.
func TestR6_AnArchiveThatCannotKeepAnEarlierOnesFilesIsRefused(t *testing.T) {
	refused := func(a *archived, why string) {
		a.Helper()
		if out, err := a.tier(); err == nil || !strings.Contains(string(out), why) {
			a.Errorf("not refused as it should be: %v: %s", err, out)
		}
	}
	t.Run(".archive is a file", func(t *testing.T) {
		a := newArchived(t)
		a.write(filepath.Join(a.scratch, "whole", "kept.tsv"), "work/c\tcommits\n")
		a.write(filepath.Join(a.scratch, "whole", ArchiveDir), "a file\n")
		refused(a, "what an earlier archive kept cannot be kept again: .archive at the volume's root is not a directory")
	})
	t.Run("a directory cannot be read", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root reads any directory")
		}
		a := newArchived(t)
		shut := filepath.Join(a.scratch, "whole", ArchiveDir, "work/c")
		a.write(filepath.Join(shut, "repo.bundle"), "x\n")
		os.Chmod(shut, 0)
		t.Cleanup(func() { os.Chmod(shut, 0o755) })
		refused(a, "what an earlier archive kept cannot be read, and so not kept again")
	})
	for _, name := range []string{"a list is a link", "a list is a link to nothing"} {
		t.Run(name, func(t *testing.T) {
			a := newArchived(t)
			outside := filepath.Join(a.TempDir(), "outside")
			if name == "a list is a link" {
				a.write(outside, "not the session's\n")
			}
			before := readFile(outside)
			a.write(filepath.Join(a.scratch, "whole", "work/f"), "f\n")
			if err := os.Symlink(outside, filepath.Join(a.scratch, "whole", "kept.tsv")); err != nil {
				t.Fatal(err)
			}
			dir := a.reduce()
			if readFile(outside) != before || there(outside) != (before != "") {
				t.Error("the archive wrote through the link")
			}
			if at, _ := os.Readlink(filepath.Join(dir, ArchiveDir, "kept.tsv.1")); at != outside || !regular(filepath.Join(dir, "kept.tsv")) {
				t.Errorf("the link is not kept as one: %q", at)
			}
		})
	}
}

// R6: files that nothing in them shows to be an archive's are known by its
// list, where no repository is in their place.
func TestR6_AnArchivesFilesAreKnownByItsList(t *testing.T) {
	a := newArchived(t)
	outer := a.repo("work/b", map[string]string{".gitignore": "clones/\n"})
	want := map[string]string{"untracked.tar": "a tar\n"} // and no head: from before it was kept
	a.write(filepath.Join(outer, "clones/c/untracked.tar"), want["untracked.tar"])
	a.write(filepath.Join(outer, "clones/other/untracked.tar"), "in no list\n")
	a.write(filepath.Join(a.scratch, "whole", "kept.tsv"), "work/b/clones/c\tno-commits untracked\n")
	dir := a.reduce()
	if at := a.together(dir, want); len(at) != 1 {
		t.Errorf("it is at %q", at)
	}
	if at := a.together(dir, map[string]string{"untracked.tar": "in no list\n"}); len(at) != 0 {
		t.Errorf("an ignored file that is no archive's is at %q", at)
	}
}

// R6: a repository the session made in .archive is back though a branch, or
// a file it tracks, has a name that an earlier archive's files have.
func TestR6_ARepositoryInArchiveWithTheNamesOfAnArchivesFilesIsBack(t *testing.T) {
	a := newArchived(t)
	a.precious("work/x")
	dir := a.reduce()
	files := a.kept(filepath.Join(dir, "work/x"))
	a.write(filepath.Join(dir, "work/x/g"), "in the way\n")
	putBack(context.Background(), dir, t.Logf)
	// The set's own place, and one where the set would go.
	repos := map[string]string{ArchiveDir + "/work/x": "mine", ArchiveDir + "/not-put-back.1": "work"}
	for rel, f := range repos {
		r := filepath.Join(dir, rel)
		a.git(dir, "init", "-q", "-b", "head", r)
		a.write(filepath.Join(r, f), "mine\n")
		a.git(r, "add", f)
		a.git(r, "commit", "-q", "-m", "mine")
	}
	for range 2 {
		dir = a.again(dir)
		if words := putBack(context.Background(), dir, t.Logf); strings.Contains(words, "Not put back: ") {
			t.Error(words)
		}
		for rel, f := range repos {
			a.has(filepath.Join(dir, rel, f), "mine\n")
			if got := a.git(filepath.Join(dir, rel), "log", "--format=%s", "refs/heads/head", "--"); got != "mine" {
				t.Errorf("%s: its commits: %q", rel, got)
			}
		}
		if len(a.together(dir, files)) == 0 {
			t.Error("the set is lost")
		}
	}
}
