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
//     those it called in turn. They stand in where a subagent has no turn
//     of its own on file;
//   - a conversation has one file, named by its id, and another for each
//     time a person at the terminal took it back to an earlier prompt
//     (rollout-TIME-THREAD_ROLLOUT.jsonl). One forked from another begins
//     with that one's marks, given the time of the fork: session_meta's
//     subagent_history_start_ordinal says where a subagent's own begin;
//   - nothing waits for one at a turn's end: `codex exec` shuts it down as
//     it exits, and the file of one so ended may not say so.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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

// The gate reads what each conversation's file says as marks, and keeps
// them, so that a Stop reads only what was written since the last one.
type (
	// CodexGate reads the subagents in flight of a session's conversation,
	// at each of its turns' ends.
	CodexGate struct {
		mu    sync.Mutex
		files map[string]*codexFile
	}
	// codexFile is a conversation's file as far as it was read.
	codexFile struct {
		read int64
		// thread is the conversation's id; begins, the ordinal its own
		// marks begin at, where it was forked.
		thread string
		begins uint64
		marks  []codexMark
	}
	// codexMark is one thing a file says, at a time.
	codexMark struct {
		kind codexMarkKind
		at   time.Time
		// from is when the call that made the mark began, where the file
		// says it.
		from time.Time
		// agent is the subagent it is about, with its name and prompt;
		// call, the call's id.
		agent, name, prompt, call string
	}
	codexMarkKind int
)

const (
	codexNamed      codexMarkKind = iota // a subagent named, no more
	codexExecBegan                       // a turn of a codex exec began, in a process of its own
	codexBegan                           // a turn of the conversation's own began
	codexEnded                           // and ended
	codexSpawned                         // a subagent was made, and given its task
	codexInteracted                      // v2: a message reached a subagent, by the call
	codexFollowup                        // v2: the call was of followup_task
	codexGiven                           // v1: a subagent was given more work
	codexTold                            // the caller was told that a subagent ended
	codexUnread                          // a line that may be a mark is too long to read
)

// codexSettle is how long, and how often, the gate looks again where a
// subagent was given work as its turn ended: the turn that work starts is
// on file within milliseconds, or the turn that ended had taken it in.
const (
	codexSettle      = 75 * time.Millisecond
	codexSettleTries = 4
)

// ErrCodexGateLate says that the files were not read to their end in the
// time given; what was read is kept, and the next reading goes on there.
var ErrCodexGateLate = errors.New("reading the subagents' conversations took longer than a turn's end can wait")

// CodexSubagentsInFlight is one reading by a gate that has read nothing
// yet (see CodexGate.InFlight).
func CodexSubagentsInFlight(path string, since time.Time) ([]CodexSubagent, error) {
	return new(CodexGate).InFlight(path, since, time.Time{})
}

// InFlight are the subagents still working of the conversation whose file
// (Codex's rollout) is path, those that its subagents called included, in
// the order they were first named. Only what was written since the codex
// process at work began counts: since, where the caller knows when that
// was (zero: not known), and at the latest the last turn a `codex exec`
// began (its task_started, turn trigger exec, in the conversation's own
// file). A subagent runs inside its process and ends with it, and one in
// flight when an earlier process ended is told ended nowhere. until is
// when to stop reading (zero: at the end).
//
// One works where the last turn its own file says began has not ended, or
// where it was given more work that no turn of its has taken up. One whose
// file says no turn of its own, or that has none, is taken to work from
// when it was given work until a conversation that called it is told it
// ended. An error says that something could not be read, and comes with
// what the rest says: one of the subagents may work and not be named.
func (g *CodexGate) InFlight(path string, since, until time.Time) ([]CodexSubagent, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for try := 1; ; try++ {
		working, unsettled, err := g.look(path, since, until)
		late := !until.IsZero() && !time.Now().Add(codexSettle).Before(until)
		if len(unsettled) == 0 || err != nil || try == codexSettleTries && !late {
			return working, err
		}
		if late {
			// No time to see which it is: it may work.
			return append(working, unsettled...), nil
		}
		time.Sleep(codexSettle)
	}
}

