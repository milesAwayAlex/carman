package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/user"
	"strings"
	"unicode"

	"carman/internal/harness"
)

// dispatcher hook codex --permit [--rules FILE]: decision 9's managed hook
// (ADR 0148, slice B5), on Codex's PreToolUse for every tool. It reads the
// pod's deny rules from root's file (harness.PermitFile; --rules is for
// the image's hooks file and the tests to say, never the environment,
// which is the session's: main reaches this before it reads anything of
// the environment, and the home is the system's word) and answers deny for a call they do not allow.
//
// It fails closed on every path it controls: rules that are not there or
// do not read, an input that does not read, a tool the seam's table does
// not name, a line it cannot parse, a panic (Go ends 2 with words on
// standard error) each refuse the call, by exit 2 with the reason, which
// Codex takes for a block. What it does not control is Codex's: the hooks
// file says onFailure: block, so that a hook that cannot be started, is
// killed or runs out of time blocks as well.
//
// It says nothing where the call is allowed, and nothing at any other
// event but SessionStart, where a restricted entry's Codex is told what it
// may do (slice C4).
func hookCodexPermit(stdin io.Reader, stdout, stderr io.Writer, rules string) int {
	refuse := func(why string) int {
		fmt.Fprintf(stderr, "refused by the platform's hook: %s\n", why)
		return 2
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 8<<20))
	if err != nil {
		return refuse("the hook's input did not come: " + err.Error())
	}
	var in harness.HookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return refuse("the hook's input does not read: " + err.Error())
	}
	if err := oneOfEachKey(raw); err != nil {
		return refuse("the hook's input does not read as one thing: " + err.Error())
	}
	if in.Event == "SessionStart" {
		// A restricted entry's Codex is told its limits at its start, as
		// the first harness is by its flags (slice C4); nothing else is
		// said here, and a start is never refused for it.
		if permit, err := harness.LoadPermit(rules); err == nil {
			if text := permit.LimitsText(); text != "" {
				_, _ = stdout.Write(harness.Codex.HookOutput("SessionStart", text))
			}
		}
		return 0
	}
	if in.Event != "PreToolUse" {
		if in.Event == "" {
			return refuse("the hook's input names no event")
		}
		return 0
	}
	permit, err := harness.LoadPermit(rules)
	if err != nil {
		return refuse(err.Error() + "; no tool is run on Codex while the pod's rules cannot be read")
	}
	if in.ToolName == "" {
		if permit.Empty() {
			return 0
		}
		return refuse("the call names no tool")
	}
	// The home is the user's by the system's own list, not the
	// environment's word, which is the session's.
	home := ""
	if u, err := user.Current(); err == nil {
		home = u.HomeDir
	}
	if home == "" && !permit.Empty() {
		return refuse("the user's home cannot be told, and the pod is under deny rules")
	}
	why := permit.Decide(in.ToolName, in.ToolInput, in.Cwd, home)
	if why == "" {
		return 0
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": why}})
	fmt.Fprintf(stdout, "%s\n", out)
	return 0
}

// oneOfEachKey refuses an input in which an object has a key twice, or two
// that differ only in their letters' case: this program and Codex would
// not read the same value from it.
func oneOfEachKey(raw []byte) error {
	type frame struct {
		keys map[string]bool // nil: an array
		key  bool            // an object's next string is a key
	}
	var stack []frame
	value := func() {
		if n := len(stack); n > 0 && stack[n-1].keys != nil {
			stack[n-1].key = true
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, frame{keys: map[string]bool{}, key: true})
			case '[':
				stack = append(stack, frame{})
			default:
				stack = stack[:len(stack)-1]
				value()
			}
		case string:
			if n := len(stack); n > 0 && stack[n-1].keys != nil && stack[n-1].key {
				k := foldKey(t)
				if stack[n-1].keys[k] {
					return fmt.Errorf("the key %q is there twice", t)
				}
				stack[n-1].keys[k] = true
				stack[n-1].key = false
				continue
			}
			value()
		default:
			value()
		}
	}
}

// foldKey is a key as Go's decoder takes it for a field's name: letters
// that differ only in case are one, by Unicode's simple folding (the long
// s and the Kelvin sign among them), not by ToLower alone.
func foldKey(k string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, k)
}

// permitArgs says whether a command line is the managed hook's (hook codex
// --permit, with --rules FILE or none), and the rules' file it names. A
// line that begins so and goes on otherwise is still the hook's, with a
// file that is not there, so that it refuses and does not run as another
// command.
func permitArgs(args []string) (string, bool) {
	if len(args) < 3 || args[0] != "hook" || args[1] != string(harness.Codex) || args[2] != "--permit" {
		return "", false
	}
	switch {
	case len(args) == 3:
		return harness.PermitFile, true
	case len(args) == 5 && args[3] == "--rules" && args[4] != "":
		return args[4], true
	}
	return "/nonexistent/the-managed-hook-was-given-words-it-does-not-know", true
}
