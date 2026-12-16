package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// codexHomeWith lays a Codex home with the conversation of the file given,
// as Codex keeps it, and its index.
func codexHomeWith(t *testing.T, id, body, index string) (home, file string) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "15")
	os.MkdirAll(dir, 0o700)
	file = filepath.Join(dir, "rollout-2026-12-15T07-38-09-"+id+".jsonl")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if index != "" {
		os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(index), 0o600)
	}
	return home, file
}

const cutID = "01a278a3-2c17-7832-895c-d397e7d7de26"

func recordedCut(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/codex-cut-turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// M8: the readers of a Codex conversation (slice C2), on one recorded from
// Codex 0.177.4's TUI against the stand-in (its instructions cut): which
// home holds an id, its directory from its session_meta, the model of its
// last turn_context, its name from Codex's index (the last line of the
// id), and a first harness's conversation read alike.
func TestM8TheConversationIsReadThroughTheSeam(t *testing.T) {
	index := `{"id":"` + cutID + `","thread_name":"Cut this turn.","updated_at":"2026-12-15T07:38:15Z"}
{"id":"other","thread_name":"another","updated_at":"2026-12-15T07:39:00Z"}
{"id":"` + cutID + `","thread_name":"renamed","updated_at":"2026-12-15T07:40:00Z"}
`
	home, file := codexHomeWith(t, cutID, recordedCut(t), index)
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-work-other"), 0o700)
	claude := filepath.Join(projects, "-work-other", "c-1.jsonl")
	os.WriteFile(claude, []byte(`{"type":"user","cwd":"/work/other","message":{"role":"user"}}
{"type":"assistant","cwd":"/work/other","message":{"model":"claude-opus-5-5"}}
{"type":"custom-title","customTitle":"notes"}
{"type":"assistant","cwd":"/work/other","message":{"model":"<synthetic>"},"isApiErrorMessage":true}
`), 0o600)

	c, ok := Find(home, projects, cutID)
	if !ok || c.Harness != Codex || c.File != file || c.Dir != "/work/project" || c.Model != "gpt-5.6-luna" || c.Effort != "" || c.Name != "renamed" || c.ID != cutID {
		t.Errorf("Codex's conversation: %+v %v", c, ok)
	}
	c, ok = Find(home, projects, "c-1")
	if !ok || c.Harness != Claude || c.File != claude || c.Dir != "/work/other" || c.Model != "claude-opus-5-5" || c.Name != "notes" {
		t.Errorf("the first harness's conversation: %+v %v", c, ok)
	}
	for _, id := range []string{"nope", "", "../x", "*"} {
		if _, ok := Find(home, projects, id); ok {
			t.Errorf("%q found", id)
		}
	}
	// A later turn's model and effort are the last turn's.
	later := recordedCut(t) + `{"timestamp":"2026-12-15T07:40:00Z","type":"turn_context","payload":{"turn_id":"t2","cwd":"/work/project","model":"gpt-5.6-sol","effort":"high"}}` + "\n"
	home2, _ := codexHomeWith(t, cutID, later, "")
	if c, _ := Find(home2, "", cutID); c.Model != "gpt-5.6-sol" || c.Effort != "high" || c.Name != "" {
		t.Errorf("the last turn: %+v", c)
	}
	// A compressed conversation is found, not read, and said to be so.
	dir := filepath.Join(home2, "sessions", "2026", "12", "01")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "rollout-2026-12-01T00-00-00-old-1.jsonl.zst"), []byte{0x28, 0xb5}, 0o600)
	if f := CodexFile(home2, "old-1"); !strings.HasSuffix(f, "old-1.jsonl.zst") {
		t.Errorf("a compressed conversation: %q", f)
	}
	if c, ok := Find(home2, "", "old-1"); !ok || !c.Compressed || c.Dir != "" || c.Harness != Codex {
		t.Errorf("a compressed conversation read as %+v %v", c, ok)
	}
	if c, _ := Find(home2, "", cutID); c.Compressed {
		t.Errorf("a conversation not compressed said to be")
	}
}

