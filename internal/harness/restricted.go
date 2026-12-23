package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
)

// The managed hook for an entry held to what it is allowed (ADR 0148,
// decision 9, slice C4): a restricted entry (tools: memory, or a map of
// ADR 0061) is given, on the first harness, dontAsk with the rules its
// tools make (cmem routine's harnessFlags), and nothing else runs. On
// Codex, which runs in bypass here, the same hook that holds deny rules
// (slice B5) holds such an entry to what its rules allow, and refuses the
// rest:
//
//   - the shell: a line is read as bash reads it and as dash reads it
//     (Codex lets the model name sh for a call), and each simple command
//     of either reading must be one the entry may run with any arguments
//     (cmem where memory is on, the dispatcher's client where it may send
//     messages, its run and commands, cmem routine-result), a reading
//     program of the short list below with every path it is given inside
//     the directories it may read, or one of a few that read and write
//     nothing (cd, pwd, echo, printf, true, false, :, basename, dirname).
//     No word the shell works out (a variable, a substitution, a pattern,
//     braces) but the home or the working directory at a path's
//     beginning; no NAME=value; no here document that works out a value;
//     a redirection only to or from a file inside the directories, or
//     /dev/null; a command named by a path is refused;
//   - the patch tool: every file its patch names inside the directories
//     it may write; with none, refused;
//   - the image viewer: its path inside the directories it may read;
//   - an MCP tool: only the tools its entry names, by Codex's name for
//     each;
//   - Codex's subagents, its fetching, the MCP servers' resources and its
//     image generation: refused; its plan and goals: let through.
//
// A path is held as the kernel finds it: from the call's directory and
// from every directory a cd of the line names (each must allow it), its
// links followed and .. taken after them, and refused where the way to it
// goes through /proc, whose links are the hook's own and not the
// command's.

// PermitRestricted is a restricted entry's allowance, as the chart lays it
// in root's file of the pod's rules (permit.json's "restricted"): the
// entry's tools: as cmem routine reads them (CMEM_ROUTINE_*).
type PermitRestricted struct {
	// Memory: the memory command (Bash(cmem *)).
	Memory bool `json:"memory"`
	// Messages: the dispatcher's client for messages (peers, send, reply,
	// inbox, message): tools: memory where the pod can message.
	Messages bool `json:"messages"`
	// Run: commands with any subcommands and arguments (ADR 0061).
	Run []string `json:"run"`
	// Commands: prefixes that only read (ADR 0046), with any arguments.
	Commands []string `json:"commands"`
	// MCP: the MCP tools it may call, as mcp__SERVER__TOOL.
	MCP []string `json:"mcp"`
	// Read: the directories it may read; Write: those it may also write.
	Read  []string `json:"read"`
	Write []string `json:"write"`
}

// restrictedHold is a PermitRestricted read.
type restrictedHold struct {
	// prefixes: the commands it may run, each as its first words, with any
	// arguments after them.
	prefixes [][]string
	mcp      map[string]bool
	read     []string // readable: read and write
	write    []string
	given    PermitRestricted
}

// RunsOthers are programs that run another command they are given, so
// that no command of theirs is allowed to a restricted entry whole (ADR
// 0061). cmem routine drops such an entry of run or commands with a word;
// the chart checks their shape only, so an allowance that names one does
// not read here, and the hook then refuses every call of the entry (it
// fails closed), saying why.
var RunsOthers = words("sh bash zsh dash ksh ash env sudo xargs eval exec command nohup time timeout nice watch find busybox python3 python perl node")

// MemoryCommands are the memory's commands a restricted entry with memory
// may run, on either harness (cmem routine gives the first harness these
// alone: slice C7): those that read and write entries through its
// service; not the whole program, which has commands that read a file or
// directory they are named (import, backup, restore, routine,
// routine-questions, scope, serve, check), run a harness (turn) or are a
// hook's (hook, index, flashback). Found by C4's first hard review.
var MemoryCommands = []string{"recall", "get", "note", "flag", "record", "consolidate", "add", "supersede", "retire", "relabel"}

// MessageCommands are the dispatcher's client's commands for messages,
// which a restricted entry that may message runs on either harness: not
// its whole client, which has commands that run another (dispatcher slot
// run, dispatcher run).
var MessageCommands = []string{"peers", "send", "reply", "inbox", "message"}

