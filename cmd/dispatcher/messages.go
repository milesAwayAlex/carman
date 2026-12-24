package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/lifecycle/supervisor"
	"carman/internal/dispatch/message"
)

// Messaging (ADR 0045): the commands a session runs through its shell, the
// owner runs from the laptop (scripts/deploy.sh CONTEXT dispatch ...), and
// the harness's hooks run to carry messages into a running session.

// identityFile is where an agent's pod has the token the cluster made for it
// to show the dispatcher.
func identityFile() string {
	if f := os.Getenv("DISPATCHER_IDENTITY"); f != "" {
		return f
	}
	return "/var/run/secrets/dispatcher/token"
}

// client is the dispatcher's client as whoever this is: the pod's own
// token if it has one, else DISPATCHER_TOKEN.
func client() (*api.Client, error) {
	c := &api.Client{URL: os.Getenv("DISPATCHER_URL"), Token: os.Getenv("DISPATCHER_TOKEN")}
	if b, err := os.ReadFile(identityFile()); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		c.Token = strings.TrimSpace(string(b))
		c.TokenFile = identityFile() // read again at each call: the cluster replaces it
	}
	if c.URL == "" || c.Token == "" {
		return nil, errors.New("set DISPATCHER_URL, and DISPATCHER_TOKEN or a token for the dispatcher at DISPATCHER_IDENTITY")
	}
	return c, nil
}

// session is the session this command runs in, as its SessionStart hook
// told the shell, or as given.
func session(flags map[string][]string) string {
	// The hook puts the session's id in the shell; where the shell did not
	// take it (seen in a session resumed on the owner's machine, 2.1.326),
	// the harness's own variable says it. On Codex the start gives it; a
	// Codex started with none is a session under its own id (hookCodex),
	// which it gives its commands.
	return one(flags, "session", or(os.Getenv("DISPATCHER_SESSION"), or(os.Getenv("CLAUDE_CODE_SESSION_ID"), os.Getenv("CODEX_THREAD_ID"))))
}

// text is the words after the command, or what is on stdin when they are "-".
func text(words []string) (string, error) {
	if len(words) == 1 && words[0] == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		return string(b), err
	}
	return strings.Join(words, " "), nil
}

