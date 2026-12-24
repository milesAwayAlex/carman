package supervisor

import (
	"context"
	"errors"
	"io"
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

// R6 (ADR 0101): a session resumed for a follow-up is told so at
// its pod's first turn: its task stays finished, who asked, what the
// follow-up may spend, where its storage came back from, and where the
// task's transcripts are and how to search them; the turn's report says it
// was told. A forgotten one starts a new conversation with its task and is
// told nothing was kept.
func TestR6_TheFirstTurnIsToldHowTheSessionWasResumed(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.reply.Task.Agent, d.reply.Task.Sessions = "builder", []string{sid}
	d.reply.Resumed = &records.Resumed{At: time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC), By: "agent/director",
		Was: records.Done, First: "merged #12", Budget: 5_000_000, From: records.TierCold}
	d.send(message.Message{ID: "m1", From: "agent/director", Body: "the fix broke the build"})
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || !turns[0].Resume {
		t.Fatalf("turns = %+v", turns)
	}
	for _, w := range []string{"resumed for a follow-up, asked by agent/director at 2026-12-06T04:00:00Z", "finished (done: merged #12) and stays finished",
		"Do not finish, reopen or hand over the task", "--agent builder --follows t1", "may spend 5000000 weighted tokens",
		"restored whole from its cold copy", "session 1 (" + sid + ", this one): conversation /session/projects/-session-work/" + sid + ".jsonl",
		"grep -l 'WORDS' /session/projects/*/*.jsonl", "the fix broke the build"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("the first turn is not told %q: %s", w, turns[0].Prompt)
		}
	}
	if strings.Contains(turns[0].Prompt, "dispatcher task finish t1") {
		t.Errorf("a follow-up is told to finish its task: %s", turns[0].Prompt)
	}
	var told bool
	for _, r := range d.reports {
		told = told || (r.Kind == runner.KindTurn && r.Resumed)
	}
	if !told {
		t.Errorf("no turn's report says it was told: %+v", d.reports)
	}

	s, d, h = newSupervisor(t, runner.Woken)
	d.reply.Task.State, d.reply.Task.Result = records.Done, &records.Result{First: "merged #12"}
	d.reply.Task.Budget, d.reply.Task.Deadline = 4_000_000, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d.reply.Resumed = &records.Resumed{By: "owner", Was: records.Done, From: records.TierForgotten,
		Archive: &records.Copy{Forgotten: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}}
	d.send(message.Message{ID: "m2", From: "owner", Body: "what did you do here?"})
	wait(t, run(t, s), 5*time.Second)
	turns = h.all()
	if len(turns) != 1 || turns[0].Resume {
		t.Fatalf("a forgotten session's turns = %+v", turns)
	}
	for _, w := range []string{"Nothing of it was kept", "forgotten from the store on 2027-03-01", "Change the thing.", "Result: done: merged #12", "what did you do here?"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("a forgotten session's first turn is not told %q: %s", w, turns[0].Prompt)
		}
	}
	// Review of the lifecycle, L1: its task's record, not its brief again.
	for _, w := range []string{"given a task by the dispatcher", "You must end your task", "dispatcher task finish t1", "Budget: 4000000", "Deadline: 2026-01-01"} {
		if strings.Contains(turns[0].Prompt, w) {
			t.Errorf("a forgotten session's follow-up is told %q, as if given its task again: %s", w, turns[0].Prompt)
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
	// A predecessor's transcript, last turn and hand-over, on the volume
	// this session took over (ADR 0101).
	const pred = "0123abcd-0000-4000-8000-0000000000a0"
	write(filepath.Join(whole, "projects", "-session-work", pred+".jsonl"), "{\"said\":\"the predecessor\"}\n")
	write(filepath.Join(whole, TurnsDir, pred+".jsonl"), "{}\n")
	write(filepath.Join(whole, TurnsDir, sid+".jsonl"), "{}\n")
	write(filepath.Join(whole, HandoversDir, "1-"+pred+".md"), "Done: half.\n")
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
	// A Codex home (slice B3b): its conversation and mark kept, its
	// sign-in not, and no repository made of it; a project's own .codex
	// (no conversations, no mark, no sign-in) is files in no repository.
	const codexConv = "01a2784f-413c-7e72-8d58-2623d407f099"
	write(filepath.Join(whole, "codex", "sessions", "2026", "12", "15", "rollout-2026-12-15T06-06-29-"+codexConv+".jsonl"), "{}\n")
	write(filepath.Join(whole, "codex", "carman-session-"+sid), codexConv+"\n")
	write(filepath.Join(whole, "codex", "auth.json"), "{}\n")
	write(filepath.Join(whole, "work", "proj", ".codex", "config.toml"), "model = \"x\"\n")

	// A promisor keeps a historical blob the session has never read.
	seed := filepath.Join(tmp, "seed")
	git(tmp, "init", "-q", "-b", "main", seed)
	write(filepath.Join(seed, "file"), "historical\n")
	git(seed, "add", "file")
	git(seed, "commit", "-qm", "old")
	old := git(seed, "rev-parse", "HEAD:file")
	write(filepath.Join(seed, "file"), "base\n")
	git(seed, "commit", "-qam", "base")
	base := git(seed, "rev-parse", "HEAD")
	server := filepath.Join(tmp, "server.git")
	git(tmp, "clone", "-q", "--bare", seed, server)
	git(server, "config", "uploadpack.allowFilter", "true")
	clone := func(name string) string {
		r := filepath.Join(whole, "work", name)
		git(tmp, "clone", "-q", "-o", "upstream", "--filter=blob:none", "file://"+server, r)
		if !strings.Contains(git(r, "rev-list", "--objects", "--missing=print", "--all"), "?"+old) {
			t.Fatal("clone is not missing the historical blob")
		}
		return r
	}
	partial := clone("partial")
	git(partial, "switch", "-qc", "topic")
	write(filepath.Join(partial, "local"), "first\n")
	git(partial, "add", "local")
	git(partial, "commit", "-qm", "first")
	write(filepath.Join(partial, "local"), "second\n")
	git(partial, "commit", "-qam", "second")
	write(filepath.Join(partial, "file"), "stashed\n")
	git(partial, "stash", "-q")
	write(filepath.Join(partial, "file"), "changed\n")
	write(filepath.Join(partial, "notes"), "untracked\n")
	tip, stash := git(partial, "rev-parse", "HEAD"), git(partial, "rev-parse", "refs/stash")
	edits := clone("edits")
	write(filepath.Join(edits, "file"), "edited\n")
	detached := clone("detached-partial")
	git(detached, "switch", "-q", "--detach")
	write(filepath.Join(detached, "file"), "detached\n")
	git(detached, "commit", "-qam", "detached")
	detachedTip := git(detached, "rev-parse", "HEAD")

	// Refs that reach blobs the clone never fetched, on no tracking ref:
	// a release tag on no branch, which a clone brings, and a branch of
	// another's the session built on, then deleted upstream.
	theirs := func(ref string) string {
		t.Helper()
		git(seed, "switch", "-q", "--detach", "main")
		for _, n := range []string{"first", "second"} {
			write(filepath.Join(seed, "theirs"), ref+" "+n+"\n")
			git(seed, "add", "theirs")
			git(seed, "commit", "-qm", n)
		}
		git(seed, "push", "-q", server, "HEAD:"+ref)
		return git(seed, "rev-parse", "HEAD~:theirs")
	}
	theirs("refs/heads/theirs")
	tagBlob := theirs("refs/tags/v1")
	git(seed, "switch", "-q", "main")
	released := clone("released")
	git(released, "switch", "-q", "theirs")
	write(filepath.Join(released, "own"), "own\n")
	git(released, "add", "own")
	git(released, "commit", "-qm", "own")
	write(filepath.Join(released, "file"), "changed\n")
	git(server, "update-ref", "-d", "refs/heads/theirs")
	git(released, "fetch", "-q", "--prune")
	releasedRefs := git(released, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags")
	releasedObjects := git(released, "rev-list", "--objects", "--missing=print", "--all", "HEAD", "--not", "--remotes")
	if !strings.Contains(releasedObjects, "?"+tagBlob) || strings.Count(releasedObjects, "?") != 3 {
		t.Fatalf("the clone is not missing the tag's two blobs and the deleted branch's first: %s", releasedObjects)
	}

	// No remote is available to reduce. Advance it before wake, so
	// restoring the edits on today's default branch would be wrong.
	if err := os.Rename(server, server+".away"); err != nil {
		t.Fatal(err)
	}
	// The archive's reduce, as its pod runs it.
	_, here, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "deploy", "agent", "session-tier")
	cmd := exec.Command("sh", script, "archive-reduce")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SESSION_SCRATCH=" + filepath.Join(tmp, "scratch")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archive-reduce: %v: %s", err, out)
	}
	dir := filepath.Join(tmp, "scratch", "archive") // as restored onto the session's new volume

	// A remote can drop the prerequisite after the archive is made.
	// Give this wake a server without it. The session starts with a
	// diagnosis and all the archive files for recovery or another try.
	git(tmp, "init", "-q", "--bare", server)
	git(server, "config", "uploadpack.allowFilter", "true")
	for _, c := range []struct{ name, why, diagnostic string }{
		{"partial", "commits changes untracked stash", "prerequisites"},
		{"edits", "changes", "promisor may no longer serve the saved history"},
	} {
		lost := t.TempDir()
		rel := "work/" + c.name
		write(filepath.Join(lost, "kept.tsv"), rel+"\t"+c.why+"\n")
		src := filepath.Join(dir, rel)
		if err := os.CopyFS(filepath.Join(lost, rel), os.DirFS(src)); err != nil {
			t.Fatal(err)
		}
		warning := putBack(context.Background(), lost, t.Logf)
		if !strings.Contains(warning, "Not put back: "+rel) || !strings.Contains(warning, c.diagnostic) ||
			!strings.Contains(warning, "/session/.archive/"+rel) {
			t.Fatalf("missing base not explained: %s", warning)
		}
		files, err := os.ReadDir(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if before := readFile(filepath.Join(src, f.Name())); before == "" || before != readFile(filepath.Join(lost, ArchiveDir, rel, f.Name())) {
				t.Errorf("failed wake did not preserve %s/%s", rel, f.Name())
			}
		}
	}
	if err := os.Rename(server, server+".empty"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(server+".away", server); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(seed, "file"), "advanced\n")
	git(seed, "commit", "-qam", "advanced")
	git(seed, "push", "-q", server, "main")
	if exists(filepath.Join(dir, "work", "edits", "repo.bundle")) || !exists(filepath.Join(dir, "work", "partial", "repo.bundle")) {
		t.Fatal("only the partial clone with local objects needs a bundle")
	}

	var logged []string
	words := putBack(context.Background(), dir, func(f string, a ...any) { logged = append(logged, f) })
	if len(logged) > 0 {
		t.Fatalf("put back with errors: %v\n%s", logged, words)
	}
	partial = filepath.Join(dir, "work", "partial")
	if git(partial, "symbolic-ref", "--short", "HEAD") != "topic" || git(partial, "rev-parse", "HEAD") != tip ||
		git(partial, "rev-parse", "main") != base || git(partial, "rev-parse", "stash@{0}") != stash ||
		readFile(filepath.Join(partial, "file")) != "changed\n" || readFile(filepath.Join(partial, "notes")) != "untracked\n" {
		t.Fatalf("partial clone lost local work: %s", words)
	}
	if git(partial, "config", "--bool", "remote.upstream.promisor") != "true" ||
		git(partial, "config", "remote.upstream.partialclonefilter") != "blob:none" ||
		!strings.Contains(git(partial, "rev-list", "--objects", "--missing=print", "--all"), "?"+old) ||
		git(partial, "show", old) != "historical" {
		t.Fatal("restored clone does not fetch the historical blob on demand")
	}
	edits = filepath.Join(dir, "work", "edits")
	if git(edits, "rev-parse", "HEAD") != base || readFile(filepath.Join(edits, "file")) != "edited\n" ||
		git(edits, "diff", "--name-only") != "file" {
		t.Fatal("partial clone without local commits lost its base or unstaged change")
	}
	if git(filepath.Join(dir, "work", "detached-partial"), "rev-parse", "HEAD") != detachedTip {
		t.Fatal("partial clone lost its detached commit")
	}
	// The refs git refused to bundle: each where it was, on the same
	// objects, the same ones absent, and one fetched when asked for.
	if !strings.Contains(readFile(filepath.Join(dir, "kept.tsv")), "work/released\tcommits changes (3 objects never fetched") {
		t.Errorf("released was not bundled without its absent objects: %s", readFile(filepath.Join(dir, "kept.tsv")))
	}
	released = filepath.Join(dir, "work", "released")
	if got := git(released, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags"); got != releasedRefs {
		t.Errorf("released's refs: %s, want %s", got, releasedRefs)
	}
	if got := git(released, "rev-list", "--objects", "--missing=print", "--all", "HEAD", "--not", "--remotes"); got != releasedObjects {
		t.Errorf("released's objects: %s, want %s", got, releasedObjects)
	}
	if git(released, "symbolic-ref", "--short", "HEAD") != "theirs" || readFile(filepath.Join(released, "own")) != "own\n" ||
		readFile(filepath.Join(released, "theirs")) != "refs/heads/theirs second\n" || git(released, "diff", "--name-only") != "file" {
		t.Error("released's checkout is not back")
	}
	if got := git(released, "show", "v1~:theirs"); got != "refs/tags/v1 first" {
		t.Errorf("the tag's absent blob, asked for: %q", got)
	}
	// It is a repository git can go on keeping.
	git(released, "gc", "-q", "--prune=now")
	git(released, "fsck", "--connectivity-only")
	if git(released, "show", "HEAD:own") != "own" {
		t.Error("gc lost the session's own commit")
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
	if _, err := os.Stat(filepath.Join(dir, "codex", "carman-session-"+sid)); err != nil {
		t.Errorf("Codex's session mark: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "codex", "auth.json")); err == nil {
		t.Error("Codex's sign-in was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "codex", ".git")); err == nil {
		t.Error("Codex's home was made a repository")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "work", "proj", ".codex", "config.toml")); string(b) != "model = \"x\"\n" {
		t.Errorf("a project's own .codex: %q", b)
	}
	if !strings.Contains(words, "Of Codex's home, its conversations and the sessions' marks were kept, as they were: codex;") || strings.Contains(words, "codex (Codex's") {
		t.Errorf("the session is told of Codex's home: %s", words)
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
	// The task's history is all there, and the session is told where.
	for _, f := range []string{"projects/-session-work/" + pred + ".jsonl", "projects/-session-work/" + sid + ".jsonl",
		TurnsDir + "/" + pred + ".jsonl", TurnsDir + "/" + sid + ".jsonl", HandoversDir + "/1-" + pred + ".md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("the archive did not keep %s: %v", f, err)
		}
	}
	hist := historyWords(dir, runner.Task{ID: "t1", Sessions: []string{pred, sid}, Handovers: []records.Handover{{From: pred, To: sid}}}, sid)
	for _, w := range []string{"conversation /session/projects/-session-work/" + pred + ".jsonl; last turn's stream /session/turns/" + pred + ".jsonl",
		"hand-over 1, from session " + pred + ": /session/handovers/1-" + pred + ".md"} {
		if !strings.Contains(hist, w) {
			t.Errorf("after the archive the session is not told %q:\n%s", w, hist)
		}
	}
	// Again (a pod that started after one cut off): nothing changes.
	again := putBack(context.Background(), dir, func(f string, a ...any) { logged = append(logged, f) })
	if len(logged) > 0 || !strings.Contains(again, "work/ahead") || git(a, "log", "-1", "--format=%s") != "not pushed" {
		t.Fatalf("put back again: %v\n%s", logged, again)
	}
}

// R6, the review of 0100: a remote's credentials are not put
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

// R6 (ADR 0101): a session that takes a task over is told, at its
// first turn, the path of every predecessor's transcript, last turn and
// hand-over on the volume it took, and how to search them; the task's
// hand-overs are written to the volume, once each.
func TestR6_ASuccessorIsToldWhereItsPredecessorsHistoryIs(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	const one, two = "0123abcd-0000-4000-8000-0000000000a1", "0123abcd-0000-4000-8000-0000000000a2"
	for _, id := range []string{one, two} {
		p := filepath.Join(s.Dir, "projects", "-session-work", id+".jsonl")
		os.MkdirAll(filepath.Dir(p), 0o750)
		os.WriteFile(p, []byte("{}\n"), 0o640)
	}
	os.MkdirAll(filepath.Join(s.Dir, TurnsDir), 0o750)
	os.WriteFile(turnStream(s.Dir, one), []byte("{}\n"), 0o640)
	at := time.Date(2026, 12, 6, 5, 0, 0, 0, time.UTC)
	d.reply.First = true
	d.reply.Task.Follows = "t0"
	d.reply.Task.Sessions = []string{one, two, sid}
	d.reply.Task.Handovers = []records.Handover{
		{From: one, To: two, At: at, Why: "compactions", By: "session", Text: "Done: a third.", Volume: "session-x"},
		{From: two, To: sid, At: at.Add(time.Hour), Why: "compactions", By: "session", Text: "Done: two thirds.", Volume: "session-x"},
	}
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	for _, w := range []string{"Done: two thirds.", "Follows: task t0, finished", "The history of task t1 on this volume:",
		"session 1 (" + one + "): conversation /session/projects/-session-work/" + one + ".jsonl; last turn's stream /session/turns/" + one + ".jsonl",
		"session 2 (" + two + "): conversation /session/projects/-session-work/" + two + ".jsonl",
		"session 3 (" + sid + ", this one): nothing of it on this volume",
		"hand-over 1, from session " + one + ": /session/handovers/1-" + one + ".md",
		"hand-over 2, from session " + two + ": /session/handovers/2-" + two + ".md",
		"grep -l 'WORDS' /session/projects/*/*.jsonl"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("the successor is not told %q: %s", w, turns[0].Prompt)
		}
	}
	b, err := os.ReadFile(handoverFile(s.Dir, 0, one))
	if err != nil || !strings.Contains(string(b), "From session: "+one) || !strings.Contains(string(b), "To session: "+two) || !strings.Contains(string(b), "Done: a third.") {
		t.Fatalf("the first hand-over on the volume: %q %v", b, err)
	}
	// Written once: a later pod leaves it as it is.
	os.WriteFile(handoverFile(s.Dir, 0, one), []byte("kept\n"), 0o640)
	if err := writeHandovers(s.Dir, d.reply.Task); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(handoverFile(s.Dir, 0, one)); string(b) != "kept\n" {
		t.Fatalf("a hand-over written again: %q", b)
	}
}

