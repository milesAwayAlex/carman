package harness

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A task's session on Codex, headless (ADR 0148, decision 8; slice B3a):
// the start of a turn, its stream, the conversation's id Codex chooses and
// where its file is, and how a turn that failed failed. Tried on the pinned
// release (deploy/agent/codex-release) against the stand-in; the recorded
// streams and conversation files are under testdata/.
//
// A first turn is `codex exec --json ... -` and a later one `codex exec
// resume --json ... ID -`, the prompt on standard input. Codex names the
// conversation in the stream's first event (thread.started), says each
// message as an item (item.completed, agent_message), and ends the turn with
// turn.completed (its use) or turn.failed (its error's words only). The
// conversation is kept under CODEX_HOME/sessions/YYYY/MM/DD/ as
// rollout-TIME-ID.jsonl, whose first line (session_meta) names it again and
// whose task_complete says a failed turn's code (codex_error_info), beside
// the standing Codex last read (token_count's rate_limits).

// CodexTurn is what a start of a Codex turn is given.
type CodexTurn struct {
	// Conversation is the id of the conversation the turn goes on in;
	// empty for a first turn, which begins one.
	Conversation string
	Model        string
	Effort       string
	// Mode is the permission mode the turn runs in (SessionMode): only
	// bypass is a mode Codex is started in here.
	Mode string
}

// Args are codex's arguments for the turn, the prompt on standard input.
func (t CodexTurn) Args() ([]string, error) {
	if t.Mode != Bypass {
		return nil, fmt.Errorf("harness codex: a session's turn in %q is not built; it runs in bypass only", t.Mode)
	}
	args := []string{"exec"}
	if t.Conversation != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox")
	if t.Model != "" {
		args = append(args, "-m", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+t.Effort)
	}
	if t.Conversation != "" {
		args = append(args, t.Conversation)
	}
	return append(args, "-"), nil
}

// SessionMode is the mode a task's session of an entry runs in on harness
// k, on the tier its task asked for, from its pod's word on the entry
// (decision 9): on the first harness the entry's own; on Codex bypass, or
// refused with the list's reason (a deny rule until B5, a restricted entry
// until C4, auto not released until A7, a mode that asks a person until a
// later record). A pod that does not say its mode is refused.
func SessionMode(k Kind, tier string, p Pod) (string, error) {
	if k == Claude {
		return p.Effective, nil
	}
	if p.Effective == "" {
		return "", fmt.Errorf("harness %s: this pod does not say its entry's effective mode (AGENT_EFFECTIVE_MODE; ADR 0148, decision 9), so no session on Codex starts in it", k)
	}
	if p.DenyRules {
		if err := Refused(k, DenyRule); err != nil {
			return "", err
		}
	}
	released := false
	for _, t := range p.Released {
		released = released || (t == tier && tier != "")
	}
	mode, err := Mode(k, p.Effective, p.Restricted, released)
	if err != nil {
		return "", err
	}
	if mode != Bypass {
		return "", fmt.Errorf("harness %s: a session in %s is not built yet; a session on Codex runs in bypass only", k, mode)
	}
	return mode, nil
}

// CodexStream is what a turn's stream said.
type CodexStream struct {
	// Thread is the conversation's id (thread.started).
	Thread string
	// Last is the turn's last message.
	Last string
	// Completed: the turn ended with turn.completed; Failed is the error
	// turn.failed said, if it did.
	Completed bool
	Failed    string
	// Errors are the error events said on the way (a reconnection, the
	// last error), their words.
	Errors []string
	// Use is turn.completed's.
	Use CodexUse
}

// CodexUse is a turn's use as Codex counts it.
type CodexUse struct {
	Input       int64 `json:"input_tokens"`
	CachedInput int64 `json:"cached_input_tokens"`
	Output      int64 `json:"output_tokens"`
	Reasoning   int64 `json:"reasoning_output_tokens"`
}

