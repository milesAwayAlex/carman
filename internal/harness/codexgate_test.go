package harness

import (
	"encoding/json"
	"errors"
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

// codexTreeOf writes conversations' files into a tree of days as Codex keeps
// them, and gives the first one's path. Each is an id and its lines.
func codexTreeOf(t *testing.T, threads ...[2]string) string {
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
		if kept.Len() > 0 { // else it was not there yet
			threads = append(threads, [2]string{codexThreadOf(f), kept.String()})
		}
	}
	return codexTreeOf(t, threads...)
}

// gateOf is a gate that looks at a conversation a moment after the last
// thing its files say, or so long after that.
func gateOf(path string, later ...time.Duration) *CodexGate {
	said := regexp.MustCompile(`(?m)^\{"timestamp":"([^"]*)"`)
	return &CodexGate{now: func() time.Time {
		var last time.Time
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.jsonl"))
		for _, f := range files {
			raw, _ := os.ReadFile(f)
			for _, m := range said.FindAllSubmatch(raw, -1) {
				if at, err := time.Parse(time.RFC3339Nano, string(m[1])); err == nil {
					last = latest(last, at)
				}
			}
		}
		for _, d := range later {
			last = last.Add(d)
		}
		return last.Add(time.Millisecond)
	}}
}

// inFlight are the names of the subagents in flight, a space between them.
func inFlight(t *testing.T, path string, since time.Time) string {
	t.Helper()
	got, err := gateOf(path).InFlight(path, since, 0)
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
		{"its interruption asked for, its own file not there", "intr2", "05:15:27.328", map[int]string{1: "00"}, "/root/probe"},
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
	took := func(s int) string { return at(s, "inter_agent_communication_metadata", `{"trigger_turn":true}`) }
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
			{one, began(1) + took(1) + ended(2, `,"error":"400"`)}}, ""},
		{"send_message to a finished one", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "send_message", "c2") + activity(3, root, "c2", "interacted", one, "/root/one")},
			{one, began(1) + took(1) + ended(2, "")}}, ""},
		{"followup_task to a finished one", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "followup_task", "c2") + activity(3, root, "c2", "interacted", one, "/root/one")},
			{one, began(1) + took(1) + ended(2, "")}}, "/root/one"},
		{"followup_task that was refused", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one") +
			call(3, "followup_task", "c2")}, {one, began(1) + took(1) + ended(2, "")}}, ""},
		{"a forked one's copy of its parent's marks", [][2]string{{root, began(0) + activity(1, root, "c1", "started", two, "/root/two") + activity(2, root, "c2", "started", one, "/root/one")},
			{one, began(0) + activity(1, root, "c1", "started", "01a2a152-0000-7000-8000-000000000009", "/root/copied") + began(2) + took(2) + ended(3, "")},
			{two, began(1) + took(1) + ended(2, "")}}, ""},
		{"a subagent that wrote to the session", [][2]string{{root, began(0) + activity(1, root, "c1", "started", one, "/root/one")},
			{one, began(1) + took(1) + activity(2, one, "c3", "interacted", root, "/root") + ended(3, "")}}, ""},
		{"Codex's older shape, at work", [][2]string{{root, began(0) + at(1, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c1","kind":"started","agent_thread_id":%q,"agent_path":"/root/one"}`, one))},
			{one, began(1)}}, "/root/one"},
		{"Codex's older shape, its interruption asked for, no file", [][2]string{{root, began(0) + at(1, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c1","kind":"started","agent_thread_id":%q,"agent_path":"/root/one"}`, one)) +
			at(2, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c2","kind":"interrupted","agent_thread_id":%q,"agent_path":"/root/one"}`, one))}}, "/root/one"},
	} {
		if got := inFlight(t, codexTreeOf(t, c.threads...), time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
	}
	if _, err := CodexSubagentsInFlight(filepath.Join(t.TempDir(), "none.jsonl"), time.Time{}); err == nil {
		t.Error("a conversation's file that is not there reads as one with no subagent")
	}
	// The session begun another day than its subagent.
	path := codexTreeOf(t, [2]string{root, began(0) + activity(1, root, "c1", "started", one, "/root/one")})
	next := filepath.Join(filepath.Dir(filepath.Dir(path)), "24")
	os.MkdirAll(next, 0o755)
	os.WriteFile(filepath.Join(next, "rollout-2026-12-24T00-00-01-"+one+".jsonl"), []byte(began(1)+took(1)+ended(2, "")), 0o644)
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
	// Made up: two spawned, the first told ended,
	// a call about a third that gave it no work.
	two := `{"timestamp":"2099-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a1"],"receiver_agents":[{"thread_id":"a1","agent_nickname":"Ada"}],"prompt":"one"}}}
{"timestamp":"2099-01-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a2"],"receiver_agents":[{"thread_id":"a2","agent_nickname":"Bo"}],"prompt":"two"}}}
{"timestamp":"2099-01-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"wait_agent","status":"completed","receiver_thread_ids":["a3"]}}}
{"timestamp":"2099-01-01T00:00:04Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"a1\",\"status\":\"shutdown\"}\n</subagent_notification>"}]}}
`
	const id = "01a2a152-0000-7000-8000-000000000001"
	if got := inFlight(t, codexTreeOf(t, [2]string{id, two}), time.Time{}); got != "Bo" {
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
	if got := inFlight(t, codexTreeOf(t, [2]string{own, later}), time.Time{}); got != "" {
		t.Errorf("a subagent of an earlier codex exec is in flight in a later one: %q", got)
	}
	if got := inFlight(t, codexTreeOf(t, [2]string{own, string(rec) + other + "\n"}), time.Time{}); got != running[0].Name {
		t.Errorf("a turn of another trigger forgot the subagent in flight: %q", got)
	}
	if got := inFlight(t, codexTreeOf(t, [2]string{own, later + two}), time.Time{}); got != "Bo" {
		t.Errorf("the later turn's own: %q", got)
	}
}

// A made-up conversation's lines, in Codex's own order of keys, at
// thousandths of a second after an hour.
type codexLines struct{ of string }

func (c codexLines) line(ms int, kind, payload string) string {
	return fmt.Sprintf(`{"timestamp":"2026-12-23T05:00:%02d.%03dZ","type":%q,"payload":%s}`+"\n", ms/1000, ms%1000, kind, payload)
}
func (c codexLines) meta(more string) string {
	return c.line(0, "session_meta", fmt.Sprintf(`{"id":%q%s}`, c.of, more))
}
func (c codexLines) began(ms int) string {
	return c.line(ms, "event_msg", `{"type":"task_started","turn_attribution":{"turn_trigger":"exec"}}`)
}
func (c codexLines) ended(ms int) string { return c.line(ms, "event_msg", `{"type":"task_complete"}`) }
func (c codexLines) activity(ms int, call, kind, id, path string) string {
	return c.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"SubAgentActivity","id":%q,"kind":%q,"agent_thread_id":%q,"agent_path":%q}}`, c.of, call, kind, id, path))
}
func (c codexLines) call(ms int, tool, id string) string {
	return c.line(ms, "response_item", fmt.Sprintf(`{"type":"function_call","namespace":"collaboration","name":%q,"call_id":%q}`, tool, id))
}

func (c codexLines) took(ms int) string {
	return c.line(ms, "inter_agent_communication_metadata", `{"trigger_turn":true}`)
}
func (c codexLines) heard(ms int) string {
	return c.line(ms, "inter_agent_communication_metadata", `{"trigger_turn":false}`)
}
func (c codexLines) message(ms int) string {
	return c.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"UserMessage","id":"m%d"}}`, c.of, ms))
}
func (c codexLines) event(ms int) string { return c.line(ms, "event_msg", `{"type":"user_message"}`) }

// M8: found in review: work given as a subagent's turn ends, or while it
// is interrupted. The gate reads every file before it decides (a sibling
// may have given the work, whichever was named first), and sets the tasks
// given against those taken up: it holds for one no turn has taken up,
// however long ago given, as long as it may still begin one, which is a few
// seconds after the turn before ended; and not for an agent that is closed.
func TestM8WorkGivenAsASubagentsTurnEnds(t *testing.T) {
	r, a, b := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}, codexLines{"01a2a152-0000-7000-8000-000000000003"}
	spawnA, spawnB := r.activity(1, "c1", "started", a.of, "/root/a"), r.activity(1, "c2", "started", b.of, "/root/b")
	first := a.began(2) + a.took(2)
	sibling := b.began(2) + b.took(2) + b.call(10, "followup_task", "c3") + b.activity(11, "c3", "interacted", a.of, "/root/a") + b.ended(12)
	follow := r.call(3, "followup_task", "c3") + r.activity(3, "c3", "interacted", a.of, "/root/a")
	collab := func(ms int, tool, id, status string) string {
		return r.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"CollabAgentToolCall","id":%q,"tool":%q,"status":%q,"receiver_thread_ids":[%q],"receiver_agents":[{"thread_id":%q,"agent_nickname":"Ada"}]}}`, r.of, id, tool, status, a.of, a.of))
	}
	v1 := r.began(0) + collab(1, "spawn_agent", "c1", "completed")
	for _, c := range []struct {
		what    string
		threads [][2]string
		want    string
	}{
		{"by a sibling named after it", [][2]string{{r.of, r.began(0) + spawnA + spawnB}, {a.of, first + a.ended(4)}, {b.of, sibling}}, "/root/a"},
		{"by a sibling named before it", [][2]string{{r.of, r.began(0) + spawnB + spawnA}, {a.of, first + a.ended(4)}, {b.of, sibling}}, "/root/a"},
		{"while its turn ran, which did not take it up", [][2]string{{r.of, r.began(0) + spawnA + follow}, {a.of, first + a.ended(4)}}, "/root/a"},
		{"while its turn ran, long before that ended", [][2]string{{r.of, r.began(0) + spawnA + follow}, {a.of, first + a.ended(40000)}}, "/root/a"},
		{"while its turn ran, which was interrupted", [][2]string{{r.of, r.began(0) + spawnA + follow + r.activity(5, "c4", "interrupted", a.of, "/root/a")}, {a.of, first + a.line(4, "event_msg", `{"type":"turn_aborted"}`)}}, "/root/a"},
		{"while its turn ran, which took it up", [][2]string{{r.of, r.began(0) + spawnA + follow}, {a.of, first + a.took(3) + a.ended(4)}}, ""},
		{"the next turn took it up and ended", [][2]string{{r.of, r.began(0) + spawnA + follow}, {a.of, first + a.ended(4) + a.began(6) + a.took(6) + a.ended(8)}}, ""},
		{"a message heard is no task taken up", [][2]string{{r.of, r.began(0) + spawnA + follow}, {a.of, first + a.heard(3) + a.ended(4)}}, "/root/a"},
		{"by a call that was refused", [][2]string{{r.of, r.began(0) + spawnA + r.call(5, "followup_task", "c3")}, {a.of, first + a.ended(4)}}, ""},
		{"the same call said twice", [][2]string{{r.of, r.began(0) + spawnA + spawnA}, {a.of, first + a.ended(4)}}, ""},
		{"interrupted before it took its task up", [][2]string{{r.of, r.began(0) + spawnA}, {a.of, a.began(2) + a.ended(4)}}, "/root/a"},
		{"v1's send_input, not taken up", [][2]string{{r.of, v1 + collab(6, "send_input", "c2", "completed")}, {a.of, a.began(2) + a.message(2) + a.ended(4)}}, "Ada"},
		{"v1's send_input, taken up", [][2]string{{r.of, v1 + collab(6, "send_input", "c2", "completed")}, {a.of, a.began(2) + a.message(2) + a.ended(4) + a.began(5) + a.message(5) + a.ended(7)}}, ""},
		{"v1's send_input, taken up in the older shape of file", [][2]string{{r.of, v1 + collab(6, "send_input", "c2", "completed")}, {a.of, a.began(2) + a.event(2) + a.message(2) + a.event(3) + a.ended(4)}}, ""},
		{"v1's send_input, said to have failed as the turn before had", [][2]string{{r.of, v1 + collab(6, "send_input", "c2", "failed")}, {a.of, a.began(2) + a.message(2) + a.ended(4)}}, "Ada"},
		{"v1's send_input, then closed", [][2]string{{r.of, v1 + collab(6, "send_input", "c2", "completed") + collab(7, "close_agent", "c3", "completed")}, {a.of, a.began(2) + a.message(2) + a.ended(4)}}, ""},
	} {
		tree := codexTreeOf(t, c.threads...)
		if got := inFlight(t, tree, time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
		if got, err := gateOf(tree, codexBegins).InFlight(tree, time.Time{}, 0); err != nil || len(got) != 0 {
			t.Errorf("%s, all at rest since: %+v, %v", c.what, got, err)
		}
	}
}

// M8: found in review: a session begun by an older Codex, whose file names
// none of its subagents (v1's calls are not kept in it): theirs say whose
// they are. One of another session, one that ended, and one of a process
// before are not in flight.
func TestM8ASubagentTheSessionsFileDoesNotName(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	meta := func(session string) string {
		return a.meta(fmt.Sprintf(`,"session_id":%q,"source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"agent_nickname":"Ada"}}}`, session, session))
	}
	root := r.meta(`,"history_mode":"legacy"`) + r.began(0)
	for _, c := range []struct{ what, child, want string }{
		{"at work", meta(r.of) + a.began(2), "Ada"},
		{"its turn not begun", meta(r.of), "Ada"},
		{"ended", meta(r.of) + a.began(2) + a.ended(3), ""},
		{"another session's", meta("01a2a152-0000-7000-8000-00000000000a") + a.began(2), ""},
		{"no subagent", a.meta(fmt.Sprintf(`,"session_id":%q,"source":"exec"`, r.of)) + a.began(2), ""},
	} {
		if got := inFlight(t, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, c.child}), time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
	}
	if got := inFlight(t, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, meta(r.of) + a.began(2)}), time.Now().Add(time.Hour)); got != "" {
		t.Errorf("one whose file was last written before the process began: %q", got)
	}
	// Its file written since (or copied, to another volume), and nothing in
	// it but of before.
	if got := inFlight(t, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, meta(r.of) + a.began(2)}), time.Date(2026, 12, 23, 5, 1, 0, 0, time.UTC)); got != "" {
		t.Errorf("one an earlier process left: %q", got)
	}
}