// codexAgent is what the files say of one subagent: when it was made,
// last given more work (the call began, the work reached it) and told
// ended to one that called it, and when its last turn began and ended.
type codexAgent struct {
	CodexSubagent
	spawned, told  time.Time
	given, reached time.Time
	began, ended   time.Time
	working        bool
	unread         bool // its file was not read to its end
}

// look reads what the files say now: the subagents that work, and those
// that were given work as a turn of theirs ended and may be about to.
func (g *CodexGate) look(path string, since, until time.Time) (working, unsettled []CodexSubagent, err error) {
	root, err := g.file(path, until)
	if err != nil && !errors.Is(err, ErrCodexGateLate) {
		return nil, nil, err
	}
	own := root.thread
	var bad error
	note := func(e error) {
		if bad == nil {
			bad = e
		}
	}
	note(err)
	// All that is written is read before anything is decided: one may be
	// given work by any other, whichever was named first.
	files := codexThreads(path)
	mine := files[own]
	if !slices.Contains(mine, path) {
		mine = append(mine, path)
	}
	said, _ := g.thread(mine, until, note)
	cut := since
	for _, m := range said {
		if m.kind == codexExecBegan && m.at.After(cut) {
			cut = m.at // a new `codex exec`: nothing of the processes before it runs
		}
	}
	agents := map[string]*codexAgent{}
	var order []string
	followups := map[string]time.Time{}
	type reached struct {
		agent string
		codexMark
	}
	var interacted []reached
	take := func(marks []codexMark, a *codexAgent) {
		for _, m := range marks {
			if m.at.Before(cut) {
				continue
			}
			var of *codexAgent
			if m.agent != "" {
				if of = agents[m.agent]; of == nil {
					of = &codexAgent{CodexSubagent: CodexSubagent{ID: m.agent}}
					agents[m.agent] = of
					order = append(order, m.agent)
				}
				if m.name != "" {
					of.Name = m.name
				}
				if m.prompt != "" && m.kind == codexSpawned {
					of.Prompt = m.prompt
				}
			}
			switch m.kind {
			case codexBegan, codexExecBegan:
				if a != nil {
					a.began, a.working = m.at, true
				}
			case codexEnded:
				if a != nil {
					a.ended, a.working = m.at, false
				}
			case codexSpawned:
				of.spawned = latest(of.spawned, m.at)
			case codexTold:
				of.told = latest(of.told, m.at)
			case codexGiven:
				of.give(m.from, m.at)
			case codexFollowup:
				followups[m.call] = m.at
			case codexInteracted:
				interacted = append(interacted, reached{m.agent, m})
			case codexUnread:
				note(fmt.Errorf("a line of %s is too long to read", m.name))
			}
		}
	}
	take(said, nil)
	for i := 0; i < len(order); i++ { // order grows as the files read name more
		if id := order[i]; id != own { // own: the session itself, which a subagent wrote to
			marks, whole := g.thread(files[id], until, note)
			agents[id].unread = !whole
			take(marks, agents[id])
		}
	}
	for _, r := range interacted {
		if called, ok := followups[r.call]; ok {
			from := r.from
			if from.IsZero() || called.Before(from) {
				from = called
			}
			agents[r.agent].give(from, r.at)
		}
	}
	for _, id := range order {
		if id == own {
			continue
		}
		a := agents[id]
		switch {
		case a.unread:
			// Not said to work or not: the error stands for it.
		case a.began.IsZero():
			if a.spawned.After(a.told) || a.reached.After(a.told) {
				working = append(working, a.CodexSubagent)
			}
		case a.working:
			working = append(working, a.CodexSubagent)
		case a.given.IsZero() || !a.began.Before(a.given):
			// No more work, or a turn began on it and ended.
		case a.ended.Before(a.given):
			working = append(working, a.CodexSubagent) // its turn is about to begin
		default:
			unsettled = append(unsettled, a.CodexSubagent)
		}
	}
	return working, unsettled, bad
}

