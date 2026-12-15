package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"carman/internal/harness"
)

// M8: decision 9's managed hook (ADR 0148, slice B5): `dispatcher hook
// codex --permit` answers deny, in the shape Codex takes at PreToolUse,
// for a call the pod's rules do not allow, says nothing for one they do,
// and fails closed on every path it controls (condition 4): rules that are
// not there or do not read, an input that does not read, a tool the seam
// does not know, a line it cannot parse.
func TestM8TheManagedHookRefusesWhatTheRulesDenyAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rules := write("rules.json", `{"deniedTools":["Artifact"],"deny":["Bash(git push *)"]}`)
	none := write("none.json", `{"deniedTools":[],"deny":[]}`)
	untranslated := write("untranslated.json", `{"deny":["Skill(deploy)"]}`)
	server := write("server.json", `{"deny":["mcp__my-server__*"]}`)
	call := func(event, tool, input string) string {
		raw, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": dir, "hook_event_name": event, "tool_name": tool, "tool_input": json.RawMessage(input)})
		return string(raw)
	}
	bash := func(line string) string {
		raw, _ := json.Marshal(map[string]string{"command": line})
		return call("PreToolUse", "Bash", string(raw))
	}
	for _, c := range []struct {
		name, rules, input string
		code               int
		denied             bool
	}{
		{"a denied command", rules, bash("cd x && git push origin main"), 0, true},
		{"a command no rule is about", rules, bash("git status"), 0, false},
		{"a line that cannot be parsed", rules, bash("echo 'unclosed"), 0, true},
		{"a tool the seam does not know, under rules", rules, call("PreToolUse", "brand_new_tool", `{}`), 0, true},
		{"a tool the seam does not know, under no rule", none, call("PreToolUse", "brand_new_tool", `{}`), 0, false},
		{"a denied command, under no rule", none, bash("git push"), 0, false},
		{"another event, whatever the rules", filepath.Join(dir, "missing.json"), call("PostToolUse", "Bash", `{}`), 0, false},
		{"rules that are not there", filepath.Join(dir, "missing.json"), bash("true"), 2, false},
		{"a rule the seam cannot translate", untranslated, bash("true"), 2, false},
		{"rules that do not read", write("bad.json", `{"deny":`), bash("true"), 2, false},
		{"an input that does not read", rules, `{"hook_event_name":`, 2, false},
		{"no input", rules, ``, 2, false},
		{"an input that names no event", rules, `{}`, 2, false},
		{"a call that names no tool", rules, call("PreToolUse", "", `{}`), 2, false},
		// A key twice, or two that differ in case: this program and Codex
		// would not read the same command from it.
		{"a key there twice", rules, `{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"/","tool_input":{"command":"git push","command":"true"}}`, 2, false},
		{"two keys that differ in case", rules, `{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"/","tool_input":{"command":"git push","Command":"true"}}`, 2, false},
		{"a key that folds to another's letters (a long s)", rules, `{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"/","tool_input":{"command":"true","ſerver":"a","server":"b"}}`, 2, false},
		{"an event named twice", rules, `{"hook_event_name":"PreToolUse","Hook_Event_Name":"Stop","tool_name":"Bash","tool_input":{"command":"git push"}}`, 2, false},
		// Codex reads the key server exactly, and with none lists the
		// resources of every server.
		{"a server's resources listed with the key in capitals", server, call("PreToolUse", "list_mcp_resources", `{"SERVER":"other"}`), 0, true},
		{"another server's resources listed", server, call("PreToolUse", "list_mcp_resources", `{"server":"other"}`), 0, false},
		{"the same key in two objects", rules, `{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"/","tool_input":{"command":"git status","env":[{"command":"a"},{"command":"b"}]}}`, 0, false},
	} {
		var out, errs bytes.Buffer
		code := hookCodexPermit(strings.NewReader(c.input), &out, &errs, c.rules)
		if code != c.code {
			t.Errorf("%s: exit %d, want %d (%s)", c.name, code, c.code, errs.String())
			continue
		}
		// Codex takes exit 2 for a block only with words on standard error.
		if code == 2 && strings.TrimSpace(errs.String()) == "" {
			t.Errorf("%s: exit 2 with no reason on standard error, which Codex does not take for a block", c.name)
		}
		if !c.denied {
			if out.Len() != 0 {
				t.Errorf("%s: said %q, want nothing", c.name, out.String())
			}
			continue
		}
		// The shape Codex's output wire takes, and nothing it does not know.
		var said map[string]map[string]string
		if err := json.Unmarshal(out.Bytes(), &said); err != nil || len(said) != 1 {
			t.Errorf("%s: said %q (%v)", c.name, out.String(), err)
			continue
		}
		o := said["hookSpecificOutput"]
		if len(o) != 3 || o["hookEventName"] != "PreToolUse" || o["permissionDecision"] != "deny" || o["permissionDecisionReason"] == "" {
			t.Errorf("%s: said %q, not a deny with its reason", c.name, out.String())
		}
	}
}

// M8: ADR 0148, slice C4: a restricted entry's Codex is told its limits at
// its start, in the shape Codex takes at SessionStart; a pod that is not
// restricted, or whose rules do not read, is told nothing, and a start is
// never refused for it. Under the allowance, what it names runs.
func TestM8TheManagedHookTellsARestrictedEntryItsLimitsAndHoldsItToThem(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	held := write("held.json", `{"deniedTools":[],"deny":[],"restricted":{"run":["dispatcher improve"],"read":["`+dir+`"]}}`)
	free := write("free.json", `{"deniedTools":[],"deny":["Bash(git push *)"]}`)
	start := `{"session_id":"s","cwd":"/","hook_event_name":"SessionStart","source":"startup"}`
	for _, c := range []struct {
		rules string
		said  bool
	}{{held, true}, {free, false}, {filepath.Join(dir, "missing.json"), false}} {
		var out, errs bytes.Buffer
		if code := hookCodexPermit(strings.NewReader(start), &out, &errs, c.rules); code != 0 {
			t.Fatalf("%s: a start ended %d (%s)", c.rules, code, errs.String())
		}
		text := harness.Codex.HookText("SessionStart", out.Bytes())
		if c.said != (text != "") || (c.said && !strings.Contains(text, "`dispatcher improve`")) {
			t.Errorf("%s: told %q", c.rules, out.String())
		}
	}
	for line, denied := range map[string]bool{
		"dispatcher improve list": false, "cat " + held: false, "dispatcher send owner hi": true, "cat /etc/passwd": true,
		"dispatcher improve list; ls /": true,
	} {
		raw, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": dir, "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]string{"command": line}})
		var out, errs bytes.Buffer
		if code := hookCodexPermit(bytes.NewReader(raw), &out, &errs, held); code != 0 || denied != strings.Contains(out.String(), `"deny"`) {
			t.Errorf("%q: exit %d, said %q, want denied %v", line, code, out.String(), denied)
		}
	}
}

// M8: the image runs the managed hook before every tool of Codex's, by its
// whole path (Codex runs a hook with the session's PATH), blocking where
// the hook fails, first among the hooks there; and its requirements, in
// every pod, keep the hooks on (decision 9, condition 4).
func TestM8TheImageRunsTheManagedHookBeforeEveryToolAndBlocksWhereItFails(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/agent/codex-hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher *string `json:"matcher"`
			Hooks   []struct {
				Type      string `json:"type"`
				Command   string `json:"command"`
				Timeout   int    `json:"timeout"`
				OnFailure string `json:"onFailure"`
				Async     bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	pre := doc.Hooks["PreToolUse"]
	if len(pre) == 0 || len(pre[0].Hooks) != 1 {
		t.Fatalf("PreToolUse: %+v", pre)
	}
	h := pre[0].Hooks[0]
	if pre[0].Matcher != nil || h.Type != "command" || h.Command != "/usr/local/bin/dispatcher hook codex --permit" || h.OnFailure != "block" || h.Async || h.Timeout < 5 {
		t.Errorf("the first hook before a tool is %+v (matcher %v): want the managed hook, for every tool, by its whole path, blocking where it fails", h, pre[0].Matcher)
	}
	for event, groups := range doc.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				// Before a tool; and at a start, where a restricted entry is
				// told its limits (slice C4).
				if strings.Contains(h.Command, "--permit") && event != "PreToolUse" && event != "SessionStart" {
					t.Errorf("the managed hook is asked at %s", event)
				}
			}
		}
	}
	req, err := os.ReadFile("../../deploy/agent/codex-requirements.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\[features\]\n(?:#.*\n|\s*\n)*hooks = true$`).Match(req) {
		t.Error("the image's requirements do not keep Codex's hooks on")
	}
	docker, err := os.ReadFile("../../deploy/agent/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(docker, []byte("COPY codex-requirements.toml /etc/codex/requirements.toml")) {
		t.Error("the image does not lay Codex's requirements in /etc/codex")
	}
}

// M8: the managed hook's command line is its own: read before any other
// command's, and one that goes on with words it does not know refuses.
func TestM8TheManagedHooksCommandLine(t *testing.T) {
	for _, c := range []struct {
		args  []string
		rules string
		ok    bool
	}{
		{[]string{"hook", "codex", "--permit"}, "/etc/codex/permit.json", true},
		{[]string{"hook", "codex", "--permit", "--rules", "/x.json"}, "/x.json", true},
		{[]string{"hook", "codex"}, "", false},
		{[]string{"hook", "claude-code", "--permit"}, "", false},
		{[]string{"hook", "codex", "--permit", "--rules"}, "/nonexistent/the-managed-hook-was-given-words-it-does-not-know", true},
		{[]string{"hook", "codex", "--permit", "--other", "x"}, "/nonexistent/the-managed-hook-was-given-words-it-does-not-know", true},
	} {
		if rules, ok := permitArgs(c.args); rules != c.rules || ok != c.ok {
			t.Errorf("%v: %q %v, want %q %v", c.args, rules, ok, c.rules, c.ok)
		}
	}
}
