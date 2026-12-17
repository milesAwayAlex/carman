package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// `dispatcher reopen` (ADR 0129) is run once by a standing
// agent's pod at its start (agent-open --start). It asks the dispatcher
// which sessions of this agent were open in the pod that went, nobody
// having closed them, adds those the pod remembers (agent-open's list),
// and opens them a few at a time: each with agent-open --start-one, on its
// conversation, in its directory, on the model it last started on. A
// session that cannot be opened is listed with why.

// remembered is an entry of agent-open's list: NAME DIR MODEL BY FIRST.
type remembered struct {
	Name, Dir, Model string
}

func readRemembered(file string) ([]remembered, error) {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []remembered
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), "\t")
		if len(p) < 2 || p[0] == "" {
			continue
		}
		r := remembered{Name: p[0], Dir: p[1]}
		if len(p) > 2 {
			r.Model = p[2]
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// toOpen is a session the pod's start opens.
type toOpen struct {
	Name, Dir string
	ID        string // the conversation; none: the latest of its name in Dir
	Model     string // for this start; none: its own, or the pod's
	Why       string // why it is opened, for the session's record
}

// notOpened is a session the pod's start does not open, and why.
type notOpened struct {
	Name, Why string
}

// reopenLook is what planning needs of the pod: whether a directory is
// there, and where the harness keeps a conversation.
type reopenLook interface {
	dirThere(dir string) bool
	// conversation is the file the harness keeps a conversation in, and
	// the directories its records say they were written in, in order.
	conversation(id string) (file string, cwds []string, ok bool)
	// codexConversation is the file Codex keeps a conversation in, and
	// the directory its session_meta says it was held in (ADR 0148,
	// slice C2).
	codexConversation(id string) (file, dir string, ok bool)
}

// folderOf is the name the harness gives the folder of a directory's
// conversations: every character that is no letter or digit a dash.
var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

func folderOf(dir string) string { return notAlnum.ReplaceAllString(dir, "-") }

// planReopen says what the pod's start opens, in order, and what not.
// First the sessions the dispatcher says went with the last pod, in its
// order; then those the pod remembers that it did not name, in the list's
// order, unless the dispatcher says their latest session was closed.
// from is nil where the dispatcher did not answer. by is who opens them,
// for each session's record: the pod's start, or a session that ran it.
func planReopen(from *message.Reopen, list []remembered, look reopenLook, by string) ([]toOpen, []notOpened) {
	var open []toOpen
	var not []notOpened
	mine := map[string]remembered{}
	for _, r := range list {
		mine[r.Name] = r
	}
	done := map[string]bool{}
	if from != nil {
		for _, x := range from.Sessions {
			if done[x.Name] {
				continue
			}
			done[x.Name] = true
			r, isMine := mine[x.Name]
			o := toOpen{Name: x.Name, ID: x.ID, Model: x.Model,
				Why: fmt.Sprintf("%s: it was %s when the last pod went%s", by, x.Was, waitedOn(x.Waited))}
			if r.Model != "" {
				o.Model = r.Model // opened with a model of its own, which stays
			}
			file, cwds, ok := look.conversation(x.ID)
			_, codexDir, onCodex := look.codexConversation(x.ID)
			if onCodex {
				// Codex keeps the directory in the conversation itself,
				// and no folder is named for it: opened there, and
				// agent-open --run resumes it on Codex. Where it does not
				// say one (compressed after a week, .jsonl.zst, which is
				// not read here), the directory remembered here, else the
				// one last reported.
				o.Dir = codexDir
				if o.Dir == "" {
					if ds := nonEmpty(r.Dir, x.Cwd); len(ds) > 0 {
						o.Dir = ds[0]
					}
				}
				if o.Dir == "" {
					not = append(not, notOpened{x.Name, fmt.Sprintf("Codex's conversation %s does not say which directory it was held in, and none is remembered here or was reported", x.ID)})
					continue
				}
			} else if !ok {
				if !isMine {
					not = append(not, notOpened{x.Name, fmt.Sprintf("this pod's home has no conversation %s (it was held in %s)", x.ID, orNoDir(x.Cwd))})
					continue
				}
				// Remembered here: the latest conversation of its name in
				// its directory, as agent-open opens it.
				o.ID, o.Dir = "", r.Dir
			} else {
				// Resumed only from the directory the conversation's folder
				// is named for: the one remembered, the one last reported,
				// or one its records name.
				folder := filepath.Base(filepath.Dir(file))
				for _, d := range append([]string{r.Dir, x.Cwd}, cwds...) {
					if d != "" && folderOf(d) == folder {
						o.Dir = d
						break
					}
				}
				if o.Dir == "" {
					not = append(not, notOpened{x.Name, fmt.Sprintf("conversation %s does not say which directory it was held in (none of %s is the one its folder, %s, is named for)",
						x.ID, orNoDir(strings.Join(nonEmpty(r.Dir, x.Cwd), ", ")), folder)})
					continue
				}
			}
			if !look.dirThere(o.Dir) {
				not = append(not, notOpened{x.Name, fmt.Sprintf("its directory %s is gone", o.Dir)})
				continue
			}
			open = append(open, o)
		}
	}
	closed := map[string]bool{}
	if from != nil {
		for _, n := range from.Closed {
			closed[n] = true
		}
	}
	for _, r := range list {
		if done[r.Name] {
			continue
		}
		done[r.Name] = true
		switch {
		case closed[r.Name]:
			not = append(not, notOpened{r.Name, "remembered here, and the dispatcher's record says it was closed or forgotten since"})
		case !look.dirThere(r.Dir):
			not = append(not, notOpened{r.Name, fmt.Sprintf("its directory %s is gone", r.Dir)})
		default:
			open = append(open, toOpen{Name: r.Name, Dir: r.Dir, Why: by + ": remembered in the pod"})
		}
	}
	return open, not
}

// waitedOn says what a session was waiting on when its pod went, for the
// reason it is opened: the dispatcher sends such a session the note (ADR
// new-reopen-busy).
func waitedOn(w []string) string {
	if len(w) == 0 {
		return ""
	}
	said := strings.Join(w, "; ")
	if len(said) > 300 {
		said = said[:300] + "..."
	}
	return ", waiting on " + said
}

func orNoDir(s string) string {
	if s == "" {
		return "no directory it said"
	}
	return s
}

func nonEmpty(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// podLook is the pod as it is: the first harness's conversations under
// projects, Codex's under its home.
type podLook struct{ projects, codexHome string }

func (p podLook) codexConversation(id string) (string, string, bool) {
	file := harness.CodexFile(p.codexHome, id)
	if file == "" {
		return "", "", false
	}
	return file, harness.ReadCodex(file).Dir, true
}

func (podLook) dirThere(dir string) bool {
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

func (p podLook) conversation(id string) (string, []string, bool) {
	if id == "" || strings.ContainsAny(id, "/*?[") {
		return "", nil, false
	}
	files, _ := filepath.Glob(filepath.Join(p.projects, "*", id+".jsonl"))
	if len(files) == 0 {
		return "", nil, false
	}
	return files[0], conversationCwds(files[0]), true
}

var cwdRe = regexp.MustCompile(`"cwd":"((?:[^"\\]|\\.)*)"`)

// conversationCwds are the directories a conversation's records say they
// were written in, each once, in order.
func conversationCwds(file string) []string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		for _, m := range cwdRe.FindAllSubmatch(sc.Bytes(), -1) {
			d, err := strconv.Unquote(`"` + string(m[1]) + `"`)
			if err != nil || seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// opener opens one session, and says whether it was opened and what was
// said: errOpenAlready where its window was there already.
type opener func(ctx context.Context, o toOpen) (string, error)

// errOpenAlready: the session's window was there already (carman go, or
// the watcher, was first), and was left as it was. agent-open --start-one
// says so with exit 6.
var errOpenAlready = errors.New("open already")

const exitOpenAlready = 6

// startOpens opens the sessions a few at a time: at most atOnce whose
// harness has not yet started, the next as soon as one has (ready) or has
// had settle to. One found open already takes no place, and is said
// apart. What could not be opened is added to not.
func startOpens(ctx context.Context, open []toOpen, atOnce int, settle time.Duration,
	do opener, ready func(o toOpen, since time.Time) bool, now func() time.Time, sleep func(time.Duration),
	logf func(string, ...any)) (opened, already []string, not []notOpened) {
	type flight struct {
		o     toOpen
		since time.Time
	}
	var up []flight
	atOnce = max(atOnce, 1)
	for i, o := range open {
		for len(up) >= atOnce {
			kept := up[:0]
			for _, f := range up {
				if !ready(f.o, f.since) && now().Sub(f.since) < settle {
					kept = append(kept, f)
				}
			}
			up = kept
			if len(up) >= atOnce {
				if ctx.Err() != nil {
					for _, o := range open[i:] {
						not = append(not, notOpened{o.Name, "the pod's start was stopped before it was opened"})
					}
					return opened, already, not
				}
				sleep(time.Second)
			}
		}
		said, err := do(ctx, o)
		if errors.Is(err, errOpenAlready) {
			already = append(already, o.Name)
			logf("%s: open already: %s", o.Name, strings.TrimSpace(said))
			continue
		}
		if err != nil {
			not = append(not, notOpened{o.Name, strings.TrimSpace(or(said, err.Error()))})
			logf("%s: not opened: %s", o.Name, strings.TrimSpace(or(said, err.Error())))
			continue
		}
		opened = append(opened, o.Name)
		logf("%s: %s (%s)", o.Name, strings.TrimSpace(said), o.Why)
		up = append(up, flight{o, now()})
	}
	return opened, already, not
}

// harnessStarted says whether a session's harness has recorded itself (its
// SessionStart hook) since the session was opened.
func harnessStarted(o toOpen, since time.Time) bool {
	if o.ID == "" {
		return false // known only by its name: given its time
	}
	st, err := os.Stat(filepath.Join(harnessDir(), o.ID))
	return err == nil && !st.ModTime().Before(since.Add(-time.Second))
}

// reopenCmd is `dispatcher reopen`.
func reopenCmd(ctx context.Context, flags map[string][]string, out io.Writer) error {
	if _, ok := flags["note"]; ok {
		return noteCmd(flags, out)
	}
	atOnce, err := strconv.Atoi(one(flags, "at-once", or(os.Getenv("AGENT_REOPEN_AT_ONCE"), "3")))
	if err != nil || atOnce < 1 {
		return errors.New("--at-once is a number of sessions, 1 or more")
	}
	settle, err := time.ParseDuration(one(flags, "settle", "90s"))
	if err != nil || settle < 0 {
		return errors.New("--settle is a duration")
	}
	wait, err := time.ParseDuration(one(flags, "wait", "2m"))
	if err != nil || wait < 0 {
		return errors.New("--wait is a duration")
	}
	home, _ := os.UserHomeDir()
	file := one(flags, "list", or(os.Getenv("AGENT_SESSIONS_FILE"), filepath.Join(home, ".config", "agent", "sessions")))
	openCmd := strings.Fields(one(flags, "open", "agent-open --start-one"))
	if len(openCmd) == 0 {
		return errors.New("--open is the command that opens one session")
	}
	logf := func(format string, args ...any) {
		fmt.Fprintf(out, "%s reopen: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
	list, err := readRemembered(file)
	if err != nil {
		logf("the pod's list of sessions could not be read (%v): only the dispatcher's are opened", err)
	}
	// When this container started, so that what its pod had before a
	// restart of the container is opened again.
	var started time.Time
	switch v := one(flags, "started", ""); v {
	case "":
		started = containerStarted(procRoot)
	case "none":
	default:
		if started, err = time.Parse(time.RFC3339Nano, v); err != nil {
			return errors.New("--started is a time (RFC 3339), or none")
		}
	}
	from, quiet := askReopen(ctx, wait, started, logf)
	// Run by hand from a session, the openings are that session's doing
	// (the dispatcher's client says which session), not the pod's start.
	by := "the pod's start"
	if os.Getenv("DISPATCHER_SESSION") != "" {
		by = "agent-open --start, run in a session"
	}
	open, not := planReopen(from, list, podLook{projectsDir(), codexHome(os.Getenv)}, by)
	logf("%d session(s) to open, %d at a time", len(open), atOnce)
	do := func(ctx context.Context, o toOpen) (string, error) {
		args := append(append([]string{}, openCmd[1:]...), o.Name, o.Dir, or(o.ID, "-"), or(o.Model, "-"))
		cmd := exec.CommandContext(ctx, openCmd[0], args...)
		cmd.Env = append(os.Environ(), "AGENT_OPEN_HOW="+o.Why)
		if quiet {
			// The dispatcher did not answer: each opening is not held up
			// waiting for it.
			cmd.Env = append(cmd.Env, "AGENT_OPEN_QUIET=1")
		}
		b, err := cmd.CombinedOutput()
		if x, ok := errors.AsType[*exec.ExitError](err); ok && x.ExitCode() == exitOpenAlready {
			return string(b), errOpenAlready
		}
		return string(b), err
	}
	opened, already, failed := startOpens(ctx, open, atOnce, settle, do, harnessStarted, time.Now, time.Sleep, logf)
	not = append(not, failed...)
	logf("opened %d: %s", len(opened), or(strings.Join(opened, ", "), "none"))
	if len(already) > 0 {
		logf("open already %d: %s", len(already), strings.Join(already, ", "))
	}
	if len(not) > 0 {
		logf("not opened %d:", len(not))
		for _, n := range not {
			fmt.Fprintf(out, "  %s: %s\n", n.Name, n.Why)
		}
	}
	return nil
}

// noteCmd is `dispatcher reopen --note CONVERSATION [--ran FILE]`, which
// agent-open --run asks before it resumes a session the pod's start or
// the watcher opens again (ADR 0136): the note the session's
// first prompt is, if the conversation was last written before this
// container started (its harness ran in a pod, or a container, that
// went), and nothing if not, nor where FILE, which agent-open touches as
// it starts the session's harness, was written since (a harness ran here
// on the conversation, and wrote nothing to it).
func noteCmd(flags map[string][]string, out io.Writer) error {
	file := one(flags, "note", "")
	if file == "" {
		return errors.New("--note is the conversation's file")
	}
	var started time.Time
	switch v := one(flags, "started", ""); v {
	case "":
		started = containerStarted(procRoot)
	case "none":
	default:
		var err error
		if started, err = time.Parse(time.RFC3339Nano, v); err != nil {
			return errors.New("--started is a time (RFC 3339), or none")
		}
	}
	// A harness that ran here on it and wrote nothing (agent-open --run
	// touches this file as it starts one): its pod did not restart.
	if ran := one(flags, "ran", ""); ran != "" {
		if st, err := os.Stat(ran); err == nil && !started.IsZero() && !st.ModTime().Before(started) {
			return nil
		}
	}
	if note := endedNote(file, started); note != "" {
		fmt.Fprintln(out, note)
	}
	return nil
}

// noteSlack is how long after the container's start, as read, a
// conversation's last write is still taken as from before it.
const noteSlack = 2 * time.Second

// endedNote is what a session resumed from file is told first: nothing
// where its conversation was written since this container started (its
// harness ran here, and what it ran beside it may run still), nor where
// the container's start or the file is not known.
func endedNote(file string, started time.Time) string {
	// The container's start is read to the second at best (the machine's
	// boot time in whole seconds, and ticks): a conversation written in
	// the two seconds after it was written as the old container went (a
	// restart at once, with no backoff), as a harness starts later here.
	st, err := os.Stat(file)
	if err != nil || started.IsZero() || !st.ModTime().Before(started.Add(noteSlack)) {
		return ""
	}
	// A standing pod's sessions cannot register commands (no supervisor
	// runs there: dispatcher run refuses), so there are none to list.
	return message.EndedNote("this pod restarted at "+message.NoteTime(started)+
		", and this session was opened again on its conversation", nil)
}

// askReopen asks the dispatcher which sessions went with the last pod,
// or with this pod's container before it started again (started, where
// known), waiting up to wait for it to answer (a deploy may start it
// beside the pod). Nil where it did not answer, or this is no pod of an
// agent; quiet says the openings need not wait to tell it.
func askReopen(ctx context.Context, wait time.Duration, started time.Time, logf func(string, ...any)) (*message.Reopen, bool) {
	if _, err := os.Stat(identityFile()); err != nil {
		logf("no token of this pod for the dispatcher (%s): only the sessions this pod remembers are opened", identityFile())
		return nil, true
	}
	c, err := client()
	if err != nil {
		logf("the dispatcher: %v; only the sessions this pod remembers are opened", err)
		return nil, true
	}
	c.HTTP = &http.Client{Timeout: 20 * time.Second}
	var q url.Values
	if !started.IsZero() {
		q = url.Values{"started": {started.UTC().Format(time.RFC3339Nano)}}
	}
	deadline := time.Now().Add(wait)
	for {
		var r message.Reopen
		err := c.Do(ctx, http.MethodGet, "/v1/attend/reopen", q, nil, &r)
		if err == nil {
			logf("the dispatcher says %d session(s) were open when the last pod went; closed since: %s",
				len(r.Sessions), or(strings.Join(r.Closed, ", "), "none"))
			return &r, false
		}
		// Refused (or a dispatcher from before this, which does not know
		// the call): not waited for. Not answering: waited for a while.
		var no *api.Refused
		if errors.As(err, &no) && no.Status < 500 || time.Now().After(deadline) || ctx.Err() != nil {
			logf("the dispatcher did not say which sessions were open (%v): only the sessions this pod remembers are opened", err)
			return nil, true
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// containerStarted is when this container started: when its first
// process did (root/1/stat, in clock ticks since the machine's boot,
// root/stat's btime). A restart of the container keeps the pod, and the
// dispatcher opens again what the pod had before this. Zero where it is
// not known: what the pod has had is taken as open.
func containerStarted(root string) time.Time {
	ticks, err := startTicks(root)
	if err != nil {
		return time.Time{}
	}
	b, err := os.ReadFile(filepath.Join(root, "stat"))
	if err != nil {
		return time.Time{}
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "btime" {
			boot, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return time.Time{}
			}
			// The kernel counts in USER_HZ, a hundred a second on Linux.
			return time.Unix(boot, 0).Add(time.Duration(ticks) * 10 * time.Millisecond).UTC()
		}
	}
	return time.Time{}
}

// startTicks is when the first process under root started, in ticks
// since the machine's boot.
func startTicks(root string) (int64, error) {
	b, err := os.ReadFile(filepath.Join(root, "1", "stat"))
	if err != nil {
		return 0, err
	}
	// The command's name, in parentheses, may hold spaces.
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return 0, errors.New("no stat")
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return 0, errors.New("short stat")
	}
	return strconv.ParseInt(f[19], 10, 64)
}
