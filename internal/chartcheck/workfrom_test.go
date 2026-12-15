package chartcheck

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// directing is a standing agent, an attended one that shares its work tree,
// and an attended one that does not (ADR 0119).
const directing = `agents=[{"name":"platform","interactive":true},` +
	`{"name":"director","lifecycle":"attended","tools":"all","workFrom":"platform"},` +
	`{"name":"studio","lifecycle":"attended","tools":"all"}]`

// TestR2_AnAttendedAgentSharesAStandingWorkTree: an attended entry with
// workFrom: AGENT mounts that standing agent's home claim, its work
// tree read-write at the path it has there, its transcripts and its
// conversations on Codex (ADR 0148) read-only,
// and the dispatcher counts the tree among the agent's directories; an
// entry without the word mounts nothing of it. The default attended agent
// is given to the dispatcher (ADR 0119).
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
			if !slices.Equal(mounts, []string{"/home/agent/work:work", "/var/lib/agent/standing/projects:.claude/projects:ro",
				"/var/lib/agent/standing/codex-sessions:.codex/sessions:ro"}) {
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
// attended agent (ADR 0119).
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
// the transcripts and Codex's conversations read-only, never as a device; to a Job of another kind,
// a home only for the backup's account, and read-only (reviews of ADR
// 0119's slice 1). The map it holds is exactly what the
// templates mount.
func TestR6_AStandingHomeIsMountedOnlyByItsWorkFromAgent(t *testing.T) {
	r := renderAdmission(t, "--set-json", directing)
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
	if len(got) != 1 || !slices.Equal(got["home-agent-platform-0"], []string{"director"}) {
		t.Errorf("the policy's standing homes: %v", got)
	}
	// What the agents' templates mount of a standing home, by agent (the
	// backup's mounts every home, as a Job of another kind).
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
	var claimRule, backupOnly, mountRule, readOnly bool
	for _, v := range p.Spec.Validations {
		e := strings.Join(strings.Fields(v.Expression), " ")
		if strings.Contains(e, `variables.kind == "session" ? variables.claims.all(c, c.startsWith("session-")`) &&
			strings.Contains(e, "|| (c in variables.workFrom && variables.agent in variables.workFrom[c]))") {
			claimRule = true
		}
		if strings.Contains(e, `&& (!c.startsWith("home-agent-") || variables.account == "backup"))`) {
			backupOnly = true
		}
		if strings.Contains(e, `variables.kind != "session" || variables.workVolumes.size() == 0`) &&
			strings.Contains(e, `c.volumeDevices.all(d, !(d.name in variables.workVolumes))`) &&
			strings.Contains(e, `!has(m.subPathExpr) && has(m.subPath)`) &&
			strings.Contains(e, `m.subPath == "work" || ((m.subPath == ".claude/projects" || m.subPath == ".codex/sessions") && has(m.readOnly) && m.readOnly)`) {
			mountRule = true
		}
		if strings.Contains(e, `variables.kind == "session" || variables.homeVolumes.size() == 0`) &&
			strings.Contains(e, `c.volumeDevices.all(d, !(d.name in variables.homeVolumes))`) &&
			strings.Contains(e, `!(m.name in variables.homeVolumes) || (has(m.readOnly) && m.readOnly)`) {
			readOnly = true
		}
	}
	if !strings.Contains(vars["homeVolumes"], `claimName.startsWith('home-agent-')`) {
		t.Errorf("the Job's volumes of a standing home: %s", vars["homeVolumes"])
	}
	if !claimRule || !backupOnly || !mountRule || !readOnly {
		t.Errorf("the policy's rules: a session's claims by agent %v, homes for the backup's account only %v, the mounts' shape %v, homes read-only in other Jobs %v", claimRule, backupOnly, mountRule, readOnly)
	}
}

// TestR6_WithoutWorkFromThePolicyIsAsBefore: where no entry names
// workFrom, the Job policy carries none of its parts, so that it renders
// as before for the repository's own values and an installation like the
// owner's (review S1 of slice 1); the server's dry run proves the parts
// where an entry names it. And with no policy at all, workFrom is refused.
func TestR6_WithoutWorkFromThePolicyIsAsBefore(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no values files: %v", err)
	}
	cases := [][]string{{"--set-json", `agents=[{"name":"platform","interactive":true},{"name":"w","lifecycle":"sessions"},` +
		`{"name":"studio","lifecycle":"attended","tools":"all","addsItems":2},{"name":"q","takesMessages":true,"writtenBy":["studio"]}]`,
		"--set", "dispatcher.queue.enabled=true", "--set", "dispatcher.queue.agent=q"}}
	for _, f := range files {
		cases = append(cases, []string{"-f", f})
	}
	seen := 0
	for _, args := range cases {
		docs := renderBare(t, append([]string{"--set", "backup.enabled=true", "--set", "backup.repository=r"}, args...)...)
		for _, d := range docs {
			var o admission
			if yaml.Unmarshal(d, &o) != nil || o.Kind != "ValidatingAdmissionPolicy" {
				continue
			}
			seen++
			// Nor, with no entry naming account: or node directories of its
			// own, the parts that hold them to an agent.
			for _, part := range []string{"workFrom", "workVolumes", "homeVolumes", `startsWith("home-agent-")`, "volumeDevices", "variables.agent", "Held", "heldFor"} {
				if strings.Contains(string(d), part) {
					t.Errorf("%v: policy %s has %s, though no entry names workFrom, account: or hostPaths", args, o.Metadata.Name, part)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no policy rendered in any case")
	}
	// The same check finds the parts where an entry names workFrom.
	found := false
	for _, d := range renderBare(t, "--set", "backup.enabled=true", "--set", "backup.repository=r", "--set-json", directing) {
		var o admission
		if yaml.Unmarshal(d, &o) != nil || o.Kind != "ValidatingAdmissionPolicy" || !strings.HasPrefix(o.Metadata.Name, "dispatcher-jobs") {
			continue
		}
		found = true
		if !strings.Contains(string(d), "workVolumes") {
			t.Errorf("with workFrom, policy %s has no workVolumes", o.Metadata.Name)
		}
	}
	if !found {
		t.Error("with workFrom, no Job policy is rendered")
	}
	_, err = helmTemplate(t, "--set", "sessions.deletePolicy=false", "--set-json", directing)
	if err == nil || !strings.Contains(err.Error(), "workFrom needs the dispatcher's Job policy") {
		t.Errorf("workFrom with no Job policy: %v", err)
	}
}

// TestR6_AWorkFromAgentsGoCacheReachesItsSupervisor: Go's caches named in
// the env of an attended entry with workFrom (under the shared work tree,
// ADR 0128) are in its pods' container environment beside the
// caches' bound, where the session's supervisor reads both to trim the
// cache (ADR 0124) and the harness's builds take them; the standing agent
// whose tree it is is not given them.
func TestR6_AWorkFromAgentsGoCacheReachesItsSupervisor(t *testing.T) {
	agents := `agents=[{"name":"platform","interactive":true},` +
		`{"name":"director","lifecycle":"attended","tools":"all","workFrom":"platform",` +
		`"env":{"GOCACHE":"/home/agent/work/.cache/go-build","GOMODCACHE":"/home/agent/work/.cache/go-mod"}}]`
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", agents, "--set", "agent.caches.bound=8Gi")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range pods(docs) {
		director := strings.HasSuffix(p.where, "/agent-director")
		standing := strings.HasSuffix(p.where, "/agent-platform")
		if !director && !standing {
			continue
		}
		for _, c := range items(p.spec["containers"]) {
			env := map[string]string{}
			for _, e := range items(c["env"]) {
				env[str(e["name"])] = str(e["value"])
			}
			if env["AGENT_CACHE_BOUND"] == "" {
				continue
			}
			seen[p.where] = true
			switch {
			case director && (env["GOCACHE"] != "/home/agent/work/.cache/go-build" || env["GOMODCACHE"] != "/home/agent/work/.cache/go-mod"):
				t.Errorf("%s: GOCACHE %q GOMODCACHE %q beside the bound", p.where, env["GOCACHE"], env["GOMODCACHE"])
			case standing && (env["GOCACHE"] != "" || env["GOMODCACHE"] != ""):
				t.Errorf("%s: the standing agent was given the director's caches", p.where)
			}
		}
	}
	if len(seen) < 2 {
		t.Fatalf("pods with the caches' bound: %v", seen)
	}
}
