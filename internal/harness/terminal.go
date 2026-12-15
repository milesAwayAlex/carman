package harness

import (
	"path/filepath"
	"strings"
)

// The terminal (ADR 0148, decision 4, "The terminal"; slice C2): which
// process is the harness, whether it runs at a terminal or headless, and
// what an empty prompt looks like, so that the pod's watcher and the
// scripts that type into a session's window name no harness themselves.

// Process says which harness a command line is, and whether it is a
// harness at a terminal (its interactive program, which a person or the
// watcher can type into) rather than a headless run (`claude -p`, `codex
// exec`). ok is false for a command line that is no harness's.
//
// The first harness is its `claude` program, a build of it under
// .../claude/versions/, or node running a script of it. Codex is its
// `codex` program (the release's binary, or node's launcher of it, which
// hands over to the binary); `codex exec` (or `e`), `review`, and its
// servers are headless, its TUI (no subcommand, `resume`, `fork`) is not.
// The first harness's headless run is said by its environment, not its
// command line (CLAUDE_CODE_ENTRYPOINT): here it is taken for a terminal.
func Process(args []string) (k Kind, terminal, ok bool) {
	if len(args) == 0 || args[0] == "" {
		return "", false, false
	}
	base := filepath.Base(args[0])
	switch {
	case base == "claude" || strings.Contains(args[0], "/claude/versions/"):
		return Claude, true, true
	case base == "codex":
		return Codex, codexTerminal(args[1:]), true
	case base == "node":
		for i, a := range args[1:] {
			switch b := filepath.Base(a); {
			case strings.Contains(a, "codex") && (b == "codex.js" || b == "codex"):
				return Codex, codexTerminal(args[i+2:]), true
			case strings.Contains(a, "claude"):
				return Claude, true, true
			}
		}
	}
	return "", false, false
}

// codexValued are Codex's options that take a value as the next word.
var codexValued = map[string]bool{
	"-c": true, "--config": true, "-m": true, "--model": true, "-p": true, "--profile": true,
	"-C": true, "--cd": true, "-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true,
	"-i": true, "--image": true, "--enable": true, "--disable": true, "--add-dir": true,
	"--local-provider": true, "--remote": true, "--remote-auth-token-env": true,
}

// codexHeadless are Codex's subcommands that run no TUI.
var codexHeadless = map[string]bool{
	"exec": true, "e": true, "review": true, "app-server": true, "mcp-server": true, "exec-server": true,
	"mcp": true, "login": true, "logout": true, "apply": true, "a": true, "sandbox": true, "debug": true,
	"completion": true, "cloud": true, "features": true, "help": true,
}

// codexTerminal says whether Codex's arguments start its TUI: the first
// word that is no option nor an option's value is its subcommand, or the
// TUI's prompt.
func codexTerminal(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return true // a prompt follows
		case codexValued[a]:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return !codexHeadless[a]
		}
	}
	return true
}

// EmptyPrompt says whether the line the cursor is on in a harness's
// window, as tmux captures it with its escapes (capture-pane -e), is the
// harness's prompt with nothing typed: what the watcher types a line
// into (ADR 0075). The first harness's is ❯ alone (its text, whatever its
// style); Codex's is a bold › and, in an empty composer, its placeholder
// drawn dim ("Ask Codex to do anything", seen on 0.177.4): text typed
// there is not dim, and a line half typed is not an empty prompt.
func (k Kind) EmptyPrompt(line string) bool {
	all, bright := visible(line)
	switch k {
	case Claude:
		return all == "❯"
	case Codex:
		return bright == "›"
	}
	return false
}

// visible is a captured line's text without its escapes, and the part of
// it not drawn dim (SGR 2), each with no-break spaces made spaces and
// trailing space trimmed.
func visible(line string) (all, bright string) {
	var a, b strings.Builder
	dim := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == 0x1b {
			// CSI: ESC [ params final; OSC (a title, a link): ESC ] text,
			// ended by BEL or ESC \ (or the line's end); anything else:
			// ESC and one byte.
			if i+1 < len(line) && line[i+1] == ']' {
				j := i + 2
				for j < len(line) && line[j] != 0x07 && !(line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\') {
					j++
				}
				if j < len(line) && line[j] == 0x1b {
					j++
				}
				i = j
			} else if i+1 < len(line) && line[i+1] == '[' {
				j := i + 2
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j < len(line) && line[j] == 'm' {
					dim = sgrDim(line[i+2:j], dim)
				}
				i = j
			} else {
				i++
			}
			continue
		}
		a.WriteByte(c)
		if !dim {
			b.WriteByte(c)
		}
	}
	clean := func(s string) string {
		return strings.TrimRight(strings.ReplaceAll(s, "\u00a0", " "), " \t\r\n")
	}
	return clean(a.String()), strings.TrimSpace(clean(b.String()))
}

// sgrDim is whether text is dim after an SGR's parameters.
func sgrDim(params string, dim bool) bool {
	if params == "" {
		return false
	}
	ps := strings.Split(params, ";")
	for i := 0; i < len(ps); i++ {
		switch ps[i] {
		case "0", "00", "22":
			dim = false
		case "2", "02":
			dim = true
		case "38", "48", "58":
			// A colour: 5;N or 2;R;G;B follow, which are not attributes.
			if i+1 < len(ps) && ps[i+1] == "5" {
				i += 2
			} else if i+1 < len(ps) && ps[i+1] == "2" {
				i += 4
			}
		}
	}
	return dim
}
