package supervisor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

const conv = "01a2784f-413c-7e72-8d58-2623d407f099"

// fakeCodex is Codex as the supervisor drives it: a first turn names a
// conversation of its own choosing; it writes nothing where the first
// harness keeps its conversations.
type fakeCodex struct {
	mu    sync.Mutex
	turns []Turn
	// end is how each turn ends.
	end TurnResult
	// name is the id a first turn names.
	name string
}

func (h *fakeCodex) Setup(context.Context) (SetUp, error) { return SetUp{Version: "0.177.4"}, nil }

func (h *fakeCodex) Turn(_ context.Context, t Turn) (TurnResult, error) {
	h.mu.Lock()
	h.turns = append(h.turns, t)
	h.mu.Unlock()
	if t.Conversation == "" && t.Learned != nil {
		t.Learned(h.name)
	}
	if h.end.Result == "" && !h.end.Failed {
		return TurnResult{Result: fmt.Sprintf("done (turn %d)", len(h.turns))}, nil
	}
	return h.end, nil
}

func (h *fakeCodex) all() []Turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Turn(nil), h.turns...)
}

func newCodexSupervisor(t *testing.T, lifecycle string) (*Supervisor, *fakeD, *fakeCodex) {
	t.Setenv("AGENT_EFFECTIVE_MODE", harness.Bypass)
	t.Setenv("AGENT_DENIED_TOOLS", "")
	t.Setenv("AGENT_PERMISSIONS", "")
	s, d, _ := newSupervisor(t, lifecycle)
	// The fixture may take over another test pod's volume after setup.
	t.Setenv("CODEX_HOME", "")
	h := &fakeCodex{name: conv}
	s.Harness = h
	d.reply.Profile = runner.Profile{Model: "gpt-5.6-luna", Effort: "low", Harness: "0.177.4", HarnessName: "codex", TierAsked: "work-codex"}
	return s, d, h
}

func (d *fakeD) reportsOf(kind string) []runner.Report {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []runner.Report
	for _, r := range d.reports {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// M8: a session on Codex (ADR 0148, decision 8, slice B3a): its first turn
// begins a conversation, whose id Codex names and the session's record
// keeps (reported as Codex names it, before the turn's end); a later turn
// in the same pod resumes it by that id, in bypass, on the session's model
// and effort; the first harness's conversation file has nothing to do
// with it.
func TestM8CodexSessionLearnsItsConversationAndResumesIt(t *testing.T) {
	s, d, h := newCodexSupervisor(t, runner.Start)
	s.Grace = 600 * time.Millisecond
	done := run(t, s)
	for len(h.all()) < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	d.send(message.Message{ID: "m1", From: "owner", Body: "and then?"})
	wait(t, done, 5*time.Second)
	if mark, err := os.ReadFile(filepath.Join(s.Dir, "codex", "carman-session-"+sid)); err != nil || strings.TrimSpace(string(mark)) != conv {
		t.Fatalf("session mark outside the test volume or missing: %q, %v", mark, err)
	}
	turns := h.all()
	if len(turns) != 2 {
		t.Fatalf("turns = %+v", turns)
	}
	first, later := turns[0], turns[1]
	if first.Harness != harness.Codex || first.Conversation != "" || first.Resume || first.Mode != harness.Bypass ||
		first.Model != "gpt-5.6-luna" || first.Effort != "low" || !strings.Contains(first.Prompt, "Change the thing.") {
		t.Fatalf("the first turn: %+v", first)
	}
	if later.Conversation != conv || !later.Resume || !strings.Contains(later.Prompt, "and then?") {
		t.Fatalf("the later turn: %+v", later)
	}
	kept := d.reportsOf(runner.KindConversation)
	if len(kept) != 1 || kept[0].Conversation != conv {
		t.Fatalf("kept: %+v", kept)
	}
	// Reported before the first turn's end.
	kinds := d.kinds()
	if i, j := slices.Index(kinds, runner.KindConversation), slices.Index(kinds, runner.KindIdle); i < 0 || j < i {
		t.Fatalf("reports %v: the conversation is not kept before the turn's end", kinds)
	}
	if s.Transcript() != "" {
		t.Fatal("a conversation file of the first harness's appeared")
	}
}

// M8: a new pod of a session on Codex resumes the conversation its record
// keeps, as a session that has begun (no first turn's charge again); one
// whose record keeps none, after a pod that ended before keeping it, finds
// it again under the session's CODEX_HOME, keeps it, and resumes it.
func TestM8CodexSessionNewPodResumesByTheIDKeptOrFoundAgain(t *testing.T) {
	s, d, h := newCodexSupervisor(t, runner.Woken)
	d.reply.HarnessConversation = conv
	d.send(message.Message{ID: "m1", From: "owner", Body: "are you there?"})
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || turns[0].Conversation != conv || !turns[0].Resume || strings.Contains(turns[0].Prompt, "given a task by the dispatcher") {
		t.Fatalf("turns = %+v", turns)
	}
	if len(d.reportsOf(runner.KindConversation)) != 0 {
		t.Fatal("a conversation the record keeps was reported again")
	}

	s, d, h = newCodexSupervisor(t, runner.Woken)
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-session-rollout-two-turns.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Dir, "codex", "sessions", "2026", "12", "14", "rollout-2026-12-14T23-06-29-"+conv+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, b, 0o640)
	t.Setenv("CODEX_HOME", "")
	d.send(message.Message{ID: "m1", From: "owner", Body: "are you there?"})
	wait(t, run(t, s), 5*time.Second)
	turns = h.all()
	if len(turns) != 1 || turns[0].Conversation != conv || !turns[0].Resume {
		t.Fatalf("turns after a lost id = %+v", turns)
	}
	if kept := d.reportsOf(runner.KindConversation); len(kept) != 1 || kept[0].Conversation != conv {
		t.Fatalf("the id found again is not kept: %+v", kept)
	}
}

// M8 (hard review M2): a conversation on the volume that this session's
// pods did not begin is not taken as its own: none is looked for in a
// session's first pod (a volume passed at a hand-over holds the session
// before's, and its commands' unmarked ones, begun after the hand-over),
// whose first turn is a first turn; a later pod takes none begun before
// the session's first pod started. (The made-up Codex names its own
// conversation as each first turn begins it.)
func TestM8CodexSessionRecoversNoConversationItDidNotBegin(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-session-rollout-two-turns.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lay := func(s *Supervisor) {
		p := filepath.Join(s.Dir, "codex", "sessions", "2026", "12", "14", "rollout-2026-12-14T23-06-29-"+conv+".jsonl")
		os.MkdirAll(filepath.Dir(p), 0o750)
		os.WriteFile(p, b, 0o640)
	}
	t.Setenv("CODEX_HOME", "")

	s, d, h := newCodexSupervisor(t, runner.Start)
	d.reply.First = true
	lay(s)
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || turns[0].Resume || turns[0].Conversation != "" || !strings.Contains(turns[0].Prompt, "Change the thing.") {
		t.Fatalf("the first pod's turns = %+v", turns)
	}

	s, d, h = newCodexSupervisor(t, runner.Woken)
	d.reply.FirstPod = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC) // after the conversation began
	lay(s)
	d.send(message.Message{ID: "m1", From: "owner", Body: "are you there?"})
	wait(t, run(t, s), 5*time.Second)
	if turns := h.all(); len(turns) != 1 || turns[0].Resume {
		t.Fatalf("a later pod resumed a conversation begun before the session's first pod: %+v", turns)
	}
}

// M8: a turn on Codex that failed says how on record: cut by an error of
// the model's API, or refused for the plan's limit with its reset, each as
// a failed turn the dispatcher wakes again (or holds until the reset).
func TestM8CodexSessionFailedTurnSaysHow(t *testing.T) {
	resets := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		end  TurnResult
	}{
		{"cut", TurnResult{Result: "(The turn failed: stream disconnected (other))", Failed: true, Cut: true}},
		{"limited", TurnResult{Result: "(The turn failed: usage limit)", Failed: true, Limited: true, Resets: resets}},
	} {
		s, d, h := newCodexSupervisor(t, runner.Start)
		h.end = c.end
		wait(t, run(t, s), 5*time.Second)
		idle := d.reportsOf(runner.KindIdle)
		if len(idle) != 1 || !idle[0].Failed || idle[0].Cut != c.end.Cut || idle[0].Limited != c.end.Limited || !idle[0].Resets.Equal(c.end.Resets) {
			t.Fatalf("%s: idle %+v", c.name, idle)
		}
	}
}

// M8: a pod whose entry may not run Codex in bypass (decision 9: auto not
// released for the tier; a deny rule where root's file of the pod's rules,
// which the managed hook of slice B5 holds it to, is not there) runs no
// turn and says why; one that releases the session's tier runs.
func TestM8CodexSessionRefusedWhereItsModeIsNotBypass(t *testing.T) {
	s, d, h := newCodexSupervisor(t, runner.Start)
	t.Setenv("AGENT_EFFECTIVE_MODE", harness.AutoMode)
	t.Setenv("AGENT_MODE_RELEASED", "hard-codex")
	if err := <-run(t, s); err == nil {
		t.Fatal("the pod ran")
	}
	if len(h.all()) != 0 {
		t.Fatalf("a turn ran: %+v", h.all())
	}
	failed := d.reportsOf(runner.KindFailed)
	if len(failed) != 1 || !strings.Contains(failed[0].Reason, "harness codex: auto mode needs Codex's sandbox") {
		t.Fatalf("failed: %+v", failed)
	}

	s, _, h = newCodexSupervisor(t, runner.Start)
	t.Setenv("AGENT_EFFECTIVE_MODE", harness.Bypass)
	t.Setenv("AGENT_DENIED_TOOLS", "WebFetch")
	if err := <-run(t, s); err == nil || len(h.all()) != 0 || !strings.Contains(err.Error(), "under a deny rule that Codex cannot be held to") {
		t.Fatalf("under a deny rule, with no file of its rules: %v, turns %+v", err, h.all())
	}

	s, _, h = newCodexSupervisor(t, runner.Start)
	t.Setenv("AGENT_DENIED_TOOLS", "")
	t.Setenv("AGENT_EFFECTIVE_MODE", harness.AutoMode)
	t.Setenv("AGENT_MODE_RELEASED", "work-codex")
	wait(t, run(t, s), 5*time.Second)
	if turns := h.all(); len(turns) != 1 || turns[0].Mode != harness.Bypass {
		t.Fatalf("released: %+v", turns)
	}
}

// M8: Exec's turn on Codex, against a made-up codex that prints a stream
// recorded from the pinned release and keeps what it was given: the
// arguments of a first turn and of a resumed one, the prompt on its input,
// the session named to the hook and the commands in its environment, the
// id told as the stream names it, the last message; a failed turn read by
// its code in the conversation's file, refused for the plan's limit with
// its reset, or cut.
func TestM8CodexSessionExecAgainstAMadeUpCodex(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	bin, home, work := filepath.Join(dir, "bin"), filepath.Join(dir, "codex"), filepath.Join(dir, "work")
	for _, d := range []string{bin, home, work} {
		os.MkdirAll(d, 0o750)
	}
	data := func(name string) string {
		p, _ := filepath.Abs(filepath.Join("..", "..", "..", "harness", "testdata", name))
		return p
	}
	fake := `#!/bin/sh
printf '%s\n' "$@" > "` + dir + `/args"
cat > "` + dir + `/prompt"
env > "` + dir + `/env"
[ -z "$FAKE_ROLLOUT" ] || { mkdir -p "$CODEX_HOME/sessions/2026/12/15" && cp "$FAKE_ROLLOUT" "$CODEX_HOME/sessions/2026/12/15/rollout-2026-12-15T00-00-00-$FAKE_ID.jsonl"; }
cat "$FAKE_STREAM"
exit "${FAKE_EXIT:-0}"
`
	os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0o755)
	env := filepath.Join(dir, "agent-env")
	os.WriteFile(env, []byte("export PATH=\""+bin+":$PATH\"\n"), 0o644)
	t.Setenv("CODEX_HOME", home)
	e := &Exec{AgentEnv: env, Dir: dir, Kind: harness.Codex}

	// Codex names the conversation and ends before it writes its file:
	// nothing is told, and the next turn is a first one again.
	t.Setenv("FAKE_STREAM", data("codex-session-exec-start.jsonl"))
	t.Setenv("FAKE_EXIT", "1")
	var told []string
	res, err := e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Build it.", Cwd: work,
		Learned: func(id string) { told = append(told, id) }})
	if err != nil || !res.Failed || len(told) != 0 {
		t.Fatalf("a first turn that ended before its file: %+v %v, told %q", res, err, told)
	}
	t.Setenv("FAKE_EXIT", "0")
	// One that answers with no file where the session looks: not kept, and
	// said.
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Build it.", Cwd: work,
		Learned: func(id string) { told = append(told, id) }})
	if err != nil || !res.Failed || len(told) != 0 || !strings.Contains(res.Result, "Codex named conversation "+conv+", and its file is not under CODEX_HOME") {
		t.Fatalf("a first turn with no file: %+v %v, told %q", res, err, told)
	}

	t.Setenv("FAKE_ROLLOUT", data("codex-session-rollout-two-turns.jsonl"))
	t.Setenv("FAKE_ID", conv)
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Model: "gpt-5.6-luna", Effort: "low",
		Prompt: "Build it.", Cwd: work, Name: "t1", Learned: func(id string) { told = append(told, id) }})
	if err != nil || res.Failed || !strings.HasPrefix(res.Result, "result 1: ") {
		t.Fatalf("a first turn: %+v %v", res, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if got := strings.Fields(string(args)); !slices.Equal(got, []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-5.6-luna", "-c", `model_reasoning_effort="low"`, "-"}) {
		t.Fatalf("arguments %q", got)
	}
	if p, _ := os.ReadFile(filepath.Join(dir, "prompt")); string(p) != "Build it." {
		t.Fatalf("the prompt on its input: %q", p)
	}
	envs, _ := os.ReadFile(filepath.Join(dir, "env"))
	for _, w := range []string{"DISPATCHER_HOOK_SESSION=" + sid, "DISPATCHER_SESSION=" + sid, "DISPATCHER_SESSION_NAME=t1", "CODEX_HOME=" + home, "TZ=UTC"} {
		if !strings.Contains(string(envs), w+"\n") {
			t.Fatalf("its environment has no %s", w)
		}
	}
	if !slices.Equal(told, []string{conv}) {
		t.Fatalf("told %q", told)
	}
	if b, _ := os.ReadFile(turnStream(dir, sid)); !strings.Contains(string(b), "thread.started") {
		t.Fatal("the stream is not kept")
	}

	t.Setenv("FAKE_STREAM", data("codex-session-exec-resume.jsonl"))
	told = nil
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Conversation: conv, Prompt: "And?", Cwd: work,
		Learned: func(id string) { told = append(told, id) }})
	args, _ = os.ReadFile(filepath.Join(dir, "args"))
	if err != nil || res.Failed || len(told) != 0 || !slices.Equal(strings.Fields(string(args)), []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "resume", conv, "-"}) {
		t.Fatalf("a resumed turn: %+v %v, told %q, args %q", res, err, told, args)
	}

	// A conversation that is not under its CODEX_HOME (a volume lost) is
	// not gone on in, and the turn says why; Codex is not started.
	os.Remove(filepath.Join(dir, "args"))
	gone := "01a2784f-0000-7000-8000-00000000dead"
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Conversation: gone, Prompt: "And?", Cwd: work})
	if _, serr := os.Stat(filepath.Join(dir, "args")); err != nil || !res.Failed || res.Cut || !strings.Contains(res.Result, gone+" is not under its CODEX_HOME") || serr == nil {
		t.Fatalf("a conversation gone: %+v %v (Codex started: %v)", res, err, serr == nil)
	}

	// Refused for the plan's limit, by its code in the file: the reset
	// Codex's words give (in UTC, as it is started), else the standing's.
	limitID := "01a2784b-e82c-77b2-b61c-19251893c950"
	t.Setenv("FAKE_STREAM", data("codex-session-exec-limit.jsonl"))
	t.Setenv("FAKE_ROLLOUT", data("codex-session-rollout-limit.jsonl"))
	t.Setenv("FAKE_ID", limitID)
	t.Setenv("FAKE_EXIT", "1")
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Go.", Cwd: work, Learned: func(string) {}})
	if err != nil || !res.Failed || !res.Limited || res.Cut || !res.Resets.Equal(time.Date(2026, 12, 15, 0, 2, 0, 0, time.UTC)) ||
		!strings.HasPrefix(res.Result, "(The turn failed: ") || !strings.Contains(res.Result, harness.CodexLimitCode) {
		t.Fatalf("refused for the plan's limit: %+v %v", res, err)
	}
	b, _ := os.ReadFile(data("codex-session-exec-limit.jsonl"))
	timeless := filepath.Join(dir, "limit-timeless.jsonl")
	os.WriteFile(timeless, []byte(strings.ReplaceAll(string(b), " or try again at Dec 15th, 2026 12:02 AM", "")), 0o640)
	t.Setenv("FAKE_STREAM", timeless)
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Go.", Cwd: work, Learned: func(string) {}})
	if err != nil || !res.Limited || !res.Resets.Equal(time.Unix(1797318170, 0)) {
		t.Fatalf("refused for the plan's limit, its words naming no time: %+v %v", res, err)
	}
	t.Setenv("FAKE_STREAM", data("codex-session-exec-limit.jsonl"))

	// A resumed turn that Codex begins in another conversation is stopped
	// and fails, saying so; nothing is told.
	t.Setenv("FAKE_STREAM", data("codex-session-exec-start.jsonl"))
	told = nil
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Conversation: limitID, Prompt: "And?", Cwd: work,
		Learned: func(id string) { told = append(told, id) }})
	if err != nil || !res.Failed || res.Cut || len(told) != 0 || !strings.Contains(res.Result, "went on in conversation "+conv+", not the session's "+limitID) {
		t.Fatalf("another conversation: %+v %v, told %q", res, err, told)
	}
	t.Setenv("FAKE_STREAM", data("codex-session-exec-limit.jsonl"))

	// Refused for the limit with no conversation file to say its code: by
	// Codex's words (B4's reading), its reset as they say it.
	t.Setenv("FAKE_ROLLOUT", "")
	os.RemoveAll(filepath.Join(home, "sessions"))
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Go.", Cwd: work, Learned: func(string) {}})
	if err != nil || !res.Failed || !res.Limited || res.Cut || !res.Resets.Equal(time.Date(2026, 12, 15, 0, 2, 0, 0, time.UTC)) {
		t.Fatalf("refused for the plan's limit, by its words: %+v %v", res, err)
	}

	cutID := "01a2784b-ce02-7d92-8692-973430601d3f"
	t.Setenv("FAKE_STREAM", data("codex-session-exec-cut.jsonl"))
	t.Setenv("FAKE_ROLLOUT", data("codex-session-rollout-cut.jsonl"))
	t.Setenv("FAKE_ID", cutID)
	res, err = e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.Bypass, Prompt: "Go.", Cwd: work, Learned: func(string) {}})
	if err != nil || !res.Failed || res.Limited || !res.Cut || !strings.Contains(res.Result, "stream disconnected") {
		t.Fatalf("cut: %+v %v", res, err)
	}

	if _, err := e.Turn(context.Background(), Turn{Session: sid, Harness: harness.Codex, Mode: harness.AutoMode, Prompt: "Go.", Cwd: work}); err == nil {
		t.Fatal("a turn in auto ran")
	}
}

// M8: the id learned is marked on the volume beside Codex's home at once,
// and a later pod whose record keeps none reads its own mark first; a
// volume that passed from the session before (a hand-over) holds that
// session's conversation under its mark, which the new session does not
// take for its own: it begins its own.
func TestM8CodexSessionMarkOnTheVolume(t *testing.T) {
	s, _, _ := newCodexSupervisor(t, runner.Start)
	t.Setenv("CODEX_HOME", "")
	wait(t, run(t, s), 5*time.Second)
	if got := harness.CodexMarks(filepath.Join(s.Dir, "codex"))[sid]; got != conv {
		t.Fatalf("the mark: %q", got)
	}

	// A new pod, the record keeping nothing, its mark naming a
	// conversation with no file (Codex ended before it wrote it): not
	// taken; the turn is a first one, with the task's brief.
	dir := s.Dir
	s, d, h := newCodexSupervisor(t, runner.Woken)
	s.Dir = dir
	d.send(message.Message{ID: "m1", From: "owner", Body: "there?"})
	wait(t, run(t, s), 5*time.Second)
	if turns := h.all(); len(turns) != 1 || turns[0].Conversation != "" || turns[0].Resume || !strings.Contains(turns[0].Prompt, "Change the thing.") {
		t.Fatalf("a mark with no file: %+v", turns)
	}

	// With its file: by its mark.
	b, _ := os.ReadFile(filepath.Join("..", "..", "..", "harness", "testdata", "codex-session-rollout-two-turns.jsonl"))
	p := filepath.Join(dir, "codex", "sessions", "2026", "12", "14", "rollout-2026-12-14T23-06-29-"+conv+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, b, 0o640)
	s, d, h = newCodexSupervisor(t, runner.Woken)
	s.Dir = dir
	d.send(message.Message{ID: "m1", From: "owner", Body: "there?"})
	wait(t, run(t, s), 5*time.Second)
	if turns := h.all(); len(turns) != 1 || turns[0].Conversation != conv {
		t.Fatalf("by its mark: %+v", turns)
	}

	// The session that took the task over, on the passed volume.
	s, d, h = newCodexSupervisor(t, runner.Start)
	s.Session = "0123abcd-0000-4000-8000-000000000002"
	d.reply.Session = s.Session
	s.Dir = dir
	h.name = "01a27900-0000-7000-8000-000000000002"
	wait(t, run(t, s), 5*time.Second)
	turns := h.all()
	if len(turns) != 1 || turns[0].Conversation != "" || turns[0].Resume {
		t.Fatalf("the next session took the conversation of the one before: %+v", turns)
	}
	if got := harness.CodexMarks(filepath.Join(dir, "codex")); got[s.Session] != h.name || got[sid] != conv {
		t.Fatalf("marks %v", got)
	}
}

