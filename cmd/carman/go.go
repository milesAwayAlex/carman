package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
)

// config is where the installation is, from the environment.
type config struct {
	Context, Namespace, Kubectl, Checkout string
	URL, Token                            string
	// OwnerTokenFile holds the owner's token for the dispatcher, for what
	// only the owner may ask; Dispatcher is the dispatcher's client.
	OwnerTokenFile, Dispatcher string
	// Sandbox is the namespace agents run what a task needs in, for the
	// screen's cluster pane; none unless said.
	Sandbox string
	// Term and Host say what attaches, for the pod: the terminal's kind,
	// and a name for this place, so that a client a dropped connection
	// left behind is ended by the next attach from here.
	Term, Host string
}

func or(a ...string) string {
	for _, v := range a {
		if v != "" {
			return v
		}
	}
	return ""
}

func configFrom(getenv func(string) string) config {
	host, _ := os.Hostname()
	return config{
		Context:        getenv("CARMAN_CONTEXT"),
		Namespace:      or(getenv("CARMAN_NAMESPACE"), "carman"),
		Kubectl:        or(getenv("CARMAN_KUBECTL"), "kubectl"),
		Checkout:       getenv("CARMAN_CHECKOUT"),
		URL:            or(getenv("CARMAN_DISPATCHER_URL"), getenv("DISPATCHER_URL")),
		Token:          or(getenv("CARMAN_DISPATCHER_TOKEN"), getenv("DISPATCHER_TOKEN")),
		OwnerTokenFile: getenv("CARMAN_OWNER_TOKEN_FILE"),
		Dispatcher:     or(getenv("CARMAN_DISPATCHER"), dispatcherBin),
		Sandbox:        getenv("CARMAN_SANDBOX"),
		Term:           getenv("TERM"),
		Host:           host,
	}
}

// Exit statuses. A view in the pod that cannot be had (no such window, a
// pod with no tmux session yet) says so with viewRefused.
const (
	exitLeft    = 0
	exitError   = 1
	exitNoMatch = 2
	viewRefused = 3
	// exitCancelled: the picker was left with nothing chosen (as a shell
	// says of an interrupt).
	exitCancelled = 130
)

var errCancelled = errors.New("nothing chosen")

// attach is what is run to go to a session: the command, and the
// directory to run it in when it matters.
func attach(c config, s session) (argv []string, dir string, err error) {
	if c.Context == "" {
		return nil, "", errors.New("CARMAN_CONTEXT is not set: the kubectl context of the installation's cluster")
	}
	in := func(pod string, what ...string) []string {
		return append([]string{c.Kubectl, "--context", c.Context, "--namespace", c.Namespace, "exec", "-it", pod, "--",
			"env", "AGENT_TERM=" + c.Term, "AGENT_ATTACH_ID=" + c.Host + "/" + s.By()}, what...)
	}
	switch {
	case s.lifecycle() && s.Pod == "":
		return nil, "", fmt.Errorf("%s: %w (it is woken for you first)", s.By(), errNoPod)
	case s.lifecycle():
		// A session of a task, in the pod woken for it if it had none: its
		// supervisor opens it at this terminal, and the view shows it
		// (ADR 0104).
		return in(s.Pod, "AGENT_VIEW_BEAT=1", "agent-view", s.ID, s.ID), "", nil
	case s.Running && s.Mode != "interactive":
		return nil, "", fmt.Errorf("%s runs headless in %s: there is no terminal to go to. It can be gone to once it has ended, as a kept conversation", s.By(), s.Pod)
	case (s.Running || s.Standing) && s.Pod == "":
		return nil, "", fmt.Errorf("the dispatcher does not say which pod %s is in", s.By())
	case s.Standing:
		// A view of its own in the pod's tmux, at that session's window.
		return in(s.Pod, "AGENT_VIEW_BEAT=1", "agent-view", s.ID, s.Name), "", nil
	case s.Running:
		// A kept conversation that is open, in the pod made for it (ADR
		// 0040): that pod's tmux session holds the conversation and nothing
		// else, and has no window by the session's name or record of its
		// harness for a view to find. Attached to as the script that made
		// the pod attaches.
		return in(s.Pod, "agent-attach"), "", nil
	}
	// A job's kept conversation goes on as its agent in a pod of its own
	// (ADR 0040). One that is open in such a pod already is gone to there,
	// and no other pod is made: the cluster says so, whatever the
	// dispatcher knows of the session in it.
	pod, asked := resumePod(c, s.ID)
	if pod != "" {
		return in(pod, "agent-attach"), "", nil
	}
	// Making the pod is the checkout's script's to do, until this program does.
	if c.Checkout == "" {
		err := fmt.Errorf("%s is a job's kept conversation that is not open in a pod: opening it is done by a checkout's script for now. "+
			"Set CARMAN_CHECKOUT to a checkout of the repository, or run there: scripts/deploy.sh %s agent resume %s", s.By(), c.Context, short(s.ID))
		if asked != nil {
			err = fmt.Errorf("%w (whether a pod has it open could not be asked: %v)", err, asked)
		}
		return nil, "", err
	}
	return []string{filepath.Join(c.Checkout, "scripts", "deploy.sh"), c.Context, "agent", "resume", s.ID}, c.Checkout, nil
}