// M8, R2: a turn cut at a terminal (ADR 0148, decision 7). Codex 0.177.4
// runs no hook when a turn fails on an error of its API (no Stop), and
// ends it in its conversation with a task_complete that carries the error:
// read as a cut, keyed by the turn, with Codex's words and kind. A turn
// begun since, or ended well, is no cut; nor is the plan's limit, which
// going on does not help.
func TestM8ACutTurnIsReadFromCodexsConversation(t *testing.T) {
	_, file := codexHomeWith(t, cutID, recordedCut(t), "")
	key, words, ok := CodexCut(file)
	if !ok || key != "01a278a3-2c5f-7ad2-9461-aca176c960ab" ||
		words != "stream disconnected before completion: Transport error: network error: error decoding response body (other)" {
		t.Fatalf("the recorded cut: %q %q %v", key, words, ok)
	}
	end := func(rest string) string {
		_, f := codexHomeWith(t, cutID, recordedCut(t)+rest, "")
		return f
	}
	if _, _, ok := CodexCut(end(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}` + "\n")); ok {
		t.Error("a cut with a turn begun since is told")
	}
	if _, _, ok := CodexCut(end(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t2","last_agent_message":"ok"}}
`)); ok {
		t.Error("a turn that ended well is told as cut")
	}
	if _, _, ok := CodexCut(end(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t2","error":{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}}
`)); ok {
		t.Error("the plan's limit is told as a cut")
	}
	key, words, ok = CodexCut(end(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t3"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t3","error":{"message":"exceeded retry limit, last status: 500","codex_error_info":{"response_too_many_failed_attempts":{"http_status_code":500}}}}}
{"type":"event_msg","payload":{"type":"token_count","info":null}}
`))
	if !ok || key != "t3" || words != "exceeded retry limit, last status: 500 (response_too_many_failed_attempts)" {
		t.Errorf("a later cut: %q %q %v", key, words, ok)
	}
	if _, _, ok := CodexCut(end(`{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t4"}}` + "\n")); ok {
		t.Error("a turn a person interrupted is told as cut")
	}
	if _, _, ok := CodexCut(filepath.Join(t.TempDir(), "none.jsonl")); ok {
		t.Error("no file, a cut")
	}
	// A last line being written may be a turn's start: no cut until it
	// reads whole; whole, as it says.
	if _, _, ok := CodexCut(end(`{"timestamp":"2026-12-15T07:40:00Z","type":"event_msg","payload":{"type":"task_star`)); ok {
		t.Error("an earlier cut is told while the last line is being written")
	}
	if _, _, ok := CodexCut(end(`{"timestamp":"2026-12-15T07:40:00Z","type":"respon`)); ok {
		t.Error("an earlier cut is told while a last line of another kind is being written")
	}
	if _, _, ok := CodexCut(end(`{"type":"event_msg","payload":{"type":"token_count","info":null}}`)); !ok {
		t.Error("a whole last line with no newline yet hides the cut")
	}
}

// M8: which conversation a named standing session is in is the pod's to
// keep (Codex has no --name), and it is given only where Codex's home
// has that conversation and it was held in the start's directory (one
// compressed, whose directory is not read, is not); a conversation is one
// name's, the newest; the watcher's mark of a cut it told is kept beside.
func TestM8ANamedCodexSessionsConversationIsKept(t *testing.T) {
	home := t.TempDir()
	codexHome, file := codexHomeWith(t, cutID, recordedCut(t), "")
	if id, _ := CodexSessionOf(home, codexHome, "notes", "/work/project"); id != "" {
		t.Fatalf("a name never kept: %s", id)
	}
	if err := KeepCodexSession(home, "notes", cutID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".config", "agent", "codex-sessions", "notes")); string(b) != cutID+"\n" {
		t.Errorf("kept as: %q", b)
	}
	if id, f := CodexSessionOf(home, codexHome, "notes", "/work/project/"); id != cutID || f != file {
		t.Errorf("found: %s %s", id, f)
	}
	for _, dir := range []string{"/work/other", ""} {
		if id, _ := CodexSessionOf(home, codexHome, "notes", dir); id != "" {
			t.Errorf("the name's conversation, held in /work/project, given for a start in %q", dir)
		}
	}
	KeepCodexSession(home, "gone", "01aaaaaa-0000")
	if id, _ := CodexSessionOf(home, codexHome, "gone", "/work/project"); id != "" {
		t.Errorf("a conversation Codex's home has not: %s", id)
	}
	zst := filepath.Join(codexHome, "sessions", "2026", "12", "01")
	os.MkdirAll(zst, 0o700)
	os.WriteFile(filepath.Join(zst, "rollout-2026-12-01T00-00-00-old-1.jsonl.zst"), []byte{0x28, 0xb5}, 0o600)
	KeepCodexSession(home, "packed", "old-1")
	if id, _ := CodexSessionOf(home, codexHome, "packed", "/work/project"); id != "" {
		t.Errorf("a compressed conversation, whose directory is not read, given by its name: %s", id)
	}
	// Another name kept for the same conversation: the newest only.
	if err := KeepCodexSession(home, "second", cutID); err != nil {
		t.Fatal(err)
	}
	if id, _ := CodexSessionOf(home, codexHome, "second", "/work/project"); id != cutID {
		t.Errorf("the newest name's: %q", id)
	}
	if _, err := os.Stat(filepath.Join(CodexSessionsDir(home), "notes")); err == nil {
		t.Error("two names kept for one conversation")
	}
	if b, _ := os.ReadFile(filepath.Join(CodexSessionsDir(home), "gone")); string(b) != "01aaaaaa-0000\n" {
		t.Errorf("a name kept for another conversation is gone: %q", b)
	}
	if m := CodexCutMark(home, cutID); m != filepath.Join(CodexSessionsDir(home), ".cut", cutID) || CodexCutMark(home, "../x") != "" {
		t.Errorf("the cut's mark: %q", m)
	}
	for _, bad := range [][2]string{{"../x", cutID}, {"notes", "a/b"}, {"", cutID}} {
		if KeepCodexSession(home, bad[0], bad[1]) == nil {
			t.Errorf("kept %q", bad)
		}
	}
}

