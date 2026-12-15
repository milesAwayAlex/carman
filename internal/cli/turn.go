package cli

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"carman/internal/harness"
	"carman/internal/modeltier"
)

// A run the dispatcher started for a message (ADR 0045) on a harness other
// than the first (ADR 0148, decision 11; slice B4). agent-resume asks
// first which harness the run is on, and hands the run here when it is
// not the first harness, whose run it keeps as it was:
//
//	cmem turn --which [--session ID]           claude, codex, or refused (the reason on standard error)
//	cmem turn --message MSG [--session ID]     the run: the message taken, a headless turn of the
//	                                           harness on it, its use recorded, the answer sent
//
// The harness is the tier's the run was asked for (TASK_TIER, a queue
// item's); else, where it names a model (TASK_MODEL), the first harness;
// else that of the conversation it is for, where one is kept; else its
// entry's tier's (AGENT_TIER). A conversation is not continued in another
// harness (decision 12): a run asked for on another harness than its
// conversation's begins a new one, told so.
//
// A message run on Codex keeps, beside the conversations its job keeps
// (agent.sessionStorage, /var/lib/agent/conversations; AGENT_CONVERSATIONS
// where set), in codex/: Codex's own files (sessions/, which the pod's
// start links CODEX_HOME's to), and for each dispatcher session ID the
// conversation Codex made for it (ID.thread, written as soon as Codex
// names it), ID.lock (one writer, as agent-resume's lock beside a
// conversation of the first harness) and ID.scope (ADR 0111).

// turnWait is how long the run waits between asks of a dispatcher that is
// restarting; tests make it nothing.
var turnWait = 5 * time.Second

func (c *command) turn(args []string) error {
	which := c.flags.Bool("which", false, "say the harness a run for the message goes on: claude, codex, or refused (why on standard error), and run nothing")
	session := c.flags.String("session", "", "the dispatcher's session the message is for; none: a new one")
	msg := c.flags.String("message", "", "the message the run is for (TASK_MESSAGE)")
	if _, err := c.parse(args); err != nil {
		return err
	}
	if c.flags.NArg() != 0 {
		return errors.New("say --which or --message MSG, with --session ID for a conversation's message")
	}
	plan := c.turnPlan(*session)
	if *which {
		if plan.refused != nil {
			fmt.Fprintln(c.stderr, plan.refused)
			fmt.Fprintln(c.stdout, "refused")
			return nil
		}
		fmt.Fprintln(c.stdout, plan.kind)
		return nil
	}
	if *msg == "" {
		return errors.New("say the message the run is for: --message MSG")
	}
	if plan.refused == nil && plan.kind != harness.Codex {
		return fmt.Errorf("a run on %s is agent-resume's own; this is for a harness other than the first", plan.kind)
	}
	return c.codexMessageRun(*msg, *session, plan)
}

// turnPlan is what a message run is on.
type turnPlan struct {
	kind harness.Kind
	// tier is the tier it was asked for, or its entry's; empty where it
	// goes on in a conversation with no tier asked, or names a model.
	tier string
	// thread is the Codex conversation kept for the session, if any.
	thread string
	// other says the session's conversation is on another harness than
	// the one the run was asked for.
	other    bool
	refused  error
	keptDir  string // where Codex's conversations are kept; empty where nothing is kept
	keptRoot string
}

// conversationsDir is where the pod keeps a job's conversations.
func (c *command) conversationsDir() string {
	if d := c.getenv("AGENT_CONVERSATIONS"); d != "" {
		return d
	}
	return "/var/lib/agent/conversations"
}

