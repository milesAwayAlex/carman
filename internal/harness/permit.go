package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// The managed hook's rules (ADR 0148, decision 9, slice B5): the deny
// rules the first harness is given (agent.deniedTools, agent.permissions'
// deny, an entry's own), read from root's file in the pod and held on
// each tool call of a Codex that runs in bypass. `dispatcher hook codex
// --permit` on PreToolUse asks Decide.
//
// How each kind of rule is held on Codex, which has a shell and a patch
// tool where the first harness has tools of its own:
//
//   - Bash(...): on every simple command of the line, read as the shell
//     reads it (ParseShell), the commands a wrapper runs included (env,
//     timeout, sh -c, eval and the like); a line that cannot be read, and a
//     command whose name the shell works out, is refused.
//   - mcp__SERVER__TOOL, mcp__SERVER__*, mcp__SERVER: on every name Codex
//     could have made of the tool's (mcpRuleHolds), read from its source.
//   - Read(...), Edit(...), Write(...) and the like, where the shell is
//     free: on the patch tool's paths, on the arguments of the known
//     reading and writing programs, on redirections and on the image the
//     viewing tool is given, and no further: a free shell reads what the
//     pod can read (Notes says so, for the session's record).
//   - WebFetch, WebSearch: Codex's hosted search is switched off for the
//     pod by root's requirements (the chart), a fetching tool that passes
//     the hook is refused, and the shell's programs are not held.
//   - Agent, Task: Codex's own subagents.
//   - A tool of the first harness Codex has nothing like (the seam's list)
//     is held by there being none.
//
// A rule in another shape is not translated: ReadPermit fails, the hook
// then refuses every call, and the chart fails the render of an entry that
// names a Codex tier.

// PermitFile is where the chart lays a pod's rules: root's, read-only, on
// no volume of the session. A variable only so that tests, run in an
// agent's pod where the file is the pod's own, read none
// (NoPermitFileInTests); nothing at run time sets it.
var PermitFile = "/etc/codex/permit.json"

// RequirementsFile is where Codex reads its managed requirements on Linux,
// the chart's in a held pod (decision 9). A variable for the reason
// PermitFile is.
var RequirementsFile = "/etc/codex/requirements.toml"

// NoPermitFileInTests points PermitFile and RequirementsFile at no file: a
// package's tests call it in TestMain, so that what they find does not
// depend on the pod they run in.
func NoPermitFileInTests() {
	PermitFile = "/nonexistent/codex/permit.json"
	RequirementsFile = "/nonexistent/codex/requirements.toml"
}

var managedHooksOnly = regexp.MustCompile(`(?m)^[ \t]*allow_managed_hooks_only[ \t]*=[ \t]*true\b`)

// ManagedHooksOnly says whether root's requirements run the managed hooks
// alone, under which Codex drops, with no word, a hook given on its command
// line (seen on 0.177.4): a session held by such hooks would be held by
// nothing. A file that cannot be read where it is says so.
func ManagedHooksOnly() (bool, error) {
	raw, err := os.ReadFile(RequirementsFile)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("Codex's requirements at %s: %w", RequirementsFile, err)
	}
	return managedHooksOnly.Match(raw), nil
}

// PermitRules is the file: the names agent.deniedTools gives and the deny
// rules of agent.permissions and the entry.
type PermitRules struct {
	DeniedTools []string `json:"deniedTools"`
	Deny        []string `json:"deny"`
	// Restricted: the entry is held to what its tools name (slice C4;
	// restricted.go), and everything else is refused.
	Restricted *PermitRestricted `json:"restricted,omitempty"`
}

// Permit is a pod's rules as they are held on Codex.
type Permit struct {
	whole map[string]string // a kind denied whole (shell, read, write, fetch, agent): the rule that says so
	shell []permitRule      // Bash(SPEC)
	read  []permitRule      // Read(PATH) and the like
	write []permitRule      // Edit(PATH), Write(PATH) and the like
	mcp   []permitRule      // mcp__SERVER__TOOL, mcp__SERVER__*, mcp__SERVER
	rules int
	// held: a restricted entry's allowance (slice C4), held before the
	// deny rules.
	held *restrictedHold
}

type permitRule struct {
	rule string // as written
	spec string
}

