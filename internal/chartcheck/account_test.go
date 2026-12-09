package chartcheck

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// accountArgs renders with an audience for the cloud identity and a sandbox
// namespace, so that accounts and the sandbox's binding are made.
var accountArgs = []string{"--set", "cloud.google.audience=aud", "--set", "agent.sandbox.namespace=sb"}

// TestR3_AnAccountIsSharedByWord: an entry with account: AGENT runs its pods
// as agent-AGENT with AGENT's cloud identity, so that the trust the cloud side
// gives that account holds unchanged (ADR 0118). The account and its identity
// are made once whichever entries claim it, and still when AGENT's own entry
// is gone; the sandbox's binding names it once; an entry with no account:
// keeps its own.
func TestR3_AnAccountIsSharedByWord(t *testing.T) {
	desk := `{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}}`
	studio := `{"name":"studio","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}}`
	own := `{"name":"g","schedule":"0 * * * *","google":{"serviceAccount":"g@x"}}`
	for name, c := range map[string]struct {
		agents   string
		accounts []string // the agents' accounts made, beside agent
	}{
		"both":           {"[" + desk + "," + studio + "," + own + "]", []string{"agent-desk", "agent-g"}},
		"the desk gone":  {"[" + studio + "," + own + "]", []string{"agent-desk", "agent-g"}},
		"two share it":   {"[" + studio + `,{"name":"other","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}}]`, []string{"agent-desk"}},
		"its own name":   {`[{"name":"desk","schedule":"0 * * * *","account":"desk","google":{"serviceAccount":"desk@x"}}]`, []string{"agent-desk"}},
		"none of it own": {"[" + own + "]", []string{"agent-g"}},
	} {
		t.Run(name, func(t *testing.T) {
			docs, err := helmTemplate(t, append(append([]string{}, accountArgs...), "--set-json", "agents="+c.agents)...)
			if err != nil {
				t.Fatal(err)
			}
			var accounts, identities, bound []string
			for _, d := range docs {
				n := str(dig(d, "metadata", "name"))
				switch {
				case str(d["kind"]) == "ServiceAccount" && strings.HasPrefix(n, "agent"):
					accounts = append(accounts, n)
				case str(d["kind"]) == "ConfigMap" && strings.HasPrefix(n, "google-identity-"):
					identities = append(identities, n)
					want := map[string]string{"google-identity-desk": "desk@x", "google-identity-g": "g@x"}[n]
					if !strings.Contains(str(dig(d, "data", "credentials.json")), "serviceAccounts/"+want+":") {
						t.Errorf("%s is not for %s: %v", n, want, dig(d, "data", "credentials.json"))
					}
				case str(d["kind"]) == "RoleBinding" && n == "agents-run-what-they-need":
					for _, s := range items(d["subjects"]) {
						bound = append(bound, str(s["name"]))
					}
				}
			}
			slices.Sort(accounts)
			want := append([]string{"agent"}, c.accounts...)
			slices.Sort(want)
			if !slices.Equal(accounts, want) {
				t.Errorf("accounts made: %v, want each of %v once", accounts, want)
			}
			madeAll(t, docs)
			if len(identities) != len(c.accounts) {
				t.Errorf("identities made: %v, for accounts %v", identities, c.accounts)
			}
			slices.Sort(bound)
			if !slices.Equal(bound, want) {
				t.Errorf("the sandbox binds %v, want each of %v once", bound, want)
			}
			for _, p := range pods(docs) {
				var agent string
				for _, a := range []string{"desk", "studio", "other", "g"} {
					if strings.HasSuffix(p.where, "/agent-"+a) {
						agent = a
					}
				}
				if agent == "" {
					continue
				}
				wantAccount, wantIdentity := "agent-desk", "google-identity-desk"
				if agent == "g" {
					wantAccount, wantIdentity = "agent-g", "google-identity-g"
				}
				if got := str(p.spec["serviceAccountName"]); got != wantAccount {
					t.Errorf("%s runs as %s, want %s", p.where, got, wantAccount)
				}
				var mounted string
				for _, v := range items(p.spec["volumes"]) {
					if str(v["name"]) == "google" {
						mounted = str(dig(v, "configMap", "name"))
					}
				}
				if mounted != wantIdentity {
					t.Errorf("%s has the identity %q, want %s", p.where, mounted, wantIdentity)
				}
			}
		})
	}
}

