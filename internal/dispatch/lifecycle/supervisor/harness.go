package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/harness"
)

// Exec is the harness as the agent image has it: set up by agent-env, run
// headless a turn at a time (claude -p), the prompt on its input.
type Exec struct {
	// AgentEnv is the agent image's set-up script.
	AgentEnv string
	// Dir is the session's volume: the last turn's stream and the
	// harness's errors are kept there.
	Dir string
	// Out is where set-up says what it did.
	Out io.Writer
	// Kind is the harness the session is on (its profile's, as the Job
	// carried it): the first harness where empty (ADR 0148).
	Kind harness.Kind
	// CompactWithin bounds a compaction without a turn (Codex's, through
	// its app-server); the seam's bound where zero.
	CompactWithin time.Duration

	// term is the harness it has open at a person's terminal.
	term tmuxState
}

func (e *Exec) shell(ctx context.Context, script string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\n" + script, "sh"}, args...)...)
	c.Stderr = e.Out
	return c
}

// Setup runs agent_setup, then says the harness's version, the flags the
// agent's runs take (cmem routine --flags), the MCP servers it is given,
// and the plugins set-up said it could not install.
func (e *Exec) Setup(ctx context.Context) (SetUp, error) {
	setup := e.shell(ctx, "agent_setup")
	// Its stdout and stderr are copied at once: one write at a time.
	log := &oneAtATime{w: e.Out}
	if e.Out == nil {
		log.w = io.Discard
	}
	setup.Stdout = log
	var said bytes.Buffer
	setup.Stderr = io.MultiWriter(log, &said)
	if err := setup.Run(); err != nil {
		fmt.Fprintf(e.Out, "supervisor: set-up did not finish (%v); going on\n", err)
	}
	missing := notInstalled(said.String(), e.Kind == harness.Codex)
	if e.Kind == harness.Codex {
		// A session on Codex (ADR 0148, decision 8): its version, and the
		// flag of the one mode it is started in (decision 9: the mode it
		// ran in is on its record; a pod whose entry's mode refuses it runs
		// no turn, harness.SessionMode).
		version, err := e.codexVersion(ctx)
		if err != nil {
			return SetUp{}, err
		}
		return SetUp{Version: version, Flags: []string{CodexBypassFlag}, MCP: mcpServers(os.Getenv("CMEM_ROUTINE_MCP_CONFIG")), Missing: missing}, nil
	}
	out, err := e.shell(ctx, "claude --version").Output()
	if err != nil {
		return SetUp{}, fmt.Errorf("the harness does not run: %w", err)
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	var flags []string
	if out, err := e.shell(ctx, `f="$(cmem routine --flags)" && eval "set -- $f" && printf '%s\0' "$@"`).Output(); err == nil {
		for _, f := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
			if f != "" {
				flags = append(flags, f)
			}
		}
	} else {
		// Its defaults are not the agent's limits (the dreamer's, a
		// restricted agent's): no turn without them.
		return SetUp{}, fmt.Errorf("the agent's harness flags (cmem routine --flags) could not be read, and the harness does not run without its limits: %w", err)
	}
	return SetUp{Version: version, Flags: flags, MCP: mcpServers(os.Getenv("CMEM_ROUTINE_MCP_CONFIG")), Missing: missing}, nil
}

