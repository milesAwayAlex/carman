package chartcheck

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// directing is a standing agent, an attended one that shares its work tree,
// and an attended one that does not (ADR new-attended-director).
const directing = `agents=[{"name":"platform","interactive":true},` +
	`{"name":"director","lifecycle":"attended","tools":"all","workFrom":"platform"},` +
	`{"name":"studio","lifecycle":"attended","tools":"all"}]`

// TestR2_AnAttendedAgentSharesAStandingWorkTree: an attended entry with
// workFrom: AGENT mounts that standing agent's home claim twice, its work
// tree read-write at the path it has there and its transcripts read-only,
// and the dispatcher counts the tree among the agent's directories; an
// entry without the word mounts nothing of it. The default attended agent
// is given to the dispatcher (ADR new-attended-director).
func TestR2_AnAttendedAgentSharesAStandingWorkTree(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", directing,
		"--set", "sessions.attended.default=studio")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, p := range pods(docs) {
		var claims []string
		for _, v := range items(p.spec["volumes"]) {
			if c := str(dig(v, "persistentVolumeClaim", "claimName")); strings.HasPrefix(c, "home-") {
				claims = append(claims, str(v["name"])+"="+c)
			}
		}
		var mounts []string
		for _, c := range items(p.spec["containers"]) {
			for _, m := range items(c["volumeMounts"]) {
				if str(m["name"]) == "work-from" {
					ro, _ := m["readOnly"].(bool)
					mounts = append(mounts, str(m["mountPath"])+":"+str(m["subPath"])+map[bool]string{true: ":ro", false: ""}[ro])
				}
			}
		}
		switch {
		case strings.HasSuffix(p.where, "/agent-director"):
			seen++
			if !slices.Equal(claims, []string{"work-from=home-agent-platform-0"}) {
				t.Errorf("%s: claims %v", p.where, claims)
			}
			if !slices.Equal(mounts, []string{"/home/agent/work:work", "/var/lib/agent/standing/projects:.claude/projects:ro"}) {
				t.Errorf("%s: mounts of the standing home %v", p.where, mounts)
			}
		case strings.HasSuffix(p.where, "/agent-studio"):
			if len(claims)+len(mounts) > 0 {
				t.Errorf("%s mounts a standing home without workFrom: %v %v", p.where, claims, mounts)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no pod of the agent with workFrom")
	}
	env := map[string]string{}
	for _, p := range pods(docs) {
		if !strings.HasSuffix(p.where, "Deployment/dispatcher") {
			continue
		}
		for _, c := range items(p.spec["containers"]) {
			for _, e := range items(c["env"]) {
				env[str(e["name"])] = str(e["value"])
			}
		}
	}
	var dirs map[string][]string
	if err := json.Unmarshal([]byte(env["DISPATCHER_ATTENDED_AGENTS"]), &dirs); err != nil {
		t.Fatalf("DISPATCHER_ATTENDED_AGENTS %q: %v", env["DISPATCHER_ATTENDED_AGENTS"], err)
	}
	if !slices.Equal(dirs["director"], []string{"/home/agent/work"}) || len(dirs["studio"]) != 0 {
		t.Errorf("the attended agents' directories: %v", dirs)
	}
	if env["DISPATCHER_ATTENDED_DEFAULT"] != "studio" {
		t.Errorf("the default: %q", env["DISPATCHER_ATTENDED_DEFAULT"])
	}
}

// TestR2_WorkFromAndTheDefaultAreRefusedAmiss: the render fails, saying
// why, where workFrom is on an entry that is not attended or names an
// agent that is not a standing one, and where the default is not an
// attended agent (ADR new-attended-director).
func TestR2_WorkFromAndTheDefaultAreRefusedAmiss(t *testing.T) {
	for name, c := range map[string]struct{ agents, def, says string }{
		"not attended": {`[{"name":"platform","interactive":true},{"name":"w","lifecycle":"sessions","workFrom":"platform"}]`, "",
			"workFrom is for an attended agent"},
		"a job's work": {`[{"name":"j","schedule":"0 * * * *"},{"name":"d","lifecycle":"attended","tools":"all","workFrom":"j"}]`, "",
			`"j" is not one`},
		"nobody's": {`[{"name":"d","lifecycle":"attended","tools":"all","workFrom":"gone"}]`, "",
			`"gone" is not one`},
		"a default not attended": {`[{"name":"platform","interactive":true},{"name":"d","lifecycle":"attended","tools":"all"}]`, "platform",
			"sessions.attended.default"},
	} {
		t.Run(name, func(t *testing.T) {
			args := []string{"--set", "dispatcher.enabled=true", "--set-json", "agents=" + c.agents}
			if c.def != "" {
				args = append(args, "--set", "sessions.attended.default="+c.def)
			}
			_, err := helmTemplate(t, args...)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the render: %v, want a failure saying %q", err, c.says)
			}
		})
	}
}