var permitRuleShape = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_-]*(?:__\*)?)(?:\((.+)\))?$`)

// PermitKind is how a tool of the first harness is held on Codex: shell,
// read, write, fetch, agent, absent; "" where the seam cannot translate
// it. An MCP tool's name is its own kind.
func PermitKind(tool string) string {
	if strings.HasPrefix(tool, "mcp__") {
		return "mcp"
	}
	return seam.Permit.Rules[tool]
}

// ReadPermit reads the rules; an error names the first rule the seam
// cannot translate.
func ReadPermit(raw []byte) (*Permit, error) {
	var given PermitRules
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&given); err != nil {
		return nil, fmt.Errorf("the rules do not read: %v", err)
	}
	p := &Permit{whole: map[string]string{}}
	if given.Restricted != nil {
		h, err := readRestricted(*given.Restricted)
		if err != nil {
			return nil, err
		}
		p.held = h
		p.rules++
	}
	for _, r := range append(append([]string(nil), given.DeniedTools...), given.Deny...) {
		m := permitRuleShape.FindStringSubmatch(r)
		if m == nil {
			return nil, fmt.Errorf("the rule %q is not in a shape Codex's hook can hold", r)
		}
		tool, spec := m[1], m[2]
		kind := PermitKind(strings.TrimSuffix(tool, "__*"))
		if strings.HasSuffix(tool, "__*") && kind != "mcp" {
			kind = ""
		}
		p.rules++
		rule := permitRule{rule: r, spec: spec}
		switch {
		case kind == "":
			return nil, fmt.Errorf("the rule %q is about a tool the seam cannot translate for Codex", r)
		case kind == "mcp":
			if spec != "" {
				return nil, fmt.Errorf("the rule %q holds an MCP tool to its input, which Codex's hook cannot", r)
			}
			rule.spec = tool
			p.mcp = append(p.mcp, rule)
		case kind == "absent":
		case spec == "" || kind == "fetch" || kind == "agent":
			// A fetch held to a domain, or one kind of subagent: Codex's
			// tool cannot be held so finely, and is denied whole.
			if _, ok := p.whole[kind]; !ok {
				p.whole[kind] = r
			}
		case kind == "shell":
			p.shell = append(p.shell, rule)
		case kind == "read":
			p.read = append(p.read, rule)
		case kind == "write":
			p.write = append(p.write, rule)
		default:
			return nil, fmt.Errorf("the rule %q: the seam's kind %q is not one the hook holds", r, kind)
		}
	}
	return p, nil
}

// LoadPermit reads a pod's rules from root's file. A file that is not
// there is an error: the chart lays one in every agent's pod, empty where
// no rule holds it.
func LoadPermit(file string) (*Permit, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("the pod's rules for Codex (%s) cannot be read: %v", file, err)
	}
	return ReadPermit(raw)
}

// Empty: no rule holds the pod.
func (p *Permit) Empty() bool { return p.rules == 0 }

// Fetch says whether a rule denies fetching or searching, for which
// Codex's hosted search is switched off by root's requirements.
func (p *Permit) Fetch() bool { return p.whole["fetch"] != "" }

// Notes are what the session's record says of rules that are held less
// far on Codex than they read.
func (p *Permit) Notes() []string {
	var out []string
	if p.held != nil {
		out = append(out, "on Codex this entry is held to what its tools name by the managed hook: each command of a line, as bash and as sh read it, is one of its commands or a reading program of a short list with every path inside the directories it may read, with no word the shell works out; what an allowed command does with its arguments is held no further, as on the first harness")
	}
	if len(p.read)+len(p.write) > 0 || p.whole["read"] != "" || p.whole["write"] != "" {
		out = append(out, "on Codex, with a free shell, the deny rules on files are held on the patch tool's paths, the image viewer, and in a line of the shell on redirections and the arguments of the common reading and writing programs, as the paths are written (from the call's directory and each a cd of the line names, with ~, $HOME or $PWD at a path's beginning, also after a = as in of=PATH), and no further: not a path that begins with anything else the shell works out (another variable, a pattern), not a directory above the one a rule names, not what another program reads; a free shell reads what the pod can read")
	}
	if p.Fetch() {
		out = append(out, "on Codex the deny rules on fetching and searching switch its hosted search off and refuse its fetching tools; what the shell's programs fetch is held by the proxy alone")
	}
	if len(p.shell) > 0 || p.whole["shell"] != "" {
		out = append(out, "on Codex a deny rule on a command is held on each simple command of a line as the shell reads it, and on what a wrapper (env, timeout, xargs and the like), sh -c, a shell given a here document, eval, trap and find -exec run; a line that cannot be read, or whose command's name the shell works out, is refused, and so is a wrapper's or a shell's word before its command that the shell works out and that is not one word in double quotes (after a shell's name such a word passes only with plain words after it). Not seen, as on the first harness: a script in a file, down a pipe or in a process substitution, what a program runs itself, a shell under a name of its own, and a command the rule's words do not match (git -C DIR push under Bash(git push *))")
	}
	return out
}

// CodexTool is a row of the seam's table of the tools Codex can call
// (decision 9, condition 2).
type CodexTool struct {
	// Name is the tool's name as the model is given it.
	Name string `json:"name"`
	// Kind is how a call of it is held: shell, patch, read (a path it is
	// given), mcp-resource, agent, fetch, plain (no rule is about it);
	// refused, whatever the rules say, Why being what the model is told
	// (the reason, and what to use instead); or none, where it does not
	// run PreToolUse: Why says why that is no way round the hook. Off is
	// the requirement that switches the tool off where a rule needs it
	// off (or takes it away with one that is), as KEY = VALUE (a dotted
	// key for one in a table), which CodexSwitchedOff finds in a
	// requirements file.
	Kind string `json:"kind"`
	Off  string `json:"off,omitempty"`
	Why  string `json:"why,omitempty"`
}

// CodexTools is the table.
func CodexTools() []CodexTool { return append([]CodexTool(nil), seam.Permit.CodexTools...) }

// plainName is a tool's name with nothing but its letters and digits: the
// hook is given a nested tool's name with its namespace joined on.
func plainName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// codexToolKind is the kind of the tool a hook names: by the hook's own
// names for the shell and the patch tool, else by the table, with or
// without the namespace.
func codexToolKind(hookName string) string {
	switch hookName {
	case "Bash":
		return "shell"
	case "apply_patch", "Write", "Edit":
		return "patch"
	}
	if strings.HasPrefix(hookName, "mcp__") {
		return "mcp"
	}
	return codexToolRow(hookName).Kind
}

// codexToolRow is the table's row of the tool a hook names, one that
// runs the hook; an empty row where there is none.
func codexToolRow(hookName string) CodexTool {
	want := plainName(hookName)
	for _, t := range seam.Permit.CodexTools {
		full := plainName(t.Name)
		short := t.Name
		if i := strings.LastIndex(short, "__"); i >= 0 {
			short = short[i+2:]
		}
		if t.Kind != "none" && (want == full || want == plainName(short)) {
			return t
		}
	}
	return CodexTool{}
}

// Decide says why a call of Codex's is refused, or "" where no rule
// refuses it. tool and input are PreToolUse's tool_name and tool_input,
// dir the call's directory and home the user's.
func (p *Permit) Decide(tool string, input json.RawMessage, dir, home string) string {
	if p.Empty() {
		return ""
	}
	if p.held != nil {
		if why := p.heldDecide(tool, input, dir, home); why != "" {
			return why
		}
	}
	kind := codexToolKind(tool)
	denied := func(k string) string {
		if r := p.whole[k]; r != "" {
			return fmt.Sprintf("denied by the installation's rule %s", r)
		}
		return ""
	}
	switch kind {
	case "":
		return fmt.Sprintf("the tool %s is not in the table of Codex's tools the rules are held on (ADR 0148, decision 9): refused while the pod is under deny rules", tool)
	case "plain":
		return ""
	case "refused":
		return fmt.Sprintf("the tool %s is not used here: %s", tool, codexToolRow(tool).Why)
	case "agent", "fetch":
		return denied(kind)
	case "mcp":
		for _, r := range p.mcp {
			if mcpRuleHolds(r.spec, tool) {
				return fmt.Sprintf("denied by the installation's rule %s", r.rule)
			}
		}
		return ""
	case "mcp-resource":
		// The key as Codex reads it, exactly (Go's decoding into a struct
		// would take SERVER for it, and Codex, given no server, lists the
		// resources of them all).
		var in map[string]json.RawMessage
		_ = json.Unmarshal(input, &in)
		var named string
		_ = json.Unmarshal(in["server"], &named)
		// Codex takes the blanks off the server's name after the hook saw it.
		server := strings.TrimSpace(named)
		for _, r := range p.mcp {
			if ruleServer, ruleTool := mcpRuleParts(r.spec); ruleTool == "" {
				if server == "" || server == ruleServer || codexMCPName(server) == codexMCPName(ruleServer) {
					return fmt.Sprintf("denied by the installation's rule %s (the server's resources)", r.rule)
				}
			}
		}
		return ""
	case "read":
		if why := denied("read"); why != "" {
			return why
		}
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(input, &in); err != nil || in.Path == "" || unclearPath(in.Path) {
			if len(p.read) > 0 {
				return "the path this tool reads cannot be told, and the pod is under deny rules on reading"
			}
			return ""
		}
		return p.pathDenied(p.read, ShellWord{Text: in.Path}, []string{dir}, home)
	case "patch":
		if why := denied("write"); why != "" {
			return why
		}
		if len(p.write) == 0 {
			return ""
		}
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		paths := patchPaths(in.Command)
		if len(paths) == 0 {
			return "the patch names no file that can be told, and the pod is under deny rules on writing"
		}
		for _, f := range paths {
			if why := p.pathDenied(p.write, ShellWord{Text: f}, []string{dir}, home); why != "" {
				return why
			}
		}
		return ""
	case "shell":
		if why := denied("shell"); why != "" {
			return why
		}
		return p.shellDenied(input, dir, home)
	}
	return fmt.Sprintf("the tool %s is of a kind (%s) the hook does not hold", tool, kind)
}

// mcpRuleParts are the server and the tool a rule on an MCP tool names
// (mcp__SERVER__TOOL; the tool "" for mcp__SERVER and mcp__SERVER__*: the
// server whole).
func mcpRuleParts(spec string) (server, tool string) {
	rest := strings.TrimPrefix(spec, "mcp__")
	if i := strings.Index(rest, "__"); i >= 0 {
		server, tool = rest[:i], rest[i+2:]
	} else {
		server = rest
	}
	if tool == "*" {
		tool = ""
	}
	return server, tool
}

// codexMCPName is a server's or a tool's name as Codex puts it in the name
// the model and the hook are given: every character that is not an ASCII
// letter, a digit or _ made _ (codex-mcp's sanitize_responses_api_tool_name).
func codexMCPName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// mcpHash is the mark Codex adds to a name that collides with another or
// is too long: _ and twelve hex digits.
const mcpHash = `(?:_[0-9a-f]{12})`

// mcpRuleHolds says whether a rule on an MCP tool is about the tool the
// hook names. Codex's name is mcp__SERVER__TOOL with each part made as
// codexMCPName makes it, the _ at the server's end and at the tool's
// beginning taken off; a mark where two names collide; a tool's name cut
// short, with a mark, where the whole is over its limit; and, where its
// servers are told apart by environment, a mark before the server's name.
// A rule on one tool holds any name it could have been made into.
func mcpRuleHolds(spec, hook string) bool {
	server, tool := mcpRuleParts(spec)
	s := regexp.QuoteMeta(strings.TrimRight(codexMCPName(server), "_"))
	m := regexp.MustCompile(`^mcp__(?:[0-9a-f]{12}__)?` + s + `_*` + mcpHash + `?__(.*)$`).FindStringSubmatch(hook)
	if m == nil {
		return false
	}
	if tool == "" {
		return true
	}
	t := strings.TrimLeft(codexMCPName(tool), "_")
	if strings.TrimLeft(m[1], "_") == t {
		return true
	}
	// Cut short, with a mark: to nothing but the mark, where the server's
	// name took all the room.
	if cut := regexp.MustCompile(`^(.*)_[0-9a-f]{12}$`).FindStringSubmatch(m[1]); cut != nil {
		return strings.HasPrefix(t, strings.TrimLeft(cut[1], "_"))
	}
	return regexp.MustCompile(`^_*[0-9a-f]{12}$`).MatchString(m[1])
}

// A patch's line that names a file.
var patchFile = regexp.MustCompile(`^\*\*\* (?:Add File|Update File|Delete File|Move to): (.+)$`)

// patchPaths are the files a patch of Codex's names. Codex takes the
// blanks off each line before it reads it, any blank Unicode knows; so
// does this. None where a name is unclear (unclearPath): which file
// Codex makes of it is not told (and a caller that reads more than one
// text asks patchUnclear of each).
func patchPaths(patch string) []string {
	var out []string
	for _, line := range strings.Split(patch, "\n") {
		if m := patchFile.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			if unclearPath(m[1]) {
				return nil
			}
			out = append(out, m[1])
		}
	}
	return out
}

// patchUnclear: a patch names a file by an unclear path.
func patchUnclear(patch string) bool {
	for _, line := range strings.Split(patch, "\n") {
		if m := patchFile.FindStringSubmatch(strings.TrimSpace(line)); m != nil && unclearPath(m[1]) {
			return true
		}
	}
	return false
}

// unclearPath: a path a tool of Codex's is given that holds a control
// character, or begins with a blank. Codex takes tabs out of a relative
// path before it joins it to the directory (he<TAB>ld/x is held/x to it,
// .<TAB>./x is ../x; seen with 0.177.4's apply_patch; an absolute path
// keeps them), and keeps the blanks after a patch line's colon as part of
// the name, where a reader of the line would not.
func unclearPath(p string) bool {
	if strings.TrimLeftFunc(p, unicode.IsSpace) != p {
		return true
	}
	return strings.IndexFunc(p, unicode.IsControl) >= 0
}

// permitDirs bounds the directories a line's paths are held from (the
// call's own and those its cd's name): a line with more is refused.
const permitDirs = 4096

// shellDenied holds a shell call to the rules on commands and on files.
func (p *Permit) shellDenied(input json.RawMessage, dir, home string) string {
	var in struct {
		Command json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(input, &in); err != nil || len(in.Command) == 0 {
		return "the command of this call cannot be told, and the pod is under deny rules"
	}
	files := len(p.read)+len(p.write) > 0 || p.whole["read"] != "" || p.whole["write"] != ""
	if len(p.shell) == 0 && !files {
		return ""
	}
	var line string
	var cmds []ShellCommand
	if err := json.Unmarshal(in.Command, &line); err == nil {
		parsed, err := ParseShell(line)
		if err != nil {
			return fmt.Sprintf("the line cannot be read as the shell reads it (%v), and the pod is under deny rules that are held on each command of a line: say it more plainly", err)
		}
		cmds = parsed
	} else {
		// A command given as its words.
		var argv []string
		if err := json.Unmarshal(in.Command, &argv); err != nil || len(argv) == 0 {
			return "the command of this call cannot be told, and the pod is under deny rules"
		}
		var c ShellCommand
		for _, a := range argv {
			c.Words = append(c.Words, ShellWord{Text: a})
		}
		cmds = []ShellCommand{c}
	}
	all, err := unwrapCommands(cmds, len(p.shell) > 0, 0)
	if err != nil {
		return fmt.Sprintf("the line cannot be held to the pod's deny rules (%v): say it more plainly", err)
	}
	// Where a relative path may be from: the call's directory, and each
	// directory a cd of the line names (which command comes after which cd
	// is not worked out: a path is held from each).
	dirs := []string{dir}
	have := map[string]bool{dir: true}
	for _, c := range all {
		if !files || len(c.Words) == 0 || c.Words[0].Dynamic || (c.Words[0].Text != "cd" && c.Words[0].Text != "pushd") {
			continue
		}
		to := ShellWord{Text: "~"}
		for _, w := range c.Words[1:] {
			if !w.Dynamic && strings.HasPrefix(w.Text, "-") && w.Text != "-" {
				continue
			}
			to = plainPath(w)
			break
		}
		if to.Dynamic || to.Text == "-" {
			continue
		}
		for _, from := range dirs[:len(dirs):len(dirs)] {
			d := wholePath(to.Text, from, home)
			if have[d] {
				continue
			}
			if len(dirs) >= permitDirs {
				return "the line changes directory more often than its paths can be held to the pod's deny rules on files: say it in fewer lines, or with whole paths"
			}
			have[d] = true
			dirs = append(dirs, d)
		}
	}
	for _, c := range all {
		for _, r := range p.shell {
			if commandMatches(r.spec, c) {
				return fmt.Sprintf("denied by the installation's rule %s (the command %s)", r.rule, commandText(c, 80))
			}
		}
		if !files {
			continue
		}
		for _, rd := range c.Redirs {
			rules, whole := p.read, p.whole["read"]
			if rd.Write {
				rules, whole = p.write, p.whole["write"]
			}
			if whole != "" {
				return fmt.Sprintf("denied by the installation's rule %s (a redirection)", whole)
			}
			if why := p.pathDenied(rules, rd.Target, dirs, home); why != "" {
				return why
			}
		}
		if len(c.Words) == 0 || c.Words[0].Dynamic {
			continue
		}
		name := path.Base(c.Words[0].Text)
		if name == "apply_patch" || name == "applypatch" {
			// Codex's patch program run as a command of the line: the
			// files its patch names, in its words or its here document.
			if whole := p.whole["write"]; whole != "" {
				return fmt.Sprintf("denied by the installation's rule %s (the program %s)", whole, name)
			}
			if len(p.write) > 0 {
				texts := c.Input()
				for _, w := range c.Words[1:] {
					if w.Dynamic {
						return "the patch a line of the shell gives apply_patch cannot be told, and the pod is under deny rules on writing: use the patch tool"
					}
					texts = append(texts, w.Text)
				}
				var files []string
				for _, t := range texts {
					if patchUnclear(t) {
						return "the patch a line of the shell gives apply_patch names a file Codex reads otherwise than it is written, and the pod is under deny rules on writing"
					}
					files = append(files, patchPaths(t)...)
				}
				if len(files) == 0 {
					return "the patch a line of the shell gives apply_patch names no file that can be told, and the pod is under deny rules on writing: use the patch tool"
				}
				for _, f := range files {
					if why := p.pathDenied(p.write, ShellWord{Text: f}, dirs, home); why != "" {
						return why
					}
				}
			}
		}
		for _, k := range []struct {
			programs map[string]bool
			rules    []permitRule
			whole    string
		}{{readingPrograms, p.read, p.whole["read"]}, {writingPrograms, p.write, p.whole["write"]}} {
			if !k.programs[name] {
				continue
			}
			if k.whole != "" {
				return fmt.Sprintf("denied by the installation's rule %s (the program %s)", k.whole, name)
			}
			for _, w := range c.Words[1:] {
				// --file=PATH, of=PATH and the like: the path after the =.
				if i := strings.Index(w.Text, "="); i > 0 {
					after := ShellWord{Text: tildePath(w.Text[i+1:])}
					if j := strings.Index(w.raw, "="); w.Dynamic && j > 0 {
						after = ShellWord{Text: w.Text[i+1:], Dynamic: true, raw: w.raw[j+1:]}
					}
					if why := p.pathDenied(k.rules, after, dirs, home); why != "" {
						return why
					}
				}
				if !w.Dynamic && strings.HasPrefix(w.Text, "-") {
					continue
				}
				if why := p.pathDenied(k.rules, w, dirs, home); why != "" {
					return why
				}
			}
		}
	}
	return ""
}

// The programs whose arguments are taken for the files they read, and for
// the files they write: the common ones, not every one.
var (
	readingPrograms = words("cat head tail less more nl wc tac od xxd hexdump strings base64 cut sort uniq diff cmp file stat grep egrep fgrep rg sed awk cp source . jq yq ls tree find bat view vi vim nano tar zip gzip zcat")
	writingPrograms = words("tee touch rm mv cp mkdir rmdir ln chmod chown truncate sed install dd shred")
)

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

func commandText(c ShellCommand, limit int) string {
	var parts []string
	for _, w := range c.Words {
		if w.Dynamic {
			parts = append(parts, w.Text+"…")
		} else {
			parts = append(parts, w.Text)
		}
	}
	s := strings.Join(parts, " ")
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit]) + "…"
	}
	return s
}

// wrapperSpec is how a program that runs its words as a command takes the
// words of its own before that command.
type wrapperSpec struct {
	// short: the letters of its short flags that take a word (glued on, or
	// the next word); plain: those that take none; optional: those whose
	// word, if any, is glued on.
	short, plain, optional string
	// long: its long flags that take a word (--flag WORD; --flag=WORD is
	// one word); longPlain: those that take none, or theirs after an =.
	long, longPlain []string
	// own: the words of its own before the command (a duration, a lock's file).
	own int
	// assigns: NAME=value words stand before the command (env, sudo).
	assigns bool
	// chdir: the letter of the short flag that names the directory the
	// command runs in (--chdir is its long one).
	chdir string
	// joined: the command's words are joined and given to a shell (watch).
	joined bool
	// number: -N, a number, is a flag (nice -5).
	number bool
	// ownLike: what a word of its own must look like for the program to
	// go on (a duration, a priority), read widely; nil: anything.
	ownLike *regexp.Regexp
	// valueLike: the same for the word one of its short or long flags
	// takes; nil: anything.
	valueLike *regexp.Regexp
}

// takesWord says whether the program has a flag that takes a word.
func (s wrapperSpec) takesWord() bool { return s.short != "" || len(s.long) > 0 }

// What a number, a duration or a signal begins with or is, as the
// programs' own readers take them (blanks and a sign first, any base,
// infinity): wider than what they go on with, never narrower.
const (
	numberLike = `^[\s\v]*[+-]?([0-9]|[.,][0-9]|(?i:inf|nan))`
	signalLike = `^(?i:sig)?(?i:hup|int|quit|ill|trap|abrt|iot|bus|fpe|kill|usr[12]|segv|pipe|alrm|term|stkflt|chld|cld|cont|stop|tstp|ttin|ttou|urg|xcpu|xfsz|vtalrm|prof|winch|io|poll|pwr|sys|unused|emt|info|lost|exit|rtmin|rtmax)([+-][0-9]+)?$`
)

// The programs that run their words as a command: the hold is on the
// command they run as well. Where the command begins is read from the
// program's own flags, each of which this table knows or does not; where
// one is not known, every plain word is held as a place the command could
// begin, and a word the shell works out is refused.
var wrappers = map[string]wrapperSpec{
	"command": {plain: "pvV"}, "builtin": {}, "nohup": {}, "busybox": {},
	"setsid": {plain: "cfw", longPlain: []string{"--ctty", "--fork", "--wait"}},
	"exec":   {short: "a", plain: "cl"},
	"time": {short: "fo", plain: "apvV", long: []string{"--format", "--output"},
		longPlain: []string{"--append", "--portability", "--verbose", "--quiet"}},
	"nice": {short: "n", long: []string{"--adjustment"}, number: true},
	"timeout": {short: "sk", plain: "fpv", long: []string{"--signal", "--kill-after"},
		longPlain: []string{"--foreground", "--preserve-status", "--verbose"}, own: 1,
		ownLike: regexp.MustCompile(numberLike), valueLike: regexp.MustCompile(numberLike + "|" + signalLike)},
	"stdbuf": {short: "ioe", long: []string{"--input", "--output", "--error"}},
	"sudo": {short: "ugCDhpRrTtU", plain: "AbEeHiKklnPSsVv", chdir: "D", assigns: true,
		long: []string{"--user", "--group", "--close-from", "--chdir", "--host", "--prompt", "--chroot", "--role",
			"--command-timeout", "--type", "--other-user"},
		longPlain: []string{"--askpass", "--background", "--preserve-env", "--edit", "--set-home", "--login",
			"--remove-timestamp", "--reset-timestamp", "--list", "--non-interactive", "--preserve-groups", "--stdin",
			"--shell", "--validate", "--bell", "--no-update"}},
	"doas": {short: "uC", plain: "Lns"},
	"ionice": {short: "cnpPu", plain: "t", long: []string{"--class", "--classdata", "--pid", "--pgid", "--uid"},
		longPlain: []string{"--ignore"}},
	"xargs": {short: "InPLdsaE", plain: "0prtxo", optional: "ile",
		long: []string{"--max-args", "--max-procs", "--delimiter", "--max-chars", "--arg-file", "--process-slot-var"},
		longPlain: []string{"--null", "--no-run-if-empty", "--interactive", "--verbose", "--exit", "--open-tty",
			"--show-limits", "--max-lines", "--replace", "--eof"}},
	"env": {short: "uCa", plain: "i0v", chdir: "C", assigns: true, long: []string{"--unset", "--chdir", "--argv0"},
		longPlain: []string{"--ignore-environment", "--null", "--debug", "--block-signal", "--default-signal",
			"--ignore-signal", "--list-signal-handling"}},
	"flock": {short: "wEc", plain: "sxunoeFv", own: 1, long: []string{"--timeout", "--wait", "--conflict-exit-code", "--command"},
		longPlain: []string{"--shared", "--exclusive", "--nonblock", "--nb", "--unlock", "--close", "--no-fork", "--verbose"}},
	"chrt": {short: "TPD", plain: "ampRvbdfior", own: 1, long: []string{"--sched-runtime", "--sched-period", "--sched-deadline"},
		longPlain: []string{"--all-tasks", "--max", "--pid", "--reset-on-fork", "--verbose", "--batch", "--deadline",
			"--fifo", "--idle", "--other", "--rr"}, ownLike: regexp.MustCompile(numberLike), valueLike: regexp.MustCompile(numberLike)},
	"taskset": {plain: "acp", own: 1, longPlain: []string{"--all-tasks", "--cpu-list", "--pid"},
		ownLike: regexp.MustCompile(`^[\s\v]*(0[xX])?[0-9a-fA-F,:-]+[\s\v]*$`)},
	"setpriv": {plain: "d", long: []string{"--ruid", "--euid", "--reuid", "--rgid", "--egid", "--regid", "--groups",
		"--inh-caps", "--ambient-caps", "--bounding-set", "--securebits", "--pdeathsig", "--selinux-label",
		"--apparmor-profile", "--landlock-access", "--landlock-rule", "--seccomp-filter", "--ptracer"},
		longPlain: []string{"--dump", "--clear-groups", "--keep-groups", "--init-groups", "--no-new-privs", "--nnp", "--reset-env"}},
	"prlimit": {short: "p", optional: "cdefilmnqrRstuvxy", long: []string{"--pid"},
		longPlain: []string{"--verbose", "--raw", "--noheadings", "--core", "--data", "--nice", "--fsize", "--sigpending",
			"--memlock", "--rss", "--nofile", "--msgqueue", "--rtprio", "--stack", "--cpu", "--nproc", "--as", "--locks", "--rttime"}},
	"watch": {short: "nq", plain: "bceghprtvwx", optional: "d", joined: true, long: []string{"--interval", "--equexit"},
		longPlain: []string{"--beep", "--color", "--no-color", "--errexit", "--chgexit", "--precise", "--no-rerun",
			"--no-title", "--no-wrap", "--exec", "--differences"}},
}

// flag reads one word that begins with - as a flag of the program's:
// whether this table knows it, and whether it takes the next word. text
// is the word, or the part of it before what the shell works out (glued).
func (s wrapperSpec) flag(text string, glued bool) (known, takes bool) {
	has := func(list []string, name string) bool {
		for _, l := range list {
			if l == name {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(text, "--") {
		name, _, eq := strings.Cut(text, "=")
		switch {
		case glued && !eq:
			return false, false
		case has(s.long, name):
			return true, !eq
		case has(s.longPlain, name):
			return true, false
		}
		return false, false
	}
	cluster := text[1:]
	if s.number && !glued && cluster != "" && strings.Trim(cluster, "0123456789") == "" {
		return true, false
	}
	for j, r := range cluster {
		switch {
		case strings.ContainsRune(s.short, r):
			// It takes the rest of the cluster, or the next word where it
			// is last (glued: what the shell works out is glued on, and
			// where that comes out empty the next word is taken: the
			// caller reads the line both ways).
			return true, j == len(cluster)-1 && !glued
		case strings.ContainsRune(s.optional, r):
			return true, false
		case !strings.ContainsRune(s.plain, r):
			return false, false
		}
	}
	return cluster != "" && !glued, false
}

var (
	shellNames = words("sh bash rbash dash zsh ksh ash")
	// posixShells are those that may read a script otherwise than bash
	// ([[ a command's name, (( two brackets): /bin/sh is dash in the image.
	posixShells = words("sh dash ash")
	// bashReads are those whose string bash itself reads, or a shell that
	// reads as bash does here: any other program hands its string to the
	// system's shell.
	bashReads = words("bash rbash zsh ksh eval trap mapfile readarray")
	// shellLong are bash's long flags, which it takes with one - or two,
	// and how many words each takes.
	shellLong = map[string]int{"rcfile": 1, "init-file": 1, "norc": 0, "noprofile": 0, "login": 0, "posix": 0,
		"restricted": 0, "verbose": 0, "debugger": 0, "dump-strings": 0, "dump-po-strings": 0, "noediting": 0,
		"pretty-print": 0}
	// stdinFile names a descriptor of the shell's own as a script's file:
	// its standard input, or one a here document of the line was opened on.
	stdinFile  = regexp.MustCompile(`^/(dev|proc)(/|$)`)
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// plainWord is a word of printing ASCII characters alone.
	plainWord   = regexp.MustCompile(`^[!-~]+$`)
	commandLike = regexp.MustCompile(`^[A-Za-z0-9_./+@:-]*[A-Za-z][A-Za-z0-9_./+@:-]*$`)
)

// unwrapWork bounds the commands taken from one line, the places a
// wrapper's command could begin among them: a line over it is refused.
const unwrapWork = 200000

// unwrapper adds, to the commands of a line, the commands they run
// themselves where that is said on the line: a wrapper's (env, timeout,
// xargs and the like), a shell's -c, the here documents a shell reads as
// its script, eval's and trap's words, find's -exec.
type unwrapper struct {
	// named: the rules are on commands, so a command whose name is not
	// known is an error.
	named bool
	out   []ShellCommand
	// stdinShell: a shell on the line reads its script from standard
	// input, so the line's here documents and here strings are scripts.
	stdinShell bool
	inputs     []*shellInput
	seen       map[*shellInput]bool
	// visited: the commands taken, by their first word's place, and
	// whether as sure: a command is taken once.
	visited map[*ShellWord]bool
	work    int
	// posix: inside a script a shell that may not be bash reads; and
	// stdinPosix: such a shell reads its script from standard input.
	posix      int
	stdinPosix bool
}

// unwrapCommands is the commands of a line and those they run.
func unwrapCommands(cmds []ShellCommand, named bool, depth int) ([]ShellCommand, error) {
	u := &unwrapper{named: named, seen: map[*shellInput]bool{}, visited: map[*ShellWord]bool{}}
	for _, c := range cmds {
		if err := u.command(c, depth, true); err != nil {
			return nil, err
		}
	}
	// Which command of the line a here document feeds is not worked out
	// (a group, a pipe, a shell inside a shell): where any shell reads its
	// script from standard input, each is read as one.
	for done := 0; u.stdinShell && done < len(u.inputs); done++ {
		in := u.inputs[done]
		if in.unknown && named {
			return nil, errors.New("what a shell reads as its script from a here string cannot be told")
		}
		for _, text := range in.texts {
			if err := u.script(text, depth+1, u.stdinPosix); err != nil {
				return nil, err
			}
		}
	}
	return u.out, nil
}

func (u *unwrapper) script(text string, depth int, posix bool) error {
	if depth > shellMaxDepth {
		return errors.New("nested too deep to parse")
	}
	inner, err := ParseShell(text)
	if posix || u.posix > 0 {
		// The shell it is given to may not be bash: the commands of its
		// other reading are held as well. Where one reading does not
		// parse, the shell that reads it so still runs what stands
		// before the fault: the script cannot be told.
		u.posix++
		defer func() { u.posix-- }()
		other, perr := parseShell(text, true)
		switch {
		case perr == nil:
			inner = append(inner, other...)
		case err == nil:
			err = fmt.Errorf("a shell that is not bash would not read the script as bash does (%v)", perr)
		}
	}
	for _, c := range inner {
		if cerr := u.command(c, depth, true); cerr != nil && err == nil {
			err = cerr
		}
	}
	return err
}

// scriptWord parses a word that is a script (sh -c's, eval's, trap's). A
// word the shell works out is read where it is one double-quoted text, its
// variables standing for any word; else it cannot be told.
func (u *unwrapper) scriptWord(w ShellWord, who string, depth int, sure bool) error {
	text := w.Text
	if w.Dynamic {
		quoted, ok := doubleQuoted(w.raw)
		if !ok {
			if u.named && sure {
				return fmt.Errorf("what %s runs cannot be told", who)
			}
			return nil
		}
		text = quoted
	}
	err := u.script(text, depth+1, !bashReads[who])
	if err != nil && !sure {
		return nil
	}
	return err
}

// joined parses a command's words as the one script a shell is given of
// them (watch; sudo -s).
func (u *unwrapper) joined(cmd []ShellWord, who string, depth int, sure bool) error {
	var parts []string
	for _, w := range cmd {
		if w.Dynamic {
			if u.named && sure {
				return fmt.Errorf("what %s runs cannot be told", who)
			}
			return nil
		}
		parts = append(parts, w.Text)
	}
	if len(parts) == 0 {
		return nil
	}
	if err := u.script(strings.Join(parts, " "), depth+1, who != "eval"); err != nil && sure {
		return err
	}
	return nil
}

// doubleQuoted is the text of a word written as one double-quoted string,
// as the shell it is given to reads it: the escapes taken off, what the
// outer shell would work out left as written.
func doubleQuoted(raw string) (string, bool) {
	r := []rune(raw)
	if len(r) < 2 || r[0] != '"' || r[len(r)-1] != '"' {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(r)-1; i++ {
		switch {
		case r[i] == '"':
			return "", false
		case r[i] == '\\' && i+1 < len(r)-1:
			i++
			switch r[i] {
			case '$', '`', '"', '\\':
				b.WriteRune(r[i])
			case '\n':
			default:
				b.WriteRune('\\')
				b.WriteRune(r[i])
			}
		case r[i] == '\\':
			return "", false
		default:
			b.WriteRune(r[i])
		}
	}
	return b.String(), true
}

