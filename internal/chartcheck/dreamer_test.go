package chartcheck

import (
	"encoding/json"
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
	if script := strings.Join(func() []string {
		var s []string
		for _, a := range inits[0]["command"].([]any) {
			s = append(s, a.(string))
		}
		return s
	}(), " "); !strings.Contains(script, "git clone -q \"$b\" /definition/tree") || !strings.Contains(script, "rm -rf /definition/tree/.git") {
		t.Errorf("the init container does not lay out the bundle without its history: %s", script)
	}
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

// answering is an installation whose dreamer's routines are sessions, with
// an agent that may answer its questions.
var answering = []string{"--set", "dispatcher.enabled=true", "--set", "dreamer.dispatched=true", "--set", "dreamer.lifecycle=sessions",
	"--set-json", `agents=[{"name":"answerer","lifecycle":"sessions","tools":"all","writtenBy":["dreamer"]},{"name":"lead","lifecycle":"sessions","tools":"all"}]`}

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
// new-dreamer-answers): unset, the dispatcher is told of no answerer and
// the dreamer has no grant; set, it is told the agent, and the dreamer's
// grant is perDay tasks a day of at most budget each.
func TestR2_TheDreamersQuestionsGoToTheAnswererItNames(t *testing.T) {
	docs, err := helmTemplate(t, answering...)
	if err != nil {
		t.Fatal(err)
	}
	env := dispatcherEnv(t, docs)
	if v, ok := env["DISPATCHER_QUESTIONS_ANSWERER"]; ok {
		t.Errorf("unset, the dispatcher is told of an answerer: %q", v)
	}
	if strings.Contains(env["DISPATCHER_ITEM_ADDERS"], "dreamer") {
		t.Errorf("unset, the dreamer has a grant: %s", env["DISPATCHER_ITEM_ADDERS"])
	}

	docs, err = helmTemplate(t, append(answering, "--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.perDay=3",
		"--set", "dreamer.questions.budget=4000000")...)
	if err != nil {
		t.Fatal(err)
	}
	env = dispatcherEnv(t, docs)
	if env["DISPATCHER_QUESTIONS_ANSWERER"] != "answerer" {
		t.Errorf("the answerer: %q", env["DISPATCHER_QUESTIONS_ANSWERER"])
	}
	var adders map[string]struct {
		Items  int   `json:"items"`
		Budget int64 `json:"budget"`
	}
	if err := json.Unmarshal([]byte(env["DISPATCHER_ITEM_ADDERS"]), &adders); err != nil {
		t.Fatalf("DISPATCHER_ITEM_ADDERS %q: %v", env["DISPATCHER_ITEM_ADDERS"], err)
	}
	if g := adders["dreamer"]; g.Items != 3 || g.Budget != 4000000 {
		t.Errorf("the dreamer's grant: %+v", g)
	}
}

// TestR2_AnAnswererThatCannotAnswerIsRefused: the chart refuses an
// answerer that is no agent, one whose work is not tasks (attended or
// standing), one whose writtenBy does not name the dreamer, a dreamer whose
// routines are not sessions, and a count or budget that is not a whole
// number from 1.
func TestR2_AnAnswererThatCannotAnswerIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"nobody":           {[]string{"--set", "dreamer.questions.answerer=gone"}, `"gone" is not an agent here`},
		"attended":         {[]string{"--set-json", `agents=[{"name":"a","lifecycle":"attended","tools":"all","writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "work is not tasks"},
		"standing":         {[]string{"--set-json", `agents=[{"name":"a","interactive":true,"writtenBy":["dreamer"]}]`, "--set", "dreamer.questions.answerer=a"}, "work is not tasks"},
		"not written to":   {[]string{"--set", "dreamer.questions.answerer=lead"}, "writtenBy does not name dreamer"},
		"no sessions":      {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.lifecycle=", "--set", "dreamer.dispatched=false"}, "dreamer.lifecycle: sessions"},
		"a count of none":  {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.perDay=0"}, "dreamer.questions.perDay"},
		"a part of budget": {[]string{"--set", "dreamer.questions.answerer=answerer", "--set", "dreamer.questions.budget=1.5"}, "dreamer.questions.budget"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := helmTemplate(t, append(slices.Clone(answering), c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the render: %v, want a failure saying %q", err, c.says)
			}
		})
	}
}