// M8: found in review: what cannot be read is said, and is not taken for
// no subagent: a line that may be a mark and does not read, one cut short,
// a file gone or a directory that does not open. A line of an earlier
// process is nothing to this one.
func TestM8WhatTheGateCannotReadIsSaid(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	spawn := r.activity(1, "c1", "started", a.of, "/root/a")
	done := a.meta("") + a.began(2) + a.took(2) + a.ended(3)
	since := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		what, root, child string
		since             time.Time
		bad               bool
	}{
		{"a mark that does not read", r.meta("") + `{"SubAgentActivity" broken` + "\n" + spawn, done, since, true},
		{"a mark with a field of another shape", r.meta("") + r.line(1, "event_msg", `{"type":"item_completed","item":{"type":"SubAgentActivity","kind":7}}`), done, since, true},
		{"a line cut in a subagent's file", r.meta("") + spawn, done + a.began(4)[:90], since, true},
		{"a line cut before it says anything", r.meta("") + spawn, done + `{"time`, since, true},
		{"a line that is no mark, cut", r.meta("") + spawn + r.line(4, "response_item", `{"type":"reasoning","text":"long"}`)[:100], done, since, false},
		{"a message whose content is of another shape", r.meta("") + spawn + r.line(4, "response_item", `{"type":"message","role":"user","content":"<subagent_notification>"}`), done, since, false},
		{"a line an earlier process cut", r.meta("") + spawn + r.began(4)[:90], done, since.Add(time.Hour), false},
		{"another line written behind that", r.meta("") + r.began(4)[:90] + spawn, done, since.Add(time.Hour), false},
	} {
		got, err := CodexSubagentsInFlight(codexTreeOf(t, [2]string{r.of, c.root}, [2]string{a.of, c.child}), c.since)
		if (err != nil) != c.bad || len(got) != 0 {
			t.Errorf("%s: %+v, %v", c.what, got, err)
		}
	}
	// A file that was there and is gone, and one written anew.
	path := codexTreeOf(t, [2]string{r.of, r.meta("") + spawn}, [2]string{a.of, done})
	child := filepath.Join(filepath.Dir(path), "rollout-2026-12-23T05-00-00-"+a.of+".jsonl")
	var g CodexGate
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
	if err := os.Rename(child, child+".away"); err != nil {
		t.Fatal(err)
	}
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 0 {
		t.Errorf("one that had ended, its file gone: %+v, %v", got, err)
	}
	for what, write := range map[string]func(string) error{
		"in another's place": func(text string) error {
			os.WriteFile(child+".new", []byte(text), 0o644)
			return os.Rename(child+".new", child)
		},
		"over itself": func(text string) error { return os.WriteFile(child, []byte(text), 0o644) },
	} {
		if err := write(done); err != nil {
			t.Fatal(err)
		}
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 0 {
			t.Errorf("%s: %+v, %v", what, got, err)
		}
		// Longer than what was read, and another from its beginning.
		if err := write(a.meta("") + a.began(4) + a.took(4) + strings.Repeat(a.line(5, "response_item", `{"type":"reasoning"}`), 9)); err != nil {
			t.Fatal(err)
		}
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 1 {
			t.Errorf("%s, at work now: %+v, %v", what, got, err)
		}
	}
	// A directory of days that does not open.
	shut := filepath.Join(filepath.Dir(filepath.Dir(path)), "22")
	os.Mkdir(shut, 0)
	if _, err := os.ReadDir(shut); err != nil {
		if _, err := g.InFlight(path, time.Time{}, 0); err == nil {
			t.Error("a directory that does not open is not said")
		}
	}
}

