// Package supervisor is the first process of a lifecycle session's pod
// (ADR 0099): it runs the harness a turn at a time on the
// session's volume, waits out the grace with nothing for the session and
// then ends the pod, holds the pod while registered commands run, runs
// those commands (dispatcher run --detach), and is asked by the harness's Stop
// hook whether the turn may end (the suspension gate).
//
// Every wake is a message to the session: a message, a timer (a timed
// message), a child task ending (the dispatcher's message), a registered
// command exiting (the supervisor's message to the session itself). The
// supervisor takes them as the session's idle listener, and gives those
// that come within about thirty seconds of each other to one turn.
package supervisor

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// Config is what a session's pod is given (the runner's Job).
type Config struct {
	Session string
	// Dir is where the session's volume is mounted (/session).
	Dir string
	// Grace is how long the pod stays, idle with nothing for the session,
	// before it ends.
	Grace time.Duration
	// Lifecycle is the wake's: start, wake or compact.
	Lifecycle string
	// Message is the message the wake was started for, if one was.
	Message string
	// Input is what a compaction's turn is given, Key the try of the
	// compaction it was started for.
	Input string
	Key   string
	// Profile is the frozen profile, as the Job carried it; the
	// dispatcher's reply at the pod's start is what is used.
	Profile runner.Profile
	// Socket is where registered commands and the gate are asked for.
	Socket string
	// Budget is what one turn may spend, in dollars (the harness's
	// --max-budget-usd); empty for no limit.
	Budget string
	// Gather is how long after the first of them messages are given to
	// one turn together (30 s when zero), Quiet how long a pause in them
	// ends the gathering sooner (3 s when zero).
	Gather, Quiet time.Duration
	// SettleWithin is how long a pod that ends of itself waits for the
	// reports it queued (ReportRetry and a minute when zero).
	SettleWithin time.Duration
	// Pod is the pod's name, for what it says.
	Pod string
}

// Dispatcher is what the supervisor asks of the dispatcher, as the
// session's pod.
type Dispatcher interface {
	Report(ctx context.Context, r runner.Report) (runner.PodReply, error)
	Present(ctx context.Context, state string) error
	Take(ctx context.Context, how string, ids []string, wait time.Duration) (message.Taken, error)
	Answer(ctx context.Context, id, body string, failed bool) error
	// Tell sends a message to the session itself, which wakes it.
	Tell(ctx context.Context, body string) error
}

// Harness runs the harness.
type Harness interface {
	// Setup sets the pod up for it (agent_setup) and says what it set up.
	Setup(ctx context.Context) (SetUp, error)
	// Turn runs one turn to its end.
	Turn(ctx context.Context, t Turn) (TurnResult, error)
}

// SetUp is what a pod's set-up says: the harness's version, the flags its
// runs take, its MCP servers' names, and what it could not put in place,
// which the agent goes on without: plugins (or their marketplaces) not
// installed, and settings files of the harness's that did not load.
type SetUp struct {
	Version string
	Flags   []string
	MCP     []string
	Missing []string
}

// Turn is one run of the harness.
type Turn struct {
	Session string
	// Resume: the conversation is there; else it begins under Session.
	Resume bool
	Prompt string
	Model  string
	Effort string
	Budget string
	Flags  []string
	Cwd    string
	// Name is the session's name for messages (its task).
	Name string
	// Started is told the harness's process id once it runs.
	Started func(pid int)
	// Harness is the kind of harness the session is on (ADR 0148): the
	// first harness where empty.
	Harness harness.Kind
	// Of a session on Codex (decision 8): Conversation is the id of the
	// conversation the turn resumes, empty for its first; Learned is told
	// the id Codex names, as soon as it does; Mode is the permission mode
	// the turn runs in (harness.SessionMode).
	Conversation string
	Learned      func(id string)
	Mode         string
}

// RoutineHarness runs a scheduled routine as the first turn of its task's
// session (ADR 0103): as every scheduled run of the
// routine runs (run-routine, cmem routine: the agent's ladder of models,
// its limits, its record of use), in the session's conversation.
type RoutineHarness interface {
	Routine(ctx context.Context, t Turn, routine string) (TurnResult, error)
}

// TurnResult is what a turn ended with.
type TurnResult struct {
	Result string
	Failed bool
	// Denials are the tools its permission mode refused, by name.
	Denials []string
	// Of a turn that failed, where the harness said how by a code (Codex;
	// ADR 0148, decision 8): Cut, an error of the model's API; Limited,
	// refused for the plan's usage limit, which resets at Resets (zero
	// where not said).
	Cut     bool
	Limited bool
	Resets  time.Time
}

// Supervisor runs a session's pod.
type Supervisor struct {
	Config
	D       Dispatcher
	Harness Harness
	Log     io.Writer
	Now     func() time.Time

	cmds       *commands
	gate       gate
	mu         sync.Mutex
	harness    int // the harness's pid while a turn runs
	reply      runner.PodReply
	lastLaunch runner.Profile // used only by the serial loop opening harnesses
	flags      []string
	// childrenShown: the task's children are shown at the pod's first turn.
	childrenShown bool
	// handedOver: the session handed its task over in this turn; the pod
	// ends when the turn does.
	handedOver bool
	// yielded: the pod ended idle when asked, for the owner's attach to
	// a full pool (ADR 0118), and why.
	yielded string
	// resumed is what the first turn is told of how the session was
	// resumed (for a follow-up); resumedTold that a turn was given it,
	// and the turn's report says so.
	resumed     string
	resumedTold bool
	// waited is what the next turn is told of how long the session's
	// start waited (for room, or a place), with whatever that turn runs
	// for; waitedTold that a turn was.
	waited     string
	waitedTold bool
	// leftOut is what the next turn is told of the dependency directories
	// a cold copy left out of the volume it was restored from; leftOutTold
	// that the turn being given was told, to be marked once it has run.
	leftOut     string
	leftOutTold bool
	// firstWait is how long the pod's first idle wait lasts at least: a
	// pod woken for a person waits for him longer than its grace.
	firstWait time.Duration

	// Reports go to the dispatcher in order, from a queue of their own,
	// so that nothing waits on a slow dispatcher: not the socket's
	// answers, not a command's exit.
	reportsOnce sync.Once
	reports     chan runner.Report
	pending     sync.WaitGroup

	// stop ends the pod's work when the dispatcher says the session has
	// ended (its task finished); ended says why. In a turn (inTurn) the
	// turn goes on to its end first (review M6, ADR 0099): the session
	// that finished its own task gives its answer; the runner ends a pod
	// that keeps it longer.
	stop   context.CancelFunc
	ended  string
	inTurn bool

	// attach is a person's terminal at the session (ADR
	// 0104), under mu.
	attach attachState

	// conversation is the id its harness chose for its conversation, as
	// kept or learned (Codex: ADR 0148, decision 8), under mu; mode the
	// permission mode a turn on Codex runs in.
	conversation string
	mode         string
}

