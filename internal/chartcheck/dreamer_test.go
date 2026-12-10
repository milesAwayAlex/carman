package chartcheck

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// dreamerPod is the dreamer's rendered pod spec.
func dreamerPod(t *testing.T, docs []map[string]any) map[string]any {
	t.Helper()
	for _, p := range pods(docs) {
		if p.where == "CronJob/dreamer" {
			return p.spec
		}
	}
	t.Fatal("no dreamer CronJob")
	return nil
}

// mounts are a container's mounts, PATH=VOLUME, with :ro where read-only.
func mounts(c map[string]any) []string {
	var out []string
	for _, m := range items(c["volumeMounts"]) {
		ro, _ := m["readOnly"].(bool)
		out = append(out, str(m["mountPath"])+"="+str(m["name"])+map[bool]string{true: ":ro"}[ro])
	}
	return out
}

// TestM4_TheDreamerReadsTheWholeDefinition (ADR new-dreamer-answers): with
// its definitions (the default), the dreamer may read the installation's
// whole definition beside the rendered agents.yaml: an init container lays
// the deployed bundle's files out in a volume of the pod, which the
// dreamer mounts read-only and is told it may read. Without, neither is
// there.
func TestM4_TheDreamerReadsTheWholeDefinition(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true")
	if err != nil {
		t.Fatal(err)
	}
	spec := dreamerPod(t, docs)
	inits := items(spec["initContainers"])
	if len(inits) != 1 || str(inits[0]["name"]) != "definition" {
		t.Fatalf("init containers %v", inits)
	}
	if got := mounts(inits[0]); !slices.Equal(got, []string{"/etc/installation=installation:ro", "/definition=installation-tree"}) {
		t.Errorf("the init container's mounts %v", got)
	}
	layOut(t, inits[0])
	dreamer := items(spec["containers"])[0]
	got := mounts(dreamer)
	for _, want := range []string{"/etc/agent/definitions=definitions:ro", "/etc/agent/installation=installation-tree:ro"} {
		if !slices.Contains(got, want) {
			t.Errorf("the dreamer does not mount %s: %v", want, got)
		}
	}
	if v, _ := env(dreamer, "CMEM_ROUTINE_READ"); v != "/etc/agent/definitions:/etc/agent/installation" {
		t.Errorf("CMEM_ROUTINE_READ %q", v)
	}
	vols := map[string]map[string]any{}
	for _, v := range items(spec["volumes"]) {
		vols[str(v["name"])] = v
	}
	if str(dig(vols["installation"], "configMap", "name")) != "installation" || dig(vols["installation"], "configMap", "optional") != true {
		t.Errorf("the bundle's volume %v", vols["installation"])
	}
	if _, ok := dig(vols["installation-tree"], "emptyDir").(map[string]any); !ok {
		t.Errorf("the laid-out definition's volume %v", vols["installation-tree"])
	}

	docs, err = helmTemplate(t, "--set", "dispatcher.enabled=true", "--set", "dreamer.definitions=false")
	if err != nil {
		t.Fatal(err)
	}
	spec = dreamerPod(t, docs)
	if len(items(spec["initContainers"])) > 0 || len(items(spec["volumes"])) > 0 && slices.ContainsFunc(items(spec["volumes"]), func(v map[string]any) bool {
		return strings.HasPrefix(str(v["name"]), "installation")
	}) {
		t.Errorf("without definitions the dreamer still has the definition: %v", spec)
	}
	if v, ok := env(items(spec["containers"])[0], "CMEM_ROUTINE_READ"); ok {
		t.Errorf("without definitions CMEM_ROUTINE_READ is %q", v)
	}
}

// layOut runs a definition init container's script on a bundle of a
// small definition, at paths of the test's own, and checks the files are
// laid out without the history, the commit in .deployed; and that with no
// bundle it lays out nothing and does not fail the pod.
func layOut(t *testing.T, c map[string]any) {
	t.Helper()
	cmd, _ := c["command"].([]any)
	if len(cmd) != 3 || cmd[0] != "sh" || cmd[1] != "-c" {
		t.Fatalf("the init container's command %v", cmd)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	src, etc, tree := filepath.Join(dir, "src"), filepath.Join(dir, "etc"), filepath.Join(dir, "tree")
	for _, d := range []string{filepath.Join(src, "routines"), etc, tree} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"values.yaml": "agents:\n  - name: lead\n    addsHardItems: 1\n", "routines/probe.md": "# Probe\n"}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "the definition")
	git("bundle", "create", "-q", filepath.Join(etc, "definition.bundle"), "HEAD", "--branches")
	script := strings.NewReplacer("/etc/installation/", etc+"/", "/definition/", tree+"/").Replace(cmd[2].(string))
	run := func() {
		t.Helper()
		c := exec.Command("sh", "-c", script)
		c.Env = append(os.Environ(), "HOME="+dir)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("the script failed: %v\n%s", err, out)
		}
	}
	run()
	for name, body := range files {
		if got, err := os.ReadFile(filepath.Join(tree, name)); err != nil || string(got) != body {
			t.Errorf("%s laid out as %q (%v)", name, got, err)
		}
	}
	if d, err := os.ReadFile(filepath.Join(tree, ".deployed")); err != nil || !strings.Contains(string(d), "the definition") {
		t.Errorf(".deployed %q (%v)", d, err)
	}
	for _, gone := range []string{".git", "tree"} {
		if _, err := os.Stat(filepath.Join(tree, gone)); err == nil {
			t.Errorf("%s is left in the laid-out definition", gone)
		}
	}
	if err := os.Remove(filepath.Join(etc, "definition.bundle")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	run()
	if left, _ := os.ReadDir(tree); len(left) != 0 {
		t.Errorf("with no bundle, laid out %v", left)
	}
}