// TestR6_AStandingHomeIsMountedOnlyByItsWorkFromAgent: the Job policy
// admits a standing agent's home claim to a session's Job only where the
// Job's agent is one whose workFrom names it, and only as the work tree or
// the transcripts read-only (review S1 of ADR new-attended-director); with
// no workFrom anywhere, to no session's Job. The map it holds is exactly
// what the templates mount.
func TestR6_AStandingHomeIsMountedOnlyByItsWorkFromAgent(t *testing.T) {
	for name, c := range map[string]struct {
		agents string
		want   map[string][]string
	}{
		"one":  {strings.TrimPrefix(directing, "agents="), map[string][]string{"home-agent-platform-0": {"director"}}},
		"none": {`[{"name":"platform","interactive":true},{"name":"studio","lifecycle":"attended","tools":"all"}]`, map[string][]string{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := renderAdmission(t, "--set-json", "agents="+c.agents)
			p := r.policies["jobs"]
			if p == nil {
				t.Fatal("no Job policy")
			}
			vars := map[string]string{}
			for _, v := range p.Spec.Variables {
				vars[v.Name] = v.Expression
			}
			var got map[string][]string
			if err := json.Unmarshal([]byte(vars["workFrom"]), &got); err != nil {
				t.Fatalf("workFrom %q: %v", vars["workFrom"], err)
			}
			if len(got) != len(c.want) || !slices.Equal(got["home-agent-platform-0"], c.want["home-agent-platform-0"]) {
				t.Errorf("the policy's standing homes: %v, want %v", got, c.want)
			}
			// What the agents' templates mount of a standing home, by agent
			// (the backup's mounts every home, as a Job of another kind).
			mounted := map[string][]string{}
			for cron, s := range r.crons {
				if !strings.HasPrefix(cron, "agent-") {
					continue
				}
				for _, v := range s.Volumes {
					if v.PersistentVolumeClaim != nil && strings.HasPrefix(v.PersistentVolumeClaim.ClaimName, "home-agent-") {
						mounted[v.PersistentVolumeClaim.ClaimName] = append(mounted[v.PersistentVolumeClaim.ClaimName], strings.TrimPrefix(cron, "agent-"))
					}
				}
			}
			if len(mounted) != len(got) || !slices.Equal(mounted["home-agent-platform-0"], got["home-agent-platform-0"]) {
				t.Errorf("the templates mount %v, the policy admits %v", mounted, got)
			}
			if !strings.Contains(vars["agent"], `object.spec.template.metadata.labels["agent"]`) {
				t.Errorf("the Job's agent is not read from its pod's label: %s", vars["agent"])
			}
			var claimRule, mountRule bool
			for _, v := range p.Spec.Validations {
				e := strings.Join(strings.Fields(v.Expression), " ")
				if strings.Contains(e, "variables.claims.all") &&
					strings.Contains(e, `variables.kind == "session" ? variables.claims.all(c, c.startsWith("session-")`) &&
					strings.Contains(e, "(c in variables.workFrom && variables.agent in variables.workFrom[c])") {
					claimRule = true
				}
				if strings.Contains(e, `variables.kind != "session" || variables.workVolumes.size() == 0`) &&
					strings.Contains(e, `!has(m.subPathExpr) && has(m.subPath)`) &&
					strings.Contains(e, `m.subPath == "work" || (m.subPath == ".claude/projects" && has(m.readOnly) && m.readOnly)`) {
					mountRule = true
				}
			}
			if !claimRule || !mountRule {
				t.Errorf("the policy's rules: a session's claims by agent %v, the mounts' shape %v", claimRule, mountRule)
			}
		})
	}
}