// M8: found in review: a person at the terminal who takes the conversation
// back to an earlier prompt gives it another file, named by the
// conversation and by itself. Its subagents are read, and those the file
// before it named.
func TestM8AConversationTakenBackToAnEarlierPrompt(t *testing.T) {
	r, a, b := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}, codexLines{"01a2a152-0000-7000-8000-000000000003"}
	path := codexTreeOf(t, [2]string{r.of, r.meta("") + r.activity(1, "c1", "started", a.of, "/root/a")}, [2]string{a.of, a.began(2)}, [2]string{b.of, b.began(12)})
	back := filepath.Join(filepath.Dir(path), "rollout-2026-12-23T05-00-09-"+r.of+"_01a2a152-0000-7000-8000-00000000000f.jsonl")
	if err := os.WriteFile(back, []byte(r.meta("")+r.activity(11, "c2", "started", b.of, "/root/b")), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := codexThreadOf(back); got != r.of {
		t.Errorf("the file is of %q", got)
	}
	if got := inFlight(t, back, time.Time{}); got != "/root/a /root/b" {
		t.Errorf("in flight %q; want both", got)
	}
}

// M8: found in review: a forked subagent whose file has its caller's marks
// alone, that one's open turn ended as the fork was made, is one that has
// not begun: it holds. Where its own marks begin is said by an ordinal; and
// in the older shape of file by its own settings, which Codex writes at
// once with what it copied, whatever the ids of the turns say.
func TestM8AForkWithItsCallersMarksAlone(t *testing.T) {
	r, a, b := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}, codexLines{"01a2a152-0000-7000-8000-000000000003"}
	mark := func(ordinal int, kind, turn string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-23T05:00:00.002Z","ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", ordinal, kind, turn)
	}
	settings := func(of string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-23T05:00:00.002Z","ordinal":3,"type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":%q}}`+"\n", of)
	}
	root := r.began(0) + r.activity(1, "c1", "started", a.of, "/root/a")
	forked := `,"forked_from_id":"` + r.of + `"`
	for what, begins := range map[string]string{"said by an ordinal": forked + `,"subagent_history_start_ordinal":3`, "by its settings": forked} {
		for _, turn := range []string{"01a2a152-0000-7000-8000-000000000001", "ffffffff-0000-4000-8000-000000000001"} {
			// Another agent the caller had, which ended since, is no work of
			// the fork's.
			copied := a.meta(begins) + settings(r.of) + mark(1, "task_started", turn) + mark(2, "turn_aborted", turn) +
				strings.Replace(a.line(2, "event_msg", fmt.Sprintf(`{"type":"sub_agent_activity","event_id":"c0","kind":"started","agent_thread_id":%q,"agent_path":"/root/b"}`, b.of)), `"type"`, `"ordinal":2,"type"`, 1)
			for _, own := range []string{"01a2a152-0000-7000-8000-000000000005", "00000000-0000-4000-8000-000000000001"} {
				for _, c := range []struct{ what, more, want string }{
					{"that has not begun", settings(a.of), "/root/a"},
					{"at work", settings(a.of) + mark(3, "task_started", own), "/root/a"},
					{"that ended", settings(a.of) + mark(3, "task_started", own) + a.took(3) + mark(4, "task_complete", own), ""},
				} {
					if got := inFlight(t, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, copied + c.more}), time.Time{}); got != c.want {
						t.Errorf("%s: a fork %s, turns %s and %s: %q", what, c.what, turn, own, got)
					}
				}
			}
			if got := inFlight(t, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, copied}), time.Time{}); got != "/root/a" {
				t.Errorf("%s: a fork that says nothing of its own: %q", what, got)
			}
		}
	}
	// The session itself a fork: what it copied is not its own, and one that
	// does not say where its own begins is not told by.
	if got := inFlight(t, codexTreeOf(t, [2]string{r.of, r.meta(forked) + r.activity(1, "c1", "started", a.of, "/root/a") + settings(r.of) + r.activity(2, "c2", "started", b.of, "/root/b")}), time.Time{}); got != "/root/b" {
		t.Errorf("of a session that is a fork: %q", got)
	}
	if got, err := CodexSubagentsInFlight(codexTreeOf(t, [2]string{r.of, r.meta(forked) + r.activity(1, "c1", "started", a.of, "/root/a")}), time.Time{}); err == nil {
		t.Errorf("a session that does not say where its own begins: %+v and no word of it", got)
	}
}

