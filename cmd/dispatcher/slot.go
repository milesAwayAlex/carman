package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/slots"
)

// The node's build slots (ADR new-build-slots): the dispatcher's side is
// its configuration; the agent's is `dispatcher slot run`, which the
// image's wrapper (build-slot) hands every command of the names it stands
// in front of, and `dispatcher slots`, which shows them.

const slotUsage = `dispatcher slot run [--as NAME] [--always] -- COMMAND ARG...
                                          in an agent's pod, what the image's wrapper of go, npm, npx, pnpm, pnpx, yarn,
                                          turbo, tsc, jest and vitest runs (ADR new-build-slots): a heavy command (a build,
                                          a type check, a lint, a test suite; --always: this one, whatever it is) takes
                                          one of the node's build slots first, waiting while none is free, runs within the
                                          bounds (Node's heap, one workspace and one turbo task at a time) and gives the
                                          slot back as it ends; any other command runs at once. One run inside a command
                                          that holds a slot is part of it. A first ask with no answer from the dispatcher
                                          for BUILD_SLOT_UNREACHABLE (30s) runs it without a slot, said; a command that has
                                          its place waits through the dispatcher's outage for BUILD_SLOT_OUTAGE (10m), then
                                          runs without one, one at a time by its place. In mode record (the dispatcher's)
                                          it runs at once, and the wait it would have had is recorded
dispatcher slots [--recent N] [--days N]  the node's build slots: the mode, who holds them and who waits, for what and how
                                          long; a line a day (the last 7, or N): heavy commands, their waits' p50, p95 and
                                          longest (in mode record, the waits they would have had), runs without a slot, the
                                          longest hold; --recent: the last N grants with their waits, lapses, long holds
                                          and runs without a slot (the owner and the log's readers)
dispatcher slots mode [off|record|on|default]
                                          the slots' mode, or set it (the owner), read at each pod's next ask: off, every
                                          command runs at once; record, slots counted and each wait it would have had
                                          recorded, nothing waits; on, a heavy command waits for its slot; default, the
                                          installation's (agent.buildSlots.mode)`

// slotConfig is the dispatcher's build slots by its environment:
// DISPATCHER_BUILD_SLOTS (how many per node; none: no slots kept),
// DISPATCHER_BUILD_SLOT_LEASE, DISPATCHER_BUILD_SLOT_MAX_HOLD and
// DISPATCHER_BUILD_SLOT_MODE (off, record or on; record where unset).
func slotConfig(getenv func(string) string) (slots.Config, error) {
	var c slots.Config
	raw := strings.TrimSpace(getenv("DISPATCHER_BUILD_SLOTS"))
	if raw == "" || raw == "0" {
		return c, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return c, fmt.Errorf("DISPATCHER_BUILD_SLOTS is how many heavy commands run at once on a node: %q", raw)
	}
	c.Slots = n
	for name, d := range map[string]*time.Duration{"DISPATCHER_BUILD_SLOT_LEASE": &c.Lease, "DISPATCHER_BUILD_SLOT_MAX_HOLD": &c.MaxHold} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			if *d, err = time.ParseDuration(v); err != nil || *d < 0 {
				return c, fmt.Errorf("%s is a duration: %q", name, v)
			}
		}
	}
	if c.Lease > 0 && c.Lease < 6*time.Second {
		return c, fmt.Errorf("DISPATCHER_BUILD_SLOT_LEASE %s is too short to be renewed in", c.Lease)
	}
	c.Mode = strings.TrimSpace(getenv("DISPATCHER_BUILD_SLOT_MODE"))
	if c.Mode == "" {
		c.Mode = slots.ModeRecord
	}
	if !slots.ValidMode(c.Mode) {
		return c, fmt.Errorf("DISPATCHER_BUILD_SLOT_MODE is off, record or on: %q", c.Mode)
	}
	return c, nil
}

func slotCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "run" {
		return errors.New(slotUsage)
	}
	r := slotRun{Env: os.Environ(), Stderr: os.Stderr, Exec: syscall.Exec}
	rest := args[1:]
	for len(rest) > 0 && rest[0] != "--" {
		switch {
		case rest[0] == "--as" && len(rest) > 1:
			r.As, rest = rest[1], rest[2:]
		case rest[0] == "--always":
			r.Always, rest = true, rest[1:]
		default:
			return fmt.Errorf("dispatcher slot run: %q?\n%s", rest[0], slotUsage)
		}
	}
	if len(rest) < 2 {
		return errors.New(slotUsage)
	}
	r.Path, r.Args = rest[1], rest[2:]
	if r.As == "" {
		r.As = r.Path[strings.LastIndex(r.Path, "/")+1:]
	}
	if c, err := client(); err == nil {
		// Each ask has its own time (a slow answer is not a failure).
		c.HTTP = &http.Client{}
		r.Client = c
	} else {
		r.NoClient = err.Error()
	}
	os.Exit(r.run(ctx))
	return nil
}

// slotRun is one command run through the wrapper.
type slotRun struct {
	// As is the name it was run as, which Match reads; Path the command
	// that is run; Args its arguments.
	As     string
	Always bool
	Path   string
	Args   []string
	Env    []string
	// Client is the dispatcher's, as the pod; nil: NoClient says why.
	Client   *api.Client
	NoClient string
	Stderr   io.Writer
	// Exec replaces the process with the command (syscall.Exec).
	Exec func(path string, argv, env []string) error
	// Poll, if set, is how long a waiter waits between asks, and a
	// holder between renewals (tests).
	Poll time.Duration
	// Request, if set, is how long an ask is waited for once the
	// dispatcher has answered (60s; tests).
	Request time.Duration
}

func (r slotRun) getenv(k string) string {
	for i := len(r.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(r.Env[i], k+"="); ok {
			return v
		}
	}
	return ""
}

func (r slotRun) duration(k string, d time.Duration) time.Duration {
	if v := r.getenv(k); v != "" {
		if n, err := time.ParseDuration(v); err == nil && n >= 0 {
			return n
		}
	}
	return d
}

func (r slotRun) say(format string, a ...any) {
	fmt.Fprintf(r.Stderr, "build slot: "+format+"\n", a...)
}

// alive says whether a process lives (or is somebody else's).
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// unslotted is a heavy command's environment where it runs without a
// slot: what it runs inside is part of it, as in a slot, and asks for
// none (the wrapper's pid is the command's own once it is exec'ed).
func unslotted(env []string) []string {
	return append(env, "BUILD_SLOT=none", "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid()))
}

// notRun is the exit code of a command that could not be started: 126
// where it is there but may not be run, 127 otherwise.
func notRun(err error) int {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOEXEC) {
		return 126
	}
	return 127
}

func (r slotRun) exec(env, args []string) int {
	err := r.Exec(r.Path, append([]string{r.As}, args...), env)
	r.say("%s: %v", r.Path, err)
	return notRun(err)
}

// The wrapper's waits.
const (
	// requestTime is how long an ask is waited for once the dispatcher
	// has answered once: a slow answer is not a failure.
	requestTime = time.Minute
	// outageTime is how long a command with its place in the line waits
	// through the dispatcher's silence before it runs without a slot.
	outageTime = 10 * time.Minute
	// spacing is how far apart, by their places, commands that waited
	// through an outage run without a slot: one at a time.
	spacing = time.Minute
)