// kind is the harness the session is on: its profile's, as the dispatcher
// replied at the pod's start, else as the Job carried it.
func (s *Supervisor) kind() harness.Kind {
	name := s.reply.Profile.HarnessName
	if name == "" {
		name = s.Profile.HarnessName
	}
	if name == string(harness.Codex) {
		return harness.Codex
	}
	return harness.Claude
}

// begun says whether the session's conversation has begun, and a turn
// resumes it: on Codex, whether the session's record (or this pod) knows
// the id Codex chose; on the first harness, whether its file is there
// (the session's own id is its conversation's).
func (s *Supervisor) begun() bool {
	if s.kind() == harness.Codex {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.conversation != ""
	}
	return s.Transcript() != ""
}

// endedWhy is why the dispatcher said the session ended, or "".
func (s *Supervisor) endedWhy() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// sessionEnded is told that the dispatcher says the session has ended:
// the pod's work ends (a turn that runs is ended too), and the pod.
func (s *Supervisor) sessionEnded(why string) {
	s.mu.Lock()
	first := s.ended == ""
	if first {
		s.ended = why
	}
	stop, inTurn := s.stop, s.inTurn
	s.mu.Unlock()
	if first && inTurn {
		s.logf("the dispatcher says the session has ended (%s): the pod ends after this turn", why)
	} else if first {
		s.logf("the dispatcher says the session has ended (%s): the pod ends", why)
	}
	if stop != nil && !inTurn {
		stop()
	}
}

// turnRuns marks a turn of the harness running, or ended; at its end, a
// session the dispatcher said has ended meanwhile ends the pod's work.
func (s *Supervisor) turnRuns(on bool) {
	s.mu.Lock()
	s.inTurn = on
	if !on {
		s.harness = 0
	}
	stop, ended := s.stop, s.ended != ""
	s.mu.Unlock()
	if !on && ended && stop != nil {
		stop()
	}
}

func (s *Supervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Supervisor) logf(format string, args ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, "supervisor %s: "+format+"\n", append([]any{s.now().UTC().Format("15:04:05")}, args...)...)
	}
}

func (s *Supervisor) gatherFor() time.Duration {
	if s.Gather > 0 {
		return s.Gather
	}
	return 30 * time.Second
}

func (s *Supervisor) quiet() time.Duration {
	if s.Quiet > 0 {
		return s.Quiet
	}
	return 3 * time.Second
}

func (s *Supervisor) grace() time.Duration {
	if s.Grace > 0 {
		return s.Grace
	}
	return 90 * time.Second
}

// ReportRetry is how long a session's pod tries again to give the
// dispatcher a report, an answer or a message while it does not answer (a
// restart, a rollout); a pod that ends of itself waits that long, and a
// minute, for what it queued (review M5). A refusal is not tried again.
const ReportRetry = 15 * time.Minute

// cutWithin is how long a pod being ended (SIGTERM) waits for its
// reports: what its 60 s grace leaves after the harness and the commands.
var cutWithin = 10 * time.Second

// settleWithin is how long a pod that ends of itself waits for its
// reports: past the client's tries.
func (s *Supervisor) settleWithin() time.Duration {
	if s.SettleWithin > 0 {
		return s.SettleWithin
	}
	return ReportRetry + time.Minute
}

