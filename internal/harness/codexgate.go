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
//     subagent_history_start_ordinal says where a subagent's own begin, and
//     in the older shape of file the fork's own thread_settings_applied,
//     written at once with what was copied;
//   - a task given to a subagent is on its own file once it takes it up: v2
//     by an inter_agent_communication_metadata whose trigger_turn is true
//     and the agent_message after it, v1 by a message from the user, each
//     with the words of the call. One given while a turn of its runs may be
//     taken up by that turn, or begin the next, however long after it was
//     given, at once as that turn ends. One the turn had and had not said
//     it took up is lost as the turn is interrupted, and may be as it
//     fails, which no file says;
//   - session_meta, the first line of each file, says the session a
//     subagent is of (session_id). In a conversation begun by an older
//     Codex and kept in its shape of file, that is the only link to v1's;
//   - nothing waits for one at a turn's end: `codex exec` shuts it down as
//     it exits, and the file of one so ended may not say so.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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
		once sync.Once
		// reads is held by the one reading at a time; the rest is its.
		reads chan struct{}
		// files are those of the conversation whose file was path, one
		// that is gone since as it was last read.
		path  string
		files map[string]*codexFile
		// now is the clock, which a test sets by its files.
		now func() time.Time
	}
	// codexFile is a conversation's file as far as it was read.
	codexFile struct {
		meta codexHead
		info fs.FileInfo
		read int64
		// tail is the end of what was read: a file that no longer has it
		// there is another.
		tail  []byte
		marks []codexMark
		// torn is a line that may be a mark and is not written to its end,
		// at the time it says, or that of its reading.
		torn   bool
		tornAt time.Time
		// own is that its own marks began: what a fork's file has before
		// them is another conversation's (see mark).
		own bool
		// takes is that the last mark is of a task whose words come next.
		takes bool
	}
	// codexHead is what a file's first line says of its conversation.
	codexHead struct {
		thread, session string
		at              time.Time // when it was made
		// name is a subagent's, spawned that it is one a call made.
		name    string
		spawned bool
		// begins is the ordinal its own marks begin at, and forked that it
		// has another's before them, wherever they begin.
		begins *uint64
		forked bool
	}
	// codexMark is one thing a file says, at a time.
	codexMark struct {
		kind codexMarkKind
		at   time.Time
		// agent is the subagent it is about, with its name and prompt;
		// call, the call's id, or the turn's.
		agent, name, prompt, call string
		// text stands for the words of a task given or taken up, the same
		// for the same words; 0 where they are not known.
		text uint64
	}
	codexMarkKind int
)

const (
	codexNamed      codexMarkKind = iota // a subagent named, no more
	codexExecBegan                       // a turn of a codex exec began, in a process of its own
	codexBegan                           // a turn of the conversation's own began
	codexEnded                           // and ended
	codexTook                            // it took up a task (v2), or a message (v1)
	codexTookEvent                       // or a message as an event, in the older shape of file
	codexGiven                           // a subagent was given a task: made with it, or v1's send_input
	codexInteracted                      // v2: a message reached a subagent, by the call
	codexAsked                           // v2: a call that gives a task, with its words
	codexFollowup                        // v2: the same, of followup_task
	codexTold                            // the caller was told that a subagent ended
	codexStopped                         // the caller asked for a subagent's turn to be interrupted
	codexClosed                          // v1: the caller closed it
	codexUnread                          // a line that is a mark and does not read
)

// ErrCodexGateLate says that the files were not read to their end in the
// time given. The reading goes on, and the next one finds it done.
var ErrCodexGateLate = errors.New("reading the subagents' conversations took longer than a turn's end can wait")

// errCodexTorn says that a line was not written to its end yet.
var errCodexTorn = errors.New("a line of a conversation is not written to its end")

// A line not written to its end is looked at again so often, so long apart.
const (
	codexTornTries = 4
	codexTornWait  = 40 * time.Millisecond
)

// CodexSubagentsInFlight is one reading by a gate that has read nothing
// yet, however long it takes (see CodexGate.InFlight).
func CodexSubagentsInFlight(path string, since time.Time) ([]CodexSubagent, error) {
	return new(CodexGate).InFlight(path, since, 0)
}

