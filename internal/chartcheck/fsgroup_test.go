package chartcheck

import (
	"slices"
	"strings"
	"testing"
)

// TestR6_AFileGroupIsGivenOnlyWhereTheVolumeIsNotYetItsGroups: every pod the
// chart renders with an fsGroup (a standing agent's, a job's, a dispatched
// job's and a lifecycle agent's template, which its sessions' Jobs are made
// from, the storage tiers' copies, the tool cache, the warm image, memory,
// the dispatcher's database, the proxy with renewals) says
// fsGroupChangePolicy OnRootMismatch, so that the kubelet does not give a
// large home's every file to the group again at every start, which holds
// the pod in Init for minutes. The Job policy admits it: only the tool
// cache's rule names the field, and holds it to what the template says.
func TestR6_AFileGroupIsGivenOnlyWhereTheVolumeIsNotYetItsGroups(t *testing.T) {
	docs, err := helmTemplate(t, "--namespace", "inst", "--set", "backup.enabled=true", "--set", "backup.repository=r",
		"--set-json", `agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]},`+
			`{"name":"later","routines":["x"],"dispatched":true,"schedule":"0 * * * *"},{"name":"w","lifecycle":"sessions"}]`,
		"--set-json", tools,
		"--set-json", `egress.credentials=[{"host":"a.example.com","key":"app"}]`,
		"--set-json", `egress.renewals=[{"key":"app","command":["x"]}]`,
		"--set", "agent.warm.enabled=true", "--set", "agent.warm.repository=reg.example:5000/x",
		"--set", "agent.warm.credential=basic", "--set", "agent.warm.secret=registry",
		"--set", "usage.enabled=true")
	if err != nil {
		t.Fatal(err)
	}
	var grouped []string
	for _, p := range pods(docs) {
		sc, _ := p.spec["securityContext"].(map[string]any)
		if _, ok := sc["fsGroup"]; !ok {
			if _, ok := sc["fsGroupChangePolicy"]; ok {
				t.Errorf("%s says fsGroupChangePolicy with no fsGroup", p.where)
			}
			continue
		}
		grouped = append(grouped, p.where)
		if got := str(sc["fsGroupChangePolicy"]); got != "OnRootMismatch" {
			t.Errorf("%s has fsGroup %v and fsGroupChangePolicy %q, want OnRootMismatch", p.where, sc["fsGroup"], got)
		}
	}
	for _, want := range []string{"StatefulSet/agent-desk", "CronJob/agent-job", "CronJob/agent-later", "CronJob/agent-w",
		"CronJob/tool-cache", "CronJob/agent-warm", "StatefulSet/cmem", "StatefulSet/dispatcher-db", "Deployment/egress"} {
		if !slices.Contains(grouped, want) {
			t.Errorf("%s has no fsGroup, or is not rendered; pods with one: %v", want, grouped)
		}
	}
	tiers := 0
	for _, w := range grouped {
		if strings.HasPrefix(w, "CronJob/session-") {
			tiers++
		}
	}
	if tiers < 2 {
		t.Errorf("the storage tiers' templates with an fsGroup: %d; pods with one: %v", tiers, grouped)
	}

	// The Job policy: a session's or a job's pod is not held to the field;
	// the tool cache's is held to the template's word.
	named := 0
	for _, d := range docs {
		if str(d["kind"]) != "ValidatingAdmissionPolicy" {
			continue
		}
		for _, v := range items(dig(d, "spec", "validations")) {
			e := str(v["expression"])
			if !strings.Contains(e, "fsGroupChangePolicy") {
				continue
			}
			named++
			if !strings.HasPrefix(e, `variables.account != "tool-cache"`) ||
				!strings.Contains(e, `variables.spec.securityContext.fsGroupChangePolicy == "OnRootMismatch"`) {
				t.Errorf("a rule of %s names fsGroupChangePolicy other than as the tool cache's template says it: %s", dig(d, "metadata", "name"), e)
			}
		}
	}
	if named != 1 {
		t.Errorf("%d rules name fsGroupChangePolicy, want the tool cache's alone", named)
	}
}
