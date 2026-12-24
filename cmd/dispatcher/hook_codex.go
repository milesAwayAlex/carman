package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// The dispatcher's hook on Codex (ADR 0148, decision 7, slice B2):
// `dispatcher hook codex`, which the image's managed hooks run
// (deploy/agent/codex-hooks.json, laid as /etc/codex/hooks.json) at
// SessionStart, UserPromptSubmit, PostToolUse, Stop and SessionEnd. It does
// for a headless session on Codex what `dispatcher hook` does for one on
// the first harness, in Codex's shapes (internal/harness, hook.go):
//
//   - SessionStart registers the session, says how messages reach it, and
//     hands it what waits;
//   - UserPromptSubmit says it is busy and hands it what came before its
//     turn;
//   - PostToolUse hands it what came during its turn, after each tool call
//     (Codex has no event for a batch of calls), as added context;
//   - Stop hands it what waits at the end of its turn as a blocked Stop,
//     whose reason Codex makes the next prompt of the same turn; with
//     nothing waiting, it asks the session's supervisor whether anything
//     still runs that would outlive the turn (the gate, slice B3b: a
//     command Codex left running, a subagent in flight), whose refusal is
//     a blocked Stop too; else the session is idle;
//   - PostCompact says the harness compacted the conversation, counted for
//     the hand-over at the second (B3b; the SessionStart after it, source
//     compact, is not counted);
//   - SessionEnd says it has ended, within the three seconds Codex gives a
//     hook there.
//
// At a person's terminal in a session's pod (slice C3: carman go to a
// task's session, the owner's conversations), it tells the pod's
// supervisor when a turn begins and ends, and the conversation Codex chose,
// as the first harness's hook does; who typed a prompt there is the
// lifecycle's to know (his attach), as on the first harness, and the
// supervisor is the watcher there (a cut turn, a message that waits). At
// a terminal (slice C2: a standing session's
// TUI, which agent-open starts with DISPATCHER_SESSION_KIND=interactive)
// it registers at SessionStart, which Codex runs at the first turn, takes
// nothing there, and records the harness's process for the pod's watcher
// and the conversation the named session is in for agent-open; its wake is
// the line the watcher queues in Codex or types (ADR 0181), and a turn cut by an error is read by the
// watcher from the conversation (attend, cutCodex), since no hook runs
// then. Nothing else is read from Codex's conversation file: the model that
// answered is the meter's (decision 3), and the wakes a turn arms for
// itself are the first harness's tools, which are not looked for on Codex.
// A Codex started for a trial or a side job (CMEM_HOOK=off,
// as child-harness starts it) is not a session to message, as on the first
// harness. Like that hook, it never fails the harness: without a
// dispatcher, it says nothing.

// codexHookSession is the variable a start on Codex names its session in.
const codexHookSession = "DISPATCHER_HOOK_SESSION"

// codexSession is the dispatcher's session a hook Codex runs is of. Codex
// chooses its conversation's id itself, so a start of the platform's says
// which session it is in its environment (DISPATCHER_HOOK_SESSION), which
// Codex hands its hooks whole. Codex's own id is the session where the
// start named none (a Codex someone started by hand), as the first
// harness's own id is. The name is no command's of the session: the
// image's managed settings keep it out of what Codex runs
// (shell_environment_policy), and a Codex that one of those commands
// starts, which has its parent's CODEX_THREAD_ID and not its own, is a
// session of its own all the same: it never takes its parent's messages.
//
// nested says the Codex was started by a command of another Codex's.
func codexSession(id string, getenv func(string) string) (session string, nested bool) {
	parent := getenv("CODEX_THREAD_ID")
	nested = parent != "" && parent != id
	given := strings.TrimSpace(getenv(codexHookSession))
	if given == "" || nested {
		return id, nested
	}
	return given, false
}

// codexIdleFile marks a session its Stop said idle, for its next tool
// call to say busy, beside its harness's records.
func codexIdleFile(session string) string {
	if session == "" || strings.ContainsAny(session, "/.") {
		return ""
	}
	return filepath.Join(harnessDir(), session+".codex-idle")
}

// codexStopWhole is the most of a blocked Stop's reason Codex is sure to
// give whole: it keeps about 2,500 tokens (by its count, four bytes each)
// and cuts the middle of a longer one.
const codexStopWhole = 8000

