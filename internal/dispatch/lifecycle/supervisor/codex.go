package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// A task's session on Codex (ADR 0148, decision 8; slice B3a): each turn a
// `codex exec`, the first beginning the conversation and each later one
// resuming it by the id Codex chose, which the session's record keeps
// (learned from the stream's first event, or found again from the
// session's CODEX_HOME by a pod that ended before it was kept). A turn
// that failed says how by a code in the conversation's file: refused for
// the plan's usage limit (held until the reset the standing names), or
// cut by an error of the model's API (woken again as any failed turn).

// CodexBypassFlag is the flag of the mode a session's Codex runs in.
const CodexBypassFlag = "--dangerously-bypass-approvals-and-sandbox"

// codexHome is the session's CODEX_HOME: on its volume (the runner's Job
// says it), else the volume's codex directory.
func (e *Exec) codexHome() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	return filepath.Join(e.Dir, "codex")
}

// codexVersion is the harness's version as `codex --version` says it
// ("codex-cli 0.177.4").
func (e *Exec) codexVersion(ctx context.Context) (string, error) {
	out, err := e.shell(ctx, "codex --version").Output()
	if err != nil {
		return "", fmt.Errorf("Codex does not run: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("Codex said no version")
	}
	return f[len(f)-1], nil
}

// codexTurn runs one turn of Codex (harness.CodexExec, the seam's
// headless turn), in a process group of its own, its stream kept as the
// first harness's is and read as it comes. A first turn's conversation is
// told (t.Learned) as soon as Codex names it and its file is there: Codex
// names it before it writes the file (at the turn's first record), and an
// id with no file is no conversation a later turn can go on in, so a pod
// or a Codex that ends between the two leaves the next turn a first one. A
// resumed turn that Codex begins in another conversation is stopped.
func (e *Exec) codexTurn(ctx context.Context, t Turn) (TurnResult, error) {
	if t.Mode != harness.Bypass {
		return TurnResult{}, fmt.Errorf("harness codex: a session's turn in %q is not built; it runs in bypass only", t.Mode)
	}
	args, err := harness.CodexExec{Model: t.Model, Effort: t.Effort, Resume: t.Conversation}.Args()
	if err != nil {
		return TurnResult{}, err
	}
	home := e.codexHome()
	if t.Conversation != "" {
		// The conversation it goes on in is under its CODEX_HOME, or the
		// session cannot go on: said so, rather than as Codex's "not found".
		// A session has one conversation; a person decides.
		if c, err := harness.FindCodexConversation(home, t.Conversation); err == nil && c.File == "" {
			return TurnResult{Failed: true, Result: fmt.Sprintf("(The turn did not start: the session's conversation %s is not under its CODEX_HOME %s, so it cannot go on in it; ADR 0148, decision 8)", t.Conversation, home)}, nil
		}
	}
	stream := turnStream(e.Dir, t.Session)
	if err := os.MkdirAll(filepath.Dir(stream), 0o750); err != nil {
		return TurnResult{}, err
	}
	out, err := os.Create(stream)
	if err != nil {
		return TurnResult{}, err
	}
	defer out.Close()
	errs, err := os.OpenFile(filepath.Join(e.Dir, "harness.err"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return TurnResult{}, err
	}
	defer errs.Close()
	fmt.Fprintf(errs, "--- %s, codex\n", time.Now().UTC().Format(time.RFC3339))
	// Where the pod's deny rules are held less far on Codex than they
	// read, the session's log says so (ADR 0148, decision 9).
	for _, note := range harness.PodFromEnv(os.Getenv).CodexNotes() {
		fmt.Fprintf(errs, "agent: %s\n", note)
	}
	c := exec.Command("/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\nexec codex \"$@\"", "codex"}, args...)...)
	c.Dir = t.Cwd
	// The session is named to the dispatcher's hook (DISPATCHER_HOOK_SESSION)
	// and to the commands Codex runs (DISPATCHER_SESSION), in Codex's
	// process only: the image's managed settings keep the hook's name out of
	// its commands, so that a Codex one of them starts is a session of its
	// own (ADR 0148, decision 7). Codex says a limit's reset in its zone,
	// UTC, and is passed nothing its hooks' shell would read before the
	// managed hook (harness.CodexEnviron; decision 9).
	c.Env = e.codexEnv(t)
	c.Stdin = strings.NewReader(t.Prompt)
	pr, pw := io.Pipe()
	c.Stdout, c.Stderr = io.MultiWriter(out, pw), errs
	run, stop := context.WithCancel(ctx)
	defer stop()
	read := make(chan struct{})
	var named, other string // the id the stream named; another than the one resumed
	told := false
	tell := func() {
		if told || named == "" || t.Conversation != "" {
			return
		}
		if f, err := harness.FindCodexConversation(home, named); err == nil && f.File != "" {
			told = true
			if t.Learned != nil {
				t.Learned(named)
			}
		}
	}
	go func() {
		defer close(read)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			if named == "" {
				named = harness.CodexThreadStarted(sc.Bytes())
				if named != "" && t.Conversation != "" && named != t.Conversation {
					other = named
					stop()
					break
				}
			}
			tell()
			if told {
				break
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	err = runGroup(run, c, t.Started)
	_ = pw.Close()
	<-read
	tell()
	if other != "" {
		return TurnResult{Failed: true, Result: fmt.Sprintf("(The turn failed: Codex went on in conversation %s, not the session's %s, and was stopped; ADR 0148, decision 8)", other, t.Conversation)}, nil
	}
	if err != nil && c.Process == nil {
		return TurnResult{}, err
	}
	b, rerr := os.ReadFile(stream)
	if rerr != nil {
		return TurnResult{}, rerr
	}
	said := harness.ReadCodexExec(b, time.Now())
	res := TurnResult{Result: said.Result}
	switch {
	case said.Completed > 0 && t.Conversation == "" && named != "" && !told:
		// It answered in a conversation whose file is not where the session
		// looks (CODEX_HOME): no later turn could go on in it, so not kept,
		// and said.
		res.Failed = true
		res.Result = strings.TrimSpace(fmt.Sprintf("(The turn failed: Codex named conversation %s, and its file is not under CODEX_HOME %s, so no later turn can go on in it; ADR 0148, decision 8)", named, home) + "\n\n" + res.Result)
	case said.Failed && slices.Contains(said.Kinds, "turn.failed"):
		res.Failed = true
		id := said.Thread
		if id == "" {
			id = t.Conversation
		}
		// How it failed, by Codex's code in the conversation's file, else
		// by its words (B4's reading of them), the reset by the standing
		// Codex read, else by its words.
		var end harness.CodexEnd
		ferr := errors.New("no conversation file")
		if f, err := harness.FindCodexConversation(home, id); err == nil && f.File != "" {
			end, ferr = harness.CodexLastEnd(f.File)
		}
		// The reset Codex's words give (said in UTC) is the backend's for
		// this refusal; the standing's is taken where they give none.
		limited, resets := said.Limit, said.Reset
		if ferr == nil && end.Code != "" {
			limited = end.Limited()
			if resets.IsZero() {
				resets = end.Resets
			}
		}
		if limited {
			res.Limited, res.Resets = true, resets
		} else {
			// Another error of the model's API (a stream cut, refused,
			// overloaded): a cut turn.
			res.Cut = true
		}
		why := said.Error
		if ferr == nil && end.Code != "" {
			why += " (" + end.Code + ")"
		}
		res.Result = strings.TrimSpace("(The turn failed: " + why + ")\n\n" + res.Result)
	case err != nil:
		res.Failed = true
		if res.Result == "" {
			res.Result = "(The turn ended without an answer: " + strings.TrimSpace(tail(errs.Name(), 3)) + ")"
		}
	case said.Completed == 0:
		res.Failed = true
		res.Result = strings.TrimSpace("(The turn ended without Codex saying it completed: " + strings.TrimSpace(tail(errs.Name(), 3)) + ")\n\n" + res.Result)
	}
	return res, nil
}

// learnConversation keeps the id Codex chose for the session's
// conversation: first on the volume, beside Codex's home (a mark of the
// session's, written at once, which a later pod reads first), then on
// record (the report queued ahead of the turn's end), and for every later
// turn of this pod, which resumes it.
func (s *Supervisor) learnConversation(ctx context.Context, id, how string) {
	s.mu.Lock()
	known := s.conversation
	if known == "" {
		s.conversation = id
	}
	s.mu.Unlock()
	switch {
	case known == "":
		if err := harness.WriteCodexMark(s.codexHome(), s.Session, id); err != nil {
			s.logf("the session's conversation %s is not marked on the volume: %v", id, err)
		}
		s.logf("the session's conversation is %s (%s)", id, how)
		s.report(ctx, runner.Report{Kind: runner.KindConversation, Conversation: id})
	case known != id:
		// A session has one conversation: a second is no turn of its.
		s.logf("Codex named conversation %s, and the session's is %s: kept %s", id, known, known)
	}
}

// codexHome is the session's CODEX_HOME, as its harness has it.
func (s *Supervisor) codexHome() string {
	if e, ok := s.Harness.(*Exec); ok {
		return e.codexHome()
	}
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	return filepath.Join(s.Dir, "codex")
}

// learnRoutineConversation keeps, after a routine run as the session's
// first turn, the conversation cmem routine marked the session's under its
// CODEX_HOME (the last attempt's), where its file is there; none where no
// attempt began one.
func (s *Supervisor) learnRoutineConversation(ctx context.Context) {
	home := s.codexHome()
	id := harness.CodexMarks(home)[s.Session]
	if id == "" {
		s.logf("the routine's run marked no conversation under %s: the session's next turn begins one", home)
		return
	}
	if f, err := harness.FindCodexConversation(home, id); err != nil || f.File == "" {
		s.logf("the routine's run marked %s under %s, which has no conversation file: not taken", id, home)
		return
	}
	s.learnConversation(ctx, id, "begun by the routine's run (cmem routine)")
}

// recoverConversation finds, for a session on Codex whose record keeps no
// conversation, the one a pod before this one began and ended before it
// was kept (decision 8): the session's mark on the volume; else the
// conversation under its CODEX_HOME that began first of those no other
// session's mark names and that began after the hand-over this session
// took its task with, if it did (the volume that passed to it holds the
// conversations of the session before it).
func (s *Supervisor) recoverConversation(ctx context.Context) {
	home := s.codexHome()
	ms := harness.CodexMarks(home)
	if id := ms[s.Session]; id != "" {
		if f, err := harness.FindCodexConversation(home, id); err == nil && f.File != "" {
			s.learnConversation(ctx, id, "found again by its mark under "+home)
			return
		}
		// A mark with no conversation file: no conversation began.
		s.logf("the session's mark under %s names %s, which has no conversation file: not taken", home, id)
	}
	others := map[string]bool{}
	for sess, id := range ms {
		if sess != s.Session {
			others[id] = true
		}
	}
	// Begun in a pod of this session: after its first pod started (by
	// then the pod of the session before had ended, the volume's lock),
	// else, on a record from before that was kept, after the hand-over.
	after := s.reply.FirstPod
	if h, ok := handoverTo(s.reply.Task, s.Session); ok && h.At.After(after) {
		after = h.At
	}
	id, err := harness.CodexRecover(home, func(id string, began time.Time) bool {
		return !others[id] && (after.IsZero() || began.After(after))
	})
	if err != nil {
		s.logf("the session's conversation could not be looked for under %s: %v", home, err)
		return
	}
	if id != "" {
		s.learnConversation(ctx, id, "found again under "+home+": a pod before this one began it")
	}
}

// codexEnv is the environment of a Codex process of the session's: the
// pod's, Codex's own, less what its hooks' shell would read first (harness.CodexEnviron), its CODEX_HOME, and the session
// named to the dispatcher's hook (DISPATCHER_HOOK_SESSION) and to the
// commands Codex runs (DISPATCHER_SESSION), in Codex's process only: the
// image's managed settings keep the hook's name out of its commands, so
// that a Codex one of them starts is a session of its own (decision 7).
func (e *Exec) codexEnv(t Turn) []string {
	return append(harness.CodexEnviron(os.Environ()), e.codexNamed(t)...)
}

// codexNamed is what a start of the session's Codex adds to the pod's
// environment: its name, its CODEX_HOME, and the session named to the hook
// and to Codex's commands.
func (e *Exec) codexNamed(t Turn) []string {
	return []string{"DISPATCHER_SESSION_NAME=" + t.Name, "CODEX_HOME=" + e.codexHome(),
		"DISPATCHER_HOOK_SESSION=" + t.Session, "DISPATCHER_SESSION=" + t.Session}
}
