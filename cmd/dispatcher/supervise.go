package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/lifecycle/supervisor"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// supervise is the first process of a lifecycle session's pod (ADR
// 0099): what the runner's Job gives it is in its
// environment.
func supervise(ctx context.Context) error {
	cfg := supervisor.Config{
		Session:   os.Getenv(runner.EnvSession),
		Dir:       or(os.Getenv(runner.EnvDir), runner.Mount),
		Lifecycle: or(os.Getenv(runner.EnvLifecycle), runner.Woken),
		Message:   os.Getenv(runner.EnvMessage),
		Input:     os.Getenv(runner.EnvInput),
		Key:       os.Getenv(runner.EnvKey),
		Socket:    or(os.Getenv("SESSION_SUPERVISOR"), "/tmp/session-supervisor.sock"),
		Budget:    os.Getenv("CMEM_ROUTINE_BUDGET_USD"),
		Pod:       os.Getenv("HOSTNAME"),
	}
	if cfg.Session == "" {
		return fmt.Errorf("supervise: %s names no session; a session's pod is made by the dispatcher's runner", runner.EnvSession)
	}
	if v := os.Getenv(runner.EnvGrace); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("%s: %w", runner.EnvGrace, err)
		}
		cfg.Grace = d
	}
	if v := os.Getenv(runner.EnvProfile); v != "" {
		_ = json.Unmarshal([]byte(v), &cfg.Profile)
	}
	c, err := client()
	if err != nil {
		return err
	}
	if err := supervisor.BecomeSubreaper(); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: not the reaper of orphans (%v); strays may go unseen at the gate\n", err)
	}
	logFile, err := os.OpenFile(filepath.Join(cfg.Dir, "supervisor.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	var log io.Writer = os.Stdout
	if err == nil {
		defer logFile.Close()
		log = io.MultiWriter(os.Stdout, logFile)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// One pod at a time on a session's volume. A pod to compact that finds
	// it held ends at once, and well (exit 0, not a failed Job): another pod
	// has the session, and the tiers ask again while the compaction is due.
	// Any other waits for the pod that holds it to end (an ending pod takes
	// a minute, a compaction's turn seconds), fifteen minutes at most. A pod
	// started for a message the last pod took as it ended gets the volume,
	// finds nothing and ends after its grace, no failure. A message's wake
	// that finds the session taken by a pod woken since it was asked (two
	// wakes made at once) ends at once, and well, the dispatcher's note on
	// record: that pod takes its message. One that waited the whole
	// fifteen minutes fails: what it was started for (a first turn, or a
	// message no pod took) was not given.
	pd := &podDispatcher{c: c, session: cfg.Session, cwd: filepath.Join(cfg.Dir, "work")}
	var taken func(ctx context.Context, holder string) (string, error)
	if cfg.Lifecycle == runner.Woken {
		asked, _ := time.Parse(time.RFC3339, os.Getenv(runner.EnvAsked))
		taken = func(ctx context.Context, holder string) (string, error) {
			// Once: asked again at the next look.
			var reply runner.PodReply
			err := pd.quick().Do(ctx, http.MethodPost, "/v1/lifecycle/report", nil,
				runner.Report{Session: cfg.Session, Kind: runner.KindTaken, Holder: holder, Asked: asked, Message: cfg.Message}, &reply)
			if err != nil {
				return "", err
			}
			if reply.Ended != "" {
				return "the session has ended: " + reply.Ended, nil
			}
			return reply.Taken, nil
		}
	}
	unlock, err := takeVolume(ctx, cfg.Dir, cfg.Lifecycle, log, taken)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	s := &supervisor.Supervisor{Config: cfg, D: pd,
		Harness: &supervisor.Exec{AgentEnv: or(os.Getenv("AGENT_ENV"), "/usr/local/lib/agent-env"), Dir: cfg.Dir, Out: log,
			Kind: harness.Kind(cfg.Profile.HarnessName)}, Log: log}
	go reap(ctx)
	// The caches its sessions share (sessions.cache) held to a size, now
	// and every so often while the pod runs (ADR 0124).
	if cs, on, err := cacheSettingsOf(os.Getenv, nil); err != nil {
		fmt.Fprintf(log, "supervise: the caches are not trimmed: %v\n", err)
	} else if on {
		cs.shared = []string{runner.CacheMount}
		go trimCachesEvery(ctx, os.Getenv, cs, log)
	}
	// The work tree the agent's sessions share (sharedWork): the worktrees
	// of settled tasks swept, a minute after the start and every hour.
	if os.Getenv(EnvSharedWork) != "" {
		go sweepTreeEvery(ctx, os.Getenv, c, log)
	}
	return s.Run(ctx)
}

// reap collects orphans that come to the pod's first process, now and
// then and whenever a child ends.
func reap(ctx context.Context) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGCHLD)
	defer signal.Stop(ch)
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ch:
		case <-t.C:
		}
		// What this process started itself (the harness, the commands) is
		// waited for where it was started: give the waits a moment first.
		time.Sleep(time.Second)
		reapPass()
	}
}