func (c *command) turnPlan(session string) turnPlan {
	var p turnPlan
	p.keptRoot = c.conversationsDir()
	if st, err := os.Stat(p.keptRoot); err == nil && st.IsDir() {
		p.keptDir = filepath.Join(p.keptRoot, "codex")
	}
	set, err := modeltier.Parse(c.getenv("AGENT_TIERS"))
	if err != nil {
		p.kind, p.refused = harness.Claude, fmt.Errorf("AGENT_TIERS: %v; no run starts while the tiers cannot be read", err)
		return p
	}
	if session != "" && p.keptDir != "" && codexThreadOK(session) {
		if b, err := os.ReadFile(filepath.Join(p.keptDir, session+".thread")); err == nil {
			p.thread = strings.TrimSpace(string(b))
		}
	}
	claudeKept := false
	if session != "" && codexThreadOK(session) {
		found, _ := filepath.Glob(filepath.Join(p.keptRoot, "*", session+".jsonl"))
		claudeKept = len(found) > 0
	}
	switch {
	case c.getenv("TASK_TIER") != "":
		p.tier = c.getenv("TASK_TIER")
		p.kind = set.Harness(p.tier)
	case c.getenv("TASK_MODEL") != "":
		p.kind = harness.Claude
	case p.thread != "":
		p.kind = harness.Codex
	case claudeKept:
		p.kind = harness.Claude
	default:
		p.tier = c.getenv("AGENT_TIER")
		p.kind = set.Harness(p.tier)
	}
	if len(set) == 0 {
		p.kind = harness.Claude
	}
	p.other = (p.kind == harness.Codex && claudeKept) || (p.kind != harness.Codex && p.thread != "")
	if p.kind == harness.Claude {
		return p
	}
	pod := harness.PodFromEnv(c.getenv)
	if c.getenv("CMEM_ROUTINE_TOOLS") != "all" {
		pod.Restricted = true
		if pod.Effective == "" {
			pod.Effective = harness.DontAsk
		}
	} else if pod.Effective == "" {
		pod.Effective = c.getenv("CMEM_ROUTINE_PERMISSION_MODE")
		if pod.Effective == "" {
			pod.Effective = harness.Bypass
		}
	}
	if _, err := harness.JobMode(p.kind, p.tier, pod, false); err != nil {
		p.refused = err
	}
	return p
}

// codexThreadOK says an id is a dispatcher's or Codex's session id, safe
// in a file's name.
func codexThreadOK(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == '-') {
			return false
		}
	}
	return true
}

// newSessionID is a new conversation's id, as the kernel's uuid is.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// dispatcherCmd runs the dispatcher's client as the session id, the text
// on its standard input; what it printed, and whether it ran well.
func (c *command) dispatcherCmd(id, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(c.ctx, "dispatcher", args...)
	cmd.Env = append(os.Environ(), "DISPATCHER_SESSION="+id)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), err
}

// retried runs f until it works, twelve times at most, turnWait apart: a
// dispatcher that is restarting is waited for, a minute at most.
func (c *command) retried(f func() error) error {
	var err error
	for i := 0; i < 12; i++ {
		if err = f(); err == nil {
			return nil
		}
		select {
		case <-time.After(turnWait):
		case <-c.ctx.Done():
			return c.ctx.Err()
		}
	}
	return err
}

