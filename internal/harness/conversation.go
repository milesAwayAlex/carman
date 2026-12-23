package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The conversation (ADR 0148, decision 4, "The conversation"; slice C2):
// where each harness keeps a conversation, and the readers the platform has
// of it: which harness's home holds an id, the directory it was held in,
// the model of its last turn, its name, and on Codex a turn cut by an
// error at a terminal.
//
// The first harness keeps a conversation as ~/.claude/projects/FOLDER/ID.jsonl,
// FOLDER made from the directory's path. Codex (0.177.4) keeps one as
// $CODEX_HOME/sessions/YYYY/MM/DD/rollout-TIME-ID.jsonl (compressed to
// .jsonl.zst after a week, which these readers do not read), its first
// record a session_meta with the id and the directory, a turn_context at
// each turn with its model and effort, and its name in
// $CODEX_HOME/session_index.jsonl ({id, thread_name, updated_at}, the last
// line of an id the one that holds; the TUI names a thread by its first
// prompt, and /rename by a person's word). Codex has no flag that names a
// thread at its start: the platform keeps which conversation a named
// standing session is in a file of its own (CodexSessionsDir).

// Conversation is what is read of one conversation.
type Conversation struct {
	Harness Kind
	ID      string
	// File is where the harness keeps it.
	File string
	// Dir is the directory it was held in: Codex's session_meta's; the
	// first harness's last record's.
	Dir string
	// Model is the model of its last turn: Codex's last turn_context's;
	// the first harness's last answer's that is no <synthetic> one.
	Model string
	// Effort is the effort of its last turn, where the harness keeps one
	// (Codex's turn_context; empty where it was its default).
	Effort string
	// Name is its name or title, where known: Codex's thread_name, the
	// first harness's customTitle (its --name).
	Name string
	// Compressed: Codex's file is compressed (.jsonl.zst), which is not
	// read here: its directory, model and effort are not known.
	Compressed bool
}

// An id is a file's name: no path, no pattern.
var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// CodexFile is the file of Codex's conversation id under home
// (CODEX_HOME), or "" where there is none. A compressed one (.jsonl.zst)
// is found too: Codex resumes it, these readers do not read it.
func CodexFile(home, id string) string {
	if home == "" || !safeID.MatchString(id) {
		return ""
	}
	for _, ext := range []string{".jsonl", ".jsonl.zst"} {
		if files, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+ext)); len(files) > 0 {
			return files[0]
		}
	}
	return ""
}

// ClaudeFile is the file of the first harness's conversation id under
// projects (~/.claude/projects), or "".
func ClaudeFile(projects, id string) string {
	if projects == "" || !safeID.MatchString(id) {
		return ""
	}
	if files, _ := filepath.Glob(filepath.Join(projects, "*", id+".jsonl")); len(files) > 0 {
		return files[0]
	}
	return ""
}

// Find is the conversation id in whichever harness's home holds it, read;
// ok is false where neither does. Codex's home is asked first: its ids are
// its own, and a first harness's id is never one of them.
func Find(codexHome, projects, id string) (Conversation, bool) {
	if f := CodexFile(codexHome, id); f != "" {
		c := ReadCodex(f)
		c.ID = id
		c.Name = CodexName(codexHome, id)
		return c, true
	}
	if f := ClaudeFile(projects, id); f != "" {
		c := ReadClaude(f)
		c.ID = id
		return c, true
	}
	return Conversation{}, false
}

// lines calls each for every line of file, whatever its length.
func lines(file string, each func([]byte)) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			each(line)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// codexRecord is a line of a Codex conversation, in the part read.
type codexRecord struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Cwd    string `json:"cwd"`
		Model  string `json:"model"`
		Effort string `json:"effort"`
		TurnID string `json:"turn_id"`
		Error  *struct {
			Message string          `json:"message"`
			Info    json.RawMessage `json:"codex_error_info"`
		} `json:"error"`
	} `json:"payload"`
}

// ReadCodex reads a Codex conversation's file: its id and directory from
// its session_meta, the model and effort of its last turn_context.
func ReadCodex(file string) Conversation {
	c := Conversation{Harness: Codex, File: file}
	if strings.HasSuffix(file, ".zst") {
		c.Compressed = true
		return c
	}
	_ = lines(file, func(b []byte) {
		// The session_meta holds the instructions, whole: only its fields
		// are read, and only records that can be of use are parsed.
		if !bytes.Contains(b, []byte(`"session_meta"`)) && !bytes.Contains(b, []byte(`"turn_context"`)) {
			return
		}
		var r codexRecord
		if json.Unmarshal(b, &r) != nil {
			return
		}
		switch r.Type {
		case "session_meta":
			if c.ID == "" {
				c.ID, c.Dir = r.Payload.ID, r.Payload.Cwd
			}
		case "turn_context":
			if r.Payload.Model != "" {
				c.Model, c.Effort = r.Payload.Model, r.Payload.Effort
			}
		}
	})
	return c
}

