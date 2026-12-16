package chartcheck

import (
	"fmt"
	"strings"
	"testing"
)

// finishedEverything renders every kind of Job template the chart has: the
// agents' (a job, a dispatched one, lifecycle sessions, a standing agent),
// the dreamer, the backup and the session tiers, the warm image, the tool
// cache, a watch and the dispatcher's own tasks.
var finishedEverything = []string{"--set", "backup.enabled=true", "--set", "backup.repository=r",
	"--set", "agent.sessionStorage=1Gi", "--set", "usage.enabled=true",
	"--set", "agent.warm.enabled=true", "--set", "agent.warm.repository=reg.example:5000/x",
	"--set-json", `dispatcher.watches=[{"name":"prices","cron":"*/30 * * * *","url":"https://example.com/p"}]`,
	"--set-json", tools,
	"--set-json", `agents=[{"name":"job","routines":["x"]},{"name":"later","routines":["x"],"dispatched":true,"schedule":"0 * * * *"},` +
		`{"name":"w","lifecycle":"sessions"},{"name":"desk","interactive":true}]`}

// TestR6_EveryJobIsKeptNoLongerThanTheInstallationKeepsFinishedRuns: every
// Job template the chart renders (each CronJob's, which the cluster, the
// dispatcher and the deploy script make Jobs from) carries a
// ttlSecondsAfterFinished, and none longer than agent.keepFinishedSeconds:
// a finished Job's pod keeps its image on the node for as long as it is
// kept, and a Job the dispatcher makes has no owner whose history limit
// would prune it. Each is the installation's value but for a watch's, an
// hour or less. The dispatcher is told the value, to hold what it makes
// to it. As shipped, with a value smaller than every template's own, and
// with one of a million seconds or more, which a template would print as
// 1.2096e+06 unless it says it as a whole number (ADR
// new-finished-pods-ttl).
func TestR6_EveryJobIsKeptNoLongerThanTheInstallationKeepsFinishedRuns(t *testing.T) {
	for _, keep := range []int{0, 43200, 600, 1209600} {
		args := append([]string{}, finishedEverything...)
		want := 259200 // the chart's own value
		if keep > 0 {
			want = keep
			// As a values file gives it: a number helm reads as a float.
			args = append(args, "--set-json", fmt.Sprintf("agent.keepFinishedSeconds=%d", keep))
		}
		docs, err := helmTemplate(t, args...)
		if err != nil {
			t.Fatalf("keep %d: %v", keep, err)
		}
		seen := map[string]bool{}
		told := false
		for _, d := range docs {
			kind, _ := d["kind"].(string)
			name, _ := dig(d, "metadata", "name").(string)
			var spec map[string]any
			switch kind {
			case "CronJob":
				spec, _ = dig(d, "spec", "jobTemplate", "spec").(map[string]any)
			case "Job":
				spec, _ = d["spec"].(map[string]any)
			case "Deployment":
				if name == "dispatcher" {
					for _, e := range envOf(d) {
						if e["name"] == "DISPATCHER_KEEP_FINISHED" {
							told = e["value"] == fmt.Sprint(want)
						}
					}
				}
				continue
			default:
				continue
			}
			seen[name] = true
			ttl, ok := spec["ttlSecondsAfterFinished"].(int)
			if !ok {
				// yaml.v3 reads 1.2096e+06 as a float: not what the API takes.
				t.Errorf("keep %d: %s %s has no ttlSecondsAfterFinished (%v): its finished pods would stay", keep, kind, name, spec["ttlSecondsAfterFinished"])
				continue
			}
			expect := want
			if strings.HasPrefix(name, "watch-") {
				expect = min(3600, want)
			}
			if ttl != expect {
				t.Errorf("keep %d: %s %s is kept %ds after it finishes, not %ds", keep, kind, name, ttl, expect)
			}
		}
		for _, n := range []string{"agent-job", "agent-later", "agent-w", "dreamer", "backup", "session-tier", "agent-warm", "tool-cache", "watch-prices", "agent-usage", "notify"} {
			if !seen[n] {
				t.Errorf("keep %d: no template %s in the render: the test no longer covers it", keep, n)
			}
		}
		if !told {
			t.Errorf("keep %d: the dispatcher is not told DISPATCHER_KEEP_FINISHED=%d", keep, want)
		}
	}
}

// envOf is the first container's environment of a Deployment.
func envOf(d map[string]any) []map[string]any {
	cs, _ := dig(d, "spec", "template", "spec", "containers").([]any)
	if len(cs) == 0 {
		return nil
	}
	c, _ := cs[0].(map[string]any)
	list, _ := c["env"].([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