func messages(ctx context.Context, c *api.Client, cmd string, pos []string, flags map[string][]string) error {
	me := session(flags)
	switch cmd {
	case "whoami":
		var out map[string]any
		if err := c.Do(ctx, http.MethodGet, "/v1/whoami", nil, nil, &out); err != nil {
			return err
		}
		fmt.Printf("role %v, agent %v, pod %v, session %s\n", out["role"], out["agent"], out["pod"], or(me, "(none)"))
		return nil
	case "peers":
		var ps []message.Peer
		q := url.Values{}
		if v := one(flags, "since", ""); v != "" {
			q.Set("since", v)
		}
		if _, ok := flags["all"]; ok {
			q.Set("all", "yes")
		}
		if err := c.Do(ctx, http.MethodGet, "/v1/peers", q, nil, &ps); err != nil {
			return err
		}
		for _, p := range ps {
			fmt.Println(peerLine(p, me))
		}
		return nil
	case "send", "reply":
		if len(pos) < 2 {
			return fmt.Errorf("say: %s %s 'TEXT' (or - to read it from stdin)", cmd, map[string]string{"send": "TO", "reply": "MESSAGE-ID"}[cmd])
		}
		body, err := text(pos[1:])
		if err != nil {
			return err
		}
		again := has(flags, "again-after-limit")
		req := api.SendRequest{To: pos[0], Body: body, Answers: one(flags, "answers", ""), Session: me, AgainAfterLimit: again, At: one(flags, "at", ""), Kind: one(flags, "kind", "")}
		if cmd == "reply" {
			req.To, req.Answers = "", pos[0]
		}
		if req.At != "" && req.Answers != "" {
			return errors.New("--at is for send TO 'TEXT': an answer is sent now")
		}
		var res message.Result
		if err := c.Do(ctx, http.MethodPost, "/v1/messages", nil, req, &res); err != nil {
			return err
		}
		if res.State == "waiting" {
			res = settle(ctx, c, res, one(flags, "wait", "4s"))
		}
		fmt.Printf("%s %s: %s\n", res.ID, res.State, res.Detail)
		if res.State == "refused" {
			os.Exit(4)
		}
		return nil
	case "timed":
		if len(pos) == 2 && pos[0] == "cancel" {
			var t message.Timed
			if err := c.Do(ctx, http.MethodPost, "/v1/timed/"+url.PathEscape(pos[1])+"/cancel", url.Values{"session": {me}}, nil, &t); err != nil {
				return err
			}
			fmt.Printf("%s cancelled: it was to be sent to %s at %s\n", t.ID, t.To, t.At.UTC().Format("2006-01-02 15:04:05 UTC"))
			return nil
		}
		if len(pos) != 0 {
			return errors.New("say: timed (the messages of yours that wait for their time), or timed cancel ID")
		}
		var ts []message.Timed
		if err := c.Do(ctx, http.MethodGet, "/v1/timed", url.Values{"session": {me}}, nil, &ts); err != nil {
			return err
		}
		if len(ts) == 0 {
			fmt.Println("no message waits for its time")
		}
		for _, t := range ts {
			fmt.Println(timedLine(t, time.Now()))
		}
		return nil
	case "lift":
		if len(pos) != 1 {
			return errors.New("say: lift SENDER (the address a held message's reason names)")
		}
		var out map[string]int
		if err := c.Do(ctx, http.MethodPost, "/v1/senders/lift", nil, api.LiftRequest{Sender: pos[0]}, &out); err != nil {
			return err
		}
		fmt.Printf("lifted the limit on %s; %d held message(s) started\n", pos[0], out["started"])
		return nil
	case "message":
		if len(pos) != 1 {
			return errors.New("say: message ID")
		}
		var st message.Status
		if err := c.Do(ctx, http.MethodGet, "/v1/messages/"+url.PathEscape(pos[0]), nil, nil, &st); err != nil {
			return err
		}
		m := st.Message
		// For a program: the body as it was sent, or who sent it.
		if _, ok := flags["body"]; ok {
			fmt.Print(m.Body)
			return nil
		}
		if _, ok := flags["from"]; ok {
			fmt.Printf("%s %s %s\n", m.From, or(m.Agent, "-"), or(m.Name, "-"))
			return nil
		}
		sent := "sent"
		if st.State == "timed" || st.State == "cancelled" {
			sent = "asked for" // a message at a time, not sent yet
		}
		fmt.Printf("%s, from %s to %s (%s), %s %s: %s\n", m.ID, m.From, or(m.To, m.Given), st.State, sent, m.Sent.UTC().Format(time.RFC3339), m.Body)
		for _, e := range st.Events {
			fmt.Printf("  %d  %s  %-18s %s\n", e.Seq, e.Time.UTC().Format(time.RFC3339), e.Type, e.Data)
		}
		if st.TaskNow != "" {
			fmt.Printf("  task now: %s\n", st.TaskNow)
		}
		for _, a := range st.Answers {
			fmt.Printf("  answered by %s (%s), %s: %s\n", a.From, a.ID, a.Sent.UTC().Format(time.RFC3339), a.Body)
		}
		return nil
	case "inbox":
		var items []message.InboxItem
		if err := c.Do(ctx, http.MethodGet, "/v1/inbox", url.Values{"session": {me}}, nil, &items); err != nil {
			return err
		}
		if len(items) == 0 {
			fmt.Println("nothing unread")
		}
		var ids []string
		for _, it := range items {
			how := "not delivered yet"
			if it.Delivered != nil {
				how = "delivered to " + it.Delivered.Session + " (" + it.Delivered.How + ")"
			}
			fmt.Printf("%s  from %s%s  %s  [%s]\n  %s\n", it.ID, it.From, prefixed(" re ", it.Answers), it.Sent.UTC().Format(time.RFC3339), how, strings.ReplaceAll(it.Body, "\n", "\n  "))
			ids = append(ids, it.ID)
		}
		if _, ok := flags["read"]; ok && len(ids) > 0 {
			return markRead(ctx, c, me, ids)
		}
		return nil
	case "read":
		if len(pos) == 0 {
			return errors.New("say: read MESSAGE-ID...")
		}
		return markRead(ctx, c, me, pos)
	case "watch":
		if len(pos) != 1 {
			return errors.New("say: watch SESSION (you are told once, by a message, when it next goes idle)")
		}
		var out map[string]string
		if err := c.Do(ctx, http.MethodPost, "/v1/watch", nil, api.WatchRequest{Session: me, Target: pos[0]}, &out); err != nil {
			return err
		}
		fmt.Printf("watching %s (%s): a message tells you when it next goes idle\n", pos[0], out["watch"])
		return nil
	case "take":
		// What a run started for a message hands its harness.
		var t message.Taken
		req := api.TakeRequest{Session: me, How: one(flags, "how", "start"), IDs: flags["message"]}
		if err := c.Do(ctx, http.MethodPost, "/v1/inbox/take", nil, req, &t); err != nil {
			return err
		}
		fmt.Print(t.Text)
		return nil
	case "answer":
		if len(pos) < 1 {
			return errors.New("say: answer MESSAGE-ID [TEXT | -]")
		}
		body, err := text(pos[1:])
		if err != nil {
			return err
		}
		var res message.Result
		if err := c.Do(ctx, http.MethodPost, "/v1/messages/"+url.PathEscape(pos[0])+"/answer", nil, api.SendRequest{Body: body, Session: me, Failed: has(flags, "failed")}, &res); err != nil {
			return err
		}
		fmt.Printf("%s %s: %s\n", res.ID, res.State, res.Detail)
		return nil
	case "opening", "closing":
		// Whoever opens (or opens again), closes or forgets a session says
		// so, before or as it does (ADR 0091): the
		// dispatcher knows who speaks by the token; the session the
		// speaker says it is, how, and where from, are as said.
		if len(pos) > 1 {
			return fmt.Errorf("say: %s [NAME] [--agent AGENT] [--of SESSION-ID] [--in POD-OR-JOB] [--how WORDS] [--from WORDS]", cmd)
		}
		req := message.OpeningRequest{Agent: one(flags, "agent", ""), Session: one(flags, "of", ""), BySession: me,
			How: one(flags, "how", ""), From: one(flags, "from", ""), InPod: one(flags, "in", "")}
		if len(pos) == 1 {
			req.Name = pos[0]
		}
		if cmd == "closing" {
			closing := message.ClosingRequest{Agent: req.Agent, Name: req.Name, Session: req.Session, BySession: req.BySession, How: req.How, From: req.From}
			return c.Do(ctx, http.MethodPost, "/v1/sessions/closing", nil, closing, nil)
		}
		return c.Do(ctx, http.MethodPost, "/v1/sessions/opening", nil, req, nil)
	case "session":
		if len(pos) != 1 {
			return errors.New("say: session started|busy|idle|ended [--name N] [--kind K]")
		}
		return c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: me, State: pos[0], Name: one(flags, "name", ""), Kind: one(flags, "kind", "")}, nil)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func markRead(ctx context.Context, c *api.Client, me string, ids []string) error {
	var out struct{ Read []string }
	err := c.Do(ctx, http.MethodPost, "/v1/inbox/read", nil, api.ReadRequest{Session: me, IDs: ids}, &out)
	if len(out.Read) > 0 {
		fmt.Println("read:", strings.Join(out.Read, " "))
	}
	return err
}

