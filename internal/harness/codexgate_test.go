package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// M8: a Codex shell is a process whose environment has CODEX_TOOL_CALL_ID
// (as Codex 0.177.4 gave the command it left running at the turn's Stop,
// recorded); its hooks and code-mode host, which have Codex's home and the
// start's variables but not that one, are not.
func TestM8ACodexShellIsKnownByTheToolCallsVariable(t *testing.T) {
	shell := []byte("CODEX_VERSION=0.177.4\x00CODEX_SESSION_ID=01a279db-a1c9-73f0-8ac2-6d50c96af1c1\x00CODEX_HOME=/session/codex\x00" +
		"CODEX_THREAD_ID=01a279db-a1c9-73f0-8ac2-6d50c96af1c1\x00CODEX_CI=1\x00CODEX_TOOL_CALL_ID=exec-231091e6-4012-4a98-ad4c-c747625c3091\x00")
	hook := []byte("CODEX_HOME=/session/codex\x00DISPATCHER_HOOK_SESSION=dispatcher-session-1\x00")
	if !CodexShell(shell) {
		t.Error("the command Codex ran is not taken for its shell")
	}
	for _, env := range [][]byte{hook, nil, []byte("CODEX_TOOL_CALL_ID=\x00"), []byte("XCODEX_TOOL_CALL_ID=1\x00"), []byte("A=CODEX_TOOL_CALL_ID=1")} {
		if CodexShell(env) {
			t.Errorf("%q taken for a shell", env)
		}
	}
}

// codexFiles writes conversations' files into a tree of days as Codex keeps
// them, and gives the first one's path. Each is an id and its lines.
func codexFiles(t *testing.T, threads ...[2]string) string {
	t.Helper()
	day := filepath.Join(t.TempDir(), "sessions", "2026", "12", "23")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	first := ""
	for _, th := range threads {
		path := filepath.Join(day, "rollout-2026-12-23T05-00-00-"+th[0]+".jsonl")
		if err := os.WriteFile(path, []byte(th[1]), 0o644); err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = path
		}
	}
	return first
}

