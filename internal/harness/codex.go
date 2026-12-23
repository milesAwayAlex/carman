package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Codex's configuration, written at each start for a start on Codex from
// the same entry the first harness's settings are written from (ADR 0148,
// decision 5, slice B1). What does not change with the entry is the
// image's, laid in /etc/codex (deploy/agent/codex-managed-config.toml,
// codex-hooks.json): the hooks, run there with no trust asked, and the
// harness's own memory, analytics, update check and plugins off, above
// what a home or a command line says. What is written here, in the
// start's CODEX_HOME:
//
//   - config.toml: the model and effort where given (a start may give them
//     on its command line instead), a repository's CLAUDE.md read through
//     Codex's fallback file names, and the entry's MCP servers from the
//     same JSON the first harness is given (/etc/agent/mcp/mcp.json);
//   - auth.json: the image's placeholder sign-in, which names no account
//     (the egress proxy puts the real one on: decision 2);
//   - AGENTS.md: a link to the home's own instruction file
//     (~/.claude/CLAUDE.md) where there is one, given beside a
//     repository's; never over a file of the home's own;
//   - of the entry's plugins as the first harness installed them, their
//     skills linked into skills/ and their MCP servers in config.toml
//     (decision 10, slice C5: plugins.go).
//
// CODEX_HOME is the platform's directory for Codex (~/.codex unless a
// start names another): config.toml is written whole each time, and what
// a person wrote in it is not kept.

// CodexHome is what a start on Codex is given in its CODEX_HOME.
type CodexHome struct {
	// Dir is CODEX_HOME.
	Dir string
	// Model and Effort, where the start gives them here; empty for none.
	Model, Effort string
	// MCP is the JSON of the entry's MCP servers, as the first harness
	// takes it ({"mcpServers": {NAME: {...}}}); nil for none.
	MCP []byte
	// Placeholder is the image's sign-in that names no account.
	Placeholder string
	// Instructions is the home's own instruction file (~/.claude/CLAUDE.md).
	Instructions string
	// Plugins are the entry's plugins as it names them (PLUGIN@MARKETPLACE),
	// and PluginsDir where the first harness installed them
	// (~/.claude/plugins): their skills and MCP servers are given.
	Plugins    []string
	PluginsDir string
	// Restricted says the entry is held to what its tools name, whose hook
	// lets it read the installation's skills alone: Codex's bundled ones
	// and the plugins' are then not listed to it, the plugins' said.
	Restricted bool
}

// CodexWritten says what Write did, for the start's log.
type CodexWritten struct {
	// Servers are the MCP servers written, by name.
	Servers []string
	// Skipped are the MCP servers not written, each with why.
	Skipped []string
	// Instructions says whether AGENTS.md links to the home's own.
	Instructions bool
	// PluginSkills are the plugins' skills linked, by the link's name
	// (PLUGIN:SKILL); PluginServers the plugins' MCP servers written (among
	// Servers).
	PluginSkills, PluginServers []string
	// NotCarried are the plugins whose parts a start on Codex goes without
	// (hooks, commands, agents, output styles, LSP servers), each with them.
	NotCarried []PluginParts
	// PluginSkipped are what of the plugins was not given, each with why.
	PluginSkipped []string
}

// PluginParts names a plugin and kinds of its parts.
type PluginParts struct {
	Plugin string
	Parts  []string
}

// mcpServer is one server as the first harness takes it.
type mcpServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// A server's name as Codex takes it in a table's key and a tool's name.
var codexServerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// codexServers turns the first harness's MCP JSON into Codex's
// [mcp_servers] tables: a server over HTTP (streamable) by its url and
// headers, one over standard input by its command, arguments and
// environment. A server Codex cannot take (another transport, a name it
// cannot key, no url or command) is skipped and said, never half written.
func codexServers(raw []byte) (toml string, written, skipped []string, err error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", nil, nil, nil
	}
	var doc struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", nil, nil, fmt.Errorf("the MCP servers' JSON does not read: %v", err)
	}
	names := make([]string, 0, len(doc.Servers))
	for n := range doc.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		table, why := codexServer(name, doc.Servers[name])
		if why != "" {
			skipped = append(skipped, name+": "+why)
			continue
		}
		b.WriteString(table)
		written = append(written, name)
	}
	return b.String(), written, skipped, nil
}

