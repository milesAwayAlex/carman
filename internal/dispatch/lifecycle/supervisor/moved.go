package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// What the session the platform moves a task to is given beside the
// hand-over the platform made (ADR 0148, decision 12): what the volume it
// took over holds that the records do not, read here, in its pod, with no
// model. The working tree's state that no commit holds, and a digest of
// what the session before said last, from its conversation's file by the
// seam's reader (harness.LastSaid), whichever harness wrote it. It is
// written to the volume beside the hand-over (handovers/N-FROM.made.md),
// once: a first turn tried again is given the same.

// Bounds of what is read: the digest's texts and their size, the
// repositories looked at and how deep, the lines of each, and the time a
// git command may take.
const (
	digestTexts   = 5
	digestTextMax = 2000
	treeRepos     = 6
	treeDepth     = 3
	treeLines     = 40
	lineMax       = 200
	treeMax       = 16 << 10
	gitTime       = 10 * time.Second
	treeTime      = 30 * time.Second
)

// madeFile is where what a move's next session found on its volume is
// written, beside the hand-over's own file.
func madeFile(dir string, i int, from string) string {
	return strings.TrimSuffix(handoverFile(dir, i, from), ".md") + ".made.md"
}

// madeWords is what the session that took a moved task over is given of
// its volume: read once and kept on the volume, or "" for a hand-over
// that is not a move.
func madeWords(ctx context.Context, dir string, t runner.Task, h records.Handover) string {
	if h.Why != records.ByMove {
		return ""
	}
	i := slices.IndexFunc(t.Handovers, func(x records.Handover) bool { return x.From == h.From && x.At.Equal(h.At) })
	p := madeFile(dir, max(i, 0), h.From)
	if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
		return string(b)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "What the platform found on the volume for this hand-over (read by this session's pod, with no model):\n\n")
	if h.Volume == "" && h.FromCopy == "" {
		b.WriteString("Nothing: the volume of the session before did not pass to this session, so its working tree and its conversation are not here.\n")
	} else {
		b.WriteString(treeWords(ctx, filepath.Join(dir, "work")))
		b.WriteString("\n")
		w, spoke := digestWords(dir, h.From)
		b.WriteString(w)
		if !spoke {
			// Moved before it said anything (its provider refused at once):
			// the last session before it that did.
			for j := slices.Index(t.Sessions, h.From) - 1; j >= 0; j-- {
				if w, spoke := digestWords(dir, t.Sessions[j]); spoke {
					fmt.Fprintf(&b, "\nThe last session of the task before it that said anything, %s, on this volume:\n%s", t.Sessions[j], w)
					break
				}
			}
		}
	}
	out := b.String()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err == nil {
		_ = os.WriteFile(p, []byte(out), 0o640)
	}
	return out
}

// digestWords is the digest of what session said last, from its
// conversation's file on this volume.
func digestWords(dir, session string) (string, bool) {
	rel := transcriptOf(dir, session)
	if rel == "" {
		return fmt.Sprintf("What session %s said last: its conversation's file is not on this volume.\n", session), false
	}
	file := filepath.Join(dir, rel)
	said, err := harness.LastSaid(file, digestTexts, digestTextMax)
	switch {
	case errors.Is(err, harness.ErrCompressed):
		return fmt.Sprintf("What session %s said last: its conversation, /session/%s, is compressed by its harness and was not read; zstd -dc reads it.\n", session, filepath.ToSlash(rel)), true
	case err != nil:
		return fmt.Sprintf("What session %s said last: its conversation, /session/%s, was not read: %v\n", session, filepath.ToSlash(rel), err), true
	}
	var b strings.Builder
	if len(said) == 0 {
		fmt.Fprintf(&b, "What session %s said last: nothing; its conversation, /session/%s, holds no text of its assistant.\n", session, filepath.ToSlash(rel))
	} else {
		fmt.Fprintf(&b, "What session %s said last: the last %d texts of its conversation (/session/%s), oldest first, each cut in the middle where long; its tool calls and their results are in the file:\n",
			session, len(said), filepath.ToSlash(rel))
		for i, s := range said {
			fmt.Fprintf(&b, "\n--- %d ---\n%s\n", i+1, s.Text)
		}
		b.WriteString("--- end ---\n")
	}
	// What it was asked last: for a session whose turns failed, the prompt
	// no turn acted on (a message to it, the end of a child).
	if asked, err := harness.LastAsked(file, digestTextMax); err == nil && asked.Text != "" {
		fmt.Fprintf(&b, "\nWhat session %s was asked last (the prompt of its last turn, which may not have been acted on):\n\n%s\n--- end ---\n", session, asked.Text)
	}
	return b.String(), len(said) > 0
}