// InFlight are the subagents still working of the conversation whose file
// (Codex's rollout) is path, those that its subagents called included, in
// the order they were first named. Only what was written since the codex
// process at work began counts: since, where the caller knows when that
// was (zero: not known), and at the latest the last turn a `codex exec`
// began (its task_started, turn trigger exec, in the conversation's own
// file). A subagent runs inside its process and ends with it, and one in
// flight when an earlier process ended is told ended nowhere.
//
// One works where the last turn its own file says began has not ended, or
// where a task it was given is still to be taken up (see waits). One whose
// file says no turn of its own, or that has none, is taken to work from
// when it was given a task until a conversation that called it is told it
// ended. An error says that something could not be read, and comes with
// what the rest says: a subagent may work and not be named.
//
// It answers within the time given (zero: any), with ErrCodexGateLate and
// no subagent where the files take longer.
func (g *CodexGate) InFlight(path string, since time.Time, within time.Duration) ([]CodexSubagent, error) {
	g.once.Do(func() { g.reads = make(chan struct{}, 1) })
	var late <-chan time.Time
	if within > 0 {
		t := time.NewTimer(within)
		defer t.Stop()
		late = t.C
	}
	select {
	case g.reads <- struct{}{}:
	case <-late:
		return nil, ErrCodexGateLate
	}
	type answer struct {
		working []CodexSubagent
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		defer func() { <-g.reads }()
		var a answer
		for try := 1; ; try++ {
			a.working, a.err = g.look(path, since)
			if !errors.Is(a.err, errCodexTorn) || try == codexTornTries {
				break
			}
			time.Sleep(codexTornWait)
		}
		done <- a
	}()
	select {
	case a := <-done:
		return a.working, a.err
	case <-late:
		return nil, ErrCodexGateLate
	}
}

// codexAgent is what the files say of one subagent: what it was given, by
// its callers' files, and its turns and what they took up, by its own; when
// it was last given a task; when its callers were told it ended, asked for
// its interruption, or closed it; and when its file was made, where none
// names it.
type codexAgent struct {
	CodexSubagent
	marks                              []codexMark
	last, told, stopped, closed, found time.Time
	// filed is that it has a file, which says where its own part begins;
	// partial, that this did not read whole, and gone, that it is no more.
	filed, partial, gone bool
}

// works says whether the subagent works at the time now, by what the files
// say: its last turn has not ended, or a task it was given may still begin
// one. Which tasks are still to come no file says for sure: one not said to
// be taken up may be lost, with a turn that was interrupted or failed before
// it said so. But Codex begins a turn on what waits at once, as the turn
// before ends or the task comes, and a turn begins with all that waits. So
// a task is no more to come once the subagent has been at rest for
// codexBegins, nor once a turn that began so long after it was given is over.
func (a *codexAgent) works(now time.Time) bool {
	closed := !a.closed.IsZero() && !a.closed.Before(a.last)
	if !a.filed || a.gone && a.told.After(a.last) {
		// Its turns are on no file, or its file ended before it did: it works
		// until its callers are told, and a while from when one was to be
		// interrupted, which says only that this was asked for.
		return !a.gone && len(a.marks) > 0 && !a.told.After(a.last) && !closed &&
			(!a.stopped.After(a.last) || !now.After(a.stopped.Add(codexBegins)))
	}
	slices.SortStableFunc(a.marks, func(x, y codexMark) int { return x.at.Compare(y.at) })
	// open are the tasks not said to be taken up; early, those said to be
	// that may be of a call whose mark is not written yet: it is written
	// within codexPause, though the turn may end before. One of no call is a
	// person's own message.
	var open, early []codexTask
	// says counts what is said to be taken up, as an item and as an event:
	// a file has one of them, or both of each.
	says := map[uint64]map[codexMarkKind]int{}
	clear := func() {
		open, early, says = nil, nil, map[uint64]map[codexMarkKind]int{}
	}
	runs, turn, rests, ended, began := false, "", a.found, time.Time{}, time.Time{}
	for _, m := range a.marks {
		if !runs && m.at.After(rests.Add(codexBegins)) {
			clear()
		}
		switch m.kind {
		case codexGiven:
			t := codexTask{text: m.text, at: m.at}
			i := slices.IndexFunc(early, func(e codexTask) bool { return e.text == m.text && !m.at.After(e.took.Add(codexPause)) })
			if i < 0 {
				open = append(open, t)
			} else {
				// It was this one, not one thought lost before, which is still
				// to come unless a turn began with it for sure: the one that
				// took this up, or one begun since, before the mark came.
				if e := early[i]; e.lost && !began.After(e.at.Add(codexBegins)) {
					open = append(open, e)
				}
				early = slices.Delete(early, i, i+1)
			}
			rests = latest(rests, m.at)
		case codexClosed:
			clear()
		case codexBegan:
			runs, turn, began = true, m.call, m.at
			open = slices.DeleteFunc(open, func(t codexTask) bool { return t.had })
			for i, t := range open {
				open[i].had = m.at.After(t.at.Add(codexBegins))
				open[i].lost = !ended.IsZero() && m.at.After(latest(ended, t.at).Add(codexPause))
			}
		case codexEnded:
			if m.call == "" || turn == "" || m.call == turn {
				runs, ended, rests = false, m.at, latest(rests, m.at)
				open = slices.DeleteFunc(open, func(t codexTask) bool { return t.had })
			}
		case codexTook, codexTookEvent:
			of := says[m.text]
			if of == nil {
				of = map[codexMarkKind]int{}
				says[m.text] = of
			}
			if of[m.kind]++; of[m.kind] <= of[codexTook+codexTookEvent-m.kind] {
				continue // said both ways
			}
			take := -1
			for i, t := range open {
				if t.text == m.text && (take < 0 || t.before(open[take])) {
					take = i
				}
			}
			if take < 0 {
				early = append(early, codexTask{text: m.text, took: m.at})
				continue
			}
			t := open[take]
			open = slices.Delete(open, take, take+1)
			if t.lost {
				t.took = m.at
				early = append(early, t)
			}
		}
	}
	if runs {
		return true
	}
	// Given something, or just made and about to be.
	return (len(open) > 0 || len(a.marks) == 0 && !a.found.IsZero()) && !now.After(rests.Add(codexBegins))
}

