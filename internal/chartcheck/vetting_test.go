package chartcheck

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestR1_TheHarnessVettingRendersOnlyWhenAsked (ADR new-harness-vetting):
// with vetting on, the warm job reports by its own token as agent-warm,
// the dispatcher is told the vetting, and standing agents start from the
// warm tag; it is refused without the warm job or a lifecycle agent; off,
// none of it is rendered.
func TestR1_TheHarnessVettingRendersOnlyWhenAsked(t *testing.T) {
	base := []string{"--set", "agent.image=reg:5000/agent:1", "--set", "agent.warm.enabled=true", "--set", "agents[0].name=desk", "--set", "agents[0].interactive=true",
		"--set", "agents[1].name=lead", "--set", "agents[1].lifecycle=sessions", "--set", "agents[1].tools=all"}
	vet := append(append([]string{}, base...), "--set", "agent.harness.vetting.enabled=true", "--set", "agent.harness.vetting.agent=lead", "--set", "agent.harness.vetting.rows={smoke}")
	// The default rows run trials through the meter for trials.
	vetDefault := append(append([]string{}, base...), "--set", "agent.harness.vetting.enabled=true", "--set", "agent.harness.vetting.agent=lead")
	for _, c := range []struct {
		name string
		args []string
		on   bool
	}{{"off", base, false}, {"on", vet, true}} {
		docs, err := helmTemplate(t, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var warmEnv, dispEnv []map[string]any
		var standing string
		for _, d := range docs {
			name, _ := dig(d, "metadata", "name").(string)
			switch {
			case d["kind"] == "CronJob" && name == "agent-warm":
				warmEnv = envOf(dig(d, "spec", "jobTemplate").(map[string]any))
			case d["kind"] == "Deployment" && name == "dispatcher":
				dispEnv = envOf(d)
			case d["kind"] == "StatefulSet" && strings.Contains(name, "desk"):
				cs, _ := dig(d, "spec", "template", "spec", "containers").([]any)
				for _, x := range cs {
					if m, _ := x.(map[string]any); m["name"] == "agent" {
						standing, _ = m["image"].(string)
					}
				}
			}
		}
		has := func(env []map[string]any, k string) string {
			for _, e := range env {
				if e["name"] == k {
					return fmt.Sprint(e["value"])
				}
			}
			return ""
		}
		if got := has(warmEnv, "WARM_VETTING") == "1" && has(warmEnv, "AGENT_NAME") == "agent-warm"; got != c.on {
			t.Errorf("%s: the warm job's vetting and name: %v", c.name, warmEnv)
		}
		raw := has(dispEnv, "DISPATCHER_HARNESS_VETTING")
		if (raw != "") != c.on {
			t.Errorf("%s: DISPATCHER_HARNESS_VETTING %q", c.name, raw)
		}
		if c.on {
			var v map[string]any
			if json.Unmarshal([]byte(raw), &v) != nil || v["agent"] != "lead" || v["warmClass"] != "agent-warm" {
				t.Errorf("the dispatcher's vetting: %s", raw)
			}
		}
		if strings.HasSuffix(standing, ":warm") != c.on {
			t.Errorf("%s: a standing agent's image is %q", c.name, standing)
		}
	}
	for _, bad := range [][]string{
		{"--set", "agent.harness.vetting.enabled=true", "--set", "agent.harness.vetting.agent=lead"},
		append(append([]string{}, base...), "--set", "agent.harness.vetting.enabled=true", "--set", "agent.harness.vetting.agent=desk"),
		append(append([]string{}, vet...), "--set", "agent.harness.vetting.candidateTag=warm"),
		append(append([]string{}, vet...), "--set", "agent.harness.vetting.candidateTag=1"),
		vetDefault,
		append(append([]string{}, base...), "--set", "agent.harness.smallModel=Not A Model"),
	} {
		if _, err := helmTemplate(t, bad...); err == nil {
			t.Errorf("rendered: %v", bad)
		}
	}
}