// run runs the command and returns its exit code.
func (r slotRun) run(ctx context.Context) int {
	if pid, err := strconv.Atoi(r.getenv("BUILD_SLOT_PID")); err == nil && alive(pid) {
		// Inside a command that holds a slot: part of it.
		return r.exec(r.Env, r.Args)
	}
	cmd := slots.Match(r.As, r.Args)
	if r.Always {
		cmd.Heavy, cmd.What = true, r.As
	}
	if !cmd.Heavy {
		return r.exec(r.Env, r.Args)
	}
	heap := 3072
	if v := r.getenv("BUILD_SLOT_NODE_HEAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			heap = n
		}
	}
	env, args, notes := cmd.Bounded(r.Env, r.Args, heap)
	for _, n := range notes {
		r.say("%s", n)
	}
	switch r.getenv("AGENT_BUILD_SLOTS") {
	case "", "off", "0":
		return r.exec(unslotted(env), args)
	}
	if r.Client == nil {
		r.say("no dispatcher's client here (%s): %s runs without a slot", r.NoClient, cmd.What)
		return r.exec(unslotted(env), args)
	}
	ask := slots.Ask{What: cmd.What, Session: r.getenv("DISPATCHER_SESSION"), Node: r.getenv("AGENT_NODE")}
	if ask.Session == "" {
		ask.Session = r.getenv("CLAUDE_CODE_SESSION_ID")
	}
	waitCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	ans, why, record := r.take(waitCtx, ask)
	interrupted := waitCtx.Err() != nil
	stop()
	if interrupted {
		if ans.ID != "" && ans.State != slots.Held {
			// Its place is kept for the same command run again.
			r.give(ans.ID, slots.Giving{Keep: true})
			keep := time.Duration(ans.KeepMS) * time.Millisecond
			if keep <= 0 {
				keep = slots.DefaultKeep
			}
			r.say("stopped while waiting: %s did not run. Its place in the line is kept for %s: run the same command again "+
				"from this session to keep it, in the background if it may wait longer than a tool call lasts", cmd.What, keep)
		} else {
			if ans.ID != "" {
				r.give(ans.ID, slots.Giving{})
			}
			r.say("stopped while waiting: %s did not run", cmd.What)
		}
		return 130
	}
	if ans.State != slots.Held {
		if why == "" && !record {
			// No slots kept here, or now: as if the wrapper were not here.
			return r.exec(unslotted(env), args)
		}
		r.say("%s: %s runs without a slot", why, cmd.What)
		start := time.Now()
		code := r.child(unslotted(env), args, "")
		if record {
			r.unslotted(slots.Unslotted{What: cmd.What, Why: why, RanMS: time.Since(start).Milliseconds(), Session: ask.Session, Node: ask.Node})
		}
		return code
	}
	keep := make(chan struct{})
	var kept sync.WaitGroup
	kept.Go(func() { r.renew(ans, ask, keep) })
	code := r.child(env, args, ans.ID)
	close(keep)
	kept.Wait()
	r.give(ans.ID, slots.Giving{Exit: &code})
	return code
}

// jitter is d give or take a fifth, so that many waiters do not ask in
// step.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()-0.5)*0.4*float64(d))
}

// slotBackoff is the wait before the n-th ask again after a failure: from
// 2s, doubled to 30s at most, jittered.
func slotBackoff(n int) time.Duration {
	d := 2 * time.Second << min(max(n-1, 0), 4)
	return jitter(min(d, 30*time.Second))
}

