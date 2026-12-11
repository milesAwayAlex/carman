// Package sharedtree keeps the work tree a lifecycle agent's session pods
// share (ADR new-lead-shared-tree): one claim of the agent's own,
// mounted at the same path in each of its sessions' pods, holding
//
//   - mirrors/NAME.git: one bare clone of each repository, its remote's
//     branches under refs/remotes/origin (a task's branches are the only
//     refs/heads), fetched under a lock (mirrors/NAME.git.lock);
//   - tasks/TASK/NAME: a git worktree of that mirror for each task, on the
//     branch task/TASK, named by the task's id so that every session of
//     the task (a wake, a hand-over's next session) finds it;
//   - swept/TASK: what the sweep kept of a settled task's worktrees that
//     no remote has (a bundle, a patch, a tar of the untracked files), and
//     swept.json; the task's branch stays in the mirror, and a ref
//     refs/swept/TASK/NAME holds the HEAD the worktree had;
//   - .locks/TASK.lock: one Add or sweep of a task at a time;
//   - .pnpm-store: pnpm's store (npm_config_store_dir), on the same file
//     system as the worktrees, so that their node_modules are hard links
//     into it; held to a size by the caches' trim (ADR 0124), not here.
//
// Add makes or finds a task's worktree, putting back what a sweep kept.
// Sweep removes the worktrees of tasks that are finished (a while ago, and
// with no session of theirs in a pod), keeping first what no remote has,
// and forgets what it kept after Keep.
//
// Git runs here on worktrees other sessions of the same agent made. They
// are the same principal (the same account, the same tools), and every
// session reads the mirror's configuration anyway; still, the sweep's
// git runs with no hooks, no fsmonitor, no external diff or textconv.
package sharedtree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The tree's layout, under its root.
const (
	Mirrors = "mirrors"
	Tasks   = "tasks"
	Swept   = "swept"
	Store   = ".pnpm-store"
	// sweepLock is held by one sweep at a time, of all the pods.
	sweepLock = ".sweep.lock"
	// locks holds a lock file per task: one Add or sweep of it at a time.
	locks = ".locks"
	// sweptFile records, in swept/TASK, what was kept and when.
	sweptFile = "swept.json"
)

// BranchPrefix names a task's branch: task/TASK.
const BranchPrefix = "task/"

// A Tree is the shared work tree at Root.
type Tree struct {
	Root string
	// Git is the git binary ("git" on PATH unless set).
	Git string
	// LockWait is how long Add waits for a mirror another pod holds (ten
	// minutes unless set: a first clone of a large repository).
	LockWait time.Duration
	Now      func() time.Time
}

func (t *Tree) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tree) gitBin() string {
	if t.Git != "" {
		return t.Git
	}
	return "git"
}

func (t *Tree) lockWait() time.Duration {
	if t.LockWait > 0 {
		return t.LockWait
	}
	return 10 * time.Minute
}

// name is a task's id or a repository's name: one path element, no dot
// first, nothing a shell or git would read as more.
var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidName says whether s may name a task or a repository in the tree.
func ValidName(s string) bool { return name.MatchString(s) && !strings.HasSuffix(s, ".lock") }

// RepoName is the name a repository's mirror and worktrees take: the last
// element of its address, without .git.
func RepoName(remote string) (string, error) {
	p := remote
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" {
		p = u.Path
	} else if i := strings.LastIndex(remote, ":"); i >= 0 && !strings.Contains(remote[:i], "/") {
		p = remote[i+1:] // host:owner/name
	}
	n := strings.TrimSuffix(path.Base(strings.TrimRight(p, "/")), ".git")
	if !ValidName(n) {
		return "", fmt.Errorf("the repository %q gives no usable name (%q)", remote, n)
	}
	return n, nil
}

// MirrorDir is the bare clone of the repository named n.
func (t *Tree) MirrorDir(n string) string { return filepath.Join(t.Root, Mirrors, n+".git") }

// TaskDir is where a task's worktrees are.
func (t *Tree) TaskDir(task string) string { return filepath.Join(t.Root, Tasks, task) }

// taskLock is the lock file of a task.
func (t *Tree) taskLock(task string) string { return filepath.Join(t.Root, locks, task+".lock") }

// SweptDir is what the sweep kept of a task's worktrees.
func (t *Tree) SweptDir(task string) string { return filepath.Join(t.Root, Swept, task) }

// git runs git with args and returns its standard output; an error says
// what it wrote to its standard error.
func (t *Tree) git(ctx context.Context, dir string, args ...string) (string, error) {
	return t.gitIn(ctx, dir, nil, args...)
}

