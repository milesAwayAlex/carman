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

// M8: a task's session on Codex, headless (ADR 0148, decision 8, slice
// B3a): a first turn begins a conversation, a later one resumes it by the
// id Codex chose, the prompt on standard input each time, in bypass only.
func TestM8CodexSessionTurnArgs(t *testing.T) {
	first, err := CodexTurn{Model: "gpt-5.6-luna", Effort: "high", Mode: Bypass}.Args()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-5.6-luna", "-c", "model_reasoning_effort=high", "-"}
	if !slices.Equal(first, want) {
		t.Fatalf("first turn: %q", first)
	}
	later, err := CodexTurn{Conversation: "01a2784b-8e4c-70e0-aa78-a6929b52789c", Mode: Bypass}.Args()
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"exec", "resume", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "01a2784b-8e4c-70e0-aa78-a6929b52789c", "-"}
	if !slices.Equal(later, want) {
		t.Fatalf("a later turn: %q", later)
	}
	for _, mode := range []string{"", AutoMode, DontAsk, AcceptEdits} {
		if _, err := (CodexTurn{Mode: mode}).Args(); err == nil {
			t.Errorf("a turn in %q was given arguments", mode)
		}
	}
}

// M8: the mode a task's session runs in on Codex (decision 9): bypass
// from an entry in bypass, or in auto releasing the tier; refused with the
// list's reason otherwise; the first harness's is the entry's own.
func TestM8CodexSessionMode(t *testing.T) {
	cases := []struct {
		name  string
		pod   Pod
		start Start // the list's row that refuses it; "" for bypass
		other bool
	}{
		{name: "an entry in bypass", pod: Pod{Effective: Bypass}},
		{name: "auto releasing the tier", pod: Pod{Effective: AutoMode, Released: []string{"work-codex"}}},
		{name: "auto releasing another", pod: Pod{Effective: AutoMode, Released: []string{"hard-codex"}}, start: Auto},
		{name: "under a deny rule", pod: Pod{Effective: Bypass, DenyRules: true}, start: DenyRule},
		{name: "restricted", pod: Pod{Effective: DontAsk, Restricted: true}, start: Restricted},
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

func readStream(t *testing.T, name string) (CodexStream, []string) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var told []string
	s, err := ReadCodexStream(f, func(id string) { told = append(told, id) })
	if err != nil {
		t.Fatal(err)
	}
	return s, told
}

// M8: a turn's stream as Codex 0.177.4 printed it against the stand-in:
// the conversation's id told once, as its first event names it; the last
// message; the use; a turn that failed (the stand-in cutting every answer,
// and refusing for the plan's limit) failed, with its words.
func TestM8CodexSessionStream(t *testing.T) {
	s, told := readStream(t, "codex-session-exec-start.jsonl")
	if s.Thread != "01a2784f-413c-7e72-8d58-2623d407f099" || !slices.Equal(told, []string{s.Thread}) {
		t.Fatalf("the id: %q, told %q", s.Thread, told)
	}
	if !s.Completed || s.Failed != "" || !strings.HasPrefix(s.Last, "result 1: ") || s.Use.Input == 0 || s.Use.Output == 0 {
		t.Fatalf("a first turn: %+v", s)
	}
	r, _ := readStream(t, "codex-session-exec-resume.jsonl")
	if r.Thread != s.Thread || !r.Completed {
		t.Fatalf("the resumed turn goes on in the same conversation: %+v", r)
	}
	c, _ := readStream(t, "codex-session-exec-cut.jsonl")
	if c.Completed || !strings.Contains(c.Failed, "stream disconnected") || len(c.Errors) != 6 {
		t.Fatalf("a turn the stand-in cut: %+v", c)
	}
	l, _ := readStream(t, "codex-session-exec-limit.jsonl")
	if l.Completed || !strings.Contains(l.Failed, "usage limit") {
		t.Fatalf("a turn refused for the plan's limit: %+v", l)
	}
	if empty, err := ReadCodexStream(strings.NewReader("not json\n"), nil); err != nil || empty.Thread != "" || empty.Completed {
		t.Fatalf("a stream of nothing: %+v %v", empty, err)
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
// first, as its own first line names it, not one a command of the session
// began later; none where there is none.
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
	if got := CodexConversation(home, id); got != session {
		t.Fatalf("its file: %q", got)
	}
	if got := CodexConversation(home, "01a2784f-0000"); got != "" {
		t.Fatalf("a file for an id that has none: %q", got)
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
