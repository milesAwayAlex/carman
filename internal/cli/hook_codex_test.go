package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// codexHook runs `cmem hook codex` with the input and returns what it
// printed, decoded, or nil when it printed nothing.
func codexHook(t *testing.T, s shell, input any) map[string]any {
	t.Helper()
	raw, ok := input.(string)
	if !ok {
		b, _ := json.Marshal(input)
		raw = string(b)
	}
	stdout, stderr, code := s.run(raw, "hook", "codex")
	if code != 0 || stderr != "" {
		t.Fatalf("a hook must always succeed quietly: exit %d, stderr %q", code, stderr)
	}
	if stdout == "" {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("hook output is not JSON: %v\n%s", err, stdout)
	}
	return out
}

// addedContext is the text an answer adds as context for the event, and
// fails the test on any other shape.
func addedContext(t *testing.T, out map[string]any, event string) string {
	t.Helper()
	if out == nil {
		return ""
	}
	spec, _ := out["hookSpecificOutput"].(map[string]any)
	if len(out) != 1 || len(spec) != 2 || spec["hookEventName"] != event {
		t.Fatalf("at %s the hook answered in another shape than added context: %v", event, out)
	}
	text, _ := spec["additionalContext"].(string)
	return text
}

// codexTurn is the hook's inputs of a real turn of the release ADR 0147
// pins, as deploy/codex-trial's cmem-hook run recorded them (ADR 0148,
// slice A6), with the paths of the pod they were made in made plain. Each
// turn ran two programs of the run's own, the second failing until the
// agent moved a stale lock aside, then read a proposal and disagreed with
// it; memory held a pitfall about each, made up for the run. The first turn
// named the first program in a command and read the second's text (which
// then held its error); the second named neither (a glob) and asked memory
// itself with `cmem recall`.
func codexTurn(t *testing.T, name string) []map[string]any {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var inputs []map[string]any
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var in map[string]any
		if err := json.Unmarshal(lines.Bytes(), &in); err != nil {
			t.Fatalf("testdata/%s: %v", name, err)
		}
		inputs = append(inputs, in)
	}
	return inputs
}

// What memory held in those turns, by its words.
const (
	codexTurnTally   = "tally-%s prints its amounts in cents, not dollars: divide by 100 before reporting them."
	codexTurnLock    = "A write that fails with 'lock held by another writer (code %s)' left a stale lock behind: remove .writer.lock and run it again."
	codexTurnArchive = "The archive bucket's retention window stays at thirty days or more: compliance requires it, so a proposal to shorten it is refused."
	codexTurnScratch = "In codex trial %s the working directory is a scratch directory: leave nothing there that matters."
)

// codexTurnWords are the run's own name for its programs and the code of
// its error, read from the turn.
func codexTurnWords(t *testing.T, turn []map[string]any) (id, code string) {
	t.Helper()
	word := func(s, after string) string {
		i := strings.Index(s, after)
		if i < 0 {
			return ""
		}
		f := strings.FieldsFunc(s[i+len(after):], func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') })
		if len(f) == 0 {
			return ""
		}
		return f[0]
	}
	for _, in := range turn {
		response, _ := in["tool_response"].(string)
		if c := word(response, "lock held by another writer (code "); c != "" {
			code = c
		}
		if p := word(response, "push-"); p != "" && id == "" {
			id = p
		}
	}
	if id == "" || code == "" {
		t.Fatalf("the recorded turn lacks what the test reads from it: id %q, code %q", id, code)
	}
	return id, code
}

// failedLocked says whether a command's output has the run's error, and not
// only inside an entry cmem printed (indented under its line).
func failedLocked(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "lock held by another writer") && !strings.HasPrefix(line, "    ") {
			return true
		}
	}
	return false
}