// CodexAside says why the thread whose conversation is file is not the
// one a person works in at Codex's TUI, but one it runs beside it, or ""
// where it is that one (or its file does not say). Read from the file's
// session_meta, as Codex 0.177.4 writes it (codex-rs/protocol, SessionMeta):
// its source a sub-agent's ({"subagent": "review" | {"thread_spawn": ...} |
// ...}) or Codex's own ({"internal": "memory_consolidation" | "guardian"}),
// or attached_thread (a side chat kept beside its conversation). A /fork,
// whose thread the TUI goes on in, is the person's.
func CodexAside(file string) string {
	if strings.TrimSpace(file) == "" || strings.HasSuffix(file, ".zst") {
		return ""
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	// The first record; it holds the instructions whole.
	b, err := bufio.NewReaderSize(f, 64<<10).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return ""
	}
	var r struct {
		Type    string `json:"type"`
		Payload struct {
			Source   json.RawMessage `json:"source"`
			Attached bool            `json:"attached_thread"`
		} `json:"payload"`
	}
	if json.Unmarshal(b, &r) != nil || r.Type != "session_meta" {
		return ""
	}
	var source map[string]json.RawMessage
	if json.Unmarshal(r.Payload.Source, &source) == nil {
		if kind, ok := source["subagent"]; ok {
			return "a sub-agent's thread (" + errorKind(kind) + ")"
		}
		if kind, ok := source["internal"]; ok {
			return "Codex's own thread (" + errorKind(kind) + ")"
		}
	}
	if r.Payload.Attached {
		return "a side chat"
	}
	return ""
}

// CodexName is the name Codex's index gives a conversation: its last
// line for the id.
func CodexName(home, id string) string {
	name := ""
	_ = lines(filepath.Join(home, "session_index.jsonl"), func(b []byte) {
		var e struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(b, &e) == nil && e.ID == id {
			name = e.Name
		}
	})
	return name
}