// codexServer is one server's table, or why Codex cannot take it.
func codexServer(name string, raw json.RawMessage) (table, why string) {
	var s mcpServer
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Sprintf("does not read (%v)", err)
	}
	if !codexServerName.MatchString(name) {
		return "", "Codex takes a server's name of letters, digits, _ and - only"
	}
	kind := s.Type
	if kind == "" {
		kind = map[bool]string{true: "stdio", false: "http"}[s.Command != ""]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n[mcp_servers.%s]\n", name)
	switch kind {
	case "http":
		if s.URL == "" {
			return "", "a server over HTTP with no url"
		}
		fmt.Fprintf(&b, "url = %s\n", tomlString(s.URL))
		if len(s.Headers) > 0 {
			fmt.Fprintf(&b, "http_headers = %s\n", tomlTable(s.Headers))
		}
	case "stdio":
		if s.Command == "" {
			return "", "a server over standard input with no command"
		}
		fmt.Fprintf(&b, "command = %s\n", tomlString(s.Command))
		if len(s.Args) > 0 {
			fmt.Fprintf(&b, "args = %s\n", tomlArray(s.Args))
		}
		if len(s.Env) > 0 {
			fmt.Fprintf(&b, "env = %s\n", tomlTable(s.Env))
		}
	default:
		return "", fmt.Sprintf("Codex has no transport %q (it takes http and stdio)", kind)
	}
	return b.String(), ""
}

// tomlString is a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlArray(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = tomlString(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// tomlTable is an inline table, its keys quoted and sorted.
func tomlTable(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = tomlString(k) + " = " + tomlString(m[k])
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// Codex 0.177.4 (core/src/agents_md.rs) shares this across project files.
// The home's AGENTS.md is added separately (agents_md_manager.rs). 128 KiB
// leaves over 56 KiB beyond this repository's 72 KiB for growth and files
// nearer the working directory, while still bounding the initial prompt.
const codexProjectBytes = 128 * 1024

// CodexProjectWarning says what a start in dir would lose with our
// config.toml. Follow the pinned release's discovery order, including
// worktrees (.git is a file) and starts outside a repository (dir alone).
// Only fixed file names and byte counts go on the session's record.
func CodexProjectWarning(dir string) string {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var dirs []string
	for d := dir; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			break
		}
		if filepath.Dir(d) == d {
			dirs = dirs[:1]
			break
		}
	}
	remaining := int64(codexProjectBytes)
	for i := len(dirs) - 1; i >= 0; i-- {
		for _, name := range []string{"AGENTS.override.md", "AGENTS.md", "CLAUDE.md"} {
			path := filepath.Join(dirs[i], name)
			info, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			unreadable := "project instructions Codex could not read (" + name + ")"
			if err != nil {
				return unreadable
			}
			if !info.Mode().IsRegular() {
				continue
			}
			f, err := os.Open(path)
			if err != nil {
				return unreadable
			}
			b, err := io.ReadAll(io.LimitReader(f, remaining+1))
			f.Close()
			if err != nil {
				return unreadable
			}
			if int64(len(b)) > remaining {
				return fmt.Sprintf("project instructions beyond Codex's %d-byte limit (%d of %d bytes fit from %s)", codexProjectBytes, remaining, info.Size(), name)
			}
			// A blank file wins its directory but consumes no budget.
			if len(bytes.TrimSpace(b)) > 0 {
				remaining -= int64(len(b))
			}
			break
		}
	}
	return ""
}

// ConfigTOML is the start's config.toml.
func (h CodexHome) ConfigTOML() (string, CodexWritten, error) {
	plugins, said, _ := CodexPlugins(h.PluginsDir, h.Plugins)
	config, w, err := h.configTOML(plugins)
	w.PluginSkipped = append(said, w.PluginSkipped...)
	return config, w, err
}

// notGiven adds parts of a plugin a start on Codex goes without, after
// those it has said of the plugin.
func (w *CodexWritten) notGiven(plugin string, parts ...string) {
	if len(parts) == 0 {
		return
	}
	for i := range w.NotCarried {
		if w.NotCarried[i].Plugin == plugin {
			w.NotCarried[i].Parts = append(w.NotCarried[i].Parts, parts...)
			return
		}
	}
	w.NotCarried = append(w.NotCarried, PluginParts{Plugin: plugin, Parts: parts})
}

