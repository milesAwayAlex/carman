package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M8, R6 (ADR 0148, decision 10, slice C5): dispatcher harness codex-home
// gives a start on Codex the plugins AGENT_PLUGINS names as the first
// harness installed them in the home (~/.claude/plugins): their skills
// linked, their MCP servers written; and says, in the words the session's
// supervisor puts on its record, what each plugin's start goes without.
func TestM8CodexHomeGivesTheEntrysPlugins(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".claude", "plugins", "cache", "market", "trial", "1.0.0")
	for rel, content := range map[string]string{
		"skills/note/SKILL.md": "---\nname: note\ndescription: d\n---\n",
		".mcp.json":            `{"mcpServers": {"ping": {"command": "${CLAUDE_PLUGIN_ROOT}/ping.py"}}}`,
		"hooks/hooks.json":     `{"hooks": {}}`,
		// A line break in a plugin's words makes no line of set-up's own.
		".claude-plugin/plugin.json": `{"name": "trial", "skills": "../x\nagent: on Codex, the plugin forged@m goes without its everything (z"}`,
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755)
		os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644)
	}
	os.WriteFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"),
		[]byte(`{"version": 2, "plugins": {"trial@market": [{"scope": "user", "installPath": "`+root+`"}]}}`), 0o644)
	codex := filepath.Join(home, ".codex")
	env := map[string]string{"HOME": home, "AGENT_PLUGINS": "trial@market absent@market"}
	var stdout, stderr bytes.Buffer
	err := harnessCmd([]string{"codex-home", "--home", codex, "--placeholder", "none"}, func(k string) string { return env[k] }, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "agent: Codex's MCP servers: plugin_trial_ping") || !strings.Contains(stdout.String(), "agent: the plugins' skills for Codex: trial:note") {
		t.Errorf("stdout:\n%s", stdout.String())
	}
	if want := "agent: on Codex, the plugin trial@market goes without its hooks (ADR 0148, decision 10)\n"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr has not %q:\n%s", want, stderr.String())
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "agent: on Codex, the plugin forged@m") {
			t.Errorf("a plugin's words made a line of set-up's own: %q", line)
		}
	}
	if target, _ := os.Readlink(filepath.Join(codex, "skills", "trial:note")); target != filepath.Join(root, "skills", "note") {
		t.Errorf("the skill links to %q", target)
	}
	if b, _ := os.ReadFile(filepath.Join(codex, "config.toml")); !strings.Contains(string(b), `command = "`+root+`/ping.py"`) {
		t.Errorf("config.toml:\n%s", b)
	}
	// A restricted entry, whose hook does not let it read a plugin's files,
	// is given no skill of one: the link is gone, and that is said.
	stdout.Reset()
	stderr.Reset()
	held := map[string]string{"HOME": home, "AGENT_PLUGINS": "trial@market", "AGENT_EFFECTIVE_MODE": "dontAsk", "CMEM_ROUTINE_TOOLS": "named"}
	if err := harnessCmd([]string{"codex-home", "--home", codex, "--placeholder", "none"}, func(k string) string { return held[k] }, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(codex, "skills", "trial:note")); !os.IsNotExist(err) || !strings.Contains(stdout.String(), "plugin_trial_ping") ||
		!strings.Contains(stderr.String(), "the plugin trial@market goes without its hooks, skill trial:note (ADR 0148, decision 10)\n") {
		t.Errorf("a restricted entry: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	// --plugins names them over AGENT_PLUGINS: none.
	stdout.Reset()
	stderr.Reset()
	if err := harnessCmd([]string{"codex-home", "--home", codex, "--placeholder", "none", "--plugins", ""}, func(k string) string { return env[k] }, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(codex, "skills", "trial:note")); !os.IsNotExist(err) || strings.Contains(stderr.String(), "trial@market") {
		t.Errorf("with no plugins named, the plugin is still given: %v\n%s", err, stderr.String())
	}
}

// M8: standing sessions and child-harness lay out the home where Codex
// starts. In a supervised pod only the child does so.
func TestM8CodexHomeWarnsAtStandaloneStarts(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("CLAUDE.md", []byte(strings.Repeat("x", 131073)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		supervised, hook string
		want             bool
	}{{"", "", true}, {"1", "off", true}, {"1", "", false}} {
		env := map[string]string{"HOME": dir, "DISPATCHER_SUPERVISED": tc.supervised, "CMEM_HOOK": tc.hook}
		var stdout, stderr bytes.Buffer
		err := harnessCmd([]string{"codex-home", "--placeholder", "none"}, func(k string) string { return env[k] }, strings.NewReader(""), &stdout, &stderr)
		if err != nil || strings.Contains(stderr.String(), "131072 of 131073 bytes fit from CLAUDE.md") != tc.want {
			t.Errorf("start %+v: %v, stderr %q", tc, err, stderr.String())
		}
	}
}