// oneWord says whether a word the shell works out comes out as exactly one
// word whatever its values: everything it works out stands inside double
// quotes, and none of it is the words of a list ("$@", "${x[@]}").
func oneWord(raw string) bool {
	r := []rune(raw)
	quoted := false
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '\\':
			i++
		case quoted && c == '"':
			quoted = false
		case quoted && (c == '@' || (c == '!' && i >= 2 && r[i-1] == '{' && r[i-2] == '$')):
			return false
		case quoted:
		case c == '"':
			quoted = true
		case c == '\'':
			for i++; i < len(r) && r[i] != '\''; i++ {
			}
		case strings.ContainsRune("$`*?[{(<>", c) || (c == '~' && i == 0):
			return false
		}
	}
	return !quoted
}

// command takes one command: itself, and what it runs. sure: it is a
// command of the line, or where a wrapper's command begins by the
// wrapper's own flags; not sure: a place among a wrapper's words where the
// command might begin instead, which is held and never an error.
func (u *unwrapper) command(c ShellCommand, depth int, sure bool) error {
	if depth > shellMaxDepth {
		return errors.New("nested too deep to parse")
	}
	if u.work++; u.work > unwrapWork {
		return errors.New("the line has more commands, and places one could begin, than are held: say it in fewer")
	}
	if c.input != nil && !u.seen[c.input] {
		u.seen[c.input] = true
		u.inputs = append(u.inputs, c.input)
	}
	if len(c.Words) == 0 {
		u.out = append(u.out, c)
		return nil
	}
	if was, ok := u.visited[&c.Words[0]]; ok && (was || !sure) {
		return nil
	}
	u.visited[&c.Words[0]] = sure
	u.out = append(u.out, c)
	if c.Words[0].Dynamic {
		if u.named && sure {
			return fmt.Errorf("the shell works out the name of the command %s", commandText(c, 60))
		}
		return nil
	}
	name := path.Base(c.Words[0].Text)
	rest := c.Words[1:]
	switch {
	case shellNames[name]:
		return u.shell(name, c, depth, sure)
	case name == "eval":
		if len(rest) > 0 && !rest[0].Dynamic && rest[0].Text == "--" {
			rest = rest[1:]
		}
		if len(rest) == 1 {
			return u.scriptWord(rest[0], "eval", depth, sure)
		}
		return u.joined(rest, "eval", depth, sure)
	case name == "trap":
		for _, w := range rest {
			if !w.Dynamic && strings.HasPrefix(w.Text, "-") {
				continue
			}
			return u.scriptWord(w, "trap", depth, sure)
		}
	case name == "mapfile" || name == "readarray":
		// -C STRING is run for every so many lines read.
		for i, w := range rest {
			if !w.Dynamic && w.Text == "-C" && i+1 < len(rest) {
				return u.scriptWord(rest[i+1], name, depth, sure)
			}
		}
	case name == "let":
		// Its words are arithmetic, in which bash runs a substitution
		// that stands quoted on the line.
		for _, w := range rest {
			if u.named && sure && !w.Dynamic && (strings.Contains(w.Text, "$(") || strings.Contains(w.Text, "`")) {
				return errors.New("let is given a quoted word with a substitution in it, which it would run")
			}
		}
	case name == "source" || name == ".":
		if len(rest) > 0 && !rest[0].Dynamic && stdinFile.MatchString(path.Clean(rest[0].Text)) {
			u.stdinShell = true
			u.stdinPosix = u.stdinPosix || u.posix > 0
		}
	case name == "find":
		// -exec COMMAND ; and the like: the command begins right after,
		// with find's own words after it.
		for i, w := range rest {
			if !w.Dynamic && (w.Text == "-exec" || w.Text == "-execdir" || w.Text == "-ok" || w.Text == "-okdir") && i+1 < len(rest) {
				// What find puts for {} stands for any text.
				if err := u.command(ShellCommand{Words: replacedWords(rest[i+1:], "{}", false)}, depth+1, sure); err != nil {
					return err
				}
			}
		}
	default:
		if _, ok := wrappers[name]; ok {
			return u.wrapper(name, c, depth, sure)
		}
	}
	return nil
}

