package supervisor

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// codexTurn runs one turn of Codex, in a process group of its own, its
// stream kept as the first harness's is and read as it comes, so that the
// conversation's id is told (t.Learned) as soon as Codex names it.
func (e *Exec) codexTurn(ctx context.Context, t Turn) (TurnResult, error) {
	args, err := harness.CodexTurn{Conversation: t.Conversation, Model: t.Model, Effort: t.Effort, Mode: t.Mode}.Args()
	if err != nil {
		return TurnResult{}, err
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
	home := e.codexHome()
	c := exec.Command("/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\nexec codex \"$@\"", "codex"}, args...)...)
	c.Dir = t.Cwd
	// The session is named to the dispatcher's hook (DISPATCHER_HOOK_SESSION)
	// and to the commands Codex runs (DISPATCHER_SESSION), in Codex's
	// process only: the image's managed settings keep the hook's name out of
	// its commands, so that a Codex one of them starts is a session of its
	// own (ADR 0148, decision 7).
	c.Env = append(os.Environ(), "DISPATCHER_SESSION_NAME="+t.Name, "CODEX_HOME="+home,
		"DISPATCHER_HOOK_SESSION="+t.Session, "DISPATCHER_SESSION="+t.Session)
	c.Stdin = strings.NewReader(t.Prompt)
	pr, pw := io.Pipe()
	c.Stdout, c.Stderr = io.MultiWriter(out, pw), errs
	read := make(chan harness.CodexStream, 1)
	go func() {
		s, _ := harness.ReadCodexStream(pr, func(id string) {
			if t.Learned != nil && id != t.Conversation {
				t.Learned(id)
			}
		})
		_, _ = io.Copy(io.Discard, pr)
		read <- s
	}()
	err = runGroup(ctx, c, t.Started)
	_ = pw.Close()
	said := <-read
	if err != nil && c.Process == nil {
		return TurnResult{}, err
	}
	res := TurnResult{Result: said.Last}
	switch {
	case said.Failed != "":
		res.Failed = true
		id := said.Thread
		if id == "" {
			id = t.Conversation
		}
		// How it failed, by Codex's code in the conversation's file, not by
		// its words.
		end, ferr := harness.CodexLastEnd(harness.CodexConversation(home, id))
		switch {
		case ferr == nil && end.Limited():
			res.Limited, res.Resets = true, end.Resets
		default:
			// turn.failed is an error of the model's API (a stream cut,
			// refused, overloaded): a cut turn (ADR 0080's).
			res.Cut = true
		}
		why := said.Failed
		if ferr == nil && end.Code != "" {
			why += " (" + end.Code + ")"
		}
		res.Result = strings.TrimSpace(res.Result + "\n\n(The turn failed: " + why + ")")
	case err != nil:
		res.Failed = true
		if res.Result == "" {
			res.Result = "(The turn ended without an answer: " + strings.TrimSpace(tail(errs.Name(), 3)) + ")"
		}
	case !said.Completed:
		res.Failed = true
		res.Result = strings.TrimSpace(res.Result + "\n\n(The turn ended without Codex saying it completed: " + strings.TrimSpace(tail(errs.Name(), 3)) + ")")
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
		if err := writeMark(s.codexHome(), s.Session, id); err != nil {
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

// markPrefix names the marks of the sessions whose conversations a CODEX_HOME
// holds: a volume that passed to the session that took a task over holds the
// conversation of the session before it too.
const markPrefix = "carman-session-"

func writeMark(home, session, id string) error {
	if err := os.MkdirAll(home, 0o750); err != nil {
		return err
	}
	p := filepath.Join(home, markPrefix+session)
	tmp := p + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, err = f.WriteString(id + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// marks are the conversations the CODEX_HOME's marks name, by session.
func marks(home string) map[string]string {
	out := map[string]string{}
	found, _ := filepath.Glob(filepath.Join(home, markPrefix+"*"))
	for _, p := range found {
		name := strings.TrimPrefix(filepath.Base(p), markPrefix)
		if strings.HasSuffix(name, ".new") {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				out[name] = id
			}
		}
	}
	return out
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
	ms := marks(home)
	if id := ms[s.Session]; id != "" {
		s.learnConversation(ctx, id, "found again by its mark under "+home)
		return
	}
	others := map[string]bool{}
	for sess, id := range ms {
		if sess != s.Session {
			others[id] = true
		}
	}
	var after time.Time
	if h, ok := handoverTo(s.reply.Task, s.Session); ok {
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
