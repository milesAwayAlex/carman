package chartcheck

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type rule struct {
	APIGroups  []string `yaml:"apiGroups"`
	Resources  []string `yaml:"resources"`
	Verbs      []string `yaml:"verbs"`
	Operations []string `yaml:"operations"`
}

type named struct {
	Name       string `yaml:"name"`
	Expression string `yaml:"expression"`
}

type admission struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Rules []rule `yaml:"rules"`
	Spec  struct {
		FailurePolicy    string `yaml:"failurePolicy"`
		MatchConstraints struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
			ResourceRules     []rule   `yaml:"resourceRules"`
		} `yaml:"matchConstraints"`
		MatchConditions []named `yaml:"matchConditions"`
		Variables       []named `yaml:"variables"`
		Validations     []struct {
			Expression string `yaml:"expression"`
		} `yaml:"validations"`
		// The binding's.
		PolicyName        string   `yaml:"policyName"`
		ValidationActions []string `yaml:"validationActions"`
		MatchResources    struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
		} `yaml:"matchResources"`
	} `yaml:"spec"`
}

// The pod spec of a CronJob's jobs, as much of it as the policy reads.
type podSpec struct {
	ServiceAccountName string `yaml:"serviceAccountName"`
	Volumes            []struct {
		PersistentVolumeClaim *struct {
			ClaimName string `yaml:"claimName"`
		} `yaml:"persistentVolumeClaim"`
		HostPath *struct {
			Path string `yaml:"path"`
		} `yaml:"hostPath"`
		Secret *struct {
			SecretName string `yaml:"secretName"`
		} `yaml:"secret"`
		Projected *struct {
			Sources []struct {
				Secret *struct {
					Name string `yaml:"name"`
				} `yaml:"secret"`
			} `yaml:"sources"`
		} `yaml:"projected"`
	} `yaml:"volumes"`
	Containers     []container `yaml:"containers"`
	InitContainers []container `yaml:"initContainers"`
}

type container struct {
	Env []struct {
		ValueFrom *struct {
			SecretKeyRef *struct {
				Name string `yaml:"name"`
			} `yaml:"secretKeyRef"`
		} `yaml:"valueFrom"`
	} `yaml:"env"`
	EnvFrom []struct {
		SecretRef *struct {
			Name string `yaml:"name"`
		} `yaml:"secretRef"`
	} `yaml:"envFrom"`
}