// plainSlash says whether a word the shell works out holds a / that is
// written on the line, outside what it works out: such a word is no flag
// of a shell's, whatever its variables hold.
func plainSlash(raw string) bool {
	for _, re := range []*regexp.Regexp{substParens, substBraces, substTicks, substName} {
		for {
			next := re.ReplaceAllString(raw, "")
			if next == raw {
				break
			}
			raw = next
		}
	}
	return strings.Contains(raw, "/")
}

var (
	substParens = regexp.MustCompile(`\$\([^()]*\)`)
	substBraces = regexp.MustCompile(`\$\{[^{}]*\}`)
	substTicks  = regexp.MustCompile("`[^`]*`")
	substName   = regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)
)

// shell takes sh, bash and the like: -c's script; and where it reads its
// script from standard input (no script named, -s, or a descriptor of its
// own named as the file), the line's here documents. Which of its words is
// the script is read from its flags, in each way a shell could read them
// (bash takes its long flags with one dash before its first short one;
// another shell reads the same word as a cluster); beside that, every
// plain word of its own is read as a script it might be. A word the shell
// works out where the flags stand is refused, but one that is one word in
// double quotes with only plain words after it: that is read both as a
// flag and as the script's file.
func (u *unwrapper) shell(name string, c ShellCommand, depth int, sure bool) error {
	long, err := u.shellRead(name, c, depth, sure, false)
	if err != nil || !long {
		return err
	}
	_, err = u.shellRead(name, c, depth, sure, true)
	return err
}