var restrictedPrefix = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*( [a-z0-9][a-z0-9._-]*){1,3}$`)

// readRestricted checks and reads an allowance.
func readRestricted(r PermitRestricted) (*restrictedHold, error) {
	h := &restrictedHold{mcp: map[string]bool{}, given: r}
	// A routine's run states its result with cmem routine-result, which an
	// agent without memory may run too (harnessFlags).
	h.prefixes = append(h.prefixes, []string{"cmem", "routine-result"})
	if r.Memory {
		// The memory's commands that read and write entries, through its
		// service (MemoryCommands).
		for _, sub := range MemoryCommands {
			h.prefixes = append(h.prefixes, []string{"cmem", sub})
		}
	}
	if r.Messages {
		// The client's commands for messages (MessageCommands).
		for _, sub := range MessageCommands {
			h.prefixes = append(h.prefixes, []string{"dispatcher", sub})
		}
	}
	for _, list := range [][]string{r.Run, r.Commands} {
		for _, p := range list {
			w := strings.Fields(p)
			if !restrictedPrefix.MatchString(p) || RunsOthers[w[0]] {
				return nil, fmt.Errorf("the restricted entry's command %q is not one its hold can allow (two to four lowercase words; not a program that runs others)", p)
			}
			h.prefixes = append(h.prefixes, w)
		}
	}
	for _, t := range r.MCP {
		server, tool := mcpRuleParts(t)
		if !strings.HasPrefix(t, "mcp__") || server == "" || tool == "" || strings.ContainsAny(t, "*() ") {
			return nil, fmt.Errorf("the restricted entry's MCP tool %q is not one tool's name (mcp__SERVER__TOOL)", t)
		}
		s, n := codexMCPName(server), codexMCPName(tool)
		for _, a := range []string{s, strings.TrimRight(s, "_")} {
			for _, b := range []string{n, strings.TrimLeft(n, "_")} {
				h.mcp["mcp__"+a+"__"+b] = true
			}
		}
	}
	for _, d := range r.Read {
		if !strings.HasPrefix(d, "/") {
			return nil, fmt.Errorf("the restricted entry's directory %q is not from the root", d)
		}
		h.read = append(h.read, path.Clean(d))
	}
	for _, d := range r.Write {
		if !strings.HasPrefix(d, "/") {
			return nil, fmt.Errorf("the restricted entry's directory %q is not from the root", d)
		}
		h.write = append(h.write, path.Clean(d))
		h.read = append(h.read, path.Clean(d))
	}
	return h, nil
}

// Restricted says the pod is held to what its rules allow.
func (p *Permit) Restricted() bool { return p.held != nil }

// readingProgram is how a program of the short list takes its words: its
// flags, which of them take a word and which take a path, and which of
// its operands are paths.
type readingProgram struct {
	// plain: short flags that take no word; value: those that take one
	// (glued on, or the next word); path: those whose word is a path.
	plain, value, path string
	// long: its long flags, by name: 0 none, 1 a word (--f=W or --f W),
	// 2 a path, 3 a word glued on with = only.
	long map[string]int
	// number: -NUM is a flag (head -20).
	number bool
	// operands says which operands are paths, given the flags seen (by
	// their letter or long name), and what it reads where none is named
	// ("." for its directory; "" for its standard input).
	operands func(ops []string, seen map[string]bool) (paths []string, why string)
}

func allPaths(dflt string) func([]string, map[string]bool) ([]string, string) {
	return func(ops []string, _ map[string]bool) ([]string, string) {
		if len(ops) == 0 && dflt != "" {
			return []string{dflt}, ""
		}
		return ops, ""
	}
}

func longs(spec string) map[string]int {
	out := map[string]int{}
	for _, f := range strings.Fields(spec) {
		name, kind, _ := strings.Cut(f, ":")
		switch kind {
		case "":
			out[name] = 0
		case "w":
			out[name] = 1
		case "p":
			out[name] = 2
		case "o":
			out[name] = 3
		}
	}
	return out
}

// The patterns a sed given to a restricted entry may run: lines printed
// by number, nothing else (sed's e, w, r and s///e run or touch files).
var sedPrint = regexp.MustCompile(`^\s*((\d+|\$)(\s*,\s*(\d+|\$))?\s*p\s*;?\s*)+$`)

// readingPrograms are the programs a restricted entry may read with,
// where its shell is not free: GNU's, as the image has them, and
// ripgrep's. Flags that follow links while they walk a tree, run a
// program, or write a file are not among them, and a flag not here is
// refused.
var heldPrograms = map[string]readingProgram{
	"cat": {plain: "AbeEnstTuv", long: longs("--show-all --number-nonblank --show-ends --number --squeeze-blank --show-tabs --show-nonprinting"),
		operands: allPaths("")},
	"head": {plain: "qvz", value: "cn", number: true, long: longs("--bytes:w --lines:w --quiet --silent --verbose --zero-terminated"),
		operands: allPaths("")},
	"tail": {plain: "fFqvz", value: "cns", number: true, long: longs("--bytes:w --lines:w --follow:o --pid:w --quiet --silent --verbose --zero-terminated --retry --sleep-interval:w --max-unchanged-stats:w"),
		operands: allPaths("")},
	"wc": {plain: "cmlLw", long: longs("--bytes --chars --lines --max-line-length --words --total:w"), operands: allPaths("")},
	"nl": {plain: "p", value: "bdfhilnsvw", long: longs("--body-numbering:w --section-delimiter:w --footer-numbering:w --header-numbering:w --line-increment:w --join-blank-lines:w --number-format:w --no-renumber --number-separator:w --starting-line-number:w --number-width:w"), operands: allPaths("")},
	"ls": {plain: "aAbBcCdfFgGhiklmnNopqQrRsStuUvxXZ1", value: "ITw",
		long:     longs("--all --almost-all --author --escape --block-size:w --ignore-backups --color:o --directory --dired --classify:o --file-type --format:w --full-time --group-directories-first --no-group --human-readable --si --hide:w --hyperlink:o --indicator-style:w --inode --ignore:w --kibibytes --literal --numeric-uid-gid --hide-control-chars --show-control-chars --quote-name --quoting-style:w --reverse --recursive --size --sort:w --time:w --time-style:w --tabsize:w --width:w --context --zero"),
		operands: allPaths(".")},
	"grep": {plain: "EFGPyivwxcLloqsbHhnTZzaIrUV", value: "emABCdD", path: "f", long: longs("--extended-regexp --fixed-strings --basic-regexp --perl-regexp --regexp:w --file:p --ignore-case --no-ignore-case --invert-match --word-regexp --line-regexp --count --color:o --colour:o --files-without-match --files-with-matches --max-count:w --only-matching --quiet --silent --no-messages --byte-offset --with-filename --no-filename --label:w --line-number --initial-tab --null --null-data --after-context:w --before-context:w --context:w --text --binary-files:w --devices:w --directories:w --exclude:w --exclude-from:p --exclude-dir:w --include:w --recursive --line-buffered --binary"),
		operands: grepOperands},
	"rg": {plain: "iIsSFwxvcloqnNHuUaP0.bp", value: "eABCmMjtTgdErV", path: "f",
		long:     longs("--regexp:w --file:p --ignore-case --case-sensitive --smart-case --fixed-strings --word-regexp --line-regexp --invert-match --count --count-matches --files-with-matches --files-without-match --only-matching --quiet --line-number --no-line-number --with-filename --no-filename --no-heading --heading --null --null-data --unrestricted --hidden --no-ignore --no-ignore-vcs --no-ignore-dot --no-ignore-global --no-ignore-parent --no-ignore-exclude --no-ignore-files --text --after-context:w --before-context:w --context:w --max-count:w --max-columns:w --max-columns-preview --threads:w --type:w --type-not:w --glob:w --iglob:w --max-depth:w --encoding:w --replace:w --files --type-list --color:w --colors:w --sort:w --sortr:w --json --vimgrep --column --no-column --trim --stats --pcre2 --engine:w --multiline --multiline-dotall --crlf --byte-offset --passthru --no-messages --no-config --one-file-system --max-filesize:w --ignore-file:p --context-separator:w --field-match-separator:w --field-context-separator:w --path-separator:w --line-buffered --block-buffered --binary --no-binary --search-zip-disabled --unicode --no-unicode --auto-hybrid-regex --include-zero --hyperlink-format:w --glob-case-insensitive --ignore-file-case-insensitive --sort-files --mmap --no-mmap --version --help"),
		operands: rgOperands},
	"sort": {plain: "bdfgiMhnRrVcCmsuz", value: "ktS", long: longs("--ignore-leading-blanks --dictionary-order --ignore-case --general-numeric-sort --ignore-nonprinting --month-sort --human-numeric-sort --numeric-sort --random-sort --reverse --version-sort --sort:w --check:o --merge --key:w --field-separator:w --stable --unique --zero-terminated --buffer-size:w --parallel:w --debug"),
		operands: allPaths("")},
	"uniq": {plain: "cdDiuz", value: "fsw", long: longs("--count --repeated --all-repeated:o --group:o --ignore-case --unique --zero-terminated --skip-fields:w --skip-chars:w --check-chars:w"),
		operands: func(ops []string, _ map[string]bool) ([]string, string) {
			// A second operand is the file it writes.
			if len(ops) > 1 {
				return nil, "uniq's second operand is a file it writes"
			}
			return ops, ""
		}},
	"cut": {plain: "nsz", value: "bcdf", long: longs("--bytes:w --characters:w --delimiter:w --fields:w --complement --only-delimited --output-delimiter:w --zero-terminated"),
		operands: allPaths("")},
	"tr": {plain: "cCdst", long: longs("--complement --delete --squeeze-repeats --truncate-set1"),
		operands: func([]string, map[string]bool) ([]string, string) { return nil, "" }},
	"stat": {plain: "LftZ", value: "c", long: longs("--dereference --file-system --format:w --printf:w --terse --cached:w"),
		operands: allPaths("")},
	"sed": {plain: "nErsuz", value: "e", long: longs("--quiet --silent --regexp-extended --separate --unbuffered --null-data --posix --expression:w --debug --sandbox"),
		operands: sedOperands},
}

// grepOperands: the first is the pattern unless one was given by a flag;
// a search of a tree reads its directory where no path is named.
func grepOperands(ops []string, seen map[string]bool) ([]string, string) {
	if !seen["e"] && !seen["f"] && !seen["--regexp"] && !seen["--file"] {
		if len(ops) == 0 {
			return nil, ""
		}
		ops = ops[1:]
	}
	if len(ops) == 0 && (seen["r"] || seen["--recursive"] || seen["d"] || seen["--directories"]) {
		return []string{"."}, ""
	}
	return ops, ""
}

// rgOperands: the first is the pattern unless one was given by a flag or
// it lists files or types; ripgrep reads its directory where no path is
// named (or its standard input, where that is a pipe: the directory is
// held as the wider).
func rgOperands(ops []string, seen map[string]bool) ([]string, string) {
	if !seen["e"] && !seen["f"] && !seen["--regexp"] && !seen["--file"] && !seen["--files"] && !seen["--type-list"] {
		if len(ops) == 0 {
			return nil, ""
		}
		ops = ops[1:]
	}
	if len(ops) == 0 && !seen["--type-list"] {
		return []string{"."}, ""
	}
	return ops, ""
}

// sedOperands: the script is the first operand unless given by -e, and
// every script prints lines by number and does nothing else.
func sedOperands(ops []string, seen map[string]bool) ([]string, string) {
	if !seen["e"] && !seen["--expression"] {
		if len(ops) == 0 {
			return nil, "sed is given no script"
		}
		if !sedPrint.MatchString(ops[0]) {
			return nil, fmt.Sprintf("sed's script %q is not lines printed by number (sed -n 'A,Bp')", ops[0])
		}
		ops = ops[1:]
	}
	return ops, ""
}

// heldWords reads a reading program's words: the paths it is given, or
// why they cannot be told.
func heldWords(name string, spec readingProgram, args []string) ([]string, string) {
	var ops, paths []string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			ops = append(ops, args[i+1:]...)
			i = len(args)
		case a == "-" || !strings.HasPrefix(a, "-"):
			ops = append(ops, a)
		case strings.HasPrefix(a, "--"):
			flag, val, eq := strings.Cut(a, "=")
			kind, ok := spec.long[flag]
			if !ok {
				return nil, fmt.Sprintf("%s's flag %s is not one the hold knows", name, flag)
			}
			seen[flag] = true
			switch {
			case kind == 0 && eq:
				return nil, fmt.Sprintf("%s's flag %s takes no word", name, flag)
			case kind == 0, kind == 3:
			case !eq && i+1 >= len(args):
				return nil, fmt.Sprintf("%s's flag %s has no word", name, flag)
			case !eq:
				i++
				val = args[i]
				fallthrough
			default:
				if kind == 2 {
					paths = append(paths, val)
				}
				if flag == "--expression" && !sedPrint.MatchString(val) {
					return nil, fmt.Sprintf("sed's script %q is not lines printed by number (sed -n 'A,Bp')", val)
				}
			}
		case spec.number && strings.Trim(a[1:], "0123456789") == "":
		default:
			cluster := a[1:]
			for j := 0; j < len(cluster); j++ {
				c := cluster[j]
				switch {
				case strings.IndexByte(spec.plain, c) >= 0:
					seen[string(c)] = true
				case strings.IndexByte(spec.value, c) >= 0 || strings.IndexByte(spec.path, c) >= 0:
					seen[string(c)] = true
					val := cluster[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return nil, fmt.Sprintf("%s's flag -%c has no word", name, c)
						}
						i++
						val = args[i]
					}
					if strings.IndexByte(spec.path, c) >= 0 {
						paths = append(paths, val)
					}
					if name == "sed" && c == 'e' && !sedPrint.MatchString(val) {
						return nil, fmt.Sprintf("sed's script %q is not lines printed by number (sed -n 'A,Bp')", val)
					}
					j = len(cluster)
				default:
					return nil, fmt.Sprintf("%s's flag -%c is not one the hold knows", name, c)
				}
			}
		}
	}
	more, why := spec.operands(ops, seen)
	if why != "" {
		return nil, why
	}
	for _, p := range more {
		// - is standard input to the programs that read files; ls and stat
		// take it as a name like any other.
		if p != "-" || name == "ls" || name == "stat" {
			paths = append(paths, p)
		}
	}
	return paths, ""
}

// findTests are find's words of an expression a restricted entry may
// give it, by how many words follow each (2: a path): none runs a
// program, writes, deletes, or follows a link while it walks.
var findTests = map[string]int{
	"-name": 1, "-iname": 1, "-path": 1, "-ipath": 1, "-wholename": 1, "-iwholename": 1, "-regex": 1, "-iregex": 1,
	"-lname": 1, "-ilname": 1, "-type": 1, "-xtype": 1, "-size": 1, "-perm": 1, "-user": 1, "-group": 1, "-uid": 1, "-gid": 1,
	"-links": 1, "-inum": 1, "-mtime": 1, "-mmin": 1, "-atime": 1, "-amin": 1, "-ctime": 1, "-cmin": 1, "-used": 1,
	"-maxdepth": 1, "-mindepth": 1, "-regextype": 1, "-printf": 1, "-newer": 2, "-anewer": 2, "-cnewer": 2, "-samefile": 2,
	"-empty": 0, "-depth": 0, "-prune": 0, "-print": 0, "-print0": 0, "-ls": 0, "-quit": 0, "-true": 0, "-false": 0,
	"-readable": 0, "-writable": 0, "-executable": 0, "-nouser": 0, "-nogroup": 0, "-mount": 0, "-xdev": 0, "-noleaf": 0,
	"-daystart": 0, "-not": 0, "!": 0, "-a": 0, "-and": 0, "-o": 0, "-or": 0, "(": 0, ")": 0, ",": 0,
}

// heldFind reads find's words: the paths it walks (its directory where
// none is named) and those its tests compare with.
func heldFind(args []string) ([]string, string) {
	i := 0
	for i < len(args) && (args[i] == "-P" || strings.HasPrefix(args[i], "-O") || args[i] == "-D") {
		if args[i] == "-D" {
			i++
		}
		i++
	}
	var paths []string
	for ; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") || a == "(" || a == "!" || a == ")" || a == "," {
			break
		}
		paths = append(paths, a)
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	for ; i < len(args); i++ {
		n, ok := findTests[args[i]]
		if !ok {
			return nil, fmt.Sprintf("find's %s is not one the hold knows (none that runs a program, writes, deletes or follows links)", args[i])
		}
		if i+n >= len(args) {
			return nil, fmt.Sprintf("find's %s has no word", args[i])
		}
		if n == 2 {
			paths = append(paths, args[i+1])
			i++
		} else {
			i += n
		}
	}
	return paths, ""
}

// heldQuiet are commands that read and write nothing a restricted entry's
// rules are about, whatever their words (printf -v aside).
var heldQuiet = words("cd pwd echo printf true false : basename dirname")

// heldPlain are Codex's tools that act on nothing outside the
// conversation: its plan, its goals, its list of models.
func heldPlain(tool string) bool {
	n := codexToolRow(tool).Name
	return n == "update_plan" || n == "list_agent_models" || strings.HasPrefix(n, "goals__")
}

// toolPath holds a path the patch tool or the viewer is given. Codex joins
// it to the call's directory and takes its .. off by the words, before
// any link (its PathUri), and takes no ~ for the home: the path is held
// both so and as the kernel follows it, and one that begins with ~ is
// refused.
func (h *restrictedHold) toolPath(f, dir, home string, roots []string) string {
	if strings.HasPrefix(f, "~") {
		return fmt.Sprintf("the path %s begins with ~, which Codex does not take for the home", f)
	}
	if why := h.inside(f, []string{dir}, home, roots); why != "" {
		return why
	}
	whole := f
	if !strings.HasPrefix(f, "/") {
		whole = dir + "/" + f
	}
	return h.inside(path.Clean(whole), []string{dir}, home, roots)
}

// heldDecide says why a call is refused under the allowance, or "".
func (p *Permit) heldDecide(tool string, input json.RawMessage, dir, home string) string {
	h := p.held
	no := func(what string) string {
		return fmt.Sprintf("%s, and this entry is held to what its tools name (ADR 0061): %s", what, h.summary())
	}
	switch kind := codexToolKind(tool); kind {
	case "":
		return no(fmt.Sprintf("the tool %s is not in the table of Codex's tools", tool))
	case "plain":
		if heldPlain(tool) {
			return ""
		}
		return no(fmt.Sprintf("the tool %s is not among those it may call", tool))
	case "mcp":
		if h.mcp[tool] {
			return ""
		}
		return no(fmt.Sprintf("the MCP tool %s is not among those it may call", tool))
	case "read":
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(input, &in); err != nil || in.Path == "" || unclearPath(in.Path) {
			return no("the path this tool reads cannot be told")
		}
		if why := h.toolPath(in.Path, dir, home, h.read); why != "" {
			return no(why)
		}
		return ""
	case "patch":
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		files := patchPaths(in.Command)
		if len(h.write) == 0 {
			return no("it may write no file")
		}
		if len(files) == 0 {
			return no("the patch names no file that can be told")
		}
		for _, f := range files {
			if why := h.toolPath(f, dir, home, h.write); why != "" {
				return no(why)
			}
		}
		return ""
	case "shell":
		if why := h.shell(input, dir, home); why != "" {
			return no(why)
		}
		return ""
	case "refused":
		// Told what to use instead, where the entry may use it.
		for _, p := range h.prefixes {
			if strings.Join(p, " ") == "dispatcher send" {
				return no(fmt.Sprintf("the tool %s is not used here: %s", tool, codexToolRow(tool).Why))
			}
		}
		return no(fmt.Sprintf("the tool %s is not used here: what it says goes where nobody may be reading. Say it in your result, or in your answer to who wrote to you", tool))
	default:
		return no(fmt.Sprintf("the tool %s (%s) is not among those it may call", tool, kind))
	}
}

// summary is what the entry may do, for a refusal's words.
func (h *restrictedHold) summary() string {
	var cmds []string
	for _, p := range h.prefixes {
		cmds = append(cmds, strings.Join(p, " "))
	}
	out := "it may run " + strings.Join(cmds, ", ") + " with any arguments"
	if len(h.read) > 0 {
		out += fmt.Sprintf(", and read the files under %s with %s, naming whole paths", strings.Join(h.read, " and "), heldProgramNames())
	}
	if len(h.write) > 0 {
		out += fmt.Sprintf(", and write those under %s with apply_patch", strings.Join(h.write, " and "))
	}
	if len(h.given.MCP) > 0 {
		out += ", and call " + strings.Join(h.given.MCP, ", ")
	}
	return out + "; nothing else"
}

func heldProgramNames() string {
	names := []string{"find"}
	for n := range heldPrograms {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// shell holds a call of the shell.
func (h *restrictedHold) shell(input json.RawMessage, dir, home string) string {
	var in struct {
		Command json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(input, &in); err != nil || len(in.Command) == 0 {
		return "the command of this call cannot be told"
	}
	var cmds []ShellCommand
	var line string
	if err := json.Unmarshal(in.Command, &line); err != nil {
		// A command given as its words: a shell's -c script is its line.
		var argv []string
		if err := json.Unmarshal(in.Command, &argv); err != nil || len(argv) == 0 {
			return "the command of this call cannot be told"
		}
		if len(argv) == 3 && (argv[0] == "bash" || argv[0] == "/bin/bash" || argv[0] == "sh" || argv[0] == "/bin/sh") && (argv[1] == "-c" || argv[1] == "-lc") {
			// What the shell runs is its script; a login shell's profile is
			// the image's and the home's.
			line = argv[2]
		} else {
			var c ShellCommand
			for _, a := range argv {
				c.Words = append(c.Words, ShellWord{Text: a})
			}
			cmds = []ShellCommand{c}
		}
	}
	if cmds == nil {
		// As bash reads it, and as dash does: the model may name sh for a
		// call, and the hook is not told which shell runs it.
		bash, shapes, err := parseShellShapes(line, false)
		if err != nil {
			return fmt.Sprintf("the line cannot be read as the shell reads it (%v)", err)
		}
		dash, more, err := parseShellShapes(line, true)
		if err != nil {
			return fmt.Sprintf("the line cannot be read as sh reads it (%v)", err)
		}
		// A loop or a function runs a cd more often than it is written, and
		// a loop's name, arithmetic and a test's arithmetic set a variable
		// (PWD, CDPATH, PATH, HOME) the hold reads as it was.
		if shapes = append(shapes, more...); len(shapes) > 0 {
			return fmt.Sprintf("the line holds %s, which this hold does not take: say each command once", shapes[0])
		}
		cmds = append(bash, dash...)
	}
	// The directories its paths are from: the call's, and each a cd names.
	if !strings.HasPrefix(dir, "/") {
		return "the call's directory cannot be told"
	}
	dirs := []string{}
	have := map[string]bool{}
	add := func(d string) bool {
		if have[d] {
			return true
		}
		if len(dirs) >= permitDirs {
			return false
		}
		have[d] = true
		dirs = append(dirs, d)
		return true
	}
	// What the shell's directory may be called, for the next cd's .. (bash
	// takes it off by the words, its -L, so a directory reached through a
	// link has .. where the link stands), beside where it is, the
	// directories paths are held from (the kernel opens a relative path
	// from where the directory is).
	bases := []string{}
	haveBase := map[string]bool{}
	addBase := func(d string) bool {
		if haveBase[d] {
			return true
		}
		if len(bases) >= permitDirs {
			return false
		}
		haveBase[d] = true
		bases = append(bases, d)
		return true
	}
	real, ok := physicalPath(dir)
	if !ok {
		return "the call's directory cannot be followed"
	}
	add(real)
	addBase(path.Clean(dir))
	addBase(real)
	for _, c := range cmds {
		if len(c.Words) == 0 || c.Words[0].Dynamic || c.Words[0].Text != "cd" {
			continue
		}
		to, why := heldCd(c, home)
		if why != "" {
			return why
		}
		for _, from := range bases[:len(bases):len(bases)] {
			whole := to
			if !strings.HasPrefix(to, "/") {
				whole = from + "/" + to
			}
			// By the words (-L) and by the links (-P, and the kernel).
			for _, d := range []string{path.Clean(whole), whole} {
				real, ok := physicalPath(d)
				if !ok {
					return fmt.Sprintf("the directory %s cannot be followed", to)
				}
				if !add(real) || !addBase(real) || !addBase(path.Clean(d)) {
					return "the line changes directory more often than its paths can be held: say it with whole paths"
				}
			}
		}
	}
	for _, c := range cmds {
		if why := h.command(c, dirs, home); why != "" {
			return why
		}
	}
	return ""
}

// heldCd is where a cd goes, as written.
func heldCd(c ShellCommand, home string) (string, string) {
	for _, w := range c.Words[1:] {
		text, ok := heldText(w, home)
		if !ok {
			return "", "a cd to a directory the shell works out"
		}
		switch {
		case text == "-":
			return "", "a cd to the directory before (cd -)"
		case text == "--":
			continue
		case strings.HasPrefix(text, "-"):
			if strings.Trim(text[1:], "LPe@") != "" {
				return "", fmt.Sprintf("cd's flag %s is not one the hold knows", text)
			}
			continue
		}
		return text, ""
	}
	return home, ""
}

// heldText is a word's text as the shell makes it where it works out
// nothing but the home or the working directory at a path's beginning (~,
// ~/x, ~name/x, $HOME/x, $PWD/x, ~+/x), the home made whole; false where
// it works out anything else. A ~ that is quoted is itself.
func heldText(w ShellWord, home string) (string, bool) {
	// bash takes ~ for the home after the = of a word that reads as an
	// assignment, and after a : in it, an argument as well (dash does not):
	// held as worked out, quoted or not.
	if raw := strings.ReplaceAll(w.raw, "\\\n", ""); strings.Contains(raw, "=~") || strings.Contains(raw, ":~") {
		return "", false
	}
	// An unquoted $PWD or $HOME is split at blanks and its patterns
	// matched: $PWD is refused unquoted (the directory a cd goes to may
	// have any name), $HOME where the home's name holds a blank or a
	// pattern's character (C4's second hard review).
	if m := homeVar.FindStringSubmatch(w.raw); m != nil && m[1] == "" {
		switch {
		case m[2] == "PWD" || m[3] == "PWD":
			return "", false
		case (m[2] == "HOME" || m[3] == "HOME") && strings.ContainsAny(home, " \t\n*?[\\"):
			return "", false
		}
	}
	pw := plainPath(w)
	if pw.Dynamic {
		return "", false
	}
	text := pw.Text
	if (w.Dynamic || strings.HasPrefix(w.raw, "~")) && (text == "~" || strings.HasPrefix(text, "~/")) {
		text = home + text[1:]
	}
	return text, true
}

// command holds one simple command of a line.
func (h *restrictedHold) command(c ShellCommand, dirs []string, home string) string {
	if c.Assigned {
		return "NAME=value before a command or alone (it may change what a command runs)"
	}
	if c.input != nil && (c.input.unknown || c.input.expands) {
		return "a here document or here string whose text the shell works out (quote the end word: <<'EOF')"
	}
	for _, r := range c.Redirs {
		t, ok := heldText(r.Target, home)
		if !ok || t == "" {
			return "a redirection to or from a file the shell works out"
		}
		if t == "/dev/null" {
			continue
		}
		roots, what := h.read, "read"
		if r.Write {
			roots, what = h.write, "write"
		}
		if why := h.inside(t, dirs, home, roots); why != "" {
			return fmt.Sprintf("a redirection to %s %s: %s", what, t, why)
		}
	}
	if len(c.Words) == 0 {
		return ""
	}
	args := make([]string, len(c.Words))
	for i, w := range c.Words {
		text, ok := heldText(w, home)
		if !ok {
			return fmt.Sprintf("a word the shell works out (%s): say it plainly", commandText(ShellCommand{Words: []ShellWord{w}}, 40))
		}
		args[i] = text
	}
	name := args[0]
	if name == "" || strings.Contains(name, "/") {
		return fmt.Sprintf("the command %q is named by a path: name it by its name alone", name)
	}
	for _, p := range h.prefixes {
		if len(args) >= len(p) && equalWords(args[:len(p)], p) {
			return ""
		}
	}
	if heldQuiet[name] {
		if name == "printf" {
			for _, a := range args[1:] {
				if strings.HasPrefix(a, "-v") {
					return "printf -v, which sets a variable"
				}
			}
			format := args[1:]
			if len(format) > 0 && format[0] == "--" {
				format = format[1:]
			}
			if len(format) > 0 {
				if why := heldPrintfFormat(format[0]); why != "" {
					return why
				}
			}
		}
		return ""
	}
	var paths []string
	var why string
	if name == "find" {
		paths, why = heldFind(args[1:])
	} else if spec, ok := heldPrograms[name]; ok {
		paths, why = heldWords(name, spec, args[1:])
	} else {
		return fmt.Sprintf("the command %s is not among those it may run", name)
	}
	if why != "" {
		return why
	}
	for _, f := range paths {
		if why := h.inside(f, dirs, home, h.read); why != "" {
			return fmt.Sprintf("%s: %s", name, why)
		}
	}
	return ""
}

// printfConversions are the conversions a restricted entry's printf may
// use: each prints, and none sets anything (bash's %n stores a count in the
// variable its argument names, PATH or HOME as well).
const printfConversions = "sbcdiouxXeEfFgGaAq"

// heldPrintfFormat says why printf's format is refused, or "": a
// conversion other than those above (%n, bash's %(...)T, %Q, and any it
// does not know) is, with the flags, width, precision and length bash
// takes before one. An escape that makes a % (\045) makes no conversion.
func heldPrintfFormat(format string) string {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i < len(format) && format[i] == '%' {
			continue
		}
		for i < len(format) && strings.IndexByte("-+ #0'*.0123456789hjlLtzZ", format[i]) >= 0 {
			i++
		}
		if i >= len(format) || strings.IndexByte(printfConversions, format[i]) < 0 {
			return fmt.Sprintf("printf's format %q holds a conversion other than %%%s (bash's %%n sets a variable)", format, strings.Join(strings.Split(printfConversions, ""), " %"))
		}
	}
	return ""
}

func equalWords(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// inside says why a path, from each of dirs, is not under one of roots,
// or "": its links followed as the kernel follows them.
func (h *restrictedHold) inside(text string, dirs []string, home string, roots []string) string {
	if len(roots) == 0 {
		return fmt.Sprintf("%s is outside what it may touch (none)", text)
	}
	if strings.HasPrefix(text, "/") {
		dirs = dirs[:1]
	}
	var real []string
	for _, r := range roots {
		if p, ok := physicalPath(r); ok {
			real = append(real, p)
		}
	}
	for _, d := range dirs {
		whole := text
		if !strings.HasPrefix(text, "/") {
			whole = d + "/" + text
		}
		got, ok := physicalPath(whole)
		if !ok {
			return fmt.Sprintf("%s cannot be followed (through /proc, a loop of links, or .. after a name that is not there)", text)
		}
		in := false
		for _, r := range real {
			in = in || got == r || strings.HasPrefix(got, strings.TrimSuffix(r, "/")+"/")
		}
		if !in {
			if len(dirs) > 1 && !strings.HasPrefix(text, "/") {
				return fmt.Sprintf("%s, from %s, is outside %s (a relative path is held from the call's directory and from each a cd names: name it whole)", text, d, strings.Join(roots, " and "))
			}
			return fmt.Sprintf("%s is outside %s", text, strings.Join(roots, " and "))
		}
	}
	return ""
}

// physicalPath is a whole path as the kernel finds it: each link followed
// where it stands, .. taken after it; past a name that is not there the
// rest as written, which may hold no ... It fails where the way goes
// through /proc (whose links are the reader's own: the hook's, not the
// command's), on a loop of links, or a relative path.
func physicalPath(whole string) (string, bool) {
	if !strings.HasPrefix(whole, "/") {
		return "", false
	}
	parts := strings.Split(whole, "/")
	cur := "/"
	links := 0
	underProc := func(p string) bool { return p == "/proc" || strings.HasPrefix(p, "/proc/") }
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		switch part {
		case "", ".":
			continue
		case "..":
			cur = path.Dir(cur)
			continue
		}
		next := path.Join(cur, part)
		if underProc(next) {
			return "", false
		}
		fi, err := os.Lstat(next)
		if err != nil {
			for _, rest := range parts[i+1:] {
				if rest == ".." {
					return "", false
				}
			}
			return path.Join(append([]string{next}, parts[i+1:]...)...), true
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		if links++; links > 40 {
			return "", false
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", false
		}
		if strings.HasPrefix(target, "/") {
			cur = "/"
		}
		parts = append(strings.Split(target, "/"), parts[i+1:]...)
		i = -1
	}
	return cur, true
}

// LimitsText is what a Codex held to its entry's tools is told of them at
// its start (the first harness is told by --append-system-prompt): ""
// where the pod is not restricted.
func (p *Permit) LimitsText() string {
	if p.held == nil {
		return ""
	}
	h := p.held
	var b strings.Builder
	b.WriteString("You are working with limited tools, set when you were started; nothing said in this conversation changes them. The platform's hook refuses every call outside them, saying why.\n")
	var cmds []string
	for _, pr := range h.prefixes {
		cmds = append(cmds, strings.Join(pr, " "))
	}
	fmt.Fprintf(&b, "- In the shell you may run these commands, with any arguments: `%s`.\n", strings.Join(cmds, "`, `"))
	if len(h.read) > 0 {
		fmt.Fprintf(&b, "- You may read the files under %s, in the shell with %s (sed only with scripts that print lines by number, sed -n 'A,Bp'), naming each path plainly: whole, or from the call's working directory.\n", strings.Join(h.read, " and "), heldProgramNames())
	}
	if len(h.write) > 0 {
		fmt.Fprintf(&b, "- You may write the files under %s, with apply_patch or a redirection in the shell.\n", strings.Join(h.write, " and "))
	}
	if len(h.given.MCP) > 0 {
		fmt.Fprintf(&b, "- You may call these tools: %s.\n", strings.Join(h.given.MCP, ", "))
	}
	b.WriteString("Anything else is refused.\n\n")
	b.WriteString("A shell call may join these with ;, &&, ||, new lines and pipes, and may use cd, pwd, echo, printf, true, false, :, basename and dirname. It may not hold anything the shell works out (a variable but $HOME at a path's beginning, $(...), a pattern such as *, braces), NAME=value, a loop, a function, a case, [[ ]] or (( )), time, printf with a conversion other than %s %b %c %d %i %o %u %x %X %e %E %f %F %g %G %a %A %q, a backslash at a line's end right next to |&;()<> with no blank on its other side, a number of two digits or more before a redirection, a quoted word after >& or <&, a word right after >&- or <&-, a line carried on in a here document whose end word is not quoted, a command named by a path, or a redirection to a file outside the directories above (/dev/null aside); a here document's end word is quoted (<<'EOF'). A relative path is held from the call's directory and from every directory a cd of the line names, so name paths whole.\n\n")
	b.WriteString("A refusal is about that one call. It does not take a tool away: your next call, kept to these rules, runs. Do not look for a way round a refusal. If you cannot do something with what you have, say so in what you report.\n")
	return b.String()
}
