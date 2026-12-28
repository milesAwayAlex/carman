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

	"carman/internal/dispatch/lifecycle/records"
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
	if out, err := a.tier(); err != nil {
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

// tier runs the archive's reducing step on the volume, as its pod does.
func (a *archived) tier() ([]byte, error) {
	_, here, _, _ := runtime.Caller(0)
	cmd := exec.Command("sh", filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "deploy", "agent", "session-tier"), "archive-reduce")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SESSION_SCRATCH=" + a.scratch, "SESSION_WORK=" + filepath.Join(a.scratch, "shared")}
	return cmd.CombinedOutput()
}

// again archives the volume a wake left at dir.
func (a *archived) again(dir string) string {
	a.Helper()
	if err := os.Rename(dir, filepath.Join(a.scratch, "whole")); err != nil {
		a.Fatal(err)
	}
	return a.reduce()
}

// R6: a wake cut off once an outer repository is back, and before the one
// in a directory it ignores is, is not archived over: the reduce leaves the
// cold copy, and the next wake, whatever tier the volume is on by then,
// puts the rest back.
func TestR6_AWakeCutOffIsNotArchivedAndIsGoneOnWith(t *testing.T) {
	a := newArchived(t)
	a.nest()
	dir := a.reduce()
	cut, cancel := context.WithCancel(context.Background())
	cancel() // the pod ends as the wake begins
	putBack(cut, dir, t.Logf)
	if !there(filepath.Join(dir, UnfinishedFile)) {
		t.Fatal("a wake cut off does not mark the volume")
	}
	if err := putBackRepo(context.Background(), dir, "work/b"); err != nil {
		t.Fatal(err)
	}
	whole := filepath.Join(a.scratch, "whole")
	if err := os.RemoveAll(whole); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, whole); err != nil {
		t.Fatal(err)
	}
	if out, err := a.tier(); err == nil || !strings.Contains(string(out), "was cut off before its repositories were put back") {
		t.Errorf("the volume was archived: %v: %s", err, out)
	}
	for _, from := range []string{records.TierCold, records.TierHot} {
		a.write(filepath.Join(whole, UnfinishedFile), "")
		s := &Supervisor{}
		s.Dir = whole
		words := s.resumedWords(context.Background(), &records.Resumed{From: from})
		if !strings.Contains(words, "that wake was cut off") || !strings.Contains(words, "Put back, ") || strings.Contains(words, "Not put back") {
			t.Errorf("woken from %s, the session is told: %s", from, words)
		}
		a.nested(whole)
		if there(filepath.Join(whole, UnfinishedFile)) {
			t.Error("a volume put back whole stays marked")
		}
		if words := s.resumedWords(context.Background(), &records.Resumed{From: from}); strings.Contains(words, "Put back") {
			t.Errorf("a volume that was put back is put back again: %s", words)
		}
	}
	os.RemoveAll(filepath.Join(a.scratch, "archive"))
	dir = a.reduce()
	a.wake(dir)
	a.nested(dir)
}

