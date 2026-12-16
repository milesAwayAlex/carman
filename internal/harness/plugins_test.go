package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pluginsHome is a home in which the first harness installed plugins, as
// it lays them (claude plugin install, 2.1.323): installed_plugins.json
// and each plugin's directory under cache/MARKET/PLUGIN/VERSION.
type pluginsHome struct {
	t    *testing.T
	dir  string // ~/.claude/plugins
	recs map[string]string
}

func newPluginsHome(t *testing.T) *pluginsHome {
	return &pluginsHome{t: t, dir: filepath.Join(t.TempDir(), "plugins"), recs: map[string]string{}}
}

// install lays a plugin's files (path: content) and records it.
func (h *pluginsHome) install(name, version string, files map[string]string) string {
	plugin, market, _ := strings.Cut(name, "@")
	root := filepath.Join(h.dir, "cache", market, plugin, version)
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	h.recs[name] = root
	rec := map[string]any{"version": 2, "plugins": map[string]any{}}
	for n, r := range h.recs {
		rec["plugins"].(map[string]any)[n] = []map[string]string{{"scope": "user", "installPath": r, "version": version}}
	}
	b, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.dir, "installed_plugins.json"), b, 0o644); err != nil {
		h.t.Fatal(err)
	}
	return root
}

const skillMD = "---\nname: %s\ndescription: A trial skill.\n---\nDo it.\n"

// M8 (ADR 0148, decision 10, slice C5): a start on Codex is given, of the
// entry's plugins as the first harness installed them, their skills
// (linked into CODEX_HOME/skills as PLUGIN:SKILL, the default directory and
// the manifest's paths) and their MCP servers (as plugin_PLUGIN_SERVER,
// from .mcp.json and the manifest, ${CLAUDE_PLUGIN_ROOT} put in and given
// in the server's environment); what else a plugin has is said, by kind.
// A plugin installed but not the entry's is not given; one the entry names
// that is not installed is left out (set-up said it).
func TestM8CodexIsGivenAPluginsSkillsAndMCPServers(t *testing.T) {
	ph := newPluginsHome(t)
	root := ph.install("trial@market", "1.0.0", map[string]string{
		".claude-plugin/plugin.json": `{"name": "trial", "version": "1.0.0", "skills": ["./extra"], "mcpServers": {"web": {"type": "http", "url": "https://mcp.example/${CLAUDE_PLUGIN_ROOT}"}}}`,
		"skills/note/SKILL.md":       strings.ReplaceAll(skillMD, "%s", "note"),
		"skills/note/more.md":        "more",
		"skills/.hidden/SKILL.md":    "hidden",
		"skills/empty/README.md":     "no skill",
		"extra/SKILL.md":             strings.ReplaceAll(skillMD, "%s", "extra"),
		".mcp.json":                  `{"mcpServers": {"ping": {"command": "${CLAUDE_PLUGIN_ROOT}/ping.py", "args": ["--root", "${CLAUDE_PLUGIN_ROOT}"], "env": {"A": "b"}}}}`,
		"hooks/hooks.json":           `{"hooks": {"SessionStart": []}}`,
		"commands/hi.md":             "hi",
		"agents/helper.md":           "helper",
	})
	ph.install("other@market", "2.0.0", map[string]string{"skills/x/SKILL.md": "x", ".mcp.json": `{"x": {"command": "x"}}`})
	dir := t.TempDir()
	home := filepath.Join(dir, "codex")
	h := CodexHome{Dir: home, PluginsDir: ph.dir, Plugins: []string{"trial@market", "absent@market"},
		MCP: []byte(`{"mcpServers": {"memory": {"type": "http", "url": "http://memory"}}}`)}
	w, err := h.Write()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"trial:extra", "trial:note"}; !slices.Equal(w.PluginSkills, want) {
		t.Errorf("skills linked %q, want %q", w.PluginSkills, want)
	}
	for name, target := range map[string]string{"trial:note": filepath.Join(root, "skills", "note"), "trial:extra": filepath.Join(root, "extra")} {
		if got, err := os.Readlink(filepath.Join(home, "skills", name)); err != nil || got != target {
			t.Errorf("skills/%s links to %q (%v), want %q", name, got, err, target)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(home, "skills")); len(entries) != 2 {
		t.Errorf("skills/ holds %d entries, want the two skills of the entry's plugin", len(entries))
	}
	if want := []string{"memory", "plugin_trial_ping", "plugin_trial_web"}; !slices.Equal(w.Servers, want) {
		t.Errorf("servers %q, want %q", w.Servers, want)
	}
	if want := []string{"plugin_trial_ping", "plugin_trial_web"}; !slices.Equal(w.PluginServers, want) {
		t.Errorf("the plugins' servers %q, want %q", w.PluginServers, want)
	}
	config, _ := os.ReadFile(filepath.Join(home, "config.toml"))
	for _, want := range []string{
		"[mcp_servers.memory]",
		"[mcp_servers.plugin_trial_ping]\ncommand = " + tomlString(root+"/ping.py") + "\nargs = " + tomlArray([]string{"--root", root}) + "\nenv = " + tomlTable(map[string]string{"A": "b", "CLAUDE_PLUGIN_ROOT": root}) + "\n",
		"[mcp_servers.plugin_trial_web]\nurl = " + tomlString("https://mcp.example/"+root) + "\n",
	} {
		if !strings.Contains(string(config), want) {
			t.Errorf("config.toml has not\n%s\nit is:\n%s", want, config)
		}
	}
	if strings.Contains(string(config), "plugin_other") {
		t.Errorf("a plugin that is not the entry's is given:\n%s", config)
	}
	if len(w.NotCarried) != 1 || w.NotCarried[0].Plugin != "trial@market" || !slices.Equal(w.NotCarried[0].Parts, []string{"hooks", "commands", "agents"}) {
		t.Errorf("not carried: %+v", w.NotCarried)
	}
	if len(w.PluginSkipped) != 0 {
		t.Errorf("skipped: %q", w.PluginSkipped)
	}
}