// shellRead is one reading of a shell's words: clusters, with a word that
// is a long flag of bash's behind one dash read as a cluster of short
// ones; else as bash reads it, and long says there was such a word.
func (u *unwrapper) shellRead(name string, c ShellCommand, depth int, sure, clusters bool) (long bool, err error) {
	if u.work++; u.work > unwrapWork {
		return false, errors.New("the line has more commands, and places one could begin, than are held: say it in fewer")
	}
	rest := c.Words[1:]
	strict := u.named && sure
	sawC, stdin, quiet, unsure, short, maybe := false, false, false, false, false, false
	worked := func(w ShellWord) error {
		unsure = true
		if !strict {
			return nil
		}
		return fmt.Errorf("%s has a word the shell works out (%s…) where its flags stand: which word it runs as its script cannot be told (in double quotes, with plain words after it, it can)", name, w.Text)
	}
	i := 0
flags:
	for ; i < len(rest); i++ {
		w := rest[i]
		if w.Dynamic {
			if file := plainPath(w); file.Text != "" && file.Text[0] != '-' && file.Text[0] != '+' {
				break // a file's name
			}
			if !oneWord(w.raw) {
				if err := worked(w); err != nil {
					return long, err
				}
				continue
			}
			if !plainSlash(w.raw) {
				maybe = true
			}
			break
		}
		t := w.Text
		if t == "--" || t == "-" {
			i++
			break
		}
		if len(t) < 2 || (t[0] != '-' && t[0] != '+') {
			break
		}
		takes := 0
		// A cluster of flags: c, the script is the next operand; s, the
		// script is standard input; each o and O takes a word.
		cluster := func() {
			sawC = sawC || strings.ContainsRune(t[1:], 'c')
			stdin = stdin || strings.ContainsRune(t[1:], 's')
			takes = max(takes, strings.Count(t, "o")+strings.Count(t, "O"))
		}
		word := strings.TrimLeft(t, "-")
		n, isLong := shellLong[word]
		switch {
		case strings.HasPrefix(t, "--") && (word == "version" || word == "help") && name != "ash":
			// It says what it is and reads no script.
			quiet = true
		case strings.HasPrefix(t, "--"):
			takes = n
		case t[0] == '-' && isLong && !short && !clusters:
			// bash's long flag; a cluster to another shell, which the
			// other reading takes.
			long = true
			takes = n
		default:
			short = true
			cluster()
		}
		for ; takes > 0 && i+1 < len(rest); takes-- {
			i++
			if rest[i].Dynamic && !oneWord(rest[i].raw) {
				if err := worked(rest[i]); err != nil {
					return long, err
				}
				continue flags
			}
		}
	}
	// After the flags' end is said (-- or -), a word that may come out as
	// none leaves the script to the word after it, or to standard input.
	if i < len(rest) && i > 0 && !maybe && rest[i].Dynamic && rest[i].Text == "" && !oneWord(rest[i].raw) && !sawC {
		if err := worked(rest[i]); err != nil {
			return long, err
		}
	}
	script := -1
	if sawC && i < len(rest) {
		script = i
		if err := u.scriptWord(rest[i], name, depth, sure); err != nil {
			return long, err
		}
	}
	if maybe && !sawC {
		// One word the shell works out: the script's file, or a flag (-c,
		// -s, -e, one that takes a word). As a flag, the words after it
		// are flags too and any of them could be the script, or standard
		// input is: each is read as one.
		unsure = true
		for j, w := range rest[i+1:] {
			if w.Dynamic {
				if err := worked(w); err != nil {
					return long, err
				}
				continue
			}
			if j == 0 {
				script = i + 1
			}
			if err := u.scriptWord(w, name, depth, sure); err != nil {
				return long, err
			}
		}
	}
	// Standard input is the script: said (-s), or no script named in a
	// way the flags could be read, or a descriptor of its own named.
	// (Any file under /dev or /proc is taken for one, by what is written
	// of its name where the shell works out the rest.)
	file := i < len(rest) && stdinFile.MatchString(path.Clean(rest[i].Text))
	if !quiet && (stdin || unsure || i >= len(rest) || (!sawC && file)) {
		u.stdinShell = true
		u.stdinPosix = u.stdinPosix || posixShells[name] || u.posix > 0
	}
	for j, w := range rest {
		if j == script || w.Dynamic || w.Text == "" || w.Text[0] == '-' || w.Text[0] == '+' {
			continue
		}
		if j >= wrapperPlaces {
			break
		}
		_ = u.scriptWord(w, name, depth, false)
	}
	return long, nil
}