func (t *Tree) gitIn(ctx context.Context, dir string, stdin []byte, args ...string) (string, error) {
	full := args
	if dir != "" {
		full = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, t.gitBin(), full...)
	// Nothing waits for a password here, and a pod's git asks no one.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// safe are the settings the sweep's git runs with on a worktree it did not
// make: nothing of the repository's own runs.
var safe = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false"}

// AddOptions are what Add is asked beyond the task and the repository.
type AddOptions struct {
	// Sparse, if any, are the directories of a cone-mode sparse checkout
	// (the root's files are always there).
	Sparse []string
	// Base is the remote's branch a new task branch starts from: the
	// remote's default branch unless set.
	Base string
}

// Added is what Add did.
type Added struct {
	Dir    string `json:"dir"`
	Branch string `json:"branch"`
	// Made: the worktree was made now (else it was there, and fetched).
	Made bool `json:"made"`
	// Cloned: the mirror was made now.
	Cloned bool `json:"cloned,omitempty"`
	// Restored says what was put back of a sweep's keeping.
	Restored []string `json:"restored,omitempty"`
	// FetchErr: the mirror was there and could not be fetched; the
	// worktree was made from what it had.
	FetchErr string `json:"fetch_error,omitempty"`
}

// Add makes the worktree of repository remote for task, or finds it: the
// mirror is cloned if missing and fetched otherwise, under its lock, so
// that two pods never fetch one mirror at once. A task whose worktree was
// swept gets it back at the HEAD it had, with the changes and untracked
// files the sweep kept; what the sweep kept is removed only once all of it
// is back. One Add or sweep of a task at a time (the task's lock).
func (t *Tree) Add(ctx context.Context, task, remote string, o AddOptions) (Added, error) {
	if !ValidName(task) {
		return Added{}, fmt.Errorf("%q is not a task's id", task)
	}
	if remote == "" || strings.HasPrefix(remote, "-") {
		return Added{}, fmt.Errorf("%q is not a repository's address", remote)
	}
	n, err := RepoName(remote)
	if err != nil {
		return Added{}, err
	}
	for _, s := range o.Sparse {
		if s == "" || strings.HasPrefix(s, "-") || filepath.IsAbs(s) || slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..") {
			return Added{}, fmt.Errorf("%q is not a directory of the repository", s)
		}
	}
	if strings.HasPrefix(o.Base, "-") {
		return Added{}, fmt.Errorf("%q is not a branch", o.Base)
	}
	for _, d := range []string{filepath.Join(t.Root, Mirrors), filepath.Join(t.Root, Tasks), filepath.Join(t.Root, locks)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return Added{}, err
		}
	}
	unlockTask, err := lockWait(ctx, t.taskLock(task), t.lockWait())
	if err != nil {
		return Added{}, fmt.Errorf("the task %s: %w", task, err)
	}
	defer unlockTask()
	mirror := t.MirrorDir(n)
	unlock, err := lockWait(ctx, mirror+".lock", t.lockWait())
	if err != nil {
		return Added{}, fmt.Errorf("the mirror %s: %w", n, err)
	}
	defer unlock()

	out := Added{Dir: filepath.Join(t.TaskDir(task), n), Branch: BranchPrefix + task}
	if !isDir(mirror) {
		if err := t.clone(ctx, remote, mirror); err != nil {
			return Added{}, err
		}
		out.Cloned = true
	} else {
		// Two repositories of one name (another owner's) would share a
		// mirror, and a session would push to the wrong one.
		if got, err := t.git(ctx, mirror, "config", "--get", "remote.origin.url"); err != nil || strings.TrimSpace(got) != remote {
			return Added{}, fmt.Errorf("the mirror %s is of %q, not %q: one tree holds one repository of a name", mirror, strings.TrimSpace(got), remote)
		}
		if _, err := t.git(ctx, mirror, "fetch", "-q", "--prune", "origin"); err != nil {
			out.FetchErr = err.Error()
		}
	}
	swept := t.SweptDir(task)
	kept, _ := readSwept(swept)
	kr, keeping := kept.Repos[n]
	keeping = keeping && (kr.Head != "" || len(kr.Files) > 0)
	if t.isWorktree(ctx, out.Dir) {
		if keeping && len(kr.Files) > 0 {
			out.Restored = append(out.Restored, fmt.Sprintf("what the sweep kept of %s (%s) is still in %s, not put back: the worktree was there before it", n, strings.Join(kr.Files, ", "), swept))
		}
		return out, nil
	}
	if _, err := os.Lstat(out.Dir); err == nil {
		return Added{}, fmt.Errorf("%s is there and is not a worktree of %s: move it aside first", out.Dir, n)
	}
	if err := os.MkdirAll(t.TaskDir(task), 0o755); err != nil {
		return Added{}, err
	}
	has := func(ref string) bool {
		_, err := t.git(ctx, mirror, "rev-parse", "-q", "--verify", ref+"^{commit}")
		return err == nil
	}
	tip := func(ref string) string {
		out, _ := t.git(ctx, mirror, "rev-parse", "-q", "--verify", ref+"^{commit}")
		return strings.TrimSpace(out)
	}
	branchRef := "refs/heads/" + out.Branch
	sweptRef := "refs/swept/" + task + "/" + n
	add := []string{"worktree", "add", "-q"}
	if len(o.Sparse) > 0 {
		add = append(add, "--no-checkout")
	}
	var at []string // where the worktree starts
	switch {
	case keeping && kr.Head != "":
		if !has(kr.Head) {
			// Its commits are not in the mirror (made again since): the
			// bundle has them, under the ref the sweep named.
			bundle := filepath.Join(swept, n+".bundle")
			if !isFile(bundle) {
				return Added{}, fmt.Errorf("the HEAD the sweep kept of %s (%s) is neither in the mirror nor in a bundle in %s", n, kr.Head, swept)
			}
			if _, err := t.git(ctx, mirror, "fetch", "-q", bundle, "+"+sweptRef+":"+sweptRef); err != nil {
				return Added{}, fmt.Errorf("putting back the commits the sweep kept (%s): %w", bundle, err)
			}
			if tip(sweptRef) != kr.Head {
				return Added{}, fmt.Errorf("the bundle %s does not hold the HEAD the sweep kept (%s)", bundle, kr.Head)
			}
			out.Restored = append(out.Restored, "the commits no remote had, from "+bundle)
		}
		switch {
		case kr.Branch != "" && tip("refs/heads/"+kr.Branch) == kr.Head:
			at = []string{"--", out.Dir, kr.Branch}
			out.Branch = kr.Branch
		case !has(branchRef):
			at = []string{"-b", out.Branch, "--", out.Dir, kr.Head}
		default:
			at = []string{"--detach", "--", out.Dir, kr.Head}
			out.Restored = append(out.Restored, fmt.Sprintf("HEAD at %s, detached, as it was when swept (the branch %s is at %s)", kr.Head, out.Branch, tip(branchRef)))
			out.Branch = ""
		}
	case has(branchRef):
		at = []string{"--", out.Dir, out.Branch}
	default:
		base := o.Base
		if base == "" {
			if base, err = t.defaultBranch(ctx, mirror); err != nil {
				return Added{}, err
			}
		}
		at = []string{"--no-track", "-b", out.Branch, "--", out.Dir, "refs/remotes/origin/" + base}
	}
	if _, err := t.git(ctx, mirror, append(add, at...)...); err != nil {
		return Added{}, err
	}
	out.Made = true
	if len(o.Sparse) > 0 {
		if _, err := t.git(ctx, out.Dir, append([]string{"sparse-checkout", "set", "--cone"}, o.Sparse...)...); err != nil {
			return out, err
		}
		if _, err := t.git(ctx, out.Dir, "checkout", "-q"); err != nil {
			return out, err
		}
	}
	for _, w := range kept.Whole {
		out.Restored = append(out.Restored, fmt.Sprintf("not a worktree when swept, kept whole: %s (tar -xf it where you want it)", filepath.Join(swept, w)))
	}
	if !keeping {
		return out, nil
	}
	if patch := filepath.Join(swept, n+".patch"); isFile(patch) {
		if _, err := t.git(ctx, out.Dir, "apply", "--binary", "--whitespace=nowarn", patch); err != nil {
			return out, fmt.Errorf("putting back the changes the sweep kept (%s, still there): %w", patch, err)
		}
		out.Restored = append(out.Restored, "the uncommitted changes")
	}
	if tarFile := filepath.Join(swept, n+".untracked.tar"); isFile(tarFile) {
		if b, err := exec.CommandContext(ctx, "tar", "-C", out.Dir, "-xf", tarFile).CombinedOutput(); err != nil {
			return out, fmt.Errorf("putting back the untracked files the sweep kept (%s, still there): %v: %s", tarFile, err, strings.TrimSpace(string(b)))
		}
		out.Restored = append(out.Restored, "the untracked files")
	}
	// All of it back: the keeping of this repository is spent.
	for _, ext := range []string{".bundle", ".patch", ".untracked.tar"} {
		if err := os.Remove(filepath.Join(swept, n+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
	}
	// The worktree holds its HEAD now (git's gc keeps every worktree's
	// HEAD), and nothing would forget the ref once the keeping goes.
	if _, err := t.git(ctx, mirror, "update-ref", "-d", sweptRef); err != nil {
		return out, err
	}
	delete(kept.Repos, n)
	if len(kept.Repos) == 0 && len(kept.Whole) == 0 {
		return out, os.RemoveAll(swept)
	}
	return out, writeSwept(swept, kept)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// clone makes the bare mirror: the remote's branches under
// refs/remotes/origin, so that a fetch with --prune never touches a task's
// branch, and no refs/heads but the tasks'. Made beside and renamed into
// place, so that a clone cut off leaves no half mirror.
func (t *Tree) clone(ctx context.Context, remote, mirror string) error {
	tmp := fmt.Sprintf("%s.new-%d", mirror, os.Getpid())
	_ = os.RemoveAll(tmp)
	steps := [][]string{
		{"clone", "-q", "--bare", "--", remote, tmp},
		{"-C", tmp, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		{"-C", tmp, "fetch", "-q", "origin"},
	}
	for _, s := range steps {
		if _, err := t.git(ctx, "", s...); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
	}
	heads, err := t.git(ctx, tmp, "for-each-ref", "--format=delete %(refname)", "refs/heads")
	if err == nil && heads != "" {
		_, err = t.gitIn(ctx, tmp, []byte(heads), "update-ref", "--stdin")
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, mirror)
}

// defaultBranch is the remote's default branch, as the clone found it
// (the mirror's HEAD).
func (t *Tree) defaultBranch(ctx context.Context, mirror string) (string, error) {
	out, err := t.git(ctx, mirror, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return "", fmt.Errorf("the mirror %s names no default branch: name one (--base): %w", mirror, err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "refs/heads/"), nil
}

// isWorktree says whether dir is the top of a git work tree.
func (t *Tree) isWorktree(ctx context.Context, dir string) bool {
	if !isFile(filepath.Join(dir, ".git")) {
		return false
	}
	top, err := t.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	a, _ := filepath.EvalSymlinks(strings.TrimSpace(top))
	b, _ := filepath.EvalSymlinks(dir)
	return a != "" && a == b
}

// A Worktree is one in the tree, as List says.
type Worktree struct {
	Task string `json:"task"`
	Repo string `json:"repo"`
	Dir  string `json:"dir"`
}

// List is the worktrees of the tree's tasks, and what was kept of swept
// ones (Swept: the task ids).
func (t *Tree) List() (wts []Worktree, swept []string, err error) {
	tasks, err := readDirNames(filepath.Join(t.Root, Tasks))
	if err != nil {
		return nil, nil, err
	}
	for _, task := range tasks {
		repos, err := readDirNames(t.TaskDir(task))
		if err != nil {
			return nil, nil, err
		}
		for _, r := range repos {
			wts = append(wts, Worktree{Task: task, Repo: r, Dir: filepath.Join(t.TaskDir(task), r)})
		}
	}
	swept, err = readDirNames(filepath.Join(t.Root, Swept))
	return wts, swept, err
}

func readDirNames(dir string) ([]string, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if e.IsDir() && ValidName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}

// kept is swept.json: when a task's worktrees were swept, and what of
// each was kept.
type kept struct {
	Task  string              `json:"task"`
	At    time.Time           `json:"at"`
	Repos map[string]keptRepo `json:"repos"`
	// Whole are tars of what was in the task's directory and not a
	// worktree of a mirror, kept whole: never put back by Add, only told.
	Whole []string `json:"whole,omitempty"`
}

type keptRepo struct {
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	// Unpushed: commits of HEAD that no remote branch has; in the bundle.
	Unpushed  int      `json:"unpushed,omitempty"`
	Files     []string `json:"files,omitempty"`
	Untracked int      `json:"untracked,omitempty"`
}

func readSwept(dir string) (kept, error) {
	var k kept
	b, err := os.ReadFile(filepath.Join(dir, sweptFile))
	if err != nil {
		return k, err
	}
	return k, json.Unmarshal(b, &k)
}

func writeSwept(dir string, k kept) error {
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, sweptFile+".new")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, sweptFile))
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
