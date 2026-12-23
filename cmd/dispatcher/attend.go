package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// `dispatcher attend` (ADR 0053) runs beside a standing agent's sessions,
// in its pod, with the pod's own token. It tells the dispatcher when a
// session's harness has gone without a word, and opens again, with
// agent-open, a remembered session that a message waits for.

// A session's harness is known by the record its SessionStart hook writes:
// the harness's process id and start time, under harnessDir()/SESSION.

func harnessDir() string {
	if d := os.Getenv("DISPATCHER_HARNESS_DIR"); d != "" {
		return d
	}
	if os.Getenv("DISPATCHER_PLACE") != "" {
		return filepath.Join(stateDir(), "harness") // the owner's machine
	}
	return "/tmp/agent-harness"
}

var procRoot = "/proc"

// procStat is a process's parent and start time, from /proc/PID/stat.
func procStat(pid int) (ppid int, start string, err error) {
	if noProc() {
		ppid, start, _, err = psStat(pid)
		return ppid, start, err
	}
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, "", err
	}
	// The command's name, in parentheses, may hold spaces.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, "", errors.New("no stat")
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return 0, "", errors.New("short stat")
	}
	ppid, _ = strconv.Atoi(f[1])
	return ppid, f[19], nil
}

// isHarness says whether a command line is a harness's (either's: the
// seam knows them, internal/harness Process).
func isHarness(cmdline []byte) bool {
	_, _, ok := harness.Process(strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"))
	return ok
}

// findHarness is the harness that runs a hook: the nearest ancestor of
// pid whose command is the harness's.
func findHarness(pid int) (int, string, bool) {
	h, ok := findHarnessProc(pid)
	return h.pid, h.start, ok
}

// harnessProc is a harness's process: its id, its start, which harness,
// and whether it runs at a terminal (not `codex exec`).
type harnessProc struct {
	pid      int
	start    string
	kind     harness.Kind
	terminal bool
}

// findHarnessProc is findHarness, with which harness it is.
func findHarnessProc(pid int) (harnessProc, bool) {
	for range 8 {
		if pid <= 1 {
			break
		}
		var cmd []byte
		var ppid int
		var start string
		var err error
		if noProc() {
			var words string
			ppid, start, words, err = psStat(pid)
			cmd = []byte(strings.Join(strings.Fields(words), "\x00"))
		} else if cmd, err = os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline")); err == nil {
			ppid, start, err = procStat(pid)
		}
		if err != nil {
			break
		}
		if k, terminal, ok := harness.Process(strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00")); ok {
			return harnessProc{pid: pid, start: start, kind: k, terminal: terminal}, true
		}
		pid = ppid
	}
	return harnessProc{}, false
}

// recordHarness writes which process is the session's harness, for
// attend to find out when it has gone. Best effort: no record, no verdict.
func recordHarness(session string) {
	if h, ok := findHarnessProc(os.Getppid()); ok {
		writeHarnessRecord(session, h)
	}
}

// writeHarnessRecord writes a harness's record: "PID START KIND", which a
// reader of the first two words alone (a watcher from before the kind was
// kept) reads as it did.
func writeHarnessRecord(session string, h harnessProc) {
	if session == "" || strings.ContainsAny(session, "/.") {
		return
	}
	dir := harnessDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp := filepath.Join(dir, "."+session)
	if os.WriteFile(tmp, fmt.Appendf(nil, "%d %s %s\n", h.pid, h.start, or(string(h.kind), string(harness.Claude))), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, session))
	}
}

// harnessKind is the harness a session's record says it runs on: the
// first harness where the record says none (one written before the kind
// was kept) or there is no record.
func harnessKind(session string) harness.Kind {
	if strings.ContainsAny(session, "/") {
		return harness.Claude
	}
	b, err := os.ReadFile(filepath.Join(harnessDir(), session))
	if err != nil {
		return harness.Claude
	}
	if f := strings.Fields(string(b)); len(f) >= 3 {
		if k, err := harness.Of(f[2]); err == nil {
			return k
		}
	}
	return harness.Claude
}

// harnessGoneFunc says, each time it is asked, whether the harness that is
// an ancestor of pid has gone; never, where none is found. What it gives
// may be asked from more than one goroutine at once: a listener asks it in
// its loop, and beside that while it waits for a message.
func harnessGoneFunc(pid int) func() bool {
	hp, start, ok := findHarness(pid)
	// How often it was asked, counted for every asker together: nothing
	// else of what it keeps changes after this.
	var asked atomic.Int64
	return func() bool {
		if !ok {
			return false
		}
		if noProc() {
			// ps is a process each time: asked whether it is the same
			// process only now and then, and whether one is there each time.
			if asked.Add(1)%15 != 0 {
				return !psAlive(hp)
			}
		}
		_, now, err := procStat(hp)
		if err != nil && noProc() {
			return !psAlive(hp) // ps did not answer: gone only if no process is there
		}
		return err != nil || now != start
	}
}