// Transcript is where the harness keeps the session's conversation, if it
// has begun: DIR/projects/WORKDIR/ID.jsonl.
func (s *Supervisor) Transcript() string {
	found, _ := filepath.Glob(filepath.Join(s.Dir, "projects", "*", s.Session+".jsonl"))
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

// Run runs the pod's life: set-up, the wake's turn, turns for what comes
// within the grace, held while registered commands run, and the end. It
// returns when the pod is to end.
func (s *Supervisor) Run(ctx context.Context) error {
	outer := ctx
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s.mu.Lock()
	s.stop = stop
	s.mu.Unlock()
	for _, d := range []string{"projects", "work", "commands"} {
		if err := os.MkdirAll(filepath.Join(s.Dir, d), 0o750); err != nil {
			return err
		}
	}
	s.cmds = newCommands(filepath.Join(s.Dir, "commands"), s.exited)
	// What is reported is sent before the pod ends: as long as the
	// client tries when the pod ends of itself (its grace, or the
	// dispatcher saying the session ended); cutWithin when it is being
	// ended from outside.
	defer func() {
		within := s.settleWithin()
		if outer.Err() != nil {
			within = cutWithin
		}
		s.settle(within)
	}()
	if s.Socket != "" {
		stop, err := s.serve(s.Socket)
		if err != nil {
			return err
		}
		defer stop()
	}
	set, err := s.Harness.Setup(ctx)
	if err != nil {
		s.report(ctx, runner.Report{Kind: runner.KindFailed, Reason: "set-up: " + err.Error()})
		return err
	}
	flags := set.Flags
	// Set-up runs at the volume's root. Check where Codex will actually
	// start, using the frozen profile carried by the Job. The pod report
	// keeps only its first 20 missing items.
	if s.kind() == harness.Codex {
		if warning := harness.CodexProjectWarning(s.workDir(s.Profile.Cwd)); warning != "" {
			s.logf("%s", warning)
			set.Missing = append([]string{warning}, set.Missing...)
		}
	}
	// What set-up could not install is on the session's record and told
	// to whoever goes to it here (ADR 0118).
	s.keepMissing(set.Missing)
	// On Codex, whether its bypass came by its entry's release of its
	// tier (ADR 0148, decision 9), said beside the flag.
	released := ""
	if s.kind() == harness.Codex {
		released = harness.ReleasedTier(harness.Codex, s.Profile.AssignedTier(), harness.PodFromEnv(os.Getenv))
	}
	reply, err := s.D.Report(ctx, runner.Report{Session: s.Session, Kind: runner.KindPod, Lifecycle: s.Lifecycle,
		Harness: set.Version, Flags: flags, MCP: set.MCP, Missing: set.Missing, Message: s.Message, Key: s.Key, ReleasedTier: released})
	if err != nil {
		return fmt.Errorf("the dispatcher did not take the pod's start: %w", err)
	}
	s.reply = reply
	s.lastLaunch = reply.Profile
	s.flags = flags // the agent's current flags; the model and effort are the session's
	s.logf("session %s (task %s), %s, harness %s, model %s", s.Session, reply.Task.ID, s.Lifecycle, reply.Profile.Harness, reply.Profile.Model)
	// Its name in messages, which the pod's presence says before any
	// harness of it does: its task's id, or a conversation's name.
	os.Setenv("DISPATCHER_SESSION_NAME", reply.Task.SessionName())
	// A conversation's directory may be one it has not made yet (ADR 0118).
	if err := os.MkdirAll(s.cwd(), 0o750); err != nil {
		s.logf("its working directory %s could not be made: %v", s.cwd(), err)
	}
	if reply.Ended != "" {
		s.end(ctx, "the session has ended: "+reply.Ended)
		return nil
	}
	if s.kind() == harness.Codex {
		// A session on Codex (ADR 0148, decision 8): the mode its turns run
		// in, from its entry's (decision 9), and its conversation's id, as
		// kept, or found again where a pod before ended before keeping it.
		mode, err := harness.SessionMode(harness.Codex, reply.Profile.AssignedTier(), harness.PodFromEnv(os.Getenv))
		if err != nil {
			s.report(ctx, runner.Report{Kind: runner.KindFailed, Reason: err.Error()})
			s.end(ctx, "no turn on Codex in this pod: "+err.Error())
			return err
		}
		s.mode = mode
		s.mu.Lock()
		s.conversation = reply.HarnessConversation
		s.mu.Unlock()
		// A session's first pod has none to find: what is on the volume
		// is the sessions' before it, or their commands' (review M2).
		if reply.HarnessConversation == "" && !reply.First {
			s.recoverConversation(ctx)
		}
	}
	if s.Lifecycle == runner.Compact && reply.Skip != "" {
		s.end(ctx, "nothing to compact: "+reply.Skip)
		return nil
	}
	if s.Lifecycle == runner.Compact && s.kind() == harness.Codex {
		// No turn on Codex compacts: its app-server does (slice B3b).
		return s.compactCodex(ctx)
	}

	if s.Lifecycle == runner.Compact {
		// A pod only to compact: that one turn, and the pod ends.
		input := s.Input
		if input == "" {
			input = "/compact"
		}
		_, err := s.turn(ctx, input, nil)
		s.end(ctx, "compacted")
		return err
	}

	// The task's hand-overs, each a file on the volume, kept with it.
	if err := writeHandovers(s.Dir, reply.Task); err != nil {
		s.logf("the task's hand-overs were not written to the volume: %v", err)
	}
	if reply.Resumed != nil {
		// Before the first turn: what an archive kept is put back.
		s.resumed = s.resumedWords(ctx, reply.Resumed)
		s.logf("the session was resumed for a follow-up by %s, its storage from %s", reply.Resumed.By, reply.Resumed.From)
	}
	s.waited = reply.Waited
	s.leftOut = leftOutWords(s.Dir)
	s.keepNote(strings.TrimSpace(s.resumed+"\n"+s.leftOut), s.waited)
	_ = s.D.Present(ctx, message.Idle)
	var ids []string
	if s.Message != "" {
		ids = []string{s.Message}
	}
	first := !s.begun()
	if s.Lifecycle == runner.Attach {
		// Woken for a person: no turn runs for it (what waits for the
		// session is a turn as in any pod, which he is let in after), not
		// even a first one where nothing of its conversation was kept (a
		// forgotten session's): he starts it again. The pod waits for him
		// a while, longer than its grace.
		s.firstWait = attachWait
	} else if first && reply.Task.Routine != "" && !records.Finished(reply.Task.State) {
		// A schedule's routine: its run is the session's first turn, and
		// its end finishes the task, which ends the session (said in the
		// reply to that report, waited for here). What comes for the
		// session meanwhile waits for the turns after it. Once the task
		// has finished (a run that failed before its conversation began),
		// a message is a turn of its own: the routine runs only on its
		// schedule.
		if err := s.routine(ctx, reply.Task.Routine); err != nil {
			s.end(ctx, "the routine did not run: "+err.Error())
			return err
		}
		s.settle(time.Minute)
	} else {
		msgs, err := s.collect(ctx, "start", ids, 0)
		if err != nil {
			s.logf("the messages waiting could not be taken: %v", err)
		}
		// Not for the waited note alone: it goes with the next turn that runs.
		if first || len(msgs.Messages) > 0 || s.resumed != "" {
			prompt := s.prompt(first, msgs)
			answer := append([]string(nil), reply.Answer...)
			if _, err := s.turn(ctx, prompt, append(answer, answerable(msgs, s.Session)...)); err != nil {
				if why := s.endedWhy(); why != "" {
					s.end(ctx, "the session has ended: "+why)
					return nil
				}
				s.end(ctx, "the harness failed: "+err.Error())
				return err
			}
		}
	}
	for {
		if err := s.idle(ctx); err != nil {
			why := "ended from outside"
			if e := s.endedWhy(); e != "" {
				why = "the session has ended: " + e
			}
			s.end(ctx, why)
			return nil
		}
		if s.handedOverHere() {
			s.end(ctx, "it handed its task over")
			return nil
		}
		// Nothing came within the grace and nothing runs: the session goes
		// hot. A message that came as the grace ended is taken first; once
		// the session says it has ended, what comes starts another pod,
		// which waits for this one's volume. A person who asked to go in
		// just now goes first.
		if !s.closingNow() {
			continue
		}
		late, err := s.D.Take(ctx, "wake", nil, 0)
		if err == nil && len(late.Messages) > 0 {
			s.reopen()
		}
		if err != nil || len(late.Messages) == 0 {
			_ = s.D.Present(ctx, message.Ended)
			why := "nothing for it within the grace"
			s.mu.Lock()
			if s.yielded != "" {
				why = s.yielded
			}
			s.mu.Unlock()
			s.report(ctx, runner.Report{Kind: runner.KindHot, Reason: why, VolumeBytes: s.volumeBytes(ctx)})
			s.logf("the pod ends; the session is hot")
			return nil
		}
		_ = s.D.Present(ctx, message.Idle)
		if _, err := s.turn(ctx, s.prompt(!s.begun(), late), answerable(late, s.Session)); err != nil {
			if why := s.endedWhy(); why != "" {
				s.end(ctx, "the session has ended: "+why)
				return nil
			}
			s.end(ctx, "the harness failed: "+err.Error())
			return err
		}
	}
}

// idle waits out the grace, taking turns for what comes, held while
// registered commands run. It returns nil when the grace has passed with
// nothing for the session, an error when the pod is to end otherwise.
func (s *Supervisor) idle(ctx context.Context) error {
	deadline := s.now().Add(max(s.grace(), s.firstWait))
	s.firstWait = 0
	held := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.handedOverHere() {
			return nil // what comes now is for the session that took over
		}
		if s.attachWanted() {
			// A person goes in: not suspended while he is there; the
			// grace counts again from his leaving.
			opened, err := s.attend(ctx)
			if err != nil {
				return err
			}
			s.mu.Lock()
			left := s.attach.leftAt
			s.mu.Unlock()
			if !opened {
				// Not opened: the grace from now, for him to be told why.
				left = s.now()
			}
			deadline, held = left.Add(s.grace()), false
			if s.cmds.running() == 0 {
				s.report(ctx, runner.Report{Kind: runner.KindIdle})
			}
			continue
		}
		wait := 30 * time.Second
		if s.cmds.running() > 0 {
			if !held {
				held = true
				s.report(ctx, runner.Report{Kind: runner.KindHeld})
			}
		} else {
			if held {
				// The last command ended: the grace starts again from here.
				held = false
				deadline = s.now().Add(s.grace())
				s.report(ctx, runner.Report{Kind: runner.KindIdle})
			}
			left := deadline.Sub(s.now())
			if left <= 0 {
				return nil
			}
			wait = min(wait, left)
		}
		// A person asking to go in is looked for between short waits, not
		// by ending a wait under way: a message the dispatcher has just
		// handed over would be lost with it.
		if _, ok := s.Harness.(Interactive); ok {
			wait = min(wait, attachPoll)
		}
		msgs, err := s.collect(ctx, "wake", nil, wait)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.logf("waiting for messages: %v", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
			continue
		}
		if len(msgs.Messages) == 0 {
			// Asked to end for the owner's attach elsewhere: only as idle
			// as at the grace's end, nobody coming in and nothing held.
			if msgs.Yield != "" && !held && s.cmds.running() == 0 && !s.attachWanted() {
				s.mu.Lock()
				s.yielded = msgs.Yield
				s.mu.Unlock()
				return nil
			}
			continue
		}
		held = false
		if _, err := s.turn(ctx, s.prompt(!s.begun(), msgs), answerable(msgs, s.Session)); err != nil {
			return err
		}
		deadline = s.now().Add(s.grace())
	}
}