// M8 (slice C5): the links of ours in CODEX_HOME/skills follow the entry:
// a plugin's new version is linked anew, a plugin the entry no longer
// names has its links taken away, and a skill of the home's own, or of the
// installation's, keeps its name (the plugin's is said, not linked). An
// entry's own MCP server keeps a name a plugin's would take. A manifest's
// path outside the plugin is not followed.
func TestM8CodexPluginsFollowTheEntry(t *testing.T) {
	ph := newPluginsHome(t)
	ph.install("trial@market", "1.0.0", map[string]string{"skills/note/SKILL.md": "note", "skills/mine/SKILL.md": "mine"})
	dir := t.TempDir()
	home := filepath.Join(dir, "codex")
	os.MkdirAll(filepath.Join(home, "skills", "trial:mine"), 0o755)
	os.WriteFile(filepath.Join(home, "skills", "trial:mine", "SKILL.md"), []byte("the home's own"), 0o644)
	os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(home, "skills", "linked-by-hand"))
	h := CodexHome{Dir: home, PluginsDir: ph.dir, Plugins: []string{"trial@market"}}
	w, err := h.Write()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.PluginSkills, []string{"trial:note"}) || len(w.PluginSkipped) != 1 || !strings.Contains(w.PluginSkipped[0], "trial:mine: a skill of that name is in Codex's home already") {
		t.Fatalf("%+v", w)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "skills", "trial:mine", "SKILL.md")); string(b) != "the home's own" {
		t.Fatalf("the home's own skill replaced: %q", b)
	}
	// A new version.
	root2 := ph.install("trial@market", "1.1.0", map[string]string{"skills/note/SKILL.md": "note 2"})
	if _, err := h.Write(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(home, "skills", "trial:note")); got != filepath.Join(root2, "skills", "note") {
		t.Fatalf("not linked to the new version: %q", got)
	}
	// No longer the entry's.
	h.Plugins = nil
	if _, err := h.Write(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, "skills", "trial:note")); !os.IsNotExist(err) {
		t.Fatalf("the link of a plugin the entry no longer names stays: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, "skills", "linked-by-hand")); err != nil {
		t.Fatalf("a link not into the plugins taken away: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "trial:mine", "SKILL.md")); err != nil {
		t.Fatalf("the home's own skill taken away: %v", err)
	}
	// The entry's own server keeps its name; a path outside is refused.
	ph.install("srv@market", "1.0.0", map[string]string{
		".claude-plugin/plugin.json": `{"name": "srv", "skills": "../../../../../outside", "mcpServers": "./servers.json"}`,
		"servers.json":               `{"a": {"command": "plugin-a"}, "bad": {"type": "sse", "url": "http://x"}}`,
	})
	h = CodexHome{Dir: home, PluginsDir: ph.dir, Plugins: []string{"srv@market"},
		MCP: []byte(`{"mcpServers": {"plugin_srv_a": {"command": "own"}}}`)}
	w, err = h.Write()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(filepath.Join(home, "config.toml"))
	if !strings.Contains(string(config), `command = "own"`) || strings.Contains(string(config), "plugin-a") {
		t.Fatalf("the entry's own server does not keep its name:\n%s", config)
	}
	said := strings.Join(w.PluginSkipped, "\n")
	for _, want := range []string{
		"plugin_srv_a (of the plugin srv@market): a server of the entry's own has that name",
		"plugin_srv_bad: Codex has no transport \"sse\"",
		"srv@market: the skills at ../../../../../outside, outside the plugin",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("not said: %s\nsaid:\n%s", want, said)
		}
	}
	// No plugins directory, no plugins: nothing given, nothing said.
	if w, err := (CodexHome{Dir: home, Plugins: []string{"srv@market"}}).Write(); err != nil || len(w.PluginServers)+len(w.PluginSkills)+len(w.PluginSkipped)+len(w.NotCarried) != 0 {
		t.Fatalf("%+v %v", w, err)
	}
}
