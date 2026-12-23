package harness

import "encoding/json"

// The hooks (ADR 0148, decision 4, "The hooks"; slice A6): the fields of a
// hook's input and the shape each event's output must have. Claude Code:
// https://code.claude.com/docs/en/hooks. Codex (its pinned release,
// deploy/agent/codex-release) hands a hook the same fields under the same
// names, and on PostToolUse the output of a shell command as
// tool_response, with no exit code. What a hook does with them is its own.

// HookInput is the part of a hook's input that the platform reads.
type HookInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Event     string `json:"hook_event_name"`

	Source string `json:"source"` // SessionStart: startup, resume, clear, compact or fork
	Prompt string `json:"prompt"` // UserPromptSubmit

	ToolName     string          `json:"tool_name"`     // PreToolUse, PostToolUse, PostToolUseFailure
	ToolInput    json.RawMessage `json:"tool_input"`    // PreToolUse, PostToolUse, PostToolUseFailure
	ToolResponse json.RawMessage `json:"tool_response"` // PostToolUse
	Error        string          `json:"error"`         // PostToolUseFailure (Claude Code)
	IsInterrupt  bool            `json:"is_interrupt"`  // PostToolUseFailure (Claude Code)

	// Stop: set when the turn goes on because a Stop hook made it.
	StopHookActive       bool   `json:"stop_hook_active"`
	LastAssistantMessage string `json:"last_assistant_message"` // Stop
}

// GoesOn says whether text a hook adds at the event makes the turn go on:
// Codex takes no added context at Stop (its output wire refuses a field it
// does not know), and the only text it takes there is the reason of a
// blocked Stop, which becomes the next prompt of the same turn, headless
// too; it then calls Stop again with stop_hook_active set. A hook gives that
// once a turn.
func (k Kind) GoesOn(event string) bool {
	return k == Codex && event == "Stop"
}

// HookOutput is what a hook prints to add text at the event, in the shape k
// takes for it: a hook's additionalContext (Claude Code at every event that
// takes one; Codex at SessionStart, UserPromptSubmit, PreToolUse and
// PostToolUse, recorded as developer messages), and at Codex's Stop a block
// whose reason is the text (GoesOn).
func (k Kind) HookOutput(event, text string) []byte {
	var out []byte
	if k.GoesOn(event) {
		out, _ = json.Marshal(map[string]string{"decision": "block", "reason": text})
	} else {
		out, _ = json.Marshal(map[string]any{
			"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": text},
		})
	}
	return append(out, '\n')
}

// CodexRefusePrompt is what Codex's UserPromptSubmit hook prints to have a
// prompt not run: the turn ends there, no model asked and no Stop called,
// and the terminal shows why.
func CodexRefusePrompt(why string) []byte {
	out, _ := json.Marshal(map[string]string{"decision": "block", "reason": why})
	return append(out, '\n')
}

// HookText is the text an output adds at the event, as HookOutput puts it
// there: a hook's additionalContext, and at an event where text makes the
// turn go on a block's reason before it, so that an output in either
// harness's shape gives its text. Nothing else of it is read.
func (k Kind) HookText(event string, output []byte) string {
	var said struct {
		Output struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if json.Unmarshal(output, &said) != nil {
		return ""
	}
	if k.GoesOn(event) && said.Decision == "block" {
		return said.Reason
	}
	return said.Output.Context
}
