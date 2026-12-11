package sharedtree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// gitEnv gives the tests' git a name and no configuration of the machine's.
func gitEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("no tar")
	}
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": empty, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@localhost.invalid",
		"GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@localhost.invalid",
	} {
		t.Setenv(k, v)
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v: %s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// remote makes a bare repository with a default branch main holding a
// file, a directory app and a directory lib, and an ignore rule for
// node_modules; it returns its address.
func remote(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	bare := filepath.Join(base, "monorepo.git")
	run(t, base, "init", "-q", "--bare", "-b", "main", bare)
	src := filepath.Join(base, "src")
	run(t, base, "init", "-q", "-b", "main", src)
	write(t, filepath.Join(src, "package.json"), "{}\n")
	write(t, filepath.Join(src, ".gitignore"), "node_modules/\n")
	write(t, filepath.Join(src, "app", "index.js"), "app\n")
	write(t, filepath.Join(src, "lib", "index.js"), "lib\n")
	write(t, filepath.Join(src, "other", "index.js"), "other\n")
	run(t, src, "add", "-A")
	run(t, src, "commit", "-q", "-m", "first")
	run(t, src, "push", "-q", bare, "main")
	return bare
}

func TestR6_AddMakesTheMirrorAndATaskWorktree(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "t1210-0001-aaaa", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Made || !a.Cloned || a.Branch != "task/t1210-0001-aaaa" {
		t.Fatalf("added %+v", a)
	}
	if want := filepath.Join(tr.Root, "tasks", "t1210-0001-aaaa", "monorepo"); a.Dir != want {
		t.Fatalf("dir %s, want %s", a.Dir, want)
	}
	if got := run(t, a.Dir, "symbolic-ref", "--short", "HEAD"); got != a.Branch {
		t.Fatalf("worktree on %s", got)
	}
	// The mirror's own branches are the tasks'; the remote's are under
	// refs/remotes/origin, and the new branch tracks none of them.
	mirror := tr.MirrorDir("monorepo")
	if got := run(t, mirror, "for-each-ref", "--format=%(refname)", "refs/heads"); got != "refs/heads/task/t1210-0001-aaaa" {
		t.Fatalf("branches of the mirror: %q", got)
	}
	run(t, mirror, "rev-parse", "--verify", "refs/remotes/origin/main")
	if out, err := exec.Command("git", "-C", a.Dir, "rev-parse", "--abbrev-ref", "@{upstream}").CombinedOutput(); err == nil {
		t.Fatalf("the task's branch tracks %s", out)
	}
	// Again: found, and the mirror fetched.
	b, err := tr.Add(ctx, "t1210-0001-aaaa", url, AddOptions{})
	if err != nil || b.Made || b.Cloned || b.Dir != a.Dir {
		t.Fatalf("again: %+v %v", b, err)
	}
	// No lock file or half clone left as a task or a mirror.
	wts, swept, err := tr.List()
	if err != nil || len(wts) != 1 || len(swept) != 0 {
		t.Fatalf("list: %v %v %v", wts, swept, err)
	}
}

func TestR6_AddSparse(t *testing.T) {
	gitEnv(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(context.Background(), "t1", remote(t), AddOptions{Sparse: []string{"app", "lib"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"package.json", "app/index.js", "lib/index.js"} {
		if !isFile(filepath.Join(a.Dir, f)) {
			t.Errorf("%s is not checked out", f)
		}
	}
	if isDir(filepath.Join(a.Dir, "other")) {
		t.Error("other is checked out, outside the sparse set")
	}
	if _, err := tr.Add(context.Background(), "t2", remote(t), AddOptions{Sparse: []string{"../x"}}); err == nil {
		t.Error("a sparse directory outside the repository was taken")
	}
}

func TestR6_AddRefusesWhatIsNotAName(t *testing.T) {
	tr := &Tree{Root: t.TempDir()}
	for _, task := range []string{"", "../x", ".hidden", "a/b", "x.lock"} {
		if _, err := tr.Add(context.Background(), task, "https://example.com/o/r.git", AddOptions{}); err == nil {
			t.Errorf("task %q was taken", task)
		}
	}
	for in, want := range map[string]string{
		"https://example.com/org/monorepo.git": "monorepo",
		"https://example.com/org/monorepo":     "monorepo",
		"git@example.com:org/monorepo.git":     "monorepo",
		"/srv/git/monorepo.git/":               "monorepo",
	} {
		if got, err := RepoName(in); err != nil || got != want {
			t.Errorf("RepoName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// Sessions start at once: two tasks' worktrees of one repository asked
// for at the same moment, the mirror not there yet. The mirror's lock
// makes one clone and the other wait and fetch.
func TestR6_AddAtOnce(t *testing.T) {
	gitEnv(t)
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	var wg sync.WaitGroup
	added := make([]Added, 5)
	errs := make([]error, 5)
	for i := range added {
		wg.Add(1)
		go func() {
			defer wg.Done()
			added[i], errs[i] = tr.Add(context.Background(), fmt.Sprintf("t%d", i), url, AddOptions{})
		}()
	}
	wg.Wait()
	cloned := 0
	for i, a := range added {
		if errs[i] != nil {
			t.Fatalf("task t%d: %v", i, errs[i])
		}
		if a.Cloned {
			cloned++
		}
		if !a.Made || a.FetchErr != "" {
			t.Errorf("task t%d: %+v", i, a)
		}
	}
	if cloned != 1 {
		t.Fatalf("%d clones, want 1", cloned)
	}
	if got := run(t, tr.MirrorDir("monorepo"), "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 6 {
		t.Fatalf("worktrees:\n%s", got)
	}
}

type states map[string]State

func (s states) of(_ context.Context, task string) (State, error) {
	if task == "unreadable" {
		return State{}, fmt.Errorf("the dispatcher did not answer")
	}
	return s[task], nil
}

// The sweep removes the worktrees of settled tasks only, keeping first
// what no remote has; a session woken for a swept task gets it back.
func TestR6_Sweep(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tr := &Tree{Root: t.TempDir(), Now: func() time.Time { return now }}
	dirs := map[string]string{}
	for _, task := range []string{"open", "pushed", "unpushed", "recent", "live", "unknown", "unreadable"} {
		a, err := tr.Add(ctx, task, url, AddOptions{})
		if err != nil {
			t.Fatal(err)
		}
		dirs[task] = a.Dir
		// Dependencies, as an install leaves them: ignored, never kept.
		write(t, filepath.Join(a.Dir, "node_modules", "dep", "index.js"), "dep\n")
	}
	// pushed: a commit on the remote, nothing else.
	write(t, filepath.Join(dirs["pushed"], "app", "index.js"), "pushed\n")
	run(t, dirs["pushed"], "commit", "-q", "-am", "pushed")
	run(t, dirs["pushed"], "push", "-q", "origin", "HEAD:refs/heads/feature-pushed")
	// unpushed: a commit no remote has, a change, a staged new file and an
	// untracked one.
	write(t, filepath.Join(dirs["unpushed"], "lib", "index.js"), "committed\n")
	run(t, dirs["unpushed"], "commit", "-q", "-am", "not pushed")
	write(t, filepath.Join(dirs["unpushed"], "app", "index.js"), "changed\n")
	write(t, filepath.Join(dirs["unpushed"], "staged.txt"), "staged\n")
	run(t, dirs["unpushed"], "add", "staged.txt")
	write(t, filepath.Join(dirs["unpushed"], "notes", "plan.md"), "untracked\n")
	unpushedHead := run(t, dirs["unpushed"], "rev-parse", "HEAD")

	long := now.Add(-3 * time.Hour)
	st := states{
		"open":     {Known: true},
		"pushed":   {Known: true, Finished: true, At: long},
		"unpushed": {Known: true, Finished: true, At: long},
		"recent":   {Known: true, Finished: true, At: now.Add(-10 * time.Minute)},
		"live":     {Known: true, Finished: true, At: long, Live: true},
	}
	res, err := tr.Sweep(ctx, st.of, Rules{After: time.Hour, Keep: 24 * time.Hour})
	if err != nil || len(res.Errors) > 0 {
		t.Fatal(err, res.Errors)
	}
	if len(res.Swept) != 2 {
		t.Fatalf("swept %+v", res.Swept)
	}
	for _, task := range []string{"open", "recent", "live", "unknown", "unreadable"} {
		if res.Kept[task] == "" || !isDir(dirs[task]) {
			t.Errorf("%s: not kept (%q)", task, res.Kept[task])
		}
	}
	for _, task := range []string{"pushed", "unpushed"} {
		if isDir(tr.TaskDir(task)) {
			t.Errorf("%s: its worktree is still there", task)
		}
	}
	if got := run(t, tr.MirrorDir("monorepo"), "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 6 {
		t.Fatalf("git still knows the swept worktrees:\n%s", got)
	}
	// pushed: nothing unpushed, and a bundle of its commits main has not,
	// in case its remote branch goes.
	if k, err := readSwept(tr.SweptDir("pushed")); err != nil || strings.Join(k.Repos["monorepo"].Files, " ") != "monorepo.bundle" || k.Repos["monorepo"].Unpushed != 0 {
		t.Fatalf("pushed kept %+v %v", k, err)
	}
	// unpushed: the bundle, the patch, the untracked file and not the
	// ignored dependencies.
	k, err := readSwept(tr.SweptDir("unpushed"))
	kr := k.Repos["monorepo"]
	if err != nil || kr.Unpushed != 1 || kr.Untracked != 1 || kr.Head != unpushedHead || kr.Branch != "task/unpushed" || !k.At.Equal(now) {
		t.Fatalf("unpushed kept %+v %v", k, err)
	}
	for _, f := range []string{"monorepo.bundle", "monorepo.patch", "monorepo.untracked.tar"} {
		if !isFile(filepath.Join(tr.SweptDir("unpushed"), f)) {
			t.Errorf("%s was not kept", f)
		}
	}
	list, err := exec.Command("tar", "-tf", filepath.Join(tr.SweptDir("unpushed"), "monorepo.untracked.tar")).Output()
	if err != nil || strings.TrimSpace(string(list)) != "notes/plan.md" {
		t.Fatalf("the untracked tar holds %q (%v)", list, err)
	}
	run(t, tr.MirrorDir("monorepo"), "bundle", "verify", "-q", filepath.Join(tr.SweptDir("unpushed"), "monorepo.bundle"))

	// Woken for it: the worktree comes back as it was.
	a, err := tr.Add(ctx, "unpushed", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, a.Dir, "rev-parse", "HEAD"); got != unpushedHead {
		t.Errorf("HEAD %s, want %s", got, unpushedHead)
	}
	for f, want := range map[string]string{"lib/index.js": "committed\n", "app/index.js": "changed\n", "staged.txt": "staged\n", "notes/plan.md": "untracked\n"} {
		if b, err := os.ReadFile(filepath.Join(a.Dir, f)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v, want %q", f, b, err, want)
		}
	}
	if len(a.Restored) != 2 || isDir(tr.SweptDir("unpushed")) {
		t.Errorf("restored %q; swept dir left: %v", a.Restored, isDir(tr.SweptDir("unpushed")))
	}

	// After Keep: the keeping of pushed goes, with its branch and ref.
	now = now.Add(25 * time.Hour)
	st["unpushed"] = State{Known: true}
	res, err = tr.Sweep(ctx, st.of, Rules{After: time.Hour, Keep: 24 * time.Hour})
	if err != nil || len(res.Errors) > 0 || len(res.Forgotten) != 1 || res.Forgotten[0] != "pushed" {
		t.Fatalf("forgotten %v, errors %v %v", res.Forgotten, res.Errors, err)
	}
	mirror := tr.MirrorDir("monorepo")
	for _, ref := range []string{"refs/heads/task/pushed", "refs/swept/pushed/monorepo"} {
		if err := exec.Command("git", "-C", mirror, "rev-parse", "-q", "--verify", ref).Run(); err == nil {
			t.Errorf("%s is still in the mirror", ref)
		}
	}
	// The remote's branch the task pushed is the remote's: still there.
	run(t, mirror, "rev-parse", "--verify", "refs/remotes/origin/feature-pushed")
}

// A second sweep while one runs does nothing.
func TestR6_SweepOneAtATime(t *testing.T) {
	tr := &Tree{Root: t.TempDir()}
	unlock, ok, err := tryLock(filepath.Join(tr.Root, sweepLock))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer unlock()
	res, err := tr.Sweep(context.Background(), func(context.Context, string) (State, error) {
		t.Fatal("a busy sweep asked the dispatcher")
		return State{}, nil
	}, Rules{})
	if err != nil || !res.Busy {
		t.Fatalf("%+v %v", res, err)
	}
}

// What is in a task's directory but not a worktree of a mirror is kept
// whole, and a task woken after is told of it and never loses it (review
// of the slice, 1).
func TestR6_SweepKeepsWhatIsNotAWorktree(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	// A clone made by hand in the task's directory, with a commit of its own.
	clone := filepath.Join(tr.TaskDir("done"), "monorepo")
	if err := os.MkdirAll(tr.TaskDir("done"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, tr.TaskDir("done"), "clone", "-q", url, clone)
	write(t, filepath.Join(clone, "lib", "index.js"), "by hand\n")
	run(t, clone, "commit", "-q", "-am", "by hand")
	write(t, filepath.Join(tr.TaskDir("done"), "scratch", "notes.txt"), "notes\n")
	done := states{"done": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}
	res, err := tr.Sweep(ctx, done.of, Rules{})
	if err != nil || len(res.Errors) > 0 || len(res.Swept) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	k, err := readSwept(tr.SweptDir("done"))
	if err != nil || len(k.Whole) != 2 || isDir(tr.TaskDir("done")) {
		t.Fatalf("kept %+v %v; task dir left %v", k, err, isDir(tr.TaskDir("done")))
	}
	a, err := tr.Add(ctx, "done", url, AddOptions{})
	if err != nil || !a.Made {
		t.Fatal(a, err)
	}
	if len(a.Restored) != 2 || !strings.Contains(a.Restored[0], "kept whole") {
		t.Errorf("restored %q", a.Restored)
	}
	for _, w := range k.Whole {
		if !isFile(filepath.Join(tr.SweptDir("done"), w)) {
			t.Errorf("%s went at the task's wake", w)
		}
	}
}

// A task swept with an unpushed commit, its mirror then made again: the
// commit comes back from the bundle, under the ref it was kept by, and the
// keeping goes only once it is back (review of the slice, 2).
func TestR6_SweepBundleBringsBackWhatTheMirrorLost(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "x", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "lib", "index.js"), "only here\n")
	run(t, a.Dir, "commit", "-q", "-am", "only here")
	head := run(t, a.Dir, "rev-parse", "HEAD")
	res, err := tr.Sweep(ctx, states{"x": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{})
	if err != nil || len(res.Swept) != 1 || len(res.Errors) > 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if err := os.RemoveAll(tr.MirrorDir("monorepo")); err != nil {
		t.Fatal(err)
	}
	b, err := tr.Add(ctx, "x", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, b.Dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD %s, want %s (restored %q)", got, head, b.Restored)
	}
	if got := run(t, b.Dir, "symbolic-ref", "--short", "HEAD"); got != "task/x" {
		t.Errorf("on %s", got)
	}
	if isDir(tr.SweptDir("x")) {
		t.Error("the keeping is still there, all of it back")
	}
}

// A worktree swept detached, with changes against that HEAD: it comes
// back detached at it with the changes, not on the branch's tip (review
// of the slice, 3).
func TestR6_SweepDetachedHeadComesBackWhereItWas(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "d", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "lib", "index.js"), "on the branch\n")
	run(t, a.Dir, "commit", "-q", "-am", "on the branch")
	run(t, a.Dir, "checkout", "-q", "--detach", "HEAD~1")
	write(t, filepath.Join(a.Dir, "lib", "index.js"), "changed, detached\n")
	head := run(t, a.Dir, "rev-parse", "HEAD")
	if _, err := tr.Sweep(ctx, states{"d": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{}); err != nil {
		t.Fatal(err)
	}
	b, err := tr.Add(ctx, "d", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, b.Dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD %s, want %s", got, head)
	}
	if got, _ := os.ReadFile(filepath.Join(b.Dir, "lib", "index.js")); string(got) != "changed, detached\n" {
		t.Errorf("lib/index.js %q", got)
	}
	if b.Branch != "" || !strings.Contains(strings.Join(b.Restored, " "), "detached") {
		t.Errorf("branch %q, restored %q", b.Branch, b.Restored)
	}
}

// What an earlier sweep kept and was not put back is never written over:
// the task's worktree stays and the sweep says why (review of the slice,
// 3 and 4); Add says the keeping is there.
func TestR6_SweepNeverWritesOverAnEarlierKeeping(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "k", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "app", "index.js"), "first\n")
	done := states{"k": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}
	if _, err := tr.Sweep(ctx, done.of, Rules{}); err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(tr.SweptDir("k"), "monorepo.patch")
	first, err := os.ReadFile(patch)
	if err != nil {
		t.Fatal(err)
	}
	// A worktree made again by hand, beside the keeping, with other changes.
	if _, err := exec.Command("git", "-C", tr.MirrorDir("monorepo"), "worktree", "add", "-q", a.Dir, "task/k").CombinedOutput(); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "app", "index.js"), "second\n")
	b, err := tr.Add(ctx, "k", url, AddOptions{})
	if err != nil || b.Made || len(b.Restored) != 1 || !strings.Contains(b.Restored[0], "not put back") {
		t.Fatalf("%+v %v", b, err)
	}
	res, err := tr.Sweep(ctx, done.of, Rules{})
	if err != nil || len(res.Swept) != 0 || !strings.Contains(res.Kept["k"], "not put back") {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := os.ReadFile(patch); string(got) != string(first) || !isDir(a.Dir) {
		t.Error("the earlier keeping was written over, or the worktree removed")
	}
}

// A task with two repositories, the second of which git cannot read: the
// first is swept and its record written; the second stays and is told.
func TestR6_SweepRecordsEachRepositoryAsItGoes(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	tr := &Tree{Root: t.TempDir()}
	one, two := remote(t), remote(t)
	twoURL := filepath.Join(filepath.Dir(two), "other.git")
	if err := os.Rename(two, twoURL); err != nil {
		t.Fatal(err)
	}
	a, err := tr.Add(ctx, "two", one, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "app", "index.js"), "changed\n")
	b, err := tr.Add(ctx, "two", twoURL, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Its HEAD unreadable: a branch that names nothing.
	write(t, filepath.Join(tr.MirrorDir("other"), "worktrees", "other", "HEAD"), "ref: refs/heads/nothing\n")
	res, err := tr.Sweep(ctx, states{"two": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{})
	if err != nil || len(res.Errors) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	k, err := readSwept(tr.SweptDir("two"))
	if err != nil || len(k.Repos["monorepo"].Files) != 1 || isDir(a.Dir) || !isDir(b.Dir) {
		t.Fatalf("kept %+v %v; first left %v, second left %v", k, err, isDir(a.Dir), isDir(b.Dir))
	}
}

// Two repositories of one name are not one mirror (review of the slice, 7),
// and nothing that begins with a dash reaches git as an option.
func TestR6_AddRefusesAnotherRepositoryOfTheName(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	tr := &Tree{Root: t.TempDir()}
	if _, err := tr.Add(ctx, "a", remote(t), AddOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Add(ctx, "b", remote(t), AddOptions{}); err == nil || !strings.Contains(err.Error(), "one tree holds one repository of a name") {
		t.Errorf("another repository named monorepo: %v", err)
	}
	for _, o := range []AddOptions{{Sparse: []string{"--x"}}, {Base: "--upload-pack=x"}} {
		if _, err := tr.Add(ctx, "c", remote(t), o); err == nil {
			t.Errorf("%+v was taken", o)
		}
	}
	if _, err := tr.Add(ctx, "c", "--upload-pack=touch /tmp/x", AddOptions{}); err == nil {
		t.Error("an option for an address was taken")
	}
}

// A repository inside a worktree, untracked, is kept with its files
// (review of the slice, 6).
func TestR6_SweepKeepsANestedRepository(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "n", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(a.Dir, "vendor", "nested")
	run(t, a.Dir, "init", "-q", nested)
	write(t, filepath.Join(nested, "file.txt"), "nested\n")
	if _, err := tr.Sweep(ctx, states{"n": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{}); err != nil {
		t.Fatal(err)
	}
	list, err := exec.Command("tar", "-tf", filepath.Join(tr.SweptDir("n"), "monorepo.untracked.tar")).Output()
	if err != nil || !strings.Contains(string(list), "vendor/nested/file.txt") {
		t.Fatalf("the tar holds %q (%v)", list, err)
	}
}

// The sweep forgets a task only under the task's lock, as Add takes it:
// a task being woken is never forgotten under it, and the lock's file
// stays for whoever waits on it (second review of the slice, A).
func TestR6_ForgetWaitsForTheTask(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	now := time.Now()
	tr := &Tree{Root: t.TempDir(), Now: func() time.Time { return now }}
	if _, err := tr.Add(ctx, "f", url, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	done := states{"f": {Known: true, Finished: true, At: now.Add(-2 * time.Hour)}}
	rules := Rules{After: time.Hour, Keep: time.Hour}
	if res, err := tr.Sweep(ctx, done.of, rules); err != nil || len(res.Swept) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	now = now.Add(2 * time.Hour)
	unlock, ok, err := tryLock(tr.taskLock("f"))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	res, err := tr.Sweep(ctx, done.of, rules)
	if err != nil || len(res.Forgotten) != 0 || !isDir(tr.SweptDir("f")) {
		t.Fatalf("forgotten under a held lock: %+v %v", res, err)
	}
	unlock()
	res, err = tr.Sweep(ctx, done.of, rules)
	if err != nil || len(res.Forgotten) != 1 || isDir(tr.SweptDir("f")) {
		t.Fatalf("%+v %v", res, err)
	}
	if !isFile(tr.taskLock("f")) {
		t.Error("the task's lock file was removed")
	}
	if err := exec.Command("git", "-C", tr.MirrorDir("monorepo"), "rev-parse", "-q", "--verify", "refs/heads/task/f").Run(); err == nil {
		t.Error("the forgotten task's branch is still in the mirror")
	}
}

// A worktree with a submodule checked out is not swept: neither the
// bundle nor the patch holds the submodule's own commits and changes
// (second review of the slice, B).
func TestR6_SweepLeavesAWorktreeWithSubmodules(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url, sub := remote(t), remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "s", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	run(t, a.Dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	run(t, a.Dir, "commit", "-q", "-m", "a submodule")
	write(t, filepath.Join(a.Dir, "sub", "lib", "index.js"), "only in the submodule\n")
	res, err := tr.Sweep(ctx, states{"s": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{})
	if err != nil || len(res.Swept) != 0 || !strings.Contains(res.Kept["s"], "submodules") {
		t.Fatalf("%+v %v", res, err)
	}
	if b, err := os.ReadFile(filepath.Join(a.Dir, "sub", "lib", "index.js")); err != nil || string(b) != "only in the submodule\n" {
		t.Errorf("the submodule's change: %q %v", b, err)
	}
}

// A branch pushed, then merged by squash and deleted on the remote, with
// a commit on top that was never pushed: once the mirror is made again,
// the bundle alone brings the HEAD back, as it holds every commit the
// default branch has not (second review of the slice).
func TestR6_SweepBundleOutlivesASquashedBranch(t *testing.T) {
	gitEnv(t)
	ctx := context.Background()
	url := remote(t)
	tr := &Tree{Root: t.TempDir()}
	a, err := tr.Add(ctx, "q", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a.Dir, "lib", "index.js"), "pushed\n")
	run(t, a.Dir, "commit", "-q", "-am", "pushed")
	run(t, a.Dir, "push", "-q", "origin", "HEAD:refs/heads/slice-q")
	run(t, tr.MirrorDir("monorepo"), "fetch", "-q", "origin")
	write(t, filepath.Join(a.Dir, "lib", "index.js"), "not pushed\n")
	run(t, a.Dir, "commit", "-q", "-am", "not pushed")
	head := run(t, a.Dir, "rev-parse", "HEAD")
	if res, err := tr.Sweep(ctx, states{"q": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{}); err != nil || len(res.Swept) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	run(t, url, "branch", "-D", "slice-q")
	if err := os.RemoveAll(tr.MirrorDir("monorepo")); err != nil {
		t.Fatal(err)
	}
	b, err := tr.Add(ctx, "q", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, b.Dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD %s, want %s", got, head)
	}
	// All of it back: the ref the HEAD was kept by goes with the keeping.
	if err := exec.Command("git", "-C", tr.MirrorDir("monorepo"), "rev-parse", "-q", "--verify", "refs/swept/q/monorepo").Run(); err == nil {
		t.Error("refs/swept/q/monorepo is left in the mirror")
	}
}
