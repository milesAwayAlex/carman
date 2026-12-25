// Package celcheck holds the chart's admission policies to the API
// server's own validation: each ValidatingAdmissionPolicy and
// MutatingAdmissionPolicy the chart renders (and their bindings), with the
// values that render them all, is decoded, defaulted and validated by the
// code the API server runs on a create (k8s.io/kubernetes's
// pkg/apis/admissionregistration/validation, at the cluster's version),
// which compiles every CEL expression in it with the API server's own
// environment. An expression the API server would refuse ("compilation
// failed") fails here, with no cluster.
//
// A module of its own, so that what it needs of Kubernetes is not in the
// main module's go.sum, nor in the vendored modules of what is built from it
// (nix/packages/cmem.nix). Its version follows the cluster's: k3s v1.36.6 is
// k8s.io/kubernetes v1.36.6 and its staging modules v0.36.6 (go.mod).
package celcheck

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/kubernetes/pkg/apis/admissionregistration"
	"k8s.io/kubernetes/pkg/apis/admissionregistration/install"
	"k8s.io/kubernetes/pkg/apis/admissionregistration/validation"
)

// servesMAP is what scripts/deploy.sh tells helm of a cluster that serves
// MutatingAdmissionPolicy v1.
const servesMAP = "admissionregistration.k8s.io/v1/MutatingAdmissionPolicy"

// tools lists a tool for the tool cache, which adds the tool cache's
// variables to the dispatcher's Job policy.
const tools = `toolCache.tools=[{"name":"tool","repository":"acme/tool","tag":"tool-v{version}",` +
	`"assets":{"amd64":"tool-linux-amd64","arm64":"tool-linux-arm64"},"checksums":"SHA256SUMS","smoke":["--version"],"minAge":"1h"}]`

// base renders every admission policy of the chart: a sandbox with its
// makers and volume policy, the dispatcher's delete, volume and Job
// policies, on a cluster that serves MutatingAdmissionPolicy v1.
var base = []string{"--namespace", "inst", "--api-versions", servesMAP,
	"--set", "backup.enabled=true", "--set", "backup.repository=s3:https://store.example/b",
	"--set", "agent.sandbox.namespace=sb", "--set", "dispatcher.jobPolicy=true", "--set-json", tools}

// branches are agents and values that render the parts of the policies
// that are there only for some (branchMarks): agents that hold host paths
// or an account of their own, an attended one that works from another's
// volumes, and the storage classes a claim in the sandbox may ask for.
var branches = []string{"--set-json", `agents=[{"name":"platform","interactive":true,"hostPaths":["/srv/p"]},` +
	`{"name":"director","lifecycle":"attended","tools":"all","workFrom":"platform"},` +
	`{"name":"w","lifecycle":"sessions","sharedWork":"1Gi","hostPaths":["/srv/shared"]},{"name":"j","routines":["x"],"hostPaths":["/srv/j"]}]`,
	"--set-json", `agent.sandbox.storageClasses=["local-path"]`}

// renders are the value sets the policies are checked with: with every
// branch, the owner's credentials named (dispatcher.host.users) or none
// (an empty list in CEL), and with few agents.
var renders = map[string][]string{
	"owner's credentials named": concat(base, branches, []string{"--set-json", `dispatcher.host.users=["system:admin","alex@example.com"]`}),
	"no owner's credentials":    concat(base, branches),
	"few agents":                concat(base, []string{"--set-json", `agents=[{"name":"w","lifecycle":"sessions"},{"name":"i","interactive":true}]`}),
}