// harnessAlive says whether a session's harness is known here, and if so
// whether its process is still there (the same process: same start time).
func harnessAlive(session string) (known, alive bool) {
	if strings.ContainsAny(session, "/") {
		return false, false
	}
	b, err := os.ReadFile(filepath.Join(harnessDir(), session))
	if err != nil {
		return false, false
	}
	var pid int
	var start string
	if _, err := fmt.Sscan(string(b), &pid, &start); err != nil || pid <= 1 {
		return false, false
	}
	_, now, err := procStat(pid)
	if err != nil && noProc() && psAlive(pid) {
		// ps did not answer, and a process of that id is there: no verdict.
		return false, false
	}
	return true, err == nil && now == start
}

// What agent-open --reopen's exit says.
const (
	reopenNotRemembered = 3
	reopenWindowBusy    = 4
)

// What agent-wake's exit says.
const (
	wakeNoPane   = 3
	wakeAttended = 4
	wakeNotEmpty = 5
)

// wakeLine is what the watcher types into the window of an idle session
// with no listener that a message waits for: it starts a turn, whose hooks
// take the message and start a listener again. It says what it is, since
// the harness takes it for its user's words.
const wakeLine = "A message waits for this session and it had no listener, so this line was typed into its window by the pod's watcher (dispatcher attend), not by a person: the message comes with it."

// attempt is what was done for a name that messages wait for.
type attempt struct {
	Tries    int       `json:"tries"`
	Last     time.Time `json:"last"`
	Outcome  string    `json:"outcome"` // opened, not-remembered, busy, failed
	Messages []string  `json:"messages"`
	// Queued is when a line for them was queued in the session's Codex
	// (ADR 0180), and Told those a person at its window was told of.
	Queued time.Time `json:"queued,omitzero"`
	Told   []string  `json:"told,omitempty"`
	// Lines is how many were queued in a row for messages that still wait,
	// the last at LineAt: a turn that did not take them is not begun again
	// at every pass.
	Lines  int       `json:"lines,omitempty"`
	LineAt time.Time `json:"line_at,omitzero"`
	why    string    // why a line is typed on Codex, and not queued
}

// attender is the watcher's state between its passes.
type attender struct {
	c     *api.Client
	open  []string       // the command that opens a remembered session: agent-open --reopen
	wake  []string       // the command that types a line into a session's window: agent-wake
	deaf  map[string]int // passes a session was found idle, unheard, with messages waiting, in a row
	state string         // where attempts are kept, to outlive the watcher
	pod   string
	out   io.Writer
	now   func() time.Time
	gone  map[string]int // passes a session's harness was found gone in a row
	tries map[string]*attempt
	// limited is, by session, the stop at the plan's limit last told.
	limited map[string]string
	// stopped are the sessions on Codex believed busy whose last turn was
	// seen over at the last look (stoppedCodex).
	stopped map[string]stoppedTurn
	// host: this is the owner's machine, not a pod; notify is its command
	// for a message that waits (attend_host.go).
	host   bool
	notify []string
	down   bool // the dispatcher did not answer at the last pass
}

const (
	// goneAfter is how many passes in a row a harness must be gone: a
	// harness and its hooks starting race a pass.
	goneAfter = 2
	// maxTries opens of a session that does not take its messages, and
	// the watcher stops until another message comes.
	maxTries     = 4
	firstBackoff = 2 * time.Minute
	maxBackoff   = time.Hour
)

