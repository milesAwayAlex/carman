package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/harness"
)

// The harness at a person's terminal, as the agent image has it: in the
// pod's tmux (the program agent-view finds by /tmp/agent-tmux, on its
// default socket), session main, one window named for the session, which
// agent-view finds by the harness's process recorded under
// /tmp/agent-harness (ADR 0104).

// tmuxState is the harness Exec has open at a terminal.
type tmuxState struct {
	mu     sync.Mutex
	bin    string
	window string // the window's id
	pid    int    // the harness's process
	server int    // the tmux server's process
}

// HarnessDir is where a harness's process is recorded by its session's id,
// for agent-view to find its window.
var HarnessDir = "/tmp/agent-harness"

// InteractiveArgs are the harness's arguments at a person's terminal:
// the session's conversation, model and effort, and the agent's flags (its
// limits, as every turn of its has).
func (t Turn) InteractiveArgs() []string {
	var args []string
	if t.Resume {
		args = append(args, "--resume", t.Session)
	} else {
		args = append(args, "--session-id", t.Session)
	}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "--effort", t.Effort)
	}
	return append(args, t.Flags...)
}

// quote is a word for sh.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (e *Exec) tmux(args ...string) (string, error) {
	e.term.mu.Lock()
	bin := e.term.bin
	e.term.mu.Unlock()
	out, err := exec.Command(bin, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			err = fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(string(ee.Stderr)))
		}
	}
	return strings.TrimSpace(string(out)), err
}

// Open starts the harness at a terminal: its first-start questions answered
// in the home, then in the pod's tmux, as an interactive session of the
// dispatcher's hooks.
func (e *Exec) Open(ctx context.Context, t Turn) (int, error) {
	bin, err := exec.LookPath("tmux")
	if err != nil {
		return 0, fmt.Errorf("this pod has no tmux: %w", err)
	}
	e.term.mu.Lock()
	e.term.bin = bin
	e.term.mu.Unlock()
	if err := os.WriteFile("/tmp/agent-tmux", []byte(bin+"\n"), 0o644); err != nil {
		return 0, err
	}
	var b strings.Builder
	if e.Kind == harness.Codex {
		if err := e.codexTerminal(&b, t); err != nil {
			return 0, err
		}
	} else {
		if err := answerFirstStart(os.Getenv("HOME"), t.Cwd, addedDirs(t.Flags), permissionMode(t.Flags)); err != nil {
			fmt.Fprintf(e.Out, "supervisor: the harness's first-start answers were not written (%v); it may ask them\n", err)
		}
		fmt.Fprintf(&b, ". %s\n", quote(e.AgentEnv))
		// An interactive session of the dispatcher's hooks: its listener takes
		// what comes for the session, between tool calls and when it is idle.
		fmt.Fprintf(&b, "export DISPATCHER_SESSION_KIND=interactive DISPATCHER_SESSION_NAME=%s\n", quote(t.Name))
		b.WriteString("exec claude")
		for _, a := range t.InteractiveArgs() {
			b.WriteString(" " + quote(a))
		}
		b.WriteString("\n")
	}
	script := filepath.Join(os.TempDir(), "session-harness.sh")
	if err := os.WriteFile(script, []byte(b.String()), 0o700); err != nil {
		return 0, err
	}
	// One at a time: a session main left by a harness that went is gone.
	_, _ = e.tmux("kill-session", "-t", "main")
	if _, err := e.tmux("new-session", "-d", "-s", "main", "-n", t.Session, "-c", t.Cwd, "-x", "200", "-y", "50", "sh "+quote(script)); err != nil {
		return 0, err
	}
	pane, err := e.tmux("list-panes", "-t", "main", "-F", "#{pane_pid} #{window_id}")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(pane)
	if len(f) < 2 {
		return 0, fmt.Errorf("the harness's window says %q", pane)
	}
	pid, _ := strconv.Atoi(f[0])
	server, _ := e.tmux("display-message", "-p", "#{pid}")
	srv, _ := strconv.Atoi(server)
	e.term.mu.Lock()
	e.term.window, e.term.pid, e.term.server = f[1], pid, srv
	e.term.mu.Unlock()
	if err := os.MkdirAll(HarnessDir, 0o755); err == nil {
		// Its harness third (ADR 0148), as a standing pod's record has it.
		_ = os.WriteFile(filepath.Join(HarnessDir, t.Session), []byte(fmt.Sprintf("%d interactive %s\n", pid, or(string(e.Kind), string(harness.Claude)))), 0o644)
	}
	return pid, nil
}

