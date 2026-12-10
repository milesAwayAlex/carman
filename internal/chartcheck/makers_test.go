package chartcheck

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// makersPolicy is a sandbox-makers policy or binding as rendered.
type makersPolicy struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Rules    []rule `yaml:"rules"`
	Subjects []struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"subjects"`
	Spec struct {
		FailurePolicy    string `yaml:"failurePolicy"`
		MatchConstraints struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
			ResourceRules     []rule   `yaml:"resourceRules"`
		} `yaml:"matchConstraints"`
		Variables []named `yaml:"variables"`
		Mutations []struct {
			PatchType          string `yaml:"patchType"`
			ApplyConfiguration struct {
				Expression string `yaml:"expression"`
			} `yaml:"applyConfiguration"`
		} `yaml:"mutations"`
		Validations []struct {
			Expression string `yaml:"expression"`
		} `yaml:"validations"`
		PolicyName        string   `yaml:"policyName"`
		ValidationActions []string `yaml:"validationActions"`
		MatchResources    struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
		} `yaml:"matchResources"`
	} `yaml:"spec"`
}

// makers renders an installation in namespace inst with a sandbox sb and
// gives its objects by kind/name.
func makers(t *testing.T, args ...string) map[string]*makersPolicy {
	t.Helper()
	out := map[string]*makersPolicy{}
	for _, d := range render(t, append([]string{"--namespace", "inst", "--set", "agent.sandbox.namespace=sb"}, args...)...) {
		var o makersPolicy
		if yaml.Unmarshal(d, &o) != nil || o.Kind == "" {
			continue
		}
		out[o.Kind+"/"+o.Metadata.Name] = &o
	}
	return out
}

// groupResources are a rule list's group/resource pairs, subresources
// left out.
func groupResources(rules []rule, only func(rule) bool) []string {
	var out []string
	for _, r := range rules {
		if only != nil && !only(r) {
			continue
		}
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				if !strings.Contains(res, "/") {
					out = append(out, g+"/"+res)
				}
			}
		}
	}
	return set(out)
}

// TestR6_SandboxObjectsNameTheirMaker (ADR new-sandbox-owners): with a
// sandbox, a MutatingAdmissionPolicy writes on every object of every kind
// agents may make there, on create and update, the maker as the request's
// credential says it (the pod's UID, the account of the installation's
// namespace, the username, the pod's name), or the old object's values on
// update; a ValidatingAdmissionPolicy with the same variables refuses an
// object that does not carry them. Both are bound to the sandbox alone and
// fail closed.
func TestR6_SandboxObjectsNameTheirMaker(t *testing.T) {
	o := makers(t)
	mut, val := o["MutatingAdmissionPolicy/sandbox-makers-sb"], o["ValidatingAdmissionPolicy/sandbox-makers-sb"]
	mb, vb := o["MutatingAdmissionPolicyBinding/sandbox-makers-sb"], o["ValidatingAdmissionPolicyBinding/sandbox-makers-sb"]
	role := o["Role/agents-run-what-they-need"]
	if mut == nil || val == nil || mb == nil || vb == nil || role == nil {
		t.Fatalf("policies %v %v, bindings %v %v, the agents' Role %v", mut != nil, val != nil, mb != nil, vb != nil, role != nil)
	}
	// Every kind the agents may make there, and only those.
	makes := groupResources(role.Rules, func(r rule) bool { return slices.Contains(r.Verbs, "*") || slices.Contains(r.Verbs, "create") })
	for _, p := range []*makersPolicy{mut, val} {
		if got := groupResources(p.Spec.MatchConstraints.ResourceRules, nil); !slices.Equal(got, makes) {
			t.Errorf("%s matches %v, want the agents' kinds %v", p.Kind, got, makes)
		}
		for _, r := range p.Spec.MatchConstraints.ResourceRules {
			if !slices.Equal(set(r.Operations), []string{"CREATE", "UPDATE"}) {
				t.Errorf("%s: %v on %v", p.Kind, r.Operations, r.Resources)
			}
		}
		if p.Spec.FailurePolicy != "Fail" || p.Spec.MatchConstraints.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "sb" {
			t.Errorf("%s: failure policy %q, namespace %v", p.Kind, p.Spec.FailurePolicy, p.Spec.MatchConstraints.NamespaceSelector)
		}
	}
	for _, b := range []*makersPolicy{mb, vb} {
		if b.Spec.PolicyName != "sandbox-makers-sb" || b.Spec.MatchResources.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "sb" {
			t.Errorf("%s: %q %v", b.Kind, b.Spec.PolicyName, b.Spec.MatchResources.NamespaceSelector)
		}
	}
	if !slices.Equal(vb.Spec.ValidationActions, []string{"Deny"}) {
		t.Errorf("the validating binding's actions: %v", vb.Spec.ValidationActions)
	}
	// One set of variables for both: what is written is what is checked.
	if len(mut.Spec.Variables) == 0 || !slices.Equal(mut.Spec.Variables, val.Spec.Variables) {
		t.Fatalf("the two policies' variables differ:\n%v\n%v", mut.Spec.Variables, val.Spec.Variables)
	}
	vars := map[string]string{}
	for _, v := range mut.Spec.Variables {
		vars[v.Name] = v.Expression
	}
	for name, want := range map[string][]string{
		"podUID":      {"request.userInfo.extra['authentication.kubernetes.io/pod-uid'][0]"},
		"podName":     {"request.userInfo.extra['authentication.kubernetes.io/pod-name'][0]"},
		"user":        {"request.userInfo.username"},
		"account":     {"== 'serviceaccount'", "== 'inst'", "<= 63"},
		"oldLabels":   {"request.operation == 'UPDATE'", "oldObject.metadata.labels"},
		"labels":      {"request.operation == 'CREATE'", "'made-by/pod-uid': variables.podUID", "'made-by/account': variables.account", "variables.oldLabels['made-by/pod-uid']", "variables.oldLabels['made-by/account']"},
		"annotations": {"'made-by/user': variables.user", "'made-by/pod': variables.podName", "variables.oldAnnotations['made-by/user']", "variables.oldAnnotations['made-by/pod']"},
	} {
		for _, w := range want {
			if !strings.Contains(vars[name], w) {
				t.Errorf("the variable %s lacks %q: %s", name, w, vars[name])
			}
		}
	}
	// Nothing else of the client's is taken: the labels come from the
	// request's user and the old object, never from object.
	for _, name := range []string{"labels", "annotations", "podUID", "podName", "account"} {
		if strings.Contains(vars[name], "object.") && !strings.Contains(vars[name], "oldObject.") {
			t.Errorf("the variable %s reads what the client sent: %s", name, vars[name])
		}
	}
	if len(mut.Spec.Mutations) != 1 || mut.Spec.Mutations[0].PatchType != "ApplyConfiguration" ||
		!strings.Contains(mut.Spec.Mutations[0].ApplyConfiguration.Expression, "labels: variables.labels, annotations: variables.annotations") {
		t.Errorf("the mutation: %+v", mut.Spec.Mutations)
	}
	if len(val.Spec.Validations) != 1 || !strings.Contains(val.Spec.Validations[0].Expression, "object.metadata.labels[k] == variables.labels[k]") ||
		!strings.Contains(val.Spec.Validations[0].Expression, "object.metadata.annotations[k] == variables.annotations[k]") {
		t.Errorf("the validation: %+v", val.Spec.Validations)
	}

	// Off, and with no sandbox: none of it; the volume policies stay.
	off := makers(t, "--set", "agent.sandbox.makers=false")
	for k := range off {
		if strings.Contains(k, "sandbox-makers") {
			t.Errorf("agent.sandbox.makers=false renders %s", k)
		}
	}
	if off["ValidatingAdmissionPolicy/sandbox-volumes-pods-sb"] == nil {
		t.Error("agent.sandbox.makers=false took the volume policies too")
	}
	for _, d := range render(t, "--namespace", "inst") {
		if strings.Contains(string(d), "sandbox-makers") || strings.Contains(string(d), "dispatcher-reads-the-sandbox") {
			t.Errorf("with no sandbox: %s", d)
		}
	}
}

// TestR10_TheSandboxWatchReadsAndNoMore (ADR new-sandbox-owners): with a
// sandbox, the dispatcher is told it, how often to list and when an
// object is an orphan; it is given get and list of the kinds it lists in
// the sandbox (a Role there, bound to its account) and of the workloads of
// its own namespace, and nothing else. Off, none of it; durations that are
// not are refused.
func TestR10_TheSandboxWatchReadsAndNoMore(t *testing.T) {
	o := makers(t)
	role, binding := o["Role/dispatcher-reads-the-sandbox"], o["RoleBinding/dispatcher-reads-the-sandbox"]
	if role == nil || binding == nil || role.Metadata.Namespace != "sb" || binding.Metadata.Namespace != "sb" {
		t.Fatalf("the dispatcher's Role in the sandbox: %+v %+v", role, binding)
	}
	want := []string{"/persistentvolumeclaims", "/pods", "/services", "apps/deployments", "apps/replicasets", "apps/statefulsets", "batch/cronjobs", "batch/jobs"}
	if got := groupResources(role.Rules, nil); !slices.Equal(got, want) {
		t.Errorf("it reads %v, want %v", got, want)
	}
	for _, r := range role.Rules {
		if !slices.Equal(set(r.Verbs), []string{"get", "list"}) {
			t.Errorf("verbs %v on %v", r.Verbs, r.Resources)
		}
	}
	if len(binding.Subjects) != 1 || binding.Subjects[0].Name != "dispatcher" || binding.Subjects[0].Namespace != "inst" {
		t.Errorf("bound to %+v", binding.Subjects)
	}
	home := o["Role/dispatcher"]
	var apps []string
	for _, r := range home.Rules {
		if slices.Contains(r.APIGroups, "apps") {
			apps = append(apps, r.Resources...)
			if !slices.Equal(set(r.Verbs), []string{"get", "list"}) {
				t.Errorf("the dispatcher's own Role: %v on %v", r.Verbs, r.Resources)
			}
		}
	}
	if !slices.Equal(set(apps), []string{"deployments", "replicasets", "statefulsets"}) {
		t.Errorf("the dispatcher reads %v of its own namespace's workloads", apps)
	}
	docs, err := helmTemplate(t, "--namespace", "inst", "--set", "agent.sandbox.namespace=sb", "--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`)
	if err != nil {
		t.Fatal(err)
	}
	env := dispatcherEnv(t, docs)
	if env["DISPATCHER_SANDBOX"] != "sb" || env["DISPATCHER_SANDBOX_EVERY"] != "5m" || env["DISPATCHER_SANDBOX_ORPHAN_AFTER"] != "2h" {
		t.Errorf("the dispatcher's settings: %q %q %q", env["DISPATCHER_SANDBOX"], env["DISPATCHER_SANDBOX_EVERY"], env["DISPATCHER_SANDBOX_ORPHAN_AFTER"])
	}

	off := makers(t, "--set", "dispatcher.sandbox.enabled=false")
	if off["Role/dispatcher-reads-the-sandbox"] != nil {
		t.Error("dispatcher.sandbox.enabled=false still renders the Role")
	}
	for _, r := range off["Role/dispatcher"].Rules {
		if slices.Contains(r.APIGroups, "apps") {
			t.Errorf("off, the dispatcher still reads %v", r.Resources)
		}
	}
	docs, err = helmTemplate(t, "--namespace", "inst", "--set", "agent.sandbox.namespace=sb", "--set", "dispatcher.sandbox.enabled=false", "--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := dispatcherEnv(t, docs)["DISPATCHER_SANDBOX"]; ok {
		t.Error("off, the dispatcher is still told the sandbox")
	}
	for _, bad := range [][]string{{"dispatcher.sandbox.every=0s"}, {"dispatcher.sandbox.every=5"}, {"dispatcher.sandbox.orphanAfter=two hours"}, {"dispatcher.sandbox.orphanAfter=0h"}} {
		args := []string{"--namespace", "inst", "--set", "agent.sandbox.namespace=sb", "--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`}
		for _, b := range bad {
			args = append(args, "--set", b)
		}
		if _, err := helmTemplate(t, args...); err == nil || !strings.Contains(err.Error(), "dispatcher.sandbox.") {
			t.Errorf("%v rendered: %v", bad, err)
		}
	}
}