// handedOverHere says the session handed its task over in a turn of this pod.
func (s *Supervisor) handedOverHere() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handedOver
}

// collect takes the messages waiting, waiting for one as long as wait, and
// once one is there, those that follow within the quiet, up to Gather
// after the first was sent.
func (s *Supervisor) collect(ctx context.Context, how string, ids []string, wait time.Duration) (message.Taken, error) {
	got, err := s.D.Take(ctx, how, ids, wait)
	if err != nil || len(got.Messages) == 0 {
		return got, err
	}
	first := got.Messages[0].Sent
	if first.IsZero() || first.After(s.now()) {
		first = s.now()
	}
	for {
		left := first.Add(s.gatherFor()).Sub(s.now())
		if left <= 0 {
			return got, nil
		}
		more, err := s.D.Take(ctx, how, nil, min(s.quiet(), left))
		if err != nil || len(more.Messages) == 0 {
			return got, nil
		}
		got.Messages = append(got.Messages, more.Messages...)
		got.Text = strings.TrimSpace(got.Text + "\n\n" + more.Text)
	}
}

// answerable are the messages a turn answers if the session does not:
// not its own to itself, and not answers.
func answerable(t message.Taken, session string) []string {
	var out []string
	for _, m := range t.Messages {
		if m.From == message.SessionAddress(session) || m.Answers != "" {
			continue
		}
		out = append(out, m.ID)
	}
	return out
}

