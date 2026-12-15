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
//   - a subagent (multi_agent v1: spawn_agent, in code mode called through
//     exec as multi_agent_v1__spawn_agent) runs inside the codex process,
//     not as a process of its own: the conversation's file says it began
//     (an item_completed event of a CollabAgentToolCall, tool spawn_agent,
//     naming the new thread in receiver_thread_ids) and, once it has
//     ended, a message from the user holding <subagent_notification> with
//     its agent_path (the thread's id) and its status. Nothing waits for
//     one at a turn's end: `codex exec` shuts it down as it exits.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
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
	// ID is its thread's id; Nickname what Codex calls it; Prompt what it
	// was asked.
	ID, Nickname, Prompt string
}

// Words say it on a line, as the gate tells the session.
func (a CodexSubagent) Words() string {
	prompt := strings.Join(strings.Fields(a.Prompt), " ")
	if len(prompt) > 80 {
		prompt = prompt[:80] + "..."
	}
	name := a.Nickname
	if name == "" {
		name = "a subagent"
	}
	return fmt.Sprintf("%s (%s): %q", name, a.ID, prompt)
}

var codexNotification = regexp.MustCompile(`(?s)<subagent_notification>\s*(\{.*?\})\s*</subagent_notification>`)

// CodexSubagentsInFlight are the subagents a conversation's file (Codex's
// rollout) says began and does not say have ended, in the order they
// began, of the last turn a `codex exec` began (its task_started, turn
// trigger exec): a subagent runs inside its codex process and ends with
// it, and one in flight when an earlier process ended (or was killed) is
// told ended nowhere in the file. A line that does not read is passed over.
func CodexSubagentsInFlight(r io.Reader) ([]CodexSubagent, error) {
	began := map[string]CodexSubagent{}
	var order []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		spawn := bytes.Contains(line, []byte(`"CollabAgentToolCall"`))
		told := bytes.Contains(line, []byte("subagent_notification"))
		if bytes.Contains(line, []byte(`"task_started"`)) {
			var st struct {
				Type    string `json:"type"`
				Payload struct {
					Type        string `json:"type"`
					Attribution struct {
						Trigger string `json:"turn_trigger"`
					} `json:"turn_attribution"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &st) == nil && st.Type == "event_msg" && st.Payload.Type == "task_started" && st.Payload.Attribution.Trigger == "exec" {
				began, order = map[string]CodexSubagent{}, nil
			}
			continue
		}
		if !spawn && !told {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Role string `json:"role"`
				Item struct {
					Type      string   `json:"type"`
					Tool      string   `json:"tool"`
					Status    string   `json:"status"`
					Receivers []string `json:"receiver_thread_ids"`
					Agents    []struct {
						ID       string `json:"thread_id"`
						Nickname string `json:"agent_nickname"`
					} `json:"receiver_agents"`
					Prompt string `json:"prompt"`
				} `json:"item"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		p := rec.Payload
		if rec.Type == "event_msg" && p.Type == "item_completed" && p.Item.Type == "CollabAgentToolCall" && p.Item.Tool == "spawn_agent" {
			for _, id := range p.Item.Receivers {
				a := CodexSubagent{ID: id, Prompt: p.Item.Prompt}
				for _, ag := range p.Item.Agents {
					if ag.ID == id {
						a.Nickname = ag.Nickname
					}
				}
				if _, ok := began[id]; !ok {
					order = append(order, id)
				}
				began[id] = a
			}
			continue
		}
		if rec.Type == "response_item" && p.Type == "message" && p.Role == "user" {
			for _, c := range p.Content {
				for _, m := range codexNotification.FindAllStringSubmatch(c.Text, -1) {
					var n struct {
						Path string `json:"agent_path"`
					}
					if json.Unmarshal([]byte(m[1]), &n) == nil && n.Path != "" {
						delete(began, n.Path)
					}
				}
			}
		}
	}
	var out []CodexSubagent
	for _, id := range order {
		if a, ok := began[id]; ok {
			out = append(out, a)
		}
	}
	return out, sc.Err()
}