// take asks for a slot until one is given, the dispatcher refuses, or it
// cannot be waited for. It returns the answer, and if no slot was given
// why (empty: said already, or nothing to say), and whether the
// dispatcher should be told afterwards.
//
// A first ask that has had no answer at all for BUILD_SLOT_UNREACHABLE
// runs the command without a slot: there may be no dispatcher. Once the
// dispatcher has answered, its silence (errors, timeouts, too many
// requests) is waited through: the command keeps its place, asking
// again less often, and runs without a slot only after BUILD_SLOT_OUTAGE
// without an answer, then by its place in the line, a minute apart.
func (r slotRun) take(ctx context.Context, ask slots.Ask) (slots.Answer, string, bool) {
	unreachable := r.duration("BUILD_SLOT_UNREACHABLE", 30*time.Second)
	outage := r.duration("BUILD_SLOT_OUTAGE", outageTime)
	space := r.duration("BUILD_SLOT_SPACING", spacing)
	request := requestTime
	if r.Request > 0 {
		request = r.Request
	}
	asked := time.Now()
	var heard, said, saidSilent time.Time
	var last slots.Answer
	id := ""
	fails := 0
	release := time.Duration(-1)
	for {
		wait := request
		if heard.IsZero() {
			wait = max(unreachable-time.Since(asked), time.Second)
		}
		var ans slots.Answer
		a := ask
		a.ID = id
		rctx, done := context.WithTimeout(ctx, wait)
		err := r.Client.Do(rctx, http.MethodPost, "/v1/slots", nil, a, &ans)
		done()
		var refused *api.Refused
		switch {
		case ctx.Err() != nil:
			last.ID = id
			if err == nil && ans.ID != "" {
				// Given, or placed, as it was stopped: given back by run.
				last = ans
			}
			return last, "", false
		case err == nil && ans.State == slots.Held:
			if id != "" && ans.Mode != slots.ModeRecord {
				r.say("%s took a slot after %s", ask.What, time.Since(asked).Round(time.Second))
			}
			return ans, "", false
		case err == nil:
			heard, fails, id, last, release = time.Now(), 0, ans.ID, ans, -1
			switch {
			case said.IsZero():
				said = time.Now()
				resumed := ""
				if ans.Resumed {
					resumed = ", in the place it had kept"
				}
				r.say("%s waits for one of the node's %d slots%s (%d ahead of it; %s). If this may take longer than your "+
					"tool call is allowed, run the command in the background: stopped and run again from this session within %s, "+
					"it keeps its place", ask.What, ans.Slots, resumed, ans.Ahead, holding(ans.Holding), time.Duration(ans.KeepMS)*time.Millisecond)
			case time.Since(said) >= time.Minute:
				said = time.Now()
				r.say("%s still waits, %s so far (%d ahead of it; %s)", ask.What, time.Since(asked).Round(time.Second), ans.Ahead, holding(ans.Holding))
			}
			r.sleep(ctx, jitter(time.Duration(ans.AgainMS)*time.Millisecond))
			continue
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound && id != "":
			// Its place lapsed, or the slots were turned off: ask anew.
			id = ""
			continue
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
			// No slots kept here, or now: as if there were none.
			return slots.Answer{}, "", false
		case errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests:
			// Too many asks at once: it answers, and is asked again later.
			if heard.IsZero() {
				heard = time.Now()
			}
		case errors.As(err, &refused) && refused.Status < 500:
			return slots.Answer{ID: id}, "the dispatcher gives no slot (" + err.Error() + ")", false
		}
		fails++
		if heard.IsZero() {
			if time.Since(asked) >= unreachable {
				return slots.Answer{}, fmt.Sprintf("the dispatcher did not answer for %s (%v)", unreachable, err), true
			}
			r.sleep(ctx, min(slotBackoff(fails), max(unreachable-time.Since(asked), 0)+time.Millisecond))
			continue
		}
		silent := time.Since(heard)
		if silent >= outage {
			if release < 0 {
				release = outage + time.Duration(last.Ahead)*space + time.Duration(rand.Float64()*float64(space)/2)
				r.say("the dispatcher has not answered for %s (%v): %s runs without a slot in %s, by its place (%d ahead of it), "+
					"unless it answers first", silent.Round(time.Second), err, ask.What, (release - silent).Round(time.Second), last.Ahead)
			}
			if silent >= release {
				return slots.Answer{ID: id}, fmt.Sprintf("the dispatcher has not answered for %s", silent.Round(time.Second)), true
			}
			r.sleep(ctx, min(slotBackoff(fails), release-silent))
			continue
		}
		if time.Since(saidSilent) >= time.Minute {
			saidSilent = time.Now()
			r.say("the dispatcher does not answer (%v): %s keeps its place and waits; without an answer for %s it runs without a slot",
				err, ask.What, outage)
		}
		r.sleep(ctx, slotBackoff(fails))
	}
}

