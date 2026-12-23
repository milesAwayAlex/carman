package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

func contextBackground() context.Context { return context.Background() }

// gate counts the refusals of a turn's end: at the first it is refused, at
// the second what runs is ended.
type gate struct {
	mu       sync.Mutex
	refusals int
	// since is when the harness at work was about to start; codex, what
	// was read of Codex's conversations, kept from Stop to Stop.
	since time.Time
	codex harness.CodexGate
}

// starts is called as a harness is about to start: nothing of the one
// before it runs.
func (g *gate) starts() { g.mu.Lock(); g.refusals, g.since = 0, time.Now(); g.mu.Unlock() }

// turns is called as a turn begins in a harness at work, in which what an
// earlier turn left goes on.
func (g *gate) turns() { g.mu.Lock(); g.refusals = 0; g.mu.Unlock() }

// started is when the harness at work was about to start.
func (g *gate) started() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.since }

// refuses says whether a turn's end, where something runs, is refused: one
// time in two.
func (g *gate) refuses() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refusals = 1 - g.refusals
	return g.refusals == 1
}

// gateReads is how long a Stop waits for the reading of Codex's
// conversations at most: its hook lets the turn end where the gate does
// not answer in time (750 ms at the least). What is not read by then holds
// the turn's end once, and is read on meanwhile.
const gateReads = 400 * time.Millisecond

// Proc is a process as /proc says it.
type Proc struct {
	PID, PPID, PGID int
	Cmd             string
}

// procRoot is where processes are read; a test points it elsewhere.
var procRoot = "/proc"

// Procs are the processes of the pod.
func Procs() map[int]Proc {
	out := map[int]Proc{}
	entries, _ := os.ReadDir(procRoot)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid pgrp ...: comm may hold spaces and parens.
		s := string(stat)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 3 || f[0] == "Z" {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		pgid, _ := strconv.Atoi(f[2])
		cmd, _ := os.ReadFile(filepath.Join(procRoot, e.Name(), "cmdline"))
		out[pid] = Proc{PID: pid, PPID: ppid, PGID: pgid, Cmd: strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))}
	}
	return out
}

// shellMark is in the command line of every shell the harness runs for its
// Bash tool (it sources a snapshot of the user's shell first).
const shellMark = "/.claude/shell-snapshots/"

// Running is what runs that is to keep the turn from ending: background
// shells of the harness, processes outside the harness and the registered
// commands (children the supervisor did not start, as orphans come to it),
// and the subagents in flight.
type Running struct {
	Shells    []Proc
	Strays    []Proc
	Subagents []string
	// Unknown is why it cannot be told whether another subagent works.
	Unknown string
}

func (r Running) empty() bool {
	return len(r.Shells)+len(r.Strays)+len(r.Subagents) == 0 && r.Unknown == ""
}

// parts are what runs as processes, which the gate can end, and what is
// the harness's own.
func (r Running) parts() (procs, own Running) {
	return Running{Shells: r.Shells, Strays: r.Strays}, Running{Subagents: r.Subagents, Unknown: r.Unknown}
}

// words says what runs, a line each.
func (r Running) words() []string {
	var out []string
	for _, p := range r.Shells {
		out = append(out, fmt.Sprintf("a background shell of yours (pid %d): %s", p.PID, short(p.Cmd)))
	}
	for _, p := range r.Strays {
		out = append(out, fmt.Sprintf("a process nothing registered (pid %d): %s", p.PID, short(p.Cmd)))
	}
	for _, a := range r.Subagents {
		out = append(out, "a subagent still working: "+a)
	}
	if r.Unknown != "" {
		out = append(out, "a subagent may still work, which cannot be told: "+r.Unknown)
	}
	return out
}

func short(cmd string) string {
	// The harness's wrapper around a shell's command says little: the
	// command is inside its eval.
	if i := strings.Index(cmd, "eval '"); i >= 0 {
		cmd = cmd[i+6:]
		if j := strings.Index(cmd, "' < /dev/null"); j >= 0 {
			cmd = cmd[:j]
		}
	}
	if len(cmd) > 160 {
		cmd = cmd[:160] + "..."
	}
	return cmd
}

// procEnviron is a process's environment as /proc says it (NUL-separated),
// under procRoot.
func procEnviron(pid int) []byte {
	b, _ := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "environ"))
	return b
}

