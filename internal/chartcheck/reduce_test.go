// Package chartcheck checks what the chart renders where a template alone
// cannot say it: which network policies select which pods.
package chartcheck

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"carman/internal/testenv"
)

// TestMain: the tests begin with the variables of the platform's clients
// cleared, so that none reaches the installation they are run beside.
func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

type object struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name        string            `yaml:"name"`
		Annotations map[string]string `yaml:"annotations"`
	} `yaml:"metadata"`
	AutomountToken *bool          `yaml:"automountServiceAccountToken"`
	Spec           map[string]any `yaml:"spec"`
}

type selector struct {
	MatchLabels      map[string]string `yaml:"matchLabels"`
	MatchExpressions []struct {
		Key      string   `yaml:"key"`
		Operator string   `yaml:"operator"`
		Values   []string `yaml:"values"`
	} `yaml:"matchExpressions"`
}

// selects is a label selector's verdict on a pod's labels.
func (s selector) selects(labels map[string]string) bool {
	for k, v := range s.MatchLabels {
		if labels[k] != v {
			return false
		}
	}
	for _, e := range s.MatchExpressions {
		v, ok := labels[e.Key]
		switch e.Operator {
		case "In":
			if !ok || !slices.Contains(e.Values, v) {
				return false
			}
		case "NotIn":
			if ok && slices.Contains(e.Values, v) {
				return false
			}
		case "Exists":
			if !ok {
				return false
			}
		case "DoesNotExist":
			if ok {
				return false
			}
		}
	}
	return true
}

type peer struct {
	PodSelector       *selector `yaml:"podSelector"`
	NamespaceSelector *selector `yaml:"namespaceSelector"`
	IPBlock           any       `yaml:"ipBlock"`
}

type policy struct {
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		PodSelector selector `yaml:"podSelector"`
		PolicyTypes []string `yaml:"policyTypes"`
		Ingress     []struct {
			From []peer `yaml:"from"`
		} `yaml:"ingress"`
		Egress []struct {
			To []peer `yaml:"to"`
		} `yaml:"egress"`
	} `yaml:"spec"`
}

