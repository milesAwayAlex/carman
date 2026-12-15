package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"carman/internal/harness"
	"carman/internal/modeltier"
)

// dispatcher harness ...: what shell asks the harness seam (ADR 0148,
// decision 4), so that it names no harness itself.
//
//	dispatcher harness child NAME
//	    for child-harness: the harness, the model and the effort a child
//	    started on NAME (a tier, or a model named directly, which runs on
//	    the first harness) runs with, one a line; exit 2 with the reason
//	    where this pod may not start it (decision 9)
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
			return errors.New("say: dispatcher harness child NAME")
		}
		k, model, effort, err := childStart(pos[0], getenv)
		if err != nil {
			return &exitError{code: 2, err: err}
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n", k, model, effort)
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
	return fmt.Errorf("dispatcher harness: no %q (child, codex-home)", args[0])
}

// childStart is what child-harness starts on NAME from this pod: the
// tier's harness, model and effort where NAME is a tier of the
// installation's (AGENT_TIERS), else NAME as a model on the first harness
// with no effort; refused where the tier's harness may not be started
// from this pod (harness.ChildMode).
func childStart(name string, getenv func(string) string) (harness.Kind, string, string, error) {
	set, err := modeltier.Parse(getenv("AGENT_TIERS"))
	if err != nil {
		// Which harness a tier is cannot be told: nothing starts.
		return "", "", "", fmt.Errorf("AGENT_TIERS: %v; no child starts while the tiers cannot be read", err)
	}
	k := set.Harness(name)
	model, effort, tier := set.Resolve(name)
	if _, err := harness.ChildMode(k, tier, harness.PodFromEnv(getenv)); err != nil {
		return "", "", "", err
	}
	return k, model, effort, nil
}

// exitError ends the command with its code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }
