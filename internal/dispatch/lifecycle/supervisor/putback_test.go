package supervisor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// archived is a session's volume to be reduced to an archive and woken.
type archived struct {
	*testing.T
	scratch string // whole, the volume; archive, what it was reduced to
}

func newArchived(t *testing.T) *archived {
	for _, c := range []string{"git", "python3", "tar"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("no %s", c)
		}
	}
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null", "GIT_AUTHOR_NAME": "a",
		"GIT_AUTHOR_EMAIL": "a@example.invalid", "GIT_COMMITTER_NAME": "a", "GIT_COMMITTER_EMAIL": "a@example.invalid"} {
		t.Setenv(k, v)
	}
	return &archived{t, t.TempDir()}
}

func (a *archived) git(dir string, args ...string) string {
	a.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		a.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (a *archived) write(p, s string) {
	a.Helper()
	os.MkdirAll(filepath.Dir(p), 0o750)
	if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
		a.Fatal(err)
	}
}

// repo makes a repository of the volume with these files committed, on no
// remote.
func (a *archived) repo(rel string, files map[string]string) string {
	a.Helper()
	dir := filepath.Join(a.scratch, "whole", rel)
	a.git(a.scratch, "init", "-q", "-b", "main", dir)
	for f, s := range files {
		a.write(filepath.Join(dir, f), s)
	}
	a.git(dir, "add", ".")
	a.git(dir, "commit", "-q", "-m", "first of "+rel)
	return dir
}

// reduce makes the archive of the volume, as its pod does, and returns it
// as restored onto the session's new volume.
func (a *archived) reduce() string {
	a.Helper()
	_, here, _, _ := runtime.Caller(0)
	cmd := exec.Command("sh", filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "deploy", "agent", "session-tier"), "archive-reduce")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SESSION_SCRATCH=" + a.scratch}
	if out, err := cmd.CombinedOutput(); err != nil {
		a.Fatalf("archive-reduce: %v: %s", err, out)
	}
	dir := filepath.Join(a.TempDir(), "session")
	if err := os.Rename(filepath.Join(a.scratch, "archive"), dir); err != nil {
		a.Fatal(err)
	}
	return dir
}

// wake puts the archive back, with nothing not put back.
func (a *archived) wake(dir string) string {
	a.Helper()
	words := putBack(context.Background(), dir, func(f string, v ...any) { a.Errorf(f, v...) })
	if strings.Contains(words, "Not put back") {
		a.Error(words)
	}
	return words
}

func (a *archived) has(p, want string) {
	a.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != want {
		a.Errorf("%s: %q, %v; want %q", p, b, err, want)
	}
}

// nest makes the volume of a repository whose directory tools holds a file
// it tracks and, in one it ignores, a repository with work on no remote and
// one the archive keeps whole; and which ignores another whose directory
// has the name of a file the archive keeps a repository as, as a file it
// tracks has. Beside it is one named as it was while it was put back.
func (a *archived) nest() {
	outer := a.repo("work/b", map[string]string{"tools/cfg": "cfg\n", "tools/sub/x": "x\n", "head": "its own\n", ".gitignore": "tools/clones/\nremotes/\n"})
	a.write(filepath.Join(outer, "tools", "cfg"), "cfg edited\n")
	a.write(filepath.Join(outer, "tools", "sub", "new"), "outer's untracked\n")
	inner := a.repo("work/b/tools/clones/c", map[string]string{"f": "f\n", "g": "g\n"})
	a.write(filepath.Join(inner, "f"), "f changed\n")
	a.write(filepath.Join(inner, "notes", "n"), "untracked\n")
	for _, w := range []string{"tools/clones/w", "remotes"} {
		a.write(filepath.Join(outer, w, ".git"), "gitdir: /nowhere\n") // cannot be read: kept whole
		a.write(filepath.Join(outer, w, "kept"), "whole\n")
	}
	beside := a.repo("work/b.putback", map[string]string{"f": "beside\n"})
	a.write(filepath.Join(beside, "new"), "beside's untracked\n")
}