// settle waits a moment for a message to a running session to be delivered,
// so that the sender is told so.
func settle(ctx context.Context, c *api.Client, res message.Result, wait string) message.Result {
	d, err := time.ParseDuration(wait)
	if err != nil || d <= 0 {
		return res
	}
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		var st message.Status
		if err := c.Do(ctx, http.MethodGet, "/v1/messages/"+url.PathEscape(res.ID), nil, nil, &st); err != nil {
			return res
		}
		for _, e := range st.Events {
			if e.Type == message.TypeDelivered {
				var d message.Delivery
				_ = json.Unmarshal(e.Data, &d)
				res.State, res.Detail = "delivered", fmt.Sprintf("to %s (%s), %s", d.Session, d.How, e.Time.UTC().Format(time.RFC3339))
				return res
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return res
}

// timedLine is one message that waits for its time, as `timed` shows it.
func timedLine(t message.Timed, now time.Time) string {
	body := strings.Join(strings.Fields(t.Body), " ")
	if r := []rune(body); len(r) > 80 {
		body = string(r[:80]) + "…"
	}
	in := "its time has come"
	if d := t.At.Sub(now); d > 0 {
		in = "in " + d.Round(time.Second).String()
	}
	return fmt.Sprintf("%s  %s (%s)  from %s to %s: %s", t.ID, t.At.UTC().Format("2006-01-02 15:04:05 UTC"), in, t.From, t.To, body)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// hookInput is what the harness gives a hook on stdin.
type hookInput struct {
	SessionID string `json:"session_id"`
	Event     string `json:"hook_event_name"`
	Cwd       string `json:"cwd"`
	// Of SessionStart: startup, resume, clear or compact. Of PostCompact:
	// manual or auto.
	Source  string `json:"source"`
	Trigger string `json:"trigger"`
	// The conversation's record, a file the harness adds to.
	TranscriptPath string `json:"transcript_path"`
	// Of UserPromptSubmit: the prompt. Of PostToolBatch, the calls it
	// ran; of PostToolUse, the one (ADR 0127: what a harness
	// was set to submit of itself).
	Prompt    string          `json:"prompt"`
	ToolCalls []toolCall      `json:"tool_calls"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	// Of SessionStart, in an interactive harness's fresh start (not a
	// resumed one): the model it starts on.
	Model string `json:"model"`
	// What a StopFailure hook is told of the error, by whichever name.
	Error        any `json:"error"`
	ErrorMessage any `json:"error_message"`
	ErrorDetails any `json:"error_details"`
	Reason       any `json:"reason"`
}

// failure is what a StopFailure hook was told ended the turn, in words.
func (in hookInput) failure() string {
	var parts []string
	for _, v := range []any{in.Error, in.ErrorMessage, in.ErrorDetails, in.Reason} {
		switch t := v.(type) {
		case nil:
		case string:
			if t != "" {
				parts = append(parts, t)
			}
		default:
			if b, err := json.Marshal(t); err == nil {
				parts = append(parts, string(b))
			}
		}
	}
	if len(parts) == 0 {
		return "an error of the model's API"
	}
	return strings.Join(parts, ": ")
}

const intro = "You can be written to, and can write to other sessions, to agents by name and to the owner, through the dispatcher's client in your shell: " +
	"`dispatcher peers` (who, and whether each is busy, idle or not running), `dispatcher send TO 'TEXT'`, `dispatcher reply MESSAGE-ID 'TEXT'`, " +
	"`dispatcher inbox`, `dispatcher message ID` (what became of one you sent), `dispatcher watch SESSION` (be told when it next goes idle). " +
	"When you say you will do something at a time, ask for the message that wakes you in the same turn: `dispatcher send --at TIME TO 'TEXT'` " +
	"sends at that time (15:40, a UTC clock time, or 90m from now; TO may be your own session's address), and `dispatcher timed` lists and cancels them; nothing else wakes an idle session at a time. " +
	"A message reaches its addressee whether it is running or not. Messages for you arrive in this conversation as <message> blocks, " +
	"between your tool calls or when you are idle; each says who it is from. You are %s." +
	" If you clone or enter a repository after this session starts, its instructions may be missing. Before working there, read the applicable project instructions (including CLAUDE.md or AGENTS.md) in full, in parts if the output is cut."

// childNote tells a session in an agent's pod how to start a harness of its own.
func childNote() string {
	if _, err := exec.LookPath("child-harness"); err != nil {
		return ""
	}
	return " To start a headless harness for a trial, run `child-harness MODEL 'PROMPT' [ARGS]`, not `claude -p`: " +
		"it has no hooks (it registers no session and uses no memory) and is given the model's credential, which your own commands are not."
}

// hooksOff says whether this harness runs without the image's hooks.
// DISPATCHER_HOOK=on keeps these on where CMEM_HOOK=off switches memory's
// off: the dreamer, which reads memory itself and is written to.
func hooksOff() bool {
	switch os.Getenv("DISPATCHER_HOOK") {
	case "on":
		return false
	case "off":
		return true
	}
	return os.Getenv("CMEM_HOOK") == "off"
}

// compactOnly says whether this harness runs in a session's pod only to
// compact it (ADR 0099: the runner's wake of kind compact, which its
// supervisor tells by TASK_LIFECYCLE). Its one turn reads nothing of what
// waits for the session, and the pod ends after it: the hooks take none
// of it, and it stays for the session's next pod, which a message's wake
// or the session's end routes it to. Taken here, it was lost (seen in
// check-session-life.sh: the child's end, sent as the compaction began,
// was marked delivered to that pod and never answered).
func compactOnly() bool {
	return os.Getenv("DISPATCHER_SUPERVISED") != "" && os.Getenv(runner.EnvLifecycle) == runner.Compact
}

// hook carries messages into a running session (ADR 0045), as a hook of
// the harness: Claude Code's events SessionStart, UserPromptSubmit,
// PostToolBatch, Stop and SessionEnd. With --wait it is the idle waiter, run
// as an asyncRewake Stop hook: it waits for a message and wakes the
// session with it (exit 2, the message on stderr). It never fails the
// harness: without a dispatcher, it says nothing.
func hook(ctx context.Context, flags map[string][]string) error {
	// A harness started for a trial or a side job (CMEM_HOOK=off switches
	// off every hook the agent image installs) is not a session to message.
	if hooksOff() {
		return nil
	}
	var in hookInput
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 4<<20)).Decode(&in); err != nil || in.SessionID == "" {
		return nil
	}
	// Only a pod with its own token for the dispatcher has messages (the
	// shared agent token would be refused at every call), or a session on
	// the owner's machine, with the host role's token (ADR 0049).
	place := os.Getenv("DISPATCHER_PLACE")
	if _, err := os.Stat(identityFile()); err != nil && place == "" {
		return nil
	}
	c, err := client()
	if err != nil {
		return nil
	}
	// A dispatcher that does not answer costs a tool call no more than this.
	c.HTTP = &http.Client{Timeout: 3 * time.Second}
	kind := or(os.Getenv("DISPATCHER_SESSION_KIND"), "headless")
	if (os.Getenv("AGENT_INTERACTIVE") != "" || place != "") && os.Getenv("DISPATCHER_SESSION_KIND") == "" && !unattended() {
		kind = "interactive"
	}
	// Whether a person is at its terminal, as its harness says it, which
	// is what makes a prompt there typed (ADR 0127).
	att := kind == "interactive" && attended()
	name := sessionName(place, in.Cwd)
	present := func(state string) error {
		return c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: in.SessionID, State: state,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd}, nil)
	}
	take := func(how string, wait time.Duration) (message.Taken, error) {
		var t message.Taken
		if compactOnly() {
			return t, nil
		}
		req := api.TakeRequest{Session: in.SessionID, How: how}
		if wait > 0 {
			req.Wait = wait.String()
		}
		err := c.Do(ctx, http.MethodPost, "/v1/inbox/take", nil, req, &t)
		return t, err
	}
	say := func(event, text string) {
		if text == "" {
			return
		}
		out := map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": text}}
		json.NewEncoder(os.Stdout).Encode(out)
	}
	// What the harness wrote into the conversation's record about changing
	// the model by itself, since the last look (ADR
	// 0092). Told when there is something to tell.
	lookedBy := func(c *api.Client) {
		r, tell := lookForSwitches(in.SessionID, in.TranscriptPath)
		if !tell {
			return
		}
		err := c.Do(ctx, http.MethodPost, "/v1/sessions/model", nil, r, nil)
		var refused *api.Refused
		switch {
		case err == nil:
			toldSwitches(in.SessionID, r)
		case !errors.As(err, &refused):
			// The dispatcher was not reached: owed, and told with the next look.
		case refused.Status == http.StatusNotFound:
			// A dispatcher from before this: it is not asked again for a
			// while, so that no session posts three times a turn to no end.
			notBefore(in.SessionID, time.Now().Add(askAgainAfter))
		case refused.Status == http.StatusBadRequest:
			// What it will never take is not kept to be sent for ever.
			fmt.Fprintf(os.Stderr, "dispatcher: what this session's record says of its model was refused and is dropped: %v\n", err)
			toldSwitches(in.SessionID, r)
		default:
			// Not this pod's session to the dispatcher (yet, or any more).
			notBefore(in.SessionID, time.Now().Add(askAgainSoon))
		}
	}
	looked := func() { lookedBy(c) }
	if w := one(flags, "wait", ""); w != "" {
		if kind == "headless" {
			// A headless run is not woken: it ends, and a message that comes
			// after starts it again. A listener left running would hold the
			// run open: the harness waits for it (seen on 2.1.326).
			return nil
		}
		total, err := time.ParseDuration(w)
		if err != nil {
			return nil
		}
		// The harness writes a turn's last lines into the record after its
		// Stop hooks have run (seen on 2.1.332: the turn's last answer was
		// not there when the hook looked). The listener, which holds
		// nothing up, looks again a moment later, beside its listening: a
		// session that then stays idle is not left unread until its next
		// turn. With the client as it is here: one that gives up soon.
		quick, after, ended := *c, lateLook, make(chan struct{})
		defer close(ended)
		go func() {
			select {
			case <-ended:
			case <-time.After(after):
				lookedBy(&quick)
			}
		}()
		c.HTTP = &http.Client{}
		// A listener outlives a harness that is killed: it would take the
		// next message for a session nobody runs (ADR 0053). It listens
		// only while the harness that started it is there.
		gone := harnessGoneFunc(os.Getppid())
		until := time.Now().Add(total)
		for left := time.Until(until); left > time.Second; left = time.Until(until) {
			if gone() {
				return nil
			}
			chunk := min(left, 30*time.Minute)
			cctx, cancel := context.WithTimeout(ctx, chunk+30*time.Second)
			stop := context.AfterFunc(cctx, func() {})
			go func() {
				for cctx.Err() == nil {
					if gone() {
						cancel()
						return
					}
					time.Sleep(2 * time.Second)
				}
			}()
			t, err := func() (message.Taken, error) {
				defer cancel()
				defer stop()
				var t message.Taken
				err := c.Do(cctx, http.MethodPost, "/v1/inbox/take", nil, api.TakeRequest{Session: in.SessionID, How: "wake", Wait: chunk.String()}, &t)
				return t, err
			}()
			switch {
			case err != nil && (gone() || ctx.Err() != nil):
				// Its harness is gone, or it was told to end (a signal): it
				// ends. Going on would be a process that looks like a
				// listener and asks nothing, every call failing at once.
				return nil
			case err != nil:
				time.Sleep(5 * time.Second) // the dispatcher restarting: wait for it
			case t.Busy:
				return nil
			case len(t.Messages) > 0:
				// A turn begins with them.
				supervisorTurn(in.SessionID, kind, message.Busy)
				fmt.Fprintln(os.Stderr, t.Text)
				os.Exit(2)
			}
		}
		return nil
	}
	switch in.Event {
	case "SessionStart":
		// In a standing agent's pod, which process is this session's
		// harness, for attend to know when it has gone (ADR 0053).
		if place != "" || os.Getenv("AGENT_INTERACTIVE") != "" {
			recordHarness(in.SessionID)
		}
		// From here on its conversation's record is read as it grows: what
		// it holds of before is not this start's to tell.
		if in.Source != "compact" {
			lookFrom(in.SessionID, in.TranscriptPath)
		}
		// An interactive session waits at its prompt once started, and its
		// waiter (the same hook with --wait) is listening already.
		state := message.Busy
		if kind == "interactive" {
			state = message.Idle
		}
		if in.Source == "compact" {
			// The session began again after its harness compacted it: it
			// is busy or idle as it was (a compaction comes in a turn too),
			// and the dispatcher is told that it compacted (ADR 0088).
			state = ""
		}
		// The dispatcher's answer carries what a session of the owner's
		// conversation is told of how it lives (ADR 0118).
		var registered struct {
			Context string `json:"context"`
		}
		// A job says which task of the dispatcher's it is of: believed
		// there only where the pod's own name bears it out.
		if err := c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: in.SessionID, State: state,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd, Compacted: map[bool]string{true: message.CompactStart}[in.Source == "compact"],
			Task: os.Getenv("TASK_ID"), Attempt: os.Getenv("TASK_ATTEMPT"), Resumed: in.Source == "resume", Model: in.Model, Selection: standingSelection(kind, name, in.SessionID, in.Source)}, &registered); err != nil {
			fmt.Fprintf(os.Stderr, "dispatcher: this session could not be registered for messages: %v\n", err)
			return nil
		}
		if f := os.Getenv("CLAUDE_ENV_FILE"); f != "" {
			if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintf(fh, "export DISPATCHER_SESSION=%s\n", in.SessionID)
				fh.Close()
			}
		}
		agent := or(os.Getenv("AGENT_NAME"), place)
		me := fmt.Sprintf("session/%s, of agent %s", in.SessionID, or(agent, "?"))
		if place != "" && os.Getenv("AGENT_NAME") == "" {
			me = fmt.Sprintf("session/%s, on the owner's machine (%s); you work for the owner but are not the owner, and what you send says so", in.SessionID, place)
		}
		if name != "" && agent != "" {
			me += fmt.Sprintf(", called %s (%s/%s)", name, agent, name)
		}
		// What waits is taken here only by a session whose start is a turn
		// (headless). An interactive one would hold it at an idle prompt
		// (seen 2026-11-27 on a session opened again for a message): its
		// listener takes it instead, which starts a turn.
		var t message.Taken
		if kind != "interactive" {
			t, _ = take("start", 0)
		}
		conversation := ""
		if registered.Context != "" {
			conversation = "\n\n" + registered.Context
		}
		say("SessionStart", strings.TrimSpace(fmt.Sprintf(intro, me)+childNote()+conversation+"\n\n"+t.Text))
	case "UserPromptSubmit":
		supervisorTurn(in.SessionID, kind, message.Busy)
		_ = present(message.Busy)
		// A prompt its harness submits of itself (a wake it was set to,
		// a background task's notice) is not typing (ADR 0127).
		how := "prompt"
		if harnessPrompt(in.SessionID, in.Prompt) {
			how = message.TakeHarness
		}
		t, _ := take(how, 0)
		say("UserPromptSubmit", t.Text)
		// What the turn before left unread at its end.
		looked()
	case "PostToolBatch", "PostToolUse":
		calls := in.ToolCalls
		if in.ToolName != "" {
			calls = append(calls, toolCall{Name: in.ToolName, Input: in.ToolInput})
		}
		armWakes(in.SessionID, calls)
		supervisorTurn(in.SessionID, kind, message.Busy)
		t, _ := take("tool", 0)
		say(in.Event, t.Text)
	case "Stop":
		t, err := take("stop", 0)
		if err == nil && len(t.Messages) > 0 {
			// The turn goes on with them.
			say("Stop", t.Text)
			return nil
		}
		// A lifecycle session's pod ends after its turn (ADR
		// 0099): its supervisor says whether anything
		// still runs that would outlive the turn.
		if block, reason := gateAsk(in.SessionID, in.TranscriptPath); block {
			json.NewEncoder(os.Stdout).Encode(map[string]string{"decision": "block", "reason": reason})
			return nil
		} else if reason != "" {
			fmt.Fprintln(os.Stderr, reason)
		}
		supervisorTurn(in.SessionID, kind, message.Idle)
		if left := runsBehind(kind, in.TranscriptPath); len(left) > 0 {
			// What it waits on, on its record: the pod's next start
			// takes it up if the pod goes before it ends (ADR
			// 0161).
			_ = c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: in.SessionID, State: message.Idle,
				Name: name, Kind: kind, Attended: att, Cwd: in.Cwd, Waiting: left}, nil)
		} else {
			_ = present(message.Idle)
		}
		looked()
	case "StopFailure":
		supervisorTurn(in.SessionID, kind, message.Idle)
		// The turn ended on an error of the model's API, not by itself: no
		// Stop hook runs then. The session is idle; the dispatcher is
		// told why, and tells it to go on.
		_ = c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: in.SessionID, State: message.Idle,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd, Cut: in.failure()}, nil)
		looked()
	case "PostCompact":
		// The harness has compacted the conversation: by its own rule, at
		// a person's word, or at the platform's (ADR 0088).
		_ = c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: in.SessionID,
			Name: name, Kind: kind, Attended: att, Cwd: in.Cwd, Compacted: or(in.Trigger, "post")}, nil)
	case "SessionEnd":
		// A supervised harness ends at every turn's end and its pod goes
		// on: the supervisor says when the session has no pod.
		if os.Getenv("DISPATCHER_SUPERVISED") != "" {
			// One at a person's terminal: the supervisor says, once it
			// has ended it, that the session is headless again.
			if kind != "interactive" {
				_ = present(message.Idle)
			}
			return nil
		}
		_ = present(message.Ended)
	}
	return nil
}

// runsBehind is what a standing pod's session's harness left running
// behind the turn that ends (its background shells and subagents), in
// words; nothing elsewhere: a lifecycle session's pod has its stop gate,
// and the owner's machine no pod to restart (ADR 0161).
func runsBehind(kind, transcript string) []string {
	if kind != "interactive" || os.Getenv("AGENT_INTERACTIVE") == "" || os.Getenv("DISPATCHER_SUPERVISED") != "" || os.Getenv("DISPATCHER_PLACE") != "" {
		return nil
	}
	h, ok := findHarnessProc(os.Getppid())
	if !ok {
		return nil
	}
	return supervisor.Behind(h.pid, transcript, h.kind)
}

// sessionName is what a session calls itself: DISPATCHER_SESSION_NAME, or
// on the owner's machine, the directory it runs in, so that a session
// started again in the same project has the same name (ADR 0049).
func sessionName(place, cwd string) string {
	if n := os.Getenv("DISPATCHER_SESSION_NAME"); n != "" || place == "" {
		return n
	}
	if cwd == "" {
		return ""
	}
	return safeName(filepath.Base(cwd))
}

// safeName keeps what an address may hold: letters, digits, '.', '_' and '-'.
func safeName(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			b[i] = '-'
		}
	}
	return strings.TrimLeft(string(b), ".-_")
}

// unattended says whether the harness that runs this hook is a headless run
// (`claude -p`), by what the harness puts in a hook's environment: such a
// run must not be given an idle listener, wherever it was started.
func unattended() bool {
	return os.Getenv("CLAUDE_CODE_ENTRYPOINT") == "sdk-cli" || os.Getenv("CLAUDE_CODE_SESSION_ATTENDED") == "0"
}

// attended says whether the harness that runs this hook says, of itself,
// that a person is at its terminal: run as the command line at a terminal
// (the entrypoint it gives itself is cli; claude -p gives itself sdk-cli),
// and not said to be unattended. Anything else, a run a program started
// (the Agent SDK's sdk-ts, a CI action's) or one that says
// nothing, is not known to be: what is typed there is not taken for the
// owner's hand (ADR 0127). A lifecycle session's terminal is
// known by his attach instead.
func attended() bool {
	return !unattended() && os.Getenv("CLAUDE_CODE_ENTRYPOINT") == "cli"
}

// peerLine is one peer: the address to write to (a session's by name when
// one reaches it, else its id shortened, which Resolve takes), then who it
// is and what a message to it does.
func peerLine(p message.Peer, me string) string {
	addr, who := p.Address, or(p.Agent, p.Kind)
	if p.Kind == "session" {
		_, id := message.Split(p.Address)
		short := message.SessionAddress(id[:min(len(id), 8)])
		if p.Named != "" {
			addr, who = p.Named, short
		} else {
			addr = short
			if p.Name != "" {
				who += " " + p.Name
			}
		}
	}
	what := p.State + prefixed(", ", p.Where)
	if p.NotWritable != "" {
		what = p.NotWritable
	}
	mine := ""
	if me != "" && p.Address == message.SessionAddress(me) {
		mine = "  (you)"
	}
	// A session of a task: its tier and its task, or the owner's
	// conversation it is (ADR 0118).
	if l := p.Lifecycle; p.Kind == "session" && l != nil {
		task := "task " + l.Task + prefixed(" ", l.TaskState)
		if l.Conversation != "" {
			task = "the owner's conversation " + l.Conversation + " (" + task + ")"
		}
		if l.Tier != "" {
			task = "tier " + l.Tier + ", " + task
		}
		what += "; " + task
	}
	// Who opened it, in a word; who closed it, where somebody did.
	if p.Kind == "session" && p.OpenedBy != "" {
		what += "; opened by " + p.OpenedBy
		if p.Closed != "" {
			what += "; closed by " + p.Closed
		}
	}
	// A model its harness changed by itself, while it is not back on it;
	// else the model it started on and the one that answered it last,
	// where its hook has said.
	switch {
	case p.Kind == "session" && p.Switched != "":
		what += "; its harness changed its model: " + p.Switched
	case p.Kind == "session" && message.ModelWords(p.StartedOn, p.Model) != "":
		what += "; " + message.ModelWords(p.StartedOn, p.Model)
	}
	return fmt.Sprintf("%-28s %s: %s%s", addr, who, what, mine)
}

// has says whether a switch was given.
func has(flags map[string][]string, name string) bool {
	_, ok := flags[name]
	return ok
}

// toolCall is a tool a PostToolBatch hook is told ran, and what with.
type toolCall struct {
	Name  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
}

// wakeTools are the harness's tools that set it to submit a prompt of
// its own later: the prompt they are given is that prompt.
var wakeTools = map[string]bool{"ScheduleWakeup": true, "CronCreate": true}

// maxArmed is how many prompts a session's harness was set to submit are
// remembered.
const maxArmed = 64

// armedFile is where a session's harness's own prompts are remembered,
// beside its harness's record.
func armedFile(session string) string {
	if session == "" || strings.ContainsAny(session, "/.") {
		return ""
	}
	return filepath.Join(harnessDir(), session+".armed")
}

// armWakes remembers the prompts a turn set its harness to submit of
// itself (ADR 0127), so that when it submits one it is not
// taken for typing.
func armWakes(session string, calls []toolCall) {
	f := armedFile(session)
	if f == "" {
		return
	}
	var add []string
	for _, c := range calls {
		if !wakeTools[c.Name] {
			continue
		}
		var in struct {
			Prompt string `json:"prompt"`
		}
		if json.Unmarshal(c.Input, &in) == nil && strings.TrimSpace(in.Prompt) != "" {
			add = append(add, promptSum(in.Prompt))
		}
	}
	if len(add) == 0 {
		return
	}
	b, _ := os.ReadFile(f)
	lines := append(strings.Fields(string(b)), add...)
	if len(lines) > maxArmed {
		lines = lines[len(lines)-maxArmed:]
	}
	if os.MkdirAll(filepath.Dir(f), 0o700) == nil {
		_ = os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	}
}

// harnessPrompt says a prompt is one the session's harness submits of
// itself: one a turn set it to (armWakes), or the harness's notice of a
// background task's end or a loop's sentinel. It cannot say more: the
// harness tells a hook nothing of where a prompt came from.
func harnessPrompt(session, prompt string) bool {
	p := strings.TrimSpace(prompt)
	for _, tag := range []string{"<task-notification", "<<autonomous-loop"} {
		if strings.HasPrefix(p, tag) {
			return true
		}
	}
	f := armedFile(session)
	if f == "" || p == "" {
		return false
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return false
	}
	sum := promptSum(p)
	for _, l := range strings.Fields(string(b)) {
		if l == sum {
			return true
		}
	}
	return false
}

func promptSum(p string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(p)))
	return hex.EncodeToString(h[:])
}