// wrapperPlaces bounds the words of a shell's own that are read as a
// script it might be given.
const wrapperPlaces = 32

// wrapper takes a program that runs its words as a command. Where the
// command begins is read from the program's flags and the words of its
// own, and is sure where this table knows each of them. Where it does not
// (a flag it does not know, a flag the shell works out), every plain word
// is held as a place the command could begin, and, under rules on
// commands, a word the shell works out anywhere among them is refused. A
// word before the command that the shell works out and that may come out
// as several words, or none, could carry the command itself: refused.
// Where one word the shell works out could be read two ways (a word of
// the program's own that is a flag instead; a flag's value glued on that
// comes out empty, so that the flag takes the next word), the line is
// read each way.
func (u *unwrapper) wrapper(name string, c ShellCommand, depth int, sure bool) error {
	if depth > shellMaxDepth {
		return errors.New("nested too deep to parse")
	}
	if u.work++; u.work > unwrapWork {
		return errors.New("the line has more commands, and places one could begin, than are held: say it in fewer")
	}
	rest := c.Words[1:]
	spec := wrappers[name]
	strict := u.named && sure
	// uncertain: where the command begins is not known; mismatch: a word
	// of the program's own is plainly none it goes on with.
	uncertain, mismatch := false, false
	several := func(w ShellWord) error {
		uncertain = true
		if !strict {
			return nil
		}
		return fmt.Errorf("%s has a word the shell works out (%s…) before its command, which may come out as several words or as none: put it in double quotes if it is one word", name, w.Text)
	}
	// again reads the line without some of the program's words: another
	// way the program could take them.
	again := func(drop ...int) error {
		words := append(make([]ShellWord, 0, len(c.Words)), c.Words[0])
	next:
		for j, w := range rest {
			for _, d := range drop {
				if j == d {
					continue next
				}
			}
			words = append(words, w)
		}
		return u.wrapper(name, ShellCommand{Words: words, input: c.input}, depth+1, sure)
	}
	flags, own, shellRuns := true, spec.own, spec.joined
	replace := ""
	i := 0
scan:
	for i < len(rest) {
		w := rest[i]
		if w.Dynamic && !oneWord(w.raw) {
			if err := several(w); err != nil {
				return err
			}
			i++
			continue
		}
		// NAME=value before the command (env takes any word with an = so).
		if spec.assigns && strings.Contains(w.Text, "=") && (!flags || !strings.HasPrefix(w.Text, "-")) {
			i++
			continue
		}
		switch {
		case flags && !w.Dynamic && w.Text == "--":
			flags = false
			i++
		case flags && !w.Dynamic && w.Text == "-" && name == "env":
			i++
		case flags && strings.HasPrefix(w.Text, "-") && (w.Dynamic || w.Text != "-"):
			t := w.Text
			if name == "env" {
				// -S, in a cluster or shortened, makes a command of a string.
				split := strings.HasPrefix(t, "--s")
				for _, r := range strings.TrimPrefix(t, "-") {
					if strings.HasPrefix(t, "--") {
						break
					}
					if r == 'S' {
						split = true
					}
					if strings.ContainsRune(spec.short, r) {
						break
					}
				}
				if split {
					return errors.New("env -S makes a command of a string")
				}
			}
			if name == "command" && !w.Dynamic && strings.ContainsAny(t, "vV") && !strings.HasPrefix(t, "--") {
				// It names a command and runs none.
				return nil
			}
			if name == "flock" {
				// -cSTRING, --command=STRING: a shell is given the string.
				script, has := "", false
				if n, v, eq := strings.Cut(t, "="); strings.HasPrefix(t, "--") {
					has = strings.HasPrefix(n, "--c") && (eq || w.Dynamic)
					script = v
				} else {
					for j, r := range t[1:] {
						if strings.ContainsRune(spec.short, r) {
							has = r == 'c' && (j+2 < len(t) || w.Dynamic)
							script = t[j+2:]
							break
						}
					}
				}
				switch {
				case has && w.Dynamic && strict:
					return errors.New("flock is given the string a shell runs as a word the shell works out")
				case has && !w.Dynamic:
					if err := u.scriptWord(ShellWord{Text: script}, name, depth, sure); err != nil {
						return err
					}
				}
			}
			known, takes := spec.flag(t, w.Dynamic)
			if !known {
				uncertain = true
			}
			if name == "xargs" && w.Dynamic && (strings.HasPrefix(t, "--") || strings.ContainsAny(t, "Ii")) {
				// The text it replaces is not known.
				uncertain = true
			}
			if known && w.Dynamic && !strings.HasPrefix(t, "--") && len(t) > 1 && strings.ContainsRune(spec.short, rune(t[len(t)-1])) && i+1 < len(rest) {
				// The flag's value is glued on and worked out by the
				// shell: where it comes out empty the flag takes the next
				// word. Read that way too.
				if name == "flock" && strings.HasSuffix(t, "c") {
					if err := u.scriptWord(rest[i+1], name, depth, sure); err != nil {
						return err
					}
				}
				if err := again(i, i+1); err != nil {
					return err
				}
			}
			i++
			var word *ShellWord
			if takes && i < len(rest) {
				word = &rest[i]
				i++
				if word.Dynamic && !oneWord(word.raw) {
					if err := several(*word); err != nil {
						return err
					}
				}
			}
			if w.Dynamic {
				continue
			}
			if name == "sudo" && (t == "--shell" || t == "--login" || (!strings.HasPrefix(t, "--") && strings.ContainsAny(t, "si"))) {
				shellRuns = true
			}
			if name == "flock" && word != nil && (t == "--command" || (!strings.HasPrefix(t, "--") && strings.HasSuffix(t, "c"))) {
				// flock -c 'COMMAND' FILE: a shell is given the string.
				if err := u.scriptWord(*word, name, depth, sure); err != nil {
					return err
				}
			}
			if name == "xargs" && strings.HasPrefix(t, "--replace") {
				if replace = strings.TrimPrefix(t, "--replace="); replace == t || replace == "" {
					replace = "{}"
				}
			} else if name == "xargs" && !strings.HasPrefix(t, "--") {
				// -I TEXT, -i[TEXT]: the words of the command that hold the
				// text are made of what xargs reads.
			letters:
				for j, r := range t[1:] {
					glued := t[j+2:]
					switch {
					case r == 'I' && glued != "":
						replace = glued
					case r == 'I' && word != nil && !word.Dynamic:
						replace = word.Text
					case r == 'I':
						uncertain = true
					case r == 'i' && glued != "":
						replace = glued
					case r == 'i':
						replace = "{}"
					case strings.ContainsRune(spec.plain, r):
						continue letters
					}
					break
				}
			}
			if spec.chdir != "" {
				// The directory the command runs in, as a cd of the line.
				var dir *ShellWord
				switch {
				case t == "--chdir" || t == "-"+spec.chdir:
					dir = word
				case strings.HasPrefix(t, "--chdir="):
					dir = &ShellWord{Text: strings.TrimPrefix(t, "--chdir=")}
				case strings.HasPrefix(t, "-"+spec.chdir):
					dir = &ShellWord{Text: t[2:]}
				}
				if dir != nil {
					u.out = append(u.out, ShellCommand{Words: []ShellWord{{Text: "cd"}, *dir}})
				}
			}
		case own > 0 && !w.Dynamic && spec.ownLike != nil && !spec.ownLike.MatchString(w.Text) && plainWord.MatchString(w.Text):
			// Not a word the program goes on with (no duration, no
			// priority; a word with a character that is not a plain one
			// is not judged): it runs nothing read this way. Held all the
			// same as a place a command could begin, with every plain
			// word after it.
			mismatch = true
			break scan
		case own > 0:
			// A word of the program's own: a duration, a lock's file. One
			// the shell works out could be a flag instead, alone or taking
			// the word after it: read those ways too.
			if w.Dynamic {
				if err := again(i); err != nil {
					return err
				}
				// As a flag that takes the word after it: where the
				// program has one, and that word is one it would take.
				if next := i + 1; next < len(rest) && spec.takesWord() &&
					(rest[next].Dynamic || spec.valueLike == nil || spec.valueLike.MatchString(rest[next].Text)) {
					if name == "flock" {
						// -c's word is a string a shell runs.
						_ = u.scriptWord(rest[next], name, depth, false)
					}
					if err := again(i, next); err != nil {
						return err
					}
				}
				// As --: the word after it is then the program's own
				// whatever it looks like, and the command begins after
				// that. (One word alone after flock's -c is no command
				// with words: the reading above takes it as a script.)
				if next := i + 1; flags && next+1 < len(rest) && strings.HasPrefix(rest[next].Text, "-") {
					if cmd := rest[next+1:]; name != "flock" || len(cmd) > 1 {
						if err := u.command(ShellCommand{Words: cmd, input: c.input}, depth+1, sure); err != nil {
							return err
						}
					}
				}
			}
			own--
			flags = false
			i++
			if own == 0 && i < len(rest) && !rest[i].Dynamic && rest[i].Text == "--" {
				i++
			}
		default:
			break scan
		}
	}
	if uncertain && strict && name == "xargs" {
		// Which text of the command it replaces is said by its flags.
		return errors.New("xargs is given a flag that is not known here or that the shell works out (say its flags whole), so what it puts into its command cannot be told")
	}
	if uncertain && strict {
		for _, w := range rest {
			if w.Dynamic {
				return fmt.Errorf("where the command of %s begins cannot be told (a flag of its own that is not known here, or that the shell works out), and a word the shell works out (%s…) stands among its words", name, w.Text)
			}
		}
	}
	if i < len(rest) {
		cmd := rest[i:]
		sure := sure && !mismatch
		switch {
		case name == "flock" && !cmd[0].Dynamic && (cmd[0].Text == "-c" || cmd[0].Text == "--command"):
			// flock FILE -c 'COMMAND': a shell is given the string.
			if len(cmd) > 1 {
				if err := u.scriptWord(cmd[1], name, depth, sure); err != nil {
					return err
				}
			}
		case shellRuns:
			if err := u.joined(cmd, name, depth, sure); err != nil {
				return err
			}
			if err := u.command(ShellCommand{Words: cmd, input: c.input}, depth+1, false); err != nil {
				return err
			}
		default:
			if name == "xargs" {
				cmd = replacedWords(cmd, replace, true)
			}
			if err := u.command(ShellCommand{Words: cmd, input: c.input}, depth+1, sure); err != nil {
				return err
			}
		}
	}
	if uncertain || mismatch {
		for j := range rest {
			w := rest[j]
			if j == i || w.Dynamic || strings.HasPrefix(w.Text, "-") || !commandLike.MatchString(w.Text) {
				continue
			}
			words := rest[j:]
			if name == "xargs" {
				words = replacedWords(words, replace, true)
			}
			if err := u.command(ShellCommand{Words: words, input: c.input}, depth+1, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// replacedWords are the words of the command xargs or find -exec runs, as
// it runs it: a word that holds the text it replaces is one the shell, so
// to say, works out (what the program puts there stands in it, for any
// word); with tail, what xargs reads is added as words at the end where
// nothing is replaced.
func replacedWords(cmd []ShellWord, replace string, tail bool) []ShellWord {
	out := make([]ShellWord, 0, len(cmd)+1)
	quote := strings.NewReplacer(`\`, `\\`, `$`, `\$`, "`", "\\`", `"`, `\"`)
	for _, w := range cmd {
		if i := strings.Index(w.Text, replace); replace != "" && !w.Dynamic && i >= 0 {
			// As written, a double-quoted text with a variable where the
			// text stands: a script among them is read so.
			parts := strings.Split(w.Text, replace)
			for j := range parts {
				parts[j] = quote.Replace(parts[j])
			}
			w = ShellWord{Text: w.Text[:i], Dynamic: true, raw: `"` + strings.Join(parts, "${xargs}") + `"`}
		}
		out = append(out, w)
	}
	if replace == "" && tail {
		// As many words as xargs reads, or none.
		out = append(out, ShellWord{Dynamic: true, raw: "$@"})
	}
	return out
}

// wild stands, in a command's text and in a rule's, for any text.
const wild = '\x00'

// commandMatches says whether a simple command could be one the rule's
// spec names: the spec as the first harness reads it (a * for any text;
// a trailing " *" also the command alone; a trailing ":*" a prefix),
// against the command's words, a word the shell works out standing for any
// text, and the command's name taken with and without its directory.
func commandMatches(spec string, c ShellCommand) bool {
	if len(c.Words) == 0 || c.Words[0].Dynamic {
		return false
	}
	var pats []string
	switch {
	case strings.HasSuffix(spec, ":*"):
		pats = []string{strings.TrimSuffix(spec, ":*") + "*"}
	case strings.HasSuffix(spec, " *"):
		pats = []string{strings.TrimSuffix(spec, " *"), spec}
	default:
		pats = []string{spec}
	}
	text := func(name string) []rune {
		var b strings.Builder
		b.WriteString(name)
		gap := true
		for _, w := range c.Words[1:] {
			if w.Dynamic {
				// It may come out as nothing, or as several words.
				if w.Text != "" {
					if gap {
						b.WriteByte(' ')
					}
					b.WriteString(w.Text)
				}
				b.WriteRune(wild)
				gap = false
				continue
			}
			if gap {
				b.WriteByte(' ')
			}
			b.WriteString(w.Text)
			gap = true
		}
		return []rune(b.String())
	}
	names := []string{c.Words[0].Text}
	if base := path.Base(c.Words[0].Text); base != c.Words[0].Text {
		names = append(names, base)
	}
	for _, n := range names {
		t := text(n)
		for _, pat := range pats {
			if wildMeet([]rune(strings.ReplaceAll(pat, "*", string(wild))), t) {
				return true
			}
		}
	}
	return false
}

// wildMeet says whether two texts, each with places that stand for any
// text, can be the same text.
func wildMeet(a, b []rune) bool {
	// reach[j]: a[:i] and b[:j] can be the same.
	reach := make([]bool, len(b)+1)
	next := make([]bool, len(b)+1)
	reach[0] = true
	for j := 1; j <= len(b); j++ {
		reach[j] = reach[j-1] && b[j-1] == wild
	}
	for i := 1; i <= len(a); i++ {
		next[0] = reach[0] && a[i-1] == wild
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == wild:
				next[j] = reach[j] || next[j-1] || reach[j-1]
			case b[j-1] == wild:
				next[j] = next[j-1] || reach[j] || reach[j-1]
			default:
				next[j] = reach[j-1] && a[i-1] == b[j-1]
			}
		}
		reach, next = next, reach
	}
	return reach[len(b)]
}

// The beginning of a word that is the home or the working directory as a
// variable, or a user's home: $HOME, "$HOME, ${PWD}, ~name.
var homeVar = regexp.MustCompile(`^(?:(")?\$(?:(HOME|PWD)\b|\{(HOME|PWD)\})|~([A-Za-z_][A-Za-z0-9_.-]*)|~(\+))`)

// tildePath is a plain path that begins ~+ or ~name, as bash makes it
// after the = of a word: the working directory's, that user's home's.
func tildePath(text string) string {
	m := homeVar.FindStringSubmatch(text)
	switch {
	case m == nil:
	case m[5] != "":
		return "." + text[len(m[0]):]
	case m[4] != "":
		if u, err := user.Lookup(m[4]); err == nil && u.HomeDir != "" {
			return u.HomeDir + text[len(m[0]):]
		}
	}
	return text
}

// plainPath is a word as a path where the shell works out only the home
// or the working directory at its beginning ($HOME/x, "$HOME"/x,
// "${PWD}/x", ~name/x), what follows read with its quoting taken off: the
// path, plain where the rest is, else its part before what the shell works
// out. Any other word is given back as it is.
func plainPath(w ShellWord) ShellWord {
	if !w.Dynamic {
		return w
	}
	m := homeVar.FindStringSubmatch(w.raw)
	if m == nil {
		return w
	}
	base := "~"
	switch {
	case m[2] == "PWD" || m[3] == "PWD" || m[5] != "":
		base = "."
	case m[4] != "":
		u, err := user.Lookup(m[4])
		if err != nil || u.HomeDir == "" {
			return w
		}
		base = u.HomeDir
	}
	var b strings.Builder
	r := []rune(w.raw[len(m[0]):])
	quoted, dynamic := m[1] != "", false
rest:
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '"':
			quoted = !quoted
		case c == '\\' && i+1 < len(r):
			i++
			switch {
			case r[i] == '\n':
			case quoted && !strings.ContainsRune("$`\"\\", r[i]):
				b.WriteRune('\\')
				b.WriteRune(r[i])
			default:
				b.WriteRune(r[i])
			}
		case c == '$' || c == '`':
			dynamic = true
			break rest
		case quoted:
			b.WriteRune(c)
		case c == '\'':
			for i++; i < len(r) && r[i] != '\''; i++ {
				b.WriteRune(r[i])
			}
		case strings.ContainsRune("*?[{", c):
			dynamic = true
			break rest
		default:
			b.WriteRune(c)
		}
	}
	if text := b.String(); text == "" || strings.HasPrefix(text, "/") {
		return ShellWord{Text: base + text, Dynamic: dynamic, raw: w.raw}
	}
	return w
}

// pathDenied says which rule on files a word names a file of, if any: the
// path as written and with its links followed, against the rule as written
// and with its own links followed; a file under a directory a rule names,
// and that directory itself. dirs are where a relative path may be from,
// the first the call's own, which is also where a rule's relative path
// is from. A word the shell works out is held by the part before what it
// works out, where it has one: it is refused where a rule could be about a
// file under that part.
func (p *Permit) pathDenied(rules []permitRule, w ShellWord, dirs []string, home string) string {
	w = plainPath(w)
	if len(rules) == 0 || w.Text == "" {
		return ""
	}
	if strings.HasPrefix(w.Text, "/") || strings.HasPrefix(w.Text, "~") {
		dirs = dirs[:1]
	}
	for _, dir := range dirs {
		written := wholePath(w.Text, dir, home)
		files := []string{written}
		if real := realPath(written); real != written {
			files = append(files, real)
		}
		for _, r := range rules {
			for _, pat := range rulePaths(r.spec, dirs[0], home) {
				if w.Dynamic {
					lit := pat
					if i := strings.IndexAny(lit, "*?["); i >= 0 {
						lit = lit[:i]
					}
					for _, file := range files {
						if strings.HasPrefix(lit, file) || strings.HasPrefix(file, strings.TrimSuffix(lit, "/")) {
							return fmt.Sprintf("denied by the installation's rule %s (%s, whose end the shell works out)", r.rule, w.Text)
						}
					}
					continue
				}
				re, err := pathPattern(pat)
				if err != nil {
					return fmt.Sprintf("the installation's rule %s cannot be read as a path's pattern", r.rule)
				}
				for _, file := range files {
					// The directory a rule names the files of, named whole.
					if re.MatchString(file + "/") {
						return fmt.Sprintf("denied by the installation's rule %s (%s)", r.rule, w.Text)
					}
					for f := file; ; f = path.Dir(f) {
						if re.MatchString(f) {
							return fmt.Sprintf("denied by the installation's rule %s (%s)", r.rule, w.Text)
						}
						if f == "/" || f == "." {
							break
						}
					}
				}
			}
		}
	}
	return ""
}

// wholePath is a path as written made whole: ~ the home, a relative one
// under dir, .. taken out.
func wholePath(text, dir, home string) string {
	switch {
	case text == "~":
		text = home
	case strings.HasPrefix(text, "~/"):
		text = path.Join(home, text[2:])
	case !strings.HasPrefix(text, "/"):
		text = path.Join(dir, text)
	}
	return path.Clean(text)
}

// realPath is a whole path with its links followed, as far as it exists.
func realPath(text string) string {
	rest := ""
	for at := text; ; {
		if real, err := filepath.EvalSymlinks(at); err == nil {
			return path.Join(real, rest)
		}
		if at == "/" || at == "." {
			return text
		}
		rest = path.Join(path.Base(at), rest)
		at = path.Dir(at)
	}
}

// rulePaths are the patterns a file rule's spec names, as the first
// harness reads one: //x from the root, ~/x from the home, /x and x from
// the directory the work is in (and /x from the root too: the wider
// reading, for a deny), a spec with no / in any directory.
func rulePaths(spec, dir, home string) []string {
	var pats []string
	switch {
	case strings.HasPrefix(spec, "//"):
		pats = []string{path.Clean(spec[1:])}
	case spec == "~" || strings.HasPrefix(spec, "~/"):
		pats = []string{path.Join(home, strings.TrimPrefix(spec, "~"))}
	case strings.HasPrefix(spec, "/"):
		pats = []string{path.Join(dir, spec), path.Clean(spec)}
	case !strings.Contains(strings.TrimPrefix(spec, "./"), "/"):
		return []string{"/**/" + strings.TrimPrefix(spec, "./")}
	default:
		pats = []string{path.Join(dir, spec)}
	}
	// And each with the links of its plain part followed: a rule that
	// names a path through a link is about what the link leads to.
	for _, pat := range pats[:len(pats):len(pats)] {
		head := pat
		if i := strings.IndexAny(pat, "*?["); i >= 0 {
			head = pat[:strings.LastIndex(pat[:i], "/")+1]
		}
		plain := strings.TrimSuffix(head, "/")
		if plain == "" {
			continue
		}
		if real := realPath(plain); real != plain {
			pats = append(pats, real+pat[len(plain):])
		}
	}
	return pats
}

// pathPattern is a file rule's pattern as a regular expression on a whole
// path: ** any directories, * and ? within one name.
func pathPattern(pat string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); i++ {
		switch {
		case strings.HasPrefix(pat[i:], "/**/"):
			b.WriteString("/(.*/)?")
			i += 3
		case strings.HasPrefix(pat[i:], "**"):
			b.WriteString(".*")
			i++
		case pat[i] == '*':
			b.WriteString("[^/]*")
		case pat[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(pat[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

var codexNested = regexp.MustCompile(`(?m)^declare const tools: \{ ([A-Za-z_][A-Za-z0-9_]*)\(`)

// CodexAllToolsMark begins a line of a script's output that names every
// tool a script of code mode's exec may call (its ALL_TOOLS), and
// CodexAllToolsScript is the script that says it: exec's description
// leaves out those Codex defers, saying only that there are some.
const (
	CodexAllToolsMark   = "code-mode-tools:"
	CodexAllToolsScript = `text("` + CodexAllToolsMark + ` " + ALL_TOOLS.map((t) => t.name).join(" ") + " ;")`
)

var codexAllTools = regexp.MustCompile(regexp.QuoteMeta(CodexAllToolsMark) + `([A-Za-z0-9_$ ]*) ;`)

// codexOffer is a tool, or a namespace of tools, as a request offers it.
type codexOffer struct {
	Type        string       `json:"type"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Tools       []codexOffer `json:"tools"`
}

// CodexOffered are the tools a request of Codex's offers the model, by
// name (decision 9, condition 2): those of its tools array and, for the
// models Codex sends them so, of its input's additional_tools items (one
// with no name by its type, as the hosted search; one of a namespace as
// NAMESPACE__TOOL, but for the namespace functions, which is no part of
// a name), those code mode's exec declares in its description, which a
// script of it may call, and those a script said it may call
// (CodexAllToolsScript's output, among the input's items).
func CodexOffered(request []byte) ([]string, error) {
	var req struct {
		Tools []codexOffer      `json:"tools"`
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("the request does not read: %v", err)
	}
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	var offer func(ts []codexOffer, prefix string)
	offer = func(ts []codexOffer, prefix string) {
		for _, t := range ts {
			switch {
			case t.Type == "namespace" && len(t.Tools) == 0:
				// One that holds nothing that reads is not passed over.
				add(prefix + t.Name)
			case t.Type == "namespace" && t.Name == "functions":
				offer(t.Tools, prefix)
			case t.Type == "namespace":
				offer(t.Tools, prefix+t.Name+"__")
			case t.Name == "":
				add(prefix + t.Type)
			default:
				add(prefix + t.Name)
			}
			if t.Name == "exec" {
				for _, m := range codexNested.FindAllStringSubmatch(t.Description, -1) {
					add(m[1])
				}
			}
		}
	}
	offer(req.Tools, "")
	for _, raw := range req.Input {
		var item struct {
			Type   string          `json:"type"`
			Tools  []codexOffer    `json:"tools"`
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(raw, &item) != nil {
			// An item in another shape offers no tool, unless it says so.
			if bytes.Contains(raw, []byte(`"additional_tools"`)) {
				return nil, errors.New("the request's additional_tools do not read")
			}
			continue
		}
		switch item.Type {
		case "additional_tools":
			offer(item.Tools, "")
		case "custom_tool_call_output":
			for _, m := range codexAllTools.FindAllSubmatch(item.Output, -1) {
				for _, name := range strings.Fields(string(m[1])) {
					add(name)
				}
			}
		}
	}
	return out, nil
}

// CodexModelsRecord is the pinned release's model list (`codex debug
// models --bundled`) as the stand-in's record keeps it: the models it
// lists, by name, one a line, each entry whole but for its texts (what the
// model is told, its description and what Codex shows a person), so that a
// key a later release adds is in it.
func CodexModelsRecord(list []byte) ([]byte, error) {
	var given struct {
		Models []map[string]any `json:"models"`
	}
	dec := json.NewDecoder(bytes.NewReader(list))
	dec.UseNumber()
	if err := dec.Decode(&given); err != nil {
		return nil, fmt.Errorf("the model list does not read: %v", err)
	}
	var lines []string
	for _, m := range given.Models {
		if m["visibility"] != "list" {
			continue
		}
		for _, k := range []string{"base_instructions", "model_messages", "description"} {
			delete(m, k)
		}
		for _, k := range []string{"upgrade", "availability_nux"} {
			if _, ok := m[k]; ok {
				m[k] = nil
			}
		}
		line, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		lines = append(lines, string(line))
	}
	if len(lines) == 0 {
		return nil, errors.New("the model list lists no model")
	}
	sort.Slice(lines, func(i, j int) bool { return codexSlug(lines[i]) < codexSlug(lines[j]) })
	return []byte("[\n" + strings.Join(lines, ",\n") + "\n]\n"), nil
}

func codexSlug(entry string) string {
	var m struct{ Slug string }
	_ = json.Unmarshal([]byte(entry), &m)
	return m.Slug
}

// CodexSwitchedOff are the tools of the seam's table that requirements
// (the text of a requirements.toml, root's) switch off: those whose Off
// the file sets, key and value. The tools the pinned release offers vary
// by it (decision 9, condition 2): an entry under a deny rule is given
// requirements that take some away, which a home or a command line that
// asks the same does not (seen), so a check that asks the release for its
// tools takes off what the requirements it runs under switch off. It
// reads each line KEY = VALUE as a key of the table [NAME] above it, the
// value with its whitespace and its comment taken out; a key under an
// array of tables ([[NAME]]) is none of them.
func CodexSwitchedOff(requirements []byte) []string {
	set := map[string]bool{}
	table := ""
	for _, line := range strings.Split(string(requirements), "\n") {
		line = strings.TrimSpace(tomlValue(line))
		if strings.HasPrefix(line, "[[") {
			// An array of tables: no key under it is one of the table's.
			table = "[["
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			table = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if key, value, ok := tomlKeyValue(line); ok {
			if table != "" {
				key = table + "." + key
			}
			set[key+"="+value] = true
		}
	}
	var out []string
	for _, t := range seam.Permit.CodexTools {
		if key, value, ok := tomlKeyValue(t.Off); ok && set[key+"="+value] {
			out = append(out, t.Name)
		}
	}
	sort.Strings(out)
	return out
}

var tomlKey = regexp.MustCompile(`^([A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*)\s*=(.*)$`)

// tomlKeyValue is a line KEY = VALUE, the value with no whitespace.
func tomlKeyValue(line string) (key, value string, ok bool) {
	m := tomlKey.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", "", false
	}
	value = strings.Join(strings.Fields(m[2]), "")
	return m[1], value, value != ""
}

// tomlValue is a line with its comment taken out: from a # outside a
// quoted string.
func tomlValue(line string) string {
	var quote rune
	escaped := false
	for i, r := range line {
		switch {
		case escaped:
			escaped = false
		case quote == '"' && r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			return line[:i]
		}
	}
	return line
}

// CodexUnnamed are the tools among those offered that the seam's table
// does not name; an MCP server's tools are the entry's, held by name.
func CodexUnnamed(offered []string) []string {
	named := map[string]bool{}
	for _, t := range seam.Permit.CodexTools {
		named[t.Name] = true
	}
	var out []string
	for _, name := range offered {
		if !named[name] && !strings.HasPrefix(name, "mcp__") {
			out = append(out, name)
		}
	}
	return out
}