// give notes that the subagent was given more work, by a call that began
// at from and had reached it at at.
func (a *codexAgent) give(from, at time.Time) {
	if from.IsZero() || at.Before(from) {
		from = at
	}
	a.given, a.reached = latest(a.given, from), latest(a.reached, at)
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// thread are the marks of a conversation's files, in their order in time.
// What does not read is noted, and they are then not whole.
func (g *CodexGate) thread(paths []string, until time.Time, note func(error)) (marks []codexMark, whole bool) {
	whole = true
	for _, p := range paths {
		f, err := g.file(p, until)
		if err != nil {
			note(err)
			whole = false
		}
		if f != nil {
			marks = append(marks, f.marks...)
		}
	}
	if len(paths) > 1 {
		slices.SortStableFunc(marks, func(a, b codexMark) int { return a.at.Compare(b.at) })
	}
	return marks, whole
}

var codexFileName = regexp.MustCompile(`^rollout-.*?-([0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})(?:_[0-9a-fA-F-]{36})?\.jsonl$`)

// codexThreadOf is the id of the conversation a file is of, by its name
// (rollout-TIME-THREAD.jsonl, or rollout-TIME-THREAD_ROLLOUT.jsonl of one
// taken back to an earlier prompt); "" where the name says none.
func codexThreadOf(path string) string {
	if m := codexFileName.FindStringSubmatch(filepath.Base(path)); m != nil {
		return m[1]
	}
	return ""
}

var codexDay = regexp.MustCompile(`/[0-9]{4}/[0-9]{2}/[0-9]{2}$`)

// codexThreads are the conversations' files beside the one at path, by the
// conversation: those in the tree of days it is in (sessions/YYYY/MM/DD),
// or in its directory.
func codexThreads(path string) map[string][]string {
	dir := filepath.Dir(path)
	pattern := globQuote(dir)
	if codexDay.MatchString(dir) {
		pattern = globQuote(codexDay.ReplaceAllString(dir, "")) + "/*/*/*"
	}
	found, _ := filepath.Glob(pattern + "/rollout-*.jsonl")
	out := map[string][]string{}
	for _, f := range found {
		if id := codexThreadOf(f); id != "" {
			out[id] = append(out[id], f)
		}
	}
	return out
}

// globQuote is a directory's path with nothing in it that Glob reads as
// a pattern.
func globQuote(dir string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(dir)
}

// file reads on in a conversation's file, from where it was read to; nil
// where it cannot be opened.
func (g *CodexGate) file(path string, until time.Time) (*codexFile, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return nil, err
	}
	f := g.files[path]
	if f == nil || info.Size() < f.read {
		f = &codexFile{thread: codexThreadOf(path)}
		if g.files == nil {
			g.files = map[string]*codexFile{}
		}
		g.files[path] = f
	}
	if info.Size() == f.read {
		return f, nil
	}
	if _, err := in.Seek(f.read, io.SeekStart); err != nil {
		return f, err
	}
	r := bufio.NewReaderSize(in, codexChunk)
	for {
		if !until.IsZero() && time.Now().After(until) {
			return f, ErrCodexGateLate
		}
		n, err := f.line(r, path)
		f.read += n
		if err == io.EOF {
			return f, nil
		}
		if err != nil {
			return f, err
		}
	}
}

// A line is read whole up to codexLongest where it may be a mark, which its
// first codexChunk says; any other is passed over at any length (a picture
// in a conversation is a line of many megabytes).
const (
	codexChunk   = 1 << 20
	codexLongest = 64 << 20
)