// nested checks that all of it is back under dir.
func (a *archived) nested(dir string) {
	a.Helper()
	outer := filepath.Join(dir, "work", "b")
	a.has(filepath.Join(outer, "tools", "cfg"), "cfg edited\n")
	a.has(filepath.Join(outer, "tools", "sub", "x"), "x\n")
	a.has(filepath.Join(outer, "head"), "its own\n")
	a.has(filepath.Join(outer, "tools", "sub", "new"), "outer's untracked\n")
	if got := a.git(outer, "log", "--format=%s"); got != "first of work/b" {
		a.Errorf("the outer's commits: %q", got)
	}
	if got := a.git(outer, "status", "--porcelain"); got != "M tools/cfg\n?? tools/sub/new" {
		a.Errorf("the outer's status: %q", got)
	}
	inner := filepath.Join(outer, "tools", "clones", "c")
	if !exists(filepath.Join(inner, ".git")) {
		a.Fatal("the inner repository is not back")
	}
	if got := a.git(inner, "log", "--all", "--format=%s"); got != "first of work/b/tools/clones/c" {
		a.Errorf("the inner's commits: %q", got)
	}
	a.has(filepath.Join(inner, "f"), "f changed\n")
	a.has(filepath.Join(inner, "g"), "g\n")
	a.has(filepath.Join(inner, "notes", "n"), "untracked\n")
	if got := a.git(inner, "status", "--porcelain", "-uall"); got != "M f\n?? notes/n" {
		a.Errorf("the inner's status: %q", got)
	}
	for _, w := range []string{"tools/clones/w", "remotes"} {
		a.has(filepath.Join(outer, w, "kept"), "whole\n")
	}
	beside := filepath.Join(dir, "work", "b.putback")
	a.has(filepath.Join(beside, "f"), "beside\n")
	a.has(filepath.Join(beside, "new"), "beside's untracked\n")
	filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error {
		if strings.HasPrefix(filepath.Base(p), ".git.putback") {
			a.Errorf("%s is left", p)
		}
		return nil
	})
}

// R6: a repository is put back beside what the archive keeps of others in
// the same directory, whichever is put back first: none is deleted.
func TestR6_ANestedRepositoryIsPutBack(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed=%v", reversed), func(t *testing.T) {
			a := newArchived(t)
			a.nest()
			dir := a.reduce()
			kept := strings.Split(strings.TrimSpace(readFile(filepath.Join(dir, "kept.tsv"))), "\n")
			if len(kept) != 5 || !strings.HasPrefix(kept[0], "work/b\tcommits changes untracked") {
				t.Fatalf("the archive keeps %q", kept)
			}
			if reversed {
				slices.Reverse(kept)
				a.write(filepath.Join(dir, "kept.tsv"), strings.Join(kept, "\n")+"\n")
			}
			a.wake(dir)
			a.nested(dir)
			a.wake(dir) // again: nothing changes
			a.nested(dir)
		})
	}
}

// R6: a session archived and woken again is put back from its second
// archive alone; what the first kept of the same repository, carried in
// the second as files in no repository, is neither applied nor deleted.
func TestR6_ASecondArchiveIsPutBackBesideTheFirst(t *testing.T) {
	a := newArchived(t)
	r := a.repo("work/b", map[string]string{"f": "f\n"})
	a.write(filepath.Join(r, "f"), "f changed\n")
	a.write(filepath.Join(r, "new"), "untracked\n")
	dir := a.reduce()
	a.wake(dir)
	r = filepath.Join(dir, "work", "b")
	a.git(r, "add", ".")
	a.git(r, "commit", "-q", "-m", "second")
	first := map[string]string{}
	for _, f := range []string{"repo.bundle", "changes.patch", "untracked.tar", "head"} {
		if first[f] = readFile(filepath.Join(dir, ArchiveDir, "work", "b", f)); first[f] == "" {
			t.Fatalf("the first archive kept no %s", f)
		}
	}
	if err := os.Rename(dir, filepath.Join(a.scratch, "whole")); err != nil {
		t.Fatal(err)
	}
	dir = a.reduce()
	if words := a.wake(dir); !strings.Contains(words, "as NAME.1 and so on, not used now: of work/b.") {
		t.Errorf("the session is not told of the first archive's files: %s", words)
	}
	r = filepath.Join(dir, "work", "b")
	if got := a.git(r, "log", "--format=%s"); got != "second\nfirst of work/b" {
		t.Errorf("commits: %q", got)
	}
	if got := a.git(r, "status", "--porcelain"); got != "" {
		t.Errorf("status: %q", got)
	}
	a.has(filepath.Join(r, "f"), "f changed\n")
	a.has(filepath.Join(r, "new"), "untracked\n")
	for f, s := range first {
		if readFile(filepath.Join(dir, ArchiveDir, "work", "b", f+".1")) != s {
			t.Errorf("the first archive's %s is not kept", f)
		}
	}
}