// R6: a repository an archive kept that has the name a repository is made
// by beside its place, left there by a wake cut off, is the session's: a
// wake does not delete it.
func TestR6_ARepositoryNamedAsOneBeingPutBackIsKept(t *testing.T) {
	a := newArchived(t)
	a.repo("work/b", map[string]string{"f": "f\n"})
	left := a.repo("work/.git.putback.b", map[string]string{"f": "left\n"})
	a.write(filepath.Join(left, "new"), "work done there\n")
	for _, reversed := range []bool{false, true} {
		dir := a.reduce()
		if reversed {
			kept := strings.Split(strings.TrimSpace(readFile(filepath.Join(dir, "kept.tsv"))), "\n")
			slices.Reverse(kept)
			a.write(filepath.Join(dir, "kept.tsv"), strings.Join(kept, "\n")+"\n")
		}
		// And one that a try cut off did leave is made anew.
		a.write(filepath.Join(dir, "work", ".git.putback..git.putback.b", ".git", madeHere), "")
		a.wake(dir)
		a.wake(dir)
		a.has(filepath.Join(dir, "work", "b", "f"), "f\n")
		a.has(filepath.Join(dir, "work", ".git.putback.b", "f"), "left\n")
		a.has(filepath.Join(dir, "work", ".git.putback.b", "new"), "work done there\n")
		if got := a.git(filepath.Join(dir, "work", ".git.putback.b"), "log", "--format=%s"); got != "first of work/.git.putback.b" {
			t.Errorf("its commits: %q", got)
		}
		if es, _ := os.ReadDir(filepath.Join(dir, "work")); len(es) != 2 {
			t.Errorf("beside them there is more: %v", es)
		}
		if there(filepath.Join(dir, "work", "b", ".git", madeHere)) {
			t.Error("the mark is left in the repository")
		}
		if err := os.Rename(dir, filepath.Join(a.scratch, "whole")); err != nil {
			t.Fatal(err)
		}
	}
}

// R6: states of a repository that no bundle, patch or tar carries come back
// from an archive, and from a second one made after the wake; and the lists
// of what the first dropped are not taken for the second's.
func TestR6_RareStatesAreBackAfterTwoArchives(t *testing.T) {
	a := newArchived(t)
	whole := filepath.Join(a.scratch, "whole")
	seed := a.repo("work/seed", map[string]string{"f": "f\n"})
	a.write(filepath.Join(seed, "f"), "second\n")
	a.git(seed, "commit", "-q", "-am", "second")
	server := filepath.Join(a.scratch, "server.git")
	a.git(a.scratch, "clone", "-q", "--bare", seed, server)
	clone := func(name string, args ...string) string {
		r := filepath.Join(whole, "work", name)
		a.git(a.scratch, append(append([]string{"clone", "-q"}, args...), "file://"+server, r)...)
		return r
	}
	clone("pushed")
	shallow := clone("shallow", "--depth", "1")
	a.write(filepath.Join(shallow, "f"), "mine\n")
	a.git(shallow, "commit", "-q", "-am", "mine")
	stashes := clone("stashes")
	for _, s := range []string{"older\n", "newer\n"} {
		a.write(filepath.Join(stashes, "f"), s)
		a.git(stashes, "stash", "-q")
	}
	hidden := clone("hidden")
	a.git(hidden, "update-index", "--skip-worktree", "f")
	a.write(filepath.Join(hidden, "f"), "hidden\n")
	tagged := clone("tagged")
	a.git(tagged, "tag", "-am", "mine", "v1")
	// A worktree in another clone, by a relative path.
	a.git(clone("owner"), "worktree", "add", "-q", "--relative-paths", "-b", "side", filepath.Join(clone("holder"), "side"))
	// A .bare, a .git file that names it, and a worktree.
	project := filepath.Join(whole, "work", "project")
	a.git(a.scratch, "clone", "-q", "--bare", server, filepath.Join(project, ".bare"))
	a.write(filepath.Join(project, ".git"), "gitdir: ./.bare\n")
	a.git(project, "worktree", "add", "-q", "--relative-paths", "-b", "topic", filepath.Join(project, "topic"))
	a.write(filepath.Join(project, "topic", "f"), "topic\n")
	reftable := exec.Command("git", "init", "-q", "-b", "main", "--ref-format=reftable", filepath.Join(whole, "work", "tables")).Run() == nil
	if reftable {
		tables := filepath.Join(whole, "work", "tables")
		a.git(tables, "commit", "-q", "--allow-empty", "-m", "first")
		a.git(tables, "worktree", "add", "-q", "--relative-paths", "-b", "linked", filepath.Join(whole, "work", "linked"))
		a.git(filepath.Join(whole, "work", "linked"), "commit", "-q", "--allow-empty", "-m", "linked")
	}
	dir := a.reduce()
	for n := range 2 {
		if n == 1 {
			if err := os.RemoveAll(filepath.Join(dir, "work", "pushed")); err != nil {
				t.Fatal(err)
			}
			dir = a.again(dir)
		}
		words := a.wake(dir)
		if told := strings.Contains(words, "work/pushed (from"); told != (n == 0) {
			t.Errorf("archive %d: the session is told: %s", n+1, words)
		}
		work := filepath.Join(dir, "work")
		for _, c := range []struct{ rel, want, args string }{
			{"shallow", "mine", "log -1 --format=%s"},
			{"stashes", "older", "show stash@{1}:f"},
			{"stashes", "newer", "show stash@{0}:f"},
			{"tagged", "mine", "for-each-ref --format=%(subject) refs/tags/v1"},
			{"owner", "", "status --porcelain"},
			{"holder/side", "side", "branch --show-current"},
			{"project", "true", "rev-parse --is-bare-repository"},
			{"project/topic", "M f", "status --porcelain"},
		} {
			if got := a.git(filepath.Join(work, c.rel), strings.Fields(c.args)...); got != c.want {
				t.Errorf("archive %d: %s: git %s: %q, want %q", n+1, c.rel, c.args, got, c.want)
			}
		}
		a.has(filepath.Join(work, "hidden", "f"), "hidden\n")
		a.has(filepath.Join(work, "project", "topic", "f"), "topic\n")
		if reftable {
			if got := a.git(filepath.Join(work, "linked"), "log", "-1", "--format=%s"); got != "linked" {
				t.Errorf("archive %d: the linked reftable worktree's commit: %q", n+1, got)
			}
		}
	}
}

