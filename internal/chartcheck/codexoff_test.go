package chartcheck

import (
	"strings"
	"testing"

	"carman/internal/harness"
)

// The tools of the seam's table that the requirements the chart lays
// switch off, as the check of the pinned Codex's tools reads them (ADR
// 0148, decision 9, condition 2): an entry under a deny rule loses the
// shell that is typed into, and the hosted search where a rule denies
// fetching; the refusal of an entry not in bypass switches none off. Read
// from the chart's own rendering, so that a change of it that the reading
// does not follow fails here and not only in a held pod.
func TestCodexRequirementsSwitchOff(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want map[string]string
	}{
		{"a rule on fetching", []string{"--set-json", `tiers={"work":{"model":"m"}}`, "--set-json", `agent.deniedTools=["WebFetch"]`,
			"--set-json", `agents=[{"name":"plain","routines":["x"],"tools":"all"},{"name":"lead","routines":["x"],"tools":"all","permissionMode":"auto"}]`},
			map[string]string{"plain.toml": "web__run web_search write_stdin", "_refused.toml": ""}},
		{"a rule on commands", []string{"--set-json", `agents=[{"name":"plain","routines":["x"],"tools":"all","permissions":{"deny":["Bash(git push *)"]}}]`},
			map[string]string{"plain.toml": "write_stdin"}},
	} {
		docs, err := helmTemplate(t, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var data map[string]any
		for _, d := range docs {
			if d["kind"] == "ConfigMap" {
				if md, _ := d["metadata"].(map[string]any); md["name"] == "agent-codex-requirements" {
					data, _ = d["data"].(map[string]any)
				}
			}
		}
		for key, want := range c.want {
			text, ok := data[key].(string)
			if !ok {
				t.Errorf("%s: the chart lays no %s among Codex's requirements (%d files)", c.name, key, len(data))
				continue
			}
			if got := strings.Join(harness.CodexSwitchedOff([]byte(text)), " "); got != want {
				t.Errorf("%s: %s switches off %q, not %q:\n%s", c.name, key, got, want, text)
			}
		}
	}
}