// codexAt is a recorded conversation (testdata/codex-gate-v2) and its
// subagents' as their files stood at a time of day; those whose place in
// the order they began is in earlier, as at that time. It gives the
// session's own file.
func codexAt(t *testing.T, recorded, at string, earlier map[int]string) string {
	t.Helper()
	files, err := filepath.Glob("testdata/codex-gate-v2/" + recorded + "/sessions/*/*/*/*.jsonl")
	if err != nil || len(files) == 0 {
		t.Fatalf("no recording of %s: %v", recorded, err)
	}
	var threads [][2]string
	for i, f := range files { // by name: in the order they began
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		until := at
		if e := earlier[i]; e != "" {
			until = e
		}
		var kept strings.Builder
		for _, line := range strings.SplitAfter(string(raw), "\n") {
			var rec struct {
				Timestamp time.Time `json:"timestamp"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Timestamp.Format("15:04:05.000") <= until {
				kept.WriteString(line)
			}
		}
		threads = append(threads, [2]string{codexThreadOf(f), kept.String()})
	}
	return codexFiles(t, threads...)
}

// inFlight are the names of the subagents in flight, a space between them.
func inFlight(t *testing.T, path string, since time.Time) string {
	t.Helper()
	got, err := CodexSubagentsInFlight(path, since)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range got {
		if a.ID == "" || !strings.Contains(a.Words(), a.ID) || strings.Contains(a.Words(), "\n") {
			t.Errorf("%+v in words: %q", a, a.Words())
		}
		names = append(names, a.Name)
	}
	return strings.Join(names, " ")
}

// M8: the subagents in flight on a model of multi_agent v2 are read from
// the conversations' files as Codex 0.177.4 wrote them (recorded against
// the stand-in, collaboration.spawn_agent and its kin, each cut at the
// time named): each subagent's own file says whether it works, so one that
// works at the turn's Stop holds it, one finished or interrupted does not,
// one given more work by followup_task does again from the call on, and one
// a subagent called in its turn is found though the session's file never
// names it.
func TestM8TheSubagentsInFlightOnMultiAgentV2(t *testing.T) {
	for _, c := range []struct {
		what, recorded, at string
		earlier            map[int]string
		want               string
	}{
		{"at the Stop, one still working", "slow2", "05:14:25.440", nil, "/root/probe"},
		{"just made, its file not there yet", "slow2", "05:14:25.440", map[int]string{1: "00"}, "/root/probe"},
		{"stopped as codex exec ended", "slow2", "05:15", nil, ""},
		{"finished", "ended2", "05:14:31.837", nil, ""},
		{"finished, the session not yet told", "ended2", "05:14:31.727", nil, ""},
		{"told finished, its file not there", "ended2", "05:14:31.837", map[int]string{1: "00"}, ""},
		{"finished, before the followup", "follow2", "05:15:25.650", nil, ""},
		{"called to more work, its turn not yet begun", "follow2", "05:15:25.715", nil, "/root/probe"},
		{"at the work a followup gave", "follow2", "05:15:25.800", nil, "/root/probe"},
		{"finished that too", "follow2", "05:15:26.025", nil, ""},
		{"before the interruption", "intr2", "05:15:27.000", nil, "/root/probe"},
		{"interrupted", "intr2", "05:15:27.328", nil, ""},
		{"interrupted, its own file not there", "intr2", "05:15:27.328", map[int]string{1: "00"}, ""},
		{"a subagent's subagent at work, both", "nest2", "05:15:26.000", nil, "/root/outer /root/outer/inner"},
		{"a subagent's subagent at work, its caller finished", "nest2", "05:15:32.052", map[int]string{2: "05:15:26.000"}, "/root/outer/inner"},
		{"both finished", "nest2", "05:15:32.052", nil, ""},
		// One session's turns one after another (the gate's cases of
		// scripts/check-session-runner.sh, in a pod).
		{"failed, its caller told nothing of it", "session", "05:53:50.000", nil, ""},
		{"only written to once finished", "session", "05:55:39.900", nil, ""},
		{"waits on the clock", "session", "05:55:27.000", nil, "/root/interrupted"},
		{"forked with the conversation, its own turn not begun", "session", "05:56:41.538", nil, "/root/forked"},
		{"forked with the conversation, at work", "session", "05:56:41.600", nil, "/root/forked"},
		{"the session's end, none at work", "session", "05:57:10.000", nil, ""},
	} {
		if got := inFlight(t, codexAt(t, c.recorded, c.at, c.earlier), time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
	}
	// A process begun since: nothing the one before it left runs.
	path := codexAt(t, "slow2", "05:14:25.440", nil)
	if got := inFlight(t, path, time.Date(2026, 12, 23, 5, 14, 30, 0, time.UTC)); got != "" {
		t.Errorf("in flight from an earlier process: %q", got)
	}
	if got := inFlight(t, path, time.Date(2026, 12, 23, 5, 14, 18, 0, time.UTC)); got != "/root/probe" {
		t.Errorf("in flight in the process that made it: %q", got)
	}
}

// M8: what no recording has, in the same marks, made up: a subagent whose
// turn failed (its file says task_complete with the error, its parent's no
// completed); send_message to a finished one, which gives it no turn; the
// marks a forked subagent's file copied from its parent's; a conversation
// in Codex's older shape of file (sub_agent_activity); a file cut in a line
// and a missing one.
func TestM8TheSubagentsInFlightInMarksMadeUp(t *testing.T) {
	const root, one, two = "01a2a152-0000-7000-8000-000000000001", "01a2a152-0000-7000-8000-000000000002", "01a2a152-0000-7000-8000-000000000003"
	at := func(s int, kind, payload string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-23T05:00:%02d.000Z","type":%q,"payload":%s}`+"\n", s, kind, payload)
	}
	activity := func(s int, of, call, kind, id, path string) string {
		return at(s, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"SubAgentActivity","id":%q,"kind":%q,"agent_thread_id":%q,"agent_path":%q}}`, of, call, kind, id, path))
	}
	began := func(s int) string {
		return at(s, "event_msg", `{"type":"task_started","turn_attribution":{"turn_trigger":"exec"}}`)
	}
	ended := func(s int, more string) string { return at(s, "event_msg", `{"type":"task_complete"`+more+`}`) }
	call := func(s int, tool, id string) string {
		return at(s, "response_item", fmt.Sprintf(`{"type":"function_call","namespace":"collaboration","name":%q,"call_id":%q}`, tool, id))
	}
	for _, c := range []struct {
		what    string
		threads [][2]string
		want    string
	}{
		{"failed", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one")},
			{one, began(1) + ended(2, `,"error":"400"`)}}, ""},
		{"send_message to a finished one", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "send_message", "c2") + activity(3, root, "c2", "interacted", one, "/root/one")},
			{one, began(1) + ended(2, "")}}, ""},
		{"followup_task to a finished one", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "followup_task", "c2") + activity(3, root, "c2", "interacted", one, "/root/one")},
			{one, began(1) + ended(2, "")}}, "/root/one"},
		{"followup_task that was refused", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "followup_task", "c2")}, {one, began(1) + ended(2, "")}}, ""},
		{"a forked one's copy of its parent's marks", [][2]string{{root, began(0) + activity(1, root, "c1", "started", two, "/root/two") + activity(2, root, "c2", "started", one, "/root/one")},
			{one, began(0) + activity(1, root, "c1", "started", "01a2a152-0000-7000-8000-000000000009", "/root/copied") + began(2) + ended(3, "")},
			{two, began(1) + ended(2, "")}}, ""},
		{"a subagent that wrote to the session", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one")},
			{one, began(1) + activity(2, one, "c3", "interacted", root, "/root") + ended(3, "")}}, ""},
		{"Codex's older shape, at work", [][2]string{{root, began(0) + at(1, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c1","kind":"started","agent_thread_id":%q,"agent_path":"/root/one"}`, one))},
			{one, began(1)}}, "/root/one"},
		{"Codex's older shape, interrupted, no file", [][2]string{{root, began(0) + at(1, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c1","kind":"started","agent_thread_id":%q,"agent_path":"/root/one"}`, one)) +
			at(2, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c2","kind":"interrupted","agent_thread_id":%q,"agent_path":"/root/one"}`, one))}}, ""},
		{"a line cut and one that does not read", [][2]string{{root, began(0) + `{"SubAgentActivity" broken` + "\n" + activity(1, root, "c1", "started", one, "/root/one") + `{"timestamp":"2026-12-23T05:00:02.000Z","type":"event_msg","payload":{"type":"item_completed","SubAgentActivity`}}, "/root/one"},
	} {
		if got := inFlight(t, codexFiles(t, c.threads...), time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
	}
	if _, err := CodexSubagentsInFlight(filepath.Join(t.TempDir(), "none.jsonl"), time.Time{}); err == nil {
		t.Error("a conversation's file that is not there reads as one with no subagent")
	}
	// The session begun another day than its subagent.
	path := codexFiles(t, [2]string{root, began(0) + activity(1, root, "c1", "started", one, "/root/one")})
	next := filepath.Join(filepath.Dir(filepath.Dir(path)), "24")
	os.MkdirAll(next, 0o755)
	os.WriteFile(filepath.Join(next, "rollout-2026-12-24T00-00-01-"+one+".jsonl"), []byte(began(1)+ended(2, "")), 0o644)
	if got := inFlight(t, path, time.Time{}); got != "" {
		t.Errorf("one whose file is of another day and says it finished: %q", got)
	}
}

// M8: and on a model of multi_agent v1, as Codex 0.177.4 wrote the
// session's file at the turn's Stop (recorded against the stand-in,
// spawn_agent called through code mode's exec), the subagent's own file
// not beside it: one spawned that has said nothing since is in flight,
// named with its nickname and what it was asked; one whose end the
// conversation was told (<subagent_notification>, status completed) is
// not.
func TestM8TheSubagentsInFlightAreReadFromTheConversation(t *testing.T) {
	running, err := CodexSubagentsInFlight("testdata/codex-gate/rollout-subagent-running.jsonl", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(running) != 1 || running[0].ID == "" || running[0].Name == "" || !strings.Contains(running[0].Prompt, "stand-in: slow 40") {
		t.Fatalf("in flight: %+v; want the one spawned", running)
	}
	if w := running[0].Words(); !strings.Contains(w, running[0].ID) || !strings.Contains(w, running[0].Name) || strings.Contains(w, "\n") {
		t.Errorf("words %q", w)
	}
	if got := inFlight(t, "testdata/codex-gate/rollout-subagent-ended.jsonl", time.Time{}); got != "" {
		t.Errorf("one whose end was told is in flight: %s", got)
	}
	// Made up: two spawned, the first told ended, a line that does not read,
	// a call about a third that gave it no work.
	two := `{"timestamp":"2099-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a1"],"receiver_agents":[{"thread_id":"a1","agent_nickname":"Ada"}],"prompt":"one"}}}
{"timestamp":"2099-01-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a2"],"receiver_agents":[{"thread_id":"a2","agent_nickname":"Bo"}],"prompt":"two"}}}
{"CollabAgentToolCall" broken
{"timestamp":"2099-01-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"wait_agent","status":"completed","receiver_thread_ids":["a3"]}}}
{"timestamp":"2099-01-01T00:00:04Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"a1\",\"status\":\"shutdown\"}\n</subagent_notification>"}]}}
`
	const id = "01a2a152-0000-7000-8000-000000000001"
	if got := inFlight(t, codexFiles(t, [2]string{id, two}), time.Time{}); got != "Bo" {
		t.Errorf("in flight %q; want Bo alone", got)
	}
	// The conversation goes on in a later `codex exec` (its turn's
	// task_started, as recorded, trigger exec): the subagent the earlier
	// process left in flight, never told ended, ended with that process;
	// one the later turn spawns is in flight. A turn of another trigger
	// (a compaction's, the app-server's) is no new process's.
	rec, err := os.ReadFile("testdata/codex-gate/rollout-subagent-running.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct{ Payload struct{ ID string } }
	if err := json.Unmarshal([]byte(strings.Split(string(rec), "\n")[0]), &meta); err != nil || meta.Payload.ID == "" {
		t.Fatalf("the recorded conversation's id: %v", err)
	}
	own := meta.Payload.ID // its marks are of this thread
	started := strings.Split(string(rec), "\n")[1]
	if !strings.Contains(started, `"turn_trigger":"exec"`) {
		t.Fatalf("the recorded turn's start: %s", started)
	}
	started = regexp.MustCompile(`"timestamp":"[^"]*"`).ReplaceAllString(started, `"timestamp":"2099-01-01T00:00:00Z"`)
	other := strings.Replace(started, `"turn_trigger":"exec"`, `"turn_trigger":"app_server"`, 1)
	later := string(rec) + started + "\n"
	if got := inFlight(t, codexFiles(t, [2]string{own, later}), time.Time{}); got != "" {
		t.Errorf("a subagent of an earlier codex exec is in flight in a later one: %q", got)
	}
	if got := inFlight(t, codexFiles(t, [2]string{own, string(rec) + other + "\n"}), time.Time{}); got != running[0].Name {
		t.Errorf("a turn of another trigger forgot the subagent in flight: %q", got)
	}
	if got := inFlight(t, codexFiles(t, [2]string{own, later + two}), time.Time{}); got != "Bo" {
		t.Errorf("the later turn's own: %q", got)
	}
}