// codexTask is a task that a subagent was given.
type codexTask struct {
	text     uint64
	at, took time.Time
	// had says that the turn at work began with it, if it was not lost before.
	had bool
	// lost says that it likely was: the subagent was at rest with it for
	// codexPause before the turn at work began, and began none on it.
	lost bool
}

// before says whether, of two in the same words, t is the one rather taken
// up: one not likely lost, and the older.
func (t codexTask) before(o codexTask) bool {
	if t.lost != o.lost {
		return o.lost
	}
	return t.at.Before(o.at)
}

// codexPause is how long a subagent at rest may take to begin a turn on
// what waits, and a call to write that it gave a task already taken up,
// where that only tells apart two tasks in the same words.
const codexPause = 2 * time.Second

// codexBegins is how long after a turn ended, or after a task was given, one
// that waits may still not have begun its turn, on file. It is long for
// what Codex does at once, and short for a turn's end held for nothing.
const codexBegins = 10 * time.Second

// look reads what the files say now.
func (g *CodexGate) look(path string, since time.Time) ([]CodexSubagent, error) {
	var bad error
	note := func(err error) {
		if bad == nil || errors.Is(bad, errCodexTorn) {
			bad = err // one that another look cannot mend is said first
		}
	}
	if g.path != path {
		g.path, g.files = path, nil // what is kept of a conversation is cut to its own process
	}
	root, err := g.file(path)
	if err != nil {
		return nil, err
	}
	own, session := root.meta.thread, root.meta.session
	tree := codexTree(path, note)
	// One that is gone says what it said: what its subagent was given since
	// is in its callers' files, and those it called have their own.
	gone := map[string]bool{}
	for p, f := range g.files {
		if _, there := tree.at[p]; !there && p != path {
			if slices.ContainsFunc(tree.of[f.meta.thread], func(q string) bool { return filepath.Base(q) == filepath.Base(p) }) {
				delete(g.files, p) // archived, or taken back: read where it is now
				continue
			}
			gone[p] = true
			tree.of[f.meta.thread] = append(tree.of[f.meta.thread], p)
		}
	}
	mine := tree.of[own]
	if !slices.Contains(mine, path) {
		mine = append(mine, path)
	}
	// All that is written is read before anything is decided: one may be
	// given a task by any other, whichever was named first.
	said, _ := g.thread(mine, gone, note)
	for _, p := range mine {
		if f := g.files[p]; f != nil && f.inherits() && !f.own {
			note(fmt.Errorf("%s does not say where its own part begins", filepath.Base(p)))
		}
	}
	cut := since
	for _, m := range said {
		if m.kind == codexExecBegan && m.at.After(cut) {
			cut = m.at // a new `codex exec`: nothing of the processes before it runs
		}
	}
	agents := map[string]*codexAgent{}
	var order []string
	named := func(id string) *codexAgent {
		a := agents[id]
		if a == nil {
			a = &codexAgent{CodexSubagent: CodexSubagent{ID: id}}
			agents[id] = a
			order = append(order, id)
		}
		return a
	}
	asked := map[string]uint64{} // the words of the tasks v2's calls give, by the call
	seen := map[string]bool{}    // the tasks given, by agent and call: a fork's file may say one again
	give := func(m codexMark) {
		if key := m.agent + " " + m.call; m.call == "" || !seen[key] {
			seen[key] = true
			a := agents[m.agent]
			if m.text == 0 {
				m.text = asked[m.call]
			}
			m.kind = codexGiven
			a.marks = append(a.marks, m)
			a.last = latest(a.last, m.at)
		}
	}
	followups := map[string]bool{}
	var given, interacted []codexMark
	take := func(marks []codexMark, a *codexAgent) {
		for _, m := range marks {
			if m.at.Before(cut) {
				continue
			}
			if m.agent != "" {
				of := named(m.agent)
				if m.name != "" {
					of.Name = m.name
				}
				if m.prompt != "" {
					of.Prompt = m.prompt
				}
			}
			switch m.kind {
			case codexGiven:
				given = append(given, m)
			case codexTold:
				agents[m.agent].told = latest(agents[m.agent].told, m.at)
			case codexStopped:
				agents[m.agent].stopped = latest(agents[m.agent].stopped, m.at)
			case codexClosed:
				agents[m.agent].closed = latest(agents[m.agent].closed, m.at)
				agents[m.agent].marks = append(agents[m.agent].marks, m)
			case codexAsked:
				asked[m.call] = m.text
			case codexFollowup:
				asked[m.call], followups[m.call] = m.text, true
			case codexInteracted:
				interacted = append(interacted, m)
			case codexUnread:
				note(fmt.Errorf("a line of %s does not read", m.name))
			}
			if a == nil {
				continue // the session's own turn
			}
			switch m.kind {
			case codexExecBegan:
				m.kind = codexBegan
				a.marks = append(a.marks, m)
			case codexBegan, codexEnded, codexTook, codexTookEvent:
				a.marks = append(a.marks, m)
			}
		}
	}
	take(said, nil)
	read := 0
	follow := func() {
		for ; read < len(order); read++ { // order grows as the files read name more
			id := order[read]
			if id == own {
				continue // the session itself, which a subagent wrote to
			}
			a := agents[id]
			marks, whole := g.thread(tree.of[id], gone, note)
			a.partial = !whole
			for _, p := range tree.of[id] {
				if f := g.files[p]; f != nil {
					a.filed = a.filed || !f.inherits() || f.own
					if a.Name == "" {
						a.Name = f.meta.name
					}
				}
				a.gone = a.gone || gone[p]
			}
			take(marks, a)
		}
	}
	follow()
	// And those that no file read names, by what theirs say of themselves.
	found := func(m codexHead) {
		if m.spawned && session != "" && m.session == session && m.thread != own {
			// One made before works only where a turn of its own began since.
			if a := named(m.thread); !m.at.Before(cut) {
				a.found = m.at
			}
			follow()
		}
	}
	for _, p := range tree.paths {
		if tree.at[p].Before(cut.Add(-codexClocks)) || agents[codexThreadOf(p)] != nil || slices.Contains(mine, p) {
			continue // nothing written since, or known
		}
		meta, err := codexHeadIn(p)
		if err != nil {
			note(err)
			continue
		}
		found(meta)
	}
	for p := range gone {
		if meta := g.files[p].meta; agents[meta.thread] == nil {
			found(meta)
		}
	}
	for _, m := range given {
		give(m)
	}
	for _, m := range interacted {
		if followups[m.call] {
			give(m)
		}
	}
	// What is of a process that ended is not kept.
	for p, f := range g.files {
		if gone[p] {
			if f.info.ModTime().Before(cut.Add(-codexClocks)) {
				delete(g.files, p)
			}
			continue
		}
		f.marks = slices.DeleteFunc(f.marks, func(m codexMark) bool { return m.at.Before(cut) })
		if f.torn && !f.tornAt.Before(cut) {
			note(errCodexTorn)
		}
	}
	now := time.Now()
	if g.now != nil {
		now = g.now()
	}
	var working []CodexSubagent
	for _, id := range order {
		// One whose file was not read whole is not said to work or not:
		// the error stands for it.
		if a := agents[id]; id != own && !a.partial && a.works(now) {
			working = append(working, a.CodexSubagent)
		}
	}
	return working, bad
}