func (r slotRun) sleep(ctx context.Context, d time.Duration) {
	if r.Poll > 0 {
		d = min(d, r.Poll)
	}
	if d <= 0 {
		d = slots.Poll
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func holding(ls []slots.Lease) string {
	if len(ls) == 0 {
		return "held by nobody now"
	}
	var parts []string
	for _, l := range ls {
		parts = append(parts, fmt.Sprintf("%s for %s", leaseWho(l), time.Since(l.Taken).Round(time.Second)))
	}
	return "held by " + strings.Join(parts, ", ")
}

func leaseWho(l slots.Lease) string {
	who := l.Agent
	if l.Session != "" {
		who += "/" + l.Session
	}
	return fmt.Sprintf("%s (pod %s) %s", who, l.Pod, l.What)
}

// renew keeps a lease until keep is closed; a lease lost, or held past
// the longest hold, is said once. A renewal that fails is tried again at
// the next turn: the dispatcher keeps a lease through its own outage.
func (r slotRun) renew(ans slots.Answer, ask slots.Ask, keep <-chan struct{}) {
	every := time.Duration(ans.AgainMS) * time.Millisecond
	if every <= 0 {
		every = 15 * time.Second
	}
	if r.Poll > 0 {
		every = r.Poll
	}
	request := requestTime
	if r.Request > 0 {
		request = r.Request
	}
	t := time.NewTicker(every)
	defer t.Stop()
	overheld := false
	for {
		select {
		case <-keep:
			return
		case <-t.C:
		}
		ctx, done := context.WithTimeout(context.Background(), request)
		var got slots.Answer
		err := r.Client.Do(ctx, http.MethodPost, "/v1/slots", nil, slots.Ask{ID: ans.ID}, &got)
		done()
		var refused *api.Refused
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			r.say("%s lost its slot (its lease lapsed, or the slots were turned off): it goes on without one", ask.What)
			return
		}
		if err == nil && got.Overheld && !overheld && got.Mode != slots.ModeRecord {
			overheld = true
			r.say("%s has held its slot past the longest hold (%s): it keeps it while it runs; this is recorded and shown",
				ask.What, time.Duration(got.MaxHoldMS)*time.Millisecond)
		}
	}
}

func (r slotRun) give(id string, g slots.Giving) {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := r.Client.Do(ctx, http.MethodPost, "/v1/slots/"+url.PathEscape(id)+"/give", nil, api.GiveRequest(g), nil); err != nil {
		r.say("the slot was not given back (%v): it lapses by itself", err)
	}
}

func (r slotRun) unslotted(u slots.Unslotted) {
	ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = r.Client.Do(ctx, http.MethodPost, "/v1/slots/unslotted", nil, u, nil)
}

// The guard: the wrapper runs a heavy command through a second process
// of its own program (os.Executable) with these in its environment, which
// starts the command and ends it, and all it started, if the wrapper is
// killed (SIGKILL, which cannot be passed on), and gives back its slot.
const (
	guardPath = "BUILD_SLOT_GUARD"
	guardAs   = "BUILD_SLOT_GUARD_AS"
	// guardGrace is how long the command is given to end after SIGTERM
	// before it, and everything under it, is killed.
	guardGrace = 10 * time.Second
)

// child runs the command to its end, the signals the wrapper is sent
// passed on, and returns its exit code. With a lease, it and its own
// commands are told it holds a slot (BUILD_SLOT, BUILD_SLOT_PID). It
// runs under the guard, which the kernel tells if the wrapper dies.
func (r slotRun) child(env, args []string, lease string) int {
	if lease != "" {
		env = append(env, "BUILD_SLOT="+lease, "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid()))
	}
	c := exec.Command(r.Path)
	c.Args = append([]string{r.As}, args...)
	c.Env = env
	if self, err := os.Executable(); err == nil {
		c = exec.Command(self)
		c.Args = append([]string{"build-slot-guard"}, args...)
		c.Env = append(env, guardPath+"="+r.Path, guardAs+"="+r.As)
	}
	// The parent-death signal is sent when the thread that started the
	// process ends: this one is kept until the process has ended.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	if err := c.Start(); err != nil {
		r.say("%s: %v", r.Path, err)
		return notRun(err)
	}
	tty := terminal()
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case s := <-sigs:
				// A terminal sends ^C to the whole group, the command too:
				// it is not sent again.
				if s == syscall.SIGINT && tty {
					continue
				}
				_ = c.Process.Signal(s)
			}
		}
	}()
	err := c.Wait()
	close(done)
	return exitCode(err, func(e error) { r.say("%s: %v", r.Path, e) })
}

func terminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// exitCode is a command's exit code from its Wait: 128 and its signal
// where it was killed.
func exitCode(err error, say func(error)) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	if err != nil {
		say(err)
		return 127
	}
	return 0
}

// slotGuard is the guard's process: it runs the command, passes on the
// signals the wrapper passes it, and exits with the command's code; when
// the wrapper is gone (the kernel's parent-death signal, or its parent
// changed), it ends the command and every process under it (SIGTERM,
// then SIGKILL after guardGrace) and gives the slot back. It is the
// processes' subreaper, so that what the command started and left is
// still found under it.
func slotGuard() int {
	path, as := os.Getenv(guardPath), os.Getenv(guardAs)
	os.Unsetenv(guardPath)
	os.Unsetenv(guardAs)
	runtime.LockOSThread()
	parent := os.Getppid()
	const prSetChildSubreaper = 36
	syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	// A write to a closed stderr (the harness that read it went with the
	// wrapper) is an error, not this process's end; caught, not ignored,
	// so that the command has SIGPIPE as it would.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	c := exec.Command(path)
	c.Args = append([]string{as}, os.Args[1:]...)
	c.Env = os.Environ()
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := c.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "build slot: %s: %v\n", path, err)
		return notRun(err)
	}
	exited := make(chan syscall.WaitStatus, 1)
	go guardReap(c.Process.Pid, exited)
	tty := terminal()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case ws := <-exited:
			if ws.Signaled() {
				return 128 + int(ws.Signal())
			}
			return ws.ExitStatus()
		case s := <-sigs:
			if os.Getppid() != parent {
				return orphaned(exited)
			}
			if s == syscall.SIGINT && tty {
				continue
			}
			_ = c.Process.Signal(s)
		case <-tick.C:
			if os.Getppid() != parent {
				return orphaned(exited)
			}
		}
	}
}

// guardReap waits for every process under the guard, the command's and those
// it left, and says when the command has ended.
func guardReap(pid int, exited chan<- syscall.WaitStatus) {
	for {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		if got == pid {
			exited <- ws
		}
	}
}

// orphaned ends the command of a wrapper that is gone, and all under it,
// and gives its slot back.
func orphaned(exited <-chan syscall.WaitStatus) int {
	fmt.Fprintln(os.Stderr, "build slot: the wrapper was killed: its command is ended with it")
	signalTree(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(guardGrace):
	}
	signalTree(syscall.SIGKILL)
	if lease := os.Getenv("BUILD_SLOT"); strings.HasPrefix(lease, "slot-") {
		if c, err := client(); err == nil {
			ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
			_ = c.Do(ctx, http.MethodPost, "/v1/slots/"+url.PathEscape(lease)+"/give", nil,
				api.GiveRequest{Why: "its wrapper was killed: the command was ended with it"}, nil)
			done()
		}
	}
	return 128 + int(syscall.SIGKILL)
}

