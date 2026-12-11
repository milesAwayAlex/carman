package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/memwatch"
	"carman/internal/dispatch/slots"
)

// The node's build slots (ADR 0133): the dispatcher's side is
// its configuration; the agent's is `dispatcher slot run`, which the
// image's wrapper (build-slot) hands every command of the names it stands
// in front of, and `dispatcher slots`, which shows them.

const slotUsage = `dispatcher slot run [--as NAME] [--always] [--ignored MASK] -- COMMAND ARG...
                                          in an agent's pod, what the image's wrapper of go, npm, npx, pnpm, pnpx, yarn,
                                          turbo, tsc, jest and vitest runs (ADR 0133): a heavy command (a build,
                                          a type check, a lint, a test suite; --always: this one, whatever it is) asks for
                                          one of the node's build slots; any other command runs at once. In mode on (the
                                          dispatcher's) it waits while none is free, runs within the bounds (Node's heap,
                                          one workspace and one turbo task at a time) and gives the slot back as it ends; a
                                          first ask with no answer for BUILD_SLOT_UNREACHABLE (30s; once in a silence, then
                                          as any first ask) runs it without a slot, said, and a command that has its place
                                          waits through the dispatcher's outage for BUILD_SLOT_OUTAGE (10m), then runs
                                          without one, one at a time by its place. In mode record it runs as it is, at once,
                                          and the wait it would have had is recorded; in mode off (not asked for a minute
                                          once heard), with no answer within 0.5s (BUILD_SLOT_ASK) where on was not heard
                                          (then not asked for 30s), or with no dispatcher there, it runs as it is. The
                                          signals its caller left ignored stay so (--ignored: the wrapper's shell's SigIgn).
                                          One run inside a command that holds a slot is part of it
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
	r := slotRun{Env: os.Environ(), Stderr: os.Stderr, Exec: syscall.Exec, ModeFile: modeFile(), Cgroup: or(os.Getenv("BUILD_SLOT_CGROUP"), memwatch.Cgroup)}
	ignored := ignoredAtStart
	rest := args[1:]
	for len(rest) > 0 && rest[0] != "--" {
		switch {
		case rest[0] == "--as" && len(rest) > 1:
			r.As, rest = rest[1], rest[2:]
		case rest[0] == "--ignored" && len(rest) > 1:
			// The wrapper's shell's own SigIgn (/proc): what its caller
			// left ignored, which this program's runtime cannot see.
			if m, err := strconv.ParseUint(strings.TrimPrefix(rest[1], "0x"), 16, 64); err == nil {
				ignored |= m
			}
			rest = rest[2:]
		case rest[0] == "--always":
			r.Always, rest = true, rest[1:]
		default:
			return fmt.Errorf("dispatcher slot run: %q?\n%s", rest[0], slotUsage)
		}
	}
	if len(rest) < 2 {
		return errors.New(slotUsage)
	}
	// What the caller left ignored stays so, in this process and in the
	// command, which an exec leaves it to (and the guard, in mode on).
	r.Ignored = callerIgnored(ignored)
	if len(r.Ignored) > 0 {
		signal.Ignore(r.Ignored...)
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
	// Exec replaces the process with the command (syscall.Exec). One that
	// returns an error with an ExitCode (a test's, which ran the command)
	// is the command's end.
	Exec func(path string, argv, env []string) error
	// ModeFile keeps the last mode the dispatcher said, for the pod's next
	// first ask (modeFile); empty: none kept.
	ModeFile string
	// Poll, if set, is how long a waiter waits between asks, and a
	// holder between renewals (tests).
	Poll time.Duration
	// Request, if set, is how long an ask is waited for once the
	// dispatcher has answered (60s; tests).
	Request time.Duration
	// Ignored are the signals the caller left ignored (of callerSignals):
	// ignored in this process, which the command is exec'ed from, and not
	// watched for.
	Ignored []os.Signal
	// Cgroup is the container's cgroup, whose memory.events says whether a
	// command that failed was killed for memory (ADR new-oom-contain):
	// /sys/fs/cgroup in a pod (BUILD_SLOT_CGROUP names another, for the
	// tests); empty: not read.
	Cgroup string
}

// callerSignals are the signals a caller may leave ignored for what it
// runs (nohup, a shell's job in the background, a supervisor), which must
// reach the command so. The Go runtime keeps an inherited SIG_IGN only of
// SIGHUP and SIGINT, and catches the others, which an exec then sets back
// to their default: the wrapper's shell says which were ignored
// (--ignored), and this process ignores them again before it execs.
var callerSignals = []syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGPIPE, syscall.SIGTERM}

// ignoredAtStart is the mask (bit n-1 for signal n, as /proc's SigIgn) of
// the callerSignals this process started with ignored, as far as the Go
// runtime keeps it: read before any is watched (signal.Notify clears it).
var ignoredAtStart = func() uint64 {
	var m uint64
	for _, s := range callerSignals {
		if signal.Ignored(s) {
			m |= 1 << (uint(s) - 1)
		}
	}
	return m
}()

// callerIgnored are the callerSignals in mask.
func callerIgnored(mask uint64) []os.Signal {
	var ss []os.Signal
	for _, s := range callerSignals {
		if mask&(1<<(uint(s)-1)) != 0 {
			ss = append(ss, s)
		}
	}
	return ss
}

// signalMask is the mask of ss.
func signalMask(ss []os.Signal) uint64 {
	var m uint64
	for _, s := range ss {
		if n, ok := s.(syscall.Signal); ok && n > 0 && n <= 64 {
			m |= 1 << (uint(n) - 1)
		}
	}
	return m
}

// watched are those of sigs not in ignored: what a process watches for
// (signal.Notify with none would watch for every signal).
func watched(ignored []os.Signal, sigs ...os.Signal) []os.Signal {
	return slices.DeleteFunc(sigs, func(s os.Signal) bool { return slices.Contains(ignored, s) })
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

// modeFile is where a pod's wrapper keeps the last mode the dispatcher
// said: BUILD_SLOT_MODE_FILE, or one of the user's in the temporary
// directory (the pod's own).
func modeFile() string {
	if f := os.Getenv("BUILD_SLOT_MODE_FILE"); f != "" {
		return f
	}
	return filepath.Join(os.TempDir(), "build-slot-mode-"+strconv.Itoa(os.Getuid()))
}

// podMode is what a pod's wrappers keep of the dispatcher, in the mode
// file: the mode it last said, when it last answered, and when a first
// ask last had no answer where none has come since.
//
// The file is the mode on its first line, then "heard" and "silent" with
// their times (Unix milliseconds); only the mode is required.
type podMode struct {
	Mode   string
	Heard  time.Time
	Silent time.Time
}

// pod is what the pod keeps; nothing where none is kept or heard.
func (r slotRun) pod() podMode {
	var p podMode
	if r.ModeFile == "" {
		return p
	}
	b, err := os.ReadFile(r.ModeFile)
	if err != nil {
		return p
	}
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		switch {
		case i == 0 && len(f) == 1 && slots.ValidMode(f[0]):
			p.Mode = f[0]
		case len(f) == 2 && (f[0] == "heard" || f[0] == "silent"):
			ms, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || ms <= 0 {
				continue
			}
			if f[0] == "heard" {
				p.Heard = time.UnixMilli(ms)
			} else {
				p.Silent = time.UnixMilli(ms)
			}
		}
	}
	return p
}

// lastMode is the mode the dispatcher last said to a wrapper of this pod;
// empty where none has been heard.
func (r slotRun) lastMode() string { return r.pod().Mode }

// keep writes what the pod keeps, as a whole (another wrapper's at the
// same time is either one or the other).
func (r slotRun) keep(p podMode) {
	if r.ModeFile == "" {
		return
	}
	text := p.Mode + "\n"
	if !p.Heard.IsZero() {
		text += "heard " + strconv.FormatInt(p.Heard.UnixMilli(), 10) + "\n"
	}
	if !p.Silent.IsZero() {
		text += "silent " + strconv.FormatInt(p.Silent.UnixMilli(), 10) + "\n"
	}
	f, err := os.CreateTemp(filepath.Dir(r.ModeFile), ".build-slot-mode-*")
	if err != nil {
		return
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), r.ModeFile)
	}
	if err != nil {
		os.Remove(f.Name())
	}
}

// remember keeps that the dispatcher answered, and the mode it said (where
// it said one): written where the mode changed, a silence is over, or the
// time heard is older than heardEvery.
func (r slotRun) remember(mode string) {
	p := r.pod()
	if !slots.ValidMode(mode) {
		mode = p.Mode
	}
	if mode == p.Mode && p.Silent.IsZero() && time.Since(p.Heard) < heardEvery && !p.Heard.After(time.Now()) {
		return
	}
	r.keep(podMode{Mode: mode, Heard: time.Now()})
}

// silence keeps that a first ask had no answer: the pod's wrappers do not
// ask again for silentTime.
func (r slotRun) silence() {
	p := r.pod()
	p.Silent = time.Now()
	r.keep(p)
}

// quiet says how long ago the pod's last first ask had no answer, where
// that is less than silentTime ago: not asked again yet.
func (p podMode) quiet(now time.Time) (time.Duration, bool) {
	ago := now.Sub(p.Silent)
	return ago, !p.Silent.IsZero() && ago >= 0 && ago < silentTime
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
	return append(slices.Clone(env), "BUILD_SLOT=none", "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid()))
}

// holding is a command's environment in its slot: what it runs inside is
// part of it, and asks for none.
func holding(env []string, lease string) []string {
	return append(slices.Clone(env), "BUILD_SLOT="+lease, "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid()))
}

// notRun is the exit code of a command that could not be started: 126
// where it is there but may not be run, 127 otherwise.
func notRun(err error) int {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOEXEC) {
		return 126
	}
	return 127
}

// exec replaces this process with the command: nothing of the wrapper is
// left between the command and its caller.
func (r slotRun) exec(env, args []string) int {
	err := r.Exec(r.Path, append([]string{r.As}, args...), env)
	var ran interface{ ExitCode() int }
	if errors.As(err, &ran) {
		return ran.ExitCode()
	}
	r.say("%s: %v", r.Path, err)
	return notRun(err)
}

// bounded is the command's environment and line within the bounds, said
// where the environment's own are left as they are.
func (r slotRun) bounded(cmd slots.Command) ([]string, []string) {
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
	return env, args
}

// The wrapper's waits.
const (
	// askTime is how long a first ask is waited for where the pod has not
	// heard the mode is on, or the dispatcher has not answered since a
	// first ask last had none: once, and then the command runs as it is
	// (where on was heard, without a slot). A healthy answer takes
	// milliseconds.
	askTime = 500 * time.Millisecond
	// unreachableTime is how long a first ask is waited for, and asked
	// again, where the pod last heard the mode is on, and the dispatcher
	// has answered since a first ask last had no answer: once in a
	// dispatcher's silence, in each pod.
	unreachableTime = 30 * time.Second
	// silentTime is how long, after a first ask had no answer, the pod's
	// wrappers do not ask: a command runs as if it had asked and had no
	// answer, at once.
	silentTime = 30 * time.Second
	// offTime is how long mode off, heard, is taken as the mode without
	// asking: the owner's change of it is heard within that.
	offTime = time.Minute
	// heardEvery is how often, at most, an answer of the same mode is
	// written to the pod's mode file.
	heardEvery = 10 * time.Second
	// requestTime is how long an ask is waited for once the dispatcher
	// has answered once: a slow answer is not a failure.
	requestTime = time.Minute
	// outageTime is how long a command with its place in the line waits
	// through the dispatcher's silence before it runs without a slot.
	outageTime = 10 * time.Minute
	// spacing is how far apart, by their places, commands that waited
	// through an outage run without a slot: one at a time.
	spacing = time.Minute
	// leaveTime bounds the give of a waiter stopped before its command
	// ran.
	leaveTime = 2 * time.Second
	// giveTime bounds the calls the wrapper's helper makes once the
	// command has ended (a give, a run without a slot): nothing waits for
	// them.
	giveTime = 5 * time.Second
	// recordGiveTime bounds the give of a lease of mode record, which
	// costs nothing if it lapses: the helper lingers less after its
	// command.
	recordGiveTime = 2 * time.Second
)

// run runs the command and returns its exit code (or ends this process
// by the signal that killed the command).
//
// Only in mode on does the wrapper stand between the command and its
// caller: it waits for a slot, applies the bounds, runs the command
// under its guard, renews the lease, and on the command's end has a
// helper give the slot back and ends at once, as the command did. In
// every other case the command replaces the wrapper (exec), as it is:
// mode record (after one short ask; a helper beside it renews the lease
// and gives it back), mode off, no slots, no answer, a dispatcher that
// is not there.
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
	switch r.getenv("AGENT_BUILD_SLOTS") {
	case "", "off", "0":
		return r.exec(r.Env, r.Args)
	}
	pod := r.pod()
	known := pod.Mode
	if r.Client == nil {
		if known == slots.ModeOn {
			r.say("no dispatcher's client here (%s): %s runs without a slot", r.NoClient, cmd.What)
		}
		return r.exec(r.Env, r.Args)
	}
	ask := slots.Ask{What: cmd.What, Session: r.getenv("DISPATCHER_SESSION"), Node: r.getenv("AGENT_NODE")}
	if ask.Session == "" {
		ask.Session = r.getenv("CLAUDE_CODE_SESSION_ID")
	}
	var t taken
	now := time.Now()
	ago, quiet := pod.quiet(now)
	switch {
	case quiet:
		// A first ask had no answer a moment ago: not asked again yet, as
		// if it had been and had none.
		t = taken{mode: known, why: fmt.Sprintf("the dispatcher did not answer %s ago (asked again %s after)",
			ago.Round(time.Second), silentTime)}
	case known == slots.ModeOff && now.Sub(pod.Heard) >= 0 && now.Sub(pod.Heard) < offTime:
		// Mode off, heard a moment ago: not asked.
		return r.exec(r.Env, r.Args)
	default:
		waitCtx, stop := context.WithCancel(ctx)
		if sigs := watched(r.Ignored, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP); len(sigs) > 0 {
			waitCtx, stop = signal.NotifyContext(ctx, sigs...)
		}
		t = r.take(waitCtx, ask, pod)
		interrupted := waitCtx.Err() != nil
		stop()
		if interrupted {
			ans := t.ans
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
	}
	ans := t.ans
	switch {
	case ans.State == slots.Held && ans.Mode == slots.ModeRecord:
		// Counted, and nothing else: the command is this process from
		// here, unbounded; the helper beside it renews the lease and
		// gives it back when it ends.
		r.detach(slotHelper{Kind: watchRecord, Parent: os.Getpid(), Lease: ans.ID, EveryMS: ans.AgainMS})
		return r.exec(holding(r.Env, ans.ID), r.Args)
	case ans.State == slots.Held:
		env, args := r.bounded(cmd)
		return r.hold(ans, ask, env, args)
	case t.mode != slots.ModeOn:
		// Mode off, no slots kept, or no answer where the pod has not
		// heard the mode is on: as if the wrapper were not here.
		return r.exec(r.Env, r.Args)
	default:
		r.say("%s: %s runs without a slot", t.why, cmd.What)
		env, args := r.bounded(cmd)
		r.detach(slotHelper{Kind: watchUnslotted, Parent: os.Getpid(), Started: time.Now(),
			Unslotted: &slots.Unslotted{What: cmd.What, Why: t.why, Session: ask.Session, Node: ask.Node}})
		return r.exec(unslotted(env), args)
	}
}

// hold runs the command in its slot (mode on), the lease renewed while it
// runs; at its end a helper gives the slot back, and this process ends
// at once as the command did, whatever the dispatcher does.
func (r slotRun) hold(ans slots.Answer, ask slots.Ask, env, args []string) int {
	renewing, stop := context.WithCancel(context.Background())
	go r.renew(renewing, ans, ask)
	before, watched := r.oomKills()
	code, sig := r.child(holding(env, ans.ID), args)
	stop()
	if watched && (sig != 0 || code != 0) {
		if after, ok := r.oomKills(); ok && after > before {
			// Its own kill by signal 9 (or 137, as a shell says it): said
			// so. Any other failure while the kernel killed in the pod (a
			// package manager or task runner says its child's kill with a
			// code of its own, but oom_kill counts every process of the
			// pod): said as a possibility, the supervisor's message naming
			// which.
			cause := memwatch.ReadMemory(r.Cgroup).Cause()
			advice := "narrow it to the affected projects, bound it, or leave the whole-repository check to CI"
			if sig == syscall.SIGKILL || code == 128+int(syscall.SIGKILL) {
				r.say("%s was killed for memory: %s; oom_kill %d to %d. Do not run it again as it was: %s", ask.What, cause, before, after, advice)
			} else {
				r.say("%s failed while the kernel killed a process of this pod for memory: %s; oom_kill %d to %d; the pod's supervisor says which. "+
					"If it was one of this command's, do not run it again as it was: %s", ask.What, cause, before, after, advice)
			}
		}
	}
	r.detach(slotHelper{Kind: watchGive, Lease: ans.ID, Exit: &code})
	if sig != 0 {
		dieBy(sig)
	}
	return code
}

// oomKills is the container's count of processes killed for memory, and
// whether it was read.
func (r slotRun) oomKills() (int64, bool) {
	if r.Cgroup == "" {
		return 0, false
	}
	e, err := memwatch.ReadEvents(r.Cgroup)
	return e.Kill, err == nil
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

// down: the dispatcher is not there at all (nothing listens, no such
// host), which is an answer at once, not a slow one.
func down(err error) bool {
	var dns *net.DNSError
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) ||
		(errors.As(err, &dns) && dns.IsNotFound)
}

// timedOut: an ask had no answer in its time (a hung dispatcher, a
// black-holed network), unlike one refused or answered with an error.
func timedOut(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// taken is what came of asking for a slot: the answer, why no slot was
// given where it was asked (empty: none is kept, or said already), and
// the mode as last heard (the dispatcher's answer, else the pod's last).
type taken struct {
	ans  slots.Answer
	why  string
	mode string
}

// take asks for a slot until one is given, the dispatcher refuses, or it
// cannot be waited for; known is the mode the pod last heard.
//
// A first ask that fails runs the command at once, but where the pod last
// heard the mode is on: there it is asked again, slow answers, errors and
// busy refusals waited through, for BUILD_SLOT_UNREACHABLE, but a
// dispatcher that is not there at all (a refused connection) is not
// waited for. Elsewhere it is asked once, for BUILD_SLOT_ASK. Once the
// dispatcher has answered with a place in the line, its silence (errors,
// timeouts, too many requests) is waited through: the command keeps its
// place, asking again less often, and runs without a slot only after
// BUILD_SLOT_OUTAGE without an answer, then by its place in the line, a
// minute apart.
func (r slotRun) take(ctx context.Context, ask slots.Ask, pod podMode) taken {
	known := pod.Mode
	first := r.duration("BUILD_SLOT_ASK", askTime)
	if known == slots.ModeOn && pod.Silent.IsZero() {
		first = r.duration("BUILD_SLOT_UNREACHABLE", unreachableTime)
	}
	outage := r.duration("BUILD_SLOT_OUTAGE", outageTime)
	space := r.duration("BUILD_SLOT_SPACING", spacing)
	request := requestTime
	if r.Request > 0 {
		request = r.Request
	}
	mode := known
	asked := time.Now()
	var heard, said, saidSilent time.Time
	var last slots.Answer
	id := ""
	fails := 0
	release := time.Duration(-1)
	for {
		wait := request
		if heard.IsZero() {
			wait = max(first-time.Since(asked), time.Millisecond)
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
			return taken{ans: last, mode: mode}
		case err == nil:
			if slots.ValidMode(ans.Mode) {
				mode = ans.Mode
			}
			r.remember(ans.Mode)
			if ans.State == slots.Held {
				if id != "" && ans.Mode != slots.ModeRecord {
					r.say("%s took a slot after %s", ask.What, time.Since(asked).Round(time.Second))
				}
				return taken{ans: ans, mode: mode}
			}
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
					"it keeps its place", ask.What, ans.Slots, resumed, ans.Ahead, holders(ans.Holding), time.Duration(ans.KeepMS)*time.Millisecond)
			case time.Since(said) >= time.Minute:
				said = time.Now()
				r.say("%s still waits, %s so far (%d ahead of it; %s)", ask.What, time.Since(asked).Round(time.Second), ans.Ahead, holders(ans.Holding))
			}
			r.sleep(ctx, jitter(time.Duration(ans.AgainMS)*time.Millisecond))
			continue
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound && id != "":
			// Its place lapsed, or the slots were turned off: ask anew.
			id = ""
			continue
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
			// No slots kept here, or now: as if there were none.
			r.remember(slots.ModeOff)
			return taken{mode: slots.ModeOff}
		case heard.IsZero() && (mode != slots.ModeOn || down(err)):
			// A first ask that failed: at once, without a slot; one with
			// no answer in its time, not asked again for a while.
			if timedOut(err) {
				r.silence()
			}
			return taken{why: fmt.Sprintf("the dispatcher did not answer (%v)", err), mode: mode}
		case errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests:
			// Too many asks at once: it answers, and is asked again later.
			if heard.IsZero() {
				heard = time.Now()
			}
		case errors.As(err, &refused) && refused.Status < 500:
			return taken{ans: slots.Answer{ID: id}, why: "the dispatcher gives no slot (" + err.Error() + ")", mode: mode}
		}
		fails++
		if heard.IsZero() {
			if time.Since(asked) >= first {
				r.silence()
				return taken{why: fmt.Sprintf("the dispatcher did not answer for %s (%v)", first, err), mode: mode}
			}
			r.sleep(ctx, min(slotBackoff(fails), max(first-time.Since(asked), 0)+time.Millisecond))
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
				return taken{ans: slots.Answer{ID: id}, why: fmt.Sprintf("the dispatcher has not answered for %s", silent.Round(time.Second)), mode: mode}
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

func holders(ls []slots.Lease) string {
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

// renew keeps a lease (mode on) until ctx ends, which its command's end
// does, a renewal in flight with it; a lease lost, the slots turned off,
// or a hold past the longest hold, is said once. A renewal that fails is
// tried again at the next turn: the dispatcher keeps a lease through its
// own outage.
func (r slotRun) renew(ctx context.Context, ans slots.Answer, ask slots.Ask) {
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
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rctx, done := context.WithTimeout(ctx, request)
		var got slots.Answer
		err := r.Client.Do(rctx, http.MethodPost, "/v1/slots", nil, slots.Ask{ID: ans.ID}, &got)
		done()
		if ctx.Err() != nil {
			return
		}
		var refused *api.Refused
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			if strings.Contains(err.Error(), slots.OffWords) {
				r.remember(slots.ModeOff)
				r.say("the build slots were turned off (mode off): %s goes on, as every command now does", ask.What)
			} else {
				r.say("%s lost its slot (its lease lapsed): it goes on without one", ask.What)
			}
			return
		}
		if err == nil && got.Overheld && !overheld && got.Mode != slots.ModeRecord {
			overheld = true
			r.say("%s has held its slot past the longest hold (%s): it keeps it while it runs; this is recorded and shown",
				ask.What, time.Duration(got.MaxHoldMS)*time.Millisecond)
		}
	}
}

// give gives a waiter's lease back as it is stopped, within leaveTime.
func (r slotRun) give(id string, g slots.Giving) {
	if err := giveBack(r.Client, id, g, leaveTime); err != nil {
		r.say("the slot was not given back (%v): it lapses by itself", err)
	}
}

func giveBack(c *api.Client, id string, g slots.Giving, within time.Duration) error {
	ctx, done := context.WithTimeout(context.Background(), within)
	defer done()
	return c.Do(ctx, http.MethodPost, "/v1/slots/"+url.PathEscape(id)+"/give", nil, api.GiveRequest(g), nil)
}

// The wrapper's helper: a process of the same program, started with
// watchEnv in its environment, that makes the calls to the dispatcher a
// command's end calls for, so that nothing waits for them. It holds none
// of the caller's files (its stdin, stdout and stderr are /dev/null), and
// stays in the command's process group (a registered command's helper is
// part of it). It ignores the signals a terminal or a harness sends the
// group: it ends when its work is done.
const watchEnv = "BUILD_SLOT_WATCH"

// The helper's kinds.
const (
	// watchRecord renews a lease given in mode record while the command
	// (its parent, the wrapper's process exec'ed) runs, and gives it back
	// when it ends.
	watchRecord = "record"
	// watchGive gives a slot back at once (mode on, its command ended).
	watchGive = "give"
	// watchUnslotted says, when the command (its parent) ends, that it ran
	// without a slot and for how long.
	watchUnslotted = "unslotted"
)

// watchPoll is how often the helper looks whether its parent ended.
const watchPoll = 200 * time.Millisecond

type slotHelper struct {
	Kind string `json:"kind"`
	// Parent is the process whose end the helper waits for.
	Parent    int              `json:"parent,omitempty"`
	Lease     string           `json:"lease,omitempty"`
	EveryMS   int64            `json:"every_ms,omitempty"`
	Exit      *int             `json:"exit,omitempty"`
	Started   time.Time        `json:"started,omitzero"`
	Unslotted *slots.Unslotted `json:"unslotted,omitempty"`
}

// detach starts the helper, and does not wait for it.
func (r slotRun) detach(w slotHelper) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	b, err := json.Marshal(w)
	if err != nil {
		return
	}
	c := exec.Command(self)
	c.Args = []string{"build-slot-watch"}
	c.Env = append(slices.Clone(r.Env), watchEnv+"="+string(b))
	if c.Start() == nil {
		c.Process.Release()
	}
}

// slotHelperMain is the helper's process.
func slotHelperMain() int {
	var w slotHelper
	err := json.Unmarshal([]byte(os.Getenv(watchEnv)), &w)
	os.Unsetenv(watchEnv)
	if err != nil {
		return 2
	}
	signal.Ignore(syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGPIPE)
	c, err := client()
	if err != nil {
		return 0
	}
	c.HTTP = &http.Client{}
	ended := make(chan struct{})
	go func() {
		for w.Parent > 0 && os.Getppid() == w.Parent {
			time.Sleep(watchPoll)
		}
		close(ended)
	}()
	switch w.Kind {
	case watchGive:
		_ = giveBack(c, w.Lease, slots.Giving{Exit: w.Exit}, giveTime)
	case watchUnslotted:
		<-ended
		if w.Unslotted != nil {
			u := *w.Unslotted
			u.RanMS = time.Since(w.Started).Milliseconds()
			ctx, done := context.WithTimeout(context.Background(), giveTime)
			_ = c.Do(ctx, http.MethodPost, "/v1/slots/unslotted", nil, u, nil)
			done()
		}
	case watchRecord:
		if helperRenew(c, w, ended) {
			_ = giveBack(c, w.Lease, slots.Giving{}, recordGiveTime)
		}
	}
	return 0
}

// helperRenew renews a lease until ended is closed, a renewal in flight
// with it, and says whether the lease is still there to give back.
func helperRenew(c *api.Client, w slotHelper, ended <-chan struct{}) bool {
	every := time.Duration(w.EveryMS) * time.Millisecond
	if every <= 0 {
		every = 15 * time.Second
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		<-ended
		stop()
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ended:
			return true
		case <-t.C:
		}
		rctx, done := context.WithTimeout(ctx, requestTime)
		err := c.Do(rctx, http.MethodPost, "/v1/slots", nil, slots.Ask{ID: w.Lease}, nil)
		done()
		var refused *api.Refused
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			// Lapsed, or the slots turned off: nothing to renew or give.
			<-ended
			return false
		}
	}
}

// The guard: the wrapper runs a heavy command in its slot (mode on)
// through a second process of its own program (os.Executable) with these
// in its environment, which starts the command and ends it, and all it
// started, if the wrapper is killed (SIGKILL, which cannot be passed on),
// and gives back its slot.
const (
	guardPath = "BUILD_SLOT_GUARD"
	guardAs   = "BUILD_SLOT_GUARD_AS"
	// guardIgnored is the mask of the signals the wrapper's caller left
	// ignored, which the guard ignores, and its command with it.
	guardIgnored = "BUILD_SLOT_GUARD_IGNORED"
	// guardDeath is the guard's parent-death signal: one the wrapper
	// never passes on. The kernel sends it when the wrapper's thread that
	// started the guard ends, which, the wrapper killed, may be before
	// its other threads are gone and the guard's parent changes: a
	// SIGTERM so sent was taken for one passed on, and the command alone
	// ended, what it left in the background running on.
	guardDeath = syscall.SIGUSR2
	// guardGrace is how long the command is given to end after SIGTERM
	// before it, and everything under it, is killed.
	guardGrace = 10 * time.Second
)

// child runs the command to its end, the signals the wrapper is sent
// passed on, and returns its exit code, and the signal that killed it if
// one did. It runs under the guard, which the kernel tells if the wrapper
// dies (on Linux; elsewhere it is run as it is).
func (r slotRun) child(env, args []string) (int, syscall.Signal) {
	c := exec.Command(r.Path)
	c.Args = append([]string{r.As}, args...)
	c.Env = env
	death := syscall.SIGTERM
	if self, err := os.Executable(); err == nil && guarded {
		death = guardDeath
		c = exec.Command(self)
		c.Args = append([]string{"build-slot-guard"}, args...)
		c.Env = append(env, guardPath+"="+r.Path, guardAs+"="+r.As)
		if m := signalMask(r.Ignored); m != 0 {
			c.Env = append(c.Env, guardIgnored+"="+strconv.FormatUint(m, 16))
		}
	}
	// The parent-death signal is sent when the thread that started the
	// process ends: this one is kept until the process has ended.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c.SysProcAttr = deathSignal(death)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	if w := watched(r.Ignored, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT); len(w) > 0 {
		signal.Notify(sigs, w...)
		defer signal.Stop(sigs)
	}
	if err := c.Start(); err != nil {
		r.say("%s: %v", r.Path, err)
		return notRun(err), 0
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
	return exitStatus(err, func(e error) { r.say("%s: %v", r.Path, e) })
}

func terminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// exitStatus is a command's exit code from its Wait, and the signal that
// killed it (128 and its signal for the code).
func exitStatus(err error, say func(error)) (int, syscall.Signal) {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), ws.Signal()
		}
		return ee.ExitCode(), 0
	}
	if err != nil {
		say(err)
		return 127, 0
	}
	return 0, 0
}

// dieBy ends this process by sig, as its command ended, so that its
// caller sees the command killed by that signal, not an exit code (a
// shell stops a script at a ^C so, and says a crash). No core of its own
// is dumped. Where it cannot be so ended, it exits 128 and the signal.
func dieBy(sig syscall.Signal) {
	signal.Reset(sig)
	runtime.LockOSThread()
	_ = syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{})
	defaultSignal(sig)
	raise(sig)
	time.Sleep(100 * time.Millisecond)
	os.Exit(128 + int(sig))
}

// slotGuard is the guard's process: it runs the command, passes on the
// signals the wrapper passes it, and ends as the command did (its code,
// or its signal); when the wrapper is gone (the kernel's parent-death
// signal, or its parent changed), it ends the command and every process
// under it (SIGTERM, then SIGKILL after guardGrace) and gives the slot
// back. It is the processes' subreaper, so that what the command started
// and left is still found under it.
func slotGuard() int {
	path, as := os.Getenv(guardPath), os.Getenv(guardAs)
	mask, _ := strconv.ParseUint(os.Getenv(guardIgnored), 16, 64)
	os.Unsetenv(guardPath)
	os.Unsetenv(guardAs)
	os.Unsetenv(guardIgnored)
	runtime.LockOSThread()
	death := make(chan os.Signal, 1)
	signal.Notify(death, guardDeath)
	parent := os.Getppid()
	subreaper()
	ignored := callerIgnored(mask | ignoredAtStart)
	if len(ignored) > 0 {
		signal.Ignore(ignored...)
	}
	sigs := make(chan os.Signal, 4)
	if w := watched(ignored, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT); len(w) > 0 {
		signal.Notify(sigs, w...)
	}
	// A write to a closed stderr (the harness that read it went with the
	// wrapper) is an error, not this process's end; caught, not ignored,
	// so that the command has SIGPIPE as it would (ignored, where the
	// caller left it so).
	if !slices.Contains(ignored, os.Signal(syscall.SIGPIPE)) {
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	}
	c := exec.Command(path)
	c.Args = append([]string{as}, os.Args[1:]...)
	c.Env = os.Environ()
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	c.SysProcAttr = deathSignal(syscall.SIGKILL)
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
				dieBy(ws.Signal())
			}
			return ws.ExitStatus()
		case <-death:
			return orphaned(exited)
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
			_ = giveBack(c, lease, slots.Giving{Why: "its wrapper was killed: the command was ended with it"}, giveTime)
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