// M8: found in review: an interruption, which may drop what a turn had and
// had not said it took up, on no file; and a task's words, which are the
// same in the call and where it is taken up: v1's prompt and message, v2's
// sealed message. A task not said to be taken up holds for the moment one
// that waits needs to begin, whatever may have become of it; and what is on
// no file to its end holds no later turn.
func TestM8AnInterruptionMayDropWork(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	collab := func(ms int, tool, id, prompt string) string {
		return r.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"CollabAgentToolCall","id":%q,"tool":%q,"status":"completed","receiver_thread_ids":[%q],"receiver_agents":[{"thread_id":%q,"agent_nickname":"Ada"}],"prompt":%q}}`, r.of, id, tool, a.of, a.of, prompt))
	}
	message := func(ms int, content string) string {
		return a.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"UserMessage","content":[%s]}}`, a.of, content))
	}
	says := func(ms int, words string) string { return message(ms, fmt.Sprintf(`{"type":"text","text":%q}`, words)) }
	event := func(ms int, words string) string {
		return a.line(ms, "event_msg", fmt.Sprintf(`{"type":"user_message","message":%q}`, words))
	}
	aborted := func(ms int) string { return a.line(ms, "event_msg", `{"type":"turn_aborted"}`) }
	call := func(ms int, tool, id, words string) string {
		return r.line(ms, "response_item", fmt.Sprintf(`{"type":"function_call","name":%q,"arguments":%q,"call_id":%q}`, tool, fmt.Sprintf(`{"message":%q}`, words), id))
	}
	spawn := call(1, "spawn_agent", "c1", "first") + r.activity(1, "c1", "started", a.of, "/root/a")
	follow := func(ms int, id, words string) string {
		return call(ms, "followup_task", id, words) + r.activity(ms, id, "interacted", a.of, "/root/a")
	}
	stop := func(ms int) string { return r.activity(ms, "i1", "interrupted", a.of, "/root/a") }
	took := func(ms int, words string) string {
		return a.took(ms) + a.line(ms, "response_item", fmt.Sprintf(`{"type":"agent_message","content":[{"type":"input_text","text":"Message Type: NEW_TASK\nPayload:\n"},{"type":"encrypted_content","encrypted_content":%q}]}`, words))
	}
	plain := func(ms int, words string) string {
		return a.took(ms) + a.line(ms, "response_item", fmt.Sprintf(`{"type":"agent_message","content":[{"type":"input_text","text":%q}]}`, "Message Type: NEW_TASK\nPayload:\n"+words))
	}
	head := "Message Type: NEW_TASK\nPayload:\nread"
	v1, v2 := r.began(0)+collab(1, "spawn_agent", "c1", "first"), r.began(0)+spawn
	begun := a.meta("") + a.began(2)
	for _, c := range []struct{ what, root, child, want string }{
		// All that was given was taken up: held for not a moment.
		{"v1: the words of each", v1 + collab(3, "send_input", "c2", "second"), begun + says(2, "first") + says(4, "second") + a.ended(5), ""},
		{"v1: in the older shape of file", v1 + collab(3, "send_input", "c2", "second"), begun + event(2, "first") + event(4, "second") + a.ended(5), ""},
		{"v1: parts that are no text", v1 + collab(3, "send_input", "c2", "[mention:$notes](/work/notes)\n[skill:$run](/work/run)\n[local_image:/work/a.png]\n[image]\nlook"),
			begun + says(2, "first") + message(4, `{"type":"mention","name":"notes","path":"/work/notes"},{"type":"skill","name":"run","path":"/work/run"},{"type":"local_image","path":"/work/a.png"},{"type":"image","image_url":"data:"},{"type":"text","text":"look"}`) + a.ended(5), ""},
		{"v2: sealed, and in plain words", v2 + follow(3, "c2", "second"), begun + took(2, "first") + plain(4, "second") + a.ended(5), ""},
		{"a person's own message to the subagent", v1, begun + says(2, "first") + says(4, "mine") + a.ended(5), ""},
		// One waits, or was dropped, which looks the same.
		{"v1: one dropped by the redirection that was taken up", v1 + collab(3, "send_input", "c2", "queued") + collab(5, "send_input", "c3", "redirected"),
			begun + says(2, "first") + aborted(4) + a.began(6) + says(6, "redirected") + a.ended(8), "Ada"},
		{"v1: the redirection in the same words", v1 + collab(3000, "send_input", "c2", "queued") + collab(5003, "send_input", "c3", "queued"),
			begun + says(2, "first") + aborted(5000) + a.began(5002) + says(5010, "queued") + a.ended(8000), "Ada"},
		{"v1: the end of the first in the words of the next", r.began(0) + collab(1, "spawn_agent", "c1", head) + collab(6, "send_input", "c2", "read"),
			begun + says(2, head) + a.ended(4), "Ada"},
		{"v1: a person's own message, and one that waits", v1 + collab(5, "send_input", "c2", "second"), begun + says(2, "first") + says(4, "mine") + a.ended(5), "Ada"},
		{"v2: the same words twice, one taken up", v2 + follow(3000, "c2", "again") + follow(5020, "c3", "again"),
			begun + took(2, "first") + aborted(5050) + a.began(5055) + took(7000, "again") + a.ended(7010), "/root/a"},
		{"v2: one given well before the turn that took up the other", v2 + follow(3000, "c2", "one") + follow(5020, "c3", "other"),
			begun + took(2, "first") + aborted(5050) + a.began(6060) + took(7000, "one") + a.ended(7010), "/root/a"},
		{"v2: interrupted before it said what it took up", v2 + stop(4), begun + aborted(5), "/root/a"},
		{"v2: more given, and an interruption asked for, before any turn is on file", v2 + follow(11, "c2", "second") + stop(12), a.meta(""), "/root/a"},
	} {
		tree := codexTreeOf(t, [2]string{r.of, c.root}, [2]string{a.of, c.child})
		if got := inFlight(t, tree, time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
		if got, err := gateOf(tree, codexBegins).InFlight(tree, time.Time{}, 0); err != nil || len(got) != 0 {
			t.Errorf("%s, all at rest since: %+v, %v", c.what, got, err)
		}
		// And at work again, it is seen for as long as that lasts.
		at := codexTreeOf(t, [2]string{r.of, c.root}, [2]string{a.of, c.child + a.began(9000)})
		if got, err := gateOf(at, time.Hour).InFlight(at, time.Time{}, 0); err != nil || len(got) != 1 {
			t.Errorf("%s, at work since: %+v, %v", c.what, got, err)
		}
	}
}