// codexMessageRun is a message run on Codex, or the answer that it is
// refused.
func (c *command) codexMessageRun(msg, session string, p turnPlan) error {
	id := session
	if id == "" {
		id = newSessionID()
	}
	if !codexThreadOK(id) {
		return fmt.Errorf("%q is not a session's id", id)
	}
	// Refused: the message is taken and answered with why, so that its
	// sender is told; nothing starts on the first harness instead.
	refuse := func(refused error) error {
		var text string
		if err := c.retried(func() (err error) {
			text, err = c.dispatcherCmd(id, "", "take", "--message", msg, "--how", "start")
			return err
		}); err != nil {
			return fmt.Errorf("message %s could not be taken: %v", msg, err)
		}
		if strings.TrimSpace(text) == "" {
			fmt.Fprintf(c.stdout, "cmem turn: message %s was taken already; nothing to do\n", msg)
			return nil
		}
		why := fmt.Sprintf("Not done: the run for this message was not started. %v", refused)
		if err := c.retried(func() error { _, err := c.dispatcherCmd(id, why, "answer", msg, "-", "--failed"); return err }); err != nil {
			return fmt.Errorf("the refusal could not be sent as the answer: %v", err)
		}
		return refused
	}
	if p.refused != nil {
		return refuse(p.refused)
	}
	home := codexHome(c.getenv)
	set, _ := modeltier.Parse(c.getenv("AGENT_TIERS"))
	// One writer: a session open somewhere gets the message there; this
	// run is not needed.
	if p.keptDir != "" {
		if err := os.MkdirAll(p.keptDir, 0o750); err != nil {
			return err
		}
		lock, err := os.OpenFile(filepath.Join(p.keptDir, id+".lock"), os.O_RDWR|os.O_CREATE, 0o640)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			held, _ := os.ReadFile(lock.Name())
			fmt.Fprintf(c.stderr, "cmem turn: %s is open already, in %s. Leave it there first.\n", id, strings.TrimSpace(string(held)))
			return &exitCode{3}
		}
		host, _ := os.Hostname()
		_ = lock.Truncate(0)
		_, _ = lock.WriteAt([]byte(fmt.Sprintf("pod %s, as %s, for message %s, since %s\n", host, orUnknown(c.getenv("AGENT_NAME")), msg, time.Now().UTC().Format("2006-01-02 15:04 UTC"))), 0)
	}
	if p.keptDir != "" && p.thread == "" && !p.other && session != "" {
		if b, err := os.ReadFile(filepath.Join(p.keptDir, session+".thread")); err == nil {
			p.thread = strings.TrimSpace(string(b))
		}
	}
	// The conversation it goes on in, where one is kept.
	var conv harness.CodexConversation
	if p.thread != "" && !p.other {
		conv, _ = harness.FindCodexConversation(home, p.thread)
	}
	unkept := ""
	if session != "" && conv.File == "" {
		switch {
		case p.other:
			unkept = "it was a conversation of the other harness, and a conversation is not continued in another"
		case p.keptDir == "":
			unkept = "this installation keeps no conversations of its jobs"
		default:
			unkept = "this installation keeps its jobs' conversations and this one was not found"
		}
		fmt.Fprintf(c.stderr, "cmem turn: %s has no conversation %s here (%s); the message is read in a new one under that id\n", orUnknown(c.getenv("AGENT_NAME")), session, unkept)
	}
	// Its model and effort: the tier's it was asked for; on a
	// conversation with none asked, the conversation's model; else its
	// entry's tier's. The effort: the run's (TASK_EFFORT), else the
	// tier's, else the entry's.
	tier := p.tier
	if tier == "" && conv.File == "" {
		tier = c.getenv("AGENT_TIER")
	}
	model, effort, _ := set.Resolve(tier)
	if tier == "" {
		model, effort = conv.Model, ""
		if t := c.getenv("AGENT_TIER"); set.Harness(t) == harness.Codex {
			_, effort, _ = set.Resolve(t)
		}
	}
	if e := c.getenv("TASK_EFFORT"); e != "" {
		effort = e
	} else if effort == "" {
		effort = c.getenv("AGENT_EFFORT")
	}
	// Its scope (ADR 0111): the item's, else the conversation's.
	scope := c.getenv("TASK_SCOPE")
	scopeFile := ""
	if p.keptDir != "" {
		scopeFile = filepath.Join(p.keptDir, id+".scope")
	}
	if scope == "" && scopeFile != "" && conv.File != "" {
		if b, err := os.ReadFile(scopeFile); err == nil {
			if v := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]); strings.HasPrefix(v, "repo:") && strings.Contains(v, "/") && !strings.Contains(v, ",") {
				scope = v
			}
		}
	}
	resume := ""
	if conv.File != "" {
		resume = p.thread
	}
	// The start, made before the message is taken: one that cannot be
	// made is answered as refused, not left taken.
	args, err := harness.CodexExec{Model: model, Effort: effort, Resume: resume}.Args()
	if err != nil {
		return refuse(fmt.Errorf("its start on Codex could not be made: %v", err))
	}
	// The message, taken: from now it is this session's.
	var text string
	if err := c.retried(func() (err error) {
		text, err = c.dispatcherCmd(id, "", "take", "--message", msg, "--how", "start")
		return err
	}); err != nil {
		return fmt.Errorf("message %s could not be taken: %v", msg, err)
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintf(c.stdout, "cmem turn: message %s was taken already; nothing to do\n", msg)
		return nil
	}
	text = strings.TrimRight(text, "\n")
	if scope != "" && scopeFile != "" {
		if err := writeAtomic(scopeFile, []byte(scope+"\n")); err != nil {
			fmt.Fprintln(c.stderr, "cmem turn: the conversation's scope could not be kept beside it")
		}
	}
	if unkept != "" {
		text = "(This message is for an earlier conversation of yours that is not here: " + unkept + ". You have nothing of what you said or did in it; the message is all there is to go on. Where the message alone does not say what to do, for example a yes or a go-ahead to something you cannot see, do not guess and do not act: answer by asking its sender to say it in full.)\n\n" + text
	}
	dir := conv.Dir
	if st, err := os.Stat(dir); dir == "" || err != nil || !st.IsDir() {
		dir, _ = os.Getwd()
	}
	fmt.Fprintf(c.stdout, "cmem turn: message %s for %s, on Codex, in %s, %s%s\n", msg, id, dir, orDefault(model, "Codex's default model"), map[bool]string{true: ", effort " + effort}[effort != ""])
	// Where the pod's deny rules are held less far on Codex than they
	// read, the run's log says so (decision 9).
	for _, note := range harness.PodFromEnv(c.getenv).CodexNotes() {
		fmt.Fprintf(c.stderr, "agent: %s\n", note)
	}
	started := time.Now().UTC()
	cmd := exec.CommandContext(c.ctx, "codex", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(text + "\n")
	cmd.Env = harness.CodexEnviron(os.Environ())
	// The session is named to the hook alone; the image's managed
	// settings keep DISPATCHER_HOOK_SESSION from Codex's commands
	// (ADR 0148, decision 7).
	cmd.Env = append(cmd.Env, "DISPATCHER_HOOK_SESSION="+id, "DISPATCHER_SESSION="+id, "DISPATCHER_SESSION_KIND=headless")
	if scope != "" {
		cmd.Env = append(cmd.Env, "CMEM_SCOPE="+scope)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("codex did not start: %v", err)
	}
	// Its stream, read as it comes: the conversation Codex makes is kept
	// for the session at once, before the run can be cut.
	var out bytes.Buffer
	sc := bufio.NewScanner(io.TeeReader(pipe, &out))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	keptThread := resume != ""
	for sc.Scan() {
		if keptThread || p.keptDir == "" {
			continue
		}
		var e struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type == "thread.started" && codexThreadOK(e.ThreadID) {
			keptThread = true
			if err := writeAtomic(filepath.Join(p.keptDir, id+".thread"), []byte(e.ThreadID+"\n")); err != nil {
				fmt.Fprintf(c.stderr, "cmem turn: the conversation %s is not kept for session %s: %v\n", e.ThreadID, id, err)
			}
		}
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(c.stderr, "cmem turn: Codex's stream was read only in part: %v\n", err)
	}
	_, _ = io.Copy(&out, pipe)
	runErr := cmd.Wait()
	t := harness.ReadCodexExec(out.Bytes(), time.Now())
	failed := runErr != nil || t.Failed
	// What it used, as a routine's run records it (run.usage).
	use, basis := codexRunUse(home, t, conv.Total)
	used := runUsage{Agent: c.getenv("AGENT_NAME"), Pod: c.podName(), Routine: "message", Task: c.getenv("TASK_ID"), Message: msg, Session: id,
		Started: started, Ended: time.Now().UTC(), Outcome: "done", Tokens: map[string]int64{}, HarnessName: string(harness.Codex)}
	used.Effort, used.Kind = orDefault(effort, Unknown), runKind(c.getenv("TASK_KIND"))
	a := attempt{failed: failed}
	if len(use) > 0 {
		a.usage, _ = json.Marshal(use)
		a.basis = basis
	}
	used.add(orDefault(model, "unknown"), a)
	c.runTiers(&used)
	if failed {
		used.Outcome = "not finished"
		used.Error = oneLineOf(t.Error, 300)
	}
	c.emitUsage(used)
	// The answer: its last words, or why it failed. A stop at the plan's
	// usage limit says so in Codex's words, which the dispatcher reads
	// (ADR 0067).
	result := strings.TrimSpace(t.Result)
	if t.Failed && t.Error != "" {
		result = strings.TrimSpace(t.Error + "\n\n" + result)
	}
	if result == "" {
		tail := stderr.String()
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		result = "(The run started for this message ended without an answer: " + strings.Join(strings.Fields(tail), " ") + ")"
	}
	if strings.HasSuffix(unkept, "was not found") || strings.HasPrefix(unkept, "it was a conversation") {
		result += "\n\n(Written without the conversation this message was for: " + unkept + ".)"
	}
	answer := []string{"answer", msg, "-"}
	if failed {
		answer = append(answer, "--failed")
	}
	if err := c.retried(func() error { _, err := c.dispatcherCmd(id, result, answer...); return err }); err != nil {
		return fmt.Errorf("the answer could not be sent: %v", err)
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return &exitCode{ee.ExitCode()}
		}
		return runErr
	}
	return nil
}

// exitCode ends the command with a code of its own, said by nothing more.
type exitCode struct{ code int }

func (e *exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }

func writeAtomic(path string, data []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func orUnknown(s string) string { return orDefault(s, "?") }

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// oneLineOf is text on one line, cut to n bytes.
func oneLineOf(text string, n int) string {
	s := strings.Join(strings.Fields(text), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