// TestR3_AnAccountIsNotSharedAmiss: the render fails, naming why, where
// entries that run as one account name different cloud identities, where
// account: names an entry with no account of its own or one that takes
// another's, where the entry has no identity to share, and where the word
// is not an agent's name (ADR 0118).
func TestR3_AnAccountIsNotSharedAmiss(t *testing.T) {
	for name, c := range map[string]struct{ agents, says string }{
		"another identity": {`[{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}},{"name":"studio","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"other@x"}}]`,
			"name different cloud identities"},
		"two claimants differ": {`[{"name":"a","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}},{"name":"b","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"other@x"}}]`,
			"name different cloud identities"},
		"no account to share": {`[{"name":"desk","interactive":true,"google":true},{"name":"studio","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}}]`,
			"names an agent with no account of its own"},
		"a chain": {`[{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}},{"name":"mid","schedule":"0 * * * *","account":"desk","google":{"serviceAccount":"desk@x"}},{"name":"studio","lifecycle":"sessions","account":"mid","google":{"serviceAccount":"desk@x"}}]`,
			"itself runs as agent-desk"},
		"no identity": {`[{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}},{"name":"studio","lifecycle":"sessions","account":"desk"}]`,
			"give the entry google: {serviceAccount: ...}"},
		"the chart's own account": {`[{"name":"studio","lifecycle":"sessions","account":"warm","google":{"serviceAccount":"desk@x"}}]`,
			"agent-warm, an account the chart makes for its own job"},
		"the chart's own account by name": {`[{"name":"warm","schedule":"0 * * * *","google":{"serviceAccount":"w@x"}}]`,
			"agent-warm, an account the chart makes for its own job"},
		"not a name": {`[{"name":"studio","lifecycle":"sessions","account":"Desk Pods","google":{"serviceAccount":"desk@x"}}]`,
			"is not an agent's name"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := helmTemplate(t, append(append([]string{}, accountArgs...), "--set-json", "agents="+c.agents)...)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the render: %v, want a failure saying %q", err, c.says)
			}
		})
	}
}

// madeAll fails where a pod names an agent's account or a cloud identity
// that the same render does not make: the pod would never start.
func madeAll(t *testing.T, docs []map[string]any) {
	t.Helper()
	made := map[string]bool{}
	for _, d := range docs {
		made[str(d["kind"])+"/"+str(dig(d, "metadata", "name"))] = true
	}
	for _, p := range pods(docs) {
		if a := str(p.spec["serviceAccountName"]); strings.HasPrefix(a, "agent") && !made["ServiceAccount/"+a] {
			t.Errorf("%s runs as %s, which is not made", p.where, a)
		}
		for _, v := range items(p.spec["volumes"]) {
			if c := str(dig(v, "configMap", "name")); strings.HasPrefix(c, "google-identity") && !made["ConfigMap/"+c] {
				t.Errorf("%s mounts %s, which is not made", p.where, c)
			}
		}
	}
}

// TestR3_EveryIdentityMountedIsMade: with entries of their own identities
// and one sharing another's, and in each installation's values the chart
// ships, every agent's account and cloud identity a pod names is made by
// the same render (ADR 0118).
func TestR3_EveryIdentityMountedIsMade(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "deploy", "values", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no values files: %v", err)
	}
	agents := `[{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"}},` +
		`{"name":"studio","lifecycle":"sessions","account":"desk","google":{"serviceAccount":"desk@x"}},` +
		`{"name":"g","schedule":"0 * * * *","google":true},{"name":"h","schedule":"0 * * * *"}]`
	for _, f := range append([]string{""}, files...) {
		t.Run(filepath.Base(f), func(t *testing.T) {
			args := append(append([]string{}, accountArgs...), "--set", "backup.enabled=false", "--set", "cloud.google.serviceAccount=sa@x")
			if f == "" {
				args = append(args, "--set-json", "agents="+agents)
			} else {
				args = append(args, "-f", f)
			}
			docs, err := helmTemplate(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			madeAll(t, docs)
		})
	}
}
