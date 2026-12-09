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
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// helmTemplate renders the chart with the images set and args after them;
// it returns helm's error rather than failing, for a render that should.
func helmTemplate(t *testing.T, args ...string) ([]map[string]any, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("no helm")
	}
	_, here, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(here), "..", "..", "charts", "carman")
	// helm reads the chart in a process of its own: read every file here
	// too, so that go test counts them as inputs.
	if err := filepath.WalkDir(chart, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			_, err = os.ReadFile(p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("helm", append([]string{"template", "t", chart, "--set", "memory.image=m:0",
		"--set", "agent.image=a:0", "--set", "dispatcher.image=d:0", "--set", "backup.enabled=false"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, errors.New(errb.String())
	}
	var docs []map[string]any
	dec := yaml.NewDecoder(&out)
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if d != nil {
			docs = append(docs, d)
		}
	}
	return docs, nil
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func items(v any) []map[string]any {
	var out []map[string]any
	l, _ := v.([]any)
	for _, x := range l {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

// pod is a rendered pod spec and the object it is in.
type pod struct {
	where string
	spec  map[string]any
}

// pods are the pod specs of every workload the chart renders.
func pods(docs []map[string]any) []pod {
	var out []pod
	for _, d := range docs {
		where := str(d["kind"]) + "/" + str(dig(d, "metadata", "name"))
		for _, path := range [][]string{{"spec", "template", "spec"}, {"spec", "jobTemplate", "spec", "template", "spec"}} {
			if s, ok := dig(d, path...).(map[string]any); ok {
				out = append(out, pod{where, s})
			}
		}
	}
	return out
}

func env(c map[string]any, name string) (string, bool) {
	for _, e := range items(c["env"]) {
		if str(e["name"]) == name {
			return str(e["value"]), true
		}
	}
	return "", false
}

// TestR9_EachAgentSharesItsOwnFolder: with agent.share.nodePath, every
// agent's pod (a standing one, a job, a dispatched job) mounts its own
// folder of the node directory, NAME, at /share, and nothing else of it;
// an init container makes that folder as the agent, and the pod is told
// where the owner sees it. An entry with share: false, and the platform's
// own templates, have none. ADR 0098: the owner reviews a
// document an agent put there.
func TestR9_EachAgentSharesItsOwnFolder(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "agent.share.nodePath=/srv/share/", "--set", "agent.share.ownerPath=~/share", "--set", "agent.share.fsType=virtiofs",
		"--set-json", `agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]},`+
			`{"name":"later","routines":["x"],"dispatched":true,"schedule":"0 * * * *"},{"name":"quiet","routines":["x"],"share":false}]`)
	if err != nil {
		t.Fatal(err)
	}
	shared := map[string]bool{}
	for _, p := range pods(docs) {
		var name string
		var agent map[string]any
		for _, c := range items(p.spec["containers"]) {
			if str(c["name"]) == "agent" {
				agent = c
				name, _ = env(c, "AGENT_NAME")
			}
		}
		var share map[string]any
		for _, v := range items(p.spec["volumes"]) {
			if hp, ok := v["hostPath"].(map[string]any); ok && strings.HasPrefix(str(hp["path"]), "/srv/share") {
				if share != nil || str(v["name"]) != "share" {
					t.Errorf("%s: the shared folders' directory is a volume more than once, or not as share: %v", p.where, v)
				}
				share = v
			}
		}
		want := agent != nil && name != "quiet" && p.where != "CronJob/notify" && p.where != "CronJob/agent-usage"
		if !want {
			// Another init container (the dreamer's, which lays out the
			// definition) is not the share's.
			if share != nil || slices.ContainsFunc(items(p.spec["initContainers"]), func(c map[string]any) bool { return str(c["name"]) == "share-folder" }) {
				t.Errorf("%s (%q): has a shared folder, or an init container, where it should have none", p.where, name)
			}
			if agent != nil {
				if v, ok := env(agent, "AGENT_SHARE"); ok {
					t.Errorf("%s: told of a shared folder it does not have: %s", p.where, v)
				}
			}
			continue
		}
		if share == nil {
			t.Errorf("%s (%s): no shared folder", p.where, name)
			continue
		}
		if hp := share["hostPath"].(map[string]any); str(hp["path"]) != "/srv/share" || str(hp["type"]) != "DirectoryOrCreate" {
			t.Errorf("%s: the share volume is %v, not the node directory /srv/share, made if missing", p.where, hp)
		}
		// The agent's container mounts its own folder alone.
		for _, c := range items(p.spec["containers"]) {
			for _, m := range items(c["volumeMounts"]) {
				if str(m["name"]) != "share" {
					continue
				}
				if str(c["name"]) != "agent" || str(m["mountPath"]) != "/share" || str(m["subPath"]) != name {
					t.Errorf("%s: container %s mounts the shared folders' directory as %v, not its own folder %s at /share", p.where, c["name"], m, name)
				}
				shared[name] = true
			}
		}
		if v, _ := env(agent, "AGENT_SHARE"); v != "/share" {
			t.Errorf("%s: AGENT_SHARE is %q", p.where, v)
		}
		if v, _ := env(agent, "AGENT_SHARE_FSTYPE"); v != "virtiofs" {
			t.Errorf("%s: the owner's folder's file system is %q, not virtiofs", p.where, v)
		}
		if v, _ := env(agent, "AGENT_SHARE_OWNER_PATH"); v != "~/share/"+name {
			t.Errorf("%s: the owner's path is %q, not ~/share/%s", p.where, v, name)
		}
		// The init container makes this agent's folder, as the agent.
		inits := items(p.spec["initContainers"])
		if len(inits) != 1 || str(inits[0]["name"]) != "share-folder" {
			t.Errorf("%s: init containers %v, not share-folder alone", p.where, inits)
			continue
		}
		cmd, _ := inits[0]["command"].([]any)
		if len(cmd) == 0 || cmd[len(cmd)-1] != name || dig(inits[0], "securityContext", "allowPrivilegeEscalation") != false {
			t.Errorf("%s: share-folder runs %v, not for %s, or may gain privileges", p.where, cmd, name)
		}
		if dig(p.spec, "securityContext", "runAsUser") != 10001 {
			t.Errorf("%s: the folder is not made as the agent's user", p.where)
		}
	}
	for _, n := range []string{"desk", "job", "later"} {
		if !shared[n] {
			t.Errorf("agent %s has no pod with its shared folder", n)
		}
	}
}

// TestR9_NoShareUnlessNamed: without agent.share.nodePath no pod has a
// shared folder; a node path that is not absolute is refused.
func TestR9_NoShareUnlessNamed(t *testing.T) {
	agents := `agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]}]`
	docs, err := helmTemplate(t, "--set-json", agents)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods(docs) {
		for _, v := range items(p.spec["volumes"]) {
			if str(v["name"]) == "share" {
				t.Errorf("%s: a shared folder with none named", p.where)
			}
		}
	}
	if _, err := helmTemplate(t, "--set", "agent.share.nodePath=srv/share", "--set-json", agents); err == nil ||
		!strings.Contains(err.Error(), "not an absolute path") {
		t.Errorf("a relative node path is not refused: %v", err)
	}
}
