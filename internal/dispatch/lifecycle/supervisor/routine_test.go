package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// routineHarness runs a routine as run-routine would: the session's
// conversation begun under its id, and what the run ended with.
type routineHarness struct {
	*fakeHarness
	routines []Turn
	names    []string
	fail     bool
}

func (h *routineHarness) Routine(_ context.Context, t Turn, name string) (TurnResult, error) {
	h.mu.Lock()
	h.routines = append(h.routines, t)
	h.names = append(h.names, name)
	h.mu.Unlock()
	p := filepath.Join(h.dir, "projects", "-session-work", t.Session+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte(fmt.Sprintf("{\"routine\":%q}\n", name)), 0o640)
	if h.fail {
		return TurnResult{Result: "Not finished: 2 write(s) were refused and not made.", Failed: true}, nil
	}
	return TurnResult{Result: "## Consolidation report\n\nMerged two entries; nothing for the owner."}, nil
}

func routineSupervisor(t *testing.T) (*Supervisor, *fakeD, *routineHarness) {
	s, d, h := newSupervisor(t, runner.Start)
	rh := &routineHarness{fakeHarness: h}
	s.Harness = rh
	d.reply.Task = runner.Task{ID: "tr-dreamer-2026-12-06t10-17-00z-consolidate", Title: "the routine consolidate", Routine: "consolidate",
		Scheduled: "dreamer@2026-12-06T10:17:00Z", Creator: "owner", Agent: "dreamer"}
	return s, d, rh
}

// R2, R6: a schedule's routine is its session's first turn, run as the
// routine's scheduled runs are (not a turn of the task's prompt), and its
// end finishes the task: the session then ends, and the pod with it.
func TestR2_RoutineIsTheSessionsFirstTurnAndFinishesItsTask(t *testing.T) {
	s, d, h := routineSupervisor(t)
	d.send(message.Message{ID: "m-early", From: "owner", Body: "are you there?"})
	wait(t, run(t, s), 5*time.Second)
	if len(h.routines) != 1 || h.names[0] != "consolidate" || h.routines[0].Session != sid || h.routines[0].Name != d.reply.Task.ID ||
		h.routines[0].Model != "claude-opus-5-5" || !strings.HasSuffix(h.routines[0].Cwd, "work") {
		t.Fatalf("routines = %+v %v", h.routines, h.names)
	}
	if turns := h.all(); len(turns) != 0 {
		t.Errorf("turns = %+v; a routine's session runs no turn of its own before its routine", turns)
	}
	var finish runner.Report
	for _, r := range d.reports {
		if r.Kind == runner.KindTurn && r.Routine != "consolidate" {
			t.Errorf("the turn was reported as %+v; want it to name its routine", r)
		}
		if r.Finish != "" {
			finish = r
		}
	}
	if finish.Kind != runner.KindIdle || finish.Finish != "done" || !strings.Contains(finish.Result, "Merged two entries") || finish.Failed {
		t.Errorf("the routine's end was reported as %+v; want idle, finish done, with its report", finish)
	}
	if got := strings.Join(d.kinds(), ","); !strings.HasPrefix(got, "pod,turn,idle") || !strings.HasSuffix(got, "hot") {
		t.Errorf("reports %s; want pod, turn, idle, then hot", got)
	}
	// The message that came meanwhile is not taken by a session that ended:
	// it waits (a follow-up, for the dispatcher to route).
	if len(d.answers) != 0 || len(d.queue) != 1 {
		t.Errorf("answers %v, queue %v; the early message waits", d.answers, d.queue)
	}
}

// A routine's run that did not finish finishes its task failed, saying why.
func TestR2_RoutineThatFailsFinishesItsTaskFailed(t *testing.T) {
	s, d, h := routineSupervisor(t)
	h.fail = true
	wait(t, run(t, s), 5*time.Second)
	var finish runner.Report
	for _, r := range d.reports {
		if r.Finish != "" {
			finish = r
		}
	}
	if finish.Finish != "failed" || !strings.Contains(finish.Result, "was not finished") || !strings.Contains(finish.Result, "refused") {
		t.Errorf("finish = %+v; want failed, with why", finish)
	}
}