// restricted is the answering agent as the definition change proposes it:
// a lifecycle agent held to named tools (ADR 0061), with the definition.
const restricted = `{"name":"answerer","lifecycle":"sessions","definition":true,"writtenBy":["dreamer"],` +
	`"tools":{"run":["dispatcher reply","dispatcher task finish","cmem recall","cmem get"]}}`

// answering is an installation whose dreamer's routines are sessions, with
// an agent that may answer its questions.
var answering = []string{"--set", "dispatcher.enabled=true", "--set", "dreamer.dispatched=true", "--set", "dreamer.lifecycle=sessions",
	"--set-json", `agents=[` + restricted + `,{"name":"lead","lifecycle":"sessions","tools":"all","writtenBy":["dreamer"]},{"name":"desk","lifecycle":"sessions","tools":"all"}]`}

// dispatcherEnv is the dispatcher's environment as rendered.
func dispatcherEnv(t *testing.T, docs []map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range pods(docs) {
		if p.where != "Deployment/dispatcher" {
			continue
		}
		for _, e := range items(items(p.spec["containers"])[0]["env"]) {
			out[str(e["name"])] = str(e["value"])
		}
	}
	if len(out) == 0 {
		t.Fatal("no dispatcher")
	}
	return out
}

// TestR2_TheDreamersQuestionsGoToTheAnswererItNames (ADR
// new-dreamer-answers): unset, the dispatcher is told of no answerer;
// set, it is told the agent, the day's count, the task's budget and the
// time to answer. Either way the dreamer is given no grant: the
// dispatcher makes the answering task itself, and the dreamer cannot make
// tasks or items of its own.
func TestR2_TheDreamersQuestionsGoToTheAnswererItNames(t *testing.T) {
	docs, err := helmTemplate(t, answering...)
	if err != nil {
		t.Fatal(err)
	}
	env := dispatcherEnv(t, docs)
	if v, ok := env["DISPATCHER_QUESTIONS"]; ok {
		t.Errorf("unset, the dispatcher is told of an answerer: %q", v)
	}
	if strings.Contains(env["DISPATCHER_ITEM_ADDERS"], "dreamer") {
		t.Errorf("unset, the dreamer has a grant: %s", env["DISPATCHER_ITEM_ADDERS"])
	}

	docs, err = helmTemplate(t, append(slices.Clone(answering), "--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.perDay=3",
		"--set", "dreamer.questions.budget=4000000", "--set", "dreamer.questions.withinMinutes=90")...)
	if err != nil {
		t.Fatal(err)
	}
	env = dispatcherEnv(t, docs)
	var q struct {
		Answerer      string `json:"answerer"`
		PerDay        int    `json:"perDay"`
		Budget        int64  `json:"budget"`
		WithinMinutes int    `json:"withinMinutes"`
	}
	if err := json.Unmarshal([]byte(env["DISPATCHER_QUESTIONS"]), &q); err != nil {
		t.Fatalf("DISPATCHER_QUESTIONS %q: %v", env["DISPATCHER_QUESTIONS"], err)
	}
	if q.Answerer != "answerer" || q.PerDay != 3 || q.Budget != 4000000 || q.WithinMinutes != 90 {
		t.Errorf("DISPATCHER_QUESTIONS: %+v", q)
	}
	if strings.Contains(env["DISPATCHER_ITEM_ADDERS"], "dreamer") {
		t.Errorf("set, the dreamer has a grant: %s", env["DISPATCHER_ITEM_ADDERS"])
	}
}