// conversationID is what a conversation's id is made of, and so what can
// be asked of the cluster as a label's value.
var conversationID = regexp.MustCompile(`^[0-9a-f][0-9a-f-]*$`)

// resumePod is the pod a kept conversation is open in, none when it is
// open in none: the pod a resume makes carries the conversation's id as
// its label `conversation`, and is there until it is left.
func resumePod(c config, id string) (string, error) {
	if !conversationID.MatchString(id) {
		return "", nil
	}
	cmd := exec.Command(c.Kubectl, "--context", c.Context, "--namespace", c.Namespace, "get", "pods",
		"--selector", "conversation="+id, "--field-selector", "status.phase!=Succeeded,status.phase!=Failed",
		"--output", "jsonpath={.items[*].metadata.name}")
	var said bytes.Buffer
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(said.String()))
	}
	// One conversation has one writer (its lock), and so one pod.
	if pods := strings.Fields(string(out)); len(pods) > 0 {
		return pods[0], nil
	}
	return "", nil
}

// fetchPeers asks the dispatcher who there is.
func fetchPeers(ctx context.Context, c config) ([]message.Peer, error) {
	if c.URL == "" || c.Token == "" {
		return nil, errors.New("the dispatcher's address and token are not set: CARMAN_DISPATCHER_URL and CARMAN_DISPATCHER_TOKEN, or DISPATCHER_URL and DISPATCHER_TOKEN")
	}
	cl := &api.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: 15 * time.Second}}
	var peers []message.Peer
	if err := cl.Do(ctx, http.MethodGet, "/v1/peers", nil, nil, &peers); err != nil {
		return nil, fmt.Errorf("the dispatcher at %s: %w", c.URL, err)
	}
	return peers, nil
}

func fetch(ctx context.Context, c config) ([]session, error) {
	peers, err := fetchPeers(ctx, c)
	if err != nil {
		return nil, err
	}
	return sessions(peers), nil
}