// line reads one line and says how long it was; one not yet written to its
// end is left for the next reading (io.EOF).
func (f *codexFile) line(r *bufio.Reader, path string) (int64, error) {
	chunk, err := r.ReadSlice('\n')
	n := int64(len(chunk))
	if err == nil {
		if codexGateLine(chunk) {
			f.mark(chunk)
		}
		return n, nil
	}
	if err != bufio.ErrBufferFull {
		return 0, err
	}
	wanted := codexGateLine(chunk)
	var whole []byte
	if wanted {
		whole = bytes.Clone(chunk)
	}
	first := codexLineStart.FindSubmatch(chunk)
	for err == bufio.ErrBufferFull {
		chunk, err = r.ReadSlice('\n')
		n += int64(len(chunk))
		if wanted && n <= codexLongest {
			whole = append(whole, chunk...)
		}
	}
	if err != nil {
		return 0, err
	}
	switch {
	case wanted && n <= codexLongest:
		f.mark(whole)
	case wanted:
		m := codexMark{kind: codexUnread, name: filepath.Base(path)}
		if first != nil {
			m.at, _ = time.Parse(time.RFC3339Nano, string(first[1]))
		}
		if m.at.IsZero() {
			m.at = time.Now()
		}
		f.marks = append(f.marks, m)
	}
	return n, nil
}

// codexLineStart is how Codex begins a line: its time, its place, what it
// is of, and of which kind.
var codexLineStart = regexp.MustCompile(`^\{"timestamp":"([^"]*)",(?:"ordinal":([0-9]+),)?"type":"([a-z_]+)","payload":\{(?:"type":"([a-z_]+)")?`)

// codexGateLine says whether a line may be one the gate reads: a
// conversation's file is mostly other things, long ones.
func codexGateLine(line []byte) bool {
	has := func(marks ...string) bool {
		return slices.ContainsFunc(marks, func(m string) bool { return bytes.Contains(line, []byte(m)) })
	}
	if m := codexLineStart.FindSubmatch(line); m != nil {
		switch string(m[3]) + " " + string(m[4]) {
		case "event_msg task_started", "event_msg task_complete", "event_msg turn_aborted", "event_msg sub_agent_activity":
			return true
		case "event_msg item_completed":
			return has(`"CollabAgentToolCall"`, `"SubAgentActivity"`)
		case "response_item function_call":
			return has(`"followup_task"`)
		case "response_item message":
			return has("subagent_notification")
		}
		return string(m[3]) == "session_meta"
	}
	return has(`"session_meta"`, `"task_started"`, `"task_complete"`, `"turn_aborted"`, `"CollabAgentToolCall"`, `"SubAgentActivity"`,
		`"sub_agent_activity"`, `"followup_task"`, "subagent_notification")
}

// mark takes what a line says; one that does not read says nothing.
func (f *codexFile) mark(line []byte) {
	var rec codexGateRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	p, at := rec.Payload, rec.Timestamp
	if rec.Type == "session_meta" {
		// The first is the conversation's own; a fork's may be followed by
		// the one it was made from.
		if f.read == 0 && codexThreadID.MatchString(p.ID) {
			f.thread, f.begins = p.ID, p.Begins
		}
		return
	}
	if rec.Ordinal != nil && *rec.Ordinal < f.begins || p.copiedTurn(f.thread) {
		return
	}
	add := func(m codexMark) {
		m.at = at
		if p.StartedMS > 0 {
			m.from = time.UnixMilli(p.StartedMS)
		}
		f.marks = append(f.marks, m)
	}
	switch rec.Type + " " + p.Type {
	case "event_msg task_started":
		kind := codexBegan
		if p.Attribution.Trigger == "exec" {
			kind = codexExecBegan // of a subagent, a turn like any other
		}
		add(codexMark{kind: kind})
	case "event_msg task_complete", "event_msg turn_aborted":
		add(codexMark{kind: codexEnded})
	case "event_msg item_completed":
		if f.thread != "" && p.ThreadID != "" && p.ThreadID != f.thread {
			return // of the conversation this one was forked from
		}
		switch p.Item.Type {
		case "CollabAgentToolCall":
			p.Item.collab(add)
		case "SubAgentActivity":
			p.Item.activity(p.Item.ID, add)
		}
	case "event_msg sub_agent_activity":
		// The same in a conversation kept in Codex's older shape.
		p.activity(p.EventID, add)
	case "response_item function_call":
		if p.Name == "followup_task" {
			add(codexMark{kind: codexFollowup, call: p.CallID})
		}
	case "response_item message":
		if p.Role != "user" {
			return
		}
		for _, c := range p.Content {
			for _, m := range codexNotification.FindAllStringSubmatch(c.Text, -1) {
				var n struct {
					Path string `json:"agent_path"`
				}
				if json.Unmarshal([]byte(m[1]), &n) == nil && n.Path != "" {
					add(codexMark{kind: codexTold, agent: n.Path})
				}
			}
		}
	}
}