// Once its conversation is there (a follow-up, or a wake after the
// routine), the session's turns are ordinary turns: the routine is not run
// again.
func TestR6_RoutineSessionResumedRunsNoRoutineAgain(t *testing.T) {
	s, d, h := routineSupervisor(t)
	s.Lifecycle = runner.Woken
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	d.send(message.Message{ID: "m1", From: "owner", Body: "why did you retire that entry?"})
	wait(t, run(t, s), 5*time.Second)
	if len(h.routines) != 0 {
		t.Errorf("the routine ran again: %v", h.names)
	}
	turns := h.all()
	if len(turns) != 1 || !turns[0].Resume || !strings.Contains(turns[0].Prompt, "why did you retire") {
		t.Fatalf("turns = %+v; want one turn resumed with the message", turns)
	}
	if len(d.answers) != 1 {
		t.Errorf("answers %v", d.answers)
	}
}

// A routine that failed before its conversation began leaves no
// transcript: a message to its session then is a turn of its own, and
// the routine is not run again off its schedule.
func TestR6_RoutineFailedBeforeItsConversationRunsNoRoutineForAMessage(t *testing.T) {
	s, d, h := routineSupervisor(t)
	s.Lifecycle = runner.Woken
	d.reply.Task.State = "failed"
	d.send(message.Message{ID: "m1", From: "owner", Body: "what went wrong last night?"})
	wait(t, run(t, s), 5*time.Second)
	if len(h.routines) != 0 {
		t.Errorf("the routine ran again for a message: %v", h.names)
	}
	turns := h.all()
	if len(turns) != 1 || turns[0].Resume || !strings.Contains(turns[0].Prompt, "what went wrong") {
		t.Fatalf("turns = %+v; want one turn, begun, with the message", turns)
	}
	if len(d.answers) != 1 {
		t.Errorf("answers %v", d.answers)
	}
}

// A session that takes a routine's task over after a hand-over (ADR 0102)
// runs the routine, given the hand-over to go on from.
func TestR2_RoutineTakenOverGoesOnFromTheHandover(t *testing.T) {
	s, d, h := routineSupervisor(t)
	d.reply.Task.Sessions = []string{"s-before", sid}
	d.reply.Task.Handovers = []records.Handover{{From: "s-before", To: sid, Why: "its budget was spent", By: "s-before",
		At: time.Date(2026, 12, 6, 10, 40, 0, 0, time.UTC), Text: "Done: merged half the duplicates. Left: the rest."}}
	wait(t, run(t, s), 5*time.Second)
	if len(h.routines) != 1 || !strings.Contains(h.routines[0].Prompt, "merged half the duplicates") ||
		!strings.Contains(h.routines[0].Prompt, "do not do again") {
		t.Fatalf("routines = %+v; want the routine run with the hand-over", h.routines)
	}
}

// The pod's harness runs a routine with run-routine, told the session and
// where to leave the report, with no wake's message (which would have it
// resume that instead); what the report says is the run's result.
func TestR2_ExecRunsTheRoutineInTheSession(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(bin, "run-routine"), []byte(`#!/bin/sh
echo "run-routine: $1"
env | grep -E '^(CMEM_ROUTINE_SESSION|DISPATCHER_SESSION|DISPATCHER_SESSION_NAME|TASK_MESSAGE)=' | sort > "$CMEM_ROUTINE_REPORT.env"
[ -z "$CMEM_ROUTINE_CARRY_FILE" ] || cp "$CMEM_ROUTINE_CARRY_FILE" "$CMEM_ROUTINE_REPORT.carry"
printf '%s\n' "Report of $1" > "$CMEM_ROUTINE_REPORT"
[ "$1" != broken ] || exit 3
`), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\n"), 0o644)
	t.Setenv("TASK_MESSAGE", "m-wake")
	var out strings.Builder
	e := &Exec{AgentEnv: agentEnv, Dir: dir, Out: &out}
	res, err := e.Routine(context.Background(), Turn{Session: sid, Name: "tr-x-consolidate", Cwd: dir}, "consolidate")
	if err != nil || res.Failed || res.Result != "Report of consolidate" {
		t.Fatalf("Routine = %+v, %v", res, err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, "routine-report.md.env"))
	want := "CMEM_ROUTINE_SESSION=" + sid + "\nDISPATCHER_SESSION=" + sid + "\nDISPATCHER_SESSION_NAME=tr-x-consolidate\n"
	if string(env) != want {
		t.Errorf("the routine's environment:\n%s\nwant:\n%s", env, want)
	}
	if log, _ := os.ReadFile(filepath.Join(dir, "routine.log")); !strings.Contains(string(log), "run-routine: consolidate") || !strings.Contains(out.String(), "run-routine: consolidate") {
		t.Errorf("the run's output is not in routine.log and the pod's log: %q / %q", log, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "routine-report.md.carry")); err == nil {
		t.Error("a first session's run was given something to go on from")
	}
	if _, err := e.Routine(context.Background(), Turn{Session: sid, Name: "tr-x-consolidate", Cwd: dir, Prompt: "Its hand-over: half done."}, "consolidate"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "routine-report.md.carry")); string(b) != "Its hand-over: half done." {
		t.Errorf("the run was given %q to go on from", b)
	}
	res, err = e.Routine(context.Background(), Turn{Session: sid, Name: "tr-x-broken", Cwd: dir}, "broken")
	if err != nil || !res.Failed || !strings.HasPrefix(res.Result, "Report of broken") {
		t.Errorf("a run that exits 3 = %+v, %v; want failed, with its report", res, err)
	}
}

