package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
//	dispatcher harness session WORD [--name NAME] [--id ID]
//	    for agent-open --run: which harness a standing session starts on
//	    (sessionStart), one value a line: the harness, the model, the
//	    effort, the conversation to go on with and its file (each empty
//	    where none); exit 2 with the reason where this pod may not start it
//	dispatcher harness empty-prompt PID
//	    for agent-wake: whether the line on standard input (the cursor's
//	    line of the window of harness process PID, captured with its
//	    escapes) is that harness's prompt with nothing typed: exit 0 if so,
//	    1 if not
//	dispatcher harness conversation ID
//	    either harness's conversation ID in this home, one a line: the
//	    harness, its file, its directory, the model of its last turn, its
//	    name where known; exit 1 where neither home has it
func harnessCmd(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("say: dispatcher harness child NAME | codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE] | session WORD [--name NAME] [--id ID] | empty-prompt PID | conversation ID")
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
	case "session":
		if len(pos) > 1 {
			return errors.New("say: dispatcher harness session WORD [--name NAME] [--id ID]")
		}
		word := ""
		if len(pos) == 1 {
			word = pos[0]
		}
		st, err := sessionStart(word, one(flags, "name", ""), one(flags, "id", ""), getenv)
		if err != nil {
			return &exitError{code: 2, err: err}
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n%s\n%s\n", st.Kind, st.Model, st.Effort, st.ID, st.File)
		return nil
	case "empty-prompt":
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness empty-prompt PID < LINE")
		}
		pid, err := strconv.Atoi(pos[0])
		if err != nil || pid <= 1 {
			return errors.New("dispatcher harness empty-prompt: PID is a process's id")
		}
		line, _ := io.ReadAll(io.LimitReader(stdin, 64<<10))
		if !emptyPrompt(pid, strings.TrimRight(string(line), "\n")) {
			return &exitError{code: 1, err: errors.New("not at an empty prompt")}
		}
		return nil
	case "conversation":
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness conversation ID")
		}
		c, ok := harness.Find(codexHome(getenv), projectsDir(), pos[0])
		if !ok {
			return &exitError{code: 1, err: fmt.Errorf("no conversation %s in this home (%s, %s)", pos[0], codexHome(getenv), projectsDir())}
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n%s\n%s\n", c.Harness, c.File, c.Dir, c.Model, c.Name)
		return nil
	}
	return fmt.Errorf("dispatcher harness: no %q (child, codex-home, session, empty-prompt, conversation)", args[0])
}

// codexHome is Codex's home here: CODEX_HOME, else ~/.codex.
func codexHome(getenv func(string) string) string {
	if h := getenv("CODEX_HOME"); h != "" {
		return h
	}
	if h := getenv("HOME"); h != "" {
		return filepath.Join(h, ".codex")
	}
	return ""
}

// sessionAt is what a standing session starts on.
type sessionAt struct {
	Kind          harness.Kind
	Model, Effort string
	// ID and File: the conversation it goes on with, where the harness
	// is told one here (Codex's, which has no name to find it by).
	ID, File string
}

// sessionStart is which harness a standing session of this pod starts on
// (agent-open --run; ADR 0148, decisions 1 and 9), from its start's model
// word: the model agent-open was given for it (a tier, or a model named
// directly), else the remembered one, else the entry's tier or model;
// empty for the harness's own default (the first harness's).
//
//   - A tier of the installation's (AGENT_TIERS) gives the harness, the
//     model and the effort: the tier's, but for the entry's own tier
//     (AGENT_TIER) or a model named directly, the entry's effort
//     (AGENT_EFFORT: its own, else its tier's, else every agent's), as the
//     first harness has always been started. A model named directly is
//     the first harness's.
//   - With a conversation's id, the harness whose home holds it: a Codex
//     conversation is resumed on Codex. The word may then be the plain
//     model it last started on, which the pod's start passes: Codex is run
//     with it, at the entry's effort where the entry's tier is Codex's.
//   - On Codex with no id, the conversation the pod keeps for the name
//     (harness.CodexSessionOf), if Codex's home has it.
//   - Codex is refused as decision 9 says for this pod (harness.StandingMode).
func sessionStart(word, name, id string, getenv func(string) string) (sessionAt, error) {
	set, err := modeltier.Parse(getenv("AGENT_TIERS"))
	if err != nil {
		return sessionAt{}, fmt.Errorf("AGENT_TIERS: %v; no session starts while the tiers cannot be read", err)
	}
	entryTier := getenv("AGENT_TIER")
	k := set.Harness(word)
	model, effort, tier := set.Resolve(word)
	if tier == "" || tier == entryTier {
		effort = getenv("AGENT_EFFORT")
	}
	if word == "" {
		model = ""
	}
	cxHome := codexHome(getenv)
	at := sessionAt{Kind: k, Model: model, Effort: effort}
	if id != "" {
		c, found := harness.Find(cxHome, projectsDir(), id)
		switch {
		case !found:
			// Neither home has it: the harness the word says, which looks
			// for it as it does (Codex by the name the pod keeps).
			if k == harness.Claude {
				at.ID = id
			}
		case c.Harness == harness.Codex:
			at.ID, at.File = id, c.File
			if k != harness.Codex {
				// The word is the model it last started on, or the first
				// harness's: Codex goes on with what it can run.
				at.Kind, tier = harness.Codex, ""
				if set.Harness(entryTier) == harness.Codex {
					tier = entryTier
					at.Effort = getenv("AGENT_EFFORT")
				} else {
					at.Effort = ""
				}
				if _, isTier := set[word]; isTier || word == "" {
					// A tier of the first harness's: the entry's Codex
					// tier's model, else Codex's own.
					at.Model = ""
					if tier != "" {
						at.Model, _, _ = set.Resolve(tier)
					}
				}
			}
		default:
			// The first harness's conversation: it goes on there, on the
			// word's model where that is the first harness's.
			at.ID = id
			if k != harness.Claude {
				at.Kind, at.Model, at.Effort = harness.Claude, "", getenv("AGENT_EFFORT")
				tier = ""
			}
		}
	}
	if at.Kind != harness.Codex {
		return at, nil
	}
	if at.ID == "" {
		at.ID, at.File = harness.CodexSessionOf(getenv("HOME"), cxHome, name)
	}
	if _, err := harness.StandingMode(harness.Codex, tier, harness.PodFromEnv(getenv)); err != nil {
		return sessionAt{}, err
	}
	if !harness.Codex.TakesEffort(at.Effort) {
		// An effort Codex does not take (every agent's, set for the first
		// harness): Codex's own.
		at.Effort = ""
	}
	return at, nil
}

// emptyPrompt says whether line is the empty prompt of the harness that
// process pid is; of either harness where pid is none's (a process the
// record names that is no harness's program).
func emptyPrompt(pid int, line string) bool {
	if k, _, ok := harness.Process(procArgs(pid)); ok {
		return k.EmptyPrompt(line)
	}
	for _, k := range harness.Kinds {
		if k.EmptyPrompt(line) {
			return true
		}
	}
	return false
}

// procArgs is a process's command line, word by word: from /proc, else ps.
func procArgs(pid int) []string {
	if !noProc() {
		b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	}
	_, _, words, err := psStat(pid)
	if err != nil {
		return nil
	}
	return strings.Fields(words)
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
