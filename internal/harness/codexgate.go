package harness

// What runs that would outlive a turn on Codex (ADR 0148, decision 7, "the
// gate on background work"; slice B3b): what a session's supervisor asks at
// the turn's Stop, in Codex's own marks. Seen on Codex 0.177.4 against the
// stand-in (testdata/codex-gate, recorded at the Stop hook):
//
//   - a shell command (exec_command, unified exec, the only shell tool) is a
//     child of the codex process, in a session of its own, its command line
//     the command's (bash execs it) with no mark of Codex's; its
//     environment has CODEX_TOOL_CALL_ID (and CODEX_THREAD_ID,
//     CODEX_SESSION_ID). One that yields ("Process running with session ID
//     N") is still there at Stop and outlives the turn until `codex exec`
//     exits, which kills it. Codex's hooks and its code-mode host are
//     children of codex too, without that variable;
//   - a subagent (multi_agent v1 or v2, by the model's own entry in the
//     model list; v1's spawn_agent is called through code mode's exec, v2's
//     collaboration.spawn_agent as a tool of its own) runs inside the codex
//     process, not as a process of its own. It keeps a conversation file of
//     its own beside the session's, which says of each turn of its that it
//     began (task_started) and that it ended: task_complete, with its error
//     where it failed, or turn_aborted where it was interrupted or closed.
//     That file is what says whether it works;
//   - the file of the conversation that called it names it: v1 by an
//     item_completed event of a CollabAgentToolCall (receiver_thread_ids),
//     v2 by a SubAgentActivity (agent_thread_id, agent_path) of kind started
//     (spawn_agent), interacted (followup_task, which starts a finished
//     agent again, and send_message, which does not: the call's id tells
//     them apart), interrupted or completed. Its marks of an end are not
//     enough: a v2 subagent that failed has no completed there, only a
//     message to its parent, and a subagent's own subagents are named in
//     the subagent's file alone, which is why each one's file is read for
//     those it called in turn. They stand in where a subagent has no file;
//   - nothing waits for one at a turn's end: `codex exec` shuts it down as
//     it exits, and the file of one so ended may not say so.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// CodexToolCallVar is the variable Codex puts in the environment of each
// command it runs for a tool call, and of nothing else it starts.
const CodexToolCallVar = "CODEX_TOOL_CALL_ID"

// CodexShell says whether a process whose environment is environ (as
// /proc/PID/environ has it: NUL-separated) is a command Codex runs for a
// tool call, a shell of its: not a hook, not its code-mode host.
func CodexShell(environ []byte) bool {
	for _, kv := range bytes.Split(environ, []byte{0}) {
		if name, value, ok := bytes.Cut(kv, []byte{'='}); ok && string(name) == CodexToolCallVar && len(value) > 0 {
			return true
		}
	}
	return false
}

// CodexSubagent is a subagent of a conversation's, as its file says it.
type CodexSubagent struct {
	// ID is its thread's id; Name what the session calls it: its path
	// (v2, /root/TASK), or the nickname Codex gave it (v1); Prompt what it
	// was asked, where the file says it (v1).
	ID, Name, Prompt string
}

// Words say it on a line, as the gate tells the session.
func (a CodexSubagent) Words() string {
	name := a.Name
	if name == "" {
		name = "a subagent"
	}
	prompt := strings.Join(strings.Fields(a.Prompt), " ")
	if prompt == "" {
		return fmt.Sprintf("%s (%s)", name, a.ID)
	}
	if len(prompt) > 80 {
		prompt = strings.ToValidUTF8(prompt[:80], "") + "..."
	}
	return fmt.Sprintf("%s (%s): %q", name, a.ID, prompt)
}

var codexNotification = regexp.MustCompile(`(?s)<subagent_notification>\s*(\{.*?\})\s*</subagent_notification>`)

// codexAgent is what the files say of one subagent.
type codexAgent struct {
	CodexSubagent
	// spawned is when it was made; followed, when a followup_task last
	// gave it work; told, when a conversation that called it was last told
	// that it ended.
	spawned, followed, told time.Time
}

// codexThread is what one conversation's file says of its own turns:
// whether any began, whether the last one has not ended, and when one last
// ended.
type codexThread struct {
	began, working bool
	ended          time.Time
}