// A pod whose agent's limits cannot be read runs no turn: the harness's
// defaults are not a restricted agent's (the dreamer's) limits.
func TestR6_ExecRunsNoHarnessWithoutTheAgentsFlags(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.332 (Claude Code)'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho 'no limits here' >&2\nexit 1\n"), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\nagent_setup() { :; }\n"), 0o644)
	var out strings.Builder
	e := &Exec{AgentEnv: agentEnv, Dir: t.TempDir(), Out: &out}
	if set, err := e.Setup(context.Background()); err == nil || !strings.Contains(err.Error(), "limits") {
		t.Errorf("Setup = flags %v, %v; want refused without the agent's flags", set.Flags, err)
	}
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho \"--permission-mode dontAsk --tools 'Bash,Read'\"\n"), 0o755)
	if set, err := e.Setup(context.Background()); err != nil || set.Version != "2.1.332" || strings.Join(set.Flags, "|") != "--permission-mode|dontAsk|--tools|Bash,Read" {
		t.Errorf("Setup = %q %v, %v", set.Version, set.Flags, err)
	}
}

// lockedBuilder is a strings.Builder safe for writers at once.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// R6 (ADR 0118): Exec's set-up says which plugins, and marketplaces,
// agent_setup said it could not install, and its words still go to the
// pod's log.
func TestR6_ExecSaysWhatSetUpCouldNotInstall(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.332 (Claude Code)'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho \"--permission-mode dontAsk\"\n"), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\nagent_setup() {\n"+
		"  echo 'agent: the plugin marketplace example/plugins could not be added' >&2\n"+
		"  echo 'agent: plugin good@example'\n"+
		"  echo 'agent: the plugin tracker@example could not be installed; the agent goes on without it' >&2\n"+
		"  echo 'agent: something else' >&2\n}\n"), 0o644)
	// Set-up's stdout and stderr are copied to Out from two goroutines.
	var out lockedBuilder
	e := &Exec{AgentEnv: agentEnv, Dir: t.TempDir(), Out: &out}
	set, err := e.Setup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"marketplace example/plugins", "tracker@example"}; !slices.Equal(set.Missing, want) {
		t.Errorf("missing %q, want %q", set.Missing, want)
	}
	if !strings.Contains(out.String(), "tracker@example could not be installed") || !strings.Contains(out.String(), "plugin good@example") {
		t.Errorf("the log has:\n%s", out.String())
	}
}

