package sharedtree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// State is what the dispatcher says of a task, as the sweep needs it.
type State struct {
	// Known: the dispatcher has the task, and this caller may read it. An
	// unknown task's worktree is kept and listed.
	Known bool
	// Finished: done, failed or cancelled; At: when.
	Finished bool
	At       time.Time
	// Live: a session of the task has a pod (a follow-up of a finished
	// task resumes its session, the task left finished: ADR 0101).
	Live bool
}

// Rules are the sweep's times.
type Rules struct {
	// After: how long after its task finished a worktree stays (an hour
	// unless set), for the follow-up that comes soon.
	After time.Duration
	// Keep: how long what the sweep kept, and the task's branch in the
	// mirror, stay (90 days unless set: the archive's age, ADR 0100).
	Keep time.Duration
}

func (r Rules) after() time.Duration {
	if r.After > 0 {
		return r.After
	}
	return time.Hour
}

func (r Rules) keep() time.Duration {
	if r.Keep > 0 {
		return r.Keep
	}
	return 90 * 24 * time.Hour
}

// Result is what a sweep did.
type Result struct {
	// Busy: another pod's sweep held the tree; this one did nothing.
	Busy bool
	// Swept are the tasks whose worktrees were removed, each with what
	// was kept of them.
	Swept []SweptTask
	// Kept are the tasks whose worktrees stay, with why.
	Kept map[string]string
	// Forgotten are the tasks whose keeping passed Keep and went.
	Forgotten []string
	// Errors are what went wrong, a task at a time; the rest went on.
	Errors []error
}

// SweptTask is one task's worktrees swept.
type SweptTask struct {
	Task  string
	Repos map[string]keptRepo
}

// Sweep removes the worktrees of tasks that are settled: finished at
// least After ago, with no session of theirs in a pod. Before a worktree
// goes, what no remote has is kept under swept/TASK: a bundle of the
// commits of its HEAD that no remote branch has, a patch of its
// uncommitted changes, a tar of its untracked files (not those it
// ignores: dependencies and build output); the task's branch stays in the
// mirror and refs/swept/TASK/NAME holds its HEAD, so that a session woken
// for the task gets it back from Add. What was kept goes after Keep, with
// the branch and the ref. One sweep at a time, of all the pods: a second
// finds the tree busy and does nothing.
func (t *Tree) Sweep(ctx context.Context, state func(context.Context, string) (State, error), r Rules) (Result, error) {
	res := Result{Kept: map[string]string{}}
	if err := os.MkdirAll(t.Root, 0o755); err != nil {
		return res, err
	}
	unlock, ok, err := tryLock(filepath.Join(t.Root, sweepLock))
	if err != nil {
		return res, err
	}
	if !ok {
		res.Busy = true
		return res, nil
	}
	defer unlock()
	tasks, err := readDirNames(filepath.Join(t.Root, Tasks))
	if err != nil {
		return res, err
	}
	now := t.now()
	for _, task := range tasks {
		if ctx.Err() != nil {
			break // the pod ends: the next sweep goes on
		}
		why, err := t.sweepOne(ctx, task, state, now, r, &res)
		switch {
		case err != nil:
			res.Errors = append(res.Errors, fmt.Errorf("task %s: %w", task, err))
		case why != "":
			res.Kept[task] = why
		}
	}
	res.Forgotten, err = t.forget(ctx, now, r.keep())
	if err != nil {
		res.Errors = append(res.Errors, err)
	}
	return res, nil
}

// sweepOne sweeps a task's worktrees if its task is settled, holding the
// task's lock (an Add of it waits, or this one is not done now), the state
// read under it; why it kept them otherwise.
func (t *Tree) sweepOne(ctx context.Context, task string, state func(context.Context, string) (State, error), now time.Time, r Rules, res *Result) (string, error) {
	if err := os.MkdirAll(filepath.Join(t.Root, locks), 0o755); err != nil {
		return "", err
	}
	unlock, ok, err := tryLock(t.taskLock(task))
	if err != nil {
		return "", err
	}
	if !ok {
		return "a session is adding its worktree now", nil
	}
	defer unlock()
	st, err := state(ctx, task)
	switch {
	case err != nil:
		return "its task could not be read: " + err.Error(), nil
	case !st.Known:
		return "the dispatcher has no such task of this agent", nil
	case !st.Finished:
		return "its task is open", nil
	case st.Live:
		return "a session of its task has a pod", nil
	case now.Sub(st.At) < r.after():
		return fmt.Sprintf("its task finished %s ago, under %s", now.Sub(st.At).Round(time.Minute), r.after()), nil
	}
	s, why, err := t.sweepTask(ctx, task)
	if err == nil && why == "" {
		res.Swept = append(res.Swept, s)
	}
	return why, err
}

// keepingFiles are the files the sweep keeps of a repository's worktree.
var keepingFiles = []string{".bundle", ".patch", ".untracked.tar"}

