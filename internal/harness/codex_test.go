package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M8: child-harness on a Codex tier (ADR 0148, decision 9, slice B1):
// from a pod whose entry's effective mode is bypass and that is under no
// deny rule, Codex in bypass; from a pod in auto that releases the tier,
// the same; from any other pod refused, with the list's reason; from a pod
// that does not say its mode, refused. On the first harness nothing is
// refused here.
func TestM8ChildHarnessOnCodexOnlyFromAPodInBypass(t *testing.T) {
	dir := t.TempDir()
	held, untranslated := filepath.Join(dir, "held.json"), filepath.Join(dir, "untranslated.json")
	if err := os.WriteFile(held, []byte(`{"deniedTools":["WebFetch"],"deny":["Bash(git push *)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untranslated, []byte(`{"deny":["Skill(deploy)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	allowance := filepath.Join(dir, "restricted.json")
	if err := os.WriteFile(allowance, []byte(`{"deny":[],"restricted":{"memory":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		pod   Pod
		tier  string
		start Start // the list's row that refuses it; "" for allowed
		other bool  // refused, not by a row of the list
	}{
		{name: "a job in bypass", pod: Pod{Effective: Bypass}, tier: "work-codex"},
		{name: "a standing pod in auto", pod: Pod{Effective: AutoMode}, tier: "work-codex", start: Auto},
		{name: "a standing pod in auto releasing the tier", pod: Pod{Effective: AutoMode, Released: []string{"work-codex"}}, tier: "work-codex"},
		{name: "a standing pod in auto releasing another tier", pod: Pod{Effective: AutoMode, Released: []string{"hard-codex"}}, tier: "work-codex", start: Auto},
		// A restricted job (slice C4): held by the managed hook to what its
		// tools name, where root's file says what that is.
		{name: "a restricted job", pod: Pod{Effective: DontAsk, Restricted: true, Rules: allowance}, tier: "work-codex"},
		{name: "a restricted job whose rules do not say what it may do", pod: Pod{Effective: DontAsk, Restricted: true, Rules: held}, tier: "work-codex", other: true},
		{name: "a restricted job with no file of its rules", pod: Pod{Effective: DontAsk, Restricted: true, Rules: filepath.Join(dir, "none.json")}, tier: "work-codex", other: true},
		{name: "dontAsk, not restricted", pod: Pod{Effective: DontAsk}, tier: "work-codex", start: AsksPerson},
		{name: "a job in acceptEdits", pod: Pod{Effective: AcceptEdits}, tier: "work-codex", start: AsksPerson},
		// Under a deny rule (slice B5): held by the managed hook, so started
		// where root's file of the pod's rules reads, and not where it is
		// missing or holds a rule the seam cannot translate.
		{name: "a job in bypass under a deny rule the hook holds", pod: Pod{Effective: Bypass, DenyRules: true, Rules: held}, tier: "work-codex"},
		{name: "a pod in auto releasing the tier, under a deny rule the hook holds", pod: Pod{Effective: AutoMode, Released: []string{"work-codex"}, DenyRules: true, Rules: held}, tier: "work-codex"},
		{name: "a job in bypass under a deny rule, its rules' file missing", pod: Pod{Effective: Bypass, DenyRules: true, Rules: filepath.Join(dir, "none.json")}, tier: "work-codex", other: true},
		{name: "a job in bypass under a rule the seam cannot translate", pod: Pod{Effective: Bypass, DenyRules: true, Rules: untranslated}, tier: "work-codex", other: true},
		{name: "a pod that does not say its mode", pod: Pod{}, tier: "work-codex", other: true},
		{name: "a mode that is none", pod: Pod{Effective: "yolo"}, tier: "work-codex", other: true},
	}
	for _, c := range cases {
		mode, err := ChildMode(Codex, c.tier, c.pod)
		var r *Refusal
		switch {
		case c.start == "" && !c.other:
			if err != nil || mode != Bypass {
				t.Fatalf("%s: %q %v, want bypass", c.name, mode, err)
			}
		case c.other:
			if err == nil || errors.As(err, &r) {
				t.Fatalf("%s: %q %v, want a refusal of its own", c.name, mode, err)
			}
		default:
			if !errors.As(err, &r) || r.Start != c.start || !strings.HasPrefix(err.Error(), "harness codex: ") {
				t.Fatalf("%s: %q %v, want refused as %s", c.name, mode, err, c.start)
			}
		}
		// The first harness: the pod's own matter.
		if _, err := ChildMode(Claude, c.tier, c.pod); err != nil {
			t.Fatalf("%s: refused on claude: %v", c.name, err)
		}
	}
	if err := Refused(Codex, ChildHarness); err != nil {
		t.Fatalf("child-harness is still on the list: %v", err)
	}
}

// M8: what a pod says of its entry is read from the chart's variables:
// its effective mode, the tiers it releases, a restricted job, and any
// deny rule of the installation's or its own (rules that do not read are
// taken as denying).
func TestM8APodSaysItsModeAndRulesByTheChartsVariables(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	p := PodFromEnv(env(map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "work-codex hard-codex", "AGENT_INTERACTIVE": "1"}))
	if p.Effective != AutoMode || len(p.Released) != 2 || p.Restricted || p.DenyRules {
		t.Fatalf("a standing pod: %+v", p)
	}
	p = PodFromEnv(env(map[string]string{"AGENT_EFFECTIVE_MODE": "dontAsk", "CMEM_ROUTINE_TOOLS": "memory"}))
	if !p.Restricted {
		t.Fatalf("a restricted job: %+v", p)
	}
	p = PodFromEnv(env(map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions", "CMEM_ROUTINE_TOOLS": "all"}))
	if p.Restricted || p.DenyRules {
		t.Fatalf("a job with every tool: %+v", p)
	}
	for _, rules := range []map[string]string{
		{"AGENT_DENIED_TOOLS": "WebFetch"},
		{"AGENT_PERMISSIONS": `{"deny":["Bash(git push *)"]}`},
		{"AGENT_PERMISSIONS": `not json`},
	} {
		rules["AGENT_EFFECTIVE_MODE"] = "bypassPermissions"
		if p := PodFromEnv(env(rules)); !p.DenyRules {
			t.Fatalf("%v: no deny rule seen", rules)
		}
	}
	if p := PodFromEnv(env(map[string]string{"AGENT_PERMISSIONS": `{"allow":["Bash(gh pr view *)"]}`, "AGENT_DENIED_TOOLS": " , "})); p.DenyRules {
		t.Fatalf("allow rules alone taken for a deny rule: %+v", p)
	}
}

// M8: a start on Codex's config.toml from made-up entries (decision 5):
// the model and effort where given, the fallback to a repository's
// CLAUDE.md, and the MCP servers from the first harness's JSON, each over
// HTTP with its headers or over standard input with its command; a server
// Codex cannot take is skipped and said, never half written.
func TestM8CodexConfigIsWrittenFromTheEntry(t *testing.T) {
	mcp := `{"mcpServers": {
	  "tracker": {"type": "http", "url": "https://tracker.example/mcp", "headers": {"Authorization": "Bearer held-by-the-egress-proxy.tracker"}},
	  "local": {"command": "tool-mcp", "args": ["--stdio", "a \"quoted\" arg"], "env": {"MODE": "ro"}},
	  "old": {"type": "sse", "url": "https://old.example/sse"},
	  "bad name": {"type": "http", "url": "https://x.example"},
	  "nourl": {"type": "http"}
	}}`
	h := CodexHome{Model: "gpt-x", Effort: "high", MCP: []byte(mcp)}
	got, w, err := h.ConfigTOML()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`model = "gpt-x"`, `model_reasoning_effort = "high"`, `project_doc_fallback_filenames = ["CLAUDE.md"]`,
		`project_doc_max_bytes = 131072`,
		"[mcp_servers.local]\ncommand = \"tool-mcp\"\nargs = [\"--stdio\", \"a \\\"quoted\\\" arg\"]\nenv = { \"MODE\" = \"ro\" }\n",
		"[mcp_servers.tracker]\nurl = \"https://tracker.example/mcp\"\nhttp_headers = { \"Authorization\" = \"Bearer held-by-the-egress-proxy.tracker\" }\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("config.toml has no %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"old", "bad name", "nourl"} {
		if strings.Contains(got, "[mcp_servers."+not) || strings.Contains(got, `"`+not) {
			t.Fatalf("%s written:\n%s", not, got)
		}
	}
	if strings.Join(w.Servers, " ") != "local tracker" || len(w.Skipped) != 3 {
		t.Fatalf("written %v, skipped %v", w.Servers, w.Skipped)
	}
	// Codex's bundled skills are switched off for a restricted entry alone,
	// whose hook does not let it read them.
	const bundledOff = "\n[skills.bundled]\nenabled = false\n"
	if strings.Contains(got, "[skills") {
		t.Fatalf("the bundled skills are off for an entry with a free shell:\n%s", got)
	}
	h.Restricted = true
	if got, _, err := h.ConfigTOML(); err != nil || !strings.Contains(got, bundledOff+"\n[mcp_servers.") {
		t.Fatalf("a restricted entry: %v\n%s", err, got)
	}
	// No model or effort: none written; an effort Codex does not take.
	if got, _, err := (CodexHome{}).ConfigTOML(); err != nil || strings.Contains(got, "model") || strings.Contains(got, "mcp_servers") {
		t.Fatalf("an empty entry: %v\n%s", err, got)
	}
	if _, _, err := (CodexHome{Effort: "huge"}).ConfigTOML(); err == nil {
		t.Fatal("an effort Codex does not take is written")
	}
	if _, _, err := (CodexHome{MCP: []byte("{")}).ConfigTOML(); err == nil {
		t.Fatal("MCP JSON that does not read is taken")
	}
}

// M8: the files of a start on Codex in its CODEX_HOME: config.toml
// whole each time, the placeholder sign-in over whatever is there, and
// AGENTS.md a link to the home's own instructions where there are some,
// taken away when they are gone, a file of the home's own left alone.
func TestM8CodexHomeIsLaidOut(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "codex")
	placeholder := filepath.Join(dir, "auth.json")
	instructions := filepath.Join(dir, "CLAUDE.md")
	os.WriteFile(placeholder, []byte(`{"auth_mode":"chatgpt"}`), 0o644)
	h := CodexHome{Dir: home, Placeholder: placeholder, Instructions: instructions}
	if _, err := h.Write(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "auth.json")); string(b) != `{"auth_mode":"chatgpt"}` {
		t.Fatalf("auth.json: %s", b)
	}
	if _, err := os.Lstat(filepath.Join(home, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("AGENTS.md with no instructions: %v", err)
	}
	// A sign-in put there by hand is replaced; instructions are linked.
	os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":"real"}`), 0o600)
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("by hand = 1\n"), 0o600)
	os.WriteFile(instructions, []byte("# Mine\n"), 0o644)
	w, err := h.Write()
	if err != nil || !w.Instructions {
		t.Fatalf("%+v %v", w, err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "auth.json")); string(b) != `{"auth_mode":"chatgpt"}` {
		t.Fatalf("auth.json not the placeholder again: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "config.toml")); strings.Contains(string(b), "by hand = 1") {
		t.Fatalf("config.toml not written whole: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "AGENTS.md")); string(b) != "# Mine\n" {
		t.Fatalf("AGENTS.md: %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(home, "config.toml")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.toml's mode %v", fi.Mode())
	}
	// The instructions gone: the link goes.
	os.Remove(instructions)
	if w, err := h.Write(); err != nil || w.Instructions {
		t.Fatalf("%+v %v", w, err)
	}
	if _, err := os.Lstat(filepath.Join(home, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("the link to instructions that are gone stays: %v", err)
	}
	// A file of the home's own is left.
	os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("own"), 0o644)
	os.WriteFile(instructions, []byte("# Mine\n"), 0o644)
	if w, err := h.Write(); err != nil || w.Instructions {
		t.Fatalf("%+v %v", w, err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "AGENTS.md")); string(b) != "own" {
		t.Fatalf("the home's own AGENTS.md replaced: %q", b)
	}
	// A link of the home's own to anything else is left too.
	os.Remove(filepath.Join(home, "AGENTS.md"))
	os.Symlink(filepath.Join(dir, "notes.md"), filepath.Join(home, "AGENTS.md"))
	if w, err := h.Write(); err != nil || w.Instructions {
		t.Fatalf("%+v %v", w, err)
	}
	if target, _ := os.Readlink(filepath.Join(home, "AGENTS.md")); target != filepath.Join(dir, "notes.md") {
		t.Fatalf("the home's own link replaced: %q", target)
	}
	if _, err := (CodexHome{}).Write(); err == nil {
		t.Fatal("no CODEX_HOME taken")
	}
	if _, err := (CodexHome{Dir: home, Placeholder: filepath.Join(dir, "none")}).Write(); err == nil {
		t.Fatal("a placeholder that is not there taken")
	}
}

// TestM8TheImagesCodexHooksAreCmemsAdapter: the hooks the image lays as
// Codex's managed hooks (deploy/agent/codex-hooks.json, in the image's
// build context) hold cmem's adapter for Codex whole, each event's groups
// of it as the adapter has them and in its order, so the platform's
// sessions on Codex run cmem's hook as its slice built it (ADR 0148,
// slices A6 and B1); beside them only the dispatcher's hook (slice B2).
func TestM8TheImagesCodexHooksAreCmemsAdapter(t *testing.T) {
	type groups map[string][]json.RawMessage
	read := func(path string) groups {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Hooks groups `json:"hooks"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return doc.Hooks
	}
	image, adapter := read("../../deploy/agent/codex-hooks.json"), read("../../adapters/codex/hooks.json")
	compact := func(r json.RawMessage) string {
		var b bytes.Buffer
		json.Compact(&b, r)
		return b.String()
	}
	for event, want := range adapter {
		var ours []string
		for _, g := range image[event] {
			if strings.Contains(compact(g), `"command":"cmem hook codex"`) {
				ours = append(ours, compact(g))
			}
		}
		if len(ours) != len(want) {
			t.Errorf("%s: the image has %d groups of cmem's hook, the adapter %d: copy the adapter's over", event, len(ours), len(want))
			continue
		}
		for i, g := range want {
			if ours[i] != compact(g) {
				t.Errorf("%s: the image's %s is not the adapter's %s", event, ours[i], compact(g))
			}
		}
	}
	for event, gs := range image {
		for _, g := range gs {
			c := compact(g)
			if strings.Contains(c, `"command":"cmem hook codex"`) {
				if _, ok := adapter[event]; !ok {
					t.Errorf("%s: the image runs cmem's hook where the adapter does not", event)
				}
				continue
			}
			var group struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			}
			json.Unmarshal(g, &group)
			for _, h := range group.Hooks {
				// The managed hook of decision 9 (slice B5), before a tool,
				// and at a start, where it tells a restricted entry its
				// limits (slice C4).
				if h.Command == "/usr/local/bin/dispatcher hook codex --permit" && (event == "PreToolUse" || event == "SessionStart") {
					continue
				}
				if h.Command != "dispatcher hook codex" {
					t.Errorf("%s: the image runs %q, neither cmem's hook nor the dispatcher's", event, h.Command)
				}
			}
		}
	}
}

// M8: Codex shares a limit from the nearest repository root to the
// working directory. It takes just one file per directory, even if blank.
func TestM8CodexProjectWarning(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got := CodexProjectWarning(sub)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("warning %q, want %q", got, want)
		}
	}
	write("CLAUDE.md", strings.Repeat("x", codexProjectBytes-3))
	write("sub/CLAUDE.md", "four")
	check("") // no repository
	write(".git", "gitdir: elsewhere")
	check("3 of 4 bytes fit from CLAUDE.md")
	write("sub/AGENTS.md", "abc")
	check("") // exactly at the limit
	write("sub/AGENTS.override.md", "four")
	check("3 of 4 bytes fit from AGENTS.override.md")
	write("AGENTS.md", strings.Repeat(" ", codexProjectBytes))
	check("") // blank, shadows CLAUDE.md
	write("AGENTS.md", strings.Repeat("x", codexProjectBytes))
	check("0 of 4 bytes fit")
	write("sub/.git", "gitdir: elsewhere")
	check("") // nearer root
	write("sub/AGENTS.override.md", strings.Repeat("x", codexProjectBytes+1))
	check("131072 of 131073 bytes fit")
}

// M8: an unreadable file can cost the entire project chain.
func TestM8CodexUnreadableProjectFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "CLAUDE.md")
	if err := os.WriteFile(path, []byte("private"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("this user can read a mode 000 file")
	}
	if got := CodexProjectWarning(dir); got != "project instructions Codex could not read (CLAUDE.md)" {
		t.Fatalf("warning %q", got)
	}
}
