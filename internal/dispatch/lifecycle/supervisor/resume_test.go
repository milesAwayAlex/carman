package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// R6 (ADR new-session-resume): a session whose task was reopened is told
// so at its pod's first turn, with where its storage came back from, and
// the turn's report says it was told; a forgotten one starts a new
// conversation with its task and is told nothing was kept.
func TestR6_TheFirstTurnIsToldHowTheSessionWasResumed(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.reply.Resumed = &records.Resumed{At: time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC), By: "agent/director", Why: "a message for session 0123abcd",
		Was: records.Done, First: "merged #12", From: records.TierCold}
	d.send(message.Message{ID: "m1", From: "agent/director", Body: "the fix broke the build"})
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || !turns[0].Resume {
		t.Fatalf("turns = %+v", turns)
	}
	for _, w := range []string{"This session is resumed", "had finished (done: merged #12)", "reopened by agent/director", "dispatcher task finish t1",
		"restored whole from its cold copy", "the fix broke the build"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("the first turn is not told %q: %s", w, turns[0].Prompt)
		}
	}
	var told bool
	for _, r := range d.reports {
		told = told || (r.Kind == runner.KindTurn && r.Resumed)
	}
	if !told {
		t.Errorf("no turn's report says it was told: %+v", d.reports)
	}

	s, d, h = newSupervisor(t, runner.Woken)
	d.reply.Resumed = &records.Resumed{By: "owner", Was: records.Done, From: records.TierForgotten,
		Archive: &records.Copy{Forgotten: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}}
	d.send(message.Message{ID: "m2", From: "owner", Body: "what did you do here?"})
	wait(t, run(t, s), 5*time.Second)
	turns = h.all()
	if len(turns) != 1 || turns[0].Resume {
		t.Fatalf("a forgotten session's turns = %+v", turns)
	}
	for _, w := range []string{"Nothing of it was kept", "forgotten from the store on 2027-03-01", "Change the thing.", "what did you do here?"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("a forgotten session's first turn is not told %q: %s", w, turns[0].Prompt)
		}
	}
}