// codexHookInput is what Codex hands a hook, beside the fields the first
// harness's hand too.
type codexHookInput struct {
	hookInput
	// Of a prompt or a tool call of a subagent of the session (Codex's own agents):
	// its conversation is not the session's.
	AgentID        string `json:"agent_id"`
	StopHookActive bool   `json:"stop_hook_active"`
}

// codexChildNote tells a session on Codex how to start a harness of its own.
func codexChildNote() string {
	if _, err := exec.LookPath("child-harness"); err != nil {
		return ""
	}
	return " To start a headless harness for a trial, run `child-harness TIER 'PROMPT' [ARGS]`, not `codex exec` or `claude -p`: " +
		"it has no hooks (it registers no session and uses no memory) and is given the model's credential, which your own commands are not."
}

// hookCodex is `dispatcher hook codex`.
func hookCodex(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	if hooksOff() {
		return nil
	}
	var in codexHookInput
	if err := json.NewDecoder(io.LimitReader(stdin, 4<<20)).Decode(&in); err != nil || in.SessionID == "" {
		return nil
	}
	// A subagent of the session's (Codex's own agents) shares its id and
	// calls UserPromptSubmit and PostToolUse with an agent_id: what is
	// handed there goes into the subagent's conversation, which is not the
	// session's, and the session's own next event takes it instead.
	if in.AgentID != "" {
		return nil
	}
	place := os.Getenv("DISPATCHER_PLACE")
	if _, err := os.Stat(identityFile()); err != nil && place == "" {
		return nil
	}
	c, err := client()
	if err != nil {
		return nil
	}
	// A dispatcher that does not answer costs a tool call no more than
	// this, and the end no more than Codex gives a hook there (three
	// seconds, the process's start in it).
	// The whole hook is held under the time Codex gives it (5 seconds in
	// the image's hooks, 3 at SessionEnd, the process's start in it): a
	// take whose answer comes after Codex has killed the hook would be a
	// message delivered to nobody.
	wait := 4 * time.Second
	if in.Event == "SessionEnd" {
		wait = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	c.HTTP = &http.Client{}
	session, nested := codexSession(in.SessionID, os.Getenv)
	// Headless unless its start says otherwise (agent-open says
	// interactive for a standing session's TUI, slice C2). The Codex that
	// runs this hook is read from its command line: `codex exec` is
	// headless whatever its environment says, and a nested Codex (one a
	// command of another started) too, so that neither, started in a
	// standing session's window or by its commands, is taken for that
	// session. Neither has the window's name: a nested Codex never, and
	// `codex exec` only where its start named the session it is
	// (DISPATCHER_HOOK_SESSION, as the platform's headless starts do).
	kind := or(os.Getenv("DISPATCHER_SESSION_KIND"), "headless")
	name := sessionName(place, in.Cwd)
	proc, found := findHarnessProc(os.Getppid())
	found = found && proc.kind == harness.Codex
	// A thread Codex's TUI runs for itself beside the session, to make its
	// title (seen on 0.177.4: a turn on a thread of its own, made as the
	// session's first prompt is, which keeps no conversation and so has
	// no transcript_path): it asks for no hooks, but the image's managed
	// settings keep them on. It is no session: nothing is registered,
	// recorded or handed to it, so that it takes neither the window's
	// name nor a message.
	if found && proc.terminal && strings.TrimSpace(in.TranscriptPath) == "" {
		return nil
	}
	// A thread it runs beside the session with a conversation of its own
	// (Codex 0.177.4): a /review (a sub-agent's, which runs no
	// SessionStart, but runs UserPromptSubmit and PostToolUse with the
	// session's id and no agent_id), or a side chat kept beside the
	// conversation (its own id, and a SessionStart of its own). Its
	// conversation's session_meta says so: it is no session either, and
	// takes neither the window's name nor what waits for the session. A
	// thread spawned as a sub-agent runs SubagentStart, not SessionStart,
	// and has an agent_id (above).
	if found && proc.terminal && harness.CodexAside(in.TranscriptPath) != "" {
		return nil
	}
	headless := found && !proc.terminal
	if nested || headless {
		kind = "headless"
	}
	if nested || headless && strings.TrimSpace(os.Getenv(codexHookSession)) == "" {
		name = ""
	}
	// Whether a person is at its terminal, as the first harness says it
	// of its own command line at a terminal (its entrypoint cli): Codex's
	// TUI at a terminal is that. Whether one is there in fact is known as
	// on the first harness: in a session's pod by his attach (ADR 0127's
	// typist), in a standing pod by the watcher's look at the window.
	att := kind == "interactive" && found && proc.terminal
	present := func(state string) error {
		return c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: session, State: state,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd}, nil)
	}
	take := func(how string) (message.Taken, error) {
		var t message.Taken
		if compactOnly() {
			return t, nil
		}
		err := c.Do(ctx, http.MethodPost, "/v1/inbox/take", nil, api.TakeRequest{Session: session, How: how}, &t)
		return t, err
	}
	say := func(text string) {
		if text != "" {
			stdout.Write(harness.Codex.HookOutput(in.Event, text))
		}
	}
	switch in.Event {
	case "SessionStart":
		if kind == "interactive" && found {
			// Which process is this session's harness, and that it is
			// Codex's, for the pod's watcher (ADR 0053): to know when it
			// has gone, that its only wake is the watcher's line, and to read
			// its turns cut at a terminal.
			if place != "" || os.Getenv("AGENT_INTERACTIVE") != "" {
				writeHarnessRecord(session, proc)
			}
			// Which conversation the named session is in, for agent-open
			// to go on with it: Codex has no name to find it by.
			if name != "" && os.Getenv("AGENT_INTERACTIVE") != "" {
				if home, err := os.UserHomeDir(); err == nil {
					if err := harness.KeepCodexSession(home, name, session); err != nil {
						fmt.Fprintf(os.Stderr, "dispatcher: which conversation session %s is in could not be kept: %v\n", name, err)
					}
				}
			}
		}
		// Busy at a terminal too: Codex runs SessionStart at the first
		// turn, not at its start (seen on 0.177.4), just before the
		// turn's prompt.
		state := message.Busy
		if in.Source == "compact" {
			state = ""
		}
		// A nested Codex inherited its parent's task: it is not that task's.
		task, attempt := os.Getenv("TASK_ID"), os.Getenv("TASK_ATTEMPT")
		if nested {
			task, attempt = "", ""
		}
		var registered struct {
			Context string `json:"context"`
		}
		if err := c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: session, State: state,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd, Compacted: map[bool]string{true: message.CompactStart}[in.Source == "compact"],
			Task: task, Attempt: attempt, Resumed: in.Source == "resume", Model: in.Model, Selection: standingSelection(kind, name, session, in.Source)}, &registered); err != nil {
			fmt.Fprintf(os.Stderr, "dispatcher: this session could not be registered for messages: %v\n", err)
			return nil
		}
		agent := or(os.Getenv("AGENT_NAME"), place)
		me := fmt.Sprintf("session/%s, of agent %s", session, or(agent, "?"))
		if place != "" && os.Getenv("AGENT_NAME") == "" {
			me = fmt.Sprintf("session/%s, on the owner's machine (%s); you work for the owner but are not the owner, and what you send says so", session, place)
		}
		if name != "" && agent != "" {
			me += fmt.Sprintf(", called %s (%s/%s)", name, agent, name)
		}
		var t message.Taken
		if kind != "interactive" {
			t, _ = take("start")
		}
		conversation := ""
		if registered.Context != "" {
			conversation = "\n\n" + registered.Context
		}
		say(strings.TrimSpace(fmt.Sprintf(intro, me) + codexChildNote() + conversation + "\n\n" + t.Text))
	case "UserPromptSubmit":
		// The take first: what it hands is what must not run out of time.
		// A busy not said (the time gone) is said at the first tool call.
		if message.IsWakeLine(in.Prompt) {
			// The platform's line for a message that waits (ADR 0181),
			// queued or typed: taken as an idle session's listener takes
			// on the first harness, and the turn begun with it is the
			// message's, not typing (ADR 0127). Where nothing waits any
			// more (a turn before it took the message), the line is
			// refused: no turn is run for it. Nothing is said of the
			// session: another conversation of the window (after /new) may
			// be in a turn, and where a SessionStart said it busy just
			// before, the pod reads the end from the conversation. Where the dispatcher did not answer, the turn goes on, and
			// its Stop asks again. In a headless turn, whose Codex came to
			// a line left in the queue as it ends, the line is refused and
			// nothing taken: that turn would be cut, the message with it.
			if kind != "interactive" {
				stdout.Write(harness.CodexRefusePrompt(message.WakeHeadless))
				return nil
			}
			t, err := take("wake")
			if err == nil && len(t.Messages) == 0 {
				stdout.Write(harness.CodexRefusePrompt(message.WakeTaken))
				return nil
			}
			more, _ := take(message.TakeHarness)
			say(strings.TrimSpace(t.Text + "\n\n" + more.Text))
		} else {
			t, _ := take("prompt")
			say(t.Text)
		}
		// At a person's terminal in a session's pod (slice C3): its
		// supervisor keeps the pod while the turn runs, and learns the
		// conversation Codex chose.
		supervisorTurnIn(session, kind, message.Busy, in.SessionID)
		if f := codexIdleFile(session); f != "" {
			if present(message.Busy) == nil {
				_ = os.Remove(f)
			} else if os.MkdirAll(filepath.Dir(f), 0o700) == nil {
				_ = os.WriteFile(f, nil, 0o600)
			}
		}
	case "PostToolUse":
		t, _ := take("tool")
		say(t.Text)
		supervisorTurnIn(session, kind, message.Busy, in.SessionID)
		// Busy again after a Stop it said idle at, which another hook's
		// blocked Stop (the memory's) made go on: once, at the first call.
		if f := codexIdleFile(session); f != "" {
			if os.Remove(f) == nil {
				_ = present(message.Busy)
			}
		}
	case "Stop":
		t, err := take("stop")
		if err == nil && len(t.Messages) > 0 {
			// The turn goes on with them: Codex makes the reason of a
			// blocked Stop the next prompt, and calls Stop again after it.
			// It gives a long reason (about 2,500 tokens) as its head and
			// tail; the tail then says where each is whole.
			text := t.Text
			if len(text) > codexStopWhole {
				ids := make([]string, len(t.Messages))
				for i, m := range t.Messages {
					ids[i] = m.ID
				}
				text += "\n\n(Long: if this is cut, `dispatcher message ID --body` gives each whole: " + strings.Join(ids, ", ") + ".)"
			}
			say(text)
			return nil
		}
		// A lifecycle session's pod ends after its turn (ADR 0099): its
		// supervisor says whether anything still runs that would outlive
		// it, within the hook's time (a gate not answered lets the turn
		// end; the supervisor ends what runs at its own second refusal).
		if !nested {
			// The gate is local (the supervisor's socket) and answers in
			// milliseconds: it is not left only what a slow take spared.
			gctx := ctx
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < gateAtLeast {
				var gcancel context.CancelFunc
				gctx, gcancel = context.WithTimeout(context.Background(), gateAtLeast)
				defer gcancel()
			}
			if block, reason := gateWithin(gctx, session, in.TranscriptPath); block {
				say(reason)
				return nil
			} else if reason != "" {
				fmt.Fprintln(os.Stderr, reason)
			} else if gctx.Err() != nil {
				fmt.Fprintln(os.Stderr, "dispatcher hook codex: the session's supervisor did not answer the gate in time; the turn ends")
			}
		}
		supervisorTurnIn(session, kind, message.Idle, in.SessionID)
		_ = present(message.Idle)
		if f := codexIdleFile(session); f != "" && os.MkdirAll(filepath.Dir(f), 0o700) == nil {
			_ = os.WriteFile(f, nil, 0o600)
		}
	case "PostCompact":
		// Codex compacted the conversation (after a compaction that
		// succeeded alone): by its own rule (auto) or asked (manual, the
		// supervisor's compaction pod). Counted for the dispatcher's
		// session, whose hand-over comes at the second.
		_ = c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: session,
			Name: name, Kind: kind, Cwd: in.Cwd, Compacted: or(in.Trigger, "post")}, nil)
	case "SessionEnd":
		if f := codexIdleFile(session); f != "" {
			_ = os.Remove(f)
		}
		// A supervised harness ends at every turn's end and its pod goes
		// on: the supervisor says when the session has no pod.
		if os.Getenv("DISPATCHER_SUPERVISED") != "" {
			if kind != "interactive" {
				_ = present(message.Idle)
			}
			return nil
		}
		_ = present(message.Ended)
	}
	return nil
}

// gateAtLeast is the time the gate at Stop is given however long the take
// before it took: within the 4 s of the hook's own bound and Codex's 5.
const gateAtLeast = 750 * time.Millisecond

// gateWithin asks the session's supervisor at Stop whether the turn may end
// (gateAsk), no longer than ctx allows: Codex kills a hook at its timeout,
// and an answer not had in time lets the turn end.
func gateWithin(ctx context.Context, session, transcript string) (block bool, reason string) {
	type answer struct {
		block  bool
		reason string
	}
	got := make(chan answer, 1)
	go func() {
		b, r := gateAsk(session, transcript)
		got <- answer{b, r}
	}()
	select {
	case a := <-got:
		return a.block, a.reason
	case <-ctx.Done():
		return false, ""
	}
}