// R6: a wake cut off while it put a repository back is gone on with by the
// next pod, and takes nothing from the others.
func TestR6_AWakeCutOffIsGoneOnWith(t *testing.T) {
	a := newArchived(t)
	a.nest()
	dir := a.reduce()
	outer, aside := filepath.Join(dir, "work", "b"), filepath.Join(dir, ArchiveDir, "work", "b")
	// While the archive's files moved aside.
	os.MkdirAll(aside, 0o750)
	if err := os.Rename(filepath.Join(outer, "repo.bundle"), filepath.Join(aside, "repo.bundle")); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	a.nested(dir)
	if there(filepath.Join(aside, "repo.bundle.1")) {
		t.Error("a file moved aside by the try cut off was taken for an earlier archive's")
	}
	// While its files moved in: some are there, its .git is not.
	a.write(filepath.Join(outer, ".git.putback"), "")
	if err := os.RemoveAll(filepath.Join(outer, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(outer, "tools", "sub", "x")); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	a.nested(dir)
	// Once it was there, before that was noted.
	a.write(filepath.Join(outer, ".git.putback"), "")
	a.wake(dir)
	a.nested(dir)
}

// R6: a repository that cannot be put in its place without replacing what
// is there is not put back, and the session is told; what is there stays,
// and the others are put back.
func TestR6_ARepositoryIsNotPutBackOverAnotherFile(t *testing.T) {
	for name, in := range map[string]func(p string) error{
		"file":      func(p string) error { return os.WriteFile(p, []byte("theirs\n"), 0o640) },
		"longer":    func(p string) error { return os.WriteFile(p, []byte("cfg edited\nand more\n"), 0o640) },
		"directory": func(p string) error { return os.Mkdir(p, 0o750) },
		"link":      func(p string) error { return os.Symlink("nowhere", p) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newArchived(t)
			a.nest()
			dir := a.reduce()
			outer := filepath.Join(dir, "work", "b")
			cfg := filepath.Join(outer, "tools", "cfg")
			if err := in(cfg); err != nil {
				t.Fatal(err)
			}
			before, _ := os.Lstat(cfg)
			words := putBack(context.Background(), dir, t.Logf)
			if !strings.Contains(words, "Not put back: work/b ("+cfg+" is there already") || strings.Contains(words, "work/b (commits") {
				t.Errorf("the session is told: %s", words)
			}
			if after, err := os.Lstat(cfg); err != nil || !os.SameFile(before, after) {
				t.Errorf("what was there is gone: %v", err)
			}
			if exists(filepath.Join(outer, ".gitignore")) || exists(filepath.Join(outer, ".git")) {
				t.Error("part of it was put in")
			}
			a.has(filepath.Join(outer, "tools", "clones", "c", "f"), "f changed\n")
			a.has(filepath.Join(outer, "tools", "clones", "w", "kept"), "whole\n")
			for _, f := range []string{"repo.bundle", "changes.patch", "untracked.tar"} {
				if !exists(filepath.Join(dir, ArchiveDir, "work", "b", f)) {
					t.Errorf("its %s is not kept aside", f)
				}
			}
			// Once it is out of the way, the next try puts it back.
			if err := os.Remove(cfg); err != nil {
				t.Fatal(err)
			}
			a.wake(dir)
			a.nested(dir)
		})
	}
}

// R6: a repository of which the archive has no files is said not to be put
// back, not made empty.
func TestR6_ARepositoryWithoutItsFilesIsNotMadeEmpty(t *testing.T) {
	a := newArchived(t)
	dir := t.TempDir()
	a.write(filepath.Join(dir, "kept.tsv"), "work/b\tcommits\n")
	if words := putBack(context.Background(), dir, t.Logf); !strings.Contains(words, "Not put back: work/b") || strings.Contains(words, "/session/.archive/work/b") {
		t.Errorf("the session is told: %s", words)
	}
	if exists(filepath.Join(dir, "work", "b", ".git")) {
		t.Error("an empty repository was made in its place")
	}
}

// R6: a partial clone whose remote is a path from its own place fetches
// from there as it is put back.
func TestR6_APartialCloneOfARelativePathIsPutBack(t *testing.T) {
	a := newArchived(t)
	seed := a.repo("work/seed", map[string]string{"f": "f\n"})
	server := filepath.Join(a.scratch, "whole", "work", "origin")
	a.git(a.scratch, "clone", "-q", seed, server) // not bare: the archive keeps no empty directory of refs
	a.git(server, "config", "uploadpack.allowFilter", "true")
	r := filepath.Join(a.scratch, "whole", "work", "p")
	a.git(a.scratch, "clone", "-q", "--filter=blob:none", "file://"+server, r)
	a.git(r, "remote", "set-url", "origin", "../origin")
	a.write(filepath.Join(r, "f"), "mine\n")
	a.git(r, "commit", "-q", "-am", "mine")
	// The remote is where it was, whatever the archive made of it.
	aside := filepath.Join(a.scratch, "origin")
	if err := os.Rename(server, aside); err != nil {
		t.Fatal(err)
	}
	dir := a.reduce()
	if err := os.Rename(aside, filepath.Join(dir, "work", "origin")); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	r = filepath.Join(dir, "work", "p")
	if got := a.git(r, "log", "--format=%s"); got != "mine\nfirst of work/seed" {
		t.Errorf("commits: %q", got)
	}
	a.has(filepath.Join(r, "f"), "mine\n")
}
