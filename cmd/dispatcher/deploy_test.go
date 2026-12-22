package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// notTheOwners are the client's commands that scripts/deploy.sh does not
// pass through as the owner: what runs in a pod or on the owner's machine
// as itself (the service, a pod's first process, a job's step, the hooks),
// what only a pod's own token may say, and dump, which it handles apart.
var notTheOwners = []string{
	"serve", "supervise", "run", "attach", "meter", "stand-in", "ready", "caches", "source", "tool-cache",
	"attend", "reopen", "hook", "reading", "notice", "slot", "opening", "closing", "dump",
	"tree",    // a session's, in its pod on the shared work tree (ADR 0142)
	// harness: the owner's show, promote and hold (ADR new-harness-vetting) beside a pod's child-harness and entry (ADR 0148)
}

// TestDeployPassesTheOwnersCommands: every command the client's usage
// names is either passed through by scripts/deploy.sh CONTEXT dispatch,
// as the owner, or one that is not the owner's to give from there. A
// command added to the client is put in one of the two, so the owner never
// has to run the client by hand for it (dispatch slots mode was missing).
func TestDeployPassesTheOwnersCommands(t *testing.T) {
	b, err := os.ReadFile("../../scripts/deploy.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "\ndispatch)\n")
	if !ok {
		t.Fatal("scripts/deploy.sh has no dispatch) case")
	}
	m := regexp.MustCompile(`(?m)^\s+(status \|[^)]*)\)$`).FindStringSubmatch(rest)
	if m == nil {
		t.Fatal("scripts/deploy.sh's dispatch has no list of commands it passes to the client")
	}
	var passed []string
	for _, c := range strings.Split(m[1], "|") {
		passed = append(passed, strings.TrimSpace(c))
	}
	named := map[string]bool{}
	for _, l := range strings.Split(usage, "\n") {
		// A command's line begins with it; a description's continues indented.
		if rest, ok := strings.CutPrefix(l, "dispatcher "); ok {
			named[strings.Fields(rest)[0]] = true
		}
	}
	for _, must := range []string{"slots", "usage", "limits", "maintenance", "priority", "task", "account"} {
		if !named[must] {
			t.Errorf("the client's usage no longer names %q", must)
		}
	}
	for c := range named {
		in, out := slices.Contains(passed, c), slices.Contains(notTheOwners, c)
		switch {
		case in && out:
			t.Errorf("%q is passed through by deploy.sh and listed as not the owner's", c)
		case !in && !out:
			t.Errorf("the client's %q is not passed through by scripts/deploy.sh CONTEXT dispatch: add it there, or to notTheOwners", c)
		}
	}
	for _, c := range passed {
		if !named[c] {
			t.Errorf("deploy.sh passes %q, which the client's usage does not name", c)
		}
	}
}