// Clients counts the terminals at the harness's window: every tmux session
// that holds it (main, and each view linked to it) and the clients each has.
func (e *Exec) Clients() int {
	e.term.mu.Lock()
	window := e.term.window
	e.term.mu.Unlock()
	out, err := e.tmux("list-windows", "-a", "-F", "#{window_id} #{session_attached}")
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == window {
			c, _ := strconv.Atoi(f[1])
			n += c
		}
	}
	return n
}

// Alive says the harness runs.
func (e *Exec) Alive() bool {
	e.term.mu.Lock()
	pid := e.term.pid
	e.term.mu.Unlock()
	return pid > 0 && syscall.Kill(pid, 0) == nil && !zombie(pid)
}

func zombie(pid int) bool {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || strings.HasPrefix(strings.TrimSpace(s[i+1:]), "Z")
}

// Close ends the harness: asked first, then its window, then made to; and
// the tmux server once nothing is left in it.
func (e *Exec) Close(within time.Duration) {
	e.term.mu.Lock()
	pid := e.term.pid
	e.term.mu.Unlock()
	gone := func(d time.Duration) bool {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if !e.Alive() {
				return true
			}
		}
		return !e.Alive()
	}
	if pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		if !gone(within / 2) {
			_, _ = e.tmux("kill-session", "-t", "main")
			if !gone(within / 2) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				gone(2 * time.Second)
			}
		}
	}
	_, _ = e.tmux("kill-session", "-t", "main")
	if out, err := e.tmux("list-sessions", "-F", "#{session_name}"); err != nil || strings.TrimSpace(out) == "" {
		_, _ = e.tmux("kill-server")
	}
	e.term.mu.Lock()
	e.term.window, e.term.pid, e.term.server = "", 0, 0
	e.term.mu.Unlock()
}

// Own is the tmux server: the pod's first process adopts it, and it is no
// stray of a turn.
func (e *Exec) Own() []int {
	e.term.mu.Lock()
	defer e.term.mu.Unlock()
	if e.term.server > 0 {
		return []int{e.term.server}
	}
	return nil
}

// answerFirstStart answers in the home what the harness asks at its first
// start (onboarding, trust in the directory and in each directory added
// with --add-dir, the warning about a permission mode that asks nothing,
// auto mode's questions at its first use), as a job's own start answered it,
// so that a person lands in the conversation. What is there is kept.
func answerFirstStart(home, cwd string, added []string, mode string) error {
	bypass := mode == "bypassPermissions"
	if home == "" {
		return errors.New("no home")
	}
	update := func(path string, change func(map[string]any)) error {
		data := map[string]any{}
		if b, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(b, &data)
		}
		change(data)
		b, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, b, 0o600)
	}
	if err := update(filepath.Join(home, ".claude.json"), func(d map[string]any) {
		d["hasCompletedOnboarding"] = true
		projects, _ := d["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		for _, dir := range append([]string{cwd}, added...) {
			p, _ := projects[dir].(map[string]any)
			if p == nil {
				p = map[string]any{}
			}
			p["hasTrustDialogAccepted"] = true
			projects[dir] = p
		}
		d["projects"] = projects
		if bypass {
			d["bypassPermissionsModeAccepted"] = true
		}
		if mode == "auto" {
			// Its warning at first use, and whether to allow reads
			// outside the working directories (allowed, as agent-env
			// answers it).
			d["hasSeenAutoModeEntryWarning"] = true
			d["hasSeenAutoModeOutsideReadPrompt"] = true
		}
	}); err != nil {
		return err
	}
	return update(filepath.Join(home, ".claude", "settings.json"), func(d map[string]any) {
		if _, ok := d["theme"]; !ok {
			d["theme"] = "dark"
		}
		if bypass {
			d["skipDangerousModePermissionPrompt"] = true
		}
	})
}