// signalTree sends sig to every process under this one, by /proc.
func signalTree(sig syscall.Signal) {
	children := map[int][]int{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces and parentheses.
		s := string(b)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(f) < 2 {
			continue
		}
		if ppid, err := strconv.Atoi(f[1]); err == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	todo := children[os.Getpid()]
	for len(todo) > 0 {
		pid := todo[0]
		todo = append(todo[1:], children[pid]...)
		_ = syscall.Kill(pid, sig)
	}
}

// slotsCmd shows the node's build slots, or their mode, or sets it.
func slotsCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string, out io.Writer) error {
	if len(pos) > 0 && pos[0] == "mode" {
		return slotsModeCmd(ctx, c, pos[1:], out)
	}
	if len(pos) > 0 {
		return fmt.Errorf("dispatcher slots: %q?\n%s", pos[0], slotUsage)
	}
	var v slots.View
	if err := c.Do(ctx, http.MethodGet, "/v1/slots", nil, nil, &v); err != nil {
		return err
	}
	printSlots(out, v)
	days := one(flags, "days", "7")
	if _, err := strconv.Atoi(days); err != nil {
		return fmt.Errorf("--days is a count: %q", days)
	}
	var sum []slots.Day
	if err := c.Do(ctx, http.MethodGet, "/v1/slots/summary", url.Values{"days": {days}}, nil, &sum); err != nil {
		return err
	}
	printSummary(out, sum)
	if n := one(flags, "recent", ""); n != "" {
		if _, err := strconv.Atoi(n); err != nil {
			return fmt.Errorf("--recent is a count: %q", n)
		}
		for _, typ := range []string{slots.TypeTaken, slots.TypeLapsed, slots.TypeOverheld, slots.TypeUnslotted} {
			var rs []api.Record
			if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {typ}, "last": {n}}, nil, &rs); err != nil {
				return err
			}
			fmt.Fprintf(out, "%s: %d\n", typ, len(rs))
			for _, rec := range rs {
				var d slots.Record
				_ = json.Unmarshal(rec.Data, &d)
				who := d.Agent
				if d.Session != "" {
					who += "/" + d.Session
				}
				line := fmt.Sprintf("  %s %s (pod %s) %s", rec.Time.UTC().Format("01-02 15:04:05"), who, d.Pod, d.What)
				switch typ {
				case slots.TypeTaken:
					if d.Mode == slots.ModeRecord {
						line += fmt.Sprintf(", at once (mode record; %d running)", d.Running)
					} else {
						line += ", waited " + ms(d.WaitedMS)
					}
				case slots.TypeLapsed:
					line += ", " + d.State + ": " + d.Why
				case slots.TypeOverheld:
					line += ", held " + ms(d.HeldMS)
				case slots.TypeUnslotted:
					line += ", ran " + ms(d.RanMS) + ": " + d.Why
				}
				fmt.Fprintln(out, line)
			}
		}
	}
	return nil
}

func ms(n int64) string { return (time.Duration(n) * time.Millisecond).Round(time.Second).String() }

// slotsModeCmd shows the slots' mode, or sets it (the owner).
func slotsModeCmd(ctx context.Context, c *api.Client, pos []string, out io.Writer) error {
	var v slots.View
	switch {
	case len(pos) == 0:
		if err := c.Do(ctx, http.MethodGet, "/v1/slots", nil, nil, &v); err != nil {
			return err
		}
	case len(pos) == 1 && (slots.ValidMode(pos[0]) || pos[0] == "default"):
		mode := pos[0]
		if mode == "default" {
			mode = ""
		}
		if err := c.Do(ctx, http.MethodPost, "/v1/slots/mode", nil, api.ModeRequest{Mode: mode}, &v); err != nil {
			return err
		}
	default:
		return fmt.Errorf("dispatcher slots mode [off|record|on|default]: %q?", strings.Join(pos, " "))
	}
	fmt.Fprintln(out, modeLine(v))
	return nil
}

