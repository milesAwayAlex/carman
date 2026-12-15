package harness

// A headless turn on Codex (ADR 0148, decisions 8 and 11; slice B4): the
// command a start gives `codex exec`, and what its stream of events says.
// Both were seen on Codex 0.177.4 against the stand-in
// (testdata/codex-exec, recorded):
//
//   - `codex exec [FLAGS] -` takes the prompt on standard input, and
//     `codex exec [FLAGS] resume ID -` goes on in a conversation, the
//     stream's thread.started naming the same id;
//   - turn.completed's usage is the conversation's whole use so far
//     (Codex's total_token_usage), not the turn's: an exec that resumes a
//     conversation counts what the execs before it used too. What a run
//     used is that total less the total the conversation's file held
//     before it began (CodexConversation);
//   - a refusal for the plan's limit reaches the stream only as Codex's
//     words, with no code: "You've hit your usage limit. ... try again at
//     7:04 AM." (or "at Dec 15th, 2026 12:04 AM." on another day), the
//     time in the process's zone, so a start gives Codex TZ=UTC;
//   - a failed turn is turn.failed with the error's message, after the
//     retries Codex says as "error" events.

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

// CodexExec is a headless turn's start on Codex: always in bypass, the
// only mode Codex runs in here (decision 9: its sandbox does not start in
// an unprivileged pod, the pod and the proxy its bounds), the prompt on
// standard input.
type CodexExec struct {
	// Model and Effort: the tier's (an effort in Codex's words); empty
	// for Codex's own.
	Model, Effort string
	// Resume is the conversation to go on in (Codex's thread id); empty
	// for a new one.
	Resume string
}

// codexThreadID is a conversation's id as Codex makes it (a UUID).
var codexThreadID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Args are the arguments of `codex`, the prompt to come on standard input.
func (e CodexExec) Args() ([]string, error) {
	args := []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox"}
	if e.Model != "" {
		if strings.HasPrefix(e.Model, "-") {
			return nil, fmt.Errorf("model %q is not a model's name", e.Model)
		}
		args = append(args, "-m", e.Model)
	}
	if e.Effort != "" {
		if !Codex.TakesEffort(e.Effort) {
			return nil, fmt.Errorf("effort %q is not one Codex takes (%s)", e.Effort, strings.Join(Efforts[Codex], ", "))
		}
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", e.Effort))
	}
	if e.Resume != "" {
		if !codexThreadID.MatchString(e.Resume) {
			return nil, fmt.Errorf("%q is not a conversation's id of Codex's", e.Resume)
		}
		args = append(args, "resume", e.Resume)
	}
	return append(args, "-"), nil
}

// CodexEnv is what a start adds to Codex's environment: the zone its
// words of a limit's reset are said in.
var CodexEnv = []string{"TZ=UTC"}

// codexNotPassed are the variables a start of the platform's never passes
// on to a Codex: what the shell Codex runs its hooks through, or that
// shell's loader, reads before the hook, which would silence the managed
// hook (ADR 0148, decision 9, the limit).
var codexNotPassed = []string{"BASH_ENV", "ENV", "LD_PRELOAD", "LD_AUDIT"}

