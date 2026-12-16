package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
)

// codeTimedOut is the code a command ended at its timeout is recorded with.
const codeTimedOut = 124

// MaxTimeout is the longest a registered command may run.
const MaxTimeout = 24 * time.Hour

// commands are a session's registered commands.
type commands struct {
	dir    string
	exited func(runner.Command, string)

	mu      sync.Mutex
	next    int
	live    map[string]*running
	stopped bool
	waits   sync.WaitGroup
}

type running struct {
	cmd    runner.Command
	proc   *exec.Cmd
	killed bool
	timer  *time.Timer
}

func newCommands(dir string, exited func(runner.Command, string)) *commands {
	c := &commands{dir: dir, exited: exited, live: map[string]*running{}}
	// Numbers go on from the last pod's, on the same volume.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))); err == nil && n > c.next {
			c.next = n
		}
	}
	return c
}

func (c *commands) running() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.live)
}

// pids are the process groups of the commands that run.
func (c *commands) pids() map[int]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[int]bool{}
	for _, r := range c.live {
		if r.proc.Process != nil {
			out[r.proc.Process.Pid] = true
		}
	}
	return out
}

func (c *commands) list() []runner.Command {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []runner.Command
	for _, r := range c.live {
		out = append(out, r.cmd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// start runs a command beside the session, in a process group of its own,
// its output to a file on the volume.
func (c *commands) start(argv []string, timeout time.Duration, cwd string, env []string) (runner.Command, error) {
	if len(argv) == 0 {
		return runner.Command{}, errors.New("no command given")
	}
	if timeout <= 0 || timeout > MaxTimeout {
		return runner.Command{}, fmt.Errorf("a registered command needs a timeout, at most %s", MaxTimeout)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return runner.Command{}, errors.New("the pod is ending: no command is started now")
	}
	c.next++
	id := strconv.Itoa(c.next)
	logPath := filepath.Join(c.dir, id+".log")
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return runner.Command{}, err
	}
	// The line as it goes on record and in messages: clipped.
	words := runner.ClipCmd(strings.Join(argv, " "))
	if len(argv) == 1 {
		// One word with spaces is a shell's line: pipes and all.
		argv = []string{"/bin/sh", "-c", argv[0]}
	}
	p := exec.Command(argv[0], argv[1:]...)
	p.Dir = cwd
	p.Env = env
	p.Stdout, p.Stderr, p.Stdin = out, out, nil
	p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := p.Start(); err != nil {
		out.Close()
		return runner.Command{}, err
	}
	r := &running{cmd: runner.Command{ID: id, Cmd: words, Log: logPath, Timeout: timeout, Started: time.Now()}, proc: p}
	c.live[id] = r
	r.timer = time.AfterFunc(timeout, func() { c.kill(id, true) })
	c.waits.Add(1)
	go c.wait(id, r, out)
	return r.cmd, nil
}

func (c *commands) wait(id string, r *running, out *os.File) {
	defer c.waits.Done()
	err := r.proc.Wait()
	out.Close()
	r.timer.Stop()
	now := time.Now()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
		if code < 0 {
			code = 128 + int(exit.Sys().(syscall.WaitStatus).Signal())
		}
	} else if err != nil {
		code = -1
	}
	c.mu.Lock()
	if r.killed {
		code = codeTimedOut
	}
	r.cmd.Exited, r.cmd.Code = &now, &code
	cmd := r.cmd
	c.mu.Unlock()
	b, _ := json.Marshal(cmd)
	_ = os.WriteFile(filepath.Join(c.dir, id+".exit"), append(b, '\n'), 0o640)
	// It counts as running, holding the pod, until its exit is told: a
	// pod that ended first would lose the wake.
	if c.exited != nil {
		c.exited(cmd, tail(cmd.Log, 20))
	}
	c.mu.Lock()
	delete(c.live, id)
	c.mu.Unlock()
}

// waitAll waits, as long as within at most, for every command's end to be
// recorded and told.
func (c *commands) waitAll(within time.Duration) {
	done := make(chan struct{})
	go func() { c.waits.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(within):
	}
}

// kill ends a command's process group: asked to end, then made to.
func (c *commands) kill(id string, timedOut bool) {
	c.mu.Lock()
	r := c.live[id]
	if r != nil && r.cmd.Exited != nil {
		r = nil // ended already; its group may be another's now
	}
	if r != nil && timedOut {
		r.killed = true
	}
	c.mu.Unlock()
	if r == nil || r.proc.Process == nil {
		return
	}
	pg := r.proc.Process.Pid
	_ = syscall.Kill(-pg, syscall.SIGTERM)
	time.AfterFunc(10*time.Second, func() { _ = syscall.Kill(-pg, syscall.SIGKILL) })
}

// stopAll ends every command, and starts no more.
func (c *commands) stopAll() {
	c.mu.Lock()
	c.stopped = true
	var ids []string
	for id := range c.live {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		c.kill(id, false)
	}
}

// tail is the last n lines of a file, 4 kB at most.
func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > 64<<10 {
		b = b[len(b)-64<<10:]
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > 4096 {
		out = out[len(out)-4096:]
	}
	return out
}

// Request is what is asked of the supervisor at its socket: run (a command
// to register), list (those that run), gate (may the turn end), ended (the
// session handed its task over: the pod ends after this turn), attach (open
// the session at a person's terminal) and turn (the harness there began or
// ended a turn).
type Request struct {
	Op      string   `json:"op"`
	Argv    []string `json:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
	Env     []string `json:"env,omitempty"`
	// Transcript is the conversation's record, and Session its id, for
	// the gate: a harness run inside the session is not the session.
	Transcript string `json:"transcript,omitempty"`
	Session    string `json:"session,omitempty"`
	// State, of turn: busy or idle, as the hooks of the harness at a
	// person's terminal say (ADR 0104).
	State string `json:"state,omitempty"`
	// Conversation, of turn: the conversation the harness's hook was
	// called in, where its harness chooses its id (Codex; ADR 0148).
	Conversation string `json:"conversation,omitempty"`
}

// Response is the supervisor's answer.
type Response struct {
	Error    string           `json:"error,omitempty"`
	Command  *runner.Command  `json:"command,omitempty"`
	Commands []runner.Command `json:"commands,omitempty"`
	// Of gate: Block, with Reason, that the turn may not end yet; else
	// Reason, if any, is what was ended.
	Block  bool   `json:"block,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Of attach: whether the session is open for a person yet.
	Attach *AttachInfo `json:"attach,omitempty"`
}

// serve answers at the socket until stopped.
func (s *Supervisor) serve(path string) (stop func(), err error) {
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.answer(conn)
		}
	}()
	return func() { l.Close(); os.Remove(path) }, nil
}