// M8: found in review: what holds only for a while does not hold again, and
// what no file names holds only as long as it may still begin.
func TestM8AHoldThatPassedDoesNotComeBack(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	collab := func(ms int, tool, id, status, prompt string) string {
		return r.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"CollabAgentToolCall","id":%q,"tool":%q,"status":%q,"receiver_thread_ids":[%q],"receiver_agents":[{"thread_id":%q,"agent_nickname":"Ada"}],"prompt":%q}}`, r.of, id, tool, status, a.of, a.of, prompt))
	}
	says := func(ms int, words string) string {
		return a.line(ms, "event_msg", fmt.Sprintf(`{"type":"item_completed","thread_id":%q,"item":{"type":"UserMessage","content":[{"type":"text","text":%q}]}}`, a.of, words))
	}
	aborted := func(ms int) string { return a.line(ms, "event_msg", `{"type":"turn_aborted"}`) }
	look := func(what string, tree string, later time.Duration, want int) {
		t.Helper()
		if got, err := gateOf(tree, later).InFlight(tree, time.Time{}, 0); err != nil || len(got) != want {
			t.Errorf("%s, %s later: %+v, %v; want %d", what, later, got, err, want)
		}
	}
	// One dropped by an interruption, and more work since, all taken up.
	root := r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first") + collab(600, "send_input", "c2", "completed", "steer") + collab(1100, "send_input", "c3", "completed", "redirect")
	child := a.meta("") + a.began(2) + says(2, "first") + aborted(1199) + a.began(1200) + says(1200, "redirect") + a.ended(2000)
	look("one dropped", codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 1)
	root += collab(20000, "send_input", "c4", "completed", "later")
	child += a.began(20001) + says(20001, "later") + a.ended(21100)
	look("one dropped, and another done since", codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 0)
	look("and one that waits", codexTreeOf(t, [2]string{r.of, root + collab(21050, "send_input", "c5", "completed", "last")}, [2]string{a.of, child}), 0, 1)
	// The same, with never a rest of ten seconds: over with the first turn
	// begun so long after.
	root = r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first") + collab(800, "send_input", "c2", "completed", "steer") + collab(1100, "send_input", "c3", "completed", "redirect")
	child = a.meta("") + a.began(2) + says(2, "first") + aborted(1000) + a.began(1101) + says(1101, "redirect") + a.ended(12000)
	look("one dropped, before a long turn", codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 1)
	for i, ms := range []int{17000, 33000} {
		words := fmt.Sprint("later ", i)
		root += collab(ms, "send_input", words, "completed", words)
		child += a.began(ms+1) + says(ms+1, words) + a.ended(ms+11000)
		look("one dropped, and "+words, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 0)
	}
	// The same, each later one in the words of the one dropped: its call's
	// mark written before its turn began, or once that said it took it up.
	for _, late := range []int{0, 60} {
		root = r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first") + collab(800, "send_input", "c2", "completed", "go on") + collab(1100, "send_input", "c3", "completed", "redirect")
		child = a.meta("") + a.began(2) + says(2, "first") + aborted(1000) + a.began(1101) + says(1101, "redirect") + a.ended(12000)
		for _, ms := range []int{17000, 32000, 46000} {
			root += collab(ms+late, "send_input", fmt.Sprint("d", ms), "completed", "go on")
			child += a.began(ms+1) + says(ms+50, "go on") + a.ended(ms+11000)
			look(fmt.Sprintf("one dropped, and the same words at %d ms, the mark %d later", ms, late), codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 0)
		}
	}
	// The same, each taken up as its turn ends, before its call's mark.
	root = r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first") + collab(800, "send_input", "c2", "completed", "go on") + collab(1100, "send_input", "c3", "completed", "redirect")
	child = a.meta("") + a.began(2) + says(2, "first") + aborted(1000) + a.began(1101) + says(1101, "redirect") + a.ended(12000)
	for i, ms := range []int{17000, 24000, 31000, 38000, 45000, 52000} {
		words := fmt.Sprint("task ", i)
		root += collab(ms, "send_input", words, "completed", words)
		child += a.began(ms+1) + says(ms+5, words)
		if i%2 == 0 {
			child += says(ms+2999, "go on")
			root += collab(ms+3000+i/2, "send_input", "s"+words, "completed", "go on")
		}
		child += a.ended(ms + 3000)
		look("one dropped, and the same words as a turn ended, "+words, codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 0)
	}
	// One lost, and given again: its call's mark comes after its turn, as the
	// next runs. Where that one began more than ten seconds after the loss,
	// the one lost is over with it; before that, it may still be to come.
	for _, c := range []struct{ again, mark, next, want int }{
		{10098, 10100, 10101, 0}, {10098, 10102, 10101, 0}, {9000, 9004, 9003, 1},
	} {
		root = r.began(0) + collab(100, "spawn_agent", "c1", "completed", "go on") + collab(c.mark, "send_input", "c2", "completed", "go on")
		child = a.meta("") + a.began(101) + aborted(102) + a.began(c.again) + says(c.again+1, "go on") + a.ended(c.again+2) +
			a.began(c.next) + says(c.next+2, "a person's") + a.ended(c.next+1900)
		at := codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child})
		look(fmt.Sprintf("one lost, given again at %d ms, marked at %d", c.again, c.mark), at, 0, c.want)
		look(fmt.Sprintf("one lost, given again at %d ms, at rest", c.again), at, codexBegins+time.Millisecond, 0)
	}
	// A person's own message, long before a task in its words.
	root = r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first")
	child = a.meta("") + a.began(2) + says(2, "first") + a.ended(3) + a.began(8000) + says(8001, "go on") + a.ended(20000)
	look("a person's words", codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 0)
	look("a person's words, given again since", codexTreeOf(t, [2]string{r.of, root + collab(25000, "send_input", "c2", "completed", "go on")}, [2]string{a.of, child}), 0, 1)
	// Two in the same words, the first of which waited out a long turn: the
	// next turn said it took that one, and the other waits.
	root = r.began(0) + collab(1, "spawn_agent", "c1", "completed", "first") + collab(800, "send_input", "c2", "completed", "go on") + collab(13000, "send_input", "c3", "completed", "go on")
	child = a.meta("") + a.began(2) + says(2, "first") + a.ended(12000) + a.began(12001) + says(13001, "go on") + a.ended(13002)
	look("the same words again", codexTreeOf(t, [2]string{r.of, root}, [2]string{a.of, child}), 0, 1)
	// One resumed, whose every new input was refused.
	refused := codexTreeOf(t, [2]string{r.of, r.began(0) + collab(1, "send_input", "c1", "failed", "one") + collab(900, "send_input", "c2", "failed", "two")}, [2]string{a.of, a.meta("")})
	look("refused twice", refused, 0, 1)
	look("refused twice", refused, codexBegins, 0)
	// One made for a call that was cut before it gave it anything.
	forked := codexTreeOf(t, [2]string{r.of, r.meta("") + r.began(0)},
		[2]string{a.of, a.meta(fmt.Sprintf(`,"session_id":%q,"forked_from_id":%q,"subagent_history_start_ordinal":3,"source":{"subagent":{"thread_spawn":{"agent_path":"/root/a"}}}`, r.of, r.of))})
	look("made and given nothing", forked, 0, 1)
	look("made and given nothing", forked, codexBegins, 0)
}

// M8: found in review: two callers' tasks of one moment, which their files
// give in no order, whichever is read first: each one taken up settles its
// own, and one given since is not taken for either.
func TestM8TasksOfTwoCallersInOneMoment(t *testing.T) {
	r, a, b := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}, codexLines{"01a2a152-0000-7000-8000-000000000003"}
	gives := func(c codexLines, ms int, id, words string) string {
		return c.line(ms, "response_item", fmt.Sprintf(`{"type":"function_call","name":"followup_task","arguments":%q,"call_id":%q}`, fmt.Sprintf(`{"message":%q}`, words), id)) +
			c.activity(ms, id, "interacted", a.of, "/root/a")
	}
	took := func(ms int, words string) string {
		return a.took(ms) + a.line(ms, "response_item", fmt.Sprintf(`{"type":"agent_message","content":[{"type":"input_text","text":"Message Type: NEW_TASK\nPayload:\n"},{"type":"encrypted_content","encrypted_content":%q}]}`, words))
	}
	root := r.began(0) + r.line(1, "response_item", `{"type":"function_call","name":"spawn_agent","arguments":"{\"message\":\"first\"}","call_id":"c1"}`) +
		r.activity(1, "c1", "started", a.of, "/root/a") + r.activity(1, "c2", "started", b.of, "/root/b")
	child := a.meta("") + a.began(2) + took(2, "first") + a.ended(3) + a.began(10) + took(10, "one") + took(10, "two") + a.ended(12)
	for _, c := range []struct{ what, root, sibling, want string }{
		{"both taken up", gives(r, 10, "c4", "two"), gives(b, 10, "c3", "one"), ""},
		{"the session gives another", gives(r, 10, "c4", "two") + gives(r, 14, "c5", "three"), gives(b, 10, "c3", "one"), "/root/a"},
		{"the sibling gives another", gives(r, 10, "c4", "two"), gives(b, 10, "c3", "one") + gives(b, 14, "c5", "three"), "/root/a"},
	} {
		tree := codexTreeOf(t, [2]string{r.of, root + c.root}, [2]string{a.of, child}, [2]string{b.of, b.meta("") + b.began(2) + b.took(2) + c.sibling + b.ended(20)})
		if got := inFlight(t, tree, time.Time{}); got != c.want {
			t.Errorf("%s: in flight %q; want %q", c.what, got, c.want)
		}
	}
}

// M8: found in review: what a gate keeps from Stop to Stop, and what it
// finds of the subagents no file names, is what a new one would find.
func TestM8AGateKeepsNothingThatIsNoLongerSo(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	names := func(got []CodexSubagent) string {
		var out []string
		for _, s := range got {
			out = append(out, s.Name)
		}
		return strings.Join(out, " ")
	}
	of := func(path, id string) string {
		return filepath.Join(filepath.Dir(path), "rollout-2026-12-23T05-00-00-"+id+".jsonl")
	}
	spawned := func(session string) string {
		return a.meta(fmt.Sprintf(`,"session_id":%q,"source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"agent_nickname":"Ada"}}}`, session, session))
	}
	// One no file names, by the kernel's clock written a little before the
	// process began.
	path := codexTreeOf(t, [2]string{r.of, r.meta("") + r.began(1000)}, [2]string{a.of, spawned(r.of) + a.began(1002)})
	at := time.Date(2026, 12, 23, 5, 0, 0, 999e6, time.UTC)
	if err := os.Chtimes(of(path, a.of), at, at); err != nil {
		t.Fatal(err)
	}
	if got := inFlight(t, path, time.Time{}); got != "Ada" {
		t.Errorf("written by a clock behind: %q", got)
	}
	// Another session's file, and this one's in its place.
	g := new(CodexGate)
	other := "01a2a152-0000-7000-8000-00000000000a"
	for _, c := range []struct{ session, want string }{{other, ""}, {r.of, "Ada"}, {other, ""}} {
		next := of(path, a.of) + ".new"
		os.WriteFile(next, []byte(spawned(c.session)+a.began(1002)), 0o644)
		if err := os.Rename(next, of(path, a.of)); err != nil {
			t.Fatal(err)
		}
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != c.want {
			t.Errorf("of session %s in the other's place: %q, %v; want %q", c.session, names(got), err, c.want)
		}
	}
	// One no file names, gone while it worked.
	g = new(CodexGate)
	path = codexTreeOf(t, [2]string{r.of, r.meta("") + r.began(1000)}, [2]string{a.of, spawned(r.of) + a.began(1002)})
	for what := range 3 {
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != "Ada" {
			t.Errorf("one no file names, at Stop %d: %q, %v", what, names(got), err)
		}
		os.Remove(of(path, a.of))
	}
	// A first line that says nothing, or another's, or not whose it is.
	for _, head := range []string{`{"type":"session_meta","payload":7}` + "\n", r.meta(""), a.meta(`,"source":{"subagent":{"thread_spawn":{}}}`)} {
		path := codexTreeOf(t, [2]string{r.of, r.meta("") + r.began(1)}, [2]string{a.of, head + a.began(2)})
		if got, err := CodexSubagentsInFlight(path, time.Time{}); err == nil {
			t.Errorf("a file that does not say whose it is, %q: %+v and no word of it", head, got)
		}
	}
	// Written over at the same length, its end the same.
	rest := a.line(4, "response_item", `{"type":"reasoning","text":"`+strings.Repeat("x", 2048)+`"}`)
	spawn := r.meta("") + r.activity(1, "c1", "started", a.of, "/root/a")
	ended := a.meta("") + a.began(2) + a.took(2) + a.ended(3)
	again := strings.Replace(ended, `"task_complete"}`, `"task_started" }`, 1)
	path = codexTreeOf(t, [2]string{r.of, spawn}, [2]string{a.of, ended + rest})
	g = new(CodexGate)
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
	if len(again) != len(ended) {
		t.Fatal("not of one length")
	}
	os.WriteFile(of(path, a.of), []byte(again+rest), 0o644)
	os.Chtimes(of(path, a.of), at, at)
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != "/root/a" {
		t.Errorf("written over at one length: %q, %v", names(got), err)
	}
	// Its file gone while it worked: it works, at each Stop, until its
	// caller is told it ended; and one given more since does too.
	os.Remove(of(path, a.of))
	for range 3 {
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != "/root/a" {
			t.Errorf("its file gone: %q, %v", names(got), err)
		}
	}
	more := func(text string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.WriteString(text)
	}
	more(r.activity(5, "e1", "completed", a.of, "/root/a"))
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || len(got) != 0 {
		t.Errorf("its file gone, told ended: %+v, %v", got, err)
	}
	more(r.call(6, "followup_task", "c2") + r.activity(6, "c2", "interacted", a.of, "/root/a"))
	if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != "/root/a" {
		t.Errorf("its file gone, given more: %+v, %v", got, err)
	}
	// Archived while it worked, by a person at a terminal, and what it does
	// from there: seen by a gate that read it before, and by a new one.
	for _, c := range []struct{ what, root, child, want string }{
		{"works on", "", "", "/root/a"},
		{"ended", "", a.ended(9), ""},
		{"interrupted", "", a.line(9, "event_msg", `{"type":"turn_aborted"}`), ""},
		{"given more", r.call(10, "followup_task", "c2") + r.activity(10, "c2", "interacted", a.of, "/root/a"), a.ended(9), "/root/a"},
		{"at work on more", r.call(10, "followup_task", "c2") + r.activity(10, "c2", "interacted", a.of, "/root/a"), a.ended(9) + a.began(11) + a.took(11), "/root/a"},
	} {
		path = codexTreeOf(t, [2]string{r.of, r.meta("") + r.activity(1, "c1", "started", a.of, "/root/a")}, [2]string{a.of, a.meta("") + a.began(2) + a.took(2)})
		g = gateOf(path)
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != "/root/a" {
			t.Errorf("before it was archived: %q, %v", names(got), err)
		}
		from := of(path, a.of)
		archive := filepath.Join(filepath.Dir(from), "../../../../archived_sessions")
		if err := os.MkdirAll(archive, 0o755); err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(archive, filepath.Base(from))
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		more(c.root)
		was := path
		path = to
		more(c.child)
		path = was
		for how, g := range map[string]*CodexGate{"read before": g, "new": gateOf(path)} {
			for range 2 {
				if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != c.want {
					t.Errorf("archived, %s, a gate %s: %q, %v; want %q", c.what, how, names(got), err, c.want)
				}
			}
		}
		if err := os.Rename(to, from); err != nil {
			t.Fatal(err)
		}
		if got, err := g.InFlight(path, time.Time{}, 0); err != nil || names(got) != c.want {
			t.Errorf("taken back, %s: %q, %v; want %q", c.what, names(got), err, c.want)
		}
	}
	// Another conversation between two looks at one, begun later.
	b := codexLines{"01a2a152-0000-7000-8000-000000000003"}
	path = codexTreeOf(t, [2]string{r.of, r.meta("") + r.began(1) + r.activity(1, "c1", "started", a.of, "/root/a")}, [2]string{a.of, a.meta("") + a.began(2)},
		[2]string{b.of, b.meta("") + b.began(9000)})
	g = new(CodexGate)
	for _, c := range []struct{ of, want string }{{r.of, "/root/a"}, {b.of, ""}, {r.of, "/root/a"}} {
		if got, err := g.InFlight(of(path, c.of), time.Time{}, 0); err != nil || names(got) != c.want {
			t.Errorf("one conversation after another, %s: %q, %v; want %q", c.of, names(got), err, c.want)
		}
	}
}