// CodexEnviron is the environment a start of the platform's gives Codex,
// of its own (env, as os.Environ gives it): without codexNotPassed, with
// CodexEnv.
func CodexEnviron(env []string) []string {
	out := make([]string, 0, len(env)+len(CodexEnv))
next:
	for _, kv := range env {
		for _, name := range codexNotPassed {
			if strings.HasPrefix(kv, name+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return append(out, CodexEnv...)
}

// CodexNotes are what a start of a Codex from this pod says of deny rules
// that are held less far on Codex than they read (Permit.Notes): nothing
// where the pod is under none.
func (p Pod) CodexNotes() []string {
	if !p.DenyRules && !p.Restricted {
		return nil
	}
	file := p.Rules
	if file == "" {
		file = PermitFile
	}
	permit, err := LoadPermit(file)
	if err != nil {
		return nil
	}
	return permit.Notes()
}

// CodexTurn is what a `codex exec --json` stream says.
type CodexTurn struct {
	// Thread is the conversation's id (thread.started).
	Thread string
	// Result is the last answer's text (the last agent_message).
	Result string
	// Completed counts turn.completed: a turn a blocked Stop made go on
	// is one more.
	Completed int
	// Failed: the stream ended on turn.failed, or with no turn completed;
	// Error is why, as Codex said it.
	Failed bool
	Error  string
	// Limit: the turn was refused for the plan's usage limit; Reset is
	// when Codex said it resets, zero where it said no time it can read.
	Limit bool
	Reset time.Time
	// Total is the conversation's whole use as the last turn.completed
	// said it, in Codex's kinds of token (input_tokens with the cached
	// among them, cached_input_tokens, cache_write_input_tokens,
	// output_tokens with the reasoning among them,
	// reasoning_output_tokens); nil where no turn completed.
	Total map[string]int64
	// Subagents are the conversations of the subagents it started, by
	// their thread ids, in the order first seen.
	Subagents []string
	// Kinds are the events' types, in order.
	Kinds []string
}

// ReadCodexExec reads a `codex exec --json` stream, seen at now (for a
// reset said as a time of day).
func ReadCodexExec(out []byte, now time.Time) CodexTurn {
	var t CodexTurn
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var e struct {
			Type     string     `json:"type"`
			ThreadID string     `json:"thread_id"`
			Usage    counts     `json:"usage"`
			Message  string     `json:"message"`
			Error    errorWords `json:"error"`
			Item     struct {
				Type      string   `json:"type"`
				Text      string   `json:"text"`
				Tool      string   `json:"tool"`
				Receivers []string `json:"receiver_thread_ids"`
			} `json:"item"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Type == "" {
			continue
		}
		t.Kinds = append(t.Kinds, e.Type)
		switch e.Type {
		case "thread.started":
			if t.Thread == "" {
				t.Thread = e.ThreadID
			}
		case "turn.started":
			// A turn after a failed one (a blocked Stop's) starts clean.
			t.Failed, t.Error = false, ""
		case "turn.completed":
			t.Completed++
			t.Failed, t.Error = false, ""
			if e.Usage != nil {
				t.Total = e.Usage
			}
		case "turn.failed":
			t.Failed, t.Error = true, e.Error.Message
		case "item.completed", "item.started":
			switch e.Item.Type {
			case "agent_message":
				if e.Type == "item.completed" {
					t.Result = e.Item.Text
				}
			case "collab_tool_call":
				if e.Item.Tool == "spawn_agent" {
					for _, id := range e.Item.Receivers {
						if !seen[id] {
							seen[id] = true
							t.Subagents = append(t.Subagents, id)
						}
					}
				}
			}
		}
	}
	if t.Completed == 0 && !t.Failed {
		t.Failed = true
		t.Error = "the stream ended with no turn completed"
	}
	if t.Failed {
		t.Limit, t.Reset = CodexLimit(t.Error, now)
	}
	return t
}

// codexLimitWords is how Codex says the plan's usage limit (its
// usage_limit_reached), and codexReset the time it says it resets.
var (
	codexLimitWords = regexp.MustCompile(`(?i)hit your usage limit`)
	codexReset      = regexp.MustCompile(`(?i)try again at (?:([A-Z][a-z]{2})[a-z]*\.? (\d{1,2})(?:st|nd|rd|th)?, (\d{4}) )?(\d{1,2}):(\d{2}) ?([AP]M)`)
)

// CodexLimit says whether Codex's words are its refusal for the plan's
// usage limit, and when it said the limit resets (in UTC, as a start
// gives it TZ=UTC; a time of day with no date is today's, or tomorrow's
// where it has passed); zero where it said none.
func CodexLimit(words string, now time.Time) (bool, time.Time) {
	if !codexLimitWords.MatchString(words) {
		return false, time.Time{}
	}
	m := codexReset.FindStringSubmatch(words)
	if m == nil {
		return true, time.Time{}
	}
	clock := fmt.Sprintf("%s:%s %s", m[4], m[5], strings.ToUpper(m[6]))
	now = now.UTC()
	if m[1] != "" {
		at, err := time.ParseInLocation("Jan 2 2006 3:04 PM", fmt.Sprintf("%s %s %s %s", m[1], m[2], m[3], clock), time.UTC)
		if err != nil {
			return true, time.Time{}
		}
		return true, at
	}
	day, err := time.ParseInLocation("3:04 PM", clock, time.UTC)
	if err != nil {
		return true, time.Time{}
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), day.Hour(), day.Minute(), 0, 0, time.UTC)
	if !at.After(now) {
		at = at.Add(24 * time.Hour)
	}
	return true, at
}

// CodexUse is a run's use in the kinds the platform's records read for
// either harness (as the meter writes Codex's: ADR 0148, decision 3):
// the input not cached as input_tokens, the cached as
// cache_read_input_tokens, what Codex says it wrote to a cache as
// cache_creation_input_tokens, the output (reasoning included) as
// output_tokens. Each is the total after less the total before (nil for
// a new conversation); nothing where after is nil.
func CodexUse(after, before map[string]int64) map[string]int64 {
	if after == nil {
		return nil
	}
	d := func(k string) int64 { return max(after[k]-before[k], 0) }
	cached := d("cached_input_tokens")
	out := map[string]int64{
		"input_tokens":                max(d("input_tokens")-cached, 0),
		"cache_read_input_tokens":     cached,
		"cache_creation_input_tokens": d("cache_write_input_tokens"),
		"output_tokens":               d("output_tokens"),
	}
	for k, n := range out {
		if n == 0 {
			delete(out, k)
		}
	}
	return out
}

// CodexConversation is what Codex's file of a conversation says, under
// a CODEX_HOME: sessions/YYYY/MM/DD/rollout-TIME-ID.jsonl.
type CodexConversation struct {
	// File is its path; empty where there is none.
	File string
	// Dir is the working directory it began in.
	Dir string
	// Model is the model its last turn was on.
	Model string
	// Total is its whole use as its last count said it (Codex's kinds);
	// nil where it counted nothing.
	Total map[string]int64
}

// FindCodexConversation reads the conversation id has under home; its
// File is empty where there is none.
func FindCodexConversation(home, id string) (CodexConversation, error) {
	var c CodexConversation
	if !codexThreadID.MatchString(id) {
		return c, fmt.Errorf("%q is not a conversation's id of Codex's", id)
	}
	found, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl"))
	if len(found) == 0 {
		return c, nil
	}
	sort.Strings(found)
	c.File = found[len(found)-1]
	f, err := os.Open(c.File)
	if err != nil {
		return c, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type  string `json:"type"`
				Cwd   string `json:"cwd"`
				Model string `json:"model"`
				Info  *struct {
					Total counts `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch {
		case l.Type == "session_meta" && c.Dir == "":
			c.Dir = l.Payload.Cwd
		case l.Type == "turn_context":
			if l.Payload.Model != "" {
				c.Model = l.Payload.Model
			}
		case l.Type == "event_msg" && l.Payload.Type == "token_count" && l.Payload.Info != nil && l.Payload.Info.Total != nil:
			c.Total = l.Payload.Info.Total
		}
	}
	return c, sc.Err()
}

// counts is a use's counts as Codex writes them: what is not a whole
// number (a later release's cost, an object of details) is left out, not
// the line it is on.
type counts map[string]int64

func (c *counts) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		*c = nil
		return nil
	}
	out := counts{}
	for k, v := range m {
		var n int64
		if json.Unmarshal(v, &n) == nil {
			out[k] = n
		}
	}
	*c = out
	return nil
}

// errorWords is an error's words, as an object's message or as a string.
type errorWords struct{ Message string }

func (e *errorWords) UnmarshalJSON(b []byte) error {
	var o struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &o) == nil {
		e.Message = o.Message
	} else {
		_ = json.Unmarshal(b, &e.Message)
	}
	return nil
}