// permissionMode is the mode the harness's flags give it (--permission-mode
// MODE), or "" where they give none.
func permissionMode(flags []string) string {
	for i, f := range flags {
		if f == "--permission-mode" && i+1 < len(flags) {
			return flags[i+1]
		}
	}
	return ""
}

// addedDirs are the directories the harness's flags add (--add-dir DIR...).
func addedDirs(flags []string) []string {
	var dirs []string
	for i := 0; i < len(flags); i++ {
		if flags[i] != "--add-dir" {
			continue
		}
		for i+1 < len(flags) && !strings.HasPrefix(flags[i+1], "-") {
			i++
			dirs = append(dirs, flags[i])
		}
	}
	return dirs
}

// codexTerminal writes the script that starts Codex's TUI at a person's
// terminal for the session (ADR 0148, slice C3): Codex's home laid out
// for the start, as each turn's agent_setup has it; the session named to
// the dispatcher's hook (DISPATCHER_HOOK_SESSION) and to the commands
// Codex runs (DISPATCHER_SESSION), as an interactive one; what its hooks'
// shell would read first taken out (harness.CodexEnviron); the
// conversation on record resumed, else a new one begun at the first line
// he types. In bypass only, as every turn of a session on Codex
// (decision 9; harness.SessionMode refused the pod otherwise).
func (e *Exec) codexTerminal(b *strings.Builder, t Turn) error {
	if t.Mode != harness.Bypass {
		return fmt.Errorf("harness codex: a session at a terminal in %q is not built; it runs in bypass only", t.Mode)
	}
	args, err := harness.CodexTUI{Model: t.Model, Effort: t.Effort, Dir: t.Cwd, Resume: t.Conversation}.Args()
	if err != nil {
		return err
	}
	if t.Conversation != "" {
		// As a headless turn: the conversation it goes on in is under its
		// CODEX_HOME, or the session cannot go on (a person decides).
		if c, err := harness.FindCodexConversation(e.codexHome(), t.Conversation); err == nil && c.File == "" {
			return fmt.Errorf("the session's conversation %s is not under its CODEX_HOME %s, so it cannot go on in it (ADR 0148, decision 8)", t.Conversation, e.codexHome())
		}
	}
	fmt.Fprintf(b, ". %s\n", quote(e.AgentEnv))
	for _, name := range harness.CodexNotPassed() {
		fmt.Fprintf(b, "unset %s\n", name)
	}
	env := append([]string{"DISPATCHER_SESSION_KIND=interactive"}, e.codexNamed(t)...)
	for _, kv := range append(env, harness.CodexEnv...) {
		name, value, _ := strings.Cut(kv, "=")
		fmt.Fprintf(b, "export %s=%s\n", name, quote(value))
	}
	b.WriteString("exec codex")
	for _, a := range args {
		b.WriteString(" " + quote(a))
	}
	b.WriteString("\n")
	return nil
}

// Queue puts line into the queue Codex keeps for the conversation (Queuer).
func (e *Exec) Queue(ctx context.Context, conversation, line string) error {
	return harness.CodexQueue(ctx, e.codexHome(), conversation, line)
}

// Wake types line into the harness's window with agent-wake, which types
// only where no client is at the window and it is at an empty prompt; a
// client there is told tell on its status line, where tell is not empty
// (Waker).
func (e *Exec) Wake(line, tell string) (int, string) {
	e.term.mu.Lock()
	pid := e.term.pid
	e.term.mu.Unlock()
	if pid <= 0 {
		return 3, "no harness is open at a terminal"
	}
	c := exec.Command("agent-wake", strconv.Itoa(pid), line)
	c.Env = os.Environ()
	if tell != "" {
		c.Env = append(c.Env, "AGENT_WAKE_TELL=1", "AGENT_WAKE_TELL_TEXT="+tell)
	}
	out, err := c.CombinedOutput()
	said := strings.TrimSpace(string(out))
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, said
	case errors.As(err, &ee):
		return ee.ExitCode(), said
	}
	return 1, err.Error()
}