func (h CodexHome) configTOML(plugins []CodexPlugin) (string, CodexWritten, error) {
	var w CodexWritten
	if h.Effort != "" && !Codex.TakesEffort(h.Effort) {
		return "", w, fmt.Errorf("effort %q is not one Codex takes: %s", h.Effort, strings.Join(Efforts[Codex], ", "))
	}
	var b strings.Builder
	b.WriteString("# Written by the platform at each start on Codex (ADR 0148, decision 5);\n" +
		"# what is written here by hand is not kept. The image's settings are in\n" +
		"# /etc/codex, above these.\n")
	if h.Model != "" {
		fmt.Fprintf(&b, "model = %s\n", tomlString(h.Model))
	}
	if h.Effort != "" {
		fmt.Fprintf(&b, "model_reasoning_effort = %s\n", tomlString(h.Effort))
	}
	// A repository's instructions for the first harness, read where it has
	// no AGENTS.md of its own.
	b.WriteString("project_doc_fallback_filenames = [\"CLAUDE.md\"]\n")
	fmt.Fprintf(&b, "project_doc_max_bytes = %d\n", codexProjectBytes)
	if h.Restricted {
		b.WriteString("\n[skills.bundled]\nenabled = false\n")
	}
	servers, written, skipped, err := codexServers(h.MCP)
	if err != nil {
		return "", w, err
	}
	b.WriteString(servers)
	w.Servers, w.Skipped = written, skipped
	// The plugins' servers after the entry's own, whose names win.
	taken := map[string]bool{}
	for _, n := range written {
		taken[n] = true
	}
	for _, s := range skipped {
		n, _, _ := strings.Cut(s, ":")
		taken[n] = true
	}
	raw, clash, of, clashed := pluginServersJSON(plugins, taken)
	pservers, pwritten, pskipped, err := codexServers(raw)
	if err != nil {
		return "", w, err
	}
	b.WriteString(pservers)
	w.Servers = append(w.Servers, pwritten...)
	w.PluginServers = pwritten
	for _, p := range plugins {
		w.notGiven(p.Name, p.NotCarried...)
		w.notGiven(p.Name, p.NotGiven...)
		w.notGiven(p.Name, clashed[p.Name]...)
		for _, s := range p.Skipped {
			w.PluginSkipped = append(w.PluginSkipped, p.Name+": "+s)
		}
	}
	for _, s := range clash {
		w.PluginSkipped = append(w.PluginSkipped, "the MCP server "+s)
	}
	for _, s := range pskipped {
		// A server Codex cannot take (its transport): NAME: WHY.
		w.PluginSkipped = append(w.PluginSkipped, "the MCP server "+s)
		name, _, _ := strings.Cut(s, ":")
		w.notGiven(of[name], "MCP server "+name)
	}
	return b.String(), w, nil
}

// Write lays the start's files in CODEX_HOME, each whole or not at all.
func (h CodexHome) Write() (CodexWritten, error) {
	if h.Dir == "" {
		return CodexWritten{}, errors.New("no CODEX_HOME")
	}
	plugins, said, read := CodexPlugins(h.PluginsDir, h.Plugins)
	if h.Restricted {
		for i := range plugins {
			for _, name := range slices.Sorted(maps.Keys(plugins[i].Skills)) {
				plugins[i].NotGiven = append(plugins[i].NotGiven, "skill "+name)
			}
			plugins[i].Skills = nil
		}
	}
	config, w, err := h.configTOML(plugins)
	w.PluginSkipped = append(said, w.PluginSkipped...)
	if err != nil {
		return w, err
	}
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		return w, err
	}
	if err := writeWhole(filepath.Join(h.Dir, "config.toml"), []byte(config), 0o600); err != nil {
		return w, err
	}
	if h.Placeholder != "" {
		held, err := os.ReadFile(h.Placeholder)
		if err != nil {
			return w, fmt.Errorf("the placeholder sign-in: %v", err)
		}
		if have, err := os.ReadFile(filepath.Join(h.Dir, "auth.json")); err != nil || !bytes.Equal(have, held) {
			if err := writeWhole(filepath.Join(h.Dir, "auth.json"), held, 0o600); err != nil {
				return w, err
			}
		}
	}
	w.Instructions, err = h.linkInstructions()
	if err != nil {
		return w, err
	}
	// The plugins' skills; with no plugins directory named, or a record of
	// them that does not read, links there are left as they are.
	if h.PluginsDir != "" && read {
		linked, skipped, notLinked, err := linkPluginSkills(filepath.Join(h.Dir, "skills"), h.PluginsDir, plugins)
		w.PluginSkills = linked
		for _, s := range skipped {
			w.PluginSkipped = append(w.PluginSkipped, "the skill "+s)
		}
		for _, p := range plugins {
			w.notGiven(p.Name, notLinked[p.Name]...)
		}
		if err != nil {
			return w, fmt.Errorf("the plugins' skills: %v", err)
		}
	}
	return w, nil
}

// linkInstructions makes AGENTS.md in CODEX_HOME a link to the home's own
// instruction file, where it has one; a link of ours to a file that is
// gone is taken away; a file of the home's own there is left. With no
// instruction file named (no HOME), any link there is left as it is: it
// cannot be told for ours.
func (h CodexHome) linkInstructions() (bool, error) {
	at := filepath.Join(h.Dir, "AGENTS.md")
	fi, err := os.Lstat(at)
	switch {
	case err == nil && fi.Mode()&fs.ModeSymlink == 0:
		return false, nil // the home's own
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	// Ours is a link to the home's instructions; a link of the home's own
	// to anything else is left as a file of its own is.
	ours := false
	if err == nil {
		target, _ := os.Readlink(at)
		if target != h.Instructions || h.Instructions == "" {
			return false, nil
		}
		ours = true
	}
	has := false
	if h.Instructions != "" {
		if st, err := os.Stat(h.Instructions); err == nil && st.Mode().IsRegular() {
			has = true
		}
	}
	if !has {
		if ours {
			return false, os.Remove(at)
		}
		return false, nil
	}
	if ours {
		return true, nil
	}
	tmp := at + ".agent." + strconv.Itoa(os.Getpid())
	_ = os.Remove(tmp)
	if err := os.Symlink(h.Instructions, tmp); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, at)
}

func writeWhole(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".agent." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
