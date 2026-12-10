package chartcheck

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestR6_BuildSlotsReachTheDispatcherAndEveryAgentPod: agent.buildSlots
// gives the dispatcher how many slots, the lease, the longest hold and the
// mode (record as shipped), and
// every agent's pod (a standing agent's, a lifecycle agent's sessions', a
// job's) the count, its node, how long to wait for an unreachable
// dispatcher and through its outage, and the heap's bound (ADR new-build-slots); a count of 0, or
// no dispatcher, gives nothing of it; values that are not what they say
// are refused at the render.
func TestR6_BuildSlotsReachTheDispatcherAndEveryAgentPod(t *testing.T) {
	docs, err := helmTemplate(t, "--set-json", diskAgents, "--set", "agent.buildSlots.maxHold=90m")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, d := range docs {
		name, _ := dig(d, "metadata", "name").(string)
		b, _ := yaml.Marshal(d)
		s := string(b)
		switch name {
		case "dispatcher":
			if d["kind"] != "Deployment" {
				continue
			}
			for _, want := range []string{"name: DISPATCHER_BUILD_SLOTS\n", `value: "2"`, "name: DISPATCHER_BUILD_SLOT_LEASE\n", "value: 90s", "name: DISPATCHER_BUILD_SLOT_MAX_HOLD\n", "value: 90m",
				"name: DISPATCHER_BUILD_SLOT_MODE\n", "value: record"} {
				if !strings.Contains(s, want) {
					t.Errorf("the dispatcher lacks %s", want)
				}
			}
			seen[name] = true
		case "agent-platform", "agent-w", "agent-j":
			for _, want := range []string{"name: AGENT_BUILD_SLOTS\n", "name: AGENT_NODE\n", "fieldPath: spec.nodeName", "name: BUILD_SLOT_UNREACHABLE\n", "value: 30s", "name: BUILD_SLOT_OUTAGE\n", "value: 10m", "name: BUILD_SLOT_NODE_HEAP\n", `value: "3072"`} {
				if !strings.Contains(s, want) {
					t.Errorf("%s lacks %s", name, want)
				}
			}
			seen[name] = true
		}
	}
	for _, n := range []string{"dispatcher", "agent-platform", "agent-w", "agent-j"} {
		if !seen[n] {
			t.Errorf("%s not rendered", n)
		}
	}
	for _, args := range [][]string{{"--set", "agent.buildSlots.count=0"}, {"--set", "dispatcher.enabled=false"}} {
		docs, err := helmTemplate(t, append([]string{"--set-json", diskAgents}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			b, _ := yaml.Marshal(d)
			if strings.Contains(string(b), "BUILD_SLOT") {
				t.Errorf("%v: %v has build slots", args, dig(d, "metadata", "name"))
			}
		}
	}
	for _, bad := range []string{"agent.buildSlots.count=two", "agent.buildSlots.count=-1", "agent.buildSlots.count=1.5", "agent.buildSlots.lease=5s", "agent.buildSlots.mode=sometimes", "agent.buildSlots.outage=long",
		"agent.buildSlots.lease=forever", "agent.buildSlots.maxHold=long", "agent.buildSlots.unreachable=30", "agent.buildSlots.nodeHeapMiB=3G"} {
		if _, err := helmTemplate(t, "--set-json", diskAgents, "--set", bad); err == nil || !strings.Contains(err.Error(), "agent.buildSlots.") {
			t.Errorf("%s rendered: %v", bad, err)
		}
	}
}