// zombies are the zombie children seen at the last pass. A zombie child may
// be one whose waiter here has not run yet, so it is left a look: only one
// that was a zombie at the pass before as well is collected.
var zombies = map[int]bool{}

func reapPass() {
	now := map[int]bool{}
	supervisor.Reap(func(pid int) bool {
		if zombies[pid] {
			return false // collected now
		}
		now[pid] = true
		return true
	})
	zombies = now
}

// lockWait is how long a session's pod waits for its volume.
var lockWait = 15 * time.Minute

// takenEvery is how often a wake's pod that waits for the volume asks
// whether the pod that holds it has taken the session (takeVolume).
var takenEvery = 10 * time.Second

// takeVolume takes the session's volume for the pod: a pod to compact
// tries once, and finding it held gives no unlock and no error (the pod
// ends well); any other waits lockWait. A message's wake asks, as it
// waits, whether the holder has taken the session since the wake was
// asked (taken, nil for none: a note when it has): then it gives no unlock
// and no error either, and says why.
func takeVolume(ctx context.Context, dir, lifecycle string, log io.Writer, taken func(ctx context.Context, holder string) (string, error)) (func(), error) {
	within := lockWait
	if lifecycle == runner.Compact {
		within = 0
	}
	var ask func(holder string) bool
	if taken != nil {
		ask = func(holder string) bool {
			note, err := taken(ctx, holder)
			if err != nil {
				fmt.Fprintf(log, "supervisor: whether the session is taken was not answered (asked again): %v\n", err)
				return false
			}
			if note == "" {
				return false
			}
			fmt.Fprintf(log, "supervisor: this pod's wake is not needed, and it ends: %s\n", note)
			return true
		}
	}
	unlock, err := lockVolume(ctx, filepath.Join(dir, ".lock"), within, ask)
	if errors.Is(err, errTaken) {
		return nil, nil
	}
	if err != nil && lifecycle == runner.Compact && ctx.Err() == nil {
		fmt.Fprintf(log, "supervisor: nothing compacted: %v\n", err)
		return nil, nil
	}
	return unlock, err
}

// errTaken is a wait for the volume ended because the pod that holds it
// has the session (lockVolume's ask).
var errTaken = errors.New("the session is taken by the pod that holds its volume")

// lockVolume takes the volume's lock, waiting for it as long as within
// (zero: one try). While it waits, ask (when given) is asked every
// takenEvery with the pod that holds it, as the lock says; its yes ends
// the wait with errTaken.
func lockVolume(ctx context.Context, path string, within time.Duration, ask func(holder string) bool) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(within)
	said := false
	asked := time.Now()
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			_ = f.Truncate(0)
			fmt.Fprintf(f, "pod %s since %s\n", os.Getenv("HOSTNAME"), time.Now().UTC().Format(time.RFC3339))
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !time.Now().Before(deadline) {
			holder, _ := os.ReadFile(path)
			f.Close()
			return nil, fmt.Errorf("the session's volume is held by another pod (%s)%s", strings.TrimSpace(string(holder)), waited(within))
		}
		if !said {
			said = true
			holder, _ := os.ReadFile(path)
			fmt.Fprintf(os.Stderr, "supervisor: the session's volume is held (%s); waiting for it\n", strings.TrimSpace(string(holder)))
		}
		if ask != nil && time.Since(asked) >= takenEvery {
			asked = time.Now()
			held, _ := os.ReadFile(path)
			if h := holderOf(string(held)); h != "" && ask(h) {
				f.Close()
				return nil, errTaken
			}
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(min(2*time.Second, takenEvery)):
		}
	}
}

// holderOf is the pod a volume's lock names ("pod NAME since TIME").
func holderOf(lock string) string {
	f := strings.Fields(lock)
	if len(f) >= 2 && f[0] == "pod" {
		return f[1]
	}
	return ""
}

func waited(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return "; waited " + d.String()
}

// podDispatcher is the dispatcher as a session's pod speaks to it.
type podDispatcher struct {
	c       *api.Client
	session string
	cwd     string
}

func (p *podDispatcher) quick() *api.Client {
	c := *p.c
	c.HTTP = &http.Client{Timeout: 30 * time.Second}
	return &c
}

func (p *podDispatcher) Report(ctx context.Context, r runner.Report) (runner.PodReply, error) {
	// Every reply is read: each says whether the session has ended.
	var reply runner.PodReply
	err := retry(ctx, func() error { return p.quick().Do(ctx, http.MethodPost, "/v1/lifecycle/report", nil, r, &reply) })
	return reply, err
}

