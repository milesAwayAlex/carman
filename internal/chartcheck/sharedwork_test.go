package chartcheck

import (
	"encoding/json"
	"strings"
	"testing"
)

// leading is a lifecycle agent with a shared work tree and one without
// (ADR new-lead-shared-tree).
const leading = `agents=[{"name":"lead","lifecycle":"sessions","tools":"all","sharedWork":"40Gi"},` +
	`{"name":"other","lifecycle":"sessions","tools":"all"}]`

// TestR6_ALifecycleAgentSharesAWorkTree: sharedWork on a lifecycle agent's
// entry makes one claim of its own, kept when the release goes, which its
// sessions' pods mount at ~/work, with the tree's root and pnpm's store
// there in their environment; another agent's pods mount nothing of it.
func TestR6_ALifecycleAgentSharesAWorkTree(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", leading,
		"--set", "sessions.volume.storageClass=local-path")
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, d := range docs {
		if str(d["kind"]) != "PersistentVolumeClaim" || !strings.HasPrefix(str(dig(d, "metadata", "name")), "shared-work-") {
			continue
		}
		claims++
		if name := str(dig(d, "metadata", "name")); name != "shared-work-lead" {
			t.Errorf("a shared work claim %s", name)
		}
		if got := str(dig(d, "metadata", "annotations", "helm.sh/resource-policy")); got != "keep" {
			t.Errorf("the claim's resource policy %q, want keep", got)
		}
		if got := str(dig(d, "spec", "resources", "requests", "storage")); got != "40Gi" {
			t.Errorf("the claim's size %q", got)
		}
		if got := str(dig(d, "spec", "storageClassName")); got != "local-path" {
			t.Errorf("the claim's class %q, want the sessions' volumes'", got)
		}
		if modes, _ := dig(d, "spec", "accessModes").([]any); len(modes) != 1 || modes[0] != "ReadWriteOnce" {
			t.Errorf("the claim's access modes %v", modes)
		}
	}
	if claims != 1 {
		t.Fatalf("%d shared work claims, want 1", claims)
	}
	seen := 0
	for _, p := range pods(docs) {
		var vols, mounts []string
		for _, v := range items(p.spec["volumes"]) {
			if c := str(dig(v, "persistentVolumeClaim", "claimName")); strings.HasPrefix(c, "shared-work-") {
				vols = append(vols, str(v["name"])+"="+c)
			}
		}
		var root, store string
		for _, c := range items(p.spec["containers"]) {
			for _, m := range items(c["volumeMounts"]) {
				if str(m["name"]) == "shared-work" {
					mounts = append(mounts, str(m["mountPath"])+":"+str(m["subPath"]))
				}
			}
			root, _ = env(c, "AGENT_SHARED_WORK")
			store, _ = env(c, "npm_config_store_dir")
		}
		switch {
		case strings.HasSuffix(p.where, "/agent-lead"):
			seen++
			if strings.Join(vols, " ") != "shared-work=shared-work-lead" || strings.Join(mounts, " ") != "/home/agent/work:" {
				t.Errorf("%s: volumes %v, mounts %v", p.where, vols, mounts)
			}
			if root != "/home/agent/work" || store != "/home/agent/work/.pnpm-store" {
				t.Errorf("%s: AGENT_SHARED_WORK %q, npm_config_store_dir %q", p.where, root, store)
			}
		default:
			if len(vols)+len(mounts) > 0 || root != "" {
				t.Errorf("%s mounts a shared work tree it was not given: %v %v %q", p.where, vols, mounts, root)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no pod of the agent with sharedWork")
	}
}

// TestR6_SharedWorkIsRefusedAmiss: the render fails, saying why, where
// sharedWork is on an entry that is not a lifecycle agent's sessions or
// is not a size.
func TestR6_SharedWorkIsRefusedAmiss(t *testing.T) {
	for name, c := range map[string]struct{ agents, says string }{
		"interactive": {`[{"name":"s","interactive":true,"sharedWork":"10Gi"}]`, "a job's words"},
		"a job":       {`[{"name":"j","schedule":"0 * * * *","sharedWork":"10Gi"}]`, "sharedWork is for an agent whose entry says lifecycle: sessions"},
		"attended":    {`[{"name":"d","lifecycle":"attended","tools":"all","sharedWork":"10Gi"}]`, "sharedWork is for an agent whose entry says lifecycle: sessions"},
		"no size":     {`[{"name":"l","lifecycle":"sessions","sharedWork":"lots"}]`, `sharedWork: "lots" is not a size`},
		"nothing":     {`[{"name":"l","lifecycle":"sessions","sharedWork":"0Gi"}]`, `is not a size`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", "agents="+c.agents)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the render: %v, want a failure saying %q", err, c.says)
			}
		})
	}
}

// TestR6_ASharedWorkClaimIsMountedOnlyByItsAgent: the Job policy admits a
// shared work claim to a session's Job only where the Job's agent, by its
// pod's label, is the one whose entry made it; with no entry naming
// sharedWork the policy carries none of it.
func TestR6_ASharedWorkClaimIsMountedOnlyByItsAgent(t *testing.T) {
	r := renderAdmission(t, "--set-json", leading)
	p := r.policies["jobs"]
	if p == nil {
		t.Fatal("no Job policy")
	}
	vars := map[string]string{}
	for _, v := range p.Spec.Variables {
		vars[v.Name] = v.Expression
	}
	var got map[string][]string
	if err := json.Unmarshal([]byte(vars["sharedWork"]), &got); err != nil {
		t.Fatalf("sharedWork %q: %v", vars["sharedWork"], err)
	}
	if len(got) != 1 || strings.Join(got["shared-work-lead"], ",") != "lead" {
		t.Errorf("the policy's shared work claims: %v", got)
	}
	if !strings.Contains(vars["sharedAgent"], `object.spec.template.metadata.labels["agent"]`) {
		t.Errorf("the Job's agent is not read from its pod's label: %s", vars["sharedAgent"])
	}
	// What the templates mount of it is what the policy admits.
	for cron, s := range r.crons {
		for _, v := range s.Volumes {
			if v.PersistentVolumeClaim == nil || !strings.HasPrefix(v.PersistentVolumeClaim.ClaimName, "shared-work-") {
				continue
			}
			if cron != "agent-lead" || v.PersistentVolumeClaim.ClaimName != "shared-work-lead" {
				t.Errorf("%s mounts %s", cron, v.PersistentVolumeClaim.ClaimName)
			}
		}
	}
	rule := false
	for _, v := range p.Spec.Validations {
		e := strings.Join(strings.Fields(v.Expression), " ")
		if strings.Contains(e, `variables.kind == "session" ? variables.claims.all(c, c.startsWith("session-")`) &&
			strings.Contains(e, "|| (c in variables.sharedWork && variables.sharedAgent in variables.sharedWork[c]))") {
			rule = true
		}
	}
	if !rule {
		t.Error("the policy does not hold a session's shared work claim to its agent")
	}
	for _, d := range renderBare(t, "--set-json", `agents=[{"name":"other","lifecycle":"sessions","tools":"all"}]`) {
		if strings.Contains(string(d), "sharedWork") || strings.Contains(string(d), "shared-work") {
			t.Errorf("with no entry naming sharedWork, the chart renders it: %.200s", d)
		}
	}
}
