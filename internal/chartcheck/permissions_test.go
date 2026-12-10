package chartcheck

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// permissionAgents is every kind of agent's pod the chart makes: a
// standing agent, a job with every tool, a lifecycle agent's sessions, an
// attended agent, two restricted jobs, one held to memory and one to
// named tools, a restricted job the dispatcher starts, and a restricted
// lifecycle agent (the dreamer's answerer's kind).
const permissionAgents = `[{"name":"platform","interactive":true},` +
	`{"name":"lead","routines":["x"],"tools":"all","permissionMode":"auto","permissions":{"allow":["Bash(gh pr comment *)"],"deny":["Bash(gh pr close *)"]}},` +
	`{"name":"w","lifecycle":"sessions","tools":"all"},` +
	`{"name":"studio","lifecycle":"attended","tools":"all"},` +
	`{"name":"keeper","routines":["x"],"permissions":{"deny":["WebSearch"]}},` +
	`{"name":"surveyor","routines":["x"],"tools":{"run":["dispatcher improve"]}},` +
	`{"name":"later","routines":["x"],"dispatched":true,"schedule":"0 * * * *"},` +
	`{"name":"answerer","lifecycle":"sessions","writtenBy":["dreamer"],"tools":{"run":["cmem recall","dispatcher reply"]}}]`

// prRules are the routine pull-request operations an installation lets its
// agents do without the auto-mode classifier, and the forms of them it
// refuses, wherever the flag comes.
const prRules = `{"allow":["Bash(gh pr edit *)","Bash(gh pr comment *)","Bash(gh pr ready *)","Bash(gh pr merge *)"],` +
	`"deny":["Bash(gh pr merge *--admin*)","Bash(gh pr edit *--add-reviewer*)","Bash(gh pr edit *--add-assignee*)"]}`

// TestR9_PermissionRulesReachEveryAgentPod: agent.permissions is given to
// every pod the chart makes that starts a harness, the entry's own added to
// it: allow and deny to a standing agent, a job with every tool, a
// lifecycle agent's sessions and an attended agent; the deny rules alone to
// a restricted job (the dispatcher's too), a restricted lifecycle agent,
// the dreamer (its routines as sessions too) and the platform's own
// templates, which an allow rule would widen (ADR 0061, ADR
// new-permission-rules).
func TestR9_PermissionRulesReachEveryAgentPod(t *testing.T) {
	pr := []string{"Bash(gh pr edit *)", "Bash(gh pr comment *)", "Bash(gh pr ready *)", "Bash(gh pr merge *)"}
	admin := []string{"Bash(gh pr merge *--admin*)", "Bash(gh pr edit *--add-reviewer*)", "Bash(gh pr edit *--add-assignee*)"}
	for _, dreamer := range [][]string{nil, {"--set", "dreamer.dispatched=true", "--set", "dreamer.lifecycle=sessions"}} {
		permissionRulesReach(t, dreamer, pr, admin)
	}
}

func permissionRulesReach(t *testing.T, dreamer, pr, admin []string) {
	t.Helper()
	docs, err := helmTemplate(t, append([]string{"--set", "dispatcher.enabled=true", "--set", "usage.enabled=true",
		"--set-json", "agents=" + permissionAgents, "--set-json", "agent.permissions=" + prRules}, dreamer...)...)
	if err != nil {
		t.Fatal(err)
	}
	type rules struct{ Allow, Deny []string }
	want := map[string]rules{
		"StatefulSet/agent-platform": {pr, admin},
		// The entry's own rule that the installation has too is given once.
		"CronJob/agent-lead":     {pr, append(slices.Clone(admin), "Bash(gh pr close *)")},
		"CronJob/agent-w":        {pr, admin},
		"CronJob/agent-studio":   {pr, admin},
		"CronJob/agent-keeper":   {nil, append(slices.Clone(admin), "WebSearch")},
		"CronJob/agent-surveyor": {nil, admin},
		"CronJob/agent-later":    {nil, admin},
		"CronJob/agent-answerer": {nil, admin},
		"CronJob/dreamer":        {nil, admin},
		"CronJob/notify":         {nil, admin},
		"CronJob/agent-usage":    {nil, admin},
	}
	seen := map[string]bool{}
	for _, p := range pods(docs) {
		for _, c := range append(items(p.spec["containers"]), items(p.spec["initContainers"])...) {
			v, ok := env(c, "AGENT_PERMISSIONS")
			if !ok {
				continue
			}
			w, known := want[p.where]
			if !known {
				t.Errorf("%v %s (%s) is given permission rules: %s", dreamer, p.where, str(c["name"]), v)
				continue
			}
			seen[p.where] = true
			var got rules
			if err := json.Unmarshal([]byte(v), &got); err != nil {
				t.Errorf("%s: AGENT_PERMISSIONS is not JSON: %s", p.where, v)
				continue
			}
			if !slices.Equal(got.Allow, w.Allow) || !slices.Equal(got.Deny, w.Deny) {
				t.Errorf("%v %s: allow %q, deny %q; want allow %q, deny %q", dreamer, p.where, got.Allow, got.Deny, w.Allow, w.Deny)
			}
		}
	}
	for where := range want {
		if !seen[where] {
			t.Errorf("%v %s is given no permission rules", dreamer, where)
		}
	}
}

// TestR9_NoPermissionRulesNoChange: with no rule named, nothing of them is
// in the render, for the chart's own values, every values file here and an
// installation with every kind of agent; and an entry's own allow rules
// reach no other agent.
func TestR9_NoPermissionRulesNoChange(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no values files: %v", err)
	}
	cases := [][]string{{"--set", "dispatcher.enabled=true", "--set-json", "agents=" + strings.ReplaceAll(strings.ReplaceAll(permissionAgents,
		`,"permissions":{"allow":["Bash(gh pr comment *)"],"deny":["Bash(gh pr close *)"]}`, ""), `,"permissions":{"deny":["WebSearch"]}`, "")},
		{"--set-json", `agent.permissions={"allow":[],"deny":[]}`, "--set-json", `agents=[{"name":"a","interactive":true,"permissions":{}}]`}}
	for _, f := range files {
		cases = append(cases, []string{"-f", f})
	}
	for _, args := range cases {
		for _, d := range renderBare(t, append([]string{"--set", "backup.repository=r"}, args...)...) {
			if strings.Contains(string(d), "AGENT_PERMISSIONS") {
				t.Errorf("%v: the render has AGENT_PERMISSIONS, though no rule is named", args)
			}
		}
	}
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", "agents="+permissionAgents)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods(docs) {
		for _, c := range items(p.spec["containers"]) {
			if v, ok := env(c, "AGENT_PERMISSIONS"); ok && p.where != "CronJob/agent-lead" && p.where != "CronJob/agent-keeper" {
				t.Errorf("%s is given another entry's rules: %s", p.where, v)
			}
		}
	}
}

// TestR9_PermissionRulesAreChecked: the chart refuses a rule that is not of
// the harness's shape, an allow rule that would allow every use of a tool
// (a name alone but one MCP tool's, what it is held to beginning with a
// wildcard or only wildcards), a value that is not a map of two lists, and
// an allow rule on a restricted job's own entry; a deny rule may be broad.
func TestR9_PermissionRulesAreChecked(t *testing.T) {
	for _, ok := range []string{`{"allow":["mcp__tracker__get_issue","WebFetch(domain:example.com)","Read(~/work/**)","Bash(echo $(date))","Bash(gh pr view:*)","Bash(gh pr merge *)"]}`,
		`{"deny":["Bash","Bash(*)","mcp__tracker__*","Edit","Read(**)","Bash(gh pr merge *--admin*)"]}`, `{"deny":[]}`, `{}`} {
		if _, err := helmTemplate(t, "--set-json", "agent.permissions="+ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []struct{ value, says string }{
		{`{"allow":["gh pr edit *"]}`, "is not a rule of the harness"},
		{`{"allow":["Bash(gh pr edit *"]}`, "is not a rule of the harness"},
		{`{"deny":["Bash()"]}`, "is not a rule of the harness"},
		{`{"deny":[" Bash(x)"]}`, "is not a rule of the harness"},
		{`{"deny":["Bash(x)\n"]}`, "is not a rule of the harness"},
		{`{"deny":["Bash(a\nb)"]}`, "is not a rule of the harness"},
		{`{"deny":["mcp__*"]}`, "is not a rule of the harness"},
		{`{"deny":["Bash(x) y(z)"]}`, "closes one it did not open"},
		{`{"allow":["Bash(echo $(date)"]}`, "is not closed"},
		{`{"allow":["*"]}`, "is not a rule of the harness"},
		{`{"allow":["Bash"]}`, "would allow every use of a tool"},
		{`{"allow":["Edit"]}`, "would allow every use of a tool"},
		{`{"allow":["WebFetch"]}`, "would allow every use of a tool"},
		{`{"allow":["mcp__tracker__*"]}`, "would allow every use of a tool"},
		{`{"allow":["Bash(*)"]}`, "would allow any use of the tool"},
		{`{"allow":["Bash(**)"]}`, "would allow any use of the tool"},
		{`{"allow":["Bash( *)"]}`, "would allow any use of the tool"},
		{`{"allow":["Bash(:*)"]}`, "would allow any use of the tool"},
		{`{"allow":["Bash(* --version)"]}`, "would allow any use of the tool"},
		{`{"allow":["Read(**)"]}`, "would allow any use of the tool"},
		{`{"allow":["Edit(/**)"]}`, "would allow any use of the tool"},
		{`{"allow":["Read(~/**)"]}`, "would allow any use of the tool"},
		{`{"allow":["WebFetch(domain:*)"]}`, "would allow any use of the tool"},
		{`{"allow":[3]}`, "is not a rule of the harness"},
		{`{"allow":"Bash(gh pr edit *)"}`, "is a list of the harness's rules"},
		{`{"ask":["Bash(gh pr edit *)"]}`, "ask is not allow or deny"},
		{`["Bash(gh pr edit *)"]`, "is a map of allow and deny"},
	} {
		if _, err := helmTemplate(t, "--set-json", "agent.permissions="+bad.value); err == nil || !strings.Contains(err.Error(), "agent.permissions") || !strings.Contains(err.Error(), bad.says) {
			t.Errorf("agent.permissions=%s: %v", bad.value, err)
		}
	}
	for _, entry := range []string{`{"name":"keeper","routines":["x"],"permissions":{"allow":["Bash(gh pr edit *)"]}}`,
		`{"name":"keeper","routines":["x"],"tools":{"memory":true},"permissions":{"allow":["Bash(gh pr edit *)"]}}`} {
		if _, err := helmTemplate(t, "--set-json", "agents=["+entry+"]"); err == nil || !strings.Contains(err.Error(), "agent keeper: permissions.allow: a restricted routine") {
			t.Errorf("a restricted job's own allow rule: %v", err)
		}
	}
	if _, err := helmTemplate(t, "--set-json", `agents=[{"name":"a","interactive":true,"permissions":{"deny":["Bash(x"]}}]`); err == nil || !strings.Contains(err.Error(), "agent a: permissions.deny") {
		t.Errorf("an entry's own rule of the wrong shape: %v", err)
	}
	if _, err := helmTemplate(t, "--set-json", `agents=[{"name":"a","interactive":true,"permissions":{"allow":["Bash(*)"]}}]`); err == nil || !strings.Contains(err.Error(), "agent a: permissions.allow") {
		t.Errorf("an entry's own allow rule that allows everything: %v", err)
	}
}

// TestR9_EnvSetsNoneOfWhatAnAgentMayDo: neither an entry's env nor
// agent.env may set a variable the chart sets from what the agent may do,
// which, rendered after the chart's, would take its place unchecked.
func TestR9_EnvSetsNoneOfWhatAnAgentMayDo(t *testing.T) {
	for _, name := range []string{"AGENT_PERMISSIONS", "AGENT_DENIED_TOOLS", "AGENT_INTERACTIVE", "AGENT_PERMISSION_MODE",
		"CMEM_ROUTINE_TOOLS", "CMEM_ROUTINE_PERMISSION_MODE", "CMEM_ROUTINE_RUN", "CMEM_ROUTINE_COMMANDS", "CMEM_ROUTINE_MEMORY"} {
		for _, args := range [][]string{
			{"--set-json", `agents=[{"name":"a","routines":["x"],"env":{"` + name + `":"x"}}]`},
			{"--set-json", `agents=[{"name":"a","interactive":true}]`, "--set-json", `agent.env={"` + name + `":"x"}`},
		} {
			if _, err := helmTemplate(t, args...); err == nil || !strings.Contains(err.Error(), ": env (its own or agent.env) sets "+name+",") {
				t.Errorf("%v: %v", args, err)
			}
		}
	}
	if _, err := helmTemplate(t, "--set-json", `agents=[{"name":"a","routines":["x"],"env":{"OTHER":"x"}}]`); err != nil {
		t.Errorf("another variable refused: %v", err)
	}
}
