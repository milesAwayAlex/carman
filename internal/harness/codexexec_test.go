package harness

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// M8: a headless turn's start on Codex (ADR 0148, decision 11, slice B4):
// `codex exec` in bypass, the prompt on standard input, the tier's model
// and effort, and `resume ID` for a conversation to go on in; an effort
// Codex does not take, a conversation's id that is none, and a model that
// would be read as a flag are refused.
func TestM8CodexExecArgs(t *testing.T) {
	got, err := CodexExec{Model: "gpt-6.3-astra", Effort: "high"}.Args()
	want := []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-6.3-astra", "-c", `model_reasoning_effort="high"`, "-"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("a new conversation: %q %v", got, err)
	}
	got, err = CodexExec{Resume: "01a2784c-1e6a-7dc0-8351-3607ab0fadef"}.Args()
	want = []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "resume", "01a2784c-1e6a-7dc0-8351-3607ab0fadef", "-"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("a conversation gone on in: %q %v", got, err)
	}
	for _, bad := range []CodexExec{{Effort: "maximal"}, {Resume: "../x"}, {Resume: "01a2784c"}, {Model: "--config=x"}} {
		if args, err := bad.Args(); err == nil {
			t.Fatalf("%+v: %q, want refused", bad, args)
		}
	}
	if !reflect.DeepEqual(CodexEnv, []string{"TZ=UTC"}) {
		t.Fatalf("Codex's zone: %q", CodexEnv)
	}
}

func recorded(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "codex-exec", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// M8: what a `codex exec --json` stream says, read from streams recorded
// on Codex 0.177.4 against the stand-in: the conversation's id, the last
// answer, a turn completed with the conversation's whole use, a command
// that failed in a turn that did not, a turn refused (with Codex's
// retries said on the way), the plan's limit in Codex's words with its
// reset (today's time; another day's date), a conversation gone on in
// whose total counts the execs before, and a subagent started.
func TestM8CodexExecStreamsAreRead(t *testing.T) {
	now := time.Date(2026, 12, 15, 6, 4, 41, 0, time.UTC)
	plain := ReadCodexExec(recorded(t, "plain"), now)
	if plain.Thread != "01a2784c-1e6a-7dc0-8351-3607ab0fadef" || plain.Result != "ok" || plain.Completed != 1 || plain.Failed ||
		plain.Total["input_tokens"] != 8011 || plain.Total["output_tokens"] != 5 {
		t.Fatalf("a plain turn: %+v", plain)
	}
	cmd := ReadCodexExec(recorded(t, "cmd"), now)
	if cmd.Failed || cmd.Completed != 1 || !strings.Contains(cmd.Result, "Output: hello") {
		t.Fatalf("a turn whose command failed: %+v", cmd)
	}
	refused := ReadCodexExec(recorded(t, "refused"), now)
	if !refused.Failed || refused.Limit || !strings.Contains(refused.Error, "415") || refused.Total != nil {
		t.Fatalf("a refused turn: %+v", refused)
	}
	today := ReadCodexExec(recorded(t, "limit2"), now)
	if !today.Failed || !today.Limit || !today.Reset.Equal(time.Date(2026, 12, 15, 7, 4, 0, 0, time.UTC)) {
		t.Fatalf("the plan's limit, today: %+v", today)
	}
	other := ReadCodexExec(recorded(t, "limit"), now)
	if !other.Limit || !other.Reset.Equal(time.Date(2026, 12, 15, 0, 4, 0, 0, time.UTC)) {
		t.Fatalf("the plan's limit, another day: %+v", other)
	}
	res := ReadCodexExec(recorded(t, "res"), now)
	if res.Thread != plain.Thread || res.Total["input_tokens"] != 16169 || res.Total["output_tokens"] != 10 {
		t.Fatalf("a conversation gone on in: %+v", res)
	}
	sub := ReadCodexExec(recorded(t, "sub"), now)
	if !reflect.DeepEqual(sub.Subagents, []string{"01a2784d-6b9c-7f71-b8b9-f90ea11e0e08"}) || sub.Failed {
		t.Fatalf("a subagent: %+v", sub)
	}
	// Cut short: no turn completed.
	cut := ReadCodexExec([]byte(`{"type":"thread.started","thread_id":"01a2784c-1e6a-7dc0-8351-3607ab0fadef"}`+"\n"+`{"type":"turn.started"}`), now)
	if !cut.Failed || cut.Total != nil || cut.Thread == "" {
		t.Fatalf("cut short: %+v", cut)
	}
	// Words of the first harness's, or none, are no limit of Codex's.
	if limit, _ := CodexLimit("the stream ended with no turn completed", now); limit {
		t.Fatal("a cut turn read as the plan's limit")
	}
	if limit, at := CodexLimit("You've hit your usage limit.", now); !limit || !at.IsZero() {
		t.Fatalf("a limit with no time: %v %v", limit, at)
	}
	// A month said in full, as a later release may.
	if _, at := CodexLimit("You've hit your usage limit. ... or try again at December 17th, 2026 12:04 AM.", now); !at.Equal(time.Date(2026, 12, 17, 0, 4, 0, 0, time.UTC)) {
		t.Fatalf("a month in full: %v", at)
	}
	// A count that is not a whole number, or an error said as a string,
	// leaves the line read.
	odd := ReadCodexExec([]byte(`{"type":"thread.started","thread_id":"01a2784c-1e6a-7dc0-8351-3607ab0fadef"}
{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{"input_tokens":10,"cost":0.01,"details":{"x":1},"output_tokens":2}}`), now)
	if odd.Failed || odd.Completed != 1 || odd.Total["input_tokens"] != 10 || odd.Total["output_tokens"] != 2 || len(odd.Total) != 2 {
		t.Fatalf("a count not whole: %+v", odd)
	}
	worded := ReadCodexExec([]byte(`{"type":"turn.failed","error":"You've hit your usage limit. Try again at 7:04 AM."}`), now)
	if !worded.Failed || !worded.Limit || !worded.Reset.Equal(time.Date(2026, 12, 15, 7, 4, 0, 0, time.UTC)) {
		t.Fatalf("an error said as a string: %+v", worded)
	}
	// A time of day passed is tomorrow's.
	if _, at := CodexLimit("You've hit your usage limit. ... or try again at 5:30 AM.", now); !at.Equal(time.Date(2026, 12, 16, 5, 30, 0, 0, time.UTC)) {
		t.Fatalf("a time passed: %v", at)
	}
}

// M8: what a run on Codex used, in the kinds the platform's records read
// for either harness: the conversation's total less what it held before
// the run, the cached input apart from the input not cached, the output
// with its reasoning.
func TestM8CodexUseIsTheRunsOwn(t *testing.T) {
	before := map[string]int64{"input_tokens": 8011, "cached_input_tokens": 0, "output_tokens": 5}
	after := map[string]int64{"input_tokens": 24473, "cached_input_tokens": 8000, "cache_write_input_tokens": 3, "output_tokens": 15, "reasoning_output_tokens": 4}
	got := CodexUse(after, before)
	want := map[string]int64{"input_tokens": 24473 - 8011 - 8000, "cache_read_input_tokens": 8000, "cache_creation_input_tokens": 3, "output_tokens": 10}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if CodexUse(nil, before) != nil {
		t.Fatal("no total, and a use")
	}
	if got := CodexUse(map[string]int64{"input_tokens": 10, "output_tokens": 1}, nil); got["input_tokens"] != 10 || got["output_tokens"] != 1 {
		t.Fatalf("a new conversation: %v", got)
	}
}

// M8: Codex's file of a conversation, found under its home by its id:
// the directory it began in, the model of its last turn and its last
// whole count; none where there is no such conversation; an id that is
// none refused.
func TestM8CodexConversationIsFoundByItsID(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "15")
	os.MkdirAll(dir, 0o755)
	name := "rollout-2026-12-14T23-03-04-01a2784c-1e6a-7dc0-8351-3607ab0fadef.jsonl"
	b, err := os.ReadFile(filepath.Join("testdata", "codex-exec", name))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, name), b, 0o644)
	c, err := FindCodexConversation(home, "01a2784c-1e6a-7dc0-8351-3607ab0fadef")
	if err != nil || c.File == "" || c.Dir != "/work" || c.Model != "gpt-5.6-luna" || c.Total["input_tokens"] != 24473 || c.Total["output_tokens"] != 15 {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err := FindCodexConversation(home, "01a2784c-0000-7dc0-8351-3607ab0fadef"); err != nil || c.File != "" {
		t.Fatalf("no such conversation: %+v %v", c, err)
	}
	if _, err := FindCodexConversation(home, "../../x"); err == nil {
		t.Fatal("an id that is none was looked up")
	}
}

// M8: the platform's own start of a Codex passes on nothing the shell its
// hooks run through, or that shell's loader, would read before the
// managed hook (decision 9, the limit), whatever its own environment holds.
func TestM8APlatformStartOfCodexPassesOnNothingItsHooksShellReadsFirst(t *testing.T) {
	got := CodexEnviron([]string{"PATH=/bin", "BASH_ENV=/x", "ENV=/x", "LD_PRELOAD=/x.so", "LD_AUDIT=/x.so", "ENVIRONMENT=kept", "HOME=/h"})
	want := []string{"PATH=/bin", "ENVIRONMENT=kept", "HOME=/h", "TZ=UTC"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%q, want %q", got, want)
	}
}

