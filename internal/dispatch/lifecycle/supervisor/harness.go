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
	"syscall"
	"time"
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
}

func (e *Exec) shell(ctx context.Context, script string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", ". " + e.AgentEnv + "\n" + script, "sh"}, args...)...)
	c.Stderr = e.Out
	return c
}

// Setup runs agent_setup, then says the harness's version, the flags the
// agent's runs take (cmem routine --flags) and the MCP servers it is given.
func (e *Exec) Setup(ctx context.Context) (string, []string, []string, error) {
	setup := e.shell(ctx, "agent_setup")
	setup.Stdout = e.Out
	if err := setup.Run(); err != nil {
		fmt.Fprintf(e.Out, "supervisor: set-up did not finish (%v); going on\n", err)
	}
	out, err := e.shell(ctx, "claude --version").Output()
	if err != nil {
		return "", nil, nil, fmt.Errorf("the harness does not run: %w", err)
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
		fmt.Fprintf(e.Out, "supervisor: cmem routine --flags failed (%v); the harness runs with its defaults\n", err)
	}
	return version, flags, mcpServers(os.Getenv("CMEM_ROUTINE_MCP_CONFIG")), nil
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
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		return TurnResult{}, err
	}
	if t.Started != nil {
		t.Started(c.Process.Pid)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		pg := c.Process.Pid
		_ = syscall.Kill(-pg, syscall.SIGTERM)
		select {
		case err = <-done:
		case <-time.After(20 * time.Second):
			_ = syscall.Kill(-pg, syscall.SIGKILL)
			err = <-done
		}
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
		}
		if json.Unmarshal(sc.Bytes(), &said) == nil && said.Type == "result" {
			res = TurnResult{Result: said.Result, Failed: said.IsError}
		}
	}
	return res
}