// whatRuns finds what runs, the harness (of kind k) being pid harness and
// the supervisor self; registered are the registered commands' groups, and
// codex, Codex's subagents at work (see codexInFlight).
func whatRuns(procs map[int]Proc, self, harnessPID int, registered map[int]bool, transcript string, k harness.Kind, codex Running) Running {
	var r Running
	children := map[int][]int{}
	for pid, p := range procs {
		children[p.PPID] = append(children[p.PPID], pid)
	}
	// A shell of the harness's: on the first harness, by the snapshot its
	// command line sources; on Codex, by the variable Codex gives the
	// commands of its tool calls alone (ADR 0148, decision 7), its hooks
	// and its code-mode host being its children too.
	shell := func(p Proc) bool { return strings.Contains(p.Cmd, shellMark) }
	if k == harness.Codex {
		shell = func(p Proc) bool { return harness.CodexShell(procEnviron(p.PID)) }
	}
	// Background shells: the harness's shells still there once its turn
	// has ended; the top of each.
	if harnessPID > 0 {
		var walk func(pid int)
		walk = func(pid int) {
			for _, c := range children[pid] {
				if shell(procs[c]) {
					r.Shells = append(r.Shells, procs[c])
					continue
				}
				walk(c)
			}
		}
		walk(harnessPID)
	}
	// Strays: the supervisor's children it did not start.
	for _, c := range children[self] {
		p := procs[c]
		if c == harnessPID || registered[p.PGID] || registered[c] {
			continue
		}
		r.Strays = append(r.Strays, p)
	}
	sort.Slice(r.Shells, func(i, j int) bool { return r.Shells[i].PID < r.Shells[j].PID })
	sort.Slice(r.Strays, func(i, j int) bool { return r.Strays[i].PID < r.Strays[j].PID })
	if k == harness.Codex {
		r.Subagents, r.Unknown = codex.Subagents, codex.Unknown
	} else {
		r.Subagents = inFlight(transcript)
	}
	return r
}

// Behind is what a harness (of kind k, process harnessPID) left running
// behind its turn, in words: its background shells, and the subagents its
// conversation launched in the background and was not told have ended.
// A standing pod's session says it at each turn's end, so that the pod's
// next start knows it was at work (ADR 0161).
func Behind(harnessPID int, transcript string, k harness.Kind) []string {
	var codex Running
	if k == harness.Codex {
		codex = codexInFlight(new(harness.CodexGate), transcript, procStarted(harnessPID))
	}
	return whatRuns(Procs(), -1, harnessPID, nil, transcript, k, codex).words()
}

// procStarted is when a process started, as /proc says it (in ticks of a
// hundredth of a second since the node came up), given two seconds early,
// since /proc says when the node came up to the second only; zero where it
// cannot be told.
func procStarted(pid int) time.Time {
	if pid <= 0 {
		return time.Time{}
	}
	stat, _ := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	up, _ := os.ReadFile(filepath.Join(procRoot, "stat"))
	f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	_, after, ok := strings.Cut("\n"+string(up), "\nbtime ")
	if len(f) < 20 || !ok {
		return time.Time{}
	}
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	came, err2 := strconv.ParseInt(strings.TrimSpace(strings.SplitN(after, "\n", 2)[0]), 10, 64)
	if err != nil || err2 != nil {
		return time.Time{}
	}
	return time.Unix(came, 0).Add(time.Duration(ticks)*10*time.Millisecond - 2*time.Second)
}

// codexInFlight are the subagents of a Codex conversation still working,
// as its file and theirs say (the seam's reading), each in words. They run
// inside the codex process, which started at since: one that worked when
// an earlier one ended works no more, whatever its file says. Why the
// files could not be read whole is given beside those known to work.
func codexInFlight(g *harness.CodexGate, transcript string, since time.Time) Running {
	var r Running
	if transcript == "" {
		return r
	}
	as, err := g.InFlight(transcript, since, gateReads)
	for _, a := range as {
		r.Subagents = append(r.Subagents, a.Words())
	}
	if err != nil {
		r.Unknown = err.Error()
	}
	return r
}

var taskID = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)

// inFlight are the subagents the conversation launched in the background
// that it has not been told have ended: the Agent tool's result says
// async_launched with an agent's id, and a task-notification with that id
// says it ended.
func inFlight(transcript string) []string {
	if transcript == "" {
		return nil
	}
	f, err := os.Open(transcript)
	if err != nil {
		return nil
	}
	defer f.Close()
	launched := map[string]string{}
	var order []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), "async_launched") && !strings.Contains(string(line), "task-notification") {
			continue
		}
		var e struct {
			ToolUseResult json.RawMessage `json:"toolUseResult"`
			Message       struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		var res struct {
			Status      string `json:"status"`
			AgentID     string `json:"agentId"`
			Description string `json:"description"`
		}
		if json.Unmarshal(e.ToolUseResult, &res) == nil && res.Status == "async_launched" && res.AgentID != "" {
			if _, ok := launched[res.AgentID]; !ok {
				order = append(order, res.AgentID)
			}
			launched[res.AgentID] = res.Description
			continue
		}
		for _, m := range taskID.FindAllStringSubmatch(string(e.Message.Content), -1) {
			delete(launched, m[1])
		}
	}
	var out []string
	for _, id := range order {
		if d, ok := launched[id]; ok {
			out = append(out, fmt.Sprintf("%q (%s)", d, id))
		}
	}
	return out
}