// turn runs one turn of the harness and answers what it was given.
func (s *Supervisor) turn(ctx context.Context, prompt string, answer []string) (TurnResult, error) {
	p := s.launch(ctx)
	s.gate.starts()
	resume := s.begun()
	told, waited := s.resumedTold, s.waitedTold
	s.resumedTold, s.waitedTold = false, false
	s.report(ctx, runner.Report{Kind: runner.KindTurn, Messages: answer, Resume: resume, Resumed: told, Waited: waited})
	t := Turn{Session: s.Session, Resume: resume, Prompt: prompt, Model: p.Model, Effort: p.Effort,
		Budget: s.Budget, Flags: s.flags, Cwd: s.cwd(), Name: s.reply.Task.SessionName(),
		Started: func(pid int) { s.mu.Lock(); s.harness = pid; s.mu.Unlock() }}
	if k := s.kind(); k == harness.Codex {
		s.mu.Lock()
		t.Harness, t.Conversation, t.Mode = k, s.conversation, s.mode
		s.mu.Unlock()
		t.Learned = func(id string) { s.learnConversation(ctx, id, "named by Codex in its stream") }
	}
	leftOut := s.leftOutTold
	s.leftOutTold = false
	s.turnRuns(true)
	res, err := s.Harness.Turn(ctx, t)
	s.turnRuns(false)
	// What was left out of the volume is told once: marked when the turn
	// it was given to has run, and given again to the next one if not.
	if leftOut && err == nil {
		markLeftOutTold(s.Dir, s.logf)
	} else if leftOut {
		s.leftOut = leftOutWords(s.Dir)
	}
	actx := context.WithoutCancel(ctx)
	body, failed := strings.TrimSpace(res.Result), res.Failed
	if err != nil {
		s.logf("the turn did not run: %v", err)
		body, failed = "The session's turn did not finish: "+err.Error(), true
	} else if body == "" {
		body = message.TurnSaidNothing
	}
	// Cut by the pod's end (a drain, its deadline, deleted) while the
	// session goes on: failed, whatever the killed harness said, and taken
	// up again; the dispatcher keeps its own cut at a limit from Revive.
	going := s.endedWhy() == "" && s.Lifecycle != runner.Compact
	cut := going && ctx.Err() != nil
	if cut {
		failed = true
		body = "The session's pod was ended during the turn; the session goes on, and the dispatcher wakes it to continue. What the turn said before it was cut: " + body
	}
	// The messages given to the turn are answered even when the pod is
	// being ended: they are no longer waited on.
	for _, id := range answer {
		if err := s.D.Answer(actx, id, body, failed); err != nil {
			s.logf("message %s could not be answered: %v", id, err)
		}
	}
	// A turn that failed is on record as such: the dispatcher wakes the
	// session again a few times, then escalates its task. Not one ended
	// because the session ended, nor a compaction's.
	idle := runner.Report{Kind: runner.KindIdle, Denials: res.Denials}
	switch {
	case cut:
		idle.Failed, idle.Reason = true, "its pod was ended during the turn"
	case going && failed:
		idle.Failed, idle.Reason = true, body
		idle.Cut, idle.Limited, idle.Resets = res.Cut, res.Limited, res.Resets
	}
	s.report(actx, idle)
	if err != nil {
		return res, err
	}
	_ = s.D.Present(ctx, message.Idle)
	return res, nil
}

// routine runs a scheduled routine as the session's first turn and
// reports its end with the task's finish: done when the run finished, failed
// when it did not. A run cut by the pod's end is a turn that failed, which
// the dispatcher finishes failed (Revive). An error is a run that could not
// start.
func (s *Supervisor) routine(ctx context.Context, name string) error {
	rh, ok := s.Harness.(RoutineHarness)
	if !ok {
		return fmt.Errorf("this pod's harness runs no routine")
	}
	s.gate.starts()
	// A session that takes the task over goes on from the hand-over
	// (ADR 0102), and is told how long its start waited, if it did.
	var carry strings.Builder
	waited := s.waited != ""
	if waited {
		carry.WriteString(s.waited + "\n\n")
		s.waited = ""
	}
	if h, ok := handoverTo(s.reply.Task, s.Session); ok {
		carry.WriteString(handoverWords(s.reply.Task, h))
		carry.WriteString("Go on with the routine from this hand-over: do not do again what it says is done.\n")
	}
	s.report(ctx, runner.Report{Kind: runner.KindTurn, Routine: name, Waited: waited})
	p := s.reply.Profile
	s.logf("the routine %s runs, as the session's first turn", name)
	s.turnRuns(true)
	s.gate.starts()
	res, err := rh.Routine(ctx, Turn{Session: s.Session, Model: p.Model, Effort: p.Effort, Flags: s.flags, Prompt: carry.String(),
		Cwd: s.cwd(), Name: s.reply.Task.SessionName(), Harness: s.kind(),
		Started: func(pid int) { s.mu.Lock(); s.harness = pid; s.mu.Unlock() }}, name)
	s.turnRuns(false)
	actx := context.WithoutCancel(ctx)
	if s.kind() == harness.Codex {
		// On Codex, cmem routine marked the conversation its last attempt
		// began as the session's (ADR 0148, decision 8): learned here, as a
		// pod's recovery learns it, so that a later turn goes on in it.
		s.learnRoutineConversation(actx)
	}
	idle := runner.Report{Kind: runner.KindIdle}
	said := strings.TrimSpace(res.Result)
	switch {
	case err != nil:
		idle.Finish, idle.Result = records.Failed, "The routine "+name+" did not run: "+err.Error()
	case s.endedWhy() == "" && ctx.Err() != nil:
		idle.Failed, idle.Reason = true, "its pod was ended during the routine's run"
	case res.Failed:
		idle.Finish, idle.Result = records.Failed, "The routine "+name+" was not finished. "+said
	default:
		idle.Finish, idle.Result = records.Done, said
	}
	s.report(actx, idle)
	if err != nil {
		return err
	}
	_ = s.D.Present(ctx, message.Idle)
	return nil
}