// R6, M8 (ADR 0148, decision 8): a session that took a task over, or is
// resumed for a follow-up, on a volume that passed from Codex sessions is
// told where each earlier session's conversation is: the file of the
// conversation its mark names, in Codex's conversations or the ones Codex
// moved aside, beside a first harness's transcript; and the search names
// Codex's conversations too. A mark whose file is not there, or that names
// no id of Codex's, gives nothing.
func TestR6_TheHistoryNamesCodexsConversationsByTheirMarks(t *testing.T) {
	dir := t.TempDir()
	const (
		claude = "0123abcd-0000-4000-8000-0000000000a0"
		one    = "0123abcd-0000-4000-8000-0000000000a1"
		two    = "0123abcd-0000-4000-8000-0000000000a2"
		three  = "0123abcd-0000-4000-8000-0000000000a3"
		odd    = "0123abcd-0000-4000-8000-0000000000a4"
		c1     = "01a279cc-9907-7952-ab81-da037e40864b"
		c2     = "01a279cd-0a71-7e91-87fc-1f5e1ed70b85"
		c3     = "01a279cd-9525-7ed2-b784-5e0570c55640"
	)
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("projects/-session-work/"+claude+".jsonl", "{}\n")
	write("codex/sessions/2026/12/14/rollout-2026-12-14T09-00-00-"+c1+".jsonl", "{}\n")
	write("codex/archived_sessions/2026/12/01/rollout-2026-12-01T09-00-00-"+c2+".jsonl", "{}\n")
	write("codex/carman-session-"+one, c1+"\n")
	write("codex/carman-session-"+two, c2+"\n")
	write("codex/carman-session-"+three, c3+"\n") // marked, its file not written
	write("codex/carman-session-"+odd, "../../projects\n")
	task := runner.Task{ID: "t1", Sessions: []string{claude, one, two, odd, three}}
	got := historyWords(dir, task, three)
	for _, w := range []string{
		"session 1 (" + claude + "): conversation /session/projects/-session-work/" + claude + ".jsonl",
		"session 2 (" + one + "): conversation /session/codex/sessions/2026/12/14/rollout-2026-12-14T09-00-00-" + c1 + ".jsonl",
		"session 3 (" + two + "): conversation /session/codex/archived_sessions/2026/12/01/rollout-2026-12-01T09-00-00-" + c2 + ".jsonl",
		"session 4 (" + odd + "): nothing of it on this volume",
		"session 5 (" + three + ", this one): nothing of it on this volume",
		"`grep -l 'WORDS' /session/projects/*/*.jsonl /session/codex/sessions/*/*/*/*.jsonl /session/codex/archived_sessions/*/*/*/*.jsonl`",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("the history does not say %q:\n%s", w, got)
		}
	}
	// A volume with no Codex conversations is searched as before.
	if got := historyWords(t.TempDir(), runner.Task{ID: "t2", Sessions: []string{claude}}, claude); strings.Contains(got, "codex") {
		t.Errorf("a volume with no Codex home is told of Codex's conversations:\n%s", got)
	}
}