// M8: a standing session on Codex (agent-open, slice C2) starts as
// decision 9 says for the pod: in bypass from a pod in bypass, or in auto
// that releases the tier; refused under a deny rule (B5), in auto not
// released (A7), in a mode that asks a person, or from a pod that does not
// say its mode. On the first harness, the pod's own mode, as before.
func TestM8AStandingSessionOnCodexStartsAsThePodAllows(t *testing.T) {
	cases := []struct {
		p    Pod
		mode string
		says string
	}{
		{Pod{Effective: Bypass}, Bypass, ""},
		{Pod{Effective: AutoMode, Released: []string{"work-codex"}}, Bypass, ""},
		{Pod{Effective: AutoMode, Released: []string{"other"}}, "", "auto mode needs Codex's sandbox"},
		{Pod{Effective: AutoMode}, "", "auto mode needs Codex's sandbox"},
		{Pod{Effective: Bypass, DenyRules: true}, "", "under a deny rule"},
		{Pod{Effective: AcceptEdits}, "", "a mode that asks a person has no counterpart yet"},
		{Pod{}, "", "does not say its entry's effective mode"},
	}
	for _, c := range cases {
		mode, err := StandingMode(Codex, "work-codex", c.p)
		if mode != c.mode || (c.says == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.says) {
			t.Errorf("%+v: %q %v", c.p, mode, err)
		}
	}
	if mode, err := StandingMode(Claude, "work", Pod{Effective: AutoMode, DenyRules: true}); mode != AutoMode || err != nil {
		t.Errorf("the first harness: %q %v", mode, err)
	}
	if err := Refused(Codex, Standing); err != nil {
		t.Errorf("standing sessions are still on the list: %v", err)
	}
}

// M8 (ADR 0148, slice C3): how a Codex conversation's last turn ended: a
// turn that ended well is ended and not cut; one a person interrupted
// (turn_aborted, no turn id: keyed by its time) is ended and not cut; one
// begun since is not ended; a cut is ended with Codex's words.
func TestM8HowACodexTurnEnded(t *testing.T) {
	dir := t.TempDir()
	write := func(lines ...string) string {
		p := filepath.Join(dir, "c.jsonl")
		os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		return p
	}
	start := `{"timestamp":"t1","type":"event_msg","payload":{"type":"task_started","turn_id":"a"}}`
	done := `{"timestamp":"t2","type":"event_msg","payload":{"type":"task_complete","turn_id":"a"}}`
	aborted := `{"timestamp":"t3","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`
	if k, cut, ok := CodexTurnEnd(write(start, done)); !ok || k != "a" || cut != "" {
		t.Fatalf("ended well: %q %q %v", k, cut, ok)
	}
	if k, cut, ok := CodexTurnEnd(write(start, aborted)); !ok || k != "turn_aborted@t3" || cut != "" {
		t.Fatalf("interrupted: %q %q %v", k, cut, ok)
	}
	if _, _, ok := CodexTurnEnd(write(start, done, start)); ok {
		t.Fatal("a turn begun since is ended")
	}
	if _, _, ok := CodexCut(write(start, aborted)); ok {
		t.Fatal("an interrupt is a cut")
	}
	k, cut, ok := CodexTurnEnd("testdata/codex-cut-turn.jsonl")
	if ck, words, cok := CodexCut("testdata/codex-cut-turn.jsonl"); !ok || !cok || k != ck || cut != words || cut == "" {
		t.Fatalf("a cut: %q %q %v", k, cut, ok)
	}
}