// M8: a job's own run on a Codex tier (decision 11): the job row is off
// the list (B4); from a pod in bypass, Codex in bypass, under a deny rule
// too where the hook has the pod's rules (B5), and refused there where it
// has not; from a restricted pod, its routine (C7) and its message run
// (C4) in bypass where root's file says what it may do, and refused where
// it does not; refused, with the list's reason, in auto not releasing the
// tier (A7), in a mode that asks a person; and from a pod that does not
// say its mode.
func TestM8AJobsRunOnCodexIsHeldAsAChildIs(t *testing.T) {
	if err := Refused(Codex, Job); err != nil {
		t.Fatalf("a job's run is still on the list: %v", err)
	}
	dir := t.TempDir()
	held := filepath.Join(dir, "permit.json")
	if err := os.WriteFile(held, []byte(`{"deniedTools":["WebFetch"],"deny":["Bash(git push *)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	allowance := filepath.Join(dir, "restricted.json")
	if err := os.WriteFile(allowance, []byte(`{"restricted":{"run":["dispatcher improve"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		pod     Pod
		routine bool
		start   Start
		other   bool
	}{
		{name: "a job in bypass", pod: Pod{Effective: Bypass}, routine: true},
		{name: "under a deny rule the hook holds", pod: Pod{Effective: Bypass, DenyRules: true, Rules: held}, routine: true},
		{name: "a message run under a deny rule the hook holds", pod: Pod{Effective: Bypass, DenyRules: true, Rules: held}},
		{name: "under a deny rule, its rules' file missing", pod: Pod{Effective: Bypass, DenyRules: true, Rules: filepath.Join(dir, "none.json")}, routine: true, other: true},
		{name: "a message run in bypass", pod: Pod{Effective: Bypass}},
		// A restricted routine (slice C7): held by the managed hook as a
		// restricted agent's message run is, where root's file says what
		// it may do.
		{name: "a restricted routine", pod: Pod{Effective: DontAsk, Restricted: true, Rules: allowance}, routine: true},
		{name: "a restricted routine, its rules saying nothing of it", pod: Pod{Effective: DontAsk, Restricted: true, Rules: held}, routine: true, other: true},
		{name: "a restricted routine, its rules' file missing", pod: Pod{Effective: DontAsk, Restricted: true, Rules: filepath.Join(dir, "none.json")}, routine: true, other: true},
		// A restricted agent's message run (slice C4): held by the managed
		// hook, where root's file says what it may do.
		{name: "a restricted agent's message run", pod: Pod{Effective: DontAsk, Restricted: true, Rules: allowance}},
		{name: "a restricted agent's message run, its rules saying nothing of it", pod: Pod{Effective: DontAsk, Restricted: true, Rules: held}, other: true},
		{name: "auto, not released", pod: Pod{Effective: AutoMode}, routine: true, start: Auto},
		{name: "auto, released", pod: Pod{Effective: AutoMode, Released: []string{"work-codex"}}, routine: true},
		{name: "acceptEdits", pod: Pod{Effective: AcceptEdits}, start: AsksPerson},
		{name: "no mode said", pod: Pod{}, other: true},
	}
	for _, c := range cases {
		mode, err := JobMode(Codex, "work-codex", c.pod, c.routine)
		var r *Refusal
		switch {
		case c.other:
			if err == nil || errors.As(err, &r) {
				t.Fatalf("%s: %q %v, want a refusal of its own", c.name, mode, err)
			}
		case c.start == "":
			if err != nil || mode != Bypass {
				t.Fatalf("%s: %q %v, want bypass", c.name, mode, err)
			}
		default:
			if !errors.As(err, &r) || r.Start != c.start {
				t.Fatalf("%s: %q %v, want refused as %s", c.name, mode, err, c.start)
			}
		}
		if _, err := JobMode(Claude, "work", c.pod, c.routine); err != nil {
			t.Fatalf("%s: refused on claude: %v", c.name, err)
		}
	}
}

// M8: 0.177.4 emits an error item before turn.started when the model
// differs on resume. The same thread goes on to complete its turn.
func TestM8CodexModelWarningOnResume(t *testing.T) {
	got := ReadCodexExec([]byte(`{"type":"thread.started","thread_id":"same"}
{"type":"item.completed","item":{"id":"item_0","type":"error","message":"This session was recorded with another model."}}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}
`), time.Now())
	if got.Failed || got.Completed != 1 || got.Thread != "same" || got.Result != "ok" {
		t.Fatal(got)
	}
}
