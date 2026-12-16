package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// An entry's plugins on Codex (ADR 0148, decision 10, slice C5). A plugin
// is in the first harness's format and installed by it (agent_setup:
// `claude plugin install`, which records each in the plugins' directory's
// installed_plugins.json). For a start on Codex the parts that have a
// place in Codex are laid out from the plugin as installed:
//
//   - its skills (skills/NAME/SKILL.md, and the paths its manifest's
//     "skills" names), each linked into CODEX_HOME/skills as
//     PLUGIN:NAME; Codex names a skill linked so by the plugin's manifest
//     it finds beside it, PLUGIN:SKILL, as the first harness does;
//   - its MCP servers (.mcp.json, and its manifest's "mcpServers": a
//     file, files or the servers themselves), into config.toml as
//     plugin_PLUGIN_SERVER, the name whose tools the first harness calls
//     mcp__plugin_PLUGIN_SERVER__TOOL, so that a tool has one name on
//     either harness; ${CLAUDE_PLUGIN_ROOT} is the plugin's directory.
//
// Its hooks, commands, agents, output styles and LSP servers are not
// carried: each plugin that has any is said with them (CodexPlugin.
// NotCarried), and the session's record names them as it names a plugin
// that could not be installed. Codex's own plugins stay off (the image's
// managed configuration) and closed at the proxy (ADR 0147).

// CodexPlugin is what a start on Codex is given of one plugin.
type CodexPlugin struct {
	// Name is the plugin as the entry names it (PLUGIN@MARKETPLACE).
	Name string
	// Root is the plugin's directory as installed.
	Root string
	// Skills are the plugin's skills: the link's name in CODEX_HOME/skills
	// (PLUGIN:NAME) to the skill's directory.
	Skills map[string]string
	// Servers are its MCP servers, as the first harness takes them, by
	// the name Codex is given (plugin_PLUGIN_SERVER), the plugin's
	// directory put in for ${CLAUDE_PLUGIN_ROOT}.
	Servers map[string]json.RawMessage
	// NotCarried are the kinds of part it has that Codex is not given.
	NotCarried []string
	// Skipped are what of it could not be read, each with why.
	Skipped []string
}

// pluginManifest is what is read of a plugin's .claude-plugin/plugin.json.
type pluginManifest struct {
	Name         string          `json:"name"`
	Skills       json.RawMessage `json:"skills"`
	MCPServers   json.RawMessage `json:"mcpServers"`
	Hooks        json.RawMessage `json:"hooks"`
	Commands     json.RawMessage `json:"commands"`
	Agents       json.RawMessage `json:"agents"`
	OutputStyles json.RawMessage `json:"outputStyles"`
	LSPServers   json.RawMessage `json:"lspServers"`
}

// installedPlugins is the first harness's record of what it installed.
type installedPlugins struct {
	Plugins map[string][]struct {
		Scope       string `json:"scope"`
		InstallPath string `json:"installPath"`
	} `json:"plugins"`
}

// CodexPlugins reads, of the plugins named (as an entry names them), those
// the first harness installed under pluginsDir (~/.claude/plugins), and
// what each gives a start on Codex. A plugin named that is not installed is
// left out: set-up has said it could not be installed. Said apart (said)
// are plugins it cannot read at all.
func CodexPlugins(pluginsDir string, names []string) (plugins []CodexPlugin, said []string) {
	if len(names) == 0 || pluginsDir == "" {
		return nil, nil
	}
	var rec installedPlugins
	raw, err := os.ReadFile(filepath.Join(pluginsDir, "installed_plugins.json"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			said = append(said, fmt.Sprintf("the record of installed plugins does not read (%v)", err))
		}
		return nil, said
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, append(said, fmt.Sprintf("the record of installed plugins does not read (%v)", err))
	}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		installs := rec.Plugins[name]
		if len(installs) == 0 {
			continue
		}
		root := installs[0].InstallPath
		for _, in := range installs {
			if in.Scope == "user" {
				root = in.InstallPath
				break
			}
		}
		if st, err := os.Stat(root); err != nil || !st.IsDir() || !filepath.IsAbs(root) {
			said = append(said, fmt.Sprintf("%s: its directory as installed (%s) is not there", name, root))
			continue
		}
		plugins = append(plugins, readPlugin(name, root))
	}
	return plugins, said
}