// R6: what the archive's reduce keeps (deploy/agent/session-tier) is put
// back by the session's pod: each repository cloned again from its bundle
// on the branch it was on, its changes and untracked files and remotes
// back; one with no commits from its staged changes; and the session is
// told what the archive dropped (repositories all pushed, ignored files).
// Done again, it leaves what it put back.
func TestR6_AnArchiveIsPutBack(t *testing.T) {
	for _, c := range []string{"git", "python3", "tar"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("no %s", c)
		}
	}
	tmp := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=a",
			"GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, s string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(p), 0o750)
		if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "a")
	t.Setenv("GIT_AUTHOR_EMAIL", "a@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "a")
	t.Setenv("GIT_COMMITTER_EMAIL", "a@example.invalid")

	// The session's volume, as the cold copy holds it.
	whole := filepath.Join(tmp, "scratch", "whole")
	remote := filepath.Join(tmp, "remote.git")
	git(tmp, "init", "-q", "--bare", remote)
	write(filepath.Join(whole, "projects", "-session-work", sid+".jsonl"), "{}\n")
	mk := func(name string) string {
		dir := filepath.Join(whole, "work", name)
		git(tmp, "init", "-q", "-b", "main", dir)
		write(filepath.Join(dir, "README"), name+"\n")
		git(dir, "add", "README")
		git(dir, "commit", "-q", "-m", name)
		git(dir, "remote", "add", "origin", remote)
		git(dir, "push", "-q", "origin", "main:"+name)
		git(dir, "fetch", "-q", "origin")
		return dir
	}
	pushed := mk("pushed")
	write(filepath.Join(pushed, ".gitignore"), ".env\n")
	git(pushed, "add", ".gitignore")
	git(pushed, "commit", "-q", "-m", "ignore")
	git(pushed, "push", "-q", "origin", "main:pushed")
	git(pushed, "fetch", "-q", "origin")
	write(filepath.Join(pushed, ".env"), "TOKEN=secret\n")
	ahead := mk("ahead")
	git(ahead, "checkout", "-q", "-b", "feature")
	write(filepath.Join(ahead, "README"), "ahead\nmore\n")
	git(ahead, "commit", "-q", "-am", "not pushed")
	write(filepath.Join(ahead, "README"), "ahead\nmore\nand a change\n")
	write(filepath.Join(ahead, "notes", "new.txt"), "untracked\n")
	git(ahead, "remote", "add", "tok", "https://user:ghp_SECRET@example.invalid/x.git?token=abc")
	git(ahead, "stash", "-q", "--keep-index")
	write(filepath.Join(ahead, "README"), "ahead\nmore\nand a change\n")
	// All pushed, to a remote whose address holds a credential.
	tok := filepath.Join(whole, "work", "tok")
	git(tmp, "init", "-q", "-b", "main", tok)
	write(filepath.Join(tok, "README"), "tok\n")
	git(tok, "add", "README")
	git(tok, "commit", "-q", "-m", "tok")
	git(tok, "remote", "add", "origin", "https://user:ghp_SECRET@example.invalid/tok.git")
	git(tok, "update-ref", "refs/remotes/origin/main", "HEAD")
	// A clone kept where another repository ignores it, with a commit on
	// no remote.
	outer := mk("outer")
	write(filepath.Join(outer, ".gitignore"), "inner/\n")
	git(outer, "add", ".gitignore")
	git(outer, "commit", "-q", "-m", "ignore inner")
	inner := filepath.Join(outer, "inner")
	git(tmp, "init", "-q", "-b", "main", inner)
	write(filepath.Join(inner, "x.txt"), "inner\n")
	git(inner, "add", "x.txt")
	git(inner, "commit", "-q", "-m", "inner's own")
	fresh := filepath.Join(whole, "work", "fresh")
	git(tmp, "init", "-q", "-b", "main", fresh)
	write(filepath.Join(fresh, "a.txt"), "staged\n")
	git(fresh, "add", "a.txt")
	write(filepath.Join(whole, "work", "report.md"), "my report\n")

	// The archive's reduce, as its pod runs it.
	_, here, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "deploy", "agent", "session-tier")
	cmd := exec.Command("sh", script, "archive-reduce")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SESSION_SCRATCH=" + filepath.Join(tmp, "scratch")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archive-reduce: %v: %s", err, out)
	}
	dir := filepath.Join(tmp, "scratch", "archive") // as restored onto the session's new volume

	var logged []string
	words := putBack(context.Background(), dir, func(f string, a ...any) { logged = append(logged, f) })
	if len(logged) > 0 {
		t.Fatalf("put back with errors: %v\n%s", logged, words)
	}
	a := filepath.Join(dir, "work", "ahead")
	if got := git(a, "symbolic-ref", "--short", "HEAD"); got != "feature" {
		t.Errorf("ahead is on %q, want feature", got)
	}
	if got := git(a, "log", "-1", "--format=%s"); got != "not pushed" {
		t.Errorf("ahead's last commit %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(a, "README")); string(b) != "ahead\nmore\nand a change\n" {
		t.Errorf("ahead's change is not back: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(a, "notes", "new.txt")); string(b) != "untracked\n" {
		t.Errorf("ahead's untracked file is not back: %q", b)
	}
	if got := git(a, "remote", "get-url", "origin"); got != remote {
		t.Errorf("ahead's remote %q", got)
	}
	if got := git(a, "stash", "list"); !strings.Contains(got, "stash@{0}") {
		t.Errorf("ahead's stash is not back: %q", got)
	}
	if got := git(filepath.Join(dir, "work", "fresh"), "diff", "--cached", "--name-only"); got != "a.txt" {
		t.Errorf("a repository with no commits: staged %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ArchiveDir, "work", "ahead", "repo.bundle")); err != nil {
		t.Errorf("the archive's own files are not kept aside: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "pushed")); err == nil {
		t.Error("a repository all pushed came back from nowhere")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "work", "report.md")); string(b) != "my report\n" {
		t.Errorf("a file in no repository: %q", b)
	}
	if got := git(filepath.Join(dir, "work", "outer"), "log", "-1", "--format=%s"); got != "ignore inner" {
		t.Errorf("outer's last commit %q", got)
	}
	if got := git(filepath.Join(dir, "work", "outer", "inner"), "log", "-1", "--format=%s"); got != "inner's own" {
		t.Errorf("a repository the outer ignores: its last commit %q", got)
	}
	if got := git(filepath.Join(dir, "work", "outer"), "status", "--porcelain"); got != "" {
		t.Errorf("outer is not clean with inner back: %q", got)
	}
	if got := git(a, "remote", "get-url", "tok"); got != "https://example.invalid/x.git" {
		t.Errorf("ahead's remote with a credential: %q", got)
	}
	if strings.Contains(words, "ghp_SECRET") {
		t.Errorf("the session is told a credential:\n%s", words)
	}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "ghp_SECRET") || strings.Contains(string(b), "token=abc") {
				t.Errorf("the archive keeps a credential in %s", p)
			}
		}
		return nil
	})
	for _, w := range []string{"Put back", "work/ahead", "work/fresh", "Dropped by the archive", "work/pushed (from " + remote + ", at main",
		"work/tok (from https://example.invalid/tok.git, at main", "work/outer/inner (commits)",
		"1 paths the repositories ignore", "outside /session"} {
		if !strings.Contains(words, w) {
			t.Errorf("the session is not told %q:\n%s", w, words)
		}
	}
	// Again (a pod that started after one cut off): nothing changes.
	again := putBack(context.Background(), dir, func(f string, a ...any) { logged = append(logged, f) })
	if len(logged) > 0 || !strings.Contains(again, "work/ahead") || git(a, "log", "-1", "--format=%s") != "not pushed" {
		t.Fatalf("put back again: %v\n%s", logged, again)
	}
}

// R6, the review of new-session-resume: a remote's credentials are not put
// back nor told, from an archive made before the reduce scrubbed them.
func TestR6_ARemotesCredentialsAreScrubbed(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:ghp_SECRET@example.invalid/x.git?token=abc#f": "https://example.invalid/x.git",
		"https://example.invalid/x.git":                             "https://example.invalid/x.git",
		"git@example.invalid:x/y.git":                               "git@example.invalid:x/y.git",
		"ssh://git@example.invalid/x.git":                           "ssh://example.invalid/x.git",
		"file:///srv/x.git":                                         "file:///srv/x.git",
		"/srv/x.git":                                                "/srv/x.git",
		"https://u:p@[bad/x":                                        "https://(an address that could not be read)",
	} {
		if got := scrubURL(in); got != want {
			t.Errorf("scrubURL(%q) = %q, want %q", in, got, want)
		}
	}
}
