package harness

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// M5, M8: the hook input Codex handed in two real turns (recorded by the
// trial's cmem-hook run; deploy/codex-trial) is read in the same fields as
// Claude Code's: each event's session and directory, the command before
// and after it runs, its output, the last reply and whether the turn goes
// on because of a Stop hook.
func TestM8CodexHandsAHookTheFieldsTheSeamReads(t *testing.T) {
	for _, name := range []string{"codex-hook-turn-1.jsonl", "codex-hook-turn-2.jsonl"} {
		f, err := os.Open("../cli/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		events := map[string]int{}
		goneOn := false
		lines := bufio.NewScanner(f)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var in HookInput
			if err := json.Unmarshal(lines.Bytes(), &in); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			events[in.Event]++
			if in.SessionID == "" || in.Cwd == "" {
				t.Errorf("%s: %s with no session or directory", name, in.Event)
			}
			var command struct {
				Command string `json:"command"`
			}
			switch in.Event {
			case "PreToolUse", "PostToolUse":
				if in.ToolName != "Bash" || json.Unmarshal(in.ToolInput, &command) != nil || command.Command == "" {
					t.Errorf("%s: %s with no shell command: %s %s", name, in.Event, in.ToolName, in.ToolInput)
				}
				var output string
				if in.Event == "PostToolUse" && json.Unmarshal(in.ToolResponse, &output) != nil {
					t.Errorf("%s: PostToolUse's tool_response is not the output as a string: %.80s", name, in.ToolResponse)
				}
			case "Stop":
				if in.LastAssistantMessage == "" {
					t.Errorf("%s: a Stop with no last reply", name)
				}
				goneOn = goneOn || in.StopHookActive
			}
		}
		f.Close()
		for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"} {
			if events[event] == 0 {
				t.Errorf("%s: no %s recorded: %v", name, event, events)
			}
		}
		if name == "codex-hook-turn-1.jsonl" && !goneOn {
			t.Errorf("%s: the turn a Stop hook made go on called Stop with no stop_hook_active", name)
		}
	}
}

// M5, M8: a hook's text is printed in the shape each harness takes at the
// event, with no field more (Codex refuses one it does not know), and read
// back from that shape alone. At Codex's Stop the text is a block's reason,
// which makes the turn go on; nowhere else does added text do that.
func TestM8AHookPrintsItsTextInTheShapeEachHarnessTakes(t *testing.T) {
	keys := func(raw []byte) []string {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		var out []string
		for k, v := range m {
			out = append(out, k)
			if k == "hookSpecificOutput" {
				var inner map[string]string
				json.Unmarshal(v, &inner)
				for ik := range inner {
					out = append(out, k+"."+ik)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	context := []string{"hookSpecificOutput", "hookSpecificOutput.additionalContext", "hookSpecificOutput.hookEventName"}
	block := []string{"decision", "reason"}
	for _, k := range Kinds {
		for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop"} {
			out := k.HookOutput(event, "a text\nof two lines é")
			want := context
			if k == Codex && event == "Stop" {
				want = block
			}
			if got := keys(out); !slices.Equal(got, want) {
				t.Errorf("%s at %s: %v, want %v", k, event, got, want)
			}
			if got := k.HookText(event, out); got != "a text\nof two lines é" {
				t.Errorf("%s at %s: read back %q", k, event, got)
			}
			if k.GoesOn(event) != (k == Codex && event == "Stop") {
				t.Errorf("%s at %s: goes on %v", k, event, k.GoesOn(event))
			}
		}
	}
	// Only the text is read: at Codex's Stop, a reason with no block is no
	// text, and added context is (in the first harness's shape); elsewhere,
	// a block's reason is none.
	if got := Codex.HookText("Stop", []byte(`{"decision":"approve","reason":"go on"}`)); got != "" {
		t.Errorf("Codex's Stop without a block: %q", got)
	}
	if got := Codex.HookText("Stop", []byte(`{"hookSpecificOutput":{"additionalContext":"x"}}`)); got != "x" {
		t.Errorf("Codex's Stop with added context: %q", got)
	}
	if got := Claude.HookText("Stop", []byte(`{"decision":"block","reason":"go on"}`)); got != "" {
		t.Errorf("Claude Code's Stop with a block: %q", got)
	}
	if got := Codex.HookText("PreToolUse", []byte(`not json`)); got != "" {
		t.Errorf("an output that is not JSON: %q", got)
	}
}
