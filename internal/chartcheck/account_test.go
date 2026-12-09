package chartcheck

import (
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
