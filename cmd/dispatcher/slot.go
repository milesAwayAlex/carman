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
	"os/exec"
	"os/signal"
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
                                          that holds a slot is part of it. With no answer from the dispatcher for
                                          BUILD_SLOT_UNREACHABLE (30s) it runs without a slot, and says so
dispatcher slots [--recent N]             the node's build slots: who holds them and who waits, for what and how long;
                                          --recent: the last N grants with their waits, lapses and runs without a slot
                                          (the owner and the log's readers)`

// slotConfig is the dispatcher's build slots by its environment:
// DISPATCHER_BUILD_SLOTS (how many per node; none: no slots kept),
// DISPATCHER_BUILD_SLOT_LEASE and DISPATCHER_BUILD_SLOT_MAX_HOLD.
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
	if c.Lease > 0 && c.Lease < 3*time.Second {
		return c, fmt.Errorf("DISPATCHER_BUILD_SLOT_LEASE %s is too short to be renewed in", c.Lease)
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
		c.HTTP = &http.Client{Timeout: 10 * time.Second}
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
	// Poll, if set, is how long a waiter waits between asks (tests).
	Poll time.Duration
}

func (r slotRun) getenv(k string) string {
	for i := len(r.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(r.Env[i], k+"="); ok {
			return v
		}
	}
	return ""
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

func (r slotRun) exec(env, args []string) int {
	err := r.Exec(r.Path, append([]string{r.As}, args...), env)
	r.say("%s: %v", r.Path, err)
	return 127
}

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
	env, args := cmd.Bounded(r.Env, r.Args, heap)
	switch r.getenv("AGENT_BUILD_SLOTS") {
	case "", "off", "0":
		return r.exec(unslotted(env), args)
	}
	if r.Client == nil {
		r.say("no dispatcher's client here (%s): %s runs without a slot", r.NoClient, cmd.What)
		return r.exec(unslotted(env), args)
	}
	unreachable := 30 * time.Second
	if v := r.getenv("BUILD_SLOT_UNREACHABLE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			unreachable = d
		}
	}
	ask := slots.Ask{What: cmd.What, Session: r.getenv("DISPATCHER_SESSION"), Node: r.getenv("AGENT_NODE")}
	if ask.Session == "" {
		ask.Session = r.getenv("CLAUDE_CODE_SESSION_ID")
	}
	waitCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	ans, why, record := r.take(waitCtx, ask, unreachable)
	interrupted := waitCtx.Err() != nil
	stop()
	if interrupted {
		if ans.ID != "" {
			r.give(ans.ID, nil)
		}
		r.say("stopped while waiting: %s did not run", cmd.What)
		return 130
	}
	if ans.State != slots.Held {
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
	r.give(ans.ID, &code)
	return code
}

// take asks for a slot until one is given, the dispatcher refuses, or it
// has not answered for unreachable. It returns the answer, and if no slot
// was given why, and whether the dispatcher should be told afterwards.
func (r slotRun) take(ctx context.Context, ask slots.Ask, unreachable time.Duration) (slots.Answer, string, bool) {
	var failing time.Time
	var said time.Time
	asked := time.Now()
	id := ""
	for {
		var ans slots.Answer
		a := ask
		a.ID = id
		err := r.Client.Do(ctx, http.MethodPost, "/v1/slots", nil, a, &ans)
		var refused *api.Refused
		switch {
		case ctx.Err() != nil:
			if err == nil && ans.ID != "" {
				// Given, or placed, as it was stopped: given back by run.
				id = ans.ID
			}
			return slots.Answer{ID: id}, "", false
		case err == nil && ans.State == slots.Held:
			if id != "" {
				r.say("%s took a slot after %s", ask.What, time.Since(asked).Round(time.Second))
			}
			return ans, "", false
		case err == nil:
			failing, id = time.Time{}, ans.ID
			if time.Since(said) >= time.Minute {
				said = time.Now()
				r.say("%s waits for one of the node's %d slots (%d ahead of it; %s)", ask.What, ans.Slots, ans.Ahead, holding(ans.Holding))
			}
			r.sleep(ctx, time.Duration(ans.AgainMS)*time.Millisecond)
			continue
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound && id != "":
			// Its place lapsed (this process was stopped a while): ask anew.
			id = ""
			continue
		case errors.As(err, &refused) && refused.Status < 500:
			return slots.Answer{}, "the dispatcher gives no slot (" + err.Error() + ")", false
		}
		if failing.IsZero() {
			failing = time.Now()
		}
		if time.Since(failing) >= unreachable {
			return slots.Answer{ID: id}, fmt.Sprintf("the dispatcher did not answer for %s (%v)", unreachable, err), true
		}
		r.sleep(ctx, 2*time.Second)
	}
}

func (r slotRun) sleep(ctx context.Context, d time.Duration) {
	if r.Poll > 0 {
		d = r.Poll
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

// renew keeps a lease until keep is closed; a lease lost is said once.
func (r slotRun) renew(ans slots.Answer, ask slots.Ask, keep <-chan struct{}) {
	every := time.Duration(ans.AgainMS) * time.Millisecond
	if every <= 0 {
		every = 15 * time.Second
	}
	if r.Poll > 0 {
		every = r.Poll
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-keep:
			return
		case <-t.C:
		}
		ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
		err := r.Client.Do(ctx, http.MethodPost, "/v1/slots", nil, slots.Ask{ID: ans.ID}, nil)
		done()
		var refused *api.Refused
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			r.say("%s lost its slot (it lapsed, or was held past the longest hold): it goes on without one", ask.What)
			return
		}
	}
}

func (r slotRun) give(id string, exit *int) {
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := r.Client.Do(ctx, http.MethodPost, "/v1/slots/"+url.PathEscape(id)+"/give", nil, api.GiveRequest{Exit: exit}, nil); err != nil {
		r.say("the slot was not given back (%v): it lapses by itself within a minute", err)
	}
}

func (r slotRun) unslotted(u slots.Unslotted) {
	ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = r.Client.Do(ctx, http.MethodPost, "/v1/slots/unslotted", nil, u, nil)
}

// child runs the command to its end, the signals the wrapper is sent
// passed on, and returns its exit code. With a lease, it and its own
// commands are told it holds a slot (BUILD_SLOT, BUILD_SLOT_PID).
func (r slotRun) child(env, args []string, lease string) int {
	c := exec.Command(r.Path)
	c.Args = append([]string{r.As}, args...)
	c.Env = env
	if lease != "" {
		c.Env = append(c.Env, "BUILD_SLOT="+lease, "BUILD_SLOT_PID="+strconv.Itoa(os.Getpid()))
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	if err := c.Start(); err != nil {
		r.say("%s: %v", r.Path, err)
		return 127
	}
	// A terminal sends ^C to the whole group, the command too: it is not
	// sent again.
	tty := false
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		tty = true
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case s := <-sigs:
				if s == syscall.SIGINT && tty {
					continue
				}
				_ = c.Process.Signal(s)
			}
		}
	}()
	err := c.Wait()
	close(done)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	if err != nil {
		r.say("%s: %v", r.Path, err)
		return 127
	}
	return 0
}