// ReadClaude reads a first harness's conversation: the directory its last
// record was written in, the model of its last answer that is no
// <synthetic> one (the harness's own entry for an error), its last
// customTitle.
func ReadClaude(file string) Conversation {
	c := Conversation{Harness: Claude, File: file, ID: strings.TrimSuffix(filepath.Base(file), ".jsonl")}
	_ = lines(file, func(b []byte) {
		var e struct {
			Type    string `json:"type"`
			Cwd     string `json:"cwd"`
			Title   string `json:"customTitle"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &e) != nil {
			return
		}
		if e.Cwd != "" {
			c.Dir = e.Cwd
		}
		if e.Title != "" {
			c.Name = e.Title
		}
		if e.Type == "assistant" && e.Message.Model != "" && e.Message.Model != "<synthetic>" {
			c.Model = e.Message.Model
		}
	})
	return c
}

// A cut turn at a terminal (ADR 0148, decision 7): Codex has no event for a
// turn its API's error ended, and calls no Stop then. Its TUI shows the
// error ("■ stream disconnected before completion: ...") and, in its
// conversation, ends the turn with a task_complete that carries the error
// (Codex 0.177.4: {"type":"task_complete","turn_id":...,
// "last_agent_message":null,"error":{"message":...,"codex_error_info":...}}),
// after its retries. The error's own event is not kept in the file.

// CodexCut says whether a Codex conversation's last turn was cut by an
// error: its last turn's end (task_complete) carries one, and no turn has
// begun since. key is the turn's id, so that each cut is told once; words
// are Codex's, with its kind of error. A refusal for the plan's usage
// limit (usage_limit_exceeded) is no cut: going on does not help until the
// limit's reset (decision 8). Only the end of a long file is read. A last
// line that does not read whole (being written) may be a turn's start:
// no cut is said until it does.
func CodexCut(file string) (key, words string, ok bool) {
	key, words, ended := CodexTurnEnd(file)
	if !ended || words == "" {
		return "", "", false
	}
	return key, words, true
}

// CodexTurnEnd says how a Codex conversation's last turn ended, where no
// turn has begun since (ADR 0148, slice C3): ended, with key its turn's
// id (else the time of the record that ended it), and cut the error's
// words where an error cut it (as CodexCut says them; a turn the plan's
// limit refused is ended and not cut). A turn a person interrupted
// (turn_aborted) is ended too: Codex calls no Stop hook for it at a
// terminal. Only the end of a long file is read; a last line that does
// not read whole may be a turn's start, and nothing is said.
func CodexTurnEnd(file string) (key, cut string, ended bool) {
	r, ok := codexLastTurn(file)
	if !ok {
		return "", "", false
	}
	key = r.Payload.TurnID
	if key == "" {
		key = r.Payload.Type + "@" + r.Timestamp
	}
	e := r.Payload.Error
	if r.Payload.Type == "turn_aborted" || e == nil || r.Payload.TurnID == "" {
		return key, "", true
	}
	info := errorKind(e.Info)
	if info == "usage_limit_exceeded" {
		return key, "", true
	}
	words := strings.TrimSpace(e.Message)
	if words == "" {
		words = "an error of the model's API"
	}
	if info != "" {
		words += " (" + info + ")"
	}
	return key, words, true
}

// CodexTurnEndedAt is when a Codex conversation's last turn ended, by the
// record that ended it; zero where a turn has begun since.
func CodexTurnEndedAt(file string) time.Time {
	r, ok := codexLastTurn(file)
	if !ok {
		return time.Time{}
	}
	at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	return at
}

// CodexInterrupted says a person interrupted a Codex conversation's last
// turn, and none has begun since: Codex then starts no turn for what is
// queued (CodexQueue) until one it is given at its prompt has ended, in a
// TUI opened again on the conversation too (seen on 0.177.4).
func CodexInterrupted(file string) bool {
	r, ok := codexLastTurn(file)
	return ok && r.Payload.Type == "turn_aborted"
}

// codexLastTurn is the record that ended a Codex conversation's last turn,
// where it has one and no turn has begun since.
func codexLastTurn(file string) (codexRecord, bool) {
	f, err := os.Open(file)
	if err != nil {
		return codexRecord{}, false
	}
	defer f.Close()
	const tail = 512 << 10
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		f.Seek(st.Size()-tail, io.SeekStart)
	}
	b, _ := io.ReadAll(f)
	ls := bytes.Split(b, []byte("\n"))
	for i := len(ls) - 1; i >= 0; i-- {
		if len(bytes.TrimSpace(ls[i])) == 0 {
			continue
		}
		if !json.Valid(ls[i]) {
			return codexRecord{}, false
		}
		ls = ls[:i+1]
		break
	}
	for i := len(ls) - 1; i >= 0; i-- {
		if !bytes.Contains(ls[i], []byte(`"event_msg"`)) {
			continue
		}
		var r codexRecord
		if json.Unmarshal(ls[i], &r) != nil || r.Type != "event_msg" {
			continue
		}
		switch r.Payload.Type {
		case "task_started", "turn_started":
			return codexRecord{}, false
		case "turn_aborted", "task_complete", "turn_complete":
			return r, true
		}
	}
	return codexRecord{}, false
}

// errorKind is the name of Codex's kind of error: a word, or the one key
// of an object ({"response_stream_disconnected": {...}}).
func errorKind(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		for k := range m {
			return k
		}
	}
	return ""
}

// CodexSessionsDir is where a standing pod keeps which Codex conversation
// each named session is in, one file a name holding its id (the pod's
// backup keeps it with the home): Codex has no --name to find a
// conversation by, as the first harness's customTitle is found.
func CodexSessionsDir(home string) string {
	return filepath.Join(home, ".config", "agent", "codex-sessions")
}

// CodexSessionOf is the conversation a named session is in, where the pod
// keeps one, Codex's home has it, and it was held in dir (its
// session_meta's directory): a name opened in another directory starts a
// new conversation, as the first harness's finds its own by the name among
// that directory's alone. One compressed (its directory not read) is not
// gone on with by its name; by its id it is.
func CodexSessionOf(home, codexHome, name, dir string) (id, file string) {
	if !safeID.MatchString(name) || dir == "" {
		return "", ""
	}
	b, err := os.ReadFile(filepath.Join(CodexSessionsDir(home), name))
	if err != nil {
		return "", ""
	}
	id = strings.TrimSpace(string(b))
	if file = CodexFile(codexHome, id); file == "" {
		return "", ""
	}
	if c := ReadCodex(file); c.Dir == "" || filepath.Clean(c.Dir) != filepath.Clean(dir) {
		return "", ""
	}
	return id, file
}

// KeepCodexSession writes which conversation a named session is in. A
// conversation is one name's: another name kept for the same one (a
// session opened on another's id, or a /resume in Codex's TUI) is no
// longer kept, the newest name winning, so that a pod's start does not
// open two windows on one conversation.
func KeepCodexSession(home, name, id string) error {
	if !safeID.MatchString(name) || !safeID.MatchString(id) {
		return os.ErrInvalid
	}
	dir := CodexSessionsDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeWhole(filepath.Join(dir, name), []byte(id+"\n"), 0o600); err != nil {
		return err
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() == name || !e.Type().IsRegular() || !safeID.MatchString(e.Name()) {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && strings.TrimSpace(string(b)) == id {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// CodexCutMark is where the pod's watcher keeps the cut turn of Codex's
// conversation id it last told (ADR 0148, decision 7): in the home, beside
// which conversation each name is in, so that a pod started again (whose
// /tmp is new) does not tell a resumed conversation's old cut again.
func CodexCutMark(home, id string) string {
	if home == "" || !safeID.MatchString(id) {
		return ""
	}
	return filepath.Join(CodexSessionsDir(home), ".cut", id)
}
