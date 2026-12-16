package chartcheck

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// diskAgents: a standing agent, a lifecycle agent whose sessions share the
// caches, and a job.
const diskAgents = `agents=[{"name":"platform","interactive":true},{"name":"w","lifecycle":"sessions","tools":"all"},{"name":"j","routines":["x"]}]`

// TestR6_BoundedCachesAndTheDiskWatchRenderNothingUnset: with
// agent.caches.bound and dispatcher.disk.enabled unset, nothing of either
// is in the render, for the chart's own values, every values file here and
// an installation with every kind of agent: the render is as it was before
// them (ADR 0124).
func TestR6_BoundedCachesAndTheDiskWatchRenderNothingUnset(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no values files: %v", err)
	}
	cases := [][]string{{"--set-json", diskAgents, "--set", "sessions.cache.storage=20Gi"}}
	for _, f := range files {
		cases = append(cases, []string{"-f", f})
	}
	for _, args := range cases {
		for _, d := range renderBare(t, append([]string{"--set", "backup.repository=r"}, args...)...) {
			for _, part := range []string{"AGENT_CACHE_", "DISPATCHER_DISK_", "dispatcher-node-disk", "nodes/stats"} {
				if strings.Contains(string(d), part) {
					t.Errorf("%v: the render has %s, though nothing asks for it", args, part)
				}
			}
		}
	}
}

// TestR6_BoundedCachesReachEveryAgentPod: agent.caches.bound gives every
// agent's pod the bound, how long nothing is touched and how often (a
// standing agent's, a lifecycle agent's sessions', a job's), and a bound or
// a duration that is not one is refused at the render.
func TestR6_BoundedCachesReachEveryAgentPod(t *testing.T) {
	docs, err := helmTemplate(t, "--set-json", diskAgents, "--set", "agent.caches.bound=4Gi", "--set", "agent.caches.keep=90m")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, d := range docs {
		name, _ := dig(d, "metadata", "name").(string)
		if name != "agent-platform" && name != "agent-w" && name != "agent-j" {
			continue
		}
		b, _ := yaml.Marshal(d)
		s := string(b)
		if strings.Contains(s, "name: AGENT_CACHE_BOUND\n") && strings.Contains(s, "value: 4Gi") && strings.Contains(s, "value: 90m") && strings.Contains(s, "name: AGENT_CACHE_EVERY") {
			seen[name] = true
		}
	}
	for _, n := range []string{"agent-platform", "agent-w", "agent-j"} {
		if !seen[n] {
			t.Errorf("%s has no bound on its caches", n)
		}
	}
	for _, bad := range [][]string{{"agent.caches.bound=lots"}, {"agent.caches.bound=4Gi", "agent.caches.every=60"}, {"agent.caches.bound=4GB"},
		{"agent.caches.bound=0Gi"}, {"agent.caches.bound=0.0Mi"}, {"agent.caches.bound=4Gi", "agent.caches.keep=0s"}, {"agent.caches.bound=4Gi", "agent.caches.every=0m0s"}} {
		args := []string{"--set-json", diskAgents}
		for _, b := range bad {
			args = append(args, "--set", b)
		}
		if _, err := helmTemplate(t, args...); err == nil || !strings.Contains(err.Error(), "agent.caches.") {
			t.Errorf("%v rendered: %v", bad, err)
		}
	}
}

// TestR10_TheDiskWatchIsGivenReadingAndNoMore: dispatcher.disk.enabled
// gives the dispatcher its lines and how often it reads, and a ClusterRole
// of reading the nodes and their kubelets' stats, bound to its account,
// named for the namespace: nothing else, and not the node proxy, which
// would let it run commands in the node's pods. Lines that are not sizes
// are refused.
func TestR10_TheDiskWatchIsGivenReadingAndNoMore(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--namespace", "agents")
	if err != nil {
		t.Fatal(err)
	}
	var role, binding map[string]any
	env := map[string]string{}
	for _, d := range docs {
		switch {
		case d["kind"] == "ClusterRole" && dig(d, "metadata", "name") == "dispatcher-node-disk-agents":
			role = d
		case d["kind"] == "ClusterRoleBinding" && dig(d, "metadata", "name") == "dispatcher-node-disk-agents":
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
	if env["DISPATCHER_DISK_BELOW"] != "25Gi,15Gi" || env["DISPATCHER_DISK_EVERY"] != "5m" || env["DISPATCHER_DISK_AFTER"] != "1h" {
		t.Errorf("the dispatcher's settings: %q %q %q", env["DISPATCHER_DISK_BELOW"], env["DISPATCHER_DISK_EVERY"], env["DISPATCHER_DISK_AFTER"])
	}
	if role == nil || binding == nil {
		t.Fatalf("role %v binding %v", role != nil, binding != nil)
	}
	b, _ := yaml.Marshal(role["rules"])
	want := "- apiGroups:\n    - \"\"\n  resources:\n    - nodes\n  verbs:\n    - get\n    - list\n- apiGroups:\n    - \"\"\n  resources:\n    - nodes/stats\n  verbs:\n    - get\n"
	if string(b) != want {
		t.Errorf("the ClusterRole's rules:\n%s\nwant:\n%s", b, want)
	}
	subj, _ := yaml.Marshal(binding["subjects"])
	if !strings.Contains(string(subj), "name: dispatcher\n") || !strings.Contains(string(subj), "namespace: agents") ||
		dig(binding, "roleRef", "name") != "dispatcher-node-disk-agents" {
		t.Errorf("the binding: %s %v", subj, binding["roleRef"])
	}
	for _, bad := range []string{`["25 GiB"]`, `[]`, `["25Gi", "0Gi"]`} {
		if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set-json", "dispatcher.disk.below="+bad); err == nil || !strings.Contains(err.Error(), "dispatcher.disk.below") {
			t.Errorf("below %s rendered: %v", bad, err)
		}
	}
	if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.every=0s"); err == nil || !strings.Contains(err.Error(), "dispatcher.disk.every") {
		t.Errorf("every 0s rendered: %v", err)
	}
	// The first line told after dispatcher.disk.after (ADR 0124): 0s
	// tells at once; what is no duration is refused.
	for _, zero := range []string{"0s", "0"} {
		docs, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.after="+zero)
		if err != nil {
			t.Errorf("after %s: %v", zero, err)
			continue
		}
		found := false
		for _, d := range docs {
			if d["kind"] != "Deployment" || dig(d, "metadata", "name") != "dispatcher" {
				continue
			}
			for _, c := range dig(d, "spec", "template", "spec", "containers").([]any) {
				for _, e := range dig(c.(map[string]any), "env").([]any) {
					m := e.(map[string]any)
					found = found || (m["name"] == "DISPATCHER_DISK_AFTER" && m["value"] == zero)
				}
			}
		}
		if !found {
			t.Errorf("after %s is not given to the dispatcher as it is", zero)
		}
	}
	if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.after=an hour"); err == nil || !strings.Contains(err.Error(), "dispatcher.disk.after") {
		t.Errorf("after 'an hour' rendered: %v", err)
	}
}