// ReadCodexStream reads a turn's stream as it comes, telling thread of the
// conversation's id as soon as the first event names it, so that it can be
// kept before the turn goes on. A line it cannot read is passed over.
func ReadCodexStream(r io.Reader, thread func(id string)) (CodexStream, error) {
	var out CodexStream
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Thread  string `json:"thread_id"`
			Message string `json:"message"`
			Item    struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage *CodexUse `json:"usage"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "thread.started":
			if out.Thread == "" && ev.Thread != "" {
				out.Thread = ev.Thread
				if thread != nil {
					thread(ev.Thread)
				}
			}
		case "item.completed":
			if ev.Item.Type == "agent_message" {
				out.Last = ev.Item.Text
			}
		case "turn.completed":
			out.Completed = true
			if ev.Usage != nil {
				out.Use = *ev.Usage
			}
		case "turn.failed":
			out.Failed = ev.Error.Message
			if out.Failed == "" {
				out.Failed = "the turn failed, and Codex did not say why"
			}
		case "error":
			out.Errors = append(out.Errors, ev.Message)
		}
	}
	return out, sc.Err()
}

// CodexConversations are the conversation files under a CODEX_HOME.
func CodexConversations(home string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(home, "sessions"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), ".jsonl") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// CodexConversation is the file of the conversation id under a CODEX_HOME,
// or "" where there is none.
func CodexConversation(home, id string) string {
	if id == "" {
		return ""
	}
	for _, p := range CodexConversations(home) {
		if strings.HasSuffix(filepath.Base(p), "-"+id+".jsonl") {
			return p
		}
	}
	return ""
}

// codexMeta is a conversation file's first line.
type codexMeta struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Cwd       string    `json:"cwd"`
	Source    string    `json:"source"`
}

func readCodexMeta(path string) (codexMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return codexMeta{}, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<16)
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return codexMeta{}, err
	}
	var first struct {
		Type    string    `json:"type"`
		Payload codexMeta `json:"payload"`
	}
	if err := json.Unmarshal(line, &first); err != nil {
		return codexMeta{}, err
	}
	if first.Type != "session_meta" || first.Payload.ID == "" {
		return codexMeta{}, errors.New("its first line is no session_meta naming the conversation")
	}
	return first.Payload, nil
}

// CodexRecover finds a session's conversation id again from the files under
// its CODEX_HOME, for a pod that ended between a first turn's start and the
// keeping of the id it learned (decision 8). Codex started by the session's
// own commands may have begun conversations there too, each after the
// session's own began: of those take accepts (by the id and when it began;
// nil takes all), the one that began first is the session's. The id is the
// one its first line names; "" where there is none.
func CodexRecover(home string, take func(id string, began time.Time) bool) (string, error) {
	var best codexMeta
	var bad []string
	for _, p := range CodexConversations(home) {
		m, err := readCodexMeta(p)
		if err != nil {
			bad = append(bad, filepath.Base(p)+": "+err.Error())
			continue
		}
		if take != nil && !take(m.ID, m.Timestamp) {
			continue
		}
		if best.ID == "" || m.Timestamp.Before(best.Timestamp) {
			best = m
		}
	}
	if best.ID == "" && len(bad) > 0 {
		return "", fmt.Errorf("no conversation file under %s could be read (%s)", home, strings.Join(bad, "; "))
	}
	return best.ID, nil
}

// CodexLimitCode is the code Codex gives a turn refused for the plan's
// usage limit (the backend's usage_limit_reached, as Codex says it in the
// conversation's task_complete).
const CodexLimitCode = "usage_limit_exceeded"

// CodexEnd is how a conversation's last turn ended, as its file says.
type CodexEnd struct {
	// Code is the last turn's error's code (codex_error_info); empty for a
	// turn that ended well, or one the file does not say.
	Code string
	// Message is that error's words.
	Message string
	// Resets is when the window that refused the last turn resets, where it
	// was refused for the plan's limit and Codex read the standing: the
	// latest reset of the windows read full; zero where not known.
	Resets time.Time
}

// Limited says whether the turn was refused for the plan's usage limit.
func (e CodexEnd) Limited() bool { return e.Code == CodexLimitCode }

// CodexLastEnd reads how the last turn of a conversation file ended: its
// last task_complete, and the standing read last before it.
func CodexLastEnd(path string) (CodexEnd, error) {
	f, err := os.Open(path)
	if err != nil {
		return CodexEnd{}, err
	}
	defer f.Close()
	var end CodexEnd
	var resets time.Time
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var line struct {
			Type    string `json:"type"`
			Payload struct {
				Type  string `json:"type"`
				Error *struct {
					Message string          `json:"message"`
					Info    json.RawMessage `json:"codex_error_info"`
				} `json:"error"`
				RateLimits *struct {
					Primary   *codexWindow `json:"primary"`
					Secondary *codexWindow `json:"secondary"`
				} `json:"rate_limits"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &line) != nil || line.Type != "event_msg" {
			continue
		}
		switch line.Payload.Type {
		case "task_started":
			end, resets = CodexEnd{}, time.Time{}
		case "token_count":
			if rl := line.Payload.RateLimits; rl != nil {
				resets = time.Time{}
				for _, w := range []*codexWindow{rl.Primary, rl.Secondary} {
					if w != nil && w.UsedPercent >= 100 && w.ResetsAt > 0 {
						if at := time.Unix(w.ResetsAt, 0).UTC(); at.After(resets) {
							resets = at
						}
					}
				}
			}
		case "task_complete":
			end = CodexEnd{}
			if e := line.Payload.Error; e != nil {
				end.Message, end.Code = e.Message, codexErrorCode(e.Info)
				if end.Code == "" {
					end.Code = "other"
				}
			}
			if end.Limited() {
				end.Resets = resets
			}
		}
	}
	return end, sc.Err()
}

type codexWindow struct {
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    int64   `json:"resets_at"`
}

// codexErrorCode is codex_error_info's code: a word ("other",
// "usage_limit_exceeded") or an object keyed by it.
func codexErrorCode(raw json.RawMessage) string {
	var word string
	if json.Unmarshal(raw, &word) == nil {
		return word
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			return keys[0]
		}
	}
	return ""
}
