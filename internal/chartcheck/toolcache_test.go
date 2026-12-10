package chartcheck

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"carman/internal/dispatch/kube"
	"carman/internal/toolcache"
)

// tools lists two tools for the tool cache (ADR 0123).
const tools = `toolCache.tools=[{"name":"tool","repository":"acme/tool","tag":"tool-v{version}",` +
	`"assets":{"amd64":"tool-linux-amd64","arm64":"tool-linux-arm64"},"checksums":"SHA256SUMS","smoke":["--version"],"minAge":"1h"},` +
	`{"name":"other","repository":"acme/other","tag":"v{version}","assets":{"arm64":"other"},"checksums":"sums.txt","smoke":["version"],"pin":"1.2.0"}]`

// toolAgents: a job, a dispatched job, a lifecycle agent, a standing agent,
// and a job that says no.
const toolAgents = `agents=[{"name":"job","routines":["x"]},{"name":"later","routines":["x"],"dispatched":true,"schedule":"0 * * * *"},` +
	`{"name":"w","lifecycle":"sessions"},{"name":"desk","interactive":true},{"name":"quiet","routines":["x"],"toolCache":false}]`

// TestR3_NoToolNoChange: with no tool listed, nothing of the tool cache is
// rendered, and no other toolCache value changes a byte of the render.
func TestR3_NoToolNoChange(t *testing.T) {
	for name, args := range map[string][]string{
		"as shipped":    nil,
		"agents":        {"--set-json", toolAgents, "--set", "agent.sessionStorage=1Gi"},
		"no dispatcher": {"--set", "dispatcher.enabled=false", "--set-json", toolAgents},
	} {
		t.Run(name, func(t *testing.T) {
			plain := bytes.Join(renderBare(t, args...), []byte("\n---\n"))
			for _, word := range []string{"tool-cache", "AGENT_TOOLS", "toolCache"} {
				if bytes.Contains(plain, []byte(word)) {
					t.Errorf("with no tool, the render says %s", word)
				}
			}
			other := bytes.Join(renderBare(t, append(slices.Clone(args), "--set-json", "toolCache.tools=[]", "--set", "toolCache.schedule=1 2 * * *",
				"--set", "toolCache.dispatched=false", "--set", "toolCache.mountPath=/x", "--set", "toolCache.volume.size=9Gi", "--set", "toolCache.api=https://h.example")...), []byte("\n---\n"))
			if !bytes.Equal(plain, other) {
				t.Error("with no tool, other toolCache values change the render")
			}
		})
	}
}

// mountsOf gives a pod's mounts of the volume NAME, as PATH or PATH:ro,
// container by container.
func mountsOf(p pod, volume string) map[string][]string {
	out := map[string][]string{}
	for _, c := range append(items(p.spec["initContainers"]), items(p.spec["containers"])...) {
		for _, m := range items(c["volumeMounts"]) {
			if str(m["name"]) == volume {
				ro, _ := m["readOnly"].(bool)
				out[str(c["name"])] = append(out[str(c["name"])], str(m["mountPath"])+map[bool]string{true: ":ro"}[ro])
			}
		}
	}
	return out
}

// TestR3_AgentsMountTheToolCacheReadOnly: with tools listed, every agent's
// pod (job, dispatched job, a lifecycle agent's template, which its
// sessions' Jobs are made from, and a standing pod) mounts the tool cache's
// claim read-only, the claim and the mount, and is told the tools' names;
// an entry with toolCache: false and the platform's own templates have
// none of it. Only the tool cache's own place container mounts it to write.
func TestR3_AgentsMountTheToolCacheReadOnly(t *testing.T) {
	docs, err := helmTemplate(t, "--set-json", tools, "--set-json", toolAgents, "--set", "usage.enabled=true")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range pods(docs) {
		var claims []string
		for _, v := range items(p.spec["volumes"]) {
			if str(dig(v, "persistentVolumeClaim", "claimName")) == "tool-cache" {
				ro, _ := dig(v, "persistentVolumeClaim", "readOnly").(bool)
				claims = append(claims, str(v["name"])+map[bool]string{true: ":ro"}[ro])
			}
		}
		mounts := mountsOf(p, "tool-cache")
		var names string
		for _, c := range items(p.spec["containers"]) {
			if v, ok := env(c, "AGENT_TOOLS"); ok {
				names = v
				if d, _ := env(c, "AGENT_TOOLS_DIR"); d != "/opt/agent-tools" {
					t.Errorf("%s: AGENT_TOOLS_DIR %q", p.where, d)
				}
			}
		}
		switch p.where {
		case "CronJob/agent-job", "CronJob/agent-later", "CronJob/agent-w", "StatefulSet/agent-desk":
			seen[p.where] = true
			if !slices.Equal(claims, []string{"tool-cache:ro"}) || len(mounts) != 1 || !slices.Equal(mounts["agent"], []string{"/opt/agent-tools:ro"}) {
				t.Errorf("%s: claims %v, mounts %v", p.where, claims, mounts)
			}
			if names != "tool other" {
				t.Errorf("%s: AGENT_TOOLS %q", p.where, names)
			}
		case "CronJob/tool-cache":
			seen[p.where] = true
			cache := mountsOf(p, "cache")
			if !slices.Equal(cache["fetch"], []string{"/cache:ro"}) || cache["smoke"] != nil || !slices.Equal(cache["place"], []string{"/cache"}) {
				t.Errorf("the job's mounts of the cache: %v", cache)
			}
			if st := mountsOf(p, "stage"); !slices.Equal(st["fetch"], []string{"/stage"}) || !slices.Equal(st["smoke"], []string{"/stage:ro"}) || !slices.Equal(st["place"], []string{"/stage:ro"}) {
				t.Errorf("the job's mounts of staging: %v", st)
			}
			if r := mountsOf(p, "results"); r["fetch"] != nil || !slices.Equal(r["smoke"], []string{"/results"}) || !slices.Equal(r["place"], []string{"/results:ro"}) {
				t.Errorf("the job's mounts of the results: %v", r)
			}
			if str(p.spec["serviceAccountName"]) != "tool-cache" || p.spec["automountServiceAccountToken"] != false {
				t.Errorf("the job's account: %v %v", p.spec["serviceAccountName"], p.spec["automountServiceAccountToken"])
			}
			for _, c := range append(items(p.spec["initContainers"]), items(p.spec["containers"])...) {
				_, proxy := env(c, "HTTPS_PROXY")
				if proxy != (str(c["name"]) == "fetch") {
					t.Errorf("the job's %s container: through the proxy %v", c["name"], proxy)
				}
				for _, e := range items(c["env"]) {
					if e["valueFrom"] != nil {
						t.Errorf("the job's %s container reads %v from elsewhere", c["name"], e["name"])
					}
				}
				if c["envFrom"] != nil || dig(c, "securityContext", "readOnlyRootFilesystem") != true {
					t.Errorf("the job's %s container: envFrom %v, root %v", c["name"], c["envFrom"], dig(c, "securityContext", "readOnlyRootFilesystem"))
				}
				if v, _ := env(c, "TOOL_CACHE"); !json.Valid([]byte(v)) || !strings.Contains(v, `"pin":"1.2.0"`) {
					t.Errorf("the job's %s container: TOOL_CACHE %q", c["name"], v)
				}
			}
			for _, v := range items(p.spec["volumes"]) {
				if v["secret"] != nil || v["projected"] != nil || v["hostPath"] != nil {
					t.Errorf("the job mounts %v", v)
				}
			}
		default:
			if len(claims)+len(mounts) > 0 || names != "" {
				t.Errorf("%s has the tool cache: claims %v, mounts %v, tools %q", p.where, claims, mounts, names)
			}
		}
	}
	if len(seen) != 5 {
		t.Errorf("pods seen: %v", seen)
	}
}

// TestR3_ToolCacheIsScheduled: the job runs hourly; started by the
// dispatcher where it is on (its CronJob a suspended template, ADR 0059),
// by its own CronJob otherwise or when told not to be dispatched.
func TestR3_ToolCacheIsScheduled(t *testing.T) {
	for name, c := range map[string]struct {
		args       []string
		suspended  bool
		dispatched bool
	}{
		"dispatched":     {nil, true, true},
		"not dispatched": {[]string{"--set", "toolCache.dispatched=false"}, false, false},
		"no dispatcher":  {[]string{"--set", "dispatcher.enabled=false"}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			docs, err := helmTemplate(t, append([]string{"--set-json", tools}, c.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			found, scheduled := false, false
			for _, d := range docs {
				if str(d["kind"]) == "CronJob" && str(dig(d, "metadata", "name")) == "tool-cache" {
					found = true
					if dig(d, "spec", "suspend") != c.suspended || str(dig(d, "spec", "schedule")) != "23 * * * *" {
						t.Errorf("suspend %v, schedule %v", dig(d, "spec", "suspend"), dig(d, "spec", "schedule"))
					}
				}
				if str(d["kind"]) == "Deployment" && str(dig(d, "metadata", "name")) == "dispatcher" {
					for _, ct := range items(dig(d, "spec", "template", "spec", "containers")) {
						if v, _ := env(ct, "DISPATCHER_SCHEDULES"); strings.Contains(v, `"class":"tool-cache"`) {
							scheduled = true
						}
					}
				}
			}
			if !found || scheduled != c.dispatched {
				t.Errorf("CronJob %v, in the dispatcher's schedules %v", found, scheduled)
			}
		})
	}
}

// TestR3_ToolCacheValuesAreChecked: what the job would refuse at each run
// fails the render instead: a word the chart does not know, a name that is
// no command's, a pin YAML reads as a number, a tool with no checksum file
// or smoke test, a tag without {version} once, a keep, minAge, pin or
// skip that is not one, a repository with a . or .. part, a name of the
// platform's own commands, and too small a staging room.
func TestR3_ToolCacheValuesAreChecked(t *testing.T) {
	for name, entry := range map[string]string{
		"unknown word": `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"checksum":"S"}`,
		"bad name":     `{"name":"../t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"]}`,
		"number pin":   `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"pin":1.2}`,
		"no checksums": `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"smoke":["-v"]}`,
		"no smoke":     `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S"}`,
		"no version":   `{"name":"t","repository":"a/b","tag":"v1","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"]}`,
		"two versions": `{"name":"t","repository":"a/b","tag":"{version}-{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"]}`,
		"number smoke": `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":[1]}`,
		"keep 0":       `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"keep":0}`,
		"string keep":  `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"keep":"3"}`,
		"bad age":      `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"minAge":"soon"}`,
		"dot repo":     `{"name":"t","repository":"a/..","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"]}`,
		"bad pin":      `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"pin":"../1"}`,
		"bad skip":     `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"skip":["x"]}`,
		"number skip":  `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"skip":[2]}`,
		"pin skipped":  `{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"pin":"1.0","skip":["1.0"]}`,
	} {
		if _, err := helmTemplate(t, "--set-json", "toolCache.tools=["+entry+"]"); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
	// The platform's own commands, as the job refuses them (review: a
	// tool's wrapper would take their place on PATH).
	for _, name := range toolcache.Reserved {
		if _, err := helmTemplate(t, "--set-json", `toolCache.tools=[{"name":"`+name+`","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"]}]`); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
	if _, err := helmTemplate(t, "--set-json", tools, "--set", "toolCache.stageMiB=10"); err == nil {
		t.Error("a staging room of 10 MiB: rendered")
	}
	// An agent's label on every pod would be the tool cache's too, which
	// the dispatcher would take for that agent's (the second review's S1).
	if _, err := helmTemplate(t, "--set-json", tools, "--set-json", `podLabels={"agent":"director"}`); err == nil {
		t.Error("podLabels with an agent: rendered")
	}
	if _, err := helmTemplate(t, "--set-json", `toolCache.tools=[{"name":"t","repository":"a/b","tag":"v{version}","assets":{"arm64":"t"},"checksums":"S","smoke":["-v"],"pin":"1.1","skip":["1.0","2.0"]}]`); err != nil {
		t.Errorf("a pin and skip: %v", err)
	}
}

// TestR6_JobPolicyHoldsTheToolCache: with tools listed, the Job policy is
// on whatever dispatcher.jobPolicy says (review M3), admits the tool
// cache's account for a template's Job only and its claim in a session's
// Job, holds every Job but the tool cache's own to mounting it read-only,
// and holds that one to exactly what its template makes (review M1): the
// containers, commands, variables (TOOL_CACHE: the repositories and the
// host), mounts and volumes the policy names are those of the rendered
// CronJob, derived from the same toolCache.pod, with and without the
// egress proxy, and so are its pod's labels, never an agent's; and the
// rule holds the pod's confinement and DNS (the second review's S1);
// with none listed, none of it is rendered. The rules
// themselves are tried with server dry runs by
// scripts/check-dispatcher-admission.sh.
func TestR6_JobPolicyHoldsTheToolCache(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		on   bool
	}{
		"listed":             {[]string{"--set-json", tools}, true},
		"listed, no proxy":   {[]string{"--set-json", tools, "--set", "egress.enabled=false"}, true},
		"listed, pod labels": {[]string{"--set-json", tools, "--set-json", `podLabels={"team":"x"}`}, true},
		"none":               {[]string{"--set", "dispatcher.jobPolicy=true"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			docs, err := helmTemplate(t, append([]string{"--namespace", "inst"}, c.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			var policy map[string]any
			var job, labels map[string]any
			for _, d := range docs {
				switch {
				case str(d["kind"]) == "ValidatingAdmissionPolicy" && str(dig(d, "metadata", "name")) == "dispatcher-jobs-inst":
					policy = d
				case str(d["kind"]) == "CronJob" && str(dig(d, "metadata", "name")) == "tool-cache":
					job, _ = dig(d, "spec", "jobTemplate", "spec", "template", "spec").(map[string]any)
					labels, _ = dig(d, "spec", "jobTemplate", "spec", "template", "metadata", "labels").(map[string]any)
				}
			}
			if policy == nil {
				t.Fatal("no Job policy, with jobPolicy false and no lifecycle agent")
			}
			vars := map[string]string{}
			for _, v := range items(dig(policy, "spec", "variables")) {
				vars[str(v["name"])] = str(v["expression"])
			}
			accounts := lists(t, vars["accounts"])
			if len(accounts) != 3 || slices.Contains(accounts[0], "tool-cache") || slices.Contains(accounts[1], "tool-cache") || slices.Contains(accounts[2], "tool-cache") != c.on {
				t.Errorf("accounts %v", accounts)
			}
			var readOnly, sessionClaim string
			var held []string
			for _, v := range items(dig(policy, "spec", "validations")) {
				e := str(v["expression"])
				if strings.Contains(e, `variables.account == "tool-cache" || variables.toolVolumes.size() == 0`) {
					readOnly = e
				}
				if strings.HasPrefix(e, `variables.account != "tool-cache"`) {
					held = append(held, e)
				}
				if strings.Contains(e, `variables.kind == "session" ? variables.claims.all(`) && strings.Contains(e, `|| c == "tool-cache"`) {
					sessionClaim = e
				}
			}
			if !c.on {
				if vars["toolVolumes"]+vars["toolJob"]+vars["toolLabels"]+readOnly+sessionClaim+strings.Join(held, "") != "" || job != nil {
					t.Error("with no tool, the policy or the chart has the tool cache")
				}
				return
			}
			if job == nil || len(held) != 1 || readOnly == "" || sessionClaim == "" || vars["toolVolumes"] == "" {
				t.Fatalf("job %v, its rule %d, the read-only rule %q, a session's claim %q", job != nil, len(held), readOnly, sessionClaim)
			}
			for _, want := range []string{"v.persistentVolumeClaim.readOnly", "m.readOnly", "volumeDevices"} {
				if !strings.Contains(readOnly, want) {
					t.Errorf("the read-only rule has no %s", want)
				}
			}
			for _, want := range []string{"automountServiceAccountToken", "shareProcessNamespace", "!has(c.args)", `c.image == "a:0"`,
				"!has(c.lifecycle)", "!has(c.livenessProbe)", "!has(c.restartPolicy)", "!has(e.valueFrom)",
				`!(c.name == "place" && e.name.startsWith("TASK_"))`,
				"has(m.subPath)", `variables.kind == ""`, "!has(c.workingDir)", "c.terminationMessagePath", "runAsUser == 10001",
				"fsGroup == 10001", `variables.spec.securityContext.fsGroupChangePolicy == "OnRootMismatch"`, "readOnlyRootFilesystem", "allowPrivilegeEscalation", "parallelism",
				// What the binary under test in smoke runs as (the second review's S1).
				`!("agent" in variables.podLabels)`, "variables.toolLabels.all(l, l in variables.podLabels && variables.podLabels[l] == variables.toolLabels[l])",
				"variables.podLabels.all(l, l in variables.toolLabels || l in [", `"` + kube.LabelTask + `"`, `"` + kube.LabelAttempt + `"`,
				`"batch.kubernetes.io/controller-uid","batch.kubernetes.io/job-name","controller-uid","job-name"]`,
				`!a.startsWith("container.apparmor.security.beta.kubernetes.io/")`, `!a.startsWith("seccomp.security.alpha.kubernetes.io/")`,
				`variables.spec.securityContext.seccompProfile.type == "RuntimeDefault"`,
				"!has(variables.spec.securityContext.appArmorProfile)", "!has(variables.spec.securityContext.seLinuxOptions)",
				"!has(variables.spec.securityContext.sysctls)", "!has(variables.spec.securityContext.supplementalGroups)",
				"!has(c.securityContext.seccompProfile)", "!has(c.securityContext.appArmorProfile)", "!has(c.securityContext.seLinuxOptions)",
				`(!has(c.securityContext.procMount) || c.securityContext.procMount == "Default")`,
				"!has(variables.spec.hostAliases)", "!has(variables.spec.dnsConfig)",
				`(!has(variables.spec.dnsPolicy) || variables.spec.dnsPolicy == "ClusterFirst")`,
				"!has(variables.spec.runtimeClassName)", "!has(variables.spec.hostUsers)"} {
				if !strings.Contains(held[0], want) {
					t.Errorf("the tool cache's rule has no %s", want)
				}
			}
			// The pod's labels the policy holds the job to, against its template's.
			var policyLabels map[string]any
			if err := json.Unmarshal([]byte(vars["toolLabels"]), &policyLabels); err != nil {
				t.Fatalf("toolLabels %q: %v", vars["toolLabels"], err)
			}
			if !reflect.DeepEqual(policyLabels, labels) || labels["app"] != "tool-cache" || labels["agent"] != nil {
				t.Errorf("the policy holds the pod's labels to %v, and its template makes %v", policyLabels, labels)
			}
			if job != nil && str(dig(job, "securityContext", "seccompProfile", "type")) != "RuntimeDefault" {
				t.Errorf("the template's pod has seccomp %v", dig(job, "securityContext", "seccompProfile"))
			}
			// What the policy holds the job to, against what its template makes.
			type step struct{ Command, Env, Mounts []string }
			var policyJob map[string]step
			if err := json.Unmarshal([]byte(vars["toolJob"]), &policyJob); err != nil {
				t.Fatalf("toolJob %q: %v", vars["toolJob"], err)
			}
			made := map[string]step{}
			var names [2][]string
			for i, kind := range []string{"initContainers", "containers"} {
				for _, ct := range items(job[kind]) {
					var s step
					for _, a := range ct["command"].([]any) {
						s.Command = append(s.Command, str(a))
					}
					for _, e := range items(ct["env"]) {
						s.Env = append(s.Env, str(e["name"])+"="+str(e["value"]))
					}
					for _, m := range items(ct["volumeMounts"]) {
						ro, _ := m["readOnly"].(bool)
						s.Mounts = append(s.Mounts, str(m["name"])+":"+str(m["mountPath"])+":"+map[bool]string{true: "ro", false: "rw"}[ro])
					}
					made[str(ct["name"])] = s
					names[i] = append(names[i], str(ct["name"]))
				}
			}
			if !reflect.DeepEqual(policyJob, made) {
				t.Errorf("the policy holds the job to\n%v\nand its template makes\n%v", policyJob, made)
			}
			var volumes []string
			for _, v := range items(job["volumes"]) {
				kind := "emptyDir"
				if n := str(dig(v, "persistentVolumeClaim", "claimName")); n != "" {
					kind = "claim:" + n
				} else if n := str(dig(v, "configMap", "name")); n != "" {
					kind = "configMap:" + n
				}
				volumes = append(volumes, str(v["name"])+"="+kind)
			}
			ls := lists(t, held[0])
			if !slices.ContainsFunc(ls, func(l []string) bool { return slices.Equal(l, volumes) }) ||
				!slices.ContainsFunc(ls, func(l []string) bool { return slices.Equal(l, names[0]) }) ||
				!slices.ContainsFunc(ls, func(l []string) bool { return slices.Equal(l, names[1]) }) {
				t.Errorf("the policy's lists %v; the template's volumes %v, containers %v", ls, volumes, names)
			}
			if tc := made["place"].Env[0]; !strings.Contains(tc, `"repository":"acme/tool"`) || !strings.Contains(tc, `"api":"https://api.github.com"`) ||
				!strings.Contains(tc, `"fetchSeconds":450`) || !strings.Contains(tc, `"stageBytes":2147483648`) {
				t.Errorf("TOOL_CACHE as held: %s", tc)
			}
		})
	}
}