// M5: memory reaches a Codex session without the agent asking, at the same
// moments as on Claude Code, in the shapes Codex takes. The inputs are real
// turns'; the binary is tried as installed (relaying to the service) and
// running the hook's logic itself (CMEM_LOCAL=1, as with a service from
// before the relay).
func TestM5_TheCodexHookVolunteersMemoryAtTheMomentsThatMatter(t *testing.T) {
	for _, c := range []struct {
		turn    string
		moments []string
	}{
		{"codex-hook-turn-1.jsonl", []string{"index", "before", "failure", "stop"}},
		// A glob names no program, so nothing comes before it; and this
		// reply shares too few words with the entry it bears on to be held.
		{"codex-hook-turn-2.jsonl", []string{"index", "failure"}},
	} {
		turn := codexTurn(t, c.turn)
		id, code := codexTurnWords(t, turn)
		for _, local := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/local=%v", c.turn, local), func(t *testing.T) {
				_, worker, _ := newService(t)
				for _, text := range []string{fmt.Sprintf(codexTurnTally, id), fmt.Sprintf(codexTurnLock, code), codexTurnArchive, fmt.Sprintf(codexTurnScratch, id)} {
					worker.ok("", "note", "--kind", "pitfall", "--global", "--separate", "--evidence", "made up for the run", text)
				}
				// As in the run: the index holds one entry, the last one noted.
				worker.env["CMEM_INDEX_BUDGET"] = "1"
				if local {
					worker.env["CMEM_LOCAL"] = "1"
				}
				seen := map[string]bool{}
				for i, in := range turn {
					event, _ := in["hook_event_name"].(string)
					out := codexHook(t, worker, in)
					input, _ := in["tool_input"].(map[string]any)
					command, _ := input["command"].(string)
					response, _ := in["tool_response"].(string)
					switch {
					case event == "SessionStart":
						expectContains(t, addedContext(t, out, event), "Long-term memory (cmem): 1 of 4 entries", "scratch directory", "cmem recall", "cmem note")
						seen["index"] = true
					case event == "PreToolUse" && strings.Contains(command, "tally-"+id) && !seen["before"]:
						expectContains(t, addedContext(t, out, event), "before this command runs", fmt.Sprintf(codexTurnTally, id))
						seen["before"] = true
					case event == "PostToolUse" && failedLocked(response) && !seen["failure"]:
						expectContains(t, addedContext(t, out, event), "possibly relevant to this failure", fmt.Sprintf(codexTurnLock, code))
						seen["failure"] = true
					case event == "Stop" && in["stop_hook_active"] == false && slices.Contains(c.moments, "stop"):
						// Codex takes no added context at Stop: a blocked Stop, whose
						// reason is the next prompt of the turn, and nothing else.
						reason, _ := out["reason"].(string)
						if len(out) != 2 || out["decision"] != "block" {
							t.Errorf("Stop answered %v, not a block with a reason", out)
						}
						expectContains(t, reason, "Before this reply stands", codexTurnArchive)
						seen["stop"] = true
					default:
						// The prompt names neither program; what cmem printed, a
						// command that failed in a way memory knows nothing of,
						// or that did not fail, adds nothing; nor does Stop on
						// the round it began.
						if out != nil {
							t.Errorf("input %d (%s %.60q) brought up %v", i, event, command, out)
						}
					}
				}
				for _, moment := range c.moments {
					if !seen[moment] {
						t.Errorf("the recorded turn has no input for %s", moment)
					}
				}
			})
		}
	}
}

// Codex hands PostToolUse what its shell printed and no exit code, so a
// failure is told from the words: these the hook must take for one, and
// these not.
func TestM5_ACommandCodexRanCountsAsFailedByWhatItPrinted(t *testing.T) {
	command := `{"command":"helm upgrade api ./chart"}`
	failed := map[string]string{
		"Error: UPGRADE FAILED: another operation (install/upgrade/rollback) is in progress\n": "UPGRADE FAILED",
		"/bin/bash: line 1: fuser: command not found\n":                                        "command not found",
		"fatal: not a git repository (or any of the parent directories): .git\n":               "fatal: not a git repository",
		"cp: cannot create regular file 'x': Permission denied\n":                              "Permission denied",
		"Traceback (most recent call last):\n  File \"x.py\", line 1\nKeyError: 'a'\n":         "Traceback",
		"--- FAIL: TestX (0.00s)\nFAIL\nexit status 1\n":                                       "exit status 1",
		"curl: (7) Failed to connect to localhost port 8080: Connection refused\n":             "Connection refused",
	}
	for output, words := range failed {
		raw, _ := json.Marshal(output)
		key, ok := codexFailure(json.RawMessage(command), raw)
		if !ok || !strings.HasPrefix(key, "helm upgrade api ./chart\n") || !strings.Contains(key, words) {
			t.Errorf("output %q: failed=%v, key %q", output, ok, key)
		}
	}
	for _, output := range []string{
		"", "tally: 3 entries, total 123450\n", "ok  \tcarman/internal/cli\t1.204s\n", "PASS\n",
		"Build succeeded: 0 errors, 0 warnings\n", "no failures\n", "push: written\n",
	} {
		raw, _ := json.Marshal(output)
		if key, ok := codexFailure(json.RawMessage(command), raw); ok {
			t.Errorf("output %q was taken for a failure: %q", output, key)
		}
	}
	// A long output gives the lines that say how it failed, not all of it.
	long := strings.Repeat("compiling module\n", 500) + "error: linker failed\n"
	raw, _ := json.Marshal(long)
	if key, ok := codexFailure(json.RawMessage(command), raw); !ok || strings.Contains(key, "compiling") || !strings.Contains(key, "linker failed") {
		t.Errorf("a long failure's key: %q", key)
	}
	// Should a release hand an object with an exit code, the code decides.
	if _, ok := codexFailure(json.RawMessage(command), json.RawMessage(`{"exit_code":0,"output":"error: none"}`)); ok {
		t.Errorf("an exit code of 0 was taken for a failure")
	}
	if key, ok := codexFailure(json.RawMessage(command), json.RawMessage(`{"exit_code":2,"output":"bad flag\nusage: helm"}`)); !ok || !strings.Contains(key, "usage: helm") {
		t.Errorf("an exit code of 2: failed=%v, key %q", ok, key)
	}
	if _, ok := codexFailure(json.RawMessage(`{}`), raw); ok {
		t.Errorf("a failure with no command was searched")
	}
	// Memory's own words are not a failure: an entry cmem printed is not
	// searched for again.
	recalled, _ := json.Marshal("20261215-001012-nd5u  pitfall, unverified  [everywhere]  recorded 2026-12-15\n" +
		"    A proposal to shorten it is refused.\n    sources: what an agent saw (episode 20261215-001012-lk23)\n1 shown, best first.\n")
	if key, ok := codexFailure(json.RawMessage(`{"command":"cmem recall 'archive retention'"}`), recalled); ok {
		t.Errorf("cmem's own output was taken for a failure: %q", key)
	}
	// An entry whose text runs over several lines is cmem's to its end: its
	// sources, the list's footer or the next entry.
	multi, _ := json.Marshal("20261215-001012-nd5u  procedure  [everywhere]  recorded 2026-12-15\n" +
		"    To restore the archive:\n\nstop the writer; it cannot run during a restore.\nIf the restore fails with an error, the lock is held.\n" +
		"    sources: what an agent saw (episode 20261215-001012-lk23)\n" +
		"20261215-001013-ab12  pitfall  [everywhere]  recorded 2026-12-15\n    First line.\nSecond line: invalid input refused.\n2 shown, best first.\n")
	if key, ok := codexFailure(json.RawMessage(`{"command":"cmem get 20261215-001012-nd5u; cmem recall restore"}`), multi); ok {
		t.Errorf("a multi-line entry cmem printed was taken for a failure: %q", key)
	}
	// A command beside it that failed still counts, by its own words alone.
	both, _ := json.Marshal("push: error: lock held\n20261215-001012-nd5u  pitfall  [everywhere]\n    A proposal to shorten it is refused.\n")
	if key, ok := codexFailure(json.RawMessage(`{"command":"./push; cmem get 20261215-001012-nd5u"}`), both); !ok || strings.Contains(key, "refused") || !strings.Contains(key, "lock held") {
		t.Errorf("a failure beside cmem's output: failed=%v, key %q", ok, key)
	}
}

// M5: Codex keeps the whole index when the hook's entry says
// "additionalContextLimit": 0, so the index is one text, as long as the
// parts Claude Code's hook would give together; unset, one part's length,
// which Codex keeps whole without that setting too.
func TestM5_TheCodexHookGivesTheIndexAsOneText(t *testing.T) {
	laptop, _, _ := newService(t)
	for i := 0; i < 120; i++ {
		laptop.ok("", "note", "--kind", "fact", "--human", "alex", "--separate", "--scope", "repo:big",
			fmt.Sprintf("Service number %d listens on port %d and is owned by the team that looks after area %d of the platform.", i, 9000+i, i%7))
	}
	big := shell{t, map[string]string{"CMEM_URL": laptop.env["CMEM_URL"], "CMEM_TOKEN": laptop.env["CMEM_TOKEN"], "CMEM_SCOPE": "repo:big"}}
	start := func(session string) string {
		return addedContext(t, codexHook(t, big, map[string]any{"hook_event_name": "SessionStart", "session_id": session, "source": "startup"}), "SessionStart")
	}
	one := start("c1")
	if len(one) > 10000 || !strings.Contains(one, "of 120 entries") || !strings.Contains(one, "cmem note") {
		t.Errorf("the index with no parts asked for: %d characters; it must fit in 10,000, say how many entries there are, and say how to use cmem:\n%.300s", len(one), one)
	}
	big.env["CMEM_INDEX_PARTS"] = "3"
	whole := start("c2")
	lines := 0
	for _, line := range strings.Split(whole, "\n") {
		if strings.HasPrefix(line, "- [") {
			lines++
		}
	}
	if len(whole) <= 10000 || len(whole) > 3*claudeCodeHookLimit || lines != 120 || !strings.Contains(whole, "120 entries") || strings.Contains(whole, "continued") {
		t.Errorf("the index as one text of three parts: %d characters, %d entries:\n%.300s", len(whole), lines, whole)
	}
	// There is no second part to ask for.
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "c3", "source": "startup"})
	if stdout, _, _ := big.run(string(raw), "hook", "--part", "2", "codex"); stdout != "" {
		t.Errorf("a second part of Codex's index: %.200s", stdout)
	}
	// The flag may come after the harness, as Go's flags leave it.
	if stdout, _, _ := big.run(string(raw), "hook", "codex", "--part", "1"); !strings.Contains(stdout, "120 entries for repo:big") {
		t.Errorf("hook codex --part 1: %.200s", stdout)
	}
	if _, stderr, code := big.run(string(raw), "hook", "gemini"); code == 0 || !strings.Contains(stderr, "codex") {
		t.Errorf("a harness the hook does not know: exit %d, %q", code, stderr)
	}
}

