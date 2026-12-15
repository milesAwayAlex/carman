package harness

import (
	"os"
	"strings"
	"testing"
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

// M8: the subagents in flight are read from the conversation's file as
// Codex 0.177.4 wrote it at the turn's Stop (recorded against the stand-in,
// spawn_agent called through code mode's exec): one spawned that has said
// nothing since is in flight, named with its nickname and what it was
// asked; one whose end the conversation was told (<subagent_notification>,
// status completed) is not.
func TestM8TheSubagentsInFlightAreReadFromTheConversation(t *testing.T) {
	read := func(name string) []CodexSubagent {
		f, err := os.Open("testdata/codex-gate/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, err := CodexSubagentsInFlight(f)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	running := read("rollout-subagent-running.jsonl")
	if len(running) != 1 || running[0].ID == "" || running[0].Nickname == "" || !strings.Contains(running[0].Prompt, "stand-in: slow 40") {
		t.Fatalf("in flight: %+v; want the one spawned", running)
	}
	if w := running[0].Words(); !strings.Contains(w, running[0].ID) || !strings.Contains(w, running[0].Nickname) || strings.Contains(w, "\n") {
		t.Errorf("words %q", w)
	}
	if ended := read("rollout-subagent-ended.jsonl"); len(ended) != 0 {
		t.Errorf("one whose end was told is in flight: %+v", ended)
	}
	// Made up: two spawned, the first told ended, a line that does not read.
	two := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a1"],"receiver_agents":[{"thread_id":"a1","agent_nickname":"Ada"}],"prompt":"one"}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a2"],"prompt":"two"}}}
{"CollabAgentToolCall" broken
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"wait_agent","status":"completed","receiver_thread_ids":["a3"]}}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"a1\",\"status\":\"shutdown\"}\n</subagent_notification>"}]}}
`
	got, err := CodexSubagentsInFlight(strings.NewReader(two))
	if err != nil || len(got) != 1 || got[0].ID != "a2" || got[0].Prompt != "two" {
		t.Errorf("got %+v, %v; want a2 alone", got, err)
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
	started := strings.Split(string(rec), "\n")[1]
	if !strings.Contains(started, `"turn_trigger":"exec"`) {
		t.Fatalf("the recorded turn's start: %s", started)
	}
	other := strings.Replace(started, `"turn_trigger":"exec"`, `"turn_trigger":"app_server"`, 1)
	later := string(rec) + started + "\n"
	if got, _ := CodexSubagentsInFlight(strings.NewReader(later)); len(got) != 0 {
		t.Errorf("a subagent of an earlier codex exec is in flight in a later one: %+v", got)
	}
	if got, _ := CodexSubagentsInFlight(strings.NewReader(string(rec) + other + "\n")); len(got) != 1 {
		t.Errorf("a turn of another trigger forgot the subagent in flight: %+v", got)
	}
	if got, _ := CodexSubagentsInFlight(strings.NewReader(later + two)); len(got) != 1 || got[0].ID != "a2" {
		t.Errorf("the later turn's own: %+v", got)
	}
}