// R6: a repository at the volume's own directory is archived with the
// conversation and the platform's files where they were, twice over, and
// one an archive before kept as a bundle is said not to be put back.
func TestR6_ARepositoryAtTheVolumesTopIsBack(t *testing.T) {
	a := newArchived(t)
	whole := a.repo(".", map[string]string{"f": "f\n", ".gitignore": "projects/\n.env\n"})
	a.write(filepath.Join(whole, "f"), "changed\n")
	a.write(filepath.Join(whole, ".env"), "secret\n")
	a.write(filepath.Join(whole, "projects", "-session-work", "c.jsonl"), "{}\n")
	a.write(filepath.Join(whole, "codex", "sessions", "rollout-1.jsonl"), "{}\n")
	a.write(filepath.Join(whole, "codex", "auth.json"), "{}\n")
	if err := os.Symlink("c.jsonl", filepath.Join(whole, "projects", "-session-work", "latest")); err != nil {
		t.Fatal(err)
	}
	inner := a.repo("work/b", map[string]string{"g": "g\n"})
	a.write(filepath.Join(inner, "g"), "inner\n")
	dir := a.reduce()
	for n := range 2 {
		if n == 1 {
			dir = a.again(dir)
		}
		a.write(filepath.Join(dir, "record.json"), "{}\n")
		if words := a.wake(dir); !strings.Contains(words, "Kept whole (see kept.tsv for why): /session itself.") {
			t.Errorf("the session is told: %s", words)
		}
		a.has(filepath.Join(dir, "f"), "changed\n")
		a.has(filepath.Join(dir, "projects", "-session-work", "c.jsonl"), "{}\n")
		a.has(filepath.Join(dir, "codex", "sessions", "rollout-1.jsonl"), "{}\n")
		a.has(filepath.Join(dir, "work", "b", "g"), "inner\n")
		if got := a.git(dir, "log", "--format=%s"); got != "first of ." {
			t.Errorf("commits: %q", got)
		}
		if there(filepath.Join(dir, ".env")) || there(filepath.Join(dir, "codex", "auth.json")) {
			t.Error("the archive kept an ignored file or a sign-in")
		}
		if strings.Contains(readFile(filepath.Join(dir, "ignored.tsv")), "projects") {
			t.Error("the conversation is listed as dropped")
		}
	}
	a.write(filepath.Join(dir, "kept.tsv"), ".\tchanges\n")
	if words := putBack(context.Background(), dir, t.Logf); !strings.Contains(words, "Not put back: /session itself (") {
		t.Errorf("the session is told: %s", words)
	}
}