// end ends the pod's part: whatever runs is ended, and the session is hot.
func (s *Supervisor) end(ctx context.Context, why string) {
	if s.cmds != nil {
		// Each is ended, and its end recorded and told, before the pod goes.
		s.cmds.stopAll()
		s.cmds.waitAll(15 * time.Second)
	}
	vol := s.volumeBytes(ctx)
	ctx = context.WithoutCancel(ctx)
	s.report(ctx, runner.Report{Kind: runner.KindHot, Reason: why, VolumeBytes: vol})
	_ = s.D.Present(ctx, message.Ended)
	s.logf("the pod ends (%s)", why)
}

// report queues a report for the dispatcher; settle waits for the queue.
func (s *Supervisor) report(_ context.Context, r runner.Report) {
	r.Session = s.Session
	s.reportsOnce.Do(func() {
		s.reports = make(chan runner.Report, 1024)
		go func() {
			for r := range s.reports {
				reply, err := s.D.Report(context.Background(), r)
				if err != nil {
					s.logf("the dispatcher did not take %s: %v", r.Kind, err)
				} else if reply.Ended != "" {
					s.sessionEnded(reply.Ended)
				}
				s.pending.Done()
			}
		}()
	})
	s.pending.Add(1)
	s.reports <- r
}

// settle waits, as long as within at most, for the reports queued.
func (s *Supervisor) settle(within time.Duration) {
	done := make(chan struct{})
	go func() { s.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(within):
		s.logf("reports still unsent after %s", within)
	}
}

