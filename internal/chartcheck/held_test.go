package chartcheck

import (
	"slices"
	"strings"
	"testing"
)

// holding: a standing agent with its own account and node directory, an
// attended agent that takes both (account:, ADR 0118), a lifecycle agent
// and a scheduled job each with a node directory of its own, and a
// lifecycle agent with its own account that no entry shares.
const holding = `agents=[{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"},"hostPaths":["/srv/shared"]},` +
	`{"name":"studio","lifecycle":"attended","tools":"all","account":"desk","google":{"serviceAccount":"desk@x"},"hostPaths":["/srv/shared"]},` +
	`{"name":"w","lifecycle":"sessions","hostPaths":["/srv/w"]},` +
	`{"name":"h","schedule":"0 * * * *","hostPaths":["/srv/h"]},` +
	`{"name":"v","lifecycle":"sessions","google":{"serviceAccount":"v@x"}}]`

// TestR6_NoEntryTakesAChartJobsName: an entry may not be named for the
// warm job while it is on, nor for the usage reading's, whose CronJobs and
// app labels would be the agent's to the Job policy (review C1 of the held
// accounts).
func TestR6_NoEntryTakesAChartJobsName(t *testing.T) {
	for _, c := range []struct {
		name    string
		on, off []string
		says    string
	}{
		{"warm", []string{"--set", "agent.warm.enabled=true", "--set", "agent.warm.repository=reg.example:5000/x"}, nil, "agents: warm: the name is the warm image's own job's"},
		{"usage", []string{"--set", "usage.enabled=true"}, []string{"--set", "usage.enabled=false"}, "agents: usage: the name is the usage reading's own job's"},
	} {
		entry := `agents=[{"name":"` + c.name + `","schedule":"0 * * * *","hostPaths":["/srv/x"]}]`
		if _, err := helmTemplate(t, append(slices.Clone(c.on), "--set-json", entry)...); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("an entry named %s with its job on: %v, want a failure saying %q", c.name, err, c.says)
		}
		if _, err := helmTemplate(t, append(slices.Clone(c.off), "--set-json", entry)...); err != nil {
			t.Errorf("an entry named %s with its job off: %v", c.name, err)
		}
	}
}

// TestR6_AnEntrysAccountAndNodeDirectoriesAreHeldToItsAgent: the account
// an entry's account: names, and an entry's own node directories, are
// allowed only to a Job of the agents whose entries name them, a session's
// by its agent label and a template's by that or its app label; an
// attended agent's never to a template's Job, nor to a volume job (review
// S1 of the studio definition). They are in none of the policy's lists
// for every Job of a kind.
func TestR6_AnEntrysAccountAndNodeDirectoriesAreHeldToItsAgent(t *testing.T) {
	r := renderAdmission(t, "--set", "cloud.google.audience=aud", "--set-json", holding)
	p := r.policies["jobs"]
	if p == nil {
		t.Fatal("no Job policy")
	}
	vars := map[string]string{}
	for _, v := range p.Spec.Variables {
		vars[v.Name] = v.Expression
	}
	session, template := heldMaps(t, vars)
	want := map[string][]string{"agent-desk": {"studio"}, "/srv/shared": {"studio"}, "/srv/w": {"w"}}
	if len(session) != len(want) {
		t.Errorf("a session's held: %v, want %v", session, want)
	}
	for k, a := range want {
		if !slices.Equal(session[k], a) {
			t.Errorf("a session's %s: %v, want %v", k, session[k], a)
		}
	}
	want = map[string][]string{"/srv/w": {"w"}, "/srv/h": {"h"}}
	if len(template) != len(want) {
		t.Errorf("a template's held: %v, want %v", template, want)
	}
	for k, a := range want {
		if !slices.Equal(template[k], a) {
			t.Errorf("a template's %s: %v, want %v", k, template[k], a)
		}
	}
	// Held, so in no list for every Job of a kind; an account no entry
	// shares stays there.
	for _, l := range lists(t, vars["accounts"]) {
		if slices.Contains(l, "agent-desk") {
			t.Errorf("agent-desk in the accounts list %v", l)
		}
	}
	if s := lists(t, vars["accounts"]); !slices.Contains(s[0], "agent-v") || !slices.Contains(s[2], "agent-v") {
		t.Errorf("v's own account left the lists: %v", s)
	}
	var accountRule, hostRule string
	for _, v := range p.Spec.Validations {
		e := strings.Join(strings.Fields(v.Expression), " ")
		switch {
		case strings.Contains(e, "variables.account in variables.accounts"):
			accountRule = e
		case strings.Contains(e, "variables.hostPaths.all"):
			hostRule = e
		}
	}
	for _, l := range lists(t, hostRule) {
		for _, h := range []string{"/srv/shared", "/srv/w", "/srv/h"} {
			if slices.Contains(l, h) {
				t.Errorf("%s in the node directories list %v", h, l)
			}
		}
	}
	if !strings.Contains(accountRule, `(variables.kind != "volume-job" && variables.account in variables.held && variables.heldFor in variables.held[variables.account])`) {
		t.Errorf("the account rule: %s", accountRule)
	}
	if strings.Count(hostRule, `|| (p in variables.held && variables.heldFor in variables.held[p])`) != 2 {
		t.Errorf("the node directories rule, for a session's and a template's: %s", hostRule)
	}
	if !strings.Contains(vars["held"], `variables.kind == "session" ? variables.sessionHeld : variables.templateHeld`) ||
		!strings.Contains(vars["heldFor"], `variables.kind == "session" || variables.agent != "" ? variables.agent`) ||
		!strings.Contains(vars["heldFor"], `labels["app"].substring(6)`) ||
		!strings.Contains(vars["agent"], `object.spec.template.metadata.labels["agent"]`) {
		t.Errorf("whose Job it is: held %q, heldFor %q, agent %q", vars["held"], vars["heldFor"], vars["agent"])
	}
	// Each held one is what its agents' templates name, and every
	// template's own is held to it, but an attended agent's.
	for cron, s := range r.crons {
		name, ok := strings.CutPrefix(cron, "agent-")
		if !ok {
			continue
		}
		var own []string
		if name != "w" && name != "v" && name != "h" && name != "studio" {
			continue
		}
		if s.ServiceAccountName == "agent-desk" {
			own = append(own, s.ServiceAccountName)
		}
		for _, v := range s.Volumes {
			if v.HostPath != nil && strings.HasPrefix(v.HostPath.Path, "/srv/") {
				own = append(own, v.HostPath.Path)
			}
		}
		for _, o := range own {
			inSession, inTemplate := slices.Contains(session[o], name), slices.Contains(template[o], name)
			switch name {
			case "studio":
				if !inSession || inTemplate {
					t.Errorf("studio's %s: for its sessions %v, for its template %v", o, inSession, inTemplate)
				}
			case "w":
				if !inSession || !inTemplate {
					t.Errorf("w's %s: for its sessions %v, for its template %v", o, inSession, inTemplate)
				}
			case "h":
				if inSession || !inTemplate {
					t.Errorf("h's %s: for sessions %v, for its template %v", o, inSession, inTemplate)
				}
			}
		}
	}
}