// slotsCmd shows the node's build slots.
func slotsCmd(ctx context.Context, c *api.Client, _ []string, flags map[string][]string, out io.Writer) error {
	var v slots.View
	if err := c.Do(ctx, http.MethodGet, "/v1/slots", nil, nil, &v); err != nil {
		return err
	}
	printSlots(out, v)
	if n := one(flags, "recent", ""); n != "" {
		if _, err := strconv.Atoi(n); err != nil {
			return fmt.Errorf("--recent is a count: %q", n)
		}
		for _, typ := range []string{slots.TypeTaken, slots.TypeLapsed, slots.TypeUnslotted} {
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
					line += ", waited " + (time.Duration(d.WaitedMS) * time.Millisecond).Round(time.Second).String()
				case slots.TypeLapsed:
					line += ", " + d.State + ": " + d.Why
				case slots.TypeUnslotted:
					line += ", ran " + (time.Duration(d.RanMS) * time.Millisecond).Round(time.Second).String() + ": " + d.Why
				}
				fmt.Fprintln(out, line)
			}
		}
	}
	return nil
}

func printSlots(out io.Writer, v slots.View) {
	n, waiting := v.Count()
	fmt.Fprintf(out, "build slots: %d on each node; %d held, %d waiting (a lease lapses %s unrenewed", v.Slots, n, waiting,
		(time.Duration(v.LeaseMS) * time.Millisecond).String())
	if v.MaxHoldMS > 0 {
		fmt.Fprintf(out, ", the longest hold %s", time.Duration(v.MaxHoldMS)*time.Millisecond)
	}
	fmt.Fprintln(out, ")")
	for _, l := range v.Leases {
		since := l.Asked
		if l.State == slots.Held {
			since = l.Taken
		}
		node := ""
		if l.Node != "" {
			node = " on " + l.Node
		}
		fmt.Fprintf(out, "  %-7s %s%s, for %s\n", l.State, leaseWho(l), node, v.Now.Sub(since).Round(time.Second))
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