// readPlugin reads one installed plugin's parts.
func readPlugin(name, root string) CodexPlugin {
	p := CodexPlugin{Name: name, Root: root, Skills: map[string]string{}, Servers: map[string]json.RawMessage{}}
	var m pluginManifest
	if raw, err := os.ReadFile(filepath.Join(root, ".claude-plugin", "plugin.json")); err == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			p.Skipped = append(p.Skipped, fmt.Sprintf("its manifest does not read (%v)", err))
		}
	}
	short := m.Name
	if short == "" {
		short, _, _ = strings.Cut(name, "@")
	}
	// Skills: the default directory, then the paths the manifest adds.
	dirs := []string{"skills"}
	paths, err := pathsOf(m.Skills)
	if err != nil {
		p.Skipped = append(p.Skipped, "its manifest's skills: "+err.Error())
	}
	dirs = append(dirs, paths...)
	for _, d := range dirs {
		at, ok := inside(root, d)
		if !ok {
			p.Skipped = append(p.Skipped, fmt.Sprintf("the skills at %s, outside the plugin", d))
			continue
		}
		for _, skill := range skillsAt(at) {
			p.Skills[short+":"+filepath.Base(skill)] = skill
		}
	}
	// MCP servers: .mcp.json, then the manifest's, its names winning.
	servers := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(filepath.Join(root, ".mcp.json")); err == nil {
		if err := addServers(servers, raw); err != nil {
			p.Skipped = append(p.Skipped, ".mcp.json: "+err.Error())
		}
	}
	if len(m.MCPServers) > 0 && string(m.MCPServers) != "null" {
		var inline map[string]json.RawMessage
		if json.Unmarshal(m.MCPServers, &inline) == nil {
			if err := addServers(servers, m.MCPServers); err != nil {
				p.Skipped = append(p.Skipped, "its manifest's mcpServers: "+err.Error())
			}
		} else if files, err := pathsOf(m.MCPServers); err != nil {
			p.Skipped = append(p.Skipped, "its manifest's mcpServers: "+err.Error())
		} else {
			for _, f := range files {
				at, ok := inside(root, f)
				raw, err := os.ReadFile(at)
				if !ok || err != nil {
					p.Skipped = append(p.Skipped, fmt.Sprintf("the MCP servers' file %s, not read", f))
					continue
				}
				if err := addServers(servers, raw); err != nil {
					p.Skipped = append(p.Skipped, f+": "+err.Error())
				}
			}
		}
	}
	for server, raw := range servers {
		cfg, err := withPluginRoot(raw, root)
		if err != nil {
			p.Skipped = append(p.Skipped, fmt.Sprintf("the MCP server %s does not read (%v)", server, err))
			continue
		}
		p.Servers[codexPluginServer(short, server)] = cfg
	}
	// What is not carried (decision 10).
	has := func(manifest json.RawMessage, paths ...string) bool {
		if len(manifest) > 0 && string(manifest) != "null" {
			return true
		}
		for _, rel := range paths {
			if entries, err := os.ReadDir(filepath.Join(root, rel)); err == nil {
				if len(entries) > 0 {
					return true
				}
			} else if st, err := os.Stat(filepath.Join(root, rel)); err == nil && !st.IsDir() {
				return true
			}
		}
		return false
	}
	for _, part := range []struct {
		kind     string
		manifest json.RawMessage
		paths    []string
	}{
		{"hooks", m.Hooks, []string{"hooks/hooks.json"}},
		{"commands", m.Commands, []string{"commands"}},
		{"agents", m.Agents, []string{"agents"}},
		{"output styles", m.OutputStyles, []string{"output-styles"}},
		{"LSP servers", m.LSPServers, []string{".lsp.json"}},
	} {
		if has(part.manifest, part.paths...) {
			p.NotCarried = append(p.NotCarried, part.kind)
		}
	}
	sort.Strings(p.Skipped)
	return p
}

// pathsOf is a manifest's path or paths: a string or a list of them.
func pathsOf(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, errors.New("neither a path nor a list of paths")
	}
	return many, nil
}

// inside is rel under root, and whether it stays there.
func inside(root, rel string) (string, bool) {
	at := filepath.Join(root, rel)
	r, err := filepath.Rel(root, at)
	return at, err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// skillsAt are the skills at a directory: itself where it holds SKILL.md,
// else each directory in it that does.
func skillsAt(dir string) []string {
	if st, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil && st.Mode().IsRegular() {
		return []string{dir}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		at := filepath.Join(dir, e.Name())
		if st, err := os.Stat(filepath.Join(at, "SKILL.md")); err == nil && st.Mode().IsRegular() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, at)
		}
	}
	return out
}

// addServers adds a document's servers: {"mcpServers": {...}}, or the
// servers themselves.
func addServers(into map[string]json.RawMessage, raw []byte) error {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("does not read (%v)", err)
	}
	if inner, ok := doc["mcpServers"]; ok {
		doc = nil
		if err := json.Unmarshal(inner, &doc); err != nil {
			return fmt.Errorf("its mcpServers does not read (%v)", err)
		}
	}
	for k, v := range doc {
		into[k] = v
	}
	return nil
}