// treeWords says what the working tree holds that no commit does: in each
// git repository under work (a few levels down; not inside one), the
// changes and untracked files git status names, the stashes, and the
// commits on branches no remote has; and the entries of work that are in
// no repository.
func treeWords(ctx context.Context, work string) string {
	// One deadline for the whole read: the session's first turn waits on it.
	ctx, cancel := context.WithTimeout(ctx, treeTime)
	defer cancel()
	repos, loose := findRepos(work)
	var b strings.Builder
	if len(repos) == 0 && len(loose) == 0 {
		return "The working tree (/session/work): empty.\n"
	}
	b.WriteString("The working tree (/session/work), what no commit holds:\n")
	for i, r := range repos {
		rel, _ := filepath.Rel(work, r)
		name := "/session/work/" + filepath.ToSlash(rel)
		if rel == "." {
			name = "/session/work"
		}
		if i == treeRepos || ctx.Err() != nil || b.Len() > treeMax {
			fmt.Fprintf(&b, "- and %d repositories more, not looked at\n", len(repos)-i)
			break
		}
		fmt.Fprintf(&b, "- %s: %s\n", name, repoWords(ctx, r))
	}
	if len(loose) > 0 {
		shown := clipAll(loose[:min(len(loose), treeLines)])
		fmt.Fprintf(&b, "- in no repository: %s", strings.Join(shown, ", "))
		if len(loose) > len(shown) {
			fmt.Fprintf(&b, " and %d more", len(loose)-len(shown))
		}
		b.WriteString("\n")
	}
	out := b.String()
	if len(out) > treeMax {
		out = clip(out, treeMax) + "\n[... cut here: more than the hand-over carries ...]\n"
	}
	return out
}

// clip cuts a line to n bytes at most, whole runes.
func clip(line string, n int) string {
	if len(line) <= n {
		return line
	}
	for n > 0 && !utf8.RuneStart(line[n]) {
		n--
	}
	return line[:n] + "..."
}

func clipAll(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = clip(l, lineMax)
	}
	return out
}

// findRepos are the git repositories under work, its own first, a
// repository's own subdirectories not looked in (a submodule is its
// repository's to say), at most treeDepth levels down; and the entries of
// work itself that are in none.
func findRepos(work string) (repos, loose []string) {
	if isRepo(work) {
		return []string{work}, nil
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		return nil, nil
	}
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		if isRepo(dir) {
			repos = append(repos, dir)
			return true
		}
		if depth >= treeDepth {
			return false
		}
		found := false
		subs, _ := os.ReadDir(dir)
		for _, e := range subs {
			if e.IsDir() && e.Type()&fs.ModeSymlink == 0 && e.Name() != "node_modules" && e.Name() != ".git" {
				found = walk(filepath.Join(dir, e.Name()), depth+1) || found
			}
		}
		return found
	}
	for _, e := range entries {
		p := filepath.Join(work, e.Name())
		if e.IsDir() && e.Type()&fs.ModeSymlink == 0 && walk(p, 1) {
			continue
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		loose = append(loose, name)
	}
	return repos, loose
}