func (p *podDispatcher) Present(ctx context.Context, state string) error {
	// The pod's task and attempt: a headless start here is the
	// dispatcher's, for that task, whatever word waits (ADR 0097, ADR
	// 0104).
	return p.quick().Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: p.session, State: state,
		Kind: "headless", Name: os.Getenv("DISPATCHER_SESSION_NAME"), Cwd: p.cwd,
		Task: os.Getenv("TASK_ID"), Attempt: os.Getenv("TASK_ATTEMPT")}, nil)
}

// Unheard are the messages that wait for the pod's session and that no
// listener of its harness takes, and whose they are (the dispatcher's look
// for the pod, as a standing pod's watcher asks it): for Codex at a
// person's terminal, which has none (ADR 0148, slice C3;
// supervisor.Unheard).
func (p *podDispatcher) Unheard(ctx context.Context) (message.Unheard, error) {
	var at message.Attend
	out := message.Unheard{Session: p.session}
	if err := p.quick().Do(ctx, http.MethodGet, "/v1/attend", nil, nil, &at); err != nil {
		return out, err
	}
	for _, u := range append(at.Unheard, at.IfRunning...) {
		if u.Session == p.session {
			out.Messages, out.From = append(out.Messages, u.Messages...), append(out.From, u.From...)
		}
	}
	return out, nil
}

// PresentCut says the session at a person's terminal is idle, its turn cut
// by an error of the model's API (supervisor.CutTeller): the dispatcher
// records it and tells it to go on, as for the first harness's StopFailure
// (ADR 0080).
func (p *podDispatcher) PresentCut(ctx context.Context, words string) error {
	return p.quick().Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: p.session, State: message.Idle,
		Kind: "interactive", Name: os.Getenv("DISPATCHER_SESSION_NAME"), Cwd: p.cwd, Cut: words}, nil)
}

// PresentIdle says the session is idle at a person's terminal, in the place
// of a hook Codex does not call (supervisor.IdleTeller), as its hook there
// says it.
func (p *podDispatcher) PresentIdle(ctx context.Context, model string, resumed bool, since time.Time) error {
	return p.quick().Do(ctx, http.MethodPost, "/v1/sessions", nil, message.Presence{Session: p.session, State: message.Idle,
		Kind: "interactive", Attended: true, Name: os.Getenv("DISPATCHER_SESSION_NAME"), Cwd: p.cwd,
		Task: os.Getenv("TASK_ID"), Attempt: os.Getenv("TASK_ATTEMPT"), Model: model, Resumed: resumed, AsOf: since}, nil)
}

func (p *podDispatcher) Take(ctx context.Context, how string, ids []string, wait time.Duration) (message.Taken, error) {
	var t message.Taken
	req := api.TakeRequest{Session: p.session, How: how, IDs: ids}
	c := p.quick()
	if wait > 0 {
		req.Wait = wait.String()
		c.HTTP = &http.Client{Timeout: wait + 30*time.Second}
	}
	err := c.Do(ctx, http.MethodPost, "/v1/inbox/take", nil, req, &t)
	return t, err
}

func (p *podDispatcher) Answer(ctx context.Context, id, body string, failed bool) error {
	return retrySend(ctx, func() error {
		return p.quick().Do(ctx, http.MethodPost, "/v1/messages/"+url.PathEscape(id)+"/answer", nil,
			api.SendRequest{Body: body, Session: p.session, Failed: failed}, nil)
	})
}

func (p *podDispatcher) Tell(ctx context.Context, body string) error {
	return retrySend(ctx, func() error {
		return p.quick().Do(ctx, http.MethodPost, "/v1/messages", nil,
			api.SendRequest{To: message.SessionAddress(p.session), Body: body, Session: p.session}, nil)
	})
}

// retryFor is how long retry tries again (supervisor.ReportRetry), and
// retryPause the pause after the nth failure: 5 s, doubling to a minute.
var (
	retryFor   = supervisor.ReportRetry
	retryPause = func(n int) time.Duration { return min(5*time.Second<<min(n, 4), time.Minute) }
)

// retry tries again while the dispatcher does not answer (it restarts, a
// rollout), retryFor at most, so that a report, an answer or a message
// is not lost to a dispatcher away for minutes (review M5); a refusal is
// not tried again, an answer of the dispatcher's own failure is.
func retry(ctx context.Context, f func() error) error {
	// A refusal is final; the dispatcher's own failure (5xx: its database
	// away, its runner not ready yet) is not: a report made again is
	// taken as the same.
	return retryWhen(ctx, f, func(status int) bool { return status >= 500 })
}