// M8 (ADR 0148, decisions 8 and 9): a pod of a Codex session whose bypass
// came by its entry's release of the session's tier says so at its start,
// beside the flag; one whose entry is in bypass says none.
func TestM8CodexSessionSaysItsTiersRelease(t *testing.T) {
	for _, c := range []struct{ mode, released, want string }{
		{harness.AutoMode, "work-codex", "work-codex"},
		{harness.Bypass, "work-codex", ""},
	} {
		s, d, _ := newCodexSupervisor(t, runner.Start)
		t.Setenv("AGENT_EFFECTIVE_MODE", c.mode)
		t.Setenv("AGENT_MODE_RELEASED", c.released)
		s.Profile = d.reply.Profile
		wait(t, run(t, s), 5*time.Second)
		pods := d.reportsOf(runner.KindPod)
		if len(pods) != 1 || pods[0].ReleasedTier != c.want {
			t.Errorf("%s: the pod's report %+v", c.mode, pods)
		}
	}
}

// M8, R6: the session record and log both say when Codex starts without
// the end of its instructions. Set-up runs outside this working tree.
func TestM8CodexProjectCutOnRecordAndInLog(t *testing.T) {
	s, d, _ := newCodexSupervisor(t, runner.Start)
	d.reply.Profile.Cwd = runner.Mount + "/work/app"
	s.Profile = d.reply.Profile
	app := filepath.Join(s.Dir, "work", "app")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "CLAUDE.md"), []byte(strings.Repeat("x", 131073)), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	s.Log = &log
	wait(t, run(t, s), 5*time.Second)
	pods := d.reportsOf(runner.KindPod)
	if len(pods) != 1 || len(pods[0].Missing) != 1 || !strings.Contains(pods[0].Missing[0], "131072 of 131073 bytes fit from CLAUDE.md") ||
		!strings.Contains(log.String(), pods[0].Missing[0]) {
		t.Fatalf("session reports %+v, log %s", pods, log.String())
	}
}