// isRepo says a directory is a repository's top (its .git a directory,
// or a worktree's file).
func isRepo(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// repoWords is what one repository holds that no remote has, in a line or
// a few: git run with nothing of its configuration that runs a program
// (no hooks, no fsmonitor) and no lock taken, bounded in time and lines.
func repoWords(ctx context.Context, repo string) string {
	if key, err := runsAProgram(ctx, repo); err != nil {
		return "git could not read its configuration: " + clip(err.Error(), lineMax)
	} else if key != "" {
		return fmt.Sprintf("not read: its own configuration sets %s, which could make git run a program; look at it yourself", clip(key, lineMax))
	}
	status, err := git(ctx, repo, "status", "--porcelain=v1", "--branch", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil {
		return "git could not read it: " + err.Error()
	}
	lines := strings.Split(strings.TrimRight(status, "\n"), "\n")
	branch := clip(strings.TrimPrefix(lines[0], "## "), lineMax)
	changes := clipAll(lines[1:])
	if len(changes) == 1 && changes[0] == "" {
		changes = nil
	}
	var parts []string
	parts = append(parts, "on "+branch)
	if len(changes) == 0 {
		parts = append(parts, "no changes or untracked files")
	} else {
		shown := changes[:min(len(changes), treeLines)]
		more := ""
		if len(changes) > len(shown) {
			more = fmt.Sprintf("\n    and %d more", len(changes)-len(shown))
		}
		parts = append(parts, fmt.Sprintf("%d changed or untracked (git status --short):\n    %s%s", len(changes), strings.Join(shown, "\n    "), more))
	}
	if st, err := git(ctx, repo, "stash", "list"); err == nil && strings.TrimSpace(st) != "" {
		parts = append(parts, fmt.Sprintf("%d stashed", len(strings.Split(strings.TrimSpace(st), "\n"))))
	}
	if lg, err := git(ctx, repo, "log", "HEAD", "--branches", "--not", "--remotes", "--oneline", "--no-decorate", "-n", fmt.Sprint(treeLines+1)); err == nil && strings.TrimSpace(lg) != "" {
		commits := clipAll(strings.Split(strings.TrimSpace(lg), "\n"))
		more := ""
		if len(commits) > treeLines {
			commits, more = commits[:treeLines], "\n    and more"
		}
		parts = append(parts, fmt.Sprintf("commits on its branches no remote has:\n    %s%s", strings.Join(commits, "\n    "), more))
	}
	return strings.Join(parts, "; ")
}

// programKey is a key of a repository's own configuration under which
// git may run a program, on the commands read here or on any other: a
// filter (status runs a clean filter), gpg (log may check a signature),
// a diff or merge driver, an include (which brings keys from elsewhere),
// and any key that names a program, a command, a helper, an editor or a
// pager. A repository whose configuration has one is not read.
var programKey = regexp.MustCompile(`^(filter|gpg|diff|merge|include|includeif|credential|uploadpack|receive|sequence|submodule)\.|\.(program|command|cmd|helper|textconv|clean|smudge|process|sshcommand|fsmonitor|editor|pager|askpass|external|hookspath|alternaterefscommand|driver)$`)

// runsAProgram is the first key of a repository's own configuration (its
// local and worktree files, with what they include) that could make git
// run a program, "" for none. Reading the configuration runs nothing.
func runsAProgram(ctx context.Context, repo string) (string, error) {
	out, err := gitBare(ctx, repo, "config", "--list", "--includes", "--name-only", "--show-scope")
	if err != nil {
		if strings.TrimSpace(out) == "" && strings.Contains(err.Error(), "exit status 1") {
			return "", nil // no configuration at all
		}
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		scope, key, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || scope == "command" {
			continue
		}
		if programKey.MatchString(strings.ToLower(key)) {
			return key, nil
		}
	}
	return "", nil
}

// git runs git in a repository the session before left, as this
// session's user, once its own configuration has been read and holds no
// key that runs a program (runsAProgram): what it could run besides is
// set off on the command line, which outranks it; the user's and the
// system's configuration and attributes are not read; and git is given an
// environment of its own, not the pod's (its tokens).
func git(ctx context.Context, repo string, args ...string) (string, error) {
	base := []string{"--no-pager", "--no-optional-locks",
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false",
		"-c", "credential.helper=", "-c", "core.pager=cat", "-c", "log.showSignature=false",
		"-c", "gpg.program=/bin/false", "-c", "status.submoduleSummary=false", "-c", "core.attributesFile=/dev/null"}
	return gitBare(ctx, repo, append(base, args...)...)
}

// gitBare runs git in repo with its own small environment, bounded in
// time: at the deadline its whole process group is killed, and its output
// is not waited for past a moment, so that nothing it started holds the
// pod's start.
func gitBare(ctx context.Context, repo string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "-c", "safe.directory=*"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{w: &out, n: 256 << 10}, &limited{w: &errb, n: 4 << 10}
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return out.String(), fmt.Errorf("%w: %s", err, msg)
		}
		return out.String(), err
	}
	return out.String(), nil
}

// limited keeps at most n bytes of what is written to it, and takes the
// rest without keeping it.
type limited struct {
	w *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