// M8, R6 (ADR 0148, decision 10, slice C5): a session on Codex has on
// its record, beside the plugins set-up could not install, the parts of
// each plugin its start goes without, as Codex's home's set-up said them;
// a session on the first harness, which has them all, has not.
func TestM8_ExecOnCodexSaysWhatPluginPartsItGoesWithout(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.323 (Claude Code)'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\necho 'codex-cli 0.177.4'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho \"--permission-mode bypassPermissions\"\n"), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\nagent_setup() {\n"+
		"  echo 'agent: plugin trial@market'\n"+
		"  echo 'agent: the plugin absent@market could not be installed; the agent goes on without it' >&2\n"+
		"  echo 'agent: the plugins'\"'\"' skills for Codex: trial:note'\n"+
		"  echo 'agent: on Codex, the plugin trial@market goes without its hooks, commands (ADR 0148, decision 10)' >&2\n}\n"), 0o644)
	codex := &Exec{AgentEnv: agentEnv, Dir: t.TempDir(), Kind: harness.Codex}
	set, err := codex.Setup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"absent@market", "trial@market's hooks, commands (not on Codex)"}; !slices.Equal(set.Missing, want) {
		t.Errorf("on Codex, missing %q, want %q", set.Missing, want)
	}
	claude := &Exec{AgentEnv: agentEnv, Dir: t.TempDir()}
	set, err = claude.Setup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"absent@market"}; !slices.Equal(set.Missing, want) {
		t.Errorf("on the first harness, missing %q, want %q", set.Missing, want)
	}
}

// R2 (ADR 0045), R10: a settings file of the harness's that agent_setup
// said did not load is on what set-up could not put in place, so that the
// pod's record says its session runs without its hooks: no message
// between its tool calls, shown idle while its turn runs (2026-12-15).
func TestR2_ExecSaysTheHarnessSettingsDidNotLoad(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.323 (Claude Code)'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho \"--permission-mode auto\"\n"), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\nagent_setup() {\n"+
		"  echo \"agent: the harness's settings did not load, so it runs without their hooks and permission rules: /home/agent/.claude/settings.json › autoUpdatesChannel: Invalid value\" >&2\n"+
		"  echo 'agent: the plugin tracker@example could not be installed; the agent goes on without it' >&2\n}\n"), 0o644)
	var out lockedBuilder
	e := &Exec{AgentEnv: agentEnv, Dir: t.TempDir(), Out: &out}
	set, err := e.Setup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"the harness's settings, /home/agent/.claude/settings.json › autoUpdatesChannel: Invalid value (it runs without their hooks)", "tracker@example"}
	if !slices.Equal(set.Missing, want) {
		t.Errorf("missing %q, want %q", set.Missing, want)
	}
}

// R6 (ADR 0118, review C6): with no log, set-up's output is discarded.
func TestR6_ExecSetupWithNoLog(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.332 (Claude Code)'\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "cmem"), []byte("#!/bin/sh\necho \"--permission-mode dontAsk\"\n"), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\nagent_setup() {\n  echo 'agent: plugin good@example'\n  echo 'agent: the plugin tracker@example could not be installed; the agent goes on without it' >&2\n}\n"), 0o644)
	e := &Exec{AgentEnv: agentEnv, Dir: t.TempDir()}
	set, err := e.Setup(context.Background())
	if err != nil || !slices.Equal(set.Missing, []string{"tracker@example"}) {
		t.Errorf("set-up with no log: %+v, %v", set, err)
	}
}

// codexRoutine runs a routine as cmem routine does on Codex in a session:
// each attempt a conversation of its own, marked the session's under its
// CODEX_HOME (the last attempt's standing), its file there.
type codexRoutine struct {
	*fakeCodex
	home     string
	attempts []string // the conversations its attempts begin
	routines []Turn
}

func (h *codexRoutine) Routine(_ context.Context, t Turn, name string) (TurnResult, error) {
	h.mu.Lock()
	h.routines = append(h.routines, t)
	h.mu.Unlock()
	b, _ := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-session-rollout-two-turns.jsonl"))
	for _, id := range h.attempts {
		p := filepath.Join(h.home, "sessions", "2026", "12", "15", "rollout-2026-12-15T00-00-00-"+id+".jsonl")
		os.MkdirAll(filepath.Dir(p), 0o750)
		os.WriteFile(p, b, 0o640)
		if err := harness.WriteCodexMark(h.home, t.Session, id); err != nil {
			return TurnResult{}, err
		}
	}
	return TurnResult{Result: "## Report\n\nDone."}, nil
}