// pick lets the owner choose: fzf when it is here and there is a terminal,
// a numbered list otherwise. No choice is an error.
func pick(all []session, in io.Reader, out io.Writer, tty bool) (session, error) {
	if len(all) == 0 {
		return session{}, errors.New("no session to go to")
	}
	now := time.Now()
	lines := make([]string, len(all))
	for i, s := range all {
		lines[i] = s.line(now)
	}
	if fzf, err := exec.LookPath("fzf"); err == nil && tty {
		cmd := exec.Command(fzf, "--no-sort", "--no-multi", "--height=40%", "--reverse", "--prompt=go to> ", "--header="+needing(all))
		cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
		cmd.Stderr = os.Stderr
		chosen, err := cmd.Output()
		if err != nil || len(strings.Fields(string(chosen))) == 0 {
			return session{}, errCancelled
		}
		return resolve(all, strings.Fields(string(chosen))[0])
	}
	fmt.Fprintln(out, needing(all))
	for i, l := range lines {
		fmt.Fprintf(out, "%2d  %s\n", i+1, l)
	}
	fmt.Fprint(out, "go to (number, or nothing to leave): ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(answer))
	if err != nil || n < 1 || n > len(all) {
		return session{}, errCancelled
	}
	return all[n-1], nil
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func goCmd(args []string) int {
	var keep, list, names, print, fresh bool
	var word string
	var o opening
	var closeName string
	valued := map[string]*string{"--new": &o.Name, "--in": &o.In, "--dir": &o.Dir, "--model": &o.Model, "--tier": &o.Tier, "--scope": &o.Scope, "--close": &closeName}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if into, ok := valued[a]; ok {
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintf(os.Stderr, "carman go: %s needs a value\n%s\n", a, usage)
				return exitNoMatch
			}
			i++
			*into = args[i]
			fresh = fresh || a != "--close"
			continue
		}
		switch a {
		case "--keep":
			keep = true
		case "--list":
			list = true
		case "--names":
			names = true
		case "--print":
			print = true
		default:
			if strings.HasPrefix(a, "-") || word != "" {
				fmt.Fprintf(os.Stderr, "carman go: %q is not understood\n%s\n", a, usage)
				return exitNoMatch
			}
			word = a
		}
	}
	c := configFrom(os.Getenv)
	fail := func(code int, err error) int {
		fmt.Fprintln(os.Stderr, "carman go:", err)
		return code
	}
	if closeName != "" {
		if fresh || word != "" || list || names || print || keep {
			return fail(exitNoMatch, errors.New("a conversation is closed with --close NAME, and nothing else"))
		}
		return goClose(context.Background(), c, closeName)
	}
	if fresh {
		if o.Name == "" || word != "" || list || names || print {
			return fail(exitNoMatch, errors.New("a new session is opened with --new NAME [--in AGENT] [--dir DIR] [--model MODEL | --tier TIER] [--scope SCOPE] [--keep], and nothing else"))
		}
		return pause(goNew(context.Background(), c, o, keep))
	}
	ctx := context.Background()
	if !list && !print {
		// Asked to go somewhere: why it could not is kept on the screen.
		said := fail
		fail = func(code int, err error) int { return pause(said(code, err)) }
	}
	peers, err := fetchPeers(ctx, c)
	if err != nil {
		return fail(exitError, err)
	}
	all := sessions(peers)
	if list {
		now := time.Now()
		if !names {
			fmt.Println(needing(all))
		}
		for _, s := range all {
			if names {
				fmt.Println(s.By())
			} else {
				fmt.Println(s.line(now))
			}
		}
		if w := opensWith(peers); w != "" && !names {
			fmt.Println(w)
		}
		return exitLeft
	}
	var s session
	if word != "" {
		if s, err = resolve(all, word); err != nil {
			return fail(exitNoMatch, err)
		}
	} else if s, err = pick(all, os.Stdin, os.Stderr, isTerminal(os.Stdin) && isTerminal(os.Stderr)); errors.Is(err, errCancelled) {
		return exitCancelled
	} else if err != nil {
		return fail(exitNoMatch, err)
	}
	if print {
		fmt.Println(s.By())
		return exitLeft
	}
	return pause(stay(ctx, c, s, keep))
}