// notInstalled are the plugins, and the marketplaces, that agent_setup
// said it could not install (agent-env), in the words it said them; and
// each settings file of the harness's it said did not load, without which
// the harness runs with none of its hooks (agent_harness_check). On Codex
// too the parts of each plugin its start goes without (ADR 0148, decision
// 10: dispatcher harness codex-home), as PLUGIN's PARTS (not on Codex).
func notInstalled(said string, codex bool) []string {
	var out []string
	for _, line := range strings.Split(said, "\n") {
		line = strings.TrimSpace(line)
		if p, ok := strings.CutPrefix(line, harness.NotCarriedSaid); ok && codex {
			if name, parts, ok := strings.Cut(p, " goes without its "); ok {
				parts, _, _ = strings.Cut(parts, " (")
				out = append(out, name+"'s "+parts+" (not on Codex)")
			}
			continue
		}
		if p, ok := strings.CutPrefix(line, "agent: the harness's settings did not load, so it runs without their hooks and permission rules: "); ok {
			out = append(out, "the harness's settings, "+p+" (it runs without their hooks)")
			continue
		}
		if p, ok := strings.CutPrefix(line, "agent: the plugin marketplace "); ok {
			if m, ok := strings.CutSuffix(p, " could not be added"); ok {
				out = append(out, "marketplace "+m)
			}
			continue
		}
		if p, ok := strings.CutPrefix(line, "agent: the plugin "); ok {
			if name, _, ok := strings.Cut(p, " could not be installed"); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

func mcpServers(path string) []string {
	if path == "" {
		return nil
	}
	var cfg struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &cfg) != nil {
		return nil
	}
	var out []string
	for name := range cfg.Servers {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Args are the harness's arguments for a turn.
func (t Turn) Args() []string {
	args := []string{"-p"}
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
	if t.Budget != "" {
		args = append(args, "--max-budget-usd", t.Budget)
	}
	args = append(args, "--output-format", "stream-json", "--verbose")
	return append(args, t.Flags...)
}

// Turn runs the harness for one turn, in a process group of its own, and
// gives what it ended with.
func (e *Exec) Turn(ctx context.Context, t Turn) (TurnResult, error) {
	if t.Harness == harness.Codex {
		return e.codexTurn(ctx, t)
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
	fmt.Fprintf(errs, "--- %s\n", time.Now().UTC().Format(time.RFC3339))
	// The prompt goes on the input: the flags end with lists that would
	// take it as one of theirs.
	c := exec.Command("/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\nexec claude \"$@\"", "claude"}, t.Args()...)...)
	c.Dir = t.Cwd
	c.Env = append(os.Environ(), "DISPATCHER_SESSION_NAME="+t.Name)
	c.Stdin = strings.NewReader(t.Prompt)
	c.Stdout, c.Stderr = out, errs
	err = runGroup(ctx, c, t.Started)
	if err != nil && c.Process == nil {
		return TurnResult{}, err
	}
	res := lastResult(stream)
	if err != nil {
		res.Failed = true
		if res.Result == "" {
			res.Result = "(The turn ended without an answer: " + strings.TrimSpace(tail(errs.Name(), 3)) + ")"
		}
	}
	return res, nil
}

// runGroup runs a command in a process group of its own to its end; told
// to end, it ends the group, at once and then for good after 20 s. It
// gives the command's error, with c.Process nil when it did not start.
func runGroup(ctx context.Context, c *exec.Cmd, started func(pid int)) error {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		return err
	}
	if started != nil {
		started(c.Process.Pid)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		pg := c.Process.Pid
		_ = syscall.Kill(-pg, syscall.SIGTERM)
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			_ = syscall.Kill(-pg, syscall.SIGKILL)
			return <-done
		}
	}
}

// Routine runs a scheduled routine in the session's conversation as every
// scheduled run of it runs: run-routine, which runs cmem routine (the
// agent's ladder of models, its limits, the record of what it used, its
// questions for the owner), told the session (CMEM_ROUTINE_SESSION) so
// that the conversation is this session's, and where to leave its report.
// Its output is in /session/routine.log and the pod's log.
func (e *Exec) Routine(ctx context.Context, t Turn, routine string) (TurnResult, error) {
	report := filepath.Join(e.Dir, "routine-report.md")
	_ = os.Remove(report)
	logPath := filepath.Join(e.Dir, "routine.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return TurnResult{}, err
	}
	defer log.Close()
	fmt.Fprintf(log, "--- %s, the routine %s\n", time.Now().UTC().Format(time.RFC3339), routine)
	c := exec.Command("/bin/sh", "-c", ". "+e.AgentEnv+"\nexec run-routine \"$1\"", "run-routine", routine)
	c.Dir = t.Cwd
	var env []string
	for _, kv := range os.Environ() {
		// A wake's message is no routine's: run-routine would resume it.
		if !strings.HasPrefix(kv, "TASK_MESSAGE=") {
			env = append(env, kv)
		}
	}
	c.Env = append(env, "DISPATCHER_SESSION_NAME="+t.Name, "DISPATCHER_SESSION="+t.Session,
		"CMEM_ROUTINE_SESSION="+t.Session, "CMEM_ROUTINE_REPORT="+report)
	if t.Harness != "" {
		// The session's harness, whose conversation the routine's is: a
		// rung on another is refused (cmem routine). On Codex, its home is
		// the session's, where cmem routine marks the conversation it began.
		c.Env = append(c.Env, "CMEM_ROUTINE_SESSION_HARNESS="+string(t.Harness))
		if t.Harness == harness.Codex {
			c.Env = append(c.Env, "CODEX_HOME="+e.codexHome())
		}
	}
	carry := filepath.Join(e.Dir, "routine-carry.md")
	_ = os.Remove(carry)
	if strings.TrimSpace(t.Prompt) != "" {
		// What the run goes on from: the hand-over of the session before.
		if err := os.WriteFile(carry, []byte(t.Prompt), 0o640); err != nil {
			return TurnResult{}, err
		}
		c.Env = append(c.Env, "CMEM_ROUTINE_CARRY_FILE="+carry)
	}
	var out io.Writer = log
	if e.Out != nil {
		out = io.MultiWriter(log, e.Out)
	}
	c.Stdout, c.Stderr = out, out
	err = runGroup(ctx, c, t.Started)
	if err != nil && c.Process == nil {
		return TurnResult{}, err
	}
	b, _ := os.ReadFile(report)
	res := TurnResult{Result: strings.TrimSpace(string(b)), Failed: err != nil}
	if err != nil {
		res.Result = strings.TrimSpace(res.Result + "\n\nIts run ended: " + strings.TrimSpace(tail(logPath, 3)))
	}
	if res.Result == "" {
		res.Result = "(The routine's run left no report; its output: " + strings.TrimSpace(tail(logPath, 5)) + ")"
	}
	return res, nil
}

// lastResult is the result the stream ended with.
func lastResult(stream string) TurnResult {
	b, err := os.ReadFile(stream)
	if err != nil {
		return TurnResult{}
	}
	var res TurnResult
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var said struct {
			Type    string `json:"type"`
			Result  string `json:"result"`
			IsError bool   `json:"is_error"`
			Denials []struct {
				Tool string `json:"tool_name"`
			} `json:"permission_denials"`
		}
		if json.Unmarshal(sc.Bytes(), &said) == nil && said.Type == "result" {
			// An error the harness says began at the model's API is a cut
			// turn (ADR 0080's words; ADR 0148, slice C8); a limit among
			// them is told apart by its words where the runner reads them.
			res = TurnResult{Result: said.Result, Failed: said.IsError, Cut: said.IsError && strings.HasPrefix(strings.TrimSpace(said.Result), "API Error")}
			for _, d := range said.Denials {
				res.Denials = append(res.Denials, d.Tool)
			}
		}
	}
	return res
}

// oneAtATime passes writes on to w one at a time.
type oneAtATime struct {
	mu sync.Mutex
	w  io.Writer
}

func (o *oneAtATime) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.w.Write(p)
}