// CodexSubagentsInFlight are the subagents still working of the
// conversation whose file (Codex's rollout) is path, those that its
// subagents called included, in the order they were first named. Only
// what was written since the codex process at work began counts: since,
// where the caller knows when that was (zero: not known), and at the
// latest the last turn a `codex exec` began (its task_started, turn
// trigger exec, in the conversation's own file). A subagent runs inside
// its process and ends with it, and one in flight when an earlier process
// ended is told ended nowhere.
//
// One works where the last turn its own file says began has not ended, or
// where it was given more work after the last one that ended (its next turn
// is about to begin). One whose file says no turn, or that has none, is
// taken to work from when it was given work until a conversation that
// called it is told it ended: what cannot be told holds the turn's end
// once, rather than lose its work unsaid. A line that does not read is
// passed over; an error comes with what was read before it.
func CodexSubagentsInFlight(path string, since time.Time) ([]CodexSubagent, error) {
	agents := map[string]*codexAgent{}
	var order []string
	name := func(id string) *codexAgent {
		a := agents[id]
		if a == nil {
			a = &codexAgent{CodexSubagent: CodexSubagent{ID: id}}
			agents[id] = a
			order = append(order, id)
		}
		return a
	}
	_, bad := readCodexThread(path, since, name, func(at time.Time) {
		// A new `codex exec`: nothing of the processes before it runs.
		agents, order, since = map[string]*codexAgent{}, nil, at
	})
	var out []CodexSubagent
	own := codexThreadOf(path)
	// order grows as the files read name more.
	for i := 0; i < len(order); i++ {
		id := order[i]
		if id == own {
			continue // the session itself, which a subagent wrote to
		}
		var thread codexThread
		if file := codexThreadFile(path, id); file != "" {
			var err error
			if thread, err = readCodexThread(file, since, name, nil); err != nil {
				thread = codexThread{} // as one that is not there
			}
		}
		a := agents[id]
		works := thread.working || a.followed.After(thread.ended)
		if !thread.began {
			works = a.spawned.After(a.told) || a.followed.After(a.told)
		}
		if works {
			out = append(out, a.CodexSubagent)
		}
	}
	return out, bad
}

// codexThreadOf is the id of the conversation a file is of, by its name
// (rollout-TIME-ID.jsonl); "" where the name says none.
func codexThreadOf(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if len(name) < 36 || !codexThreadID.MatchString(name[len(name)-36:]) {
		return ""
	}
	return name[len(name)-36:]
}

// codexThreadFile is the file of the conversation id beside the one at
// path, in the same tree of days (sessions/YYYY/MM/DD); "" where there is
// none.
func codexThreadFile(path, id string) string {
	if !codexThreadID.MatchString(id) {
		return ""
	}
	name := "rollout-*-" + id + ".jsonl"
	day := filepath.Dir(path)
	found, _ := filepath.Glob(filepath.Join(globQuote(day), name))
	if len(found) == 0 {
		// Another day's: the session's began before it.
		tree := filepath.Dir(filepath.Dir(filepath.Dir(day)))
		found, _ = filepath.Glob(filepath.Join(globQuote(tree), "*", "*", "*", name))
	}
	if len(found) == 0 {
		return ""
	}
	sort.Strings(found)
	return found[len(found)-1]
}

// globQuote is a directory's path with nothing in it that Glob reads as
// a pattern.
func globQuote(dir string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(dir)
}

// readCodexThread reads a conversation's file since a time: its own turns,
// and, into the records name gives, the subagents it called. exec, where
// given, is told of each turn a `codex exec` began and when.
func readCodexThread(path string, since time.Time, name func(id string) *codexAgent, exec func(at time.Time)) (codexThread, error) {
	var t codexThread
	f, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	own := codexThreadOf(path)
	// followups are the calls of followup_task, by their ids, and when
	// each was made: before the turn it starts began.
	followups := map[string]time.Time{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !codexGateLine(line) {
			continue
		}
		var rec codexGateRecord
		if json.Unmarshal(line, &rec) != nil || rec.Timestamp.Before(since) {
			continue
		}
		p, at := rec.Payload, rec.Timestamp
		if p.copiedTurn(own) {
			continue
		}
		switch rec.Type + " " + p.Type {
		case "event_msg task_started":
			if exec != nil && p.Attribution.Trigger == "exec" {
				exec(at)
				since = at
				followups = map[string]time.Time{}
			}
			t.began, t.working = true, true
		case "event_msg task_complete", "event_msg turn_aborted":
			t.ended, t.working = at, false
		case "event_msg item_completed":
			if own != "" && p.ThreadID != "" && p.ThreadID != own {
				// Of the conversation this one was forked from.
				continue
			}
			switch p.Item.Type {
			case "CollabAgentToolCall":
				p.Item.collab(at, name)
			case "SubAgentActivity":
				p.Item.activity(p.Item.ID, at, followups, name)
			}
		case "event_msg sub_agent_activity":
			// The same in a conversation kept in Codex's older shape.
			p.activity(p.EventID, at, followups, name)
		case "response_item function_call":
			if p.Name == "followup_task" {
				followups[p.CallID] = at
			}
		case "response_item message":
			if p.Role != "user" {
				continue
			}
			for _, c := range p.Content {
				for _, m := range codexNotification.FindAllStringSubmatch(c.Text, -1) {
					var n struct {
						Path string `json:"agent_path"`
					}
					if json.Unmarshal([]byte(m[1]), &n) == nil && n.Path != "" {
						name(n.Path).told = at
					}
				}
			}
		}
	}
	return t, sc.Err()
}