// retrySend is retry for what sends a message (an answer, a message to
// the session): a 500 may come after the message was recorded, so only
// a dispatcher not reached, or a proxy's word that it was not (502, 503,
// 504), is tried again; once sent, a message is not sent twice (review S3).
func retrySend(ctx context.Context, f func() error) error {
	return retryWhen(ctx, f, func(status int) bool {
		return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
	})
}

// retryWhen tries f again, retryFor at most, after an error that is no
// answer, or an answer whose status again says is worth another try.
func retryWhen(ctx context.Context, f func() error, again func(status int) bool) error {
	deadline := time.Now().Add(retryFor)
	for n := 0; ; n++ {
		err := f()
		if err == nil {
			return nil
		}
		var refused *api.Refused
		if errors.As(err, &refused) && !again(refused.Status) {
			return err
		}
		pause := retryPause(n)
		if !time.Now().Add(pause).Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
	}
}

// runCmd is dispatcher run in a session's pod: a command registered with the
// supervisor, which runs it beside the session.
func runCmd(args []string) error {
	sock := or(os.Getenv("SESSION_SUPERVISOR"), "/tmp/session-supervisor.sock")
	usage := errors.New("usage: dispatcher run --detach --timeout DURATION -- COMMAND [ARG...]   (in a session's pod)\n       dispatcher run --list")
	if len(args) == 1 && args[0] == "--list" {
		resp, err := supervisor.Ask(sock, supervisor.Request{Op: "list"})
		if err != nil {
			return fmt.Errorf("dispatcher run: the session's supervisor did not answer: %w", err)
		}
		if len(resp.Commands) == 0 {
			fmt.Println("No registered command runs.")
		}
		for _, c := range resp.Commands {
			fmt.Printf("%s  since %s  timeout %s  %s  (output %s)\n", c.ID, c.Started.UTC().Format("15:04:05"), c.Timeout, c.Cmd, c.Log)
		}
		return nil
	}
	detach, timeout := false, ""
	i := 0
	for ; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--detach":
			detach = true
		case a == "--timeout" && i+1 < len(args):
			i++
			timeout = args[i]
		case strings.HasPrefix(a, "--timeout="):
			timeout = strings.TrimPrefix(a, "--timeout=")
		case a == "--":
			i++
			goto command
		default:
			return usage
		}
	}
command:
	if !detach || timeout == "" || i >= len(args) {
		return usage
	}
	cwd, _ := os.Getwd()
	resp, err := supervisor.Ask(sock, supervisor.Request{Op: "run", Argv: args[i:], Timeout: timeout, Cwd: cwd, Env: os.Environ()})
	if err != nil {
		if _, statErr := os.Stat(sock); statErr != nil {
			return errors.New("dispatcher run: this is not a lifecycle session's pod (no supervisor here); run it in the foreground or in the background yourself")
		}
		return fmt.Errorf("dispatcher run: %w", err)
	}
	fmt.Printf("Registered as command %s: it runs beside the session, at most %s; its output is in %s. Its exit wakes this session with its code.\n",
		resp.Command.ID, resp.Command.Timeout, resp.Command.Log)
	return nil
}

// supervisorEnded tells the pod's supervisor, if there is one, that its
// session handed its task over.
func supervisorEnded(session string) {
	sock := os.Getenv("SESSION_SUPERVISOR")
	if sock == "" {
		return
	}
	if _, err := supervisor.Ask(sock, supervisor.Request{Op: "ended", Session: session}); err != nil {
		fmt.Fprintf(os.Stderr, "the pod's supervisor was not told (%v): the pod ends after its grace\n", err)
	}
}

// supervisorTurn tells the pod's supervisor, if there is one, that the
// harness at a person's terminal began or ended a turn (ADR
// 0104): it is not ended in a turn when he leaves. Only an
// interactive harness's hooks say it.
func supervisorTurn(session, kind, state string) { supervisorTurnIn(session, kind, state, "") }

// supervisorTurnIn is supervisorTurn saying the conversation the turn is
// in, where its harness chooses its id (Codex; ADR 0148, slice C3).
func supervisorTurnIn(session, kind, state, conversation string) {
	sock := os.Getenv("SESSION_SUPERVISOR")
	if sock == "" || kind != "interactive" {
		return
	}
	_, _ = supervisor.Ask(sock, supervisor.Request{Op: "turn", Session: session, State: state, Conversation: conversation})
}

// gateAsk is the Stop hook's question to the supervisor: may the turn end.
func gateAsk(session, transcript string) (block bool, reason string) {
	sock := os.Getenv("SESSION_SUPERVISOR")
	if sock == "" {
		return false, ""
	}
	resp, err := supervisor.Ask(sock, supervisor.Request{Op: "gate", Session: session, Transcript: transcript})
	if err != nil {
		return false, ""
	}
	return resp.Block, resp.Reason
}