// R6: a directory of a Codex home's name that a checkout at the volume's
// top has as its own is archived with it.
func TestR6_ACheckoutsOwnCodexDirectoryIsBack(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"tracked":   {"codex/src": "a\n", "codex/sessions/s": "s\n"},
		"untracked": {"f": "f\n"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newArchived(t)
			whole := a.repo(".", files)
			a.write(filepath.Join(whole, "codex", "src"), "changed\n")
			a.write(filepath.Join(whole, "codex", "new"), "new\n")
			dir := a.reduce()
			a.wake(dir)
			a.has(filepath.Join(dir, "codex", "src"), "changed\n")
			a.has(filepath.Join(dir, "codex", "new"), "new\n")
		})
	}
}

// R6: the only copy of the parent is in the pod's shared work tree.
// A local tracking ref in a clean clone is no proof it was pushed.
func TestR6_ABorrowingCloneIsPutBackWithoutItsLender(t *testing.T) {
	a := newArchived(t)
	work := filepath.Join(a.scratch, "shared")
	lender := filepath.Join(work, "source")
	a.git(a.scratch, "init", "-q", "-b", "main", lender)
	a.write(filepath.Join(lender, "f"), "borrowed\n")
	a.git(lender, "add", "f")
	a.git(lender, "commit", "-qm", "only here")
	original := a.git(lender, "rev-parse", "HEAD")
	a.git(lender, "commit-graph", "write", "--reachable", "--split=no-merge")
	for _, name := range []string{"clean", "dirty", "bare.git"} {
		r := filepath.Join(a.scratch, "whole", "work", name)
		args := []string{"clone", "-q", "--shared"}
		if name == "bare.git" {
			args = append(args, "--bare")
		}
		a.git(a.scratch, append(args, lender, r)...)
		if name == "dirty" {
			a.git(r, "commit", "-q", "--allow-empty", "-m", "mine")
			// The base of this graph lives only in the lender.
			a.git(r, "commit-graph", "write", "--reachable", "--split=no-merge")
			a.write(filepath.Join(r, "f"), "staged\n")
			a.git(r, "add", "f")
			a.write(filepath.Join(r, "f"), "later\n")
			a.write(filepath.Join(r, "new"), "untracked\n")
			a.write(filepath.Join(r, ".git", "info", "exclude"), "ignored\n")
			a.write(filepath.Join(r, "ignored"), "private\n")
		}
	}
	dir := a.reduce()
	if got := a.git(lender, "rev-parse", "HEAD"); got != original {
		t.Fatalf("the lender changed to %s", got)
	}
	if err := os.Rename(work, work+"-gone"); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	for _, name := range []string{"clean", "dirty", "bare.git"} {
		r := filepath.Join(dir, "work", name)
		if there(filepath.Join(r, a.git(r, "rev-parse", "--git-dir"), "objects/info/alternates")) {
			t.Errorf("%s still borrows", name)
		}
		a.git(r, "fsck", "--full")
		if got := a.git(r, "show", "HEAD:f"); got != "borrowed" {
			t.Errorf("%s lost its borrowed file: %s", name, got)
		}
	}
	r := filepath.Join(dir, "work", "dirty")
	if a.git(r, "rev-parse", "HEAD^") != original || a.git(r, "show", ":f") != "staged" || there(filepath.Join(r, "ignored")) {
		t.Error("lost the parent, staging or ignored-file rule")
	}
	a.has(filepath.Join(r, "f"), "later\n")
	a.has(filepath.Join(r, "new"), "untracked\n")
	dir = a.again(dir)
	a.wake(dir)
	if a.git(filepath.Join(dir, "work", "clean"), "rev-parse", "HEAD") != original {
		t.Error("a later archive dropped the clean clone")
	}
}