// withPluginRoot is a server's JSON with ${CLAUDE_PLUGIN_ROOT} put in
// every string, and, for a server over standard input, the variable in its
// environment, as the first harness starts it.
func withPluginRoot(raw json.RawMessage, root string) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	var put func(any) any
	put = func(x any) any {
		switch t := x.(type) {
		case string:
			return strings.ReplaceAll(t, "${CLAUDE_PLUGIN_ROOT}", root)
		case []any:
			for i := range t {
				t[i] = put(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = put(t[k])
			}
		}
		return x
	}
	v = put(v)
	if m, ok := v.(map[string]any); ok {
		if cmd, _ := m["command"].(string); cmd != "" {
			env, _ := m["env"].(map[string]any)
			if env == nil {
				env = map[string]any{}
			}
			if _, set := env["CLAUDE_PLUGIN_ROOT"]; !set {
				env["CLAUDE_PLUGIN_ROOT"] = root
			}
			m["env"] = env
		}
	}
	return json.Marshal(v)
}

// notServerName is what Codex does not take in a server's name.
var notServerName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// codexPluginServer is the name Codex is given for a plugin's server:
// plugin_PLUGIN_SERVER, the first harness's prefix of its tools' names.
func codexPluginServer(plugin, server string) string {
	return notServerName.ReplaceAllString("plugin_"+plugin+"_"+server, "_")
}

// pluginServersJSON is the plugins' servers as one document of the first
// harness's shape, for codexServers; a name an entry's own server has
// already is said and left out (the entry's is written).
func pluginServersJSON(plugins []CodexPlugin, taken map[string]bool) (raw []byte, skipped []string) {
	all := map[string]json.RawMessage{}
	for _, p := range plugins {
		for name, cfg := range p.Servers {
			switch {
			case taken[name]:
				skipped = append(skipped, fmt.Sprintf("%s (of the plugin %s): a server of the entry's own has that name", name, p.Name))
			case all[name] != nil:
				skipped = append(skipped, fmt.Sprintf("%s (of the plugin %s): another plugin's server has that name", name, p.Name))
			default:
				all[name] = cfg
			}
		}
	}
	if len(all) == 0 {
		return nil, skipped
	}
	raw, _ = json.Marshal(map[string]any{"mcpServers": all})
	sort.Strings(skipped)
	return raw, skipped
}

// linkPluginSkills makes CODEX_HOME/skills hold a link for each plugin's
// skill, and no other of ours: a link of ours is one into pluginsDir. A
// name a skill of the home's own or of the installation's has is left to
// it, and said.
func linkPluginSkills(skillsDir, pluginsDir string, plugins []CodexPlugin) (linked, skipped []string, err error) {
	want := map[string]string{}
	for _, p := range plugins {
		for name, dir := range p.Skills {
			want[name] = dir
		}
	}
	under := filepath.Clean(pluginsDir) + string(filepath.Separator)
	ours := func(at string) (string, bool) {
		fi, err := os.Lstat(at)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			return "", false
		}
		target, err := os.Readlink(at)
		return target, err == nil && strings.HasPrefix(filepath.Clean(target)+string(filepath.Separator), under)
	}
	if entries, rerr := os.ReadDir(skillsDir); rerr == nil {
		for _, e := range entries {
			at := filepath.Join(skillsDir, e.Name())
			if _, mine := ours(at); mine && want[e.Name()] == "" {
				if err := os.Remove(at); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	if len(want) == 0 {
		return nil, nil, nil
	}
	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		at, dir := filepath.Join(skillsDir, name), want[name]
		target, mine := ours(at)
		if _, err := os.Lstat(at); err == nil && !mine {
			skipped = append(skipped, fmt.Sprintf("%s: a skill of that name is in Codex's home already", name))
			continue
		}
		if mine && target == dir {
			linked = append(linked, name)
			continue
		}
		tmp := at + ".agent." + strconv.Itoa(os.Getpid())
		_ = os.Remove(tmp)
		if err := os.Symlink(dir, tmp); err != nil {
			return linked, skipped, err
		}
		if err := os.Rename(tmp, at); err != nil {
			return linked, skipped, err
		}
		linked = append(linked, name)
	}
	return linked, skipped, nil
}

// NotCarriedSaid begins the line a start on Codex's set-up says of a
// plugin whose parts it goes without: NAME goes without its PARTS (...).
const NotCarriedSaid = "agent: on Codex, the plugin "
