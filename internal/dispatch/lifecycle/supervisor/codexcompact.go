package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"carman/internal/harness"
)

// A pod only to compact, for a session on Codex (ADR 0148, decision 8,
// "Compaction"; slice B3b): `codex exec` cannot compact on demand, so the
// pod runs `codex app-server` in the session's CODEX_HOME and directory,
// with the environment a turn has (so that its PostCompact hook counts the
// compaction for the session), and asks it to compact the session's
// conversation (harness.CodexCompact), bounded in time.

// CompactHarness compacts a session's conversation without a turn of it.
type CompactHarness interface {
	Compact(ctx context.Context, t Turn) error
}

// codexEnv is the environment of a Codex process of the session's: the
// pod's, Codex's own (harness.CodexEnv), its CODEX_HOME, and the session
// named to the dispatcher's hook (DISPATCHER_HOOK_SESSION) and to the
// commands Codex runs (DISPATCHER_SESSION), in Codex's process only: the
// image's managed settings keep the hook's name out of its commands, so
// that a Codex one of them starts is a session of its own (decision 7).
func (e *Exec) codexEnv(t Turn) []string {
	return append(append(os.Environ(), harness.CodexEnv...), "DISPATCHER_SESSION_NAME="+t.Name, "CODEX_HOME="+e.codexHome(),
		"DISPATCHER_HOOK_SESSION="+t.Session, "DISPATCHER_SESSION="+t.Session)
}

// Compact compacts the session's conversation through `codex app-server`.
func (e *Exec) Compact(ctx context.Context, t Turn) error {
	if t.Harness != harness.Codex {
		return fmt.Errorf("harness %s: no compaction without a turn", or(string(t.Harness), "claude"))
	}
	if t.Conversation == "" {
		return errors.New("the session's conversation has not begun: nothing to compact")
	}
	home := e.codexHome()
	if c, err := harness.FindCodexConversation(home, t.Conversation); err == nil && c.File == "" {
		return fmt.Errorf("the session's conversation %s is not under its CODEX_HOME %s (ADR 0148, decision 8)", t.Conversation, home)
	}
	errs, err := os.OpenFile(filepath.Join(e.Dir, "harness.err"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer errs.Close()
	fmt.Fprintf(errs, "--- %s, codex app-server to compact %s\n", time.Now().UTC().Format(time.RFC3339), t.Conversation)
	c := exec.Command("/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\nexec codex \"$@\"", "codex"}, harness.CodexAppServerArgs()...)...)
	c.Dir = t.Cwd
	c.Env = e.codexEnv(t)
	c.Stderr = errs
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		return fmt.Errorf("codex app-server did not start: %w", err)
	}
	if t.Started != nil {
		t.Started(c.Process.Pid)
	}
	within, cancel := context.WithTimeout(ctx, e.compactWithin())
	err = harness.CodexCompact(within, in, out, t.Conversation, "carman", "1")
	cancel()
	// Its end: it ends when its input closes (its SessionEnd hook in it,
	// three seconds at most); else it is ended, its group with it.
	_ = in.Close()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}
	return err
}

// compactWithin is how long a compaction is given (CompactWithin, else the
// seam's bound).
func (e *Exec) compactWithin() time.Duration {
	if e.CompactWithin > 0 {
		return e.CompactWithin
	}
	return harness.CodexCompactWithin
}

// compactCodex is a compaction pod's one act on a session on Codex.
func (s *Supervisor) compactCodex(ctx context.Context) error {
	if !s.begun() {
		s.end(ctx, "nothing to compact: the session's conversation on Codex has not begun")
		return nil
	}
	ch, ok := s.Harness.(CompactHarness)
	if !ok {
		s.end(ctx, "nothing to compact: this pod's harness has no compaction without a turn")
		return nil
	}
	s.mu.Lock()
	t := Turn{Session: s.Session, Harness: harness.Codex, Conversation: s.conversation, Mode: s.mode,
		Cwd: s.cwd(), Name: s.reply.Task.SessionName(), Model: s.reply.Profile.Model,
		Started: func(pid int) { s.mu.Lock(); s.harness = pid; s.mu.Unlock() }}
	s.mu.Unlock()
	s.turnRuns(true)
	err := ch.Compact(ctx, t)
	s.turnRuns(false)
	if err != nil {
		s.logf("the compaction failed: %v", err)
		s.end(ctx, "the compaction failed: "+strings.TrimSpace(err.Error()))
		return err
	}
	s.end(ctx, "compacted")
	return nil
}