// sweepTask keeps what no remote has of each of a task's worktrees and
// removes them, one at a time, the record written before each goes. A
// repository whose earlier keeping is still there (not put back, or put
// back only in part) is not swept again: why says so.
func (t *Tree) sweepTask(ctx context.Context, task string) (SweptTask, string, error) {
	out := SweptTask{Task: task, Repos: map[string]keptRepo{}}
	dir := t.TaskDir(task)
	swept := t.SweptDir(task)
	k, err := readSwept(swept)
	if err != nil {
		k = kept{}
	}
	if k.Repos == nil {
		k.Repos = map[string]keptRepo{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, "", err
	}
	for _, e := range entries {
		for _, ext := range keepingFiles {
			if isFile(filepath.Join(swept, e.Name()+ext)) {
				return out, fmt.Sprintf("what an earlier sweep kept of %s is still in %s, not put back", e.Name(), swept), nil
			}
		}
		// A submodule's commits and changes are in its own repository,
		// which neither the bundle nor the patch holds, and git will not
		// remove such a worktree: it is left for its task to settle.
		if wt := filepath.Join(dir, e.Name()); e.IsDir() && t.isWorktree(ctx, wt) {
			if subs := t.submodules(ctx, wt); len(subs) > 0 {
				return out, fmt.Sprintf("%s has submodules checked out (%s), which the sweep does not keep: push them and remove the worktree by hand", wt, strings.Join(subs, ", ")), nil
			}
		}
	}
	// A pod's end does not cut a worktree's keeping and removal in two.
	work := context.WithoutCancel(ctx)
	for _, e := range entries {
		if ctx.Err() != nil {
			return out, "the pod ended during its sweep", nil
		}
		n := e.Name()
		wt := filepath.Join(dir, n)
		if err := os.MkdirAll(swept, 0o755); err != nil {
			return out, "", err
		}
		k.Task, k.At = task, t.now().UTC()
		mirror := t.MirrorDir(n)
		if ValidName(n) && e.IsDir() && isDir(mirror) && t.isWorktree(work, wt) {
			unlock, err := lockWait(ctx, mirror+".lock", t.lockWait())
			if err != nil {
				return out, "", fmt.Errorf("the mirror %s: %w", n, err)
			}
			kr, err := t.keepRepo(work, task, n, wt, mirror, swept)
			if err == nil {
				k.Repos[n] = kr
				out.Repos[n] = kr
				if err = writeSwept(swept, k); err == nil {
					err = t.removeWorktree(work, mirror, wt)
				}
			}
			unlock()
			if err != nil {
				return out, "", fmt.Errorf("%s: %w", n, err)
			}
			continue
		}
		// Not a worktree of a mirror here: whatever it is, kept whole,
		// under a name no other keeping has.
		name := fmt.Sprintf("%s-%d.tar", safeName(n), t.now().UnixNano())
		if b, err := exec.CommandContext(work, "tar", "-C", dir, "-cf", filepath.Join(swept, name), "--", n).CombinedOutput(); err != nil {
			return out, "", fmt.Errorf("keeping %s: %v: %s", wt, err, strings.TrimSpace(string(b)))
		}
		k.Whole = append(k.Whole, name)
		if err := writeSwept(swept, k); err != nil {
			return out, "", err
		}
		if err := os.RemoveAll(wt); err != nil {
			return out, "", err
		}
	}
	return out, "", os.Remove(dir)
}

// safeName is a name for a file of what was kept, from a directory's
// name that may not be one ValidName takes.
func safeName(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') || (i == 0 && c == '.') {
			b[i] = '_'
		}
	}
	return string(b)
}