// R6: a fetch, a merge and a cherry-pick sequence can each be the
// only name for a commit the borrower needs from the lender.
func TestR6_ABorrowedOperationSurvivesTwoArchives(t *testing.T) {
	a := newArchived(t)
	lender := filepath.Join(a.scratch, "shared", "source")
	a.git(a.scratch, "init", "-q", "-b", "main", lender)
	a.write(filepath.Join(lender, "f"), "base\n")
	a.git(lender, "add", "f")
	a.git(lender, "commit", "-qm", "base")
	r := filepath.Join(a.scratch, "whole", "work", "clone")
	a.git(a.scratch, "clone", "-q", "--shared", lender, r)
	side := func(branch string) string {
		a.git(lender, "switch", "-qc", branch, "main")
		a.write(filepath.Join(lender, "f"), branch+"\n")
		a.git(lender, "commit", "-qam", branch)
		return a.git(lender, "rev-parse", "HEAD")
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "ORIG_HEAD", "FETCH_HEAD"} {
		oid := side("only-" + name)
		a.write(filepath.Join(r, ".git", name), oid+"\n")
	}
	next := side("next")
	a.write(filepath.Join(r, ".git", "sequencer", "todo"), "pick "+next[:10]+" next\n")
	dir := a.reduce()
	if err := os.Rename(lender, lender+"-gone"); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		a.wake(dir)
		r = filepath.Join(dir, "work", "clone")
		for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "ORIG_HEAD", "FETCH_HEAD", next} {
			want := "only-" + name
			if name == next {
				want = "next"
			}
			if got := a.git(r, "show", name+":f"); got != want {
				t.Errorf("archive %d lost %s: got %q", n, name, got)
			}
		}
		if n == 1 {
			dir = a.again(dir)
		}
	}
}

// R6: --all in the main checkout can miss private refs of a linked
// worktree. With reftable even a cherry-pick head need not be a file.
func TestR6_ABorrowersPrivateRefsArePutBack(t *testing.T) {
	a := newArchived(t)
	lender := filepath.Join(a.scratch, "shared", "source")
	a.git(a.scratch, "init", "-q", "-b", "main", lender)
	a.git(lender, "commit", "-qm", "base", "--allow-empty")
	work := filepath.Join(a.scratch, "whole", "work")
	main, linked, tables := filepath.Join(work, "main"), filepath.Join(work, "linked"), filepath.Join(work, "tables")
	a.git(a.scratch, "clone", "-q", "--shared", lender, main)
	a.git(main, "worktree", "add", "-q", "--relative-paths", "-b", "side", linked)
	a.git(a.scratch, "clone", "-q", "--shared", "--ref-format=reftable", lender, tables)
	a.git(lender, "commit", "-qm", "only borrowed", "--allow-empty")
	oid := a.git(lender, "rev-parse", "HEAD")
	a.git(linked, "update-ref", "refs/bisect/bad", oid)
	a.git(tables, "update-ref", "CHERRY_PICK_HEAD", oid)
	dir := a.reduce()
	if err := os.Rename(lender, lender+"-gone"); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	for name, ref := range map[string]string{"linked": "refs/bisect/bad", "tables": "CHERRY_PICK_HEAD"} {
		if got := a.git(filepath.Join(dir, "work", name), "log", "-1", "--format=%s", ref); got != "only borrowed" {
			t.Errorf("%s lost %s: %s", name, ref, got)
		}
	}
}