// codexActivity is v2's mark of what became of a subagent.
type codexActivity struct {
	Kind   string `json:"kind"`
	Thread string `json:"agent_thread_id"`
	Path   string `json:"agent_path"`
}

// activity notes what became of a subagent by the call id.
func (a codexActivity) activity(id string, add func(codexMark)) {
	if a.Thread == "" {
		return
	}
	m := codexMark{agent: a.Thread, name: a.Path, call: id}
	switch a.Kind {
	case "started":
		m.kind = codexSpawned
	case "interacted":
		m.kind = codexInteracted
	case "completed", "interrupted":
		m.kind = codexTold
	}
	add(m)
}

// codexCollab is v1's mark of a call about subagents.
type codexCollab struct {
	Tool      string   `json:"tool"`
	Status    string   `json:"status"`
	Receivers []string `json:"receiver_thread_ids"`
	Agents    []struct {
		ID       string `json:"thread_id"`
		Nickname string `json:"agent_nickname"`
	} `json:"receiver_agents"`
	Prompt string `json:"prompt"`
}

// collab notes the subagents a call was about.
func (c codexCollab) collab(add func(codexMark)) {
	for _, id := range c.Receivers {
		m := codexMark{agent: id, prompt: c.Prompt}
		for _, a := range c.Agents {
			if a.ID == id {
				m.name = a.Nickname
			}
		}
		if c.Status != "failed" {
			switch c.Tool {
			case "spawn_agent":
				m.kind = codexSpawned
			case "send_input":
				m.kind = codexGiven
			case "close_agent":
				m.kind = codexTold
			}
		}
		add(m)
	}
}

// codexGateRecord is a line of a conversation's file, as the gate reads it.
type codexGateRecord struct {
	Timestamp time.Time        `json:"timestamp"`
	Ordinal   *uint64          `json:"ordinal"`
	Type      string           `json:"type"`
	Payload   codexGatePayload `json:"payload"`
}

// copiedTurn says whether a mark is of a turn of the conversation this one
// (own) was forked from, where its file does not say where its own begin:
// its turns began before the fork did, and Codex's ids say when each was
// made (UUIDs of version 7, which sort by time).
func (p codexGatePayload) copiedTurn(own string) bool {
	return codexThreadID.MatchString(own) && codexThreadID.MatchString(p.TurnID) && p.TurnID < own
}

type codexGatePayload struct {
	Type string `json:"type"`
	// Of session_meta.
	ID     string `json:"id"`
	Begins uint64 `json:"subagent_history_start_ordinal"`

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
	StartedMS int64  `json:"started_at_ms"`
	ThreadID  string `json:"thread_id"`
	EventID   string `json:"event_id"`
	codexActivity
	Name    string `json:"name"`
	CallID  string `json:"call_id"`
	Role    string `json:"role"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
}