// codexClocks is how far the time a file was last written may be from the
// times in it: the kernel's own is a coarser one.
const codexClocks = time.Minute

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// thread are the marks of a conversation's files, in their order in time,
// those of one that is gone as last read. What does not read is noted, and
// they are then not whole.
func (g *CodexGate) thread(paths []string, gone map[string]bool, note func(error)) (marks []codexMark, whole bool) {
	whole = true
	for _, p := range paths {
		if gone[p] {
			marks = append(marks, g.files[p].marks...)
			continue
		}
		f, err := g.file(p)
		if err != nil {
			note(err)
			whole = false
			continue
		}
		marks = append(marks, f.marks...)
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

// codexFiles are the conversations' files beside a session's: in their
// order by name, by the conversation, and when each was last written.
type codexFiles struct {
	paths []string
	of    map[string][]string
	at    map[string]time.Time
}

var (
	codexDay  = regexp.MustCompile(`/[0-9]{4}/[0-9]{2}/[0-9]{2}$`)
	codexDate = regexp.MustCompile(`^[0-9]{2}([0-9]{2})?$`)
)

// codexTree lists the conversations' files in the tree of days the one at
// path is in (sessions/YYYY/MM/DD), or in its directory, and those archived
// (archived_sessions, beside sessions): a person at a terminal can archive a
// subagent, which works on from there when it is given more. A directory
// that cannot be read is noted.
func codexTree(path string, note func(error)) codexFiles {
	out := codexFiles{of: map[string][]string{}, at: map[string]time.Time{}}
	var walk func(dir string, days int)
	walk = func(dir string, days int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			note(err)
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			switch id := codexThreadOf(p); {
			case days > 0:
				if e.IsDir() && codexDate.MatchString(e.Name()) {
					walk(p, days-1)
				}
			case id != "":
				info, err := e.Info()
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						note(err)
					}
					continue
				}
				out.paths = append(out.paths, p)
				out.of[id] = append(out.of[id], p)
				out.at[p] = info.ModTime()
			}
		}
	}
	if dir := filepath.Dir(path); codexDay.MatchString(dir) {
		days := codexDay.ReplaceAllString(dir, "")
		walk(days, 3)
		if archived := filepath.Join(filepath.Dir(days), "archived_sessions"); isDir(archived) {
			walk(archived, 0)
		}
	} else {
		walk(dir, 0)
	}
	sort.Strings(out.paths)
	return out
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// codexHeadIn is what the first line of a file says of its conversation. It
// is read each time: another file may have taken the place.
func codexHeadIn(path string) (codexHead, error) {
	in, err := os.Open(path)
	if err != nil {
		return codexHead{}, err
	}
	defer in.Close()
	line, err := bufio.NewReader(io.LimitReader(in, codexLongest)).ReadBytes('\n')
	if err == io.EOF {
		return codexHead{}, errCodexTorn
	}
	if err != nil {
		return codexHead{}, err
	}
	m, ok := codexHeadOf(line)
	if !ok || m.thread != codexThreadOf(path) || m.session == "" {
		return codexHead{}, fmt.Errorf("the first line of %s does not say whose it is", filepath.Base(path))
	}
	return m, nil
}

