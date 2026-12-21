package main

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"carman/internal/harness"
)

// The dispatcher's hook for Codex on a person's own machine (ADR 0049, ADR
// 0148 slice C9): the file a person installs (adapters/codex/
// dispatcher.hooks.json, and the Nix package that lays it with the hook's
// store path) and what the hook does there, a place of its own.

func readHooksFile(t *testing.T, path string) map[string][]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc.Hooks
}

// TestR2CodexHostHooksFileIsTheImagesDispatcherHook: what a person installs on
// their machine is the dispatcher's hook as the image runs it, group for
// group (events, timeouts, the limit on what it adds), and nothing else
// (the memory's hook is `adapters/codex/hooks.json`, which they merge
// beside it); and it needs no address or secret in the file.
func TestR2CodexHostHooksFileIsTheImagesDispatcherHook(t *testing.T) {
	image := readHooksFile(t, "../../deploy/agent/codex-hooks.json")
	host := readHooksFile(t, "../../adapters/codex/dispatcher.hooks.json")
	norm := func(r json.RawMessage) any {
		var v any
		json.Unmarshal(r, &v)
		return v
	}
	for event, gs := range image {
		var ours []any
		for _, g := range gs {
			if strings.Contains(string(g), `"dispatcher hook codex"`) {
				ours = append(ours, norm(g))
			}
		}
		var theirs []any
		for _, g := range host[event] {
			theirs = append(theirs, norm(g))
		}
		if !reflect.DeepEqual(ours, theirs) {
			t.Errorf("%s: the host's file has %v, the image's dispatcher hook %v", event, theirs, ours)
		}
	}
	for event, gs := range host {
		if _, ok := image[event]; !ok {
			t.Errorf("%s: the host's file has an event the image does not run", event)
		}
		for _, g := range gs {
			var group struct {
				Matcher *string `json:"matcher"`
				Hooks   []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			}
			json.Unmarshal(g, &group)
			if group.Matcher != nil {
				t.Errorf("%s: a matcher on the dispatcher's hook", event)
			}
			for _, h := range group.Hooks {
				if h.Command != "dispatcher hook codex" {
					t.Errorf("%s: the host's file runs %q", event, h.Command)
				}
			}
		}
	}
	raw, _ := os.ReadFile("../../adapters/codex/dispatcher.hooks.json")
	if regexp.MustCompile(`(?i)token|http://|"env"`).Match(raw) {
		t.Errorf("the host's hooks file holds an address or a secret: %s", raw)
	}
}

// TestR2CodexHostNixLaysTheHostsHooks: the Nix package that writes the same file
// with the hook's store path (nix/packages/dispatcher-codex-hooks.nix) is
// in the flake and has what the example has: the six events, the timeouts
// (5 seconds, 3 at SessionEnd), no limit on what is added except at Stop,
// PostCompact and SessionEnd, no matcher.
func TestR2CodexHostNixLaysTheHostsHooks(t *testing.T) {
	raw, err := os.ReadFile("../../nix/packages/dispatcher-codex-hooks.nix")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`command = "${exe} hook codex"`, "timeout = 5;", "timeout = 3;", "additionalContextLimit = 0;",
		"SessionStart = always;", "UserPromptSubmit = always;", "PostToolUse = always;", "Stop = [", "PostCompact = [", "SessionEnd = [",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the Nix package lacks %q", want)
		}
	}
	// The limit is on the three events that add context, and not on Stop,
	// PostCompact or SessionEnd; the 3 seconds are SessionEnd's alone.
	if strings.Count(src, "additionalContextLimit = 0;") != 1 || strings.Count(src, `removeAttrs hook [ "additionalContextLimit" ]`) != 3 ||
		strings.Count(src, "timeout = 3;") != 1 || !regexp.MustCompile(`(?s)SessionEnd = \[.*timeout = 3;`).MatchString(src) {
		t.Errorf("the Nix package's limits and timeouts are not the example's")
	}
	if strings.Contains(src, "matcher") {
		t.Errorf("the Nix package puts a matcher on the dispatcher's hook")
	}
	flake, _ := os.ReadFile("../../flake.nix")
	if !strings.Contains(string(flake), "dispatcher-codex-hooks = pkgs.callPackage ./nix/packages/dispatcher-codex-hooks.nix") {
		t.Errorf("the flake does not export dispatcher-codex-hooks")
	}
}