// M8, R2 (ADR 0148, decision 8; ADR 0103): a routine run as the first turn
// of a session on Codex is told the session's harness; the conversation
// cmem routine marked the session's (its last attempt's) is learned after
// the run and on record before the run's end finishes the task, so that a
// later wake (a follow-up) goes on in it and does not begin another.
func TestM8CodexRoutineConversationIsTheSessions(t *testing.T) {
	s, d, fc := newCodexSupervisor(t, runner.Start)
	t.Setenv("CODEX_HOME", "")
	home := filepath.Join(s.Dir, "codex")
	second := "01a27900-0000-7000-8000-0000000000b2"
	h := &codexRoutine{fakeCodex: fc, home: home, attempts: []string{conv, second}}
	s.Harness = h
	d.reply.Task.Routine, d.reply.Task.Scheduled = "consolidate", "dreamer@2026-12-15T10:17:00Z"
	wait(t, run(t, s), 5*time.Second)
	if len(h.routines) != 1 || h.routines[0].Harness != harness.Codex || len(fc.all()) != 0 {
		t.Fatalf("routines %+v, turns %+v", h.routines, fc.all())
	}
	kinds, learned := d.kinds(), ""
	for _, r := range d.reportsOf(runner.KindConversation) {
		learned = r.Conversation
	}
	if learned != second || slices.Index(kinds, runner.KindConversation) > slices.Index(kinds, runner.KindIdle) {
		t.Fatalf("the conversation on record %q, reports %v", learned, kinds)
	}

	// The follow-up's pod: the record keeps it, and the turn goes on in it.
	s2, d2, fc2 := newCodexSupervisor(t, runner.Woken)
	s2.Dir = s.Dir
	d2.reply.Task.Routine, d2.reply.HarnessConversation = "consolidate", learned
	d2.send(message.Message{ID: "m1", From: "owner", Body: "why that entry?"})
	wait(t, run(t, s2), 5*time.Second)
	if turns := fc2.all(); len(turns) != 1 || turns[0].Conversation != second {
		t.Fatalf("the follow-up's turns: %+v", turns)
	}

	// A pod after one cut before the record kept it finds it by the mark.
	s3, d3, fc3 := newCodexSupervisor(t, runner.Woken)
	s3.Dir = s.Dir
	d3.reply.Task.Routine = "consolidate"
	d3.send(message.Message{ID: "m1", From: "owner", Body: "there?"})
	wait(t, run(t, s3), 5*time.Second)
	if turns := fc3.all(); len(turns) != 1 || turns[0].Conversation != second {
		t.Fatalf("found again: %+v", turns)
	}
}

// M8: a routine on Codex that began no conversation (refused before any
// attempt) puts none on record: the session's next turn begins one.
func TestM8CodexRoutineThatBeganNoConversation(t *testing.T) {
	s, d, fc := newCodexSupervisor(t, runner.Start)
	t.Setenv("CODEX_HOME", "")
	h := &codexRoutine{fakeCodex: fc, home: filepath.Join(s.Dir, "codex")}
	s.Harness = h
	d.reply.Task.Routine = "consolidate"
	wait(t, run(t, s), 5*time.Second)
	if got := d.reportsOf(runner.KindConversation); len(got) != 0 || len(h.routines) != 1 {
		t.Fatalf("conversations reported %+v", got)
	}
}

// M8: on Codex the pod's harness runs the routine told the session's
// harness and its CODEX_HOME, where cmem routine marks the conversation.
func TestM8ExecRunsTheRoutineOnCodexInTheSessionsHome(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(bin, "run-routine"), []byte(`#!/bin/sh
env | grep -E '^(CMEM_ROUTINE_SESSION_HARNESS|CODEX_HOME)=' | sort > "$CMEM_ROUTINE_REPORT.env"
echo done > "$CMEM_ROUTINE_REPORT"
`), 0o755)
	agentEnv := filepath.Join(bin, "agent-env")
	os.WriteFile(agentEnv, []byte("PATH="+bin+":$PATH\n"), 0o644)
	t.Setenv("CODEX_HOME", "")
	e := &Exec{AgentEnv: agentEnv, Dir: dir}
	if _, err := e.Routine(context.Background(), Turn{Session: sid, Name: "x", Cwd: dir, Harness: harness.Codex}, "consolidate"); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, "routine-report.md.env"))
	if want := "CMEM_ROUTINE_SESSION_HARNESS=codex\nCODEX_HOME=" + filepath.Join(dir, "codex") + "\n"; string(env) != want {
		t.Errorf("the routine's environment:\n%s\nwant:\n%s", env, want)
	}
}
