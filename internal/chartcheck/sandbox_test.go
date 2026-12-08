package chartcheck

import (
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The volume types of the restricted pod security level.
var restrictedVolumes = []string{"configMap", "csi", "downwardAPI", "emptyDir", "ephemeral", "persistentVolumeClaim", "projected", "secret"}

var hasVolume = regexp.MustCompile(`has\(v\.([A-Za-z]+)\)`)

// sandboxPolicies renders the chart with a sandbox named sb and gives its
// volume policies and bindings by part (pods, templates, cronjobs), and
// the sandbox's Role for agents.
func sandboxPolicies(t *testing.T, args ...string) (policies, bindings map[string]*admission, role *admission) {
	t.Helper()
	policies, bindings = map[string]*admission{}, map[string]*admission{}
	args = append([]string{"--namespace", "inst", "--set", "agent.sandbox.namespace=sb"}, args...)
	for _, d := range render(t, args...) {
		var o admission
		if yaml.Unmarshal(d, &o) != nil {
			continue
		}
		part, ok := strings.CutPrefix(o.Metadata.Name, "sandbox-volumes-")
		switch {
		case o.Kind == "Role" && o.Metadata.Name == "agents-run-what-they-need":
			role = &o
		case !ok:
		case o.Kind == "ValidatingAdmissionPolicy":
			policies[strings.TrimSuffix(part, "-sb")] = &o
		case o.Kind == "ValidatingAdmissionPolicyBinding":
			bindings[strings.TrimSuffix(part, "-sb")] = &o
		}
	}
	return policies, bindings, role
}

// allowedVolumes: the volume types a policy's expression lets through.
func allowedVolumes(p *admission) []string {
	var out []string
	for _, v := range p.Spec.Variables {
		if v.Name != "refused" {
			continue
		}
		for _, m := range hasVolume.FindAllStringSubmatch(v.Expression, -1) {
			out = append(out, m[1])
		}
	}
	return set(out)
}

// TestR6_SandboxHoldsVolumeTypes: in the agents' sandbox, a pod and the
// pod template of every workload kind mount only the volume types of the
// restricted pod security level, held by policies bound to that namespace
// alone (ADR new-sandbox-volumes): every kind the agents' Role lets them
// make that carries a pod spec is looked at. Off by a value, and with no
// sandbox there is none. Tried on a cluster by
// scripts/check-sandbox-volumes.sh.
func TestR6_SandboxHoldsVolumeTypes(t *testing.T) {
	policies, bindings, role := sandboxPolicies(t)
	if role == nil {
		t.Fatal("no sandbox Role rendered")
	}
	for _, part := range []string{"pods", "templates", "cronjobs"} {
		p, b := policies[part], bindings[part]
		if p == nil || b == nil {
			t.Fatalf("%s: policy %v, binding %v", part, p != nil, b != nil)
		}
		if b.Spec.PolicyName != p.Metadata.Name || p.Metadata.Name != "sandbox-volumes-"+part+"-sb" {
			t.Errorf("policy %q, binding names %q", p.Metadata.Name, b.Spec.PolicyName)
		}
		if !slices.Equal(b.Spec.ValidationActions, []string{"Deny"}) || p.Spec.FailurePolicy != "Fail" {
			t.Errorf("%s: actions %v, failure policy %q", part, b.Spec.ValidationActions, p.Spec.FailurePolicy)
		}
		if got := allowedVolumes(p); !slices.Equal(got, restrictedVolumes) {
			t.Errorf("%s: allows %v, restricted allows %v", part, got, restrictedVolumes)
		}
		for name, s := range map[string]selector{"policy": p.Spec.MatchConstraints.NamespaceSelector,
			"binding": b.Spec.MatchResources.NamespaceSelector} {
			if !s.selects(map[string]string{"kubernetes.io/metadata.name": "sb"}) ||
				s.selects(map[string]string{"kubernetes.io/metadata.name": "inst"}) || s.selects(nil) {
				t.Errorf("%s: the %s's namespace selector: %+v", part, name, s)
			}
		}
		if len(p.Spec.MatchConditions) != 0 {
			t.Errorf("%s: looks only at some callers: %+v", part, p.Spec.MatchConditions)
		}
	}
	// Claims: none names a volume when made, and only the control plane
	// changes the volume a claim names (it binds a provisioned one).
	c, cb := policies["claims"], bindings["claims"]
	if c == nil || cb == nil {
		t.Fatalf("claims: policy %v, binding %v", c != nil, cb != nil)
	}
	if !covers(map[string]*admission{"c": c}, "", "persistentvolumeclaims", "CREATE") ||
		!covers(map[string]*admission{"c": c}, "", "persistentvolumeclaims", "UPDATE") ||
		!slices.Equal(cb.Spec.ValidationActions, []string{"Deny"}) || c.Spec.FailurePolicy != "Fail" ||
		cb.Spec.PolicyName != c.Metadata.Name || len(c.Spec.MatchConditions) != 0 ||
		!cb.Spec.MatchResources.NamespaceSelector.selects(map[string]string{"kubernetes.io/metadata.name": "sb"}) ||
		cb.Spec.MatchResources.NamespaceSelector.selects(nil) {
		t.Errorf("the claims policy: %+v, binding %+v", c.Spec, cb.Spec)
	}
	created := `request.operation == "CREATE" ? ((!has(object.spec.volumeName) || object.spec.volumeName == "") && !has(object.spec.selector) && has(object.spec.storageClassName) && object.spec.storageClassName != "")`
	if len(c.Spec.Validations) != 1 || !strings.Contains(c.Spec.Validations[0].Expression, created) {
		t.Errorf("the claims policy's validations: %+v", c.Spec.Validations)
	}
	vars := map[string]string{}
	for _, v := range c.Spec.Variables {
		vars[v.Name] = v.Expression
	}
	if vars["controlPlane"] != `request.userInfo.username in ["system:kube-controller-manager", "system:serviceaccount:kube-system:persistent-volume-binder"]` {
		t.Errorf("the control plane is %q", vars["controlPlane"])
	}
	// A workload's claim templates are held as claims are, but may leave
	// the class to the cluster's default.
	for _, part := range []string{"pods", "templates", "statefulsets", "cronjobs"} {
		var bound string
		for _, v := range policies[part].Spec.Variables {
			if v.Name == "bound" {
				bound = v.Expression
			}
		}
		if !strings.Contains(bound, `has(v.ephemeral) && !((!has(v.ephemeral.volumeClaimTemplate.spec.volumeName)`) ||
			!strings.Contains(bound, `!has(v.ephemeral.volumeClaimTemplate.spec.selector) && (!has(v.ephemeral.volumeClaimTemplate.spec.storageClassName) || (v.ephemeral.volumeClaimTemplate.spec.storageClassName != ""))`) ||
			strings.Contains(bound, "volumeClaimTemplates") != (part == "statefulsets") {
			t.Errorf("%s: claim templates held by %q", part, bound)
		}
	}
	if len(policies) != 5 || len(bindings) != 5 {
		t.Errorf("policies %d, bindings %d", len(policies), len(bindings))
	}
	// The classes a claim may ask for, where the installation lists them.
	listed, _, _ := sandboxPolicies(t, "--set-json", `agent.sandbox.storageClasses=["local-path","fast"]`)
	in := `.storageClassName in ["local-path","fast"]`
	if l := listed["claims"]; l == nil || !strings.Contains(l.Spec.Validations[0].Expression, "object.spec"+in) {
		t.Errorf("the claims policy with classes listed: %+v", l)
	}
	if l := listed["statefulsets"]; l == nil || !strings.Contains(l.Spec.Variables[2].Expression, "c.spec"+in) {
		t.Errorf("the StatefulSet policy with classes listed: %+v", l)
	}
	if strings.Contains(c.Spec.Validations[0].Expression, " in [") {
		t.Errorf("a class list where none is given: %s", c.Spec.Validations[0].Expression)
	}
	podSpecs := map[string]bool{"pods": true, "deployments": true, "statefulsets": true, "daemonsets": true,
		"replicasets": true, "replicationcontrollers": true, "jobs": true, "cronjobs": true, "podtemplates": true}
	for _, ru := range role.Rules {
		for _, g := range ru.APIGroups {
			for _, res := range ru.Resources {
				if !podSpecs[res] {
					continue
				}
				if !covers(policies, g, res, "CREATE") || (res != "pods" && !covers(policies, g, res, "UPDATE")) {
					t.Errorf("the agents make %s/%s, which no policy looks at", g, res)
				}
			}
		}
	}

	for name, args := range map[string][]string{
		"switched off": {"--set", "agent.sandbox.volumePolicy=false"},
		"no sandbox":   {"--set", "agent.sandbox.namespace="},
	} {
		t.Run(name, func(t *testing.T) {
			if p, _, _ := sandboxPolicies(t, args...); len(p) != 0 {
				t.Errorf("policies rendered: %d", len(p))
			}
		})
	}
}

// TestR6_TrialFitsSandboxVolumes: what a trial installation renders into
// the sandbox (its values, with agents, the proxy, the stream benchmark's
// kept conversations) mounts only what the sandbox's policies allow, so
// that a trial still starts there.
func TestR6_TrialFitsSandboxVolumes(t *testing.T) {
	policies, _, _ := sandboxPolicies(t)
	if policies["pods"] == nil {
		t.Fatal("no pod policy")
	}
	allowed := allowedVolumes(policies["pods"])
	_, here, _, _ := runtime.Caller(0)
	values := filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values")
	trial := []string{"--namespace", "sb", "-f", filepath.Join(values, "trial.yaml")}
	for name, args := range map[string][]string{
		"trial":    nil,
		"agents":   {"-f", filepath.Join(values, "trial-agents.yaml")},
		"improve":  {"-f", filepath.Join(values, "trial-improve.yaml")},
		"triggers": {"-f", filepath.Join(values, "trial-triggers.yaml")},
		"stream":   {"--set", "agent.sessionStorage=1Gi", "--set-json", `agents=[{"name":"worker","takesMessages":true}]`},
		"sessions": {"--set", "sessions.cache.storage=1Gi", "--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`},
		"proxy": {"--set", "egress.enabled=true", "--set", "agent.modelCredential=proxy",
			"--set", "egress.model.upstream=http://model:8080", "--set-json", `agent.sandbox.api.addresses=["192.0.2.1/32"]`,
			"-f", filepath.Join(values, "trial-agents.yaml")},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			for _, d := range renderBare(t, append(slices.Clone(trial), args...)...) {
				var o object
				if yaml.Unmarshal(d, &o) != nil {
					continue
				}
				claims := []any{o.Spec}
				if o.Kind == "StatefulSet" {
					claims, _ = o.Spec["volumeClaimTemplates"].([]any)
					for i, c := range claims {
						claims[i], _ = c.(map[string]any)["spec"]
					}
				} else if o.Kind != "PersistentVolumeClaim" {
					claims = nil
				}
				for _, c := range claims {
					// Its class may be left to the cluster's default.
					if s, _ := c.(map[string]any); s["volumeName"] != nil || s["selector"] != nil || s["storageClassName"] == "" {
						t.Errorf("%s %s's claim names a volume, a selector or no class: %v", o.Kind, o.Metadata.Name, s)
					}
				}
				for _, v := range podVolumes(o) {
					n++
					for k := range v {
						if k != "name" && !slices.Contains(allowed, k) {
							t.Errorf("%s %s mounts a %s volume", o.Kind, o.Metadata.Name, k)
						}
					}
				}
			}
			if n == 0 {
				t.Error("no volume rendered")
			}
		})
	}
}

// podVolumes: the volumes of an object's pod spec, wherever it sits.
func podVolumes(o object) []map[string]any {
	path := map[string][]string{"Pod": nil, "Deployment": {"template", "spec"}, "StatefulSet": {"template", "spec"},
		"DaemonSet": {"template", "spec"}, "ReplicaSet": {"template", "spec"}, "Job": {"template", "spec"},
		"CronJob": {"jobTemplate", "spec", "template", "spec"}}
	keys, ok := path[o.Kind]
	if !ok {
		return nil
	}
	spec := o.Spec
	for _, k := range keys {
		spec, _ = spec[k].(map[string]any)
	}
	var out []map[string]any
	vs, _ := spec["volumes"].([]any)
	for _, v := range vs {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