func backoff(tries int) time.Duration {
	d := firstBackoff
	for i := 1; i < tries && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

func (a *attender) logf(format string, args ...any) {
	fmt.Fprintf(a.out, "%s attend: %s\n", a.now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

func (a *attender) load() {
	a.gone, a.tries, a.limited, a.deaf = map[string]int{}, map[string]*attempt{}, map[string]string{}, map[string]int{}
	if b, err := os.ReadFile(a.state); err == nil {
		_ = json.Unmarshal(b, &a.tries)
	}
}

func (a *attender) save() {
	if a.state == "" {
		return
	}
	b, _ := json.Marshal(a.tries)
	tmp := a.state + ".new"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, a.state)
	}
}

func (a *attender) hold(ctx context.Context, ids []string, key, reason string) {
	for _, id := range ids {
		if err := a.c.Do(ctx, http.MethodPost, "/v1/attend/hold", nil, api.HoldRequest{Message: id, Key: key, Reason: reason}, nil); err != nil {
			a.logf("could not say why message %s waits: %v", id, err)
		}
	}
}

// pass is one look: harnesses that have gone, then names to open.
func (a *attender) pass(ctx context.Context) error {
	var at message.Attend
	if err := a.c.Do(ctx, http.MethodGet, "/v1/attend", nil, nil, &at); err != nil {
		return err
	}
	believed := map[string]bool{}
	inTurn := map[string]bool{}
	for _, x := range at.Running {
		inTurn[x.ID] = x.State == message.Busy
		believed[x.ID] = true
		known, alive := harnessAlive(x.ID)
		if alive && !a.host {
			// The plan's limit is read from the first harness's files
			// only (Codex's is slice B3b's); a Codex turn cut at a
			// terminal, from Codex's.
			if harnessKind(x.ID) == harness.Codex {
				a.cutCodex(ctx, x.ID, or(x.Name, "no name"))
				a.stoppedCodex(ctx, x)
			} else {
				a.limit(ctx, x.ID, or(x.Name, "no name"))
			}
		}
		if !known || alive {
			// No record (a harness started before this, or not by the
			// image's hooks): no verdict, as before.
			delete(a.gone, x.ID)
			continue
		}
		a.gone[x.ID]++
		if a.gone[x.ID] < goneAfter {
			continue
		}
		why := "its process is not there"
		if err := a.c.Do(ctx, http.MethodPost, "/v1/attend/gone", nil, api.GoneRequest{Session: x.ID, Why: why}, nil); err != nil {
			a.logf("could not say session %s (%s) has ended: %v", x.ID, x.Name, err)
			continue
		}
		a.logf("session %s (%s): its harness has gone; the dispatcher is told it ended", x.ID, or(x.Name, "no name"))
		delete(a.gone, x.ID)
		// The record stays: if the dispatcher comes to believe the session
		// runs again (a word from a process its harness left), it is judged
		// again. A session started again on the same id records anew.
	}
	for id := range a.gone {
		if !believed[id] {
			delete(a.gone, id)
		}
	}

	waiting := map[string]bool{}
	for _, w := range at.Waiting {
		waiting[w.Name] = true
		a.attend(ctx, w)
	}
	// Sessions whose harness is to be asked to compact (ADR 0088).
	for _, k := range at.Compact {
		a.compact(ctx, k)
	}
	// Sessions that are open and idle, have no listener, and are waited
	// for: each is given a turn by a line typed into its window.
	unheard := map[string]bool{}
	// A session on Codex never has a listener (no hook of Codex's can wait
	// for a message): the line the watcher queues there (ADR 0180), or
	// types, is its only wake, not the fallback, and is not held back for
	// one. It is given for a message that never waits too (ADR 0117, told
	// apart: at.IfRunning), which a listener would have taken; the first
	// harness's session is left to its listener for those.
	sessions := append([]message.Unheard{}, at.Unheard...)
	for _, r := range at.IfRunning {
		if harnessKind(r.Session) != harness.Codex {
			continue
		}
		i := slices.IndexFunc(sessions, func(u message.Unheard) bool { return u.Session == r.Session })
		if i < 0 {
			sessions = append(sessions, r)
			continue
		}
		sessions[i].Messages = append(append([]string{}, sessions[i].Messages...), r.Messages...)
		sessions[i].From = append(append([]string{}, sessions[i].From...), r.From...)
	}
	for _, u := range sessions {
		codex := harnessKind(u.Session) == harness.Codex
		if len(u.Messages) == 0 {
			continue
		}
		unheard[u.Session] = true
		waiting[wakeKey(u.Session)] = true
		a.deaf[u.Session]++
		if a.deaf[u.Session] >= deafAfter || codex {
			a.wakeUp(ctx, u)
		}
	}
	for id := range a.deaf {
		if !unheard[id] {
			delete(a.deaf, id)
		}
	}
	for n := range a.tries {
		if !waiting[n] {
			if id, wake := strings.CutPrefix(n, wakeKey("")); wake && inTurn[id] && a.tries[n].Lines > 0 {
				// In a turn, which may be its line's: whether it took the
				// messages is seen once it is idle.
				a.tries[n].Queued = time.Time{}
				continue
			}
			// Taken, or no longer waited for: start afresh next time.
			delete(a.tries, n)
		}
	}
	a.save()
	return nil
}

// deafAfter is how many passes in a row a session must be unheard: its
// listener is away for a moment between two calls, and after a dispatcher
// starts again.
const deafAfter = 2

func wakeKey(session string) string { return "wake:" + session }

// wakeUp gives an idle session with no listener, that messages wait for, a
// turn: on Codex by a line queued there (queueCodex), and where that starts
// none, and on the first harness, by a line typed into its window, where
// nobody is at it; a person there is told once for each message. Where it
// cannot, it says why on the messages, once for each reason, and looks
// again at the next pass; a line that was typed and did not have the
// messages taken is typed again after a while, a few times.
func (a *attender) wakeUp(ctx context.Context, u message.Unheard) {
	name := or(u.Name, "no name")
	key := wakeKey(u.Session)
	t := a.tries[key]
	if t != nil && !subset(u.Messages, t.Messages) {
		t.Tries, t.Outcome, t.Lines = 0, "", 0 // a new one is not held back by one before it
		if !slices.ContainsFunc(t.Messages, func(m string) bool { return slices.Contains(u.Messages, m) }) {
			t.Queued = time.Time{} // those the line was for were taken
		}
		t.Messages = u.Messages
	}
	if t == nil {
		t = &attempt{Messages: u.Messages}
		a.tries[key] = t
	}
	if t.Tries > 0 && a.now().Sub(t.Last) < backoff(t.Tries) {
		return
	}
	if t.Tries >= maxTries {
		if t.Tries == maxTries {
			a.hold(ctx, u.Messages, "wake-gave-up", fmt.Sprintf("a line was typed into the window of session %s in pod %s %d times and it did not take its messages; "+
				"no more is typed until another message comes. It gets them at its next turn: a person can type in it", name, a.pod, t.Tries))
			a.logf("%s: typed into %d times without its messages being taken; stopped", name, t.Tries)
			t.Tries++
		}
		return
	}
	pid, alive := harnessPid(u.Session)
	if !alive {
		// No record of its harness, or the process has gone (which the
		// look at harnesses above tells the dispatcher).
		if t.Outcome != "no-record" {
			t.Outcome = "no-record"
			a.hold(ctx, u.Messages, "wake-no-record", fmt.Sprintf("session %s is idle in pod %s with no listener, and the pod has no record of its harness's process "+
				"(it was not started with the image's hooks), so nothing is typed into its window; it gets the message at its next turn", name, a.pod))
		}
		return
	}
	line, why := wakeLine, "with no listener"
	if harnessKind(u.Session) == harness.Codex {
		if a.queueCodex(ctx, u, t, name) {
			return
		}
		line, why = message.WakeLine(u.From), or(t.why, "where Codex did not start the line queued there")
	}
	var fresh []string // whose the messages no person was told of are
	untold := false
	for i, m := range u.Messages {
		if slices.Contains(t.Told, m) {
			continue
		}
		untold = true
		if i < len(u.From) {
			fresh = append(fresh, u.From[i])
		}
	}
	cmd := exec.CommandContext(ctx, a.wake[0], append(append([]string{}, a.wake[1:]...), strconv.Itoa(pid), line)...)
	if untold {
		cmd.Env = append(os.Environ(), "AGENT_WAKE_TELL=1", "AGENT_WAKE_TELL_TEXT="+message.WakeTell(fresh))
	}
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	said := strings.TrimSpace(string(out))
	switch code {
	case 0:
		if t.Outcome == "typed" {
			a.hold(ctx, u.Messages, fmt.Sprintf("wake-again-%d", t.Tries), fmt.Sprintf("a line was typed into the window of session %s in pod %s at %s and it has not taken its messages; "+
				"typed again now, and at most %d times", name, a.pod, t.Last.UTC().Format(time.RFC3339), maxTries))
		}
		t.Outcome = "typed"
		t.Tries++
		t.Last = a.now()
		a.logf("%s: idle with no listener and %d message(s) waiting; a line was typed into its window: %s", name, len(u.Messages), said)
	case wakeNoPane:
		if t.Outcome != "no-pane" {
			a.hold(ctx, u.Messages, "wake-no-pane", fmt.Sprintf("session %s is idle in pod %s %s, and runs in no window of the pod's tmux, "+
				"so nothing can be typed to start its turn; it gets the message at its next turn", name, a.pod, why))
			a.logf("%s: idle with no listener, in no window of the pod's tmux: %s", name, said)
		}
		t.Outcome = "no-pane"
	case wakeAttended:
		if t.Outcome != "attended" {
			a.hold(ctx, u.Messages, "wake-attended", fmt.Sprintf("session %s is idle in pod %s %s, and a person's terminal is at its window, so nothing is typed into it "+
				"(a line typed over one a person is typing would be sent off with theirs). The person is told there; it gets the message with the next line they type, "+
				"or the pod's watcher types one once they have left", name, a.pod, why))
			a.logf("%s: idle with no listener; a client is at its window, nothing typed", name)
		}
		t.Outcome, t.Told = "attended", append([]string{}, u.Messages...)
	case wakeNotEmpty:
		if t.Outcome != "not-empty" {
			a.hold(ctx, u.Messages, "wake-not-empty", fmt.Sprintf("session %s is idle in pod %s %s, and its window is not at an empty prompt (a line half typed and left, or a menu), "+
				"so nothing is typed into it; it gets the message at its next turn, or the pod's watcher types a line once the prompt is empty", name, a.pod, why))
			a.logf("%s: idle with no listener; its window is not at an empty prompt, nothing typed: %s", name, said)
		}
		t.Outcome = "not-empty"
	default:
		a.logf("%s: agent-wake failed (%d): %s", name, code, said)
	}
}

// codexQueued is how long a line queued in Codex, which looks every ten
// seconds, is given to start its turn before the watcher does what it does
// for a session that starts none.
const codexQueued = 30 * time.Second

// queueCodex starts a turn of an idle session on Codex for the messages
// that wait for it, by a line queued in Codex (harness.CodexQueue; ADR
// 0180): Codex starts it by itself, a person at its window or not, and
// nothing they typed is changed. It says whether that is under way: not
// where Codex starts nothing of its queue (its last turn was interrupted),
// where the line could not be queued, and where one queued for these
// messages has not been started within codexQueued.
func (a *attender) queueCodex(ctx context.Context, u message.Unheard, t *attempt, name string) bool {
	if !t.Queued.IsZero() {
		return a.now().Sub(t.Queued) < codexQueued
	}
	// Said on the messages where a line is typed, or cannot be.
	t.why = "where Codex starts no turn by itself (a person stopped its last one, or it has no conversation yet)"
	home := codexHome(os.Getenv)
	if file := harness.CodexFile(home, u.Session); file == "" || harness.CodexInterrupted(file) {
		return false
	}
	t.why = "where Codex did not start the line queued there"
	if t.Lines > 0 && a.now().Sub(t.LineAt) < backoff(t.Lines) {
		// A turn was begun for them and did not take them.
		if t.Outcome != "held-back" {
			a.hold(ctx, u.Messages, "wake-held-back", fmt.Sprintf("session %s in pod %s was started a turn for it that did not take it; it is started another later, or gets it at its next turn", name, a.pod))
		}
		t.Outcome = "held-back"
		return true
	}
	t.Queued, t.LineAt = a.now(), a.now()
	t.Lines++
	if err := harness.CodexQueue(ctx, home, u.Session, message.WakeLine(u.From)); err != nil {
		t.Queued = t.Queued.Add(-codexQueued)
		t.why = "where no line could be queued in Codex"
		a.logf("%s: idle on Codex with %d message(s) waiting, and no line could be queued there: %v", name, len(u.Messages), err)
		return false
	}
	a.logf("%s: idle on Codex with %d message(s) waiting; a line was queued there, which starts its turn", name, len(u.Messages))
	return true
}

// What the watcher types into a session's window to have its harness
// compact the conversation: the harness's own command, and after it words
// for the summary (the harness takes them as such) that also say, to
// whoever reads the window later, who typed this and why. Typed while a
// turn runs, the harness keeps it until the turn ends.
//
// The command is the watcher's own, always: the dispatcher sends only the
// words after it, with the ask, so that another reason for a compaction
// needs no new watcher. What came over the wire is typed only if it is fit
// to be (message.Typable: one short line, no control character); where it
// is not, or none came, the watcher types its own words, which say less.
const (
	compactCommand = "/compact "
	compactOwn     = "keep the open tasks, decisions, file paths and ids (typed by the platform's watcher, not by a person)"
	// compactOwnTell is what a person at the window is told when nothing
	// is typed there and the dispatcher's words for it are not fit.
	compactOwnTell = "The platform would have this session compacted now, and types nothing while you are here. Type /compact if you want it."
)

// compactWords are the line to type and the words for a person at the
// window, for an ask, and what was wrong with the dispatcher's if the
// watcher's own are used.
func compactWords(k message.CompactAsk) (line, tell, unfit string) {
	line, tell = compactCommand+compactOwn, compactOwnTell
	if k.Words == "" && k.Tell == "" {
		return line, tell, "the dispatcher sent no words"
	}
	if err := message.Typable(k.Words); err != nil {
		unfit = "the dispatcher's words were not fit to type (" + err.Error() + ")"
	} else {
		line = compactCommand + k.Words
	}
	if err := message.Typable(k.Tell); err != nil {
		if unfit == "" {
			unfit = "the dispatcher's words for a person at the window were not fit to show (" + err.Error() + ")"
		}
	} else {
		tell = k.Tell
	}
	return line, tell, unfit
}

// compact asks one session's harness to compact, once, and tells the
// dispatcher what became of it: typed, a person told, or that it cannot
// be asked. A window that is not at an empty prompt is tried again at the
// next pass, until asking is no longer worth it.
func (a *attender) compact(ctx context.Context, k message.CompactAsk) {
	name := or(k.Name, k.Session)
	say := func(state, why string) {
		if err := a.c.Do(ctx, http.MethodPost, "/v1/attend/compact", nil, api.CompactRequest{Session: k.Session, State: state, Why: why}, nil); err != nil {
			a.logf("%s: could not say what became of its compaction (%s): %v", name, state, err)
			return
		}
		a.logf("%s: its account (%s) is past its limit for %s; compaction %s%s", name, k.Account, k.Limit, state, map[bool]string{true: ": " + why}[why != ""])
	}
	switch {
	case k.Shadow:
		say(message.CompactWould, "in shadow nothing is typed: /compact would have been typed into its window now")
		return
	case !k.AskBy.IsZero() && a.now().After(k.AskBy):
		say(message.CompactCannot, "too late: its prompt may be in no cache by now, and a compaction would pay for all of it")
		return
	}
	pid, alive := harnessPid(k.Session)
	if !alive {
		say(message.CompactCannot, "the pod has no record of its harness's process")
		return
	}
	line, tell, unfit := compactWords(k)
	if unfit != "" {
		unfit += ": the watcher's own were used"
		a.logf("%s: %s", name, unfit)
	}
	cmd := exec.CommandContext(ctx, a.wake[0], append(append([]string{}, a.wake[1:]...), strconv.Itoa(pid), line)...)
	cmd.Env = append(os.Environ(), "AGENT_WAKE_TELL=1", "AGENT_WAKE_TELL_TEXT="+tell, "AGENT_WAKE_TELL_MS=30000")
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	switch code {
	case 0:
		say(message.CompactTyped, unfit)
	case wakeNoPane:
		say(message.CompactCannot, "it runs in no window of the pod's tmux")
	case wakeAttended:
		say(message.CompactTold, "a person's terminal is at its window: nothing was typed, and they were told there")
	case wakeNotEmpty:
		// A line half typed and left, or a menu: again at the next pass.
		a.logf("%s: to be compacted, and its window is not at an empty prompt; tried again", name)
	default:
		a.logf("%s: agent-wake failed (%d): %s", name, code, strings.TrimSpace(string(out)))
	}
}

// harnessPid is the process recorded as a session's harness, and whether
// it is there now.
func harnessPid(session string) (int, bool) {
	if strings.ContainsAny(session, "/") {
		return 0, false
	}
	b, err := os.ReadFile(filepath.Join(harnessDir(), session))
	if err != nil {
		return 0, false
	}
	var pid int
	var start string
	if _, err := fmt.Sscan(string(b), &pid, &start); err != nil || pid <= 1 {
		return 0, false
	}
	_, now, err := procStat(pid)
	return pid, err == nil && now == start
}

// attend opens a name that messages wait for, once, then again only after
// a while and a few times; and says why when it does not.
func (a *attender) attend(ctx context.Context, w message.Awaited) {
	if a.host {
		a.notifyHost(ctx, w)
		return
	}
	t := a.tries[w.Name]
	if t != nil && !subset(w.Messages, t.Messages) {
		// Another message came: it is asked for again.
		t.Tries, t.Outcome = 0, ""
		t.Messages = w.Messages
	}
	if t == nil {
		t = &attempt{Messages: w.Messages}
		a.tries[w.Name] = t
	}
	if t.Tries > 0 && a.now().Sub(t.Last) < backoff(t.Tries) {
		return
	}
	if t.Outcome == "opened" || t.Outcome == "failed" {
		// Opened before, and the messages still wait: the harness did not
		// start, or did not take them.
		t.Outcome = "failed"
		if t.Tries >= maxTries {
			if t.Tries == maxTries {
				a.hold(ctx, w.Messages, "gave-up", fmt.Sprintf("session %s was opened again %d times in pod %s and did not take its messages; "+
					"it is not opened again until another message comes. A person can open it: agent-open %s", w.Name, t.Tries, a.pod, w.Name))
				a.logf("%s: opened %d times without taking its messages; stopped", w.Name, t.Tries)
				t.Tries++
			}
			return
		}
		a.hold(ctx, w.Messages, fmt.Sprintf("failed-%d", t.Tries), fmt.Sprintf("session %s was opened again in pod %s at %s and has not taken its messages; "+
			"it is tried again now, and at most %d times", w.Name, a.pod, t.Last.UTC().Format(time.RFC3339), maxTries))
	}
	t.Tries++
	t.Last = a.now()
	args := append(append([]string{}, a.open[1:]...), w.Name)
	cmd := exec.CommandContext(ctx, a.open[0], args...)
	// Who opens it again, and why, for the session's record (ADR
	// 0091): this pod's watcher, for a message.
	cmd.Env = append(os.Environ(), "AGENT_OPEN_HOW=opened again by the pod's watcher, for a message that waits ("+strings.Join(w.Messages, ", ")+")")
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	said := strings.TrimSpace(string(out))
	switch code {
	case 0:
		t.Outcome = "opened"
		a.logf("%s: opened again for %d message(s): %s", w.Name, len(w.Messages), said)
	case reopenNotRemembered:
		t.Outcome = "not-remembered"
		t.Tries = maxTries + 1 // looked at again after the longest wait, or when another message comes
		a.hold(ctx, w.Messages, "not-remembered", fmt.Sprintf("session %s is not remembered in pod %s (forgotten with agent-open --forget or by leaving its window, "+
			"or never opened there), so it is not opened for a message; the message waits until a session of that name is opened (agent-open %s DIR)", w.Name, a.pod, w.Name))
		a.logf("%s: not remembered; not opened", w.Name)
	case reopenWindowBusy:
		t.Outcome = "busy"
		a.hold(ctx, w.Messages, fmt.Sprintf("busy-%d", t.Tries), fmt.Sprintf("session %s's window in pod %s runs something other than its shell (%s), "+
			"so it is not opened over it; tried again later", w.Name, a.pod, said))
		a.logf("%s: its window is busy: %s", w.Name, said)
	default:
		t.Outcome = "failed"
		a.logf("%s: agent-open failed (%d): %s", w.Name, code, said)
	}
}

func subset(a, b []string) bool {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	for _, x := range a {
		if !in[x] {
			return false
		}
	}
	return true
}

// attendCmd is the watcher's loop. A dispatcher that does not answer is
// waited for; the watcher does not end.
func attendCmd(ctx context.Context, flags map[string][]string) error {
	place := os.Getenv("DISPATCHER_PLACE")
	if _, err := os.Stat(identityFile()); err != nil && place == "" {
		return fmt.Errorf("attend needs the pod's own token for the dispatcher (%s), or on the owner's machine DISPATCHER_PLACE and the place's token", identityFile())
	}
	c, err := client()
	if err != nil {
		return err
	}
	c.HTTP = &http.Client{Timeout: 20 * time.Second}
	every, err := time.ParseDuration(one(flags, "every", "10s"))
	if err != nil || every < time.Second {
		return errors.New("--every is a duration of a second or more")
	}
	a := &attender{
		c:     c,
		open:  strings.Fields(one(flags, "open", "agent-open --reopen")),
		wake:  strings.Fields(one(flags, "wake", "agent-wake")),
		state: one(flags, "state", filepath.Join(harnessDir(), "attend.json")),
		pod:   or(os.Getenv("HOSTNAME"), "this pod"),
		out:   os.Stderr,
		now:   time.Now,
	}
	where := "this pod"
	if place != "" {
		a.host, a.pod = true, place
		a.notify = strings.Fields(one(flags, "notify", os.Getenv("DISPATCHER_ATTEND_NOTIFY")))
		where = "the owner's machine (" + place + ")"
		pruneRecords(a.now())
	}
	os.MkdirAll(filepath.Dir(a.state), 0o700)
	a.load()
	_, once := flags["once"]
	a.logf("attending to the sessions of %s, every %s", where, every)
	for {
		if err := a.pass(ctx); err != nil && ctx.Err() == nil {
			if !a.down || !a.host {
				// On the owner's machine the dispatcher is away for as
				// long as its cluster is: said once, and once when back.
				a.logf("the dispatcher: %v", err)
			}
			a.down = true
			if once {
				return err
			}
		} else if a.down {
			a.down = false
			a.logf("the dispatcher answers again")
		}
		if once {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

// projectsDir is where the harness keeps its sessions' transcripts.
func projectsDir() string {
	if d := os.Getenv("DISPATCHER_PROJECTS_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// limitStop is the stop at the plan's usage limit a transcript ends with,
// if it does: the harness's own entry for an error from the model (an
// assistant entry of model <synthetic>, isApiErrorMessage), its key and its
// words. Anything said after it means the session went on.
func limitStop(file string) (key, words string, ok bool) {
	f, err := os.Open(file)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 256<<10 {
		f.Seek(st.Size()-256<<10, io.SeekStart)
	}
	b, _ := io.ReadAll(f)
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var e struct {
			Type     string `json:"type"`
			UUID     string `json:"uuid"`
			APIError bool   `json:"isApiErrorMessage"`
			Message  struct {
				Model   string `json:"model"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(lines[i]), &e) != nil || (e.Type != "assistant" && e.Type != "user") {
			continue
		}
		if e.Type == "user" || !(e.APIError || e.Message.Model == "<synthetic>") {
			return "", "", false
		}
		for _, c := range e.Message.Content {
			words += c.Text
		}
		if _, ok := message.LimitReset(words, time.Now()); !ok || e.UUID == "" {
			return "", "", false
		}
		return e.UUID, words, true
	}
	return "", "", false
}

// cutCodex tells the dispatcher, once for each, that a turn of a session
// on Codex at a terminal was cut by an error of the model's API: Codex
// calls no hook then (it has no StopFailure, and no Stop runs), and ends
// the turn in its conversation with the error (harness.CodexCut). The
// session is said idle with the error, as the first harness's StopFailure
// says it, and the dispatcher tells it to go on (ADR 0080); the turn told
// is kept in the home (harness.CodexCutMark), so that a watcher started
// again, in this pod or the next on the conversation resumed, does not tell
// it twice.
func (a *attender) cutCodex(ctx context.Context, session, name string) {
	file := harness.CodexFile(codexHome(os.Getenv), session)
	if file == "" || strings.ContainsAny(session, "/.") {
		return
	}
	key, words, ok := harness.CodexCut(file)
	if !ok {
		return
	}
	home, _ := os.UserHomeDir()
	told := harness.CodexCutMark(home, session)
	if told == "" {
		return
	}
	if b, err := os.ReadFile(told); err == nil && strings.TrimSpace(string(b)) == key {
		return
	}
	if err := a.c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: session, State: message.Idle, Cut: words}, nil); err != nil {
		a.logf("could not say session %s (%s) had its turn cut: %v", session, name, err)
		return
	}
	err := os.MkdirAll(filepath.Dir(told), 0o700)
	if err == nil {
		err = os.WriteFile(told, []byte(key+"\n"), 0o600)
	}
	if err != nil {
		a.logf("which cut turn of session %s (%s) was told could not be kept: %v", session, name, err)
	}
	a.logf("session %s (%s): its turn %s was cut by an error (%s); the dispatcher is told", session, name, key, words)
}

// stoppedCodex tells the dispatcher that a session on Codex it believes in
// a turn is idle, its last turn over and none begun since: a person stopped
// it (Esc), for which Codex calls no hook, or a command that outlived it
// ended, whose hook said the session busy. One believed busy would be
// started no turn for what waits (ADR 0180), and nobody told that it does.
// Said at the second look that finds the same turn over, as of the first; a
// turn an error cut is cutCodex's.
func (a *attender) stoppedCodex(ctx context.Context, x message.Session) {
	file := harness.CodexFile(codexHome(os.Getenv), x.ID)
	key, cut, over := "", "", false
	if x.State == message.Busy && file != "" {
		key, cut, over = harness.CodexTurnEnd(file)
	}
	if !over || cut != "" {
		delete(a.stopped, x.ID)
		return
	}
	first, seen := a.stopped[x.ID]
	if !seen || first.key != key {
		if a.stopped == nil {
			a.stopped = map[string]stoppedTurn{}
		}
		a.stopped[x.ID] = stoppedTurn{key, a.now()}
		return
	}
	name := or(x.Name, "no name")
	if err := a.c.Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: x.ID, State: message.Idle, AsOf: first.at}, nil); err != nil {
		a.logf("could not say session %s (%s) is idle, its turn over: %v", x.ID, name, err)
		return
	}
	delete(a.stopped, x.ID)
	a.logf("session %s (%s): its turn %s is over with no word of it (a person stopped it, or a command outlived it); the dispatcher is told it is idle", x.ID, name, key)
}

// stoppedTurn is a turn seen over at a session believed busy, and when.
type stoppedTurn struct {
	key string
	at  time.Time
}

// limit tells the dispatcher, once, that a running session stopped at the
// plan's usage limit, so that whoever waits on it hears (ADR 0053).
func (a *attender) limit(ctx context.Context, session, name string) {
	files, _ := filepath.Glob(filepath.Join(projectsDir(), "*", session+".jsonl"))
	if len(files) == 0 {
		return
	}
	key, words, ok := limitStop(files[0])
	if !ok || a.limited[session] == key {
		return
	}
	var res struct{ Told int }
	if err := a.c.Do(ctx, http.MethodPost, "/v1/attend/limited", nil, api.LimitedRequest{Session: session, Key: key, Words: words}, &res); err != nil {
		a.logf("could not say session %s (%s) stopped at the plan's limit: %v", session, name, err)
		return
	}
	a.limited[session] = key
	a.logf("session %s (%s) stopped at the plan's usage limit; %d told", session, name, res.Told)
}