// codexGateLine says whether a line of a conversation's file may be one
// the gate reads: a conversation's file is mostly other things, long ones.
func codexGateLine(line []byte) bool {
	for _, mark := range codexGateMarks {
		if bytes.Contains(line, mark) {
			return true
		}
	}
	return false
}

var codexGateMarks = [][]byte{[]byte(`"task_started"`), []byte(`"task_complete"`), []byte(`"turn_aborted"`), []byte(`"CollabAgentToolCall"`),
	[]byte(`"SubAgentActivity"`), []byte(`"sub_agent_activity"`), []byte(`"followup_task"`), []byte("subagent_notification")}

// codexActivity is v2's mark of what became of a subagent.
type codexActivity struct {
	Kind   string `json:"kind"`
	Thread string `json:"agent_thread_id"`
	Path   string `json:"agent_path"`
}

// activity notes what became of a subagent by the call id, seen at a time.
func (a codexActivity) activity(id string, at time.Time, followups map[string]time.Time, name func(string) *codexAgent) {
	if a.Thread == "" {
		return
	}
	ag := name(a.Thread)
	if a.Path != "" {
		ag.Name = a.Path
	}
	switch a.Kind {
	case "started":
		ag.spawned = at
	case "interacted":
		if called, ok := followups[id]; ok && called.After(ag.followed) {
			ag.followed = called
		}
	case "completed", "interrupted":
		ag.told = at
	}
}

// codexCollab is v1's mark of a call about subagents.
type codexCollab struct {
	Tool      string   `json:"tool"`
	Receivers []string `json:"receiver_thread_ids"`
	Agents    []struct {
		ID       string `json:"thread_id"`
		Nickname string `json:"agent_nickname"`
	} `json:"receiver_agents"`
	Prompt string `json:"prompt"`
}

// collab notes the subagents a call was about, seen at a time.
func (c codexCollab) collab(at time.Time, name func(string) *codexAgent) {
	for _, id := range c.Receivers {
		// One resumed or written to works where its own file says so.
		a := name(id)
		if c.Tool == "spawn_agent" {
			a.Prompt, a.spawned = c.Prompt, at
		}
		for _, ag := range c.Agents {
			if ag.ID == id && ag.Nickname != "" {
				a.Name = ag.Nickname
			}
		}
	}
}

// codexGateRecord is a line of a conversation's file, as the gate reads it.
type codexGateRecord struct {
	Timestamp time.Time        `json:"timestamp"`
	Type      string           `json:"type"`
	Payload   codexGatePayload `json:"payload"`
}

// copiedTurn says whether a mark is of a turn of the conversation this one
// (own) was forked from: a fork's file begins with that one's marks, given
// the time of the fork. Its turns began before the fork did, and Codex's
// ids say when each was made (UUIDs of version 7, which sort by time).
func (p codexGatePayload) copiedTurn(own string) bool {
	return codexThreadID.MatchString(own) && codexThreadID.MatchString(p.TurnID) && p.TurnID < own
}

type codexGatePayload struct {
	Type        string `json:"type"`
	TurnID      string `json:"turn_id"`
	Attribution struct {
		Trigger string `json:"turn_trigger"`
	} `json:"turn_attribution"`
	Item struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		codexCollab
		codexActivity
	} `json:"item"`
	ThreadID string `json:"thread_id"`
	EventID  string `json:"event_id"`
	codexActivity
	Name    string `json:"name"`
	CallID  string `json:"call_id"`
	Role    string `json:"role"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
}
