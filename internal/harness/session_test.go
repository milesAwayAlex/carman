package harness

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// M8: the mode a task's session runs in on Codex (decision 9): bypass
// from an entry in bypass, or in auto releasing the tier; refused with the
// list's reason otherwise; the first harness's is the entry's own.
func TestM8CodexSessionMode(t *testing.T) {
	held := filepath.Join(t.TempDir(), "permit.json")
	if err := os.WriteFile(held, []byte(`{"deniedTools":["WebFetch"],"deny":["Bash(git push *)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	allowance := filepath.Join(t.TempDir(), "restricted.json")
	if err := os.WriteFile(allowance, []byte(`{"restricted":{"memory":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		pod   Pod
		start Start // the list's row that refuses it; "" for bypass
		other bool
	}{
		{name: "an entry in bypass", pod: Pod{Effective: Bypass}},
		{name: "auto releasing the tier", pod: Pod{Effective: AutoMode, Released: []string{"work-codex"}}},
		{name: "auto releasing another", pod: Pod{Effective: AutoMode, Released: []string{"hard-codex"}}, start: Auto},
		// Under a deny rule (slice B5): held by the managed hook, so
		// started where root's file of the pod's rules reads.
		{name: "under a deny rule the hook holds", pod: Pod{Effective: Bypass, DenyRules: true, Rules: held}},
		{name: "under a deny rule, its rules' file missing", pod: Pod{Effective: Bypass, DenyRules: true, Rules: filepath.Join(t.TempDir(), "none.json")}, other: true},
		// Restricted (slice C4): held by the managed hook where root's
		// file says what it may do; where the file is elsewhere (the
		// dispatcher's reckoning at a session's making), the pod says.
		{name: "restricted", pod: Pod{Effective: DontAsk, Restricted: true, Rules: allowance}},
		{name: "restricted, its rules saying nothing of it", pod: Pod{Effective: DontAsk, Restricted: true, Rules: held}, other: true},
		{name: "restricted, its rules elsewhere", pod: Pod{Effective: DontAsk, Restricted: true, RulesElsewhere: true}},
		{name: "a mode that asks a person", pod: Pod{Effective: AcceptEdits}, start: AsksPerson},
		{name: "no mode said", pod: Pod{}, other: true},
	}
	for _, c := range cases {
		mode, err := SessionMode(Codex, "work-codex", c.pod)
		var r *Refusal
		switch {
		case c.other:
			if err == nil || errors.As(err, &r) {
				t.Errorf("%s: %q %v, want a refusal of its own", c.name, mode, err)
			}
		case c.start == "":
			if err != nil || mode != Bypass {
				t.Errorf("%s: %q %v, want bypass", c.name, mode, err)
			}
		default:
			if !errors.As(err, &r) || r.Start != c.start {
				t.Errorf("%s: %q %v, want refused as %s", c.name, mode, err, c.start)
			}
		}
		if mode, err := SessionMode(Claude, "work", c.pod); err != nil || mode != c.pod.Effective {
			t.Errorf("%s: on claude %q %v", c.name, mode, err)
		}
	}
}

func recordedSession(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// M8: a turn's stream as Codex 0.177.4 printed it against the stand-in,
// read as a session reads it: the conversation's id from the line that
// names it, as it comes, the same in a resumed turn; B4's reading of the
// whole stream (ReadCodexExec) the last message, and a turn the stand-in
// cut, and one it refused for the plan's limit, failed.
func TestM8CodexSessionStream(t *testing.T) {
	var told []string
	for _, line := range strings.Split(string(recordedSession(t, "codex-session-exec-start.jsonl")), "\n") {
		if id := CodexThreadStarted([]byte(line)); id != "" {
			told = append(told, id)
		}
	}
	if !slices.Equal(told, []string{"01a2784f-413c-7e72-8d58-2623d407f099"}) {
		t.Fatalf("the id told: %q", told)
	}
	if CodexThreadStarted([]byte(`{"type":"turn.started"}`)) != "" || CodexThreadStarted([]byte("not json")) != "" {
		t.Fatal("an id told from a line that names none")
	}
	now := time.Date(2026, 12, 15, 6, 10, 0, 0, time.UTC)
	s := ReadCodexExec(recordedSession(t, "codex-session-exec-start.jsonl"), now)
	if s.Thread != told[0] || s.Completed != 1 || s.Failed || !strings.HasPrefix(s.Result, "result 1: ") {
		t.Fatalf("a first turn: %+v", s)
	}
	if r := ReadCodexExec(recordedSession(t, "codex-session-exec-resume.jsonl"), now); r.Thread != told[0] || r.Completed != 1 {
		t.Fatalf("the resumed turn goes on in the same conversation: %+v", r)
	}
	if c := ReadCodexExec(recordedSession(t, "codex-session-exec-cut.jsonl"), now); !c.Failed || c.Limit || !strings.Contains(c.Error, "stream disconnected") {
		t.Fatalf("a turn the stand-in cut: %+v", c)
	}
	if l := ReadCodexExec(recordedSession(t, "codex-session-exec-limit.jsonl"), now); !l.Failed || !l.Limit {
		t.Fatalf("a turn refused for the plan's limit: %+v", l)
	}
}

func lay(t *testing.T, home, day, name, from string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", from))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, "sessions", day, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// M8: the learned id found again from the session's CODEX_HOME by a pod
// that ended before it was kept (decision 8): the conversation that began
// first, as its own first line names it, of those `codex exec` began: not
// one a command of the session began later, nor a subagent's; none where
// there is none.
func TestM8CodexSessionIDRecovered(t *testing.T) {
	home := t.TempDir()
	if id, err := CodexRecover(home, nil); err != nil || id != "" {
		t.Fatalf("no conversation: %q %v", id, err)
	}
	session := lay(t, home, "2026/12/14", "rollout-2026-12-14T23-06-29-01a2784f-413c-7e72-8d58-2623d407f099.jsonl", "codex-session-rollout-two-turns.jsonl")
	// A Codex the session's commands started, later the same day (its
	// file named earlier, as a clock's day may have it): not the session's.
	lay(t, home, "2026/12/14", "rollout-2026-12-14T23-02-43-01a2784b-ce02-7d92-8692-973430601d3f.jsonl", "codex-session-rollout-cut.jsonl")
	b, _ := os.ReadFile(filepath.Join(home, "sessions", "2026/12/14", "rollout-2026-12-14T23-02-43-01a2784b-ce02-7d92-8692-973430601d3f.jsonl"))
	later := strings.ReplaceAll(string(b), "2026-12-15T06:02:43", "2026-12-15T07:02:43")
	os.WriteFile(filepath.Join(home, "sessions", "2026/12/14", "rollout-2026-12-14T23-02-43-01a2784b-ce02-7d92-8692-973430601d3f.jsonl"), []byte(later), 0o600)
	// A subagent's conversation, begun first: no session's.
	sub := strings.Replace(string(recordedSession(t, "codex-session-rollout-cut.jsonl")), `"source":"exec"`, `"source":{"subagent":{"thread_spawn":{"parent_thread_id":"01a2784f-413c-7e72-8d58-2623d407f099"}}}`, 1)
	sub = strings.ReplaceAll(sub, "01a2784b-ce02-7d92-8692-973430601d3f", "01a2784a-0000-7000-8000-000000000001")
	sub = strings.ReplaceAll(sub, "2026-12-15T06:02:43", "2026-12-15T05:02:43")
	os.WriteFile(filepath.Join(home, "sessions", "2026/12/14", "rollout-2026-12-14T22-02-43-01a2784a-0000-7000-8000-000000000001.jsonl"), []byte(sub), 0o600)
	// And a file that does not read.
	os.WriteFile(filepath.Join(home, "sessions", "2026/12/14", "rollout-broken.jsonl"), []byte("{"), 0o600)
	id, err := CodexRecover(home, nil)
	if err != nil || id != "01a2784f-413c-7e72-8d58-2623d407f099" {
		t.Fatalf("recovered %q %v", id, err)
	}
	// One that take refuses (another session's) is passed over.
	other, err := CodexRecover(home, func(id string, _ time.Time) bool { return id != "01a2784f-413c-7e72-8d58-2623d407f099" })
	if err != nil || other != "01a2784b-ce02-7d92-8692-973430601d3f" {
		t.Fatalf("with the first refused: %q %v", other, err)
	}
	if got, err := FindCodexConversation(home, id); err != nil || got.File != session {
		t.Fatalf("its file: %+v %v", got, err)
	}
}

// M8: how a turn ended, from the conversation's file: refused for the
// plan's limit by its code (not by words), with the reset of the window
// read full; another error by its code; a turn that ended well, none.
func TestM8CodexSessionEndByItsCode(t *testing.T) {
	end, err := CodexLastEnd(filepath.Join("testdata", "codex-session-rollout-limit.jsonl"))
	if err != nil || !end.Limited() || !end.Resets.Equal(time.Unix(1797318170, 0)) {
		t.Fatalf("limited: %+v %v", end, err)
	}
	end, err = CodexLastEnd(filepath.Join("testdata", "codex-session-rollout-cut.jsonl"))
	if err != nil || end.Limited() || end.Code != "other" || !strings.Contains(end.Message, "stream disconnected") || !end.Resets.IsZero() {
		t.Fatalf("cut: %+v %v", end, err)
	}
	end, err = CodexLastEnd(filepath.Join("testdata", "codex-session-rollout-two-turns.jsonl"))
	if err != nil || end.Code != "" {
		t.Fatalf("ended well: %+v %v", end, err)
	}
	if got := codexErrorCode([]byte(`{"response_stream_disconnected":{"http_status_code":null}}`)); got != "response_stream_disconnected" {
		t.Fatalf("a code with data: %q", got)
	}
}

// TestM8CodexMarksOfSessions (ADR 0148, decision 8): a session's mark under
// a CODEX_HOME names its conversation, written whole; a mark half written
// is not read; a session's id that is no file's name, or an id that is no
// conversation's of Codex's, is not marked.
func TestM8CodexMarksOfSessions(t *testing.T) {
	home := filepath.Join(t.TempDir(), "codex")
	const sess, id = "0123abcd-0000-4000-8000-0000000000aa", "01a2784c-1e6a-7dc0-8351-3607ab0fadef"
	if err := WriteCodexMark(home, sess, id); err != nil {
		t.Fatal(err)
	}
	if err := WriteCodexMark(home, "other", "01a2784c-1e6a-7dc0-8351-3607ab0fadee"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(home, CodexMarkPrefix+"half.new"), []byte(id), 0o640)
	got := CodexMarks(home)
	if len(got) != 2 || got[sess] != id || got["other"] != "01a2784c-1e6a-7dc0-8351-3607ab0fadee" {
		t.Fatalf("marks %v", got)
	}
	for _, bad := range [][2]string{{"../x", id}, {"", id}, {".x", id}, {sess, "not-an-id"}} {
		if err := WriteCodexMark(home, bad[0], bad[1]); err == nil {
			t.Errorf("%q %q marked", bad[0], bad[1])
		}
	}
}

// TestM8ReleasedTierSaysWhyCodexRunsInBypass (ADR 0148, decisions 8 and
// 9): a Codex session's bypass came by its entry's release of its tier
// only where the entry's effective mode is auto and the release names
// the session's tier; an entry in bypass, a release of another tier, the
// first harness and a start refused say none.
func TestM8ReleasedTierSaysWhyCodexRunsInBypass(t *testing.T) {
	t.Setenv(TryingEnv, "")
	auto := Pod{Effective: AutoMode, Released: []string{"work-codex"}}
	// Under a deny rule (slice B5): released where the managed hook holds
	// the session, root's file of the pod's rules read; none where it is
	// not there.
	held := filepath.Join(t.TempDir(), "permit.json")
	if err := os.WriteFile(held, []byte(`{"deny":["Bash(git push *)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "none.json")
	for _, c := range []struct {
		k    Kind
		tier string
		p    Pod
		want string
	}{
		{Codex, "work-codex", auto, "work-codex"},
		{Codex, "hard-codex", auto, ""},
		{Codex, "", auto, ""},
		{Codex, "work-codex", Pod{Effective: Bypass, Released: []string{"work-codex"}}, ""},
		{Claude, "work-codex", auto, ""},
		{Codex, "work-codex", Pod{Effective: AutoMode, Released: []string{"work-codex"}, DenyRules: true, Rules: held}, "work-codex"},
		{Codex, "work-codex", Pod{Effective: AutoMode, Released: []string{"work-codex"}, DenyRules: true, Rules: missing}, ""},
	} {
		if got := ReleasedTier(c.k, c.tier, c.p); got != c.want {
			t.Errorf("%s %q %+v: %q, want %q", c.k, c.tier, c.p, got, c.want)
		}
	}
}