// codexHeadOf reads a file's first line.
func codexHeadOf(line []byte) (codexHead, bool) {
	var rec struct {
		At      time.Time `json:"timestamp"`
		Type    string    `json:"type"`
		Payload struct {
			ID      string          `json:"id"`
			Session string          `json:"session_id"`
			Begins  *uint64         `json:"subagent_history_start_ordinal"`
			Forked  string          `json:"forked_from_id"`
			Source  json.RawMessage `json:"source"`
			Name    string          `json:"agent_nickname"`
			Path    string          `json:"agent_path"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "session_meta" || !codexThreadID.MatchString(rec.Payload.ID) {
		return codexHead{}, false
	}
	p := rec.Payload
	m := codexHead{thread: p.ID, session: p.Session, at: rec.At, begins: p.Begins, forked: p.Forked != "", name: p.Path}
	var source struct {
		Subagent struct {
			Spawn *struct {
				Name string `json:"agent_nickname"`
				Path string `json:"agent_path"`
			} `json:"thread_spawn"`
		} `json:"subagent"`
	}
	if json.Unmarshal(p.Source, &source) == nil && source.Subagent.Spawn != nil {
		m.spawned = true
		for _, name := range []string{source.Subagent.Spawn.Path, p.Name, source.Subagent.Spawn.Name} {
			if m.name == "" {
				m.name = name
			}
		}
	}
	if m.session == "" && !m.spawned {
		m.session = p.ID // a subagent's own id is no session's
	}
	return m, true
}

// file reads on in a conversation's file, from where it was read to; from
// its beginning where it is not the file that was read.
func (g *CodexGate) file(path string) (*codexFile, error) {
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
	if f != nil && !f.goesOn(in, info) {
		f = nil
	}
	if f == nil {
		f = &codexFile{meta: codexHead{thread: codexThreadOf(path)}}
		f.meta.session = f.meta.thread
	}
	if _, err := in.Seek(f.read, io.SeekStart); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(in, codexChunk)
	for {
		more, err := f.line(r, path)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}
	f.info = info
	f.tail = make([]byte, min(f.read, 1024))
	if _, err := in.ReadAt(f.tail, f.read-int64(len(f.tail))); err != nil {
		return nil, err
	}
	if g.files == nil {
		g.files = map[string]*codexFile{}
	}
	g.files[path] = f
	return f, nil
}

// goesOn says whether the file opened is the one that was read, gone on.
// Codex only ever appends to one, and puts another in its place by a new
// file: one written with nothing added is not of its writing, and is read
// anew.
func (f *codexFile) goesOn(in *os.File, now fs.FileInfo) bool {
	if !os.SameFile(f.info, now) || now.Size() < f.read || now.Size() == f.info.Size() && !now.ModTime().Equal(f.info.ModTime()) {
		return false
	}
	tail := make([]byte, len(f.tail))
	_, err := in.ReadAt(tail, f.read-int64(len(tail)))
	return err == nil && bytes.Equal(tail, f.tail)
}

// A line is read whole up to codexLongest where it may be a mark, which its
// first codexChunk says; any other is passed over at any length (a picture
// in a conversation is a line of many megabytes).
const (
	codexChunk   = 1 << 20
	codexLongest = 64 << 20
)

// line reads one line, and says whether there was one. One not written to
// its end is left for the next reading.
func (f *codexFile) line(r *bufio.Reader, path string) (bool, error) {
	f.torn, f.tornAt = false, time.Time{}
	chunk, err := r.ReadSlice('\n')
	n := int64(len(chunk))
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		return false, err
	}
	if err == io.EOF && n == 0 {
		return false, nil
	}
	// chunk is the reader's own, and gone as it reads on.
	start := codexLineStart.FindSubmatch(chunk)
	wanted := codexGateLine(chunk)
	unread := codexMark{kind: codexUnread, name: filepath.Base(path), at: time.Now()}
	if said := codexLineTime.FindSubmatch(chunk); said != nil {
		if at, bad := time.Parse(time.RFC3339Nano, string(said[1])); bad == nil {
			unread.at = at
		}
	}
	whole := chunk
	if err == bufio.ErrBufferFull {
		whole = nil
		if wanted {
			whole = bytes.Clone(chunk)
		}
		for err == bufio.ErrBufferFull {
			chunk, err = r.ReadSlice('\n')
			n += int64(len(chunk))
			if wanted && n <= codexLongest {
				whole = append(whole, chunk...)
			}
		}
	}
	if err == io.EOF {
		f.torn, f.tornAt = wanted || codexMayBeGateLine(start), unread.at
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if wanted && (n > codexLongest || !f.mark(whole)) {
		f.marks = append(f.marks, unread)
	}
	f.read += n
	return true, nil
}

// codexLineStart is how Codex begins a line: its time, its place, what it
// is of, and of which kind.
var codexLineStart = regexp.MustCompile(`^\{"timestamp":"([^"]*)",(?:"ordinal":([0-9]+),)?"type":"([a-z_]+)","payload":\{(?:"type":"([a-z_]+)")?`)

// codexLineTime is the time a line says, wherever in it: one begun after
// another that was cut short stands behind that.
var codexLineTime = regexp.MustCompile(`"timestamp":"([0-9]{4}-[^"]*)"`)

// codexGateLine says whether a line may be one the gate reads: a
// conversation's file is mostly other things, long ones.
func codexGateLine(line []byte) bool {
	has := func(marks ...string) bool {
		return slices.ContainsFunc(marks, func(m string) bool { return bytes.Contains(line, []byte(m)) })
	}
	if m := codexLineStart.FindSubmatch(line); m != nil {
		switch string(m[3]) + " " + string(m[4]) {
		case "event_msg task_started", "event_msg task_complete", "event_msg turn_aborted", "event_msg sub_agent_activity", "event_msg user_message",
			"event_msg thread_settings_applied", "response_item agent_message":
			return true
		case "event_msg item_completed":
			return has(`"CollabAgentToolCall"`, `"SubAgentActivity"`, `"UserMessage"`)
		case "response_item function_call":
			return has(`"followup_task"`, `"spawn_agent"`)
		case "response_item message":
			return has("<subagent_notification>")
		}
		switch string(m[3]) {
		case "session_meta", "inter_agent_communication_metadata", "inter_agent_communication":
			return true
		}
		return false
	}
	return has(`"session_meta"`, `"task_started"`, `"task_complete"`, `"turn_aborted"`, `"CollabAgentToolCall"`, `"SubAgentActivity"`,
		`"sub_agent_activity"`, `"followup_task"`, `"spawn_agent"`, "<subagent_notification>", `"trigger_turn"`, `"thread_settings_applied"`, `"agent_message"`)
}

// codexMayBeGateLine says whether a line cut short, which began so
// (codexLineStart), may be one the gate reads once written to its end.
func codexMayBeGateLine(start [][]byte) bool {
	if start == nil {
		return true
	}
	switch kind := string(start[4]); string(start[3]) {
	case "event_msg":
		return kind == "" || kind == "item_completed"
	case "response_item":
		return kind == "" || kind == "function_call" || kind == "message" || kind == "agent_message"
	}
	return false
}

// mark takes what a line says, and says whether it read.
func (f *codexFile) mark(line []byte) bool {
	if f.read == 0 {
		// The first line is the conversation's own; a fork's may be
		// followed by that of the one it was made from.
		if m, ok := codexHeadOf(line); ok {
			f.meta = m
			return true
		}
	}
	var rec codexGateRecord
	if json.Unmarshal(line, &rec) != nil {
		return false
	}
	p, at := rec.Payload, rec.Timestamp
	if f.meta.begins != nil {
		if rec.Ordinal != nil && *rec.Ordinal < *f.meta.begins {
			return true // of the conversation this one was forked from
		}
	} else if f.inherits() && !f.own {
		// Codex writes what it copied and the fork's own settings at once,
		// in that order.
		f.own = rec.Type+" "+p.Type == "event_msg thread_settings_applied" && p.ThreadID == f.meta.thread
		return true
	}
	add := func(m codexMark) {
		m.at = at
		f.takes = m.kind == codexTook && m.text == 0
		f.marks = append(f.marks, m)
	}
	switch rec.Type + " " + p.Type {
	case "event_msg task_started":
		kind := codexBegan
		if p.Attribution.Trigger == "exec" {
			kind = codexExecBegan // of a subagent, a turn like any other
		}
		add(codexMark{kind: kind, call: p.TurnID})
	case "event_msg task_complete", "event_msg turn_aborted":
		add(codexMark{kind: codexEnded, call: p.TurnID})
	case "event_msg user_message":
		var words string
		_ = json.Unmarshal(p.Message, &words)
		add(codexMark{kind: codexTookEvent, text: codexText(words)})
	case "event_msg item_completed":
		if f.meta.thread != "" && p.ThreadID != "" && p.ThreadID != f.meta.thread {
			return true // of the conversation this one was forked from
		}
		switch p.Item.Type {
		case "UserMessage":
			add(codexMark{kind: codexTook, text: codexText(codexSaid(p.Item.Content))})
		case "CollabAgentToolCall":
			p.Item.collab(p.Item.ID, add)
		case "SubAgentActivity":
			p.Item.activity(p.Item.ID, add)
		}
	case "event_msg sub_agent_activity":
		// The same in a conversation kept in Codex's older shape.
		p.activity(p.EventID, add)
	case "response_item function_call":
		var args struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal([]byte(p.Arguments), &args) // its words are not known then
		switch p.Name {
		case "followup_task":
			add(codexMark{kind: codexFollowup, call: p.CallID, text: codexText(args.Message)})
		case "spawn_agent":
			add(codexMark{kind: codexAsked, call: p.CallID, text: codexText(args.Message)})
		}
	case "response_item agent_message":
		// The words of the task taken up on the line before.
		if f.takes {
			f.marks[len(f.marks)-1].text = codexText(codexMail(p.Content))
		}
		f.takes = false
	case "response_item message":
		var content []struct {
			Text string `json:"text"`
		}
		if p.Role != "user" || json.Unmarshal(p.Content, &content) != nil {
			return true
		}
		for _, c := range content {
			for _, m := range codexNotification.FindAllStringSubmatch(c.Text, -1) {
				var n struct {
					Path string `json:"agent_path"`
				}
				if json.Unmarshal([]byte(m[1]), &n) == nil && n.Path != "" {
					add(codexMark{kind: codexTold, agent: n.Path})
				}
			}
		}
	default:
		if strings.HasPrefix(rec.Type, "inter_agent_communication") {
			f.takes = false
			if p.Trigger {
				add(codexMark{kind: codexTook})
			}
		}
	}
	return true
}

// inherits says that the file begins with another conversation's lines, and
// does not say by an ordinal where its own begin.
func (f *codexFile) inherits() bool { return f.meta.forked && f.meta.begins == nil }

// codexText stands for the words of a task.
func codexText(words string) uint64 {
	if words == "" {
		return 0
	}
	h := fnv.New64a()
	io.WriteString(h, words)
	return h.Sum64()
}

// codexPart is a part of a message's content.
type codexPart struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Sealed string `json:"encrypted_content"`
}

// codexMail are the words of a v2 task as its subagent has them: sealed, as
// the call gave them, after an address, or in one text with that.
func codexMail(content json.RawMessage) string {
	var parts []codexPart
	if json.Unmarshal(content, &parts) != nil || len(parts) == 0 {
		return ""
	}
	if last := parts[len(parts)-1]; last.Sealed != "" {
		return last.Sealed
	}
	if _, words, ok := strings.Cut(parts[0].Text, "\nPayload:\n"); ok {
		return words
	}
	return parts[0].Text
}

// codexSaid are the words of a v1 task as its caller's file has them in the
// call's prompt, made of the message it came as (Codex's
// render_input_preview).
func codexSaid(content json.RawMessage) string {
	var parts []codexPart
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	said := make([]string, len(parts))
	for i, p := range parts {
		switch p.Type {
		case "text":
			said[i] = p.Text
		case "image", "audio":
			said[i] = "[" + p.Type + "]"
		case "local_image", "local_audio":
			said[i] = "[" + p.Type + ":" + p.Path + "]"
		case "skill":
			said[i] = "[skill:$" + p.Name + "](" + p.Path + ")"
		case "mention":
			said[i] = "[mention:$" + p.Name + "](" + p.Path + ")"
		default:
			said[i] = "[input]"
		}
	}
	return strings.Join(said, "\n")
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
		m.kind = codexGiven
	case "interacted":
		m.kind = codexInteracted
	case "completed":
		m.kind = codexTold
	case "interrupted":
		m.kind = codexStopped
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

// collab notes the subagents the call id was about.
func (c codexCollab) collab(id string, add func(codexMark)) {
	for _, agent := range c.Receivers {
		m := codexMark{agent: agent, call: id, text: codexText(c.Prompt)}
		for _, a := range c.Agents {
			if a.ID == agent {
				m.name = a.Nickname
			}
		}
		// The status is the agent's own of that moment, not the call's: a
		// task that came to one whose last turn failed is said to have
		// failed too, and begins its turn.
		switch c.Tool {
		case "spawn_agent":
			m.kind = codexGiven
			m.prompt = strings.Clone(c.Prompt[:min(len(c.Prompt), 400)]) // what Words can say of it
		case "send_input":
			m.kind = codexGiven
		case "close_agent":
			m.kind = codexClosed
		}
		add(m)
	}
}

// codexGateRecord is a line of a conversation's file, as the gate reads it.
type codexGateRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Ordinal   *uint64   `json:"ordinal"`
	Type      string    `json:"type"`
	Payload   struct {
		Type        string `json:"type"`
		TurnID      string `json:"turn_id"`
		Attribution struct {
			Trigger string `json:"turn_trigger"`
		} `json:"turn_attribution"`
		Trigger bool `json:"trigger_turn"`
		Item    struct {
			Type    string          `json:"type"`
			ID      string          `json:"id"`
			Content json.RawMessage `json:"content"`
			codexCollab
			codexActivity
		} `json:"item"`
		ThreadID string `json:"thread_id"`
		EventID  string `json:"event_id"`
		codexActivity
		Name      string          `json:"name"`
		CallID    string          `json:"call_id"`
		Arguments string          `json:"arguments"`
		Message   json.RawMessage `json:"message"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
	} `json:"payload"`
}