func modeLine(v slots.View) string {
	whose := "the installation's"
	if v.ModeSet {
		whose = "set by the owner"
	}
	what := map[string]string{
		slots.ModeOff:    "every command runs at once, nothing is counted",
		slots.ModeRecord: "nothing waits; each heavy command's end records the wait it would have had",
		slots.ModeOn:     "a heavy command waits for its slot",
	}[v.Mode]
	return fmt.Sprintf("mode %s (%s): %s", v.Mode, whose, what)
}

func printSlots(out io.Writer, v slots.View) {
	n, waiting := v.Count()
	fmt.Fprintf(out, "build slots: %d on each node; %d held, %d waiting (a lease lapses %s unrenewed", v.Slots, n, waiting,
		(time.Duration(v.LeaseMS) * time.Millisecond).String())
	if v.MaxHoldMS > 0 {
		fmt.Fprintf(out, ", the longest hold %s", time.Duration(v.MaxHoldMS)*time.Millisecond)
	}
	fmt.Fprintln(out, ")")
	if v.Mode != "" {
		fmt.Fprintln(out, "  "+modeLine(v))
	}
	for _, l := range v.Leases {
		since := l.Asked
		if l.State == slots.Held {
			since = l.Taken
		}
		node := ""
		if l.Node != "" {
			node = " on " + l.Node
		}
		mark := ""
		switch {
		case !l.Overheld.IsZero():
			mark = ", past the longest hold"
		case !l.Left.IsZero():
			mark = ", stopped: its place kept"
		case l.Record:
			mark = ", mode record"
		}
		fmt.Fprintf(out, "  %-7s %s%s, for %s%s\n", l.State, leaseWho(l), node, v.Now.Sub(since).Round(time.Second), mark)
	}
}

// printSummary is a line a day: heavy commands, their waits, runs
// without a slot, the longest hold.
func printSummary(out io.Writer, days []slots.Day) {
	if len(days) == 0 {
		fmt.Fprintln(out, "by day (UTC): no heavy command has ended")
		return
	}
	fmt.Fprintln(out, "by day (UTC): heavy commands; their waits p50, p95, longest; without a slot; the longest hold")
	for _, d := range days {
		wait := "waited"
		if d.Recorded == d.Runs && d.Runs > 0 {
			wait = "would have waited"
		} else if d.Recorded > 0 {
			wait = fmt.Sprintf("waited (%d in mode record: would have)", d.Recorded)
		}
		least := ""
		if d.AtLeast {
			least = " (at least)"
		}
		line := fmt.Sprintf("  %s: %d run, %d %s; p50 %s, p95 %s, longest %s%s; %d without a slot; longest hold %s",
			d.Day, d.Runs, d.Waited, wait, ms(d.WaitP50MS), ms(d.WaitP95MS), ms(d.WaitMaxMS), least, d.Unslotted, ms(d.LongestHoldMS))
		var more []string
		if d.Overheld > 0 {
			more = append(more, fmt.Sprintf("%d past the longest hold", d.Overheld))
		}
		if d.Lapsed > 0 {
			more = append(more, fmt.Sprintf("%d lapsed", d.Lapsed))
		}
		if d.Left > 0 {
			more = append(more, fmt.Sprintf("%d gave up waiting", d.Left))
		}
		if len(more) > 0 {
			line += "; " + strings.Join(more, ", ")
		}
		fmt.Fprintln(out, line)
	}
}

// slotsStatus is the build slots in dispatcher status: nothing where none
// are kept.
func slotsStatus(ctx context.Context, c *api.Client, out io.Writer) {
	var v slots.View
	err := c.Do(ctx, http.MethodGet, "/v1/slots", nil, nil, &v)
	var refused *api.Refused
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
	case err != nil:
		fmt.Fprintf(out, "build slots: not shown: %v\n", err)
	default:
		printSlots(out, v)
	}
}