// keepRepo writes what no remote has of a worktree into swept, and makes
// refs/swept/TASK/NAME hold its HEAD; the bundle holds that ref, so that a
// mirror made again gets the commits back by it.
func (t *Tree) keepRepo(ctx context.Context, task, n, wt, mirror, swept string) (keptRepo, error) {
	g := func(dir string, args ...string) (string, error) {
		return t.git(ctx, dir, append(append([]string{}, safe...), args...)...)
	}
	var kr keptRepo
	head, err := g(wt, "rev-parse", "HEAD")
	if err != nil {
		return kr, err
	}
	kr.Head = strings.TrimSpace(head)
	if b, err := g(wt, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		kr.Branch = strings.TrimSpace(b)
	}
	// The HEAD stays reachable in the mirror, whatever branch it was on.
	sweptRef := "refs/swept/" + task + "/" + n
	if _, err := t.git(ctx, mirror, "update-ref", sweptRef, kr.Head); err != nil {
		return kr, err
	}
	count, err := g(wt, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return kr, err
	}
	kr.Unpushed = atoi(count)
	// The bundle holds every commit of HEAD that the default branch has
	// not, pushed or not: a branch pushed, merged by squash and deleted is
	// in no mirror made again, and a bundle short of it would not apply.
	not := []string{"--remotes"}
	if def, err := t.defaultBranch(ctx, mirror); err == nil {
		if _, err := g(mirror, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+def+"^{commit}"); err == nil {
			not = []string{"refs/remotes/origin/" + def}
		}
	}
	ahead, err := g(wt, append([]string{"rev-list", "--count", "HEAD", "--not"}, not...)...)
	if err != nil {
		return kr, err
	}
	if atoi(ahead) > 0 {
		bundle := filepath.Join(swept, n+".bundle")
		if _, err := g(mirror, append([]string{"bundle", "create", "-q", bundle, sweptRef, "--not"}, not...)...); err != nil {
			return kr, err
		}
		kr.Files = append(kr.Files, filepath.Base(bundle))
	}
	diff, err := g(wt, "diff", "HEAD", "--binary", "--no-ext-diff", "--no-textconv")
	if err != nil {
		return kr, err
	}
	if diff != "" {
		patch := filepath.Join(swept, n+".patch")
		if err := os.WriteFile(patch, []byte(diff), 0o644); err != nil {
			return kr, err
		}
		kr.Files = append(kr.Files, filepath.Base(patch))
	}
	others, err := g(wt, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return kr, err
	}
	if others != "" {
		// A repository inside is listed as its directory, and taken whole.
		kr.Untracked = strings.Count(others, "\x00")
		tarFile := filepath.Join(swept, n+".untracked.tar")
		cmd := exec.CommandContext(ctx, "tar", "-C", wt, "--null", "-T", "-", "-cf", tarFile)
		cmd.Stdin = strings.NewReader(others)
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if err := cmd.Run(); err != nil {
			return kr, fmt.Errorf("tar: %v: %s", err, strings.TrimSpace(errb.String()))
		}
		kr.Files = append(kr.Files, filepath.Base(tarFile))
	}
	return kr, nil
}

// submodules are the submodules checked out in a worktree.
func (t *Tree) submodules(ctx context.Context, wt string) []string {
	ls, err := t.git(ctx, wt, append(append([]string{}, safe...), "ls-files", "-s", "-z")...)
	if err != nil {
		return nil
	}
	var subs []string
	for _, l := range strings.Split(ls, "\x00") {
		mode, path, ok := strings.Cut(l, "\t")
		if ok && strings.HasPrefix(mode, "160000 ") {
			if _, err := os.Lstat(filepath.Join(wt, path, ".git")); err == nil {
				subs = append(subs, path)
			}
		}
	}
	return subs
}

// removeWorktree removes a worktree its keeping is written for.
func (t *Tree) removeWorktree(ctx context.Context, mirror, wt string) error {
	if _, err := t.git(ctx, mirror, "worktree", "remove", "--force", "--force", "--", wt); err != nil {
		// A worktree git will not remove (its files gone wrong): removed
		// here, and git told.
		if rmErr := os.RemoveAll(wt); rmErr != nil {
			return errors.Join(err, rmErr)
		}
		if _, err := t.git(ctx, mirror, "worktree", "prune"); err != nil {
			return err
		}
	}
	return nil
}

// forget removes what was kept of tasks swept more than keep ago, with
// their branches and refs in the mirrors; a task whose worktree is back is
// not forgotten.
func (t *Tree) forget(ctx context.Context, now time.Time, keep time.Duration) ([]string, error) {
	tasks, err := readDirNames(filepath.Join(t.Root, Swept))
	if err != nil {
		return nil, err
	}
	var out []string
	var errs []error
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if !ValidName(task) {
			continue
		}
		// Under the task's lock, as Add and the sweep take it: a task
		// being woken is not forgotten under it.
		unlockTask, ok, err := tryLock(t.taskLock(task))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		if t.forgetOne(ctx, task, now, keep, &errs) {
			out = append(out, task)
		}
		unlockTask()
	}
	return out, errors.Join(errs...)
}

// forgetOne forgets a task, its lock held; the lock's file stays, as
// another may be waiting on it.
func (t *Tree) forgetOne(ctx context.Context, task string, now time.Time, keep time.Duration, errs *[]error) bool {
	dir := t.SweptDir(task)
	k, err := readSwept(dir)
	if err != nil || now.Sub(k.At) < keep || isDir(t.TaskDir(task)) {
		return false
	}
	failed := false
	for n := range k.Repos {
		mirror := t.MirrorDir(n)
		if !ValidName(n) || !isDir(mirror) {
			continue
		}
		unlock, err := lockWait(ctx, mirror+".lock", t.lockWait())
		if err != nil {
			*errs = append(*errs, err)
			return false
		}
		for _, ref := range []string{"refs/heads/" + BranchPrefix + task, "refs/swept/" + task + "/" + n} {
			if _, err := t.git(ctx, mirror, "rev-parse", "-q", "--verify", ref); err == nil {
				if _, err := t.git(ctx, mirror, "update-ref", "-d", ref); err != nil {
					*errs = append(*errs, err)
					failed = true
				}
			}
		}
		unlock()
	}
	if failed {
		return false // tried again at the next sweep
	}
	if err := os.RemoveAll(dir); err != nil {
		*errs = append(*errs, err)
		return false
	}
	return true
}