// branchMarks are what the policies hold only where some value renders
// it, each in at least one of the renders: a new {{ if }} around CEL in a
// policy template is to be added here, with values that render it.
var branchMarks = []string{
	"variables.held",                    // dispatcher-admission.yaml: $held
	"variables.lenderClaims",            // dispatcher-admission.yaml: $lender
	"variables.sharedWork",              // dispatcher-admission.yaml: $sharedClaims
	"variables.workFrom",                // dispatcher-admission.yaml: $workClaims
	"variables.toolJob",                 // dispatcher-admission.yaml: $toolCache
	".storageClassName in",              // sandbox-admission.yaml: storageClasses
	`variables.user in ["system:`,       // the owner's credentials named
	"variables.owner ? variables.place", // sandbox-makers.yaml
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// TestBranchesRendered: every part of the policies that only some values
// render is rendered, and so validated, by one of the renders.
func TestBranchesRendered(t *testing.T) {
	var all []byte
	for _, args := range renders {
		for _, d := range admissionDocs(t, render(t, args...)) {
			all = append(all, d.body...)
		}
	}
	for _, m := range branchMarks {
		if !bytes.Contains(all, []byte(m)) {
			t.Errorf("no render holds %q: the check does not validate that part of the policies", m)
		}
	}
}

// TestAdmissionPoliciesValidate: every admission policy the chart renders,
// and every binding, is valid to the API server, its CEL compiled as the
// API server compiles it on a create.
func TestAdmissionPoliciesValidate(t *testing.T) {
	for name, args := range renders {
		t.Run(name, func(t *testing.T) {
			policies := 0
			sources := map[string]bool{}
			for _, d := range admissionDocs(t, render(t, args...)) {
				errs := validate(t, d.body)
				for _, e := range errs {
					t.Errorf("%s %s (%s): %v", d.kind, d.name, d.source, e)
				}
				if strings.HasSuffix(d.kind, "AdmissionPolicy") {
					policies++
					sources[d.source] = true
				}
			}
			// Not passed for want of anything checked: each template that
			// names a policy kind rendered at least one here.
			for _, tmpl := range policyTemplates(t) {
				if !sources[tmpl] {
					t.Errorf("%s renders no admission policy with these values; give the check values that render it", tmpl)
				}
			}
			if policies == 0 {
				t.Fatal("no admission policy rendered")
			}
		})
	}
}

// TestCatchesMerged: the check refuses what the API server refused of main
// 1cd83d7 (ADR 0130 section 5), the sandbox-makers policies whose labels
// map literal mixed string and dyn values:
//
//	spec.variables[9].expression ... compilation failed: <input>:2:37: expected type 'string' but found 'dyn'
//
// testdata/merged-1cd83d7.yaml is what that chart rendered of them.
func TestCatchesMerged(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "merged-1cd83d7.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	docs := admissionDocs(t, b)
	seen := map[string]bool{}
	for _, d := range docs {
		if !strings.HasSuffix(d.kind, "AdmissionPolicy") {
			continue
		}
		seen[d.kind] = true
		var got []string
		for _, e := range validate(t, d.body) {
			got = append(got, e.Error())
		}
		joined := strings.Join(got, "\n")
		if !strings.Contains(joined, "spec.variables[9].expression") ||
			!strings.Contains(joined, "compilation failed") ||
			!strings.Contains(joined, "<input>:2:37: expected type 'string' but found 'dyn'") {
			t.Errorf("%s %s: not refused as the API server refused it; the check said:\n%s", d.kind, d.name, joined)
		}
	}
	for _, k := range []string{"MutatingAdmissionPolicy", "ValidatingAdmissionPolicy"} {
		if !seen[k] {
			t.Errorf("testdata has no %s", k)
		}
	}
}

// decoder decodes an admissionregistration.k8s.io object of any served
// version into the API server's internal type, defaulted, as a request's
// body is.
var decoder = func() k8sruntime.Decoder {
	scheme := k8sruntime.NewScheme()
	install.Install(scheme)
	// Strict: a field the API does not know is an error here, where the
	// API server (as helm asks it, fieldValidation Warn) drops it, and with
	// it whatever CEL it held, unchecked and never in force.
	return serializer.NewCodecFactory(scheme, serializer.EnableStrict).UniversalDecoder(admissionregistration.SchemeGroupVersion)
}()

// validate is what the API server's validation says of a policy or binding
// on its create.
func validate(t *testing.T, body []byte) field.ErrorList {
	t.Helper()
	obj, _, err := decoder.Decode(body, nil, nil)
	if err != nil {
		t.Fatalf("decode: %v\n%s", err, body)
	}
	switch o := obj.(type) {
	case *admissionregistration.MutatingAdmissionPolicy:
		return validation.ValidateMutatingAdmissionPolicy(o)
	case *admissionregistration.ValidatingAdmissionPolicy:
		return validation.ValidateValidatingAdmissionPolicy(o)
	case *admissionregistration.MutatingAdmissionPolicyBinding:
		return validation.ValidateMutatingAdmissionPolicyBinding(o)
	case *admissionregistration.ValidatingAdmissionPolicyBinding:
		return validation.ValidateValidatingAdmissionPolicyBinding(o)
	}
	t.Fatalf("not an admission policy or binding: %T", obj)
	return nil
}

type doc struct {
	kind, name, source string
	body               []byte
}

var (
	kindLine   = regexp.MustCompile(`(?m)^kind: *(\S+)\s*$`)
	nameLine   = regexp.MustCompile(`(?m)^  name: *(\S+)\s*$`)
	sourceLine = regexp.MustCompile(`(?m)^# Source: *(\S+)\s*$`)
)

// admissionDocs are the admission policies and bindings among the
// documents of a rendered chart.
func admissionDocs(t *testing.T, rendered []byte) []doc {
	t.Helper()
	var out []doc
	rd := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(rendered)))
	for {
		b, err := rd.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		k := kindLine.FindSubmatch(b)
		if k == nil {
			continue
		}
		kind := string(k[1])
		switch kind {
		case "MutatingAdmissionPolicy", "ValidatingAdmissionPolicy", "MutatingAdmissionPolicyBinding", "ValidatingAdmissionPolicyBinding":
		default:
			continue
		}
		d := doc{kind: kind, body: b}
		if n := nameLine.FindSubmatch(b); n != nil {
			d.name = string(n[1])
		}
		if s := sourceLine.FindSubmatch(b); s != nil {
			d.source = strings.TrimPrefix(string(s[1]), "carman/")
		}
		out = append(out, d)
	}
	return out
}