// R6: a lender can itself be a partial clone. Objects available only
// from the remote remain promised after the borrower is made independent.
func TestR6_ABorrowerOfAPartialCloneIsPutBack(t *testing.T) {
	a := newArchived(t)
	server := a.repo("seed", map[string]string{"f": "first\n"})
	a.write(filepath.Join(server, "f"), "second\n")
	a.git(server, "commit", "-qam", "second")
	origin := filepath.Join(a.scratch, "origin")
	if err := os.Rename(server, origin); err != nil {
		t.Fatal(err)
	}
	a.git(origin, "config", "uploadpack.allowfilter", "true")
	lender := filepath.Join(a.scratch, "shared", "source")
	r := filepath.Join(a.scratch, "whole", "work", "clone")
	a.git(a.scratch, "clone", "-q", "--filter=blob:none", "file://"+origin, lender)
	a.git(a.scratch, "clone", "-q", "--filter=blob:none", "--reference", lender, "file://"+origin, r)
	dir := a.reduce()
	if err := os.Rename(lender, lender+"-gone"); err != nil {
		t.Fatal(err)
	}
	a.wake(dir)
	r = filepath.Join(dir, "work", "clone")
	a.git(r, "--no-lazy-fetch", "fsck", "--full")
	if got := a.git(r, "--no-lazy-fetch", "show", "HEAD:f"); got != "second" {
		t.Errorf("the checked out blob was lost: %q", got)
	}
	if got := a.git(r, "show", "HEAD^:f"); got != "first" {
		t.Errorf("the promisor did not supply the old blob: %q", got)
	}
}

// Directories with no write permission, as a module cache has and a
// checkout made read-only is: the archive is made, is put back, also where
// a wake before was cut off with such a tree half made, and what is kept
// whole has its modes. No link out of what is removed is followed.
func TestR6_ReadOnlyDirectoriesArePutBack(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes in any directory")
	}
	a := newArchived(t)
	outside := filepath.Join(a.TempDir(), "outside")
	a.write(filepath.Join(outside, "f"), "not the session's\n")
	shut := func(dir string) {
		a.Helper()
		if err := os.Chmod(dir, 0o555); err != nil {
			a.Fatal(err)
		}
		a.Cleanup(func() { os.Chmod(dir, 0o755) })
	}
	mode := func(p string, want os.FileMode) {
		a.Helper()
		if fi, err := os.Lstat(p); err != nil || fi.Mode().Perm() != want {
			a.Errorf("%s: %v, %v; want mode %o", p, fi, err, want)
		}
	}
	shut(outside)
	// Untracked in a checkout, a repository of its own made read-only:
	// the outer's tar has it, modes and all.
	a.repo("work/outer", map[string]string{"f": "f\n"})
	nested := a.repo("work/outer/nested", map[string]string{"deep/f": "nested\n"})
	shut(filepath.Join(nested, "deep"))
	shut(nested)
	// One kept whole, with a repository kept as a bundle in a read-only
	// directory of it.
	whole := a.repo("work/whole", map[string]string{"ro/f": "tracked\n", ".gitignore": "ro/clone/\n"})
	a.write(filepath.Join(whole, ".git", "store"), "kept whole for it\n")
	a.repo("work/whole/ro/clone", map[string]string{"f": "clone\n"})
	shut(filepath.Join(whole, "ro"))

	dir := a.reduce()
	a.Cleanup(func() { removeAll(dir) })
	// The wake before was cut off as it unpacked the tar.
	tmp := filepath.Join(dir, "work", ".git.putback.outer")
	a.write(filepath.Join(tmp, ".git", madeHere), "")
	a.write(filepath.Join(tmp, "nested", "deep", "f"), "half\n")
	if err := os.Symlink(outside, filepath.Join(tmp, "nested", "out")); err != nil {
		t.Fatal(err)
	}
	shut(filepath.Join(tmp, "nested", "deep"))
	shut(filepath.Join(tmp, "nested"))

	a.wake(dir)
	a.has(filepath.Join(dir, "work/outer/f"), "f\n")
	a.has(filepath.Join(dir, "work/outer/nested/deep/f"), "nested\n")
	a.has(filepath.Join(dir, "work/whole/ro/f"), "tracked\n")
	a.has(filepath.Join(dir, "work/whole/ro/clone/f"), "clone\n")
	for _, d := range []string{"work/outer/nested", "work/outer/nested/deep", "work/whole/ro"} {
		mode(filepath.Join(dir, d), 0o555)
	}
	if there(tmp) || there(filepath.Join(dir, "work/whole/ro/.git.putback.clone")) {
		t.Error("what a repository was put back from is still beside it")
	}
	a.has(filepath.Join(outside, "f"), "not the session's\n")
	mode(outside, 0o555)

	// Cut off as its files moved in: those there already are moved over.
	if err := removeAll(filepath.Join(dir, "work/outer/.git")); err != nil {
		t.Fatal(err)
	}
	a.write(filepath.Join(dir, "work/outer/.git.putback"), "")
	a.wake(dir)
	a.has(filepath.Join(dir, "work/outer/nested/deep/f"), "nested\n")
	a.git(filepath.Join(dir, "work/outer"), "rev-parse", "HEAD")
	mode(filepath.Join(dir, "work/outer/nested"), 0o555)
	mode(filepath.Join(dir, "work/outer/nested/deep"), 0o555)
}

