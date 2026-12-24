package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
//	dispatcher harness codex-ask-tools
//	    the line for the stand-in's script that has a turn's requests
//	    hold those code mode leaves out of its description too
//	dispatcher harness codex-models FILE
//	    the model list FILE holds (codex debug models --bundled) as the
//	    stand-in keeps it (codex-release-models.json)
//	dispatcher harness codex-off FILE
//	    the tools of the seam's table that the requirements in FILE
//	    (Codex's requirements.toml) switch off, by their column off
//	dispatcher harness codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE] [--plugins 'P@M ...'] [--placeholder FILE|none]
//	    lays a start on Codex's files in its CODEX_HOME (decision 5); the
//	    placeholder sign-in is CODEX_PLACEHOLDER, else the image's
//	    /usr/local/lib/codex/auth.json; of the plugins named (AGENT_PLUGINS
//	    unless given) as the first harness installed them in the home,
//	    their skills and MCP servers, and what each goes without said
//	    (decision 10)
//	dispatcher harness session WORD [--name NAME] [--id ID] [--dir DIR]
//	    for agent-open --run: which harness a standing session starts on
//	    (sessionStart), in DIR (here where not given), one value a line:
//	    the harness, the model, the effort, the conversation to go on with
//	    and its file (each empty where none). With a dispatcher, also the
//	    selection for the start hook and "follow" on a tier. Exit 2 where
//	    this pod may not start it
//	dispatcher harness empty-prompt PID
//	    for agent-wake: whether the line on standard input (the cursor's
//	    line of the window of harness process PID, captured with its
//	    escapes) is that harness's prompt with nothing typed: exit 0 if so,
//	    1 if not
//	dispatcher harness conversation ID
//	    either harness's conversation ID in this home, one a line: the
//	    harness, its file, its directory, the model of its last turn, its
//	    name where known; exit 1 where neither home has it. Codex's file
//	    compressed (.jsonl.zst), which is not read, is said on standard
//	    error, its directory and model empty
func harnessCmd(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("say: dispatcher harness child NAME | codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE] | session WORD [--name NAME] [--id ID] [--dir DIR] | empty-prompt PID | conversation ID")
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
	case "codex-models":
		// The pinned release's model list, as `codex debug models
		// --bundled` printed it into FILE, in the form the stand-in keeps
		// it (codex-release-models.json).
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness codex-models FILE")
		}
		raw, err := os.ReadFile(pos[0])
		if err != nil {
			return err
		}
		record, err := harness.CodexModelsRecord(raw)
		if err != nil {
			return err
		}
		_, err = stdout.Write(record)
		return err
	case "codex-ask-tools":
		// The line of a stand-in's script that has code mode say every
		// tool a script may call, for the turn's requests to hold.
		input, _ := json.Marshal(map[string]string{"input": harness.CodexAllToolsScript})
		_, err := fmt.Fprintf(stdout, "stand-in: use exec %s\n", input)
		return err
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
	case "codex-off":
		// The tools of the table that Codex's requirements in FILE switch
		// off (decision 9, condition 2): a check that asks the release
		// for its tools under them does not see these offered.
		if len(pos) != 1 {
			return errors.New("say: dispatcher harness codex-off FILE")
		}
		raw, err := os.ReadFile(pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, strings.Join(harness.CodexSwitchedOff(raw), " "))
		return nil
	case "codex-home":
		home := one(flags, "home", getenv("CODEX_HOME"))
		if home == "" {
			if h := getenv("HOME"); h != "" {
				home = filepath.Join(h, ".codex")
			}
		}
		h := harness.CodexHome{Dir: home, Model: one(flags, "model", ""), Effort: one(flags, "effort", ""),
			Placeholder: one(flags, "placeholder", getenv("CODEX_PLACEHOLDER")),
			Restricted:  harness.PodFromEnv(getenv).Restricted}
		if h.Placeholder == "" {
			h.Placeholder = "/usr/local/lib/codex/auth.json"
		}
		if h.Placeholder == "none" {
			h.Placeholder = ""
		}
		if dir := getenv("HOME"); dir != "" {
			h.Instructions = filepath.Join(dir, ".claude", "CLAUDE.md")
			// The entry's plugins as the first harness installed them in
			// the home (ADR 0148, decision 10).
			h.PluginsDir = filepath.Join(dir, ".claude", "plugins")
		}
		h.Plugins = strings.Fields(one(flags, "plugins", getenv("AGENT_PLUGINS")))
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
		// A standing session and a child lay out their home where they
		// start. A supervised session checks its own directory instead
		// of the volume root where its set-up runs.
		if getenv("DISPATCHER_SUPERVISED") == "" || getenv("CMEM_HOOK") == "off" {
			if warning := harness.CodexProjectWarning("."); warning != "" {
				fmt.Fprintf(stderr, "agent: %s\n", warning)
			}
		}
		for _, s := range w.Skipped {
			fmt.Fprintf(stderr, "agent: the MCP server %s, so a start on Codex is not given it\n", s)
		}
		if len(w.Servers) > 0 {
			fmt.Fprintf(stdout, "agent: Codex's MCP servers: %s\n", strings.Join(w.Servers, " "))
		}
		// What a plugin's files say is said on one line each: a line break
		// in them would be a line of set-up's own (one the session's record
		// is made from, below).
		if len(w.PluginSkills) > 0 {
			fmt.Fprintf(stdout, "agent: the plugins' skills for Codex: %s\n", oneLine(strings.Join(w.PluginSkills, " "), 2000))
		}
		for _, s := range w.PluginSkipped {
			fmt.Fprintf(stderr, "agent: of the plugins, %s, so a start on Codex is not given it\n", oneLine(s, 600))
		}
		// Said in these words, which the session's supervisor puts on the
		// session's record (supervisor.notInstalled).
		for _, p := range w.NotCarried {
			fmt.Fprintf(stderr, "%s%s goes without its %s (ADR 0148, decision 10)\n", harness.NotCarriedSaid, oneLine(p.Plugin, 200), oneLine(strings.Join(p.Parts, ", "), 600))
		}
		return nil
	case "session":
		if len(pos) > 1 {
			return errors.New("say: dispatcher harness session WORD [--name NAME] [--id ID] [--dir DIR]")
		}
		word := ""
		if len(pos) == 1 {
			word = pos[0]
		}
		dir := one(flags, "dir", "")
		if dir == "" {
			dir, _ = os.Getwd()
		}
		name, id := one(flags, "name", ""), one(flags, "id", "")
		var st sessionAt
		var selection modeltier.Start
		if getenv("DISPATCHER_URL") != "" {
			st, selection, err = standingStart(word, name, id, dir, getenv)
		} else {
			st, err = sessionStart(word, name, id, dir, getenv)
		}
		if err != nil {
			return &exitError{code: 2, err: err}
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n%s\n%s\n", st.Kind, st.Model, st.Effort, st.ID, st.File)
		if selection.Harness != "" {
			b, _ := json.Marshal(selection)
			fmt.Fprintln(stdout, string(b))
			if selection.Follows() {
				fmt.Fprintln(stdout, "follow")
			}
		}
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
		if c.Compressed {
			fmt.Fprintf(stderr, "dispatcher harness conversation: %s is compressed (.jsonl.zst), which is not read here: its directory and model are not said\n", c.File)
		}
		fmt.Fprintf(stdout, "%s\n%s\n%s\n%s\n%s\n", c.Harness, c.File, c.Dir, c.Model, c.Name)
		return nil
	}
	return fmt.Errorf("dispatcher harness: no %q (child, codex-home, codex-ask-tools, codex-models, codex-tools, codex-off, session, empty-prompt, conversation)", args[0])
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
//   - On Codex with an id neither home has: refused, not started on
//     another conversation.
//   - On Codex with no id, the conversation the pod keeps for the name
//     (harness.CodexSessionOf), if Codex's home has it and it was held in
//     dir, the start's directory; else a new one.
//   - Codex is refused as decision 9 says for this pod (harness.StandingMode).
func sessionStart(word, name, id, dir string, getenv func(string) string) (sessionAt, error) {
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
		case !found && k == harness.Codex:
			// Neither home has it (a mistyped id, or one from another
			// home): not another conversation in its place.
			return sessionAt{}, fmt.Errorf("no conversation %s in this home (Codex's %s, the first harness's %s): the session is not started on another; "+
				"without an id it starts on the one kept for its name in this directory, else a new one", id, cxHome, projectsDir())
		case !found:
			// Neither home has it: the first harness, which looks for it
			// itself, and starts a new one where it does not find it.
			at.ID = id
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
		at.ID, at.File = harness.CodexSessionOf(getenv("HOME"), cxHome, name, dir)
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