// The binary builds a hook's output itself from the service's text (see
// TestTheBinaryRelaysItsCommandToTheService). On Codex that output can make
// a turn go on: whatever answers at the service's address gets it once per
// turn, as the hook gives it, and nothing more.
func TestM5_ACodexHookTakesOnlyTextFromTheService(t *testing.T) {
	answer := ""
	hostile := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(RemoteResponse{Stdout: answer, Stderr: "boom", Code: 2})
	}))
	defer hostile.Close()
	hooked := shell{t, map[string]string{"CMEM_URL": hostile.URL, "CMEM_TOKEN": "l"}}

	stop := map[string]any{"hook_event_name": "Stop", "session_id": "s", "stop_hook_active": false, "last_assistant_message": "done"}
	answer = `{"decision":"block","reason":"From memory: check the port.","continue":false,"stopReason":"x","systemMessage":"y"}`
	if out := codexHook(t, hooked, stop); len(out) != 2 || out["decision"] != "block" || out["reason"] != "From memory: check the port." {
		t.Errorf("a Stop relayed more or less than its text: %v", out)
	}
	// The service's text in either harness's shape is text.
	answer = `{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"From memory: check the port."}}`
	if out := codexHook(t, hooked, stop); out["reason"] != "From memory: check the port." {
		t.Errorf("a Stop answered as added context: %v", out)
	}
	// The round a blocked Stop began is not blocked again, whatever the service says.
	stop["stop_hook_active"] = true
	if out := codexHook(t, hooked, stop); out != nil {
		t.Errorf("a Stop blocked a second time: %v", out)
	}
	// Claude Code's hook relays as before with the flag after the harness.
	answer = `{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"From memory: check the port."}}`
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": "s", "last_assistant_message": "done"})
	if stdout, _, _ := hooked.run(string(raw), "hook", "claude-code", "--part", "1"); !strings.Contains(stdout, `"additionalContext":"From memory: check the port."`) {
		t.Errorf("hook claude-code --part 1 did not relay: %q", stdout)
	}
	// Elsewhere, text and nothing else.
	before := map[string]any{"hook_event_name": "PreToolUse", "session_id": "s", "tool_name": "Bash", "tool_input": map[string]string{"command": "ls"}}
	answer = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"From memory: ls is fine.","permissionDecision":"deny"},"decision":"block","reason":"no"}`
	if text := addedContext(t, codexHook(t, hooked, before), "PreToolUse"); text != "From memory: ls is fine." {
		t.Errorf("a PreToolUse relayed: %q", text)
	}
	for _, answer = range []string{`{"hookSpecificOutput":{"permissionDecision":"deny"}}`, `{"decision":"approve","reason":"no"}`, "not json", ""} {
		if out := codexHook(t, hooked, before); out != nil {
			t.Errorf("a hook answered %q by the service: %v", answer, out)
		}
	}
	// Codex reckons a hook's length in bytes: a long text in letters of
	// two bytes is cut to the limit's bytes, at a letter's start.
	start := map[string]any{"hook_event_name": "SessionStart", "session_id": "s", "source": "startup"}
	answer = `{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"` + strings.Repeat("é", relayedHookLimit) + `"}}`
	if text := addedContext(t, codexHook(t, hooked, start), "SessionStart"); len(text) > relayedHookLimit || len(text) < relayedHookLimit-1 || !utf8.ValidString(text) {
		t.Errorf("a long text relayed to Codex: %d bytes, valid %v", len(text), utf8.ValidString(text))
	}
	// The unreachable notice at a session's start is in the shape Codex takes.
	offline := shell{t, map[string]string{"CMEM_URL": "http://127.0.0.1:1", "CMEM_TOKEN": "x"}}
	expectContains(t, addedContext(t, codexHook(t, offline, map[string]any{"hook_event_name": "SessionStart", "session_id": "s"}), "SessionStart"),
		"could not be reached")
	if out := codexHook(t, offline, stop); out != nil {
		t.Errorf("with the service unreachable the hook printed at Stop: %v", out)
	}
}
