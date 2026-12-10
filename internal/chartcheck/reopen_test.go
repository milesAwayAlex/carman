package chartcheck

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestR2_AStandingPodIsToldWhatToOpenAtItsStart: a standing agent's pod is
// given whether its start opens again the sessions that were open, and
// how many at once (ADR new-reopen-at-start): on, three, as shipped; off
// and another number where the values say; a job's pod is given neither;
// a value that is not one is refused at the render.
func TestR2_AStandingPodIsToldWhatToOpenAtItsStart(t *testing.T) {
	env := func(args ...string) map[string]string {
		t.Helper()
		docs, err := helmTemplate(t, append([]string{"--set-json", diskAgents}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, d := range docs {
			name, _ := dig(d, "metadata", "name").(string)
			if name != "agent-platform" && name != "agent-j" {
				continue
			}
			b, _ := yaml.Marshal(d)
			s := string(b)
			for _, v := range []string{"AGENT_REOPEN_AT_START", "AGENT_REOPEN_AT_ONCE"} {
				if i := strings.Index(s, "name: "+v+"\n"); i >= 0 {
					rest := s[i:]
					j := strings.Index(rest, "value: ")
					got[name+" "+v] = strings.Trim(strings.TrimSpace(strings.SplitN(rest[j+len("value: "):], "\n", 2)[0]), `"'`)
				}
			}
		}
		return got
	}
	if got := env(); got["agent-platform AGENT_REOPEN_AT_START"] != "on" || got["agent-platform AGENT_REOPEN_AT_ONCE"] != "3" ||
		got["agent-j AGENT_REOPEN_AT_START"] != "" || got["agent-j AGENT_REOPEN_AT_ONCE"] != "" {
		t.Errorf("as shipped: %v", got)
	}
	if got := env("--set", "agent.reopen.atStart=false", "--set", "agent.reopen.atOnce=2"); got["agent-platform AGENT_REOPEN_AT_START"] != "off" || got["agent-platform AGENT_REOPEN_AT_ONCE"] != "2" {
		t.Errorf("turned off, two at once: %v", got)
	}
	for _, bad := range []string{"agent.reopen.atStart=maybe", "agent.reopen.atOnce=0", "agent.reopen.atOnce=many"} {
		if _, err := helmTemplate(t, "--set-json", diskAgents, "--set", bad); err == nil || !strings.Contains(err.Error(), "agent.reopen.") {
			t.Errorf("%s rendered: %v", bad, err)
		}
	}
}