// stay goes to the session and, with keep, goes again after a dropped
// connection until the owner leaves.
//
// How a deliberate leave is told from a drop: by how the attach ended. The
// pod's side ends with status 0 when its view was left (detached, or the
// session's window closed), and with viewRefused when there is nothing to
// show; kubectl gives those back. Anything else (kubectl's own failure
// when the connection goes, a signal) is a drop. A signal to this program
// itself (the terminal closed, an interrupt while it waits) is a leave.
//
// With keep, a way that does not hold is tried again for keepTrying,
// counted from when it last held, and a refusal with it: a pod that
// restarts cannot be reached at all for a while, and then has no tmux
// session, and then not yet the session's window (its sessions are opened
// again one by one). Without keep a refusal is given back at once. Only
// attaching is done again: what makes a pod for a kept conversation runs
// once. A closed session that its pod cannot open again (cannotOpen) is
// not gone to again either: waiting does not change that.
func stay(ctx context.Context, c config, s session, keep bool) int {
	left := make(chan os.Signal, 2)
	signal.Notify(left, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(left)
	// A session of a task is woken for him first, where it has no pod.
	s, err := intoLifecycle(ctx, c, s)
	if err != nil {
		fmt.Fprintln(os.Stderr, "carman go:", err)
		return exitError
	}
	by := s.By()
	argv, dir, err := attach(c, s)
	// Going to a session is looking at it: what it sent the owner is read,
	// and what it has finished is seen; so is what it finished while he
	// was there, which leaving says.
	// What could not be done is said now and again on leaving: the view
	// takes the screen at once, and words said only before it are not read.
	if err == nil {
		var said bytes.Buffer
		looked(ctx, c, s, &said)
		os.Stderr.Write(said.Bytes())
		defer func() {
			visited(ctx, c, s, io.Discard)
			os.Stderr.Write(said.Bytes())
		}()
	}
	wait := firstWait
	lifecycleTries := 0
	var failing time.Time // since when the way has not held
	for {
		if err != nil {
			fmt.Fprintln(os.Stderr, "carman go:", err)
			return exitError
		}
		began := time.Now()
		// A standing agent's session that was closed is opened again where
		// it lived first, and then shown as any is.
		code, gone := 0, false
		if s.closed() {
			code = reopen(ctx, c, s, os.Stderr)
		}
		if code == 0 {
			keys := keysOf(c, s)
			if keys == nil && s.lifecycle() && s.Pod != "" && canSayKeys() {
				// The attach said this terminal says its keys, and it cannot.
				unkeyed(c, s, os.Stderr)
			}
			code, gone = run(argv, dir, left, keys, func() { unkeyed(c, s, os.Stderr) })
		}
		if gone || code == 0 {
			return exitLeft
		}
		if code == cannotOpen {
			// Waiting changes nothing: never gone to again.
			fmt.Fprintf(os.Stderr, "carman go: %s is closed and could not be opened again in %s (it says why above)\n", by, s.Pod)
			return viewRefused
		}
		refused := code == viewRefused
		status := exitError
		if refused {
			status = viewRefused
		}
		// A session of a task whose pod was ending as he came is woken
		// again for him, a couple of times, --keep or not.
		if refused && s.lifecycle() && !keep && lifecycleTries < 2 {
			lifecycleTries++
			fmt.Fprintf(os.Stderr, "carman go: %s's pod could not open it (it says why above); asking again\r\n", by)
			if s, err = intoLifecycle(ctx, c, s); err == nil {
				argv, dir, err = attach(c, s)
			}
			continue
		}
		if !keep {
			if refused {
				fmt.Fprintf(os.Stderr, "carman go: there is no view of %s to go to in %s (it says why above)\n", by, or(s.Pod, "its pod"))
			} else {
				fmt.Fprintf(os.Stderr, "carman go: the way to %s ended (status %d); carman go --keep %s attaches again by itself\n", by, code, by)
			}
			return status
		}
		// A drop, or nothing to show yet. Go again, unless it has not held
		// for too long.
		if failing.IsZero() || (!refused && time.Since(began) >= quickFailure) {
			wait, failing = firstWait, time.Now()
		}
		if time.Since(failing) >= keepTrying {
			fmt.Fprintf(os.Stderr, "\r\ncarman go: the way to %s has not held for %s; giving up\r\n", by, keepTrying)
			return status
		}
		what := "the connection to " + by + " dropped"
		if refused {
			what = "there is no view of " + by + " yet"
		}
		fmt.Fprintf(os.Stderr, "\r\ncarman go: %s; going again in %s (interrupt to leave)\r\n", what, wait)
		select {
		case <-left:
			return exitLeft
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
		// It may be another session of that name by now, in another pod.
		if all, err := fetch(ctx, c); err == nil {
			if again, err := resolve(all, by); err == nil {
				s = again
			}
		}
		// A session of a task whose pod went is woken for him again.
		if s, err = intoLifecycle(ctx, c, s); err != nil {
			fmt.Fprintln(os.Stderr, "carman go:", err)
			return exitError
		}
		if argv, dir, err = attach(c, s); err == nil && dir != "" {
			// Only what is open is gone to again. A kept conversation that
			// is open in no pod now was left there, or its pod has ended:
			// opening it again makes a pod, which is for him to ask.
			fmt.Fprintf(os.Stderr, "carman go: %s is not open in a pod now; carman go %s opens it\n", by, by)
			return exitError
		}
	}
}

// pause keeps what was said on the screen until a key is pressed, when
// going to a session failed: a pane or a window made for this program
// closes as it ends, and takes the reason with it. Nothing with no
// terminal to press a key at.
func pause(code int) int {
	if code == exitLeft || code == exitCancelled || !isTerminal(os.Stdin) || !isTerminal(os.Stderr) {
		return code
	}
	saved, err := stty("-g")
	if err != nil {
		return code
	}
	left := make(chan os.Signal, 2)
	signal.Notify(left, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(left)
	fmt.Fprint(os.Stderr, "carman go: press a key to leave ")
	// A key at once, not a line; the read gives up five times a second,
	// so that a signal, or a terminal that has gone, ends the wait.
	stty("-icanon", "-echo", "min", "0", "time", "2")
	defer func() {
		stty(saved)
		fmt.Fprintln(os.Stderr)
	}()
	for terminalThere() {
		select {
		case <-left:
			return code
		default:
		}
		if readKey() != "" {
			return code
		}
	}
	return code
}

// How long before attaching again after a drop (doubling to half a minute),
// how short an attach counts as having failed at once, and for how long a
// way that fails at once is tried again: longer than a pod takes to start
// again and open its sessions.
var (
	firstWait    = 2 * time.Second
	quickFailure = 5 * time.Second
	keepTrying   = 5 * time.Minute
)

// beat is the command that tells the pod, beside an attach, that this end
// is there (agent-view --beat): the attach's own, with no terminal, and
// --beat in place of the session. Nothing for what is not a view.
func beat(argv []string) []string {
	i := len(argv) - 3
	if i < 0 || argv[i] != "agent-view" {
		return nil
	}
	var out []string
	for _, a := range argv[:i] {
		switch a {
		case "-it":
			a = "-i"
		case "AGENT_VIEW_BEAT=1":
			continue
		}
		out = append(out, a)
	}
	return append(out, "agent-view", "--beat")
}

// beatEvery is how often the pod is told this end is there. A view whose
// far end is silent for a minute and a half is ended there, so that one a
// dropped connection left does not stay attached to nothing.
var beatEvery = 20 * time.Second

// run runs a command on this terminal and gives its exit status; one
// that was killed, or could not start, is 255. Beside a view, it keeps
// the pod told that this end is there.
//
// When this end goes (a signal on left: the terminal was closed, or the
// program told to end; or the terminal itself is no longer there), what
// it runs is ended with it, and gone says so: kubectl does not end by
// itself when its terminal is hung up (seen 2026-11-27: it stayed behind
// a closed window, and its view stayed in the pod).
//
// With keys, what it runs has a terminal of its own, and each key typed
// here that submits a prompt is said (keys.go); where that cannot be,
// it runs at this terminal and says so.
func run(argv []string, dir string, left <-chan os.Signal, keys *keySayer, unkeyed func()) (code int, gone bool) {
	if keys != nil {
		defer func() {
			if words := keys.end(); words != "" {
				fmt.Fprint(os.Stderr, "\r\ncarman go: "+words+"\r\n")
			}
		}()
	}
	// bye tells the pod this end has left, so that the view goes at once
	// and not when its beat has been silent long enough.
	bye := func() {}
	if b := beat(argv); b != nil {
		hb := exec.Command(b[0], b[1:]...)
		// In a process group of its own: when the terminal goes, its
		// foreground group is hung up all at once (under a shell, the
		// shell is the session's leader and this program is only one of
		// the group), and the beat has to outlive that to carry the bye.
		hb.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if in, err := hb.StdinPipe(); err == nil && hb.Start() == nil {
			// Waited for at once: one that ends early (a pod from before
			// the beat) is not left as a dead child for the attach's length.
			ended := make(chan struct{})
			go func() { hb.Wait(); close(ended) }()
			stop := make(chan struct{})
			go func() {
				for {
					if _, err := io.WriteString(in, "\n"); err != nil {
						return
					}
					select {
					case <-stop:
						return
					case <-time.After(beatEvery):
					}
				}
			}()
			bye = func() {
				if _, err := io.WriteString(in, "bye\n"); err != nil {
					return
				}
				select {
				case <-ended:
				case <-time.After(3 * time.Second):
				}
			}
			defer func() {
				close(stop)
				in.Close()
				hb.Process.Kill()
				<-ended
			}()
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	var k *keyed
	if keys != nil {
		var err error
		if k, err = startKeyed(cmd, os.Stdin, os.Stdout, keys.pressed); err != nil {
			fmt.Fprintf(os.Stderr, "carman go: your keys cannot be said to the dispatcher (%v): what you type there is not recorded as yours\n", err)
			// The attach said it would say them: the dispatcher is told
			// it does not, before kubectl opens the terminal there.
			if unkeyed != nil {
				unkeyed()
			}
			cmd = exec.Command(argv[0], argv[1:]...)
			cmd.Dir = dir
		}
	}
	if k == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "carman go:", err)
			return 255, false
		}
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if k != nil {
			// This terminal is put back once it has ended, before
			// anything more is said here.
			k.end()
		}
		done <- err
	}()
	hadTerminal := terminalThere()
	look := time.NewTicker(terminalLook)
	defer look.Stop()
	for {
		select {
		case err := <-done:
			var ee *exec.ExitError
			switch {
			case err == nil:
				return 0, false
			case errors.As(err, &ee) && ee.ExitCode() >= 0:
				return ee.ExitCode(), false
			}
			// Killed by a signal. A terminal that goes hangs up this program
			// and what it runs together, and the child's end may be seen
			// first: that is this end leaving, not a drop.
			if hadTerminal && !terminalThere() {
				bye()
				return 0, true
			}
			select {
			case <-left:
				bye()
				return 0, true
			case <-time.After(killedWait):
			}
			return 255, false
		case <-left:
			bye()
			end(cmd, done)
			return 0, true
		case <-look.C:
			if hadTerminal && !terminalThere() {
				bye()
				end(cmd, done)
				return 0, true
			}
		}
	}
}

// killedWait is how long a signal to this program is waited for after
// what it ran was killed by one.
var killedWait = 250 * time.Millisecond

// terminalLook is how often it is checked that the terminal is still there.
var terminalLook = 3 * time.Second

// terminalThere says whether this process still has its terminal: one
// that was hung up can no longer be opened.
func terminalThere() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// end stops a command: asked first, then made to.
func end(cmd *exec.Cmd, done <-chan error) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}
