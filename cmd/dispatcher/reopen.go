package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
)

// `dispatcher reopen` (ADR new-reopen-at-start) is run once by a standing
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
}

// folderOf is the name the harness gives the folder of a directory's
// conversations: every character that is no letter or digit a dash.
var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

func folderOf(dir string) string { return notAlnum.ReplaceAllString(dir, "-") }

// planReopen says what the pod's start opens, in order, and what not.
// First the sessions the dispatcher says went with the last pod, in its
// order; then those the pod remembers that it did not name, in the list's
// order, unless the dispatcher says their latest session was closed.
// from is nil where the dispatcher did not answer.
func planReopen(from *message.Reopen, list []remembered, look reopenLook) ([]toOpen, []notOpened) {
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
				Why: fmt.Sprintf("the pod's start: it was %s when the last pod went", x.Was)}
			if r.Model != "" {
				o.Model = r.Model // opened with a model of its own, which stays
			}
			file, cwds, ok := look.conversation(x.ID)
			if !ok {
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
			open = append(open, toOpen{Name: r.Name, Dir: r.Dir, Why: "the pod's start: remembered in the pod"})
		}
	}
	return open, not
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

// podLook is the pod as it is.
type podLook struct{ projects string }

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
// said.
type opener func(ctx context.Context, o toOpen) (string, error)

// startOpens opens the sessions a few at a time: at most atOnce whose
// harness has not yet started, the next as soon as one has (ready) or has
// had settle to. What could not be opened is added to not.
func startOpens(ctx context.Context, open []toOpen, atOnce int, settle time.Duration,
	do opener, ready func(o toOpen, since time.Time) bool, now func() time.Time, sleep func(time.Duration),
	logf func(string, ...any)) (opened []string, not []notOpened) {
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
					return opened, not
				}
				sleep(time.Second)
			}
		}
		said, err := do(ctx, o)
		if err != nil {
			not = append(not, notOpened{o.Name, strings.TrimSpace(or(said, err.Error()))})
			logf("%s: not opened: %s", o.Name, strings.TrimSpace(or(said, err.Error())))
			continue
		}
		opened = append(opened, o.Name)
		logf("%s: %s (%s)", o.Name, strings.TrimSpace(said), o.Why)
		up = append(up, flight{o, now()})
	}
	return opened, not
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
	from, quiet := askReopen(ctx, wait, logf)
	open, not := planReopen(from, list, podLook{projectsDir()})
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
		return string(b), err
	}
	opened, failed := startOpens(ctx, open, atOnce, settle, do, harnessStarted, time.Now, time.Sleep, logf)
	not = append(not, failed...)
	logf("opened %d: %s", len(opened), or(strings.Join(opened, ", "), "none"))
	if len(not) > 0 {
		logf("not opened %d:", len(not))
		for _, n := range not {
			fmt.Fprintf(out, "  %s: %s\n", n.Name, n.Why)
		}
	}
	return nil
}

// askReopen asks the dispatcher which sessions went with the last pod,
// waiting up to wait for it to answer (a deploy may start it beside the
// pod). Nil where it did not answer, or this is no pod of an agent; quiet
// says the openings need not wait to tell it.
func askReopen(ctx context.Context, wait time.Duration, logf func(string, ...any)) (*message.Reopen, bool) {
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
	deadline := time.Now().Add(wait)
	for {
		var r message.Reopen
		err := c.Do(ctx, http.MethodGet, "/v1/attend/reopen", nil, nil, &r)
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