func render(t *testing.T, args ...string) [][]byte {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("no helm")
	}
	_, here, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(here), "..", "..", "charts", "carman")
	// helm reads the chart in a process of its own: read every file here
	// too, so that go test counts them as inputs and a chart-only change
	// is not passed from its cache.
	if err := filepath.WalkDir(chart, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			_, err = os.ReadFile(p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("helm", append([]string{"template", "t", chart, "--set", "memory.image=m:0", "--set", "agent.image=a:0",
		"--set", "dispatcher.image=d:0", "--set", "backup.enabled=true", "--set", "backup.repository=s3:https://store.example/b",
		"--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v: %s", err, errb.String())
	}
	var docs [][]byte
	dec := yaml.NewDecoder(&out)
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := yaml.Marshal(&n)
		docs = append(docs, b)
	}
	return docs
}

// TestR6_ReduceHasNothing: the archive's reduce, which reads what a
// session wrote, runs in a pod with no account identity or token, no
// variable or volume of its own, no label the egress proxy or the store's
// identity admits, and a policy that denies it all traffic, which no other
// policy of the chart widens (review M1, platform/loop's must-fix).
func TestR6_ReduceHasNothing(t *testing.T) {
	for name, args := range map[string][]string{
		"as shipped":           nil,
		"with the proxy":       {"--set", "egress.enabled=true"},
		"with labels, a trial": {"--set", "egress.enabled=true", "--set", "podLabels.team=x", "--set", "isolated=false"},
	} {
		t.Run(name, func(t *testing.T) {
			docs := render(t, args...)
			var podLabels map[string]string
			var policies []policy
			found := map[string]bool{}
			for _, d := range docs {
				var o object
				if yaml.Unmarshal(d, &o) != nil {
					continue
				}
				switch {
				case o.Kind == "ServiceAccount" && o.Metadata.Name == "session-reduce":
					found["account"] = true
					if len(o.Metadata.Annotations) > 0 || o.AutomountToken == nil || *o.AutomountToken {
						t.Errorf("the reduce's account: annotations %v, token %v", o.Metadata.Annotations, o.AutomountToken)
					}
				case o.Kind == "CronJob" && o.Metadata.Name == "session-reduce":
					found["template"] = true
					var cj struct {
						Spec struct {
							JobTemplate struct {
								Spec struct {
									Template struct {
										Metadata struct {
											Labels map[string]string `yaml:"labels"`
										} `yaml:"metadata"`
										Spec struct {
											ServiceAccountName string           `yaml:"serviceAccountName"`
											HostNetwork        bool             `yaml:"hostNetwork"`
											HostPID            bool             `yaml:"hostPID"`
											HostIPC            bool             `yaml:"hostIPC"`
											AutomountToken     *bool            `yaml:"automountServiceAccountToken"`
											Volumes            []any            `yaml:"volumes"`
											InitContainers     []any            `yaml:"initContainers"`
											Containers         []map[string]any `yaml:"containers"`
										} `yaml:"spec"`
									} `yaml:"template"`
								} `yaml:"spec"`
							} `yaml:"jobTemplate"`
						} `yaml:"spec"`
					}
					if err := yaml.Unmarshal(d, &cj); err != nil {
						t.Fatal(err)
					}
					tp := cj.Spec.JobTemplate.Spec.Template
					podLabels = tp.Metadata.Labels
					if tp.Spec.ServiceAccountName != "session-reduce" || tp.Spec.AutomountToken == nil || *tp.Spec.AutomountToken ||
						len(tp.Spec.Volumes) > 0 || len(tp.Spec.InitContainers) > 0 || len(tp.Spec.Containers) != 1 ||
						tp.Spec.HostNetwork || tp.Spec.HostPID || tp.Spec.HostIPC {
						t.Errorf("the reduce's pod: %+v", tp.Spec)
					}
					for _, k := range []string{"env", "envFrom", "volumeMounts"} {
						if _, ok := tp.Spec.Containers[0][k]; ok {
							t.Errorf("the reduce's container has %s", k)
						}
					}
					if _, ok := podLabels["app.kubernetes.io/component"]; ok || podLabels["app"] != "session-reduce" {
						t.Errorf("the reduce's pod labels: %v", podLabels)
					}
				case o.Kind == "NetworkPolicy":
					var p policy
					if err := yaml.Unmarshal(d, &p); err != nil {
						t.Fatal(err)
					}
					policies = append(policies, p)
				}
			}
			if !found["account"] || !found["template"] {
				t.Fatalf("rendered: %v", found)
			}
			deny := false
			for _, p := range policies {
				if p.Spec.PodSelector.selects(podLabels) {
					if p.Metadata.Name == "session-reduce-reaches-nothing" {
						deny = len(p.Spec.Ingress) == 0 && len(p.Spec.Egress) == 0 &&
							slices.Contains(p.Spec.PolicyTypes, "Egress") && slices.Contains(p.Spec.PolicyTypes, "Ingress")
					} else if len(p.Spec.Egress) > 0 {
						t.Errorf("the policy %s lets the reduce's pod out", p.Metadata.Name)
					}
				}
				// No policy admits it as a caller (the proxy's, the memory's...).
				for _, in := range p.Spec.Ingress {
					for _, f := range in.From {
						if f.PodSelector != nil && f.NamespaceSelector == nil && f.PodSelector.selects(podLabels) &&
							!p.Spec.PodSelector.selects(podLabels) {
							t.Errorf("the policy %s admits the reduce's pod to what it selects", p.Metadata.Name)
						}
					}
				}
			}
			if !deny {
				t.Error("no policy with no rule denies the reduce's pod all traffic")
			}
		})
	}
}