// exited is told of a registered command that ended: on record, and a
// message to the session, which wakes it.
func (s *Supervisor) exited(c runner.Command, tail string) {
	ctx := context.Background()
	defer s.report(ctx, runner.Report{Kind: runner.KindExited, Command: &c})
	how := "exited with code " + fmt.Sprint(deref(c.Code))
	if c.Code == nil {
		how = "ended"
	} else if *c.Code == codeTimedOut {
		how = fmt.Sprintf("was ended at its timeout (%s)", c.Timeout)
	}
	took := ""
	if c.Exited != nil {
		took = " after " + c.Exited.Sub(c.Started).Round(time.Second).String()
	}
	body := fmt.Sprintf("Registered command %s (`%s`) %s%s. Its output is in %s", c.ID, c.Cmd, how, took, c.Log)
	if tail != "" {
		body += "; it ended with:\n\n" + tail
	}
	if err := s.D.Tell(ctx, body); err != nil {
		s.logf("the end of command %s could not be told to the session: %v", c.ID, err)
	}
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// prompt is what a turn is given: at the session's first, its task and how
// a session lives here; at a pod's first, the task's children; then the
// messages.
func (s *Supervisor) prompt(first bool, msgs message.Taken) string {
	var b strings.Builder
	t := s.reply.Task
	followUp := s.resumed != ""
	if s.resumed != "" {
		b.WriteString(s.resumed + "\n")
		s.resumed, s.resumedTold = "", true
	}
	if s.waited != "" {
		b.WriteString(s.waited + "\n\n")
		s.waited, s.waitedTold = "", true
	}
	if s.leftOut != "" {
		b.WriteString(s.leftOut + "\n\n")
		s.leftOut, s.leftOutTold = "", true
	}
	// A turn given here is headless: of the owner's conversation, every
	// one is told he is not there (ADR 0118).
	if t.Conversation() {
		fmt.Fprintf(&b, "%s\n\n", records.AwayWords(t.Name))
	}
	if first {
		h, handed := handoverTo(t, s.Session)
		switch {
		case followUp:
			// No conversation to resume: the task's record (its brief too,
			// as context), not the first turn's charge to do it and end it.
			fmt.Fprintf(&b, "Task %s, as its record has it:\n\n", t.ID)
		case t.Conversation():
			// The owner's conversation, woken before he has been in it: it
			// is told how it lives, and not charged to end its task (ADR
			// 0118).
			if handed {
				fmt.Fprintf(&b, "You are a session of agent %s, continuing task %s after the session before you handed it over.\n\n", os.Getenv("AGENT_NAME"), t.ID)
			}
			fmt.Fprintf(&b, "%s\n\n", records.ConversationWords(t))
		case handed && h.Why == records.ByMove:
			fmt.Fprintf(&b, "You are a session of agent %s, continuing task %s: the platform moved it to this session, on harness %s, from the session before, which could not hand it over.\n\n", os.Getenv("AGENT_NAME"), t.ID, s.kind())
		case handed:
			fmt.Fprintf(&b, "You are a session of agent %s, continuing task %s after the session before you handed it over.\n\n", os.Getenv("AGENT_NAME"), t.ID)
		default:
			fmt.Fprintf(&b, "You are a session of agent %s, given a task by the dispatcher (task %s).\n\n", os.Getenv("AGENT_NAME"), t.ID)
		}
		fmt.Fprintf(&b, "Task: %s\n", t.Title)
		if t.Done != "" {
			fmt.Fprintf(&b, "Done when: %s\n", t.Done)
		}
		switch {
		case t.AddedBy != "":
			// The owner's queue sent it, but an agent added it: the agent's
			// request on his behalf, not his word (ADR 0117).
			fmt.Fprintf(&b, "Given by: %s on behalf of owner (an item it added to the owner's queue%s)\n", t.AddedBy, prefixed(", from session ", t.AddedSession))
		case t.Creator != "":
			fmt.Fprintf(&b, "Given by: %s%s\n", t.Creator, prefixed(" on behalf of ", t.OnBehalf))
		}
		if w := askWords(t); w != "" && !followUp {
			fmt.Fprintf(&b, "Questions: %s\n", w)
		}
		// Whose words it traces to, as the dispatcher knows it, not as
		// the brief says (ADR 0127): its root first, as
		// recorded; unknown for a task made before it was.
		req := message.Unknown("its task was made before requests were recorded")
		if t.Request != nil {
			req = *t.Request
		}
		fmt.Fprintf(&b, "Request from: %s\n", req.Words(time.Now()))
		if t.Follows != "" {
			fmt.Fprintf(&b, "Follows: task %s, finished (dispatcher task show %s; a question about its work is a follow-up, a message to its session)\n", t.Follows, t.Follows)
		}
		if !t.Deadline.IsZero() && !(followUp && t.Deadline.Before(time.Now())) {
			fmt.Fprintf(&b, "Deadline: %s\n", t.Deadline.UTC().Format(time.RFC3339))
		}
		if t.Budget > 0 && !followUp {
			fmt.Fprintf(&b, "Budget: %d weighted tokens\n", t.Budget)
		}
		if followUp && t.Result != nil && t.Result.First != "" {
			fmt.Fprintf(&b, "Result: %s: %s\n", t.State, t.Result.First)
		}
		if t.Brief != "" {
			fmt.Fprintf(&b, "\n%s\n", t.Brief)
		}
		if handed && !followUp {
			fmt.Fprintf(&b, "\n%s", handoverWords(t, h))
			if w := madeWords(context.Background(), s.Dir, t, h); w != "" {
				fmt.Fprintf(&b, "\n%s", w)
				// A session's own hand-over lists its children; the
				// platform's does not know what they are to the task.
				if len(s.reply.Children) > 0 {
					b.WriteString("\nThe task's children, as the dispatcher has them now:\n")
					for _, c := range s.reply.Children {
						fmt.Fprintf(&b, "- %s (%s, agent %s): %s%s%s\n", c.ID, c.State, c.Agent, c.Title, prefixed(": ", c.First), prefixed(", settled ", c.Settled))
					}
				}
			}
			if w := historyWords(s.Dir, t, s.Session); w != "" {
				fmt.Fprintf(&b, "\n%s", w)
			}
		}
		if t.Decision && !followUp {
			fmt.Fprintf(&b, "\n%s\n", decisionNote(t))
		}
		if c := s.reply.Conversation; c != "" && !t.Conversation() && !followUp {
			// A child of the owner's conversation, at any depth.
			fmt.Fprintf(&b, "\n%s\n", records.ChildAwayWords(c))
		}
		if !followUp && !t.Conversation() {
			fmt.Fprintf(&b, "\n%s\n", lifeNote(s.grace(), t.ID))
		}
	} else if len(s.reply.Children) > 0 && !s.childrenShown {
		b.WriteString("Your task's children, as the dispatcher has them:\n")
		for _, c := range s.reply.Children {
			fmt.Fprintf(&b, "- %s (%s, agent %s): %s%s%s\n", c.ID, c.State, c.Agent, c.Title, prefixed(": ", c.First), prefixed(", settled ", c.Settled))
		}
		b.WriteString("\n")
	}
	s.childrenShown = true
	if msgs.Text != "" {
		b.WriteString(msgs.Text)
	}
	return strings.TrimSpace(b.String())
}

// cwd is the directory the session's harness runs in: its profile's
// (a conversation's --dir), else its volume's work directory; a directory
// under /session/work is under this pod's volume, wherever that is
// mounted.
func (s *Supervisor) cwd() string {
	return s.workDir(s.reply.Profile.Cwd)
}

func (s *Supervisor) workDir(c string) string {
	work := runner.Mount + "/work"
	switch {
	case c == "" || c == work:
		return filepath.Join(s.Dir, "work")
	case strings.HasPrefix(c, work+"/"):
		return filepath.Join(s.Dir, "work", strings.TrimPrefix(c, work+"/"))
	}
	return c
}

// handoverTo is the hand-over a session took its task over with, if any.
func handoverTo(t runner.Task, session string) (records.Handover, bool) {
	for i := len(t.Handovers) - 1; i >= 0; i-- {
		if t.Handovers[i].To == session {
			return t.Handovers[i], true
		}
	}
	return records.Handover{}, false
}

// handoverWords is how a session is given the hand-over it starts with.
func handoverWords(t runner.Task, h records.Handover) string {
	var b strings.Builder
	if h.Why == records.ByMove {
		fmt.Fprintf(&b, "You take this task over from session %s, which the platform moved it from; you are session %d of it. The hand-over is the platform's, made at the word of %s at %s:\n\n%s\n\n",
			h.From, slices.Index(t.Sessions, h.To)+1, h.By, h.At.UTC().Format(time.RFC3339), strings.TrimSpace(h.Text))
	} else {
		fmt.Fprintf(&b, "You take this task over from session %s, which handed it over (%s); you are session %d of it. Its hand-over, written by %s at %s:\n\n%s\n\n",
			h.From, h.Why, slices.Index(t.Sessions, h.To)+1, h.By, h.At.UTC().Format(time.RFC3339), strings.TrimSpace(h.Text))
	}
	if h.Tier != "" {
		fmt.Fprintf(&b, "The hand-over selected tier %s (harness %s, model %s at hand-over).", h.Tier, cmp.Or(h.Harness, string(harness.Claude)), h.Model)
		if h.Before != "" && h.Before != cmp.Or(h.Harness, string(harness.Claude)) {
			fmt.Fprintf(&b, " The session before ran on harness %s: its conversation is not continued here, and what it knew is what the hand-over says and what its files hold.", h.Before)
		}
		b.WriteString("\n")
	}
	if h.Volume != "" {
		b.WriteString("Its volume is yours: /session/work is as it left it, and its conversation is on it (where, below).\n")
	} else if h.FromCopy != "" {
		b.WriteString("Its volume had gone to the store; yours is restored from that copy: /session/work is as it left it, and its conversation is on it (where, below).\n")
	} else {
		b.WriteString("Its volume did not pass to you (it was in the store, or being copied there, when you started): what it left in its working directory is in its own storage; ask the owner if you need it.\n")
	}
	return b.String()
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// lifeNote is how a session lives here, as it is told at its first turn:
// how it works with its task, and how its pod lives.
// askWords tell a session of a task another session made whom it asks
// (ADR 0138): that session, not the owner; "" for a task the
// owner made, his conversation, or one no session made.
func askWords(t records.Task) string {
	const rest = "; a message to the owner from here goes to it (dispatcher send owner, notify-owner), and it decides what goes to the owner"
	switch {
	case t.Conversation():
		return ""
	case t.Parent != "":
		return "ask the session of your parent task " + t.Parent + ", which made this task" + rest
	case strings.HasPrefix(t.Creator, "agent/") && t.CreatorSession != "":
		return "ask session/" + t.CreatorSession + " (" + t.Creator + "), which made this task (or the session that took its task over)" + rest
	}
	return ""
}

func lifeNote(grace time.Duration, task string) string {
	return "How to work with your task: the dispatcher keeps it, and only what you tell it there counts. " +
		"Say where you are as you go: `dispatcher task progress " + task + " 'LINE'` (one line, shown to the owner). " +
		"When you wait on something outside, `dispatcher task state " + task + " waiting 'ON WHAT'`, and `open` again when you go on. " +
		"Work that another session should do is a child task: `dispatcher task create 'TITLE' --done 'HOW IT IS KNOWN DONE' --brief 'WHAT'`; " +
		"its end wakes you, and each child is settled before your task finishes: `dispatcher task settle ID collect|cancel|hand`. " +
		"`dispatcher task show " + task + "` shows your task and its children. " +
		"You must end your task one way or the other: when it is done, `dispatcher task finish " + task + " done 'FIRST LINE OF THE RESULT'` " +
		"(`--report FILE` and `--link URL` for more), or `failed` with why; if you cannot go on without the owner, " +
		"`dispatcher task state " + task + " escalated 'WHY'`. A task left open is shown to the owner as stalled.\n\n" +
		"How this session lives: it runs in a pod of its own, which ends " + grace.String() + " after a turn ends with nothing more for it. " +
		"It is then resumed, with this conversation, in a new pod when something wakes it: a message, a timed message " +
		"(`dispatcher send --at TIME` to yourself), a child task ending, or a registered command exiting. " +
		"Keep your work in /session/work, the working directory, which is kept between pods; the home and /tmp are not. " +
		"Nothing may run past the end of a turn unless it is registered: `dispatcher run --detach --timeout 30m -- COMMAND` runs it " +
		"beside the session (its output in /session/commands/N.log), holds the pod while it runs, and its exit wakes you with its code. " +
		"A turn that ends with background shells, subagents still working or other processes running is not let end: you are told what " +
		"runs, and if you end the turn again with them running they are ended. " +
		"At its second compaction, or when its task's budget is spent or its deadline passed, the platform asks the session for a hand-over " +
		"(`dispatcher task handover`), and the task goes on in a new session that starts with it.\n\n" +
		"Limits, and what happens at them, so that no work comes back half-done: a budget or a deadline is warned of before it is reached, with how much is left: " +
		"plan to finish within it, or ask for more early: `dispatcher task ask " + task + " --budget N|--deadline T|--children N 'WHAT IS DONE, WHAT IS LEFT, WHY'` " +
		"(it goes to your parent task's session, or the owner for a top-level task; a budget is the whole new budget). " +
		"At the limit you are given one wrap-up turn: commit and push, then hand over with your status (what is done, what is left, what more it needs and why), which is what the giver reads; " +
		"only a turn that goes on past that is stopped. A task has a limited number of children; past it, do the rest yourself or ask for more the same way. " +
		"A child of yours that reaches its own limit is told to you, not the owner, and you may give it more from your own: `dispatcher task extend CHILD --budget N|--deadline T|--children N`. " +
		"If you cannot make a decision even after gathering the data, you may start one child on the strongest model to make it, handing it what you gathered: " +
		"`dispatcher task create 'DECIDE: THE QUESTION' --decide --brief-file FILE` (the question, the options, the data, what you weighed); " +
		"it decides, or escalates to the owner if the decision is his. When the platform has no room to start a session or a wake, it waits (it does not fail), and you are told how long."
}

// decisionNote is a decision child's own note at its first turn: decide,
// or escalate to the owner.
func decisionNote(t runner.Task) string {
	return "You run on the strongest model to make a decision that the session of task " + t.Parent + " could not make after gathering data; " +
		"what it gathered is the brief above. Decide: weigh the options against the data, gather more only where the decision turns on it, " +
		"and finish the task with the decision as the result's first line and your reasons in the report: " +
		"`dispatcher task finish " + t.ID + " done 'THE DECISION' --report FILE`. Its end wakes the parent's session, which goes on with it. " +
		"If the decision is the owner's to make (it turns on his preferences, money, or a risk he has not accepted, or the data cannot settle it), escalate it to him: " +
		"`dispatcher task state " + t.ID + " escalated 'THE QUESTION, THE OPTIONS, WHAT YOU RECOMMEND AND WHY'`. He is told, and so is the parent's session; " +
		"his answer comes to you as a message, and you finish the task with it."
}

// launch also covers a new harness in a pod kept for a command or a
// terminal across a deploy. A failed lookup cannot lose a message we
// already took. Keep the most recent good reply for that start.
func (s *Supervisor) launch(ctx context.Context) runner.Profile {
	p := s.lastLaunch
	if p.HarnessName == "" {
		p = s.reply.Profile
	}
	if !p.Start().Follows() {
		return p
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := s.D.Report(lookup, runner.Report{Session: s.Session, Kind: runner.KindLaunch})
	if err != nil {
		s.logf("keeping last settings for %s: %v", p.AssignedTier(), err)
		return p
	}
	next := reply.Profile
	if next.Start().Harness != p.Start().Harness || next.AssignedTier() != p.AssignedTier() || next.Model == "" {
		s.logf("keeping last settings for %s: dispatcher did not return the same tier and harness", p.AssignedTier())
		return p
	}
	s.lastLaunch = next
	return next
}