func (s *Supervisor) answer(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	var req Request
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&req); err != nil {
		json.NewEncoder(conn).Encode(Response{Error: "a request is one JSON object: " + err.Error()})
		return
	}
	json.NewEncoder(conn).Encode(s.Handle(req))
}

// Handle answers one request.
func (s *Supervisor) Handle(req Request) Response {
	switch req.Op {
	case "run":
		d, err := time.ParseDuration(req.Timeout)
		if err != nil {
			return Response{Error: "the timeout is a duration, for example 30m: " + err.Error()}
		}
		cmd, err := s.cmds.start(req.Argv, d, req.Cwd, req.Env)
		if err != nil {
			return Response{Error: err.Error()}
		}
		s.report(contextBackground(), runner.Report{Kind: runner.KindRegistered, Command: &cmd})
		s.logf("command %s registered: %s (timeout %s)", cmd.ID, cmd.Cmd, cmd.Timeout)
		return Response{Command: &cmd}
	case "list":
		return Response{Commands: s.cmds.list()}
	case "gate":
		if req.Session != "" && req.Session != s.Session {
			return Response{} // another harness's stop, inside a command or a tool
		}
		return s.check(req.Transcript)
	case "attach":
		return s.attachAsked(req.Session)
	case "turn":
		if req.Session != "" && req.Session != s.Session {
			return Response{} // another harness's, inside a command or a tool
		}
		s.turnSaid(req.State, req.Conversation)
		return Response{}
	case "ended":
		if req.Session != "" && req.Session != s.Session {
			return Response{Error: "not this pod's session"}
		}
		s.mu.Lock()
		s.handedOver = true
		s.mu.Unlock()
		s.logf("the session handed its task over: the pod ends after this turn")
		return Response{}
	}
	return Response{Error: fmt.Sprintf("the supervisor does run, list, gate, attach, turn and ended; not %q", req.Op)}
}

// Ask sends a request to the supervisor at a socket.
func Ask(path string, req Request) (Response, error) {
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}