// R6 (ADR 0101): each session's last turn's stream is its own
// file on the volume, so that a successor on the same volume does not
// overwrite its predecessor's.
func TestR6_EachSessionsLastTurnIsItsOwn(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o750)
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\necho '{\"type\":\"result\",\"result\":\"answered '\"$DISPATCHER_SESSION_NAME\"'\"}'\n"), 0o750)
	env := filepath.Join(dir, "agent-env")
	os.WriteFile(env, []byte("PATH="+bin+":$PATH\n"), 0o640)
	vol := filepath.Join(dir, "session")
	os.MkdirAll(vol, 0o750)
	e := &Exec{AgentEnv: env, Dir: vol, Out: io.Discard}
	for _, id := range []string{"s-one", "s-two"} {
		res, err := e.Turn(context.Background(), Turn{Session: id, Name: id, Prompt: "hi", Cwd: vol})
		if err != nil || res.Result != "answered "+id {
			t.Fatalf("turn of %s: %+v %v", id, res, err)
		}
	}
	for _, id := range []string{"s-one", "s-two"} {
		if b, err := os.ReadFile(filepath.Join(vol, TurnsDir, id+".jsonl")); err != nil || !strings.Contains(string(b), "answered "+id) {
			t.Errorf("%s's last turn: %q %v", id, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(vol, "last-turn.jsonl")); err == nil {
		t.Error("a last turn shared by every session on the volume")
	}
}

// A session restored from a cold copy that left its dependency directories
// out (sessions.coldExclude) is told, at the next turn it runs, to install
// them again, once: the file the restore wrote is marked told.
func TestTheTurnAfterARestoreIsToldWhatWasLeftOut(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	left := "# Left out of this session's cold copy, and not restored (sessions.coldExclude: .pnpm-store node_modules):\n" +
		"# run the install again\n.pnpm-store\nwork/spare/lib/node_modules\nwork/spare/node_modules\n"
	if err := os.WriteFile(filepath.Join(s.Dir, LeftOutFile), []byte(left), 0o644); err != nil {
		t.Fatal(err)
	}
	d.send(message.Message{ID: "m1", From: "agent/director", Body: "go on"})
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	for _, w := range []string{"left out its installed dependencies (3 directories: " + filepath.Join(s.Dir, ".pnpm-store") + ", " +
		filepath.Join(s.Dir, "work/spare/lib/node_modules") + ", " + filepath.Join(s.Dir, "work/spare/node_modules") + ";",
		"Run the install again", filepath.Join(s.Dir, LeftOutFile), "go on"} {
		if !strings.Contains(turns[0].Prompt, w) {
			t.Errorf("the turn after a restore is not told %q: %s", w, turns[0].Prompt)
		}
	}
	if w := leftOutWords(s.Dir); w != "" {
		t.Errorf("told once, it would be told again: %s", w)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir, LeftOutFile)); !strings.HasPrefix(string(b), left) {
		t.Errorf("the file lost what it names: %s", b)
	}
	// Nothing left out, nothing said.
	if w := leftOutWords(t.TempDir()); w != "" {
		t.Errorf("a volume with no file is told: %s", w)
	}
}

// A turn that was given what was left out and did not run (the harness
// failed to start) does not mark it told: the next pod's turn is told.
func TestWhatWasLeftOutIsToldAgainIfTheTurnDidNotRun(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Woken)
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	if err := os.WriteFile(filepath.Join(s.Dir, LeftOutFile), []byte("# left out\nwork/app/node_modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.refuse = errors.New("the harness could not be started")
	d.send(message.Message{ID: "m1", From: "agent/director", Body: "go on"})
	select {
	case err := <-run(t, s):
		if err == nil || !strings.Contains(err.Error(), "could not be started") {
			t.Fatalf("the pod's end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pod did not end")
	}
	if turns := h.all(); len(turns) != 1 || !strings.Contains(turns[0].Prompt, filepath.Join(s.Dir, "work/app/node_modules")) {
		t.Fatalf("the first turn was not given what was left out: %+v", turns)
	}
	if w := leftOutWords(s.Dir); w == "" {
		t.Fatal("marked told by a turn that did not run")
	}
}
