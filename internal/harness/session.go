package harness

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A task's session on Codex, headless (ADR 0148, decision 8; slice B3a),
// beside the headless turn of codexexec.go (B4's, which starts and reads
// each turn): the mode the session runs in, the conversation's id as the
// stream names it, the id found again from its CODEX_HOME, and how a turn
// that failed failed, by its code. Tried on the pinned release
// (deploy/agent/codex-release) against the stand-in; the recorded streams
// and conversation files are under testdata/codex-session-*.
//
// Codex keeps a conversation under CODEX_HOME/sessions/YYYY/MM/DD/ as
// rollout-TIME-ID.jsonl, whose first line (session_meta) names it and
// says what started it, and whose task_complete says a failed turn's code
// (codex_error_info), beside the standing Codex last read (token_count's
// rate_limits).

// SessionMode is the mode a task's session of an entry runs in on harness
// k, on the tier its task asked for, from its pod's word on the entry
// (decision 9): on the first harness the entry's own; on Codex bypass, or
// refused with the list's reason (auto not released until A7, a mode
// that asks a person until a later record); a deny rule and a restricted
// entry are no refusal, the managed hook holding them (slices B5, C4). A pod that does not say its mode is refused.
func SessionMode(k Kind, tier string, p Pod) (string, error) {
	if k == Claude {
		return p.Effective, nil
	}
	return startMode(k, tier, p, "session")
}

// CodexThreadStarted is the conversation's id a line of a turn's stream
// names, if it is the stream's thread.started; "" otherwise. A turn's
// start reads it as the line comes, so that the id is kept before the turn
// goes on (ReadCodexExec reads the whole stream at its end).
func CodexThreadStarted(line []byte) string {
	var ev struct {
		Type   string `json:"type"`
		Thread string `json:"thread_id"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "thread.started" {
		return ""
	}
	return ev.Thread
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

// codexMeta is a conversation file's first line.
type codexMeta struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Cwd       string    `json:"cwd"`
	// Source is what started it: "exec" for `codex exec`; an object for a
	// subagent's conversation, which is no session's.
	Source json.RawMessage `json:"source"`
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
// own commands, and its subagents, may have begun conversations there too,
// each after the session's own began: of those `codex exec` began (its
// source) that take accepts (by the id and when it began; nil takes all),
// the one that began first is the session's. The id is the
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
		if string(m.Source) != `"exec"` {
			// A subagent's, or an interactive Codex's: no task's session.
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

// CodexMarkPrefix names the marks of the sessions whose conversations a
// CODEX_HOME holds (decision 8), CODEX_HOME/carman-session-SESSION, each
// the id of its session's conversation: a volume that passed to the
// session that took a task over holds the conversation of the session
// before it too. A session's supervisor writes its mark when it learns
// the conversation, and `cmem routine` when an attempt of a routine run
// as the session's first turn begins one (the last attempt's stands).
const CodexMarkPrefix = "carman-session-"

// WriteCodexMark marks id as the session's conversation under home, at
// once (written whole and synced, then put in place).
func WriteCodexMark(home, session, id string) error {
	if session == "" || strings.ContainsAny(session, `/\`) || strings.HasPrefix(session, ".") {
		return fmt.Errorf("%q is not a session's id", session)
	}
	if !codexThreadID.MatchString(id) {
		return fmt.Errorf("%q is not a conversation's id of Codex's", id)
	}
	if err := os.MkdirAll(home, 0o750); err != nil {
		return err
	}
	p := filepath.Join(home, CodexMarkPrefix+session)
	tmp := p + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, err = f.WriteString(id + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// CodexMarks are the conversations the marks under home name, by session.
func CodexMarks(home string) map[string]string {
	out := map[string]string{}
	found, _ := filepath.Glob(filepath.Join(home, CodexMarkPrefix+"*"))
	for _, p := range found {
		name := strings.TrimPrefix(filepath.Base(p), CodexMarkPrefix)
		if strings.HasSuffix(name, ".new") {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				out[name] = id
			}
		}
	}
	return out
}
