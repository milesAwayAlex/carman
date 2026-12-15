package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"carman/internal/harness"
	"carman/internal/modeltier"
)

// dispatcher harness ...: what shell asks the harness seam (ADR 0148,
// decision 4), so that it names no harness itself.
//
//	dispatcher harness child [--rules FILE] NAME
//	    for child-harness: the harness, the model and the effort a child
//	    started on NAME (a tier, or a model named directly, which runs on
//	    the first harness) runs with, one a line, and a fourth,
//	    "restricted", for a Codex child of a pod held to what its tools
//	    name (slice C4); exit 2 with the reason
//	    where this pod may not start it (decision 9). --rules: the pod's
//	    rules for Codex read from FILE and not root's, for a test: it
//	    changes what this command says, not what the managed hook holds
//	dispatcher harness codex-tools FILE
//	    the tools Codex offered in the requests FILE keeps, held against
//	    the seam's table of them (decision 9, condition 2)
//	dispatcher harness codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE] [--placeholder FILE|none]
//	    lays a start on Codex's files in its CODEX_HOME (decision 5); the
//	    placeholder sign-in is CODEX_PLACEHOLDER, else the image's
//	    /usr/local/lib/codex/auth.json
func harnessCmd(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("say: dispatcher harness child NAME | codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE]")
	}
	pos, flags, err := parse(args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "child":
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness child [--rules FILE] NAME")
		}
		rules := one(flags, "rules", harness.PermitFile)
		k, model, effort, held, err := childStart(pos[0], rules, getenv)
		if err != nil {
			return &exitError{code: 2, err: err}
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n", k, model, effort)
		// A Codex child of a pod held to what its tools name (slice C4):
		// child-harness refuses it the flags that would change what
		// Codex reads or starts, beyond the managed hook's reach.
		if held {
			fmt.Fprintln(stdout, "restricted")
		}
		// Where the pod's deny rules are held less far on Codex than they
		// read, the child's start says so (decision 9).
		if k == harness.Codex {
			if p, err := harness.LoadPermit(rules); err == nil {
				for _, note := range p.Notes() {
					fmt.Fprintf(stderr, "agent: %s\n", note)
				}
			}
		}
		return nil
	case "codex-tools":
		// The tools a Codex offered the model in the requests kept in FILE
		// (JSON lines of method, path and body, as a check's door keeps
		// them), held against the seam's table (decision 9, condition 2):
		// it prints them, and ends 1 where one is not in the table.
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness codex-tools FILE")
		}
		raw, err := os.ReadFile(pos[0])
		if err != nil {
			return err
		}
		var offered []string
		seen := map[string]bool{}
		turns := 0
		for _, line := range strings.Split(string(raw), "\n") {
			var r struct{ Method, Path, Body string }
			if json.Unmarshal([]byte(line), &r) != nil || r.Method != "POST" || !strings.HasSuffix(strings.TrimRight(r.Path, "/"), "/responses") {
				continue
			}
			names, err := harness.CodexOffered([]byte(r.Body))
			if err != nil {
				return err
			}
			turns++
			for _, n := range names {
				if !seen[n] {
					seen[n] = true
					offered = append(offered, n)
				}
			}
		}
		if turns == 0 || len(offered) == 0 {
			return fmt.Errorf("%s holds no request of Codex's that offers a tool", pos[0])
		}
		sort.Strings(offered)
		fmt.Fprintln(stdout, strings.Join(offered, " "))
		if unnamed := harness.CodexUnnamed(offered); len(unnamed) > 0 {
			return &exitError{code: 1, err: fmt.Errorf("Codex offers tools the seam's table (internal/harness/harness.json, permit.codexTools) does not name: %s; say for each how the managed hook holds it, or how it is switched off (ADR 0148, decision 9, condition 2)", strings.Join(unnamed, ", "))}
		}
		return nil
	case "codex-home":
		home := one(flags, "home", getenv("CODEX_HOME"))
		if home == "" {
			if h := getenv("HOME"); h != "" {
				home = filepath.Join(h, ".codex")
			}
		}
		h := harness.CodexHome{Dir: home, Model: one(flags, "model", ""), Effort: one(flags, "effort", ""),
			Placeholder: one(flags, "placeholder", getenv("CODEX_PLACEHOLDER"))}
		if h.Placeholder == "" {
			h.Placeholder = "/usr/local/lib/codex/auth.json"
		}
		if h.Placeholder == "none" {
			h.Placeholder = ""
		}
		if dir := getenv("HOME"); dir != "" {
			h.Instructions = filepath.Join(dir, ".claude", "CLAUDE.md")
		}
		if file := one(flags, "mcp", ""); file != "" {
			raw, err := os.ReadFile(file)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			h.MCP = raw
		}
		w, err := h.Write()
		if err != nil {
			return fmt.Errorf("Codex's home %s: %v", home, err)
		}
		for _, s := range w.Skipped {
			fmt.Fprintf(stderr, "agent: the MCP server %s, so a start on Codex is not given it\n", s)
		}
		if len(w.Servers) > 0 {
			fmt.Fprintf(stdout, "agent: Codex's MCP servers: %s\n", strings.Join(w.Servers, " "))
		}
		return nil
	}
	return fmt.Errorf("dispatcher harness: no %q (child, codex-home, codex-tools)", args[0])
}

// childStart is what child-harness starts on NAME from this pod: the
// tier's harness, model and effort where NAME is a tier of the
// installation's (AGENT_TIERS), else NAME as a model on the first harness
// with no effort; refused where the tier's harness may not be started
// from this pod (harness.ChildMode).
func childStart(name, rules string, getenv func(string) string) (harness.Kind, string, string, bool, error) {
	set, err := modeltier.Parse(getenv("AGENT_TIERS"))
	if err != nil {
		// Which harness a tier is cannot be told: nothing starts.
		return "", "", "", false, fmt.Errorf("AGENT_TIERS: %v; no child starts while the tiers cannot be read", err)
	}
	k := set.Harness(name)
	model, effort, tier := set.Resolve(name)
	pod := harness.PodFromEnv(getenv)
	pod.Rules = rules
	if _, err := harness.ChildMode(k, tier, pod); err != nil {
		return "", "", "", false, err
	}
	return k, model, effort, k == harness.Codex && pod.Restricted, nil
}

// exitError ends the command with its code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }
