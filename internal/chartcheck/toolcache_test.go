package chartcheck

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// tools lists two tools for the tool cache (ADR new-tool-cache).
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
// or smoke test, a tag without {version} once, and a keep or minAge that
// is not one.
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
	} {
		if _, err := helmTemplate(t, "--set-json", "toolCache.tools=["+entry+"]"); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

// TestR6_JobPolicyHoldsTheToolCache: with tools listed, the Job policy
// admits the tool cache's account for a template's Job only, its claim in
// a session's Job, and has the rules that hold every Job but the tool
// cache's own to mounting it read-only and that Job to nothing else, and to
// its own three steps from the job's image (review of the slice, 1); with
// none, none of it is rendered. The rules are tried with server dry runs
// by scripts/check-dispatcher-admission.sh.
func TestR6_JobPolicyHoldsTheToolCache(t *testing.T) {
	for name, on := range map[string]bool{"listed": true, "none": false} {
		t.Run(name, func(t *testing.T) {
			args := []string{"--namespace", "inst"}
			if on {
				args = append(args, "--set-json", tools)
			}
			p := renderAdmission(t, args...).policies["jobs"]
			if p == nil {
				t.Fatal("no Job policy")
			}
			vars := map[string]string{}
			for _, v := range p.Spec.Variables {
				vars[v.Name] = v.Expression
			}
			accounts := lists(t, vars["accounts"])
			if len(accounts) != 3 || slices.Contains(accounts[0], "tool-cache") || slices.Contains(accounts[1], "tool-cache") || slices.Contains(accounts[2], "tool-cache") != on {
				t.Errorf("accounts %v", accounts)
			}
			_, hasVar := vars["toolVolumes"]
			readOnly, nothing, sessionClaim := false, false, false
			for _, v := range p.Spec.Validations {
				e := v.Expression
				readOnly = readOnly || (strings.Contains(e, `variables.account == "tool-cache" || variables.toolVolumes.size() == 0`) &&
					strings.Contains(e, "v.persistentVolumeClaim.readOnly") && strings.Contains(e, "m.readOnly") && strings.Contains(e, "volumeDevices"))
				nothing = nothing || (strings.Contains(e, `variables.account != "tool-cache"`) && strings.Contains(e, "automountServiceAccountToken") &&
					strings.Contains(e, "!has(e.valueFrom)") && strings.Contains(e, `c.command in [["dispatcher","ready","--","dispatcher","tool-cache","fetch",`) &&
					strings.Contains(e, "!has(c.args)") && strings.Contains(e, `c.image == "a:0"`))
				sessionClaim = sessionClaim || (strings.Contains(e, `variables.kind == "session" ? variables.claims.all(`) && strings.Contains(e, `|| c == "tool-cache"`))
			}
			if hasVar != on || readOnly != on || nothing != on || sessionClaim != on {
				t.Errorf("variable %v, read-only rule %v, nothing rule %v, a session's claim %v", hasVar, readOnly, nothing, sessionClaim)
			}
		})
	}
}