// chart is charts/carman.
func chart() string {
	_, here, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(here), "..", "carman")
}

// policyTemplates are the chart's templates that name an admission policy
// kind, as helm names them in its "# Source:" lines.
func policyTemplates(t *testing.T) []string {
	t.Helper()
	var out []string
	policy := regexp.MustCompile(`(?m)^kind: *(\{\{[^}]*\}\})?(Validating|Mutating)?AdmissionPolicy\s*$`)
	files, err := filepath.Glob(filepath.Join(chart(), "templates", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if policy.Match(b) {
			out = append(out, "templates/"+filepath.Base(f))
		}
	}
	if len(out) == 0 {
		t.Fatal("no template of the chart names an admission policy kind")
	}
	return out
}

// render is helm template of the chart with images named and args.
func render(t *testing.T, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("no helm")
	}
	dir := chart()
	// helm reads the chart in a process of its own: read every file here
	// too, so that go test counts them as inputs and a chart-only change
	// is not passed from its cache.
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			_, err = os.ReadFile(p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("helm", append([]string{"template", "t", dir, "--set", "memory.image=m:0", "--set", "agent.image=a:0",
		"--set", "dispatcher.image=d:0"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v: %s", err, errb.String())
	}
	return out.Bytes()
}

// TestStrictDecode: a field the API does not know, here validation for
// validations, fails the check.
func TestStrictDecode(t *testing.T) {
	body := []byte(`apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: misspelled}
spec:
  failurePolicy: Fail
  matchConstraints: {resourceRules: [{apiGroups: [""], apiVersions: ["*"], resources: ["pods"], operations: ["CREATE"]}]}
  validation:
    - expression: "nonsense("
`)
	if _, _, err := decoder.Decode(body, nil, nil); err == nil || !strings.Contains(err.Error(), "validation") {
		t.Errorf("a misspelled field is decoded without an error: %v", err)
	}
}
