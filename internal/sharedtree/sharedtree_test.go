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
	// pushed: nothing to keep but the record.
	if k, err := readSwept(tr.SweptDir("pushed")); err != nil || len(k.Repos["monorepo"].Files) != 0 || k.Repos["monorepo"].Unpushed != 0 {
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
// whole.
func TestR6_SweepKeepsWhatIsNotAWorktree(t *testing.T) {
	gitEnv(t)
	tr := &Tree{Root: t.TempDir()}
	write(t, filepath.Join(tr.TaskDir("done"), "scratch", "notes.txt"), "notes\n")
	res, err := tr.Sweep(context.Background(), states{"done": {Known: true, Finished: true, At: time.Now().Add(-2 * time.Hour)}}.of, Rules{})
	if err != nil || len(res.Errors) > 0 || len(res.Swept) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if !isFile(filepath.Join(tr.SweptDir("done"), "scratch.tar")) || isDir(tr.TaskDir("done")) {
		t.Fatal("not kept whole, or not removed")
	}
}
