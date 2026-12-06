package chartcheck

import (
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

type rule struct {
	APIGroups  []string `yaml:"apiGroups"`
	Resources  []string `yaml:"resources"`
	Verbs      []string `yaml:"verbs"`
	Operations []string `yaml:"operations"`
}

type admission struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Rules []rule `yaml:"rules"`
	Spec  struct {
		FailurePolicy    string `yaml:"failurePolicy"`
		MatchConstraints struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
			ResourceRules     []rule   `yaml:"resourceRules"`
		} `yaml:"matchConstraints"`
		MatchConditions []struct {
			Expression string `yaml:"expression"`
		} `yaml:"matchConditions"`
		Validations []any `yaml:"validations"`
		// The binding's.
		PolicyName        string   `yaml:"policyName"`
		ValidationActions []string `yaml:"validationActions"`
		MatchResources    struct {
			NamespaceSelector selector `yaml:"namespaceSelector"`
		} `yaml:"matchResources"`
	} `yaml:"spec"`
}

func admissionObjects(t *testing.T, args ...string) (role *admission, policy, binding *admission) {
	t.Helper()
	for _, d := range render(t, args...) {
		var o admission
		if yaml.Unmarshal(d, &o) != nil {
			continue
		}
		switch {
		case o.Kind == "Role" && o.Metadata.Name == "dispatcher":
			role = &o
		case o.Kind == "ValidatingAdmissionPolicy":
			policy = &o
		case o.Kind == "ValidatingAdmissionPolicyBinding":
			binding = &o
		}
	}
	if role == nil {
		t.Fatal("no dispatcher Role rendered")
	}
	return role, policy, binding
}

// covers: the policy looks at op on group/resource.
func covers(rules []rule, group, resource, op string) bool {
	for _, r := range rules {
		if slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) && slices.Contains(r.Operations, op) {
			return true
		}
	}
	return false
}

// TestR6_DispatcherDeletesOnlySessionObjects: with an agent on the session
// lifecycle, every delete the dispatcher's Role grants, and its making of
// volumes, is looked at by an admission policy that applies to the
// dispatcher's account alone, in its namespace, and refuses (S10 of the
// lifecycle's review). The Role gives no right to relabel what it may
// delete. The policy's rules themselves are tried on a cluster by
// scripts/check-dispatcher-deletes.sh.
func TestR6_DispatcherDeletesOnlySessionObjects(t *testing.T) {
	role, policy, binding := admissionObjects(t, "--namespace", "inst")
	if policy == nil || binding == nil {
		t.Fatalf("policy %v, binding %v", policy != nil, binding != nil)
	}
	if policy.Metadata.Name != "dispatcher-deletes-inst" || binding.Spec.PolicyName != policy.Metadata.Name {
		t.Errorf("policy %q, binding names %q", policy.Metadata.Name, binding.Spec.PolicyName)
	}
	if !slices.Equal(binding.Spec.ValidationActions, []string{"Deny"}) || policy.Spec.FailurePolicy != "Fail" {
		t.Errorf("actions %v, failure policy %q", binding.Spec.ValidationActions, policy.Spec.FailurePolicy)
	}
	ns := map[string]string{"kubernetes.io/metadata.name": "inst"}
	other := map[string]string{"kubernetes.io/metadata.name": "elsewhere"}
	for name, s := range map[string]selector{"policy": policy.Spec.MatchConstraints.NamespaceSelector,
		"binding": binding.Spec.MatchResources.NamespaceSelector} {
		if !s.selects(ns) || s.selects(other) || s.selects(nil) {
			t.Errorf("the %s's namespace selector: %+v", name, s)
		}
	}
	want := `request.userInfo.username == "system:serviceaccount:inst:dispatcher"`
	if len(policy.Spec.MatchConditions) != 1 || policy.Spec.MatchConditions[0].Expression != want {
		t.Errorf("match conditions: %+v", policy.Spec.MatchConditions)
	}
	if len(policy.Spec.Validations) == 0 {
		t.Error("no validations")
	}
	rules := policy.Spec.MatchConstraints.ResourceRules
	if !covers(rules, "", "persistentvolumeclaims", "CREATE") {
		t.Error("the policy does not look at the volumes the dispatcher makes")
	}
	deletes := 0
	for _, r := range role.Rules {
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				for _, v := range r.Verbs {
					switch v {
					case "*", "deletecollection", "update", "patch":
						t.Errorf("the Role gives %s on %s/%s", v, g, res)
					case "delete":
						deletes++
						if !covers(rules, g, res, "DELETE") {
							t.Errorf("the Role lets the dispatcher delete %s/%s, which the policy does not look at", g, res)
						}
					}
				}
			}
		}
	}
	if deletes != 3 {
		t.Errorf("the Role gives %d delete rights, the policy was written for 3", deletes)
	}

	// No lifecycle, no right and no policy; and switched off.
	for name, args := range map[string][]string{
		"no lifecycle": {"--set-json", `agents=[{"name":"w"}]`},
		"switched off": {"--set", "sessions.deletePolicy=false"},
	} {
		t.Run(name, func(t *testing.T) {
			role, policy, binding := admissionObjects(t, args...)
			if policy != nil || binding != nil {
				t.Error("the policy is rendered")
			}
			if name == "no lifecycle" {
				for _, r := range role.Rules {
					if slices.Contains(r.Verbs, "delete") {
						t.Errorf("the Role deletes %v", r.Resources)
					}
				}
			}
		})
	}
}