// A volume that is a repository is kept whole, with the modes of what
// earlier wakes left in .archive: read-only, a repository's files are still
// moved there, and it is put back.
func TestR6_AReadOnlyArchiveDirectoryTakesARepositorysFiles(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes in any directory")
	}
	a := newArchived(t)
	top := a.repo(".", map[string]string{".gitignore": "/ig/\n/ig2/\n"})
	for _, n := range []string{"clone", "other"} {
		a.repo("ig/"+n, map[string]string{"f": n + "\n"})
	}
	earlier := filepath.Join(top, ArchiveDir, "ig", "clone")
	a.write(filepath.Join(earlier, "head"), "earlier\n")
	// A link there of the session's: what it names keeps its modes.
	outside := filepath.Join(a.TempDir(), "outside")
	a.repo("ig2/linked", map[string]string{"f": "linked\n"})
	a.write(filepath.Join(outside, "linked", "f"), "not the session's\n")
	if err := os.Symlink(outside, filepath.Join(top, ArchiveDir, "ig2")); err != nil {
		t.Fatal(err)
	}
	a.Cleanup(func() { os.Chmod(filepath.Join(outside, "linked"), 0o755) })
	for _, d := range []string{filepath.Join(outside, "linked"), earlier, filepath.Dir(earlier), filepath.Join(top, ArchiveDir)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	dir := a.reduce()
	a.Cleanup(func() { removeAll(dir) })
	if err := os.Chmod(filepath.Join(dir, "ig/other"), 0o555); err != nil { // its own place, too
		t.Fatal(err)
	}
	if words := putBack(context.Background(), dir, func(string, ...any) {}); !strings.Contains(words, "Not put back: ig2/linked") || strings.Contains(words, "Not put back: ig/") {
		t.Error(words)
	}
	for _, n := range []string{"clone", "other"} {
		a.has(filepath.Join(dir, "ig", n, "f"), n+"\n")
	}
	a.has(filepath.Join(dir, ArchiveDir, "ig/clone/head.1"), "earlier\n")
	for _, d := range []string{ArchiveDir, "ig/other"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || fi.Mode().Perm() != 0o555 {
			t.Errorf("%s: %v, %v; want mode 555", d, fi, err)
		}
	}
}

// What a repository is put back from may be a link by that name: it goes,
// and the repository it names, marked as one put back is, stays whole.
func TestR6_ALinkIsRemovedAsOne(t *testing.T) {
	a := newArchived(t)
	outside := a.repo("outside", map[string]string{"f": "f\n"})
	a.write(filepath.Join(outside, ".git", madeHere), "")
	link := filepath.Join(a.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := removeAll(link); err != nil || there(link) {
		t.Errorf("the link is still there: %v", err)
	}
	a.git(outside, "fsck")
	a.git(outside, "rev-parse", "--verify", "HEAD")
}