type cronJob struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		JobTemplate struct {
			Spec struct {
				Template struct {
					Spec podSpec `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		} `yaml:"jobTemplate"`
	} `yaml:"spec"`
}

type rendered struct {
	role     *admission
	policies map[string]*admission // deletes, volumes, jobs
	bindings map[string]*admission
	crons    map[string]podSpec
	kinds    []string
}

func renderAdmission(t *testing.T, args ...string) rendered {
	t.Helper()
	r := rendered{policies: map[string]*admission{}, bindings: map[string]*admission{}, crons: map[string]podSpec{}}
	for _, d := range render(t, args...) {
		var o admission
		if yaml.Unmarshal(d, &o) != nil {
			continue
		}
		r.kinds = append(r.kinds, o.Kind)
		part := strings.Split(o.Metadata.Name, "-")
		switch {
		case o.Kind == "Role" && o.Metadata.Name == "dispatcher":
			r.role = &o
		case o.Kind == "ValidatingAdmissionPolicy" && part[0] == "dispatcher":
			r.policies[part[1]] = &o
		case o.Kind == "ValidatingAdmissionPolicyBinding" && part[0] == "dispatcher":
			r.bindings[part[1]] = &o
		case o.Kind == "CronJob":
			var cj cronJob
			if err := yaml.Unmarshal(d, &cj); err != nil {
				t.Fatal(err)
			}
			r.crons[cj.Metadata.Name] = cj.Spec.JobTemplate.Spec.Template.Spec
		}
	}
	if r.role == nil {
		t.Fatal("no dispatcher Role rendered")
	}
	return r
}

// covers: the policies look at op on group/resource.
func covers(ps map[string]*admission, group, resource, op string) bool {
	for _, p := range ps {
		for _, r := range p.Spec.MatchConstraints.ResourceRules {
			if slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) && slices.Contains(r.Operations, op) {
				return true
			}
		}
	}
	return false
}

// TestR6_DispatcherHeldByAdmission: with an agent on the session
// lifecycle, every delete and create the dispatcher's Role grants on
// volumes, pods and Jobs is looked at by admission policies that apply to
// the dispatcher's account alone, in its namespace, and refuse (S10 of the
// lifecycle's review). The Role gives no right to relabel. The rules
// themselves are tried on a cluster by scripts/check-dispatcher-admission.sh.
func TestR6_DispatcherHeldByAdmission(t *testing.T) {
	r := renderAdmission(t, "--namespace", "inst")
	want := `request.userInfo.username == "system:serviceaccount:inst:dispatcher"`
	ns := map[string]string{"kubernetes.io/metadata.name": "inst"}
	other := map[string]string{"kubernetes.io/metadata.name": "elsewhere"}
	for _, part := range []string{"deletes", "volumes", "jobs"} {
		p, b := r.policies[part], r.bindings[part]
		if p == nil || b == nil {
			t.Fatalf("%s: policy %v, binding %v", part, p != nil, b != nil)
		}
		if p.Metadata.Name != "dispatcher-"+part+"-inst" || b.Spec.PolicyName != p.Metadata.Name {
			t.Errorf("policy %q, binding names %q", p.Metadata.Name, b.Spec.PolicyName)
		}
		if !slices.Equal(b.Spec.ValidationActions, []string{"Deny"}) || p.Spec.FailurePolicy != "Fail" {
			t.Errorf("%s: actions %v, failure policy %q", part, b.Spec.ValidationActions, p.Spec.FailurePolicy)
		}
		for name, s := range map[string]selector{"policy": p.Spec.MatchConstraints.NamespaceSelector,
			"binding": b.Spec.MatchResources.NamespaceSelector} {
			if !s.selects(ns) || s.selects(other) || s.selects(nil) {
				t.Errorf("%s: the %s's namespace selector: %+v", part, name, s)
			}
		}
		if len(p.Spec.MatchConditions) != 1 || p.Spec.MatchConditions[0].Expression != want {
			t.Errorf("%s: match conditions: %+v", part, p.Spec.MatchConditions)
		}
		if len(p.Spec.Validations) == 0 {
			t.Errorf("%s: no validations", part)
		}
	}
	if len(r.policies) != 3 {
		t.Errorf("policies: %d", len(r.policies))
	}
	rights := 0
	for _, ru := range r.role.Rules {
		for _, g := range ru.APIGroups {
			for _, res := range ru.Resources {
				for _, v := range ru.Verbs {
					switch v {
					case "*", "deletecollection", "update", "patch":
						t.Errorf("the Role gives %s on %s/%s", v, g, res)
					case "delete", "create":
						if res == "pods" && v == "create" {
							t.Errorf("the Role lets the dispatcher make pods")
						}
						rights++
						if !covers(r.policies, g, res, strings.ToUpper(v)) {
							t.Errorf("the Role lets the dispatcher %s %s/%s, which no policy looks at", v, g, res)
						}
					}
				}
			}
		}
	}
	if rights != 5 { // jobs create; volumes create; volumes, Jobs, pods delete
		t.Errorf("the Role gives %d delete and create rights, the policies were written for 5", rights)
	}

	// No lifecycle, no right and no policy; switched off; and the Job
	// policy alone where an installation asks for it without a lifecycle
	// agent: the Role makes Jobs either way.
	for name, c := range map[string]struct {
		args  []string
		parts []string
	}{
		"no lifecycle":              {[]string{"--set-json", `agents=[{"name":"w"}]`}, nil},
		"switched off":              {[]string{"--set", "sessions.deletePolicy=false"}, nil},
		"no lifecycle, Jobs held":   {[]string{"--set-json", `agents=[{"name":"w"}]`, "--set", "dispatcher.jobPolicy=true"}, []string{"jobs"}},
		"switched off, Jobs held":   {[]string{"--set", "sessions.deletePolicy=false", "--set", "dispatcher.jobPolicy=true"}, []string{"jobs"}},
		"no dispatcher, Jobs asked": {[]string{"--set", "dispatcher.enabled=false", "--set", "dispatcher.jobPolicy=true"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "no dispatcher, Jobs asked" {
				for _, d := range render(t, c.args...) {
					if strings.Contains(string(d), "ValidatingAdmissionPolicy") {
						t.Error("a policy is rendered with no dispatcher")
					}
				}
				return
			}
			r := renderAdmission(t, append([]string{"--namespace", "inst"}, c.args...)...)
			var got []string
			for part := range r.policies {
				if r.bindings[part] == nil {
					t.Errorf("%s: no binding", part)
				}
				got = append(got, part)
			}
			if len(r.bindings) != len(r.policies) || !slices.Equal(set(got), set(c.parts)) {
				t.Errorf("policies %v, bindings %d, want %v", got, len(r.bindings), c.parts)
			}
			if p := r.policies["jobs"]; p != nil && p.Spec.MatchConditions[0].Expression != `request.userInfo.username == "system:serviceaccount:inst:dispatcher"` {
				t.Errorf("the Job policy matches %+v", p.Spec.MatchConditions)
			}
			if strings.HasPrefix(name, "no lifecycle") {
				for _, ru := range r.role.Rules {
					if slices.Contains(ru.Verbs, "delete") {
						t.Errorf("the Role deletes %v", ru.Resources)
					}
				}
			}
		})
	}
}

// heldMaps gives the Job policy's accounts and node directories held to
// agents, for a session's Job and for a template's; empty where it holds
// none.
func heldMaps(t *testing.T, vars map[string]string) (session, template map[string][]string) {
	t.Helper()
	session, template = map[string][]string{}, map[string][]string{}
	for name, m := range map[string]map[string][]string{"sessionHeld": session, "templateHeld": template} {
		if e, ok := vars[name]; ok {
			if err := json.Unmarshal([]byte(e), &m); err != nil {
				t.Fatalf("%s %q: %v", name, e, err)
			}
		}
	}
	return session, template
}

var jsonList = regexp.MustCompile(`\[[^\[\]]*\]`)

// lists gives the JSON lists written into a policy's expression, in order.
func lists(t *testing.T, expr string) [][]string {
	t.Helper()
	var out [][]string
	for _, m := range jsonList.FindAllString(expr, -1) {
		var l []string
		if json.Unmarshal([]byte(m), &l) != nil {
			continue // a CEL list of names, not of literals
		}
		out = append(out, l)
	}
	return out
}

func set(l []string) []string {
	out := slices.Clone(l)
	sort.Strings(out)
	return slices.Compact(out)
}

// TestR6_JobPolicyFollowsTemplates: the accounts, claims, node directories
// and secrets the Job policy lets the dispatcher's Jobs use are exactly
// those the chart's CronJob templates name, which its Jobs are made from:
// a template that names more is refused nothing it needs, and the policy
// allows nothing no template names. A session's Job (lifecycle=session)
// has its agent's account and node directories; a volume job, the tier's
// and the reduce's accounts. With a shared folder (ADR 0098) its node
// directory is one of an agent's, unless the agent's entry says no.
func TestR6_JobPolicyFollowsTemplates(t *testing.T) {
	for name, args := range map[string][]string{
		"as shipped": nil,
		"everything": {"--set", "sessions.cache.storage=1Gi", "--set", "usage.enabled=true",
			"--set", "agent.sessionStorage=1Gi", "--set-json", `agent.hostPaths=["/srv/a"]`,
			"--set", "agent.share.nodePath=/srv/share/",
			"--set", "agent.warm.enabled=true", "--set", "agent.warm.repository=reg.example:5000/x",
			"--set", "agent.warm.credential=basic", "--set", "agent.warm.secret=registry",
			"--set", "cloud.google.audience=aud", "--set", "cloud.google.serviceAccount=sa@x",
			"--set-json", `dispatcher.watches=[{"name":"prices","cron":"*/30 * * * *","url":"https://example.com/p"}]`,
			"--set-json", tools,
			"--set-json", `agents=[{"name":"w","lifecycle":"sessions","hostPaths":["/srv/w"]},` +
				`{"name":"v","lifecycle":"sessions","google":{"serviceAccount":"v@x"}},` +
				`{"name":"g","google":{"serviceAccount":"x@y"},"schedule":"0 * * * *"},{"name":"h","hostPaths":["/srv/h"]},{"name":"n","share":false},` +
				`{"name":"i","interactive":true,"hostPaths":["/srv/i"]}]`},
		"lean": {"--set", "backup.enabled=false", "--set", "agent.modelCredential=proxy", "--set", "egress.enabled=true",
			"--set-json", `agent.sandbox.api.addresses=["10.0.0.1/32"]`},
		// The dreamer's sessions under the lifecycle (ADR 0103):
		// its account is a session Job's too.
		"dreamer too": {"--set", "dreamer.lifecycle=sessions", "--set", "dreamer.dispatched=true",
			"--set-json", `agents=[{"name":"w","lifecycle":"sessions","routines":["x"],"schedule":"0 * * * *","dispatched":true}]`},
		// A lifecycle agent that runs as another's account (ADR 0118):
		// its sessions' Jobs have that account.
		"a shared account": {"--set", "cloud.google.audience=aud",
			"--set-json", `agents=[{"name":"w","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}},` +
				`{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}}]`},
	} {
		t.Run(name, func(t *testing.T) {
			r := renderAdmission(t, args...)
			p := r.policies["jobs"]
			if p == nil {
				t.Fatal("no Job policy")
			}
			vars := map[string]string{}
			for _, v := range p.Spec.Variables {
				vars[v.Name] = v.Expression
			}
			var claimsExpr, hostExpr string
			for _, v := range p.Spec.Validations {
				switch {
				case strings.Contains(v.Expression, "variables.claims.all"):
					claimsExpr = v.Expression
				case strings.Contains(v.Expression, "variables.hostPaths"):
					hostExpr = v.Expression
				}
			}
			accounts, secretLists, claims, hosts := lists(t, vars["accounts"]), lists(t, vars["secrets"]), lists(t, claimsExpr), lists(t, hostExpr)
			if len(accounts) != 3 || len(secretLists) != 1 || len(claims) != 1 || len(hosts) != 2 {
				t.Fatalf("lists: accounts %v, secrets %v, claims %v, node directories %v", accounts, secretLists, claims, hosts)
			}

			var tAccounts, tClaims, tHosts, tSecrets, sAccounts, sHosts, vAccounts []string
			lifecycle := map[string]bool{}
			for _, a := range []string{"w", "v"} {
				lifecycle["agent-"+a] = true
			}
			if name == "dreamer too" {
				lifecycle["dreamer"] = true
			}
			for cron, s := range r.crons {
				var claims, hosts, secrets []string
				for _, v := range s.Volumes {
					switch {
					case v.PersistentVolumeClaim != nil:
						claims = append(claims, v.PersistentVolumeClaim.ClaimName)
					case v.HostPath != nil:
						hosts = append(hosts, v.HostPath.Path)
					case v.Secret != nil:
						secrets = append(secrets, v.Secret.SecretName)
					case v.Projected != nil:
						for _, src := range v.Projected.Sources {
							if src.Secret != nil {
								secrets = append(secrets, src.Secret.Name)
							}
						}
					}
				}
				for _, c := range append(s.Containers, s.InitContainers...) {
					for _, e := range c.Env {
						if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
							secrets = append(secrets, e.ValueFrom.SecretKeyRef.Name)
						}
					}
					for _, e := range c.EnvFrom {
						if e.SecretRef != nil {
							secrets = append(secrets, e.SecretRef.Name)
						}
					}
				}
				switch cron {
				case "session-reduce":
					vAccounts = append(vAccounts, s.ServiceAccountName)
					if len(s.Volumes)+len(secrets) > 0 {
						t.Errorf("the reduce's template has volumes %v, secrets %v", s.Volumes, secrets)
					}
					continue // held apart: only ever a volume job
				case "session-tier":
					vAccounts = append(vAccounts, s.ServiceAccountName)
				}
				if lifecycle[cron] {
					sAccounts = append(sAccounts, s.ServiceAccountName)
					sHosts = append(sHosts, hosts...)
				}
				tAccounts = append(tAccounts, s.ServiceAccountName)
				tClaims = append(tClaims, claims...)
				tHosts = append(tHosts, hosts...)
				tSecrets = append(tSecrets, secrets...)
			}
			if name == "a shared account" && !slices.Equal(set(sAccounts), []string{"agent-desk"}) {
				t.Errorf("w's sessions run as %v, want agent-desk", set(sAccounts))
			}
			// What an entry's account: names and its own node directories
			// are held to its agent apart (review S1 of the studio
			// definition): the policy allows them beside its lists.
			sHeld, tHeld := heldMaps(t, vars)
			for _, c := range []struct {
				what       string
				policy, tm []string
			}{
				{"accounts", append(slices.Clone(accounts[2]), slices.Collect(maps.Keys(tHeld))...), tAccounts},
				{"a session's accounts", append(slices.Clone(accounts[0]), slices.Collect(maps.Keys(sHeld))...), sAccounts},
				{"a volume job's accounts", accounts[1], vAccounts},
				{"claims", claims[0], tClaims},
				{"node directories", append(slices.Clone(hosts[1]), slices.Collect(maps.Keys(tHeld))...), tHosts},
				{"a session's node directories", append(slices.Clone(hosts[0]), slices.Collect(maps.Keys(sHeld))...), sHosts},
				{"secrets", secretLists[0], tSecrets},
			} {
				if strings.Contains(c.what, "accounts") {
					c.policy = slices.DeleteFunc(c.policy, func(x string) bool { return strings.HasPrefix(x, "/") })
				} else if strings.Contains(c.what, "node directories") {
					c.policy = slices.DeleteFunc(c.policy, func(x string) bool { return !strings.HasPrefix(x, "/") })
				}
				if !slices.Equal(set(c.policy), set(c.tm)) {
					t.Errorf("%s: the policy has %v, the templates name %v", c.what, set(c.policy), set(c.tm))
				}
			}
		})
	}
}

// TestR6_TrialMakesNoClusterObject: a trial installation (its values, and
// a lifecycle agent) renders nothing cluster-scoped, which the sandbox may
// not make: scripts/trial.sh would fail to start.
func TestR6_TrialMakesNoClusterObject(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	trial := filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "trial.yaml")
	r := renderAdmission(t, "-f", trial, "--set", "backup.enabled=false")
	for _, k := range r.kinds {
		switch k {
		case "Namespace", "ClusterRole", "ClusterRoleBinding", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding",
			"MutatingAdmissionPolicy", "MutatingAdmissionPolicyBinding", "ValidatingWebhookConfiguration",
			"MutatingWebhookConfiguration", "PersistentVolume", "StorageClass", "PriorityClass", "CustomResourceDefinition":
			t.Errorf("a trial renders a %s", k)
		}
	}
}