// TestM4_ARestrictedAgentReadsTheDefinitionLaidOut (ADR
// new-dreamer-answers, ADR 0061): an agent held to named tools with the
// definition cannot open its bundle; it is laid out for it, read-only, at
// /etc/agent/installation, which it is told it may read beside what its
// entry names. An agent with every tool keeps the bundle alone
// (agent-definition clone).
func TestM4_ARestrictedAgentReadsTheDefinitionLaidOut(t *testing.T) {
	docs, err := helmTemplate(t, "--set", "dispatcher.enabled=true", "--set-json", `agents=[`+restricted+`,`+
		`{"name":"reader","lifecycle":"sessions","definition":true,"tools":{"memory":true,"read":["/srv/notes"]}},`+
		`{"name":"lead","lifecycle":"sessions","definition":true,"tools":"all"}]`)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, p := range pods(docs) {
		var reads string
		switch p.where {
		case "CronJob/agent-answerer":
			reads = "/etc/agent/installation"
		case "CronJob/agent-reader":
			reads = "/srv/notes:/etc/agent/installation"
		case "CronJob/agent-lead":
		default:
			continue
		}
		seen++
		c := items(p.spec["containers"])[0]
		inits := items(p.spec["initContainers"])
		hasInit := slices.ContainsFunc(inits, func(c map[string]any) bool { return str(c["name"]) == "definition" })
		hasMount := slices.Contains(mounts(c), "/etc/agent/installation=definition-tree:ro")
		got, _ := env(c, "CMEM_ROUTINE_READ")
		if reads == "" {
			if hasInit || hasMount {
				t.Errorf("%s, with every tool, has the definition laid out", p.where)
			}
			continue
		}
		if !hasInit || !hasMount || got != reads {
			t.Errorf("%s: init %v, mount %v, CMEM_ROUTINE_READ %q (want %q)", p.where, hasInit, hasMount, got, reads)
		}
		for _, i := range inits {
			if str(i["name"]) == "definition" {
				if m := mounts(i); !slices.Equal(m, []string{"/etc/installation=definition:ro", "/definition=definition-tree"}) {
					t.Errorf("%s: the init container's mounts %v", p.where, m)
				}
				if p.where == "CronJob/agent-answerer" {
					layOut(t, i)
				}
			}
		}
	}
	if seen != 3 {
		t.Errorf("found %d of the 3 agents", seen)
	}
}

// TestR2_AnAnswererThatCannotAnswerIsRefused: the chart refuses an
// answerer that is no agent, one whose work is not tasks (attended or
// standing), one with every tool or with tools that do more than read and
// reply (memory writes, MCP tools, a command beyond dispatcher reply and
// task finish and cmem recall and get: its brief quotes memory any agent
// wrote, ADR 0061), one whose writtenBy does not name the dreamer, a
// dreamer whose routines are not sessions or with the dispatcher off, a
// word it does not know, and a count, budget or time that is not a whole
// number from 1.
func TestR2_AnAnswererThatCannotAnswerIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"nobody":           {[]string{"--set", "dreamer.questions.answerer=gone"}, `"gone" is not an agent here`},
		"attended":         {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"attended","tools":"all","writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "work is not tasks"},
		"standing":         {[]string{"--set-json", `agents=[{"name":"a","interactive":true,"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "work is not tasks"},
		"every tool":       {[]string{"--set", "dreamer.questions.answerer=lead"}, "tools are not named"},
		"not written to":   {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"sessions","tools":{"run":["cmem get"]}}]`, "--set", "dreamer.questions.answerer=a"}, "writtenBy does not name dreamer"},
		"memory writes":    {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"sessions","tools":{"memory":true},"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "tools.memory gives it the whole memory command"},
		"a send":           {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"sessions","tools":{"run":["dispatcher reply","dispatcher send"]},"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, `tools.run names "dispatcher send"`},
		"the owner told":   {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"sessions","tools":{"run":["notify-owner send"]},"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, `tools.run names "notify-owner send"`},
		"mcp tools":        {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"sessions","mcp":{"t":"https://mcp.example.com/mcp"},"tools":{"mcp":{"t":["get_issue"]}},"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "tools.mcp names MCP tools"},
		"no sessions":      {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.lifecycle=", "--set", "dreamer.dispatched=false"}, "dreamer.lifecycle: sessions"},
		"no dispatcher":    {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dispatcher.enabled=false"}, "needs the dispatcher"},
		"a word unknown":   {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.perday=3"}, "dreamer.questions.perday is not one of"},
		"a count of none":  {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.perDay=0"}, "dreamer.questions.perDay"},
		"a part of budget": {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.budget=1.5"}, "dreamer.questions.budget"},
		"no time":          {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.withinMinutes=0"}, "dreamer.questions.withinMinutes"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := helmTemplate(t, append(slices.Clone(answering), c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the render: %v, want a failure saying %q", err, c.says)
			}
		})
	}
}
