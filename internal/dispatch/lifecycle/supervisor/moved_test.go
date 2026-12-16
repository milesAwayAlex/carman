package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// gitIn runs git in a test's repository, as a person would set it up.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// movedVolume lays out the volume a moved task's next session takes over:
// a repository with a commit no remote has, a changed file, an untracked
// one and a stash; a file in no repository; and the conversation of the
// session before, on Codex (a rollout recorded from a real turn, the
// session's mark naming it).
func movedVolume(t *testing.T, dir, old string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	repo := filepath.Join(dir, "work", "repo")
	must0(t, os.MkdirAll(repo, 0o755))
	gitIn(t, repo, "init", "-q")
	must0(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644))
	gitIn(t, repo, "add", "a.go")
	gitIn(t, repo, "commit", "-qm", "the first")
	must0(t, os.WriteFile(filepath.Join(repo, "s.txt"), []byte("x"), 0o644))
	gitIn(t, repo, "add", "s.txt")
	gitIn(t, repo, "stash", "-q")
	must0(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n// changed\n"), 0o644))
	must0(t, os.WriteFile(filepath.Join(repo, "UNCOMMITTED-MARK"), []byte("x"), 0o644))
	// A hook that would run on git's commands, which the reader sets off.
	must0(t, os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-index-change"), []byte("#!/bin/sh\ntouch "+filepath.Join(dir, "HOOK-RAN")+"\n"), 0o755))
	// Another, whose own configuration names a program git would run (a
	// clean filter, which status runs on a changed file): not read.
	risky := filepath.Join(dir, "work", "risky")
	must0(t, os.MkdirAll(risky, 0o755))
	gitIn(t, risky, "init", "-q")
	must0(t, os.WriteFile(filepath.Join(risky, ".gitattributes"), []byte("* filter=x\n"), 0o644))
	must0(t, os.WriteFile(filepath.Join(risky, "f"), []byte("one\n"), 0o644))
	gitIn(t, risky, "add", ".")
	gitIn(t, risky, "commit", "-qm", "f")
	must0(t, os.WriteFile(filepath.Join(risky, "f"), []byte("two\n"), 0o644))
	gitIn(t, risky, "config", "filter.x.clean", "touch "+filepath.Join(dir, "FILTER-RAN")+"; cat")
	must0(t, os.WriteFile(filepath.Join(dir, "work", "notes.md"), []byte("x"), 0o644))

	const id = "01a2784c-1e6a-7dc0-8351-3607ab0fadef"
	home := filepath.Join(dir, codexDir)
	day := filepath.Join(home, "sessions", "2026", "12", "14")
	must0(t, os.MkdirAll(day, 0o755))
	b, err := os.ReadFile("../../../harness/testdata/codex-session-rollout-two-turns.jsonl")
	must0(t, err)
	must0(t, os.WriteFile(filepath.Join(day, "rollout-2026-12-14T23-03-04-"+id+".jsonl"), b, 0o644))
	must0(t, harness.WriteCodexMark(home, old, id))
}

func must0(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// M8, R6 (ADR 0148, decision 12, slice C1): the session the platform moved
// a task to is told so, on its harness, with the hand-over the platform
// made, the tier it runs on and that the session before ran on the other
// harness; and, read by its pod with no model, what its volume holds that
// no commit does (git's status, the stash, the commits no remote has, what
// is in no repository) and the last texts of the session before's
// conversation, a Codex one here; written beside the hand-over and given
// again the same to a first turn tried again. git runs no hook, and a
// repository whose own configuration names a program is not read.
func TestR6_AMovedTasksSessionIsGivenWhatItsVolumeHolds(t *testing.T) {
	s, d, h := newSupervisor(t, runner.Start)
	old := "6f1e0a52-0000-4000-8000-000000000001"
	movedVolume(t, s.Dir, old)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	d.reply.Task.Sessions = []string{old, sid}
	d.reply.Children = []runner.Child{{ID: "t1-c1", Title: "the part", State: "done", Agent: "builder", First: "built it"}}
	d.reply.Task.Handovers = []records.Handover{{From: old, To: sid, At: at, Why: records.ByMove, By: "owner",
		Text: "The platform moved this task from session " + old + " ...", Volume: "session-" + old,
		Tier: "work", Model: "claude-haiku-5-5", Harness: "claude", Before: "codex"}}
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 {
		t.Fatalf("%d turns", len(turns))
	}
	p := turns[0].Prompt
	for _, want := range []string{
		"continuing task t1: the platform moved it to this session, on harness claude, from the session before, which could not hand it over.",
		"which the platform moved it from; you are session 2 of it. The hand-over is the platform's, made at the word of owner at 2026-12-15T09:00:00Z",
		"You run on tier work (harness claude, model claude-haiku-5-5), which the hand-over named. The session before ran on harness codex: its conversation is not continued here",
		"What the platform found on the volume for this hand-over (read by this session's pod, with no model)",
		"- /session/work/repo: on main",
		" M a.go", "?? UNCOMMITTED-MARK", "1 stashed", "commits on its branches no remote has:",
		"the first",
		"- in no repository: notes.md",
		"- /session/work/risky: not read: its own configuration sets filter.x.clean, which could make git run a program",
		"What session " + old + " said last: the last 2 texts of its conversation (/session/codex/sessions/2026/12/14/rollout-",
		"--- 2 ---\nresult 1: Script completed Wall time 0.1 seconds Output:",
		"Change the thing.",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the first prompt lacks %q:\n%s", want, p)
		}
	}
	for _, ran := range []string{"HOOK-RAN", "FILTER-RAN"} {
		if _, err := os.Stat(filepath.Join(s.Dir, ran)); err == nil {
			t.Errorf("the repository's own configuration ran a program (%s)", ran)
		}
	}
	made, err := os.ReadFile(madeFile(s.Dir, 0, old))
	if err != nil || !strings.Contains(string(made), "?? UNCOMMITTED-MARK") {
		t.Fatalf("what was found is not beside the hand-over: %v\n%s", err, made)
	}
	// Asked again (a first turn tried again in another pod), the same,
	// though the tree has changed since.
	must0(t, os.WriteFile(filepath.Join(s.Dir, "work", "repo", "LATER"), []byte("x"), 0o644))
	again := madeWords(context.Background(), s.Dir, d.reply.Task, d.reply.Task.Handovers[0])
	if again != string(made) {
		t.Fatalf("given again otherwise:\n%s", again)
	}
}

// M8, R6: a moved task whose volume did not pass is told so, with nothing
// read; an empty tree and a conversation not there are said; a hand-over
// that is no move has nothing added.
func TestR6_WhatAMovedTasksVolumeDoesNotHold(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	h := records.Handover{From: "s0", To: "s1", Why: records.ByMove}
	task := func(h records.Handover) records.Task {
		return records.Task{ID: "t1", Sessions: []string{"s0", "s1"}, Handovers: []records.Handover{h}}
	}
	if w := madeWords(ctx, dir, task(h), h); !strings.Contains(w, "did not pass to this session") {
		t.Fatalf("no volume: %s", w)
	}
	h.Volume = "session-s0"
	dir = t.TempDir()
	w := madeWords(ctx, dir, task(h), h)
	if !strings.Contains(w, "The working tree (/session/work): empty.") || !strings.Contains(w, "What session s0 said last: its conversation's file is not on this volume.") {
		t.Fatalf("an empty volume: %s", w)
	}
	// Moved again before the session moved to said anything: the last
	// session before it that did, read too.
	h2 := records.Handover{From: "s1", To: "s2", Why: records.ByMove, Volume: "session-s0"}
	mark := filepath.Join(dir, codexDir)
	day := filepath.Join(mark, "sessions", "2026", "12", "14")
	must0(t, os.MkdirAll(day, 0o755))
	b, err := os.ReadFile("../../../harness/testdata/codex-session-rollout-two-turns.jsonl")
	must0(t, err)
	must0(t, os.WriteFile(filepath.Join(day, "rollout-2026-12-14T23-03-04-01a2784c-1e6a-7dc0-8351-3607ab0fadef.jsonl"), b, 0o644))
	must0(t, harness.WriteCodexMark(mark, "s0", "01a2784c-1e6a-7dc0-8351-3607ab0fadef"))
	moved := records.Task{ID: "t1", Sessions: []string{"s0", "s1", "s2"}, Handovers: []records.Handover{h, h2}}
	w = madeWords(ctx, dir, moved, h2)
	if !strings.Contains(w, "What session s1 said last: its conversation's file is not on this volume.") ||
		!strings.Contains(w, "The last session of the task before it that said anything, s0, on this volume:\nWhat session s0 said last: the last 2 texts") {
		t.Fatalf("moved again: %s", w)
	}
	h.Why = records.ByCompactions
	if w := madeWords(ctx, t.TempDir(), task(h), h); w != "" {
		t.Fatalf("a hand-over that is no move: %s", w)
	}
}