// check is the gate: what runs keeps the turn from ending the first time,
// and is ended the second.
func (s *Supervisor) check(transcript string) Response {
	s.mu.Lock()
	pid, terminal := s.harness, s.attach.open
	s.mu.Unlock()
	kind := s.kind()
	var codex Running
	if kind == harness.Codex {
		codex = codexInFlight(&s.gate.codex, transcript, s.gate.started())
	}
	procs := listProcs()
	own := s.cmds.pids()
	for _, pid := range s.ownProcs() {
		own[pid] = true // the tmux of the harness at a person's terminal
	}
	run := whatRuns(procs, os.Getpid(), pid, own, transcript, kind, codex)
	if run.empty() {
		s.gate.turns()
		return Response{}
	}
	// At a person's terminal codex goes on after the turn, and its
	// subagents in it: they are not ended, and hold the next turn's end.
	goesOn := terminal && kind == harness.Codex && len(run.Subagents) > 0
	if s.gate.refuses() {
		what := run.words()
		s.report(contextBackground(), runner.Report{Kind: runner.KindRefused, What: what})
		s.logf("the turn's end refused: %s", strings.Join(what, "; "))
		then := "If the turn ends again with them running, they are ended, on record."
		if goesOn {
			then = "If the turn ends again with them running, the subagents go on in this session, and all else is ended, on record."
		}
		return Response{Block: true, Reason: "This turn cannot end yet: things still run that would outlive it, and the pod ends after the turn. " +
			"Running now:\n- " + strings.Join(what, "\n- ") + "\n\nWait for them, end them, or register what is to go on with " +
			"`dispatcher run --detach --timeout DURATION -- COMMAND` (it runs beside the session, holds the pod and its exit wakes you). " + then}
	}
	// What is ended, and what is only left: subagents at a terminal, and
	// what cannot be told. Said before the processes are waited for, since
	// the hook may not wait as long.
	ends, left := run.parts()
	if !goesOn {
		ends.Subagents, left.Subagents = left.Subagents, nil
	}
	var reason []string
	if what := ends.words(); len(what) > 0 {
		s.report(contextBackground(), runner.Report{Kind: runner.KindEnded, What: what})
		s.logf("ended at the second refusal: %s", strings.Join(what, "; "))
		reason = append(reason, "Ended at the second refusal: "+strings.Join(what, "; ")+".")
		if len(ends.Subagents) > 0 {
			if kind == harness.Codex {
				// They run inside the codex process, which ends them as it exits.
				reason = append(reason, "The subagents end with `codex exec`, when the turn is over.")
			} else {
				reason = append(reason, "The subagents end with the harness, when the turn is over.")
			}
		}
	}
	if what := left.words(); len(what) > 0 {
		s.report(contextBackground(), runner.Report{Kind: runner.KindGateLeft, What: what})
		s.logf("left at the second refusal: %s", strings.Join(what, "; "))
		words := "Left as it is: "
		if goesOn {
			words = "Left at work in this session, which goes on at the terminal: "
		}
		reason = append(reason, words+strings.Join(what, "; ")+".")
	}
	end(run, procs)
	return Response{Reason: strings.Join(reason, " ")}
}

// end ends processes and all below them: each asked to end, and then made
// to. A group is signalled where one leads its own; every descendant is
// signalled by its pid as well, so a child left in another group, which
// the subreaper would take in, goes with its parent.
func end(r Running, procs map[int]Proc) {
	own := syscall.Getpgrp()
	children := map[int][]int{}
	for pid, p := range procs {
		children[p.PPID] = append(children[p.PPID], pid)
	}
	seen := map[int]bool{}
	var targets []int
	var add func(pid int)
	add = func(pid int) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		targets = append(targets, pid)
		for _, c := range children[pid] {
			add(c)
		}
	}
	for _, p := range append(append([]Proc(nil), r.Shells...), r.Strays...) {
		if p.PGID == p.PID && p.PGID > 1 && p.PGID != own {
			targets = append(targets, -p.PGID)
		}
		add(p.PID)
	}
	for _, t := range targets {
		_ = syscall.Kill(t, syscall.SIGTERM)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		alive := false
		for _, t := range targets {
			if syscall.Kill(t, 0) == nil {
				alive = true
			}
		}
		if !alive {
			return
		}
	}
	for _, t := range targets {
		_ = syscall.Kill(t, syscall.SIGKILL)
	}
}

// listProcs lists the pod's processes; a test lists others.
var listProcs = Procs