// M8: found in review: a line of any length that is no mark (a picture in
// the conversation) hides nothing after it; one that may be a mark and is
// too long to read is an error, and what the rest says comes with it.
func TestM8ALongLineHidesNoSubagent(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	long := strings.Repeat("x", codexLongest+codexChunk)
	picture := r.line(0, "response_item", `{"type":"message","role":"user","content":[{"type":"input_text","text":"`+long+`"}]}`)
	spawn := r.activity(1, "c1", "started", a.of, "/root/a")
	if got := inFlight(t, codexTreeOf(t, [2]string{r.of, picture + spawn}, [2]string{a.of, a.began(2)}), time.Time{}); got != "/root/a" {
		t.Errorf("after a long line: in flight %q", got)
	}
	mark := r.line(0, "event_msg", `{"type":"task_complete","last_agent_message":"`+long+`"}`)
	got, err := CodexSubagentsInFlight(codexTreeOf(t, [2]string{r.of, mark + spawn}, [2]string{a.of, a.began(2)}), time.Time{})
	if err == nil || len(got) != 1 || got[0].Name != "/root/a" {
		t.Errorf("a mark too long to read: %+v, %v", got, err)
	}
	// One line longer than what is read at once, and a mark, is read.
	call := r.line(3, "response_item", `{"type":"function_call","name":"followup_task","arguments":"`+strings.Repeat("y", 3*codexChunk)+`","call_id":"c3"}`)
	path := codexTreeOf(t, [2]string{r.of, spawn + call + r.activity(4, "c3", "interacted", a.of, "/root/a")}, [2]string{a.of, a.began(1) + a.ended(2)})
	if got := inFlight(t, path, time.Time{}); got != "/root/a" {
		t.Errorf("a long follow-up: in flight %q", got)
	}
}

// M8: found in review: a gate reads only what was written since it last
// did, a line not written to its end left for the next time; and one with
// no time to read says so, and goes on from there.
func TestM8TheGateReadsOnFromStopToStop(t *testing.T) {
	r, a := codexLines{"01a2a152-0000-7000-8000-000000000001"}, codexLines{"01a2a152-0000-7000-8000-000000000002"}
	spawn := r.activity(1, "c1", "started", a.of, "/root/a")
	path := codexTreeOf(t, [2]string{r.of, r.meta("")}, [2]string{a.of, a.meta("") + a.began(2)})
	child := filepath.Join(filepath.Dir(path), "rollout-2026-12-23T05-00-00-"+a.of+".jsonl")
	var g CodexGate
	look := func(want string) {
		t.Helper()
		got, err := g.InFlight(path, time.Time{}, 0)
		var names []string
		for _, s := range got {
			names = append(names, s.Name)
		}
		if err != nil || strings.Join(names, " ") != want {
			t.Errorf("in flight %q, %v; want %q", names, err, want)
		}
	}
	more := func(file, text string) {
		t.Helper()
		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	// A subagent this process has not named is found by no other mark.
	look("")
	more(path, spawn[:90])
	// One reading at a time: the Stop that finds one going on longer than
	// it can wait says so.
	g.reads <- struct{}{}
	if got, err := g.InFlight(path, time.Time{}, 10*time.Millisecond); !errors.Is(err, ErrCodexGateLate) || len(got) != 0 {
		t.Errorf("with a reading going on: %+v, %v", got, err)
	}
	<-g.reads
	// The rest of the line comes while the gate looks again.
	wrote := make(chan struct{})
	go func() { defer close(wrote); time.Sleep(codexTornWait); more(path, spawn[90:]) }()
	look("/root/a")
	<-wrote
	read := g.files[child].read
	more(child, a.ended(3))
	look("")
	if now := g.files[child].read; now != read+int64(len(a.ended(3))) || len(g.files[child].marks) != 2 {
		t.Errorf("read to %d with %d marks, from %d", now, len(g.files[child].marks), read)
	}
}