// TestR2CodexHostOnAPersonsMachineIsASessionOfTheirPlace: with the host role's
// token and DISPATCHER_PLACE (no pod identity, no agent), the hook on the
// inputs of a real Codex turn registers the session under Codex's own id,
// named for its directory in the place ("host/work"), tells it it works for
// the owner and is not the owner, and hands it what waits as in a pod. A
// start that says it is at a terminal (DISPATCHER_SESSION_KIND=interactive)
// registers idle and leaves what waits for the first prompt; without it the
// session is busy and headless, as ADR 0148 says until C2 and C3.
func TestR2CodexHostOnAPersonsMachineIsASessionOfTheirPlace(t *testing.T) {
	// No headless harness above the hook, even when one runs this test.
	root := procRoot
	procRoot = t.TempDir()
	t.Cleanup(func() { procRoot = root })
	turn := codexTurn(t)
	start := func(kind string) (reg map[string]any, takes []string, said string) {
		d := &codexDispatcher{hand: map[string]string{"prompt": "WAITED-word"}}
		d.serve(t)
		t.Setenv("DISPATCHER_IDENTITY", t.TempDir()+"/none")
		t.Setenv("DISPATCHER_TOKEN", "host-token")
		t.Setenv("DISPATCHER_PLACE", "host")
		t.Setenv("AGENT_NAME", "")
		t.Setenv(codexHookSession, "")
		t.Setenv("DISPATCHER_SESSION_KIND", kind)
		n := d.count()
		out := runCodexHook(t, turn[0])
		for _, c := range d.since(n) {
			if c.Path == "/v1/sessions" {
				reg = c.Body
			} else {
				takes = append(takes, c.Body["how"].(string))
			}
		}
		return reg, takes, harness.Codex.HookText("SessionStart", []byte(out))
	}
	var in codexHookInput
	json.Unmarshal(turn[0], &in)

	reg, takes, said := start("")
	if reg["session"] != in.SessionID || reg["name"] != "work" || reg["kind"] != "headless" || reg["state"] != "busy" {
		t.Errorf("registered as %v", reg)
	}
	if !strings.Contains(said, "on the owner's machine (host)") || !strings.Contains(said, "host/work") || !strings.Contains(said, "not the owner") {
		t.Errorf("what the session is told: %s", said)
	}
	if len(takes) != 1 || takes[0] != "start" {
		t.Errorf("a headless start took %v", takes)
	}

	reg, takes, said = start("interactive")
	// Busy: Codex runs SessionStart inside the first prompt's turn (C2).
	if reg["kind"] != "interactive" || reg["state"] != "busy" || reg["name"] != "work" {
		t.Errorf("a start at a terminal registered as %v", reg)
	}
	if len(takes) != 0 {
		t.Errorf("a start at a terminal took %v at its start: what waits is for its first prompt", takes)
	}
	if !strings.Contains(said, "host/work") {
		t.Errorf("what the session at a terminal is told: %s", said)
	}

	// Its first prompt hands what waits (that the start left it is the
	// empty takes above).
	d := &codexDispatcher{hand: map[string]string{"prompt": "WAITED-word"}}
	d.serve(t)
	t.Setenv("DISPATCHER_IDENTITY", t.TempDir()+"/none")
	t.Setenv("DISPATCHER_TOKEN", "host-token")
	t.Setenv("DISPATCHER_PLACE", "host")
	t.Setenv("AGENT_NAME", "")
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	got := runCodexHook(t, turn[1])
	if !strings.Contains(got, "WAITED-word") {
		t.Errorf("the first prompt at a terminal said %q, not what waited", got)
	}
}
