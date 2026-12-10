package chartcheck

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestR10_PodUsageIsGivenReadingAndNoMore: dispatcher.usage.enabled gives
// the dispatcher its settings, the nodes' ClusterRole of the disk watch
// (nodes get and list, nodes/stats get) and, with a sandbox, a Role there
// that lists pods and does nothing else; unset, none of it is in the
// render; a duration that is not one is refused (ADR new-pod-usage).
func TestR10_PodUsageIsGivenReadingAndNoMore(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.usage.enabled=true", "--set", "agent.sandbox.namespace=sb",
		"--set-json", `agents=[{"name":"w","lifecycle":"sessions","tools":"all"}]`, "--namespace", "agents")
	if err != nil {
		t.Fatal(err)
	}
	var clusterRole, role, binding map[string]any
	env := map[string]string{}
	for _, d := range docs {
		switch {
		case d["kind"] == "ClusterRole" && dig(d, "metadata", "name") == "dispatcher-node-disk-agents":
			clusterRole = d
		case d["kind"] == "Role" && dig(d, "metadata", "name") == "dispatcher-lists-pods":
			role = d
		case d["kind"] == "RoleBinding" && dig(d, "metadata", "name") == "dispatcher-lists-pods":
			binding = d
		case d["kind"] == "Deployment" && dig(d, "metadata", "name") == "dispatcher":
			for _, c := range dig(d, "spec", "template", "spec", "containers").([]any) {
				for _, e := range dig(c.(map[string]any), "env").([]any) {
					m := e.(map[string]any)
					if v, ok := m["value"].(string); ok {
						env[m["name"].(string)] = v
					}
				}
			}
		}
	}
	if env["DISPATCHER_USAGE"] != "on" || env["DISPATCHER_USAGE_EVERY"] != "1m" || env["DISPATCHER_USAGE_SANDBOX"] != "sb" {
		t.Errorf("the dispatcher's settings: %v", env)
	}
	if _, ok := env["DISPATCHER_DISK_BELOW"]; ok {
		t.Error("the disk watch is on with the usage alone")
	}
	if clusterRole == nil {
		t.Fatal("no ClusterRole for the nodes")
	}
	b, _ := yaml.Marshal(clusterRole["rules"])
	want := "- apiGroups:\n    - \"\"\n  resources:\n    - nodes\n  verbs:\n    - get\n    - list\n- apiGroups:\n    - \"\"\n  resources:\n    - nodes/stats\n  verbs:\n    - get\n"
	if string(b) != want {
		t.Errorf("the ClusterRole's rules:\n%s", b)
	}
	if role == nil || binding == nil || dig(role, "metadata", "namespace") != "sb" || dig(binding, "metadata", "namespace") != "sb" {
		t.Fatalf("the sandbox's Role %v, binding %v", role, binding)
	}
	b, _ = yaml.Marshal(role["rules"])
	if string(b) != "- apiGroups:\n    - \"\"\n  resources:\n    - pods\n  verbs:\n    - list\n" {
		t.Errorf("the sandbox Role's rules:\n%s", b)
	}
	subj, _ := yaml.Marshal(binding["subjects"])
	if !strings.Contains(string(subj), "name: dispatcher\n") || !strings.Contains(string(subj), "namespace: agents") ||
		dig(binding, "roleRef", "name") != "dispatcher-lists-pods" {
		t.Errorf("the binding: %s %v", subj, binding["roleRef"])
	}
	// No sandbox: no Role, and no sandbox named.
	docs, err = helmTemplate(t, "--set", "dispatcher.usage.enabled=true", "--namespace", "agents")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		if dig(d, "metadata", "name") == "dispatcher-lists-pods" {
			t.Errorf("a %s with no sandbox", d["kind"])
		}
		b, _ := yaml.Marshal(d)
		if strings.Contains(string(b), "DISPATCHER_USAGE_SANDBOX") {
			t.Error("a sandbox named with none")
		}
	}
	for _, bad := range []string{"often", "0s"} {
		if _, err := helmTemplate(t, "--set", "dispatcher.usage.enabled=true", "--set", "dispatcher.usage.every="+bad); err == nil ||
			!strings.Contains(err.Error(), "dispatcher.usage.every") {
			t.Errorf("every %s rendered: %v", bad, err)
		}
	}
	// Unset: nothing of it, for the chart's values and every values file.
	_, here, _, _ := runtime.Caller(0)
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "*.yaml"))
	cases := [][]string{{"--set", "agent.sandbox.namespace=sb", "--set-json", `agents=[{"name":"w"}]`}}
	for _, f := range files {
		cases = append(cases, []string{"-f", f})
	}
	for _, args := range cases {
		for _, d := range renderBare(t, append([]string{"--set", "backup.repository=r"}, args...)...) {
			for _, part := range []string{"DISPATCHER_USAGE", "dispatcher-lists-pods", "nodes/stats"} {
				if strings.Contains(string(d), part) {
					t.Errorf("%v: the render has %s, though nothing asks for it", args, part)
				}
			}
		}
	}
}
