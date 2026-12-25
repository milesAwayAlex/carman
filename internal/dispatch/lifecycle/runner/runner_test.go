package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/cachetrim"
	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// fakeAPI is as much of the Kubernetes API as the runner uses, for one
// namespace: CronJobs to read, claims, Jobs and pods.
type fakeAPI struct {
	mu       sync.Mutex
	cronjobs map[string]map[string]any
	claims   map[string]map[string]any
	jobs     map[string]map[string]any
	pods     map[string]map[string]any
	// deleted names what was deleted, in order.
	deleted []string
}

func newFake(t *testing.T) (*fakeAPI, *kube.Client) {
	f := &fakeAPI{cronjobs: map[string]map[string]any{}, claims: map[string]map[string]any{},
		jobs: map[string]map[string]any{}, pods: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &kube.Client{Base: srv.URL, Namespace: "ns", HTTP: srv.Client()}
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var store map[string]map[string]any
	rest := ""
	for prefix, m := range map[string]map[string]map[string]any{
		"/apis/batch/v1/namespaces/ns/cronjobs":        f.cronjobs,
		"/apis/batch/v1/namespaces/ns/jobs":            f.jobs,
		"/api/v1/namespaces/ns/persistentvolumeclaims": f.claims,
		"/api/v1/namespaces/ns/pods":                   f.pods,
	} {
		if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
			store, rest = m, strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")
		}
	}
	if store == nil {
		http.Error(w, `{"reason":"NotFound"}`, http.StatusNotFound)
		return
	}
	switch {
	case r.Method == http.MethodGet && rest == "":
		sel := r.URL.Query().Get("labelSelector")
		var items []any
		for _, o := range store {
			if selects(o, sel) {
				items = append(items, o)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodGet:
		o, ok := store[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"reason":"NotFound"}`)
			return
		}
		json.NewEncoder(w).Encode(o)
	case r.Method == http.MethodPost:
		var o map[string]any
		json.NewDecoder(r.Body).Decode(&o)
		name, _ := kube.Dig(o, "metadata", "name").(string)
		if _, ok := store[name]; ok {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"reason":"AlreadyExists"}`)
			return
		}
		if md, ok := o["metadata"].(map[string]any); ok && md["uid"] == nil {
			md["uid"] = "uid-" + name
		}
		store[name] = o
		json.NewEncoder(w).Encode(o)
	case r.Method == http.MethodDelete:
		o, ok := store[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"reason":"NotFound"}`)
			return
		}
		var opts struct {
			Preconditions struct {
				UID string `json:"uid"`
			} `json:"preconditions"`
		}
		json.NewDecoder(r.Body).Decode(&opts)
		if u := opts.Preconditions.UID; u != "" && kube.Dig(o, "metadata", "uid") != u {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"reason":"Conflict"}`)
			return
		}
		f.deleted = append(f.deleted, rest)
		delete(store, rest)
		io.WriteString(w, `{}`)
	}
}

func selects(o map[string]any, sel string) bool {
	if sel == "" {
		return true
	}
	labels, _ := kube.Dig(o, "metadata", "labels").(map[string]any)
	for _, kv := range strings.Split(sel, ",") {
		k, v, _ := strings.Cut(kv, "=")
		if labels[k] != v {
			return false
		}
	}
	return true
}

// cronJob is an agent's CronJob as the chart makes one, much reduced.
func cronJob(name string) map[string]any {
	var cj map[string]any
	json.Unmarshal([]byte(`{"metadata":{"name":"`+name+`","labels":{"app":"x"}},"spec":{"suspend":true,"jobTemplate":{"spec":{
		"backoffLimit":0,"activeDeadlineSeconds":3600,"template":{"metadata":{"labels":{"agent":"builder"}},"spec":{
		"restartPolicy":"Never",
		"containers":[{"name":"agent","image":"registry/agent:warm","args":["build"],"workingDir":"/work",
		  "env":[{"name":"CMEM_ROUTINE_MODELS","value":"claude-opus-5-5,claude-sonnet-5-5"},{"name":"AGENT_EFFORT","value":"high"},{"name":"AGENT_NAME","value":"builder"}],
		  "volumeMounts":[{"name":"home","mountPath":"/home/agent"},{"name":"work","mountPath":"/work"},{"name":"sessions","mountPath":"/var/lib/agent/conversations","subPath":"builder"}]}],
		"volumes":[{"name":"home","emptyDir":{}},{"name":"work","emptyDir":{}},{"name":"sessions","persistentVolumeClaim":{"claimName":"agent-sessions"}}]}}}}}}`), &cj)
	return cj
}

type harness struct {
	t       *testing.T
	api     *fakeAPI
	records *records.Service
	mem     *records.Memory
	runner  *Runner
	starter *kube.Starter
	now     time.Time

	mu        sync.Mutex
	submitted []dispatch.TaskSpec
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	api, client := newFake(t)
	api.cronjobs["agent-builder"] = cronJob("agent-builder")
	h := &harness{t: t, api: api, now: time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)}
	h.mem = records.NewMemory()
	h.mem.Now = h.clock
	h.records = &records.Service{Store: h.mem, Now: h.clock, Agents: func(n string) bool { return n == "builder" },
		Tell: func(context.Context, string, string) error { return nil }}
	h.starter = &kube.Starter{Client: client}
	h.runner = &Runner{
		Config: Config{Agents: map[string]bool{"builder": true}, VolumeSize: "2Gi", StorageClass: "local", CacheClaim: "agent-caches",
			CacheAgents: map[string]bool{"builder": true}},
		Records: h.records, Kube: client, Starter: h.starter, Now: h.clock,
		Submit: func(_ context.Context, ts dispatch.TaskSpec) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			for _, x := range h.submitted {
				if x.ID == ts.ID {
					return nil
				}
			}
			h.submitted = append(h.submitted, ts)
			return nil
		},
	}
	h.starter.Amend = h.runner.Amend
	h.records.Starter = h.runner
	return h
}

func (h *harness) clock() time.Time { return h.now }

// pod is a pod the runner made for a session.
func (h *harness) pod(name, session string) {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	h.api.pods[name] = map[string]any{"metadata": map[string]any{"name": name, "labels": map[string]any{"session": session, "lifecycle": "session"}},
		"status": map[string]any{"phase": "Running"}}
}

func (h *harness) task(title string) records.Task {
	h.t.Helper()
	t, err := h.records.CreateAs(context.Background(), "owner", "", records.NewTask{Title: title, Brief: "Do " + title, Agent: "builder"})
	if err != nil {
		h.t.Fatal(err)
	}
	t, _, _ = h.records.Task(context.Background(), t.ID)
	return t
}

func env(c map[string]any) map[string]string {
	out := map[string]string{}
	for _, e := range asList(c["env"]) {
		m := e.(map[string]any)
		out[m["name"].(string)] = m["value"].(string)
	}
	return out
}

// A task's first session: its profile frozen from the agent's job template
// and the task, its volume made, its pod's start submitted (once, however
// often it is begun).
func TestR6_BeginStartsTheFirstSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a change")
	if len(task.Sessions) != 1 {
		t.Fatalf("the task has %d sessions after its creation; want 1 (records call Begin)", len(task.Sessions))
	}
	s, _, _ := h.records.Session(ctx, task.Sessions[0])
	if s.Profile.Image != "registry/agent:warm" || s.Profile.Model != "claude-opus-5-5" || s.Profile.Effort != "high" || s.Profile.Cwd != "/session/work" {
		t.Errorf("profile = %+v; want the template's image, its first model and effort, cwd /session/work", s.Profile)
	}
	if s.Volume != "session-"+s.ID {
		t.Errorf("volume = %q; want session-%s", s.Volume, s.ID)
	}
	claim := h.api.claims[s.Volume]
	if kube.Dig(claim, "spec", "storageClassName") != "local" || kube.Dig(claim, "spec", "resources", "requests", "storage") != "2Gi" {
		t.Errorf("claim = %v; want class local, 2Gi", claim["spec"])
	}
	again, err := h.runner.Begin(ctx, task.ID)
	if err != nil || again.ID != s.ID {
		t.Fatalf("Begin again = %v, %v; want the same session", again.ID, err)
	}
	if len(h.submitted) != 1 || h.submitted[0].ID != "lifecycle-start/"+s.ID || h.submitted[0].Class != "agent-builder" {
		t.Fatalf("submitted = %+v; want one start of the session, of agent-builder", h.submitted)
	}
	if h.submitted[0].AttemptTimeout < 12*time.Hour {
		t.Errorf("attempt timeout %v; want the pod's deadline and more", h.submitted[0].AttemptTimeout)
	}
	if len(h.api.claims) != 1 {
		t.Errorf("%d claims; want one", len(h.api.claims))
	}
}

// The Job of a session's wake: the agent's own template, with the
// session's volume in place of the shared conversations, the supervisor
// first, the frozen image, the pod's deadline and labels to find it by.
func TestR6_AmendMakesTheSessionsJob(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	// The first pod said its harness and image.
	h.api.pods["p1"] = map[string]any{"metadata": map[string]any{"name": "p1", "labels": map[string]any{"session": sid, "lifecycle": "session"}},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"imageID": "registry/agent@sha256:abc"}}}}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332", Flags: []string{"--permission-mode", "bypassPermissions"}}); err != nil {
		t.Fatal(err)
	}
	a := dispatch.Attempt{Task: h.submitted[0], Number: 1, Name: dispatch.AttemptName(h.submitted[0].ID, 1)}
	if err := h.starter.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	job := h.api.jobs[kube.JobName(a.Task.ID, 1)]
	if job == nil {
		t.Fatalf("no job; jobs: %v", h.api.jobs)
	}
	if kube.Dig(job, "spec", "activeDeadlineSeconds") != float64(12*3600) {
		t.Errorf("deadline = %v; want 12h", kube.Dig(job, "spec", "activeDeadlineSeconds"))
	}
	if kube.Dig(job, "spec", "template", "metadata", "labels", "session") != sid || kube.Dig(job, "spec", "template", "metadata", "labels", "agent") != "builder" {
		t.Errorf("pod labels = %v; want the session's and the agent's", kube.Dig(job, "spec", "template", "metadata", "labels"))
	}
	c := asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any)
	// The image and the harness are the agent's current ones at each wake.
	if c["image"] != "registry/agent:warm" {
		t.Errorf("image = %v; want the template's", c["image"])
	}
	if cmd, _ := json.Marshal(c["command"]); string(cmd) != `["dispatcher","supervise"]` || c["args"] != nil {
		t.Errorf("command = %s, args %v; want the supervisor and no arguments", cmd, c["args"])
	}
	e := env(c)
	if e["TASK_SESSION"] != sid || e["TASK_LIFECYCLE"] != "start" || e["SESSION_DIR"] != "/session" || e["HARNESS_CHANNEL"] != "" ||
		e["AGENT_CONVERSATIONS"] != "/session/projects" || e["SESSION_GRACE"] != "1m30s" || e["GOCACHE"] == "" || e["AGENT_EFFORT"] != "high" {
		t.Errorf("env = %v", e)
	}
	var p Profile
	if err := json.Unmarshal([]byte(e["SESSION_PROFILE"]), &p); err != nil || p.Harness != "2.1.332" || len(p.Flags) != 2 {
		t.Errorf("profile in env = %+v, %v", p, err)
	}
	mounts, _ := json.Marshal(c["volumeMounts"])
	if strings.Contains(string(mounts), `"sessions"`) || !strings.Contains(string(mounts), `{"mountPath":"/session","name":"session"}`) ||
		!strings.Contains(string(mounts), `"/var/cache/agent"`) {
		t.Errorf("mounts = %s; want the session's volume at /session and the caches, not the shared conversations", mounts)
	}
	vols, _ := json.Marshal(kube.Dig(job, "spec", "template", "spec", "volumes"))
	if strings.Contains(string(vols), "agent-sessions") || !strings.Contains(string(vols), `"claimName":"session-`+sid+`"`) {
		t.Errorf("volumes = %s", vols)
	}
	// A Job that is not a session's is left as it is.
	plain := dispatch.TaskSpec{ID: "plain", Class: "agent-builder", AttemptTimeout: time.Hour}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: plain, Number: 1, Name: "plain#1"}); err != nil {
		t.Fatal(err)
	}
	pc := asList(kube.Dig(h.api.jobs["plain-1"], "spec", "template", "spec", "containers"))[0].(map[string]any)
	if pc["command"] != nil || pc["image"] != "registry/agent:warm" {
		t.Errorf("a plain job was changed: %v", pc)
	}
}

// The shared caches go only into the pods of agents whose tools are all:
// a restricted agent's pod (the dreamer's) shares nothing writable with
// the others'.
func TestR6_ARestrictedAgentsPodHasNoSharedCaches(t *testing.T) {
	r := &Runner{Config: Config{Agents: map[string]bool{"builder": true, "dreamer": true}, CacheClaim: "agent-caches",
		CacheAgents: map[string]bool{"builder": true}}}
	for agent, want := range map[string]bool{"builder": true, "dreamer": false} {
		job, _ := kube.Dig(cronJob("agent-"+agent), "spec", "jobTemplate").(map[string]any)
		if err := r.amend(job, Session{ID: "s-" + agent, Agent: agent}, "session-s-"+agent, "start"); err != nil {
			t.Fatal(err)
		}
		spec, _ := json.Marshal(job)
		if got := strings.Contains(string(spec), "agent-caches") || strings.Contains(string(spec), "GOCACHE"); got != want {
			t.Errorf("agent %s: the caches mounted = %v, want %v: %s", agent, got, want, spec)
		}
	}
}

// What a pod reports goes on the record: the profile at the first start
// and not after, the tier and activity, commands, the wake for work.
func TestR6_ReportsGoOnTheRecord(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.pod("p2", sid)
	h.api.pods["other"] = map[string]any{"metadata": map[string]any{"name": "other", "labels": map[string]any{"session": "x", "lifecycle": "session"}}}
	if _, err := h.runner.Report(ctx, "builder", "other", Report{Session: sid, Kind: KindPod}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a pod made for another session: %v", err)
	}
	if _, err := h.runner.Report(ctx, "desk", "p1", Report{Session: sid, Kind: KindTurn}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another agent's pod: %v", err)
	}
	step := func(r Report) {
		t.Helper()
		r.Session = sid
		if _, err := h.runner.Report(ctx, "builder", "p1", r); err != nil {
			t.Fatal(err)
		}
	}
	reply, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if err != nil {
		t.Fatal(err)
	}
	pr := reply.(PodReply)
	if !pr.First || pr.Task.Brief != "Do a change" {
		t.Errorf("reply = %+v; want the first, with the task's brief", pr)
	}
	step(Report{Kind: KindTurn})
	s, _, _ := h.records.Session(ctx, sid)
	if s.Tier != records.TierPod || s.Activity != records.Turn || s.LastWakeKind != "start" {
		t.Errorf("after a turn: %s/%s, woken by %q", s.Tier, s.Activity, s.LastWakeKind)
	}
	code := 0
	at := h.now
	step(Report{Kind: KindRegistered, Command: &Command{ID: "1", Cmd: "go test ./...", Started: at}})
	step(Report{Kind: KindHeld})
	s, _, _ = h.records.Session(ctx, sid)
	if s.Tier != records.TierHeld || len(s.Commands) != 1 {
		t.Errorf("held: %s, commands %v", s.Tier, s.Commands)
	}
	step(Report{Kind: KindExited, Command: &Command{ID: "1", Cmd: "go test ./...", Started: at, Exited: &at, Code: &code}})
	step(Report{Kind: KindHot, Reason: "idle for the grace"})
	s, _, _ = h.records.Session(ctx, sid)
	if s.Tier != records.TierHot || s.Activity != records.NoHarn || s.Commands[0].Code == nil {
		t.Errorf("hot: %s/%s, commands %+v", s.Tier, s.Activity, s.Commands)
	}
	// A compaction's pod does not move the last wake, nor the profile.
	h.now = h.now.Add(time.Hour)
	reply, _ = h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Compact, Harness: "2.1.340"})
	s, _, _ = h.records.Session(ctx, sid)
	if !s.LastWake.Equal(h.now.Add(-time.Hour)) || s.Profile.Harness != "2.1.332" || reply.(PodReply).First {
		t.Errorf("after a compaction's pod: last wake %v, harness %s", s.LastWake, s.Profile.Harness)
	}
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: "nonsense"}); err == nil {
		t.Error("an unknown kind was taken")
	}
}

// A session whose pod went without a word is put on record as hot.
func TestR6_ReconcileFindsAPodGone(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.api.pods["p1"] = map[string]any{"metadata": map[string]any{"name": "p1", "labels": map[string]any{"lifecycle": "session", "session": sid}},
		"status": map[string]any{"phase": "Running"}}
	h.now = h.now.Add(5 * time.Minute)
	list, _ := h.records.Sessions(ctx, records.SessionFilter{})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 0 {
		t.Fatalf("with its pod running: %d, %v", n, err)
	}
	h.api.pods["p1"]["status"] = map[string]any{"phase": "Failed"}
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("with its pod failed: %d, %v", n, err)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.Tier != records.TierHot {
		t.Errorf("tier %s; want hot", s.Tier)
	}
}

// A session whose pod went without a word while commands it registered
// ran: they are on record as ended, and it is told which, with when its
// pod was found gone (ADR 0136); one with none running is told nothing.
func TestReconcileTellsTheCommandsThatEnded(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var told []string
	var refuse error
	h.runner.Tell = func(_ context.Context, to, body string) error {
		if refuse != nil {
			return refuse
		}
		told = append(told, to+": "+body)
		return nil
	}
	sid := h.task("a change").Sessions[0]
	other := h.task("another").Sessions[0]
	h.pod("p1", sid)
	h.pod("p2", other)
	for _, x := range []struct{ pod, sid string }{{"p1", sid}, {"p2", other}} {
		if _, err := h.runner.Report(ctx, "builder", x.pod, Report{Session: x.sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"}); err != nil {
			t.Fatal(err)
		}
	}
	since := h.now
	code := 0
	for _, r := range []Report{
		{Kind: KindRegistered, Command: &Command{ID: "1", Cmd: "go test ./...", Started: since}},
		{Kind: KindRegistered, Command: &Command{ID: "2", Cmd: "scripts/test.sh --strict", Started: since}},
		{Kind: KindExited, Command: &Command{ID: "2", Cmd: "scripts/test.sh --strict", Started: since, Exited: &since, Code: &code}},
		{Kind: KindRegistered, Command: &Command{ID: "3", Cmd: "sleep 600", Started: since}},
		{Kind: KindHeld},
	} {
		r.Session = sid
		if _, err := h.runner.Report(ctx, "builder", "p1", r); err != nil {
			t.Fatal(err)
		}
	}
	h.runner.Report(ctx, "builder", "p2", Report{Session: other, Kind: KindIdle})
	h.api.pods["p1"]["status"] = map[string]any{"phase": "Failed"}
	h.api.pods["p2"]["status"] = map[string]any{"phase": "Failed"}
	h.now = h.now.Add(5 * time.Minute)
	list, _ := h.records.Sessions(ctx, records.SessionFilter{})
	// The message not sent: the session is left as it was, to be told at
	// the next pass; the other goes hot.
	refuse = errors.New("the messages are not there")
	if n, err := h.runner.Reconcile(ctx, list); err == nil || n != 1 {
		t.Fatalf("reconcile, its message refused: %d, %v", n, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Tier != records.TierHeld || !runningCommands(s) {
		t.Fatalf("its message refused, the session is %s, commands %+v", s.Tier, s.Commands)
	}
	refuse = nil
	list, _ = h.records.Sessions(ctx, records.SessionFilter{})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("reconcile: %d, %v", n, err)
	}
	s, _, _ := h.records.Session(ctx, sid)
	for _, c := range s.Commands {
		if c.Exited == nil {
			t.Errorf("command %s still runs on record", c.ID)
		}
	}
	if runningCommands(s) {
		t.Error("the session holds commands its gone pod ran")
	}
	if len(told) != 1 {
		t.Fatalf("told %d: %q; want the one with commands", len(told), told)
	}
	want := "session/" + sid + ": The dispatcher: your pod ended without saying so (found gone at " + message.NoteTime(h.now) + ")"
	if !strings.HasPrefix(told[0], want) || !strings.Contains(told[0], "\n- `go test ./...` (since "+message.NoteTime(since)+")\n- `sleep 600` (since") ||
		strings.Contains(told[0], "test.sh") {
		t.Errorf("told %q", told[0])
	}
	// A later pass, with the list it read before or a new one: not told
	// again.
	h.runner.Reconcile(ctx, list)
	list, _ = h.records.Sessions(ctx, records.SessionFilter{})
	h.runner.Reconcile(ctx, list)
	if len(told) != 1 {
		t.Errorf("told again: %q", told[1:])
	}
}

// A compaction wakes a hot session in a pod of its own, and only a hot one.
func TestR6_WakeToCompact(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	if _, err := h.runner.Wake(ctx, sid, Compact, "/compact", "k1"); err == nil {
		t.Error("a session with a pod was woken to compact in another")
	}
	h.pod("p1", sid)
	h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindHot})
	id, err := h.runner.Wake(ctx, sid, Compact, "/compact", "k1")
	if err != nil {
		t.Fatal(err)
	}
	last := h.submitted[len(h.submitted)-1]
	var p kube.Payload
	json.Unmarshal(last.Payload, &p)
	if last.ID != id || id != CompactTask(sid, "k1") || p.Env["TASK_LIFECYCLE"] != "compact" || p.Env["TASK_INPUT"] != "/compact" ||
		p.Env["TASK_SESSION"] != sid || p.Env[EnvKey] != "k1" {
		t.Errorf("submitted %+v (%v)", last, p.Env)
	}
	// M2: in the sessions' pool, ahead of the other wakes.
	if last.Pool != Pool || last.Priority != PriorityCompact || h.submitted[0].Pool != Pool || h.submitted[0].Priority >= PriorityCompact {
		t.Errorf("pools and priorities: start %+v, compact %+v", h.submitted[0], last)
	}
	if _, err := h.runner.Wake(ctx, sid, "message", "", "k2"); err == nil {
		t.Error("a wake for work was taken here")
	}
}

// The volume calls the storage tiers use.
func TestR6_Volumes(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sid := "0123abcd-0000-4000-8000-000000000001"
	first, err := h.runner.NewVolume(ctx, sid)
	if err != nil || first != "session-"+sid {
		t.Fatalf("first volume %q, %v", first, err)
	}
	second, err := h.runner.NewVolume(ctx, sid)
	if err != nil || second != "session-"+sid+"-2" {
		t.Fatalf("second volume %q, %v", second, err)
	}
	if _, err := h.runner.NewVolume(ctx, "../x"); err == nil {
		t.Error("a bad id was taken")
	}
	h.api.pods["p"] = map[string]any{"metadata": map[string]any{"name": "p"}, "status": map[string]any{"phase": "Running"},
		"spec": map[string]any{"volumes": []any{map[string]any{"name": "session", "persistentVolumeClaim": map[string]any{"claimName": first}}}}}
	if pod, err := h.runner.PodOnVolume(ctx, first); err != nil || pod != "p" {
		t.Errorf("pod on volume = %q, %v", pod, err)
	}
	if err := h.runner.DeleteVolume(ctx, first); err == nil {
		t.Error("a volume a pod mounts was deleted")
	}
	h.api.pods["p"]["status"] = map[string]any{"phase": "Succeeded"}
	// An ended pod of the runner's holds the claim: its Job goes first.
	h.api.pods["p"]["metadata"] = map[string]any{"name": "p", "labels": map[string]any{"lifecycle": "volume-job", "job-name": "copy-0"}}
	h.api.jobs["copy-0"] = map[string]any{"metadata": map[string]any{"name": "copy-0", "uid": "u0", "labels": map[string]any{"lifecycle": "volume-job"}}}
	h.api.pods["q"] = map[string]any{"metadata": map[string]any{"name": "q", "uid": "uq", "labels": map[string]any{"lifecycle": "session"}}, "status": map[string]any{"phase": "Failed"},
		"spec": map[string]any{"volumes": []any{map[string]any{"name": "session", "persistentVolumeClaim": map[string]any{"claimName": first}}}}}
	h.api.pods["theirs"] = map[string]any{"metadata": map[string]any{"name": "theirs"}, "status": map[string]any{"phase": "Succeeded"},
		"spec": map[string]any{"volumes": []any{map[string]any{"name": "session", "persistentVolumeClaim": map[string]any{"claimName": first}}}}}
	if err := h.runner.DeleteVolume(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.jobs["copy-0"]; ok {
		t.Error("the Job of an ended pod on the volume was left")
	}
	if _, ok := h.api.pods["q"]; ok {
		t.Error("an ended pod of the runner's with no Job was left")
	}
	if _, ok := h.api.pods["theirs"]; !ok {
		t.Error("an ended pod that is not the runner's was deleted")
	}
	if _, ok := h.api.claims[first]; ok {
		t.Error("the volume was left")
	}
	if err := h.runner.DeleteVolume(ctx, first); err != nil {
		t.Errorf("deleting again: %v", err)
	}
	if err := h.runner.DeleteVolume(ctx, "agent-sessions"); !errors.Is(err, ErrNotOurs) {
		t.Errorf("a volume that is not a session's: %v; want ErrNotOurs", err)
	}

	h.api.cronjobs["session-tier"] = cronJob("session-tier")
	// Kept no longer than the installation keeps a finished run, as every
	// Job the dispatcher makes (ADR 0158).
	h.starter.KeepFinished = 600
	j := VolumeJob{Name: "copy-1", Session: sid, Volume: second, ReadOnly: true, Env: map[string]string{"BACKUP_REPOSITORY": "s3:x"},
		Command: []string{"session-tier", "copy"}}
	if err := h.runner.RunOnVolume(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.RunOnVolume(ctx, j); err != nil {
		t.Fatalf("again: %v", err)
	}
	job := h.api.jobs["copy-1"]
	if ttl := kube.Dig(job, "spec", "ttlSecondsAfterFinished"); ttl != float64(600) {
		t.Errorf("a volume job is kept %v after it ends; want 600, the installation's", ttl)
	}
	c := asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any)
	e := env(c)
	mounts, _ := json.Marshal(c["volumeMounts"])
	// Its deadline counts from the Job's start: it is told when that was.
	if e[EnvJobStarted] != strconv.FormatInt(h.clock().Unix(), 10) {
		t.Errorf("a volume job with a deadline is told it was made at %q; want %d", e[EnvJobStarted], h.clock().Unix())
	}
	if e["BACKUP_REPOSITORY"] != "s3:x" || e["SESSION_SCRATCH"] != "/scratch" || e["SESSION_ID"] != sid || c["args"] != nil ||
		!strings.Contains(string(mounts), `{"mountPath":"/session","name":"session","readOnly":true}`) || c["terminationMessagePolicy"] != "FallbackToLogsOnError" {
		t.Errorf("volume job: env %v, mounts %s, container %v", e, mounts, c)
	}
	// Its empty scratch, on the node's disk, is bounded at twice a
	// session volume's size, and the job told so.
	size := h.runner.VolumeSize
	if size == "" {
		size = "5Gi"
	}
	n, _ := cachetrim.ParseSize(size)
	vols, _ := json.Marshal(kube.Dig(job, "spec", "template", "spec", "volumes"))
	if want := strconv.FormatInt(2*n, 10); e[EnvScratchLimit] != want || !strings.Contains(string(vols), `{"emptyDir":{"sizeLimit":"`+want+`"},"name":"scratch"}`) {
		t.Errorf("the scratch's limit: told %q, volumes %s; want %s", e[EnvScratchLimit], vols, want)
	}
	if err := h.runner.RunOnVolume(ctx, VolumeJob{Name: "copy-2", Command: []string{"x"}, Env: map[string]string{"AGENT_NAME": "y"}}); err == nil {
		t.Error("a variable the template sets was taken")
	}
	if _, _, _, err := h.runner.VolumeJobResult(ctx, "never"); !errors.Is(err, ErrNoJob) {
		t.Errorf("a job that is not there: %v; want ErrNoJob", err)
	}
	if done, _, _, err := h.runner.VolumeJobResult(ctx, "copy-1"); err != nil || done {
		t.Errorf("before its pod ended: done %v, %v", done, err)
	}
	h.api.pods["copy-1-x"] = map[string]any{"metadata": map[string]any{"name": "copy-1-x", "labels": map[string]any{"job-name": "copy-1"}},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": 0, "message": "copying\n{\"snapshot\":\"ab12\"}\n"}}}}}}
	done, code, last, err := h.runner.VolumeJobResult(ctx, "copy-1")
	if err != nil || !done || code != 0 || last != `{"snapshot":"ab12"}` {
		t.Errorf("result = %v %d %q %v", done, code, last, err)
	}
	// Failed: its last lines, the reason (R6: a failed copy keeps why).
	h.api.pods["copy-1-x"] = map[string]any{"metadata": map[string]any{"name": "copy-1-x", "labels": map[string]any{"job-name": "copy-1"}},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": 1,
			"message": "1\n2\n3\n4\n5\n6\n7\n8\n9\nsession-tier: restic dump was ended\n"}}}}}}
	if done, code, last, err := h.runner.VolumeJobResult(ctx, "copy-1"); err != nil || !done || code != 1 || last != "3\n4\n5\n6\n7\n8\n9\nsession-tier: restic dump was ended" {
		t.Errorf("a failed job: %v %d %q %v", done, code, last, err)
	}
	// kubelet's end of a log, cut in an address (review S3): its first word,
	// the rest of a password or a query, is taken out.
	for msg, want := range map[string]string{
		"ss@store.invalid/r: connection refused\nFatal: giving up\n":           "... connection refused\nFatal: giving up",
		"Signature=abc123&X-Amz-Date=1 failed\n":                               "... failed",
		"session-tier: the copy x cannot be read back; restic said: a@b c=d\n": "session-tier: the copy x cannot be read back; restic said: a@b c=d",
	} {
		h.api.pods["copy-1-x"] = map[string]any{"metadata": map[string]any{"name": "copy-1-x", "labels": map[string]any{"job-name": "copy-1"}},
			"status": map[string]any{"containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": 1, "message": msg}}}}}}
		if _, _, last, _ := h.runner.VolumeJobResult(ctx, "copy-1"); last != want {
			t.Errorf("a failed job's message %q: %q; want %q", msg, last, want)
		}
	}
	// Succeeded, its pod gone: done, with no result to read, so that the
	// step is tried again rather than waited on until the Job goes (review L5).
	delete(h.api.pods, "copy-1-x")
	h.api.jobs["copy-1"]["status"] = map[string]any{"succeeded": 1.0}
	if done, code, last, err := h.runner.VolumeJobResult(ctx, "copy-1"); err != nil || !done || code != 0 || !strings.Contains(last, "pod is gone") {
		t.Errorf("a job that succeeded, its pod gone: %v %d %q %v", done, code, last, err)
	}
}

// TestR6_BareJob: the archive's reduce, which reads what a session wrote,
// is a Job of its own made from a bare template, its only volume by
// default the archive's scratch claim (review M1): a template that would hand it a
// token, a variable, a mount, or a label the egress proxy or the store's
// identity admits is refused. A failed init container is a job's result.
func TestR6_BareJob(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var reduce map[string]any
	json.Unmarshal([]byte(`{"metadata":{"name":"session-reduce"},"spec":{"suspend":true,"jobTemplate":{"spec":{
		"backoffLimit":0,"template":{"metadata":{"labels":{"app":"session-reduce"}},"spec":{
		"restartPolicy":"Never","serviceAccountName":"session-reduce","automountServiceAccountToken":false,"enableServiceLinks":false,
		"containers":[{"name":"session-reduce","image":"registry/agent:1","command":["session-tier","archive-reduce"],
		  "securityContext":{"allowPrivilegeEscalation":false}}]}}}}}}`), &reduce)
	h.api.cronjobs["session-reduce"] = reduce
	sid := "0123abcd-0000-4000-8000-000000000001"
	scratch := "session-" + sid + "-scratch-1796464800"
	if err := h.runner.NewScratch(ctx, sid, scratch); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.NewScratch(ctx, sid, scratch); err != nil {
		t.Errorf("a scratch volume made again: %v", err)
	}
	if err := h.runner.NewScratch(ctx, sid, "agent-sessions"); err == nil {
		t.Error("a scratch volume not named for its session was made")
	}
	j := VolumeJob{Template: "session-reduce", Name: "archive-x-reduce", Session: sid, Scratch: scratch, Bare: true,
		Command: []string{"session-tier", "archive-reduce"}}
	if err := h.runner.RunOnVolume(ctx, j); err != nil {
		t.Fatal(err)
	}
	job := h.api.jobs["archive-x-reduce"]
	pod := kube.Dig(job, "spec", "template", "spec").(map[string]any)
	b, _ := json.Marshal(pod)
	c := asList(pod["containers"])[0].(map[string]any)
	if pod["automountServiceAccountToken"] != false || len(asList(pod["volumes"])) != 1 || len(asList(c["volumeMounts"])) != 1 ||
		!strings.Contains(string(b), `"persistentVolumeClaim":{"claimName":"`+scratch+`"}`) || c["envFrom"] != nil ||
		fmt.Sprint(env2(c)) != "map[SESSION_ID:"+sid+" SESSION_SCRATCH:/scratch]" {
		t.Errorf("the bare job's pod: %s", b)
	}
	labels := kube.Dig(job, "spec", "template", "metadata", "labels").(map[string]any)
	if labels["app"] != "session-reduce" || labels["app.kubernetes.io/component"] != nil || labels["lifecycle"] != "volume-job" {
		t.Errorf("the bare job's pod labels: %v", labels)
	}
	// The session's own shared tree is the one exception, read-only
	// at both layers. A claim that is gone does not block the pod.
	for _, tc := range []struct{ volume, claim, subPath string }{
		{"work-from", "home-agent-standing-0", "work"},
		{"shared-work", "shared-work-builder", ""},
	} {
		cj := cronJob("agent-builder")
		h.api.cronjobs["agent-builder"] = cj
		p := podOf(cj)
		p["volumes"] = append(asList(p["volumes"]), map[string]any{"name": tc.volume,
			"persistentVolumeClaim": map[string]any{"claimName": tc.claim}})
		work := j
		work.WorkAgent, work.Name = "builder", tc.volume+"-missing"
		if err := h.runner.RunOnVolume(ctx, work); err != nil {
			t.Fatal(err)
		}
		if got := asList(kube.Dig(h.api.jobs[work.Name], "spec", "template", "spec", "volumes")); len(got) != 1 {
			t.Errorf("a missing claim was mounted: %v", got)
		}
		h.api.claims[tc.claim] = map[string]any{"metadata": map[string]any{"name": tc.claim}}
		work.Name = tc.volume
		if err := h.runner.RunOnVolume(ctx, work); err != nil {
			t.Fatal(err)
		}
		tp := kube.Dig(h.api.jobs[work.Name], "spec", "template").(map[string]any)
		vols := asList(kube.Dig(tp, "spec", "volumes"))
		container := asList(kube.Dig(tp, "spec", "containers"))[0].(map[string]any)
		mounts := asList(container["volumeMounts"])
		if len(vols) != 2 || len(mounts) != 2 || kube.Dig(tp, "metadata", "labels", "archive-agent") != "builder" ||
			kube.Dig(tp, "metadata", "labels", "agent") != nil {
			t.Fatalf("the reduce's template: %v", tp)
		}
		vol, m := vols[1].(map[string]any), mounts[1].(map[string]any)
		sub, _ := m["subPath"].(string)
		if kube.Dig(vol, "persistentVolumeClaim", "claimName") != tc.claim || kube.Dig(vol, "persistentVolumeClaim", "readOnly") != true ||
			m["name"] != vol["name"] || m["mountPath"] != "/home/agent/work" || m["readOnly"] != true || sub != tc.subPath {
			t.Errorf("wrong lender: %v %v", vol, m)
		}
		work.Name, work.Bare = tc.volume+"-store", false
		if err := h.runner.RunOnVolume(ctx, work); err == nil {
			t.Error("a job with store credentials could read the lender")
		}
	}
	// Templates that would hand it something.
	for name, spoil := range map[string]func(cj map[string]any){
		"token": func(cj map[string]any) { delete(podOf(cj), "automountServiceAccountToken") },
		"variables": func(cj map[string]any) {
			containerOf(cj)["env"] = []any{map[string]any{"name": "RESTIC_PASSWORD", "value": "x"}}
		},
		"envFrom": func(cj map[string]any) {
			containerOf(cj)["envFrom"] = []any{map[string]any{"secretRef": map[string]any{"name": "backup"}}}
		},
		"volume": func(cj map[string]any) {
			podOf(cj)["volumes"] = []any{map[string]any{"name": "home", "emptyDir": map[string]any{}}}
		},
		"proxy": func(cj map[string]any) {
			kube.Dig(cj, "spec", "jobTemplate", "spec", "template", "metadata", "labels").(map[string]any)["app.kubernetes.io/component"] = "agent"
		},
		"identity": func(cj map[string]any) {
			kube.Dig(cj, "spec", "jobTemplate", "spec", "template", "metadata", "labels").(map[string]any)["app"] = "session-tier"
		},
		"hostNetwork": func(cj map[string]any) { podOf(cj)["hostNetwork"] = true },
		"hostPID":     func(cj map[string]any) { podOf(cj)["hostPID"] = true },
		"hostIPC":     func(cj map[string]any) { podOf(cj)["hostIPC"] = true },
	} {
		var cj map[string]any
		bb, _ := json.Marshal(reduce)
		json.Unmarshal(bb, &cj)
		spoil(cj)
		h.api.cronjobs["spoilt-"+name] = cj
		if err := h.runner.RunOnVolume(ctx, VolumeJob{Template: "spoilt-" + name, Name: "r-" + name, Scratch: scratch, Bare: true,
			Command: []string{"session-tier", "archive-reduce"}}); err == nil {
			t.Errorf("a template with %s was taken for a bare job", name)
		}
	}
	h.api.pods["archive-x-reduce-p"] = map[string]any{"metadata": map[string]any{"name": "archive-x-reduce-p", "labels": map[string]any{"job-name": "archive-x-reduce"}},
		"status": map[string]any{"initContainerStatuses": []any{
			map[string]any{"name": "wait", "state": map[string]any{"terminated": map[string]any{"exitCode": 2, "message": "no\n"}}}}}}
	if done, code, last, err := h.runner.VolumeJobResult(ctx, "archive-x-reduce"); err != nil || !done || code != 2 || last != "the step wait failed: no" {
		t.Errorf("a failed init container: %v %d %q %v", done, code, last, err)
	}
}

func podOf(cj map[string]any) map[string]any {
	return kube.Dig(cj, "spec", "jobTemplate", "spec", "template", "spec").(map[string]any)
}

func containerOf(cj map[string]any) map[string]any {
	return asList(podOf(cj)["containers"])[0].(map[string]any)
}

func env2(c map[string]any) map[string]string {
	out := map[string]string{}
	for _, e := range asList(c["env"]) {
		m := e.(map[string]any)
		if v, ok := m["value"].(string); ok {
			out[m["name"].(string)] = v
		}
	}
	return out
}

// TestR6_DeletesOnlyItsOwn: a volume or a Job is deleted only when its
// label says it is a session's (review S10): a claim named session-... or
// a Job by a volume job's name that is not labelled so is refused and left,
// and one made again under the name after it was read is not deleted.
func TestR6_DeletesOnlyItsOwn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.api.claims["session-0123abcd-9"] = map[string]any{"metadata": map[string]any{"name": "session-0123abcd-9", "uid": "c1",
		"labels": map[string]any{"app": "someone-else"}}}
	if err := h.runner.DeleteVolume(ctx, "session-0123abcd-9"); !errors.Is(err, ErrNotOurs) {
		t.Errorf("an unlabelled claim named session-...: %v; want ErrNotOurs", err)
	}
	h.api.jobs["copy-x-1"] = map[string]any{"metadata": map[string]any{"name": "copy-x-1", "uid": "j1"}}
	if err := h.runner.DeleteJob(ctx, "copy-x-1"); !errors.Is(err, ErrNotOurs) {
		t.Errorf("an unlabelled Job: %v; want ErrNotOurs", err)
	}
	if len(h.api.deleted) != 0 {
		t.Fatalf("deleted %v; want nothing", h.api.deleted)
	}
	h.api.jobs["copy-x-2"] = map[string]any{"metadata": map[string]any{"name": "copy-x-2", "uid": "j2", "labels": map[string]any{"lifecycle": "volume-job"}}}
	if err := h.runner.DeleteJob(ctx, "copy-x-2"); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.DeleteJob(ctx, "copy-x-2"); err != nil {
		t.Errorf("a Job gone already: %v", err)
	}
	// Made again between the read and the delete: the delete names the uid read.
	vol, err := h.runner.NewVolume(ctx, "0123abcd-0000-4000-8000-000000000002")
	if err != nil {
		t.Fatal(err)
	}
	// What the tiers' sweep looks at: the labelled volumes and volume jobs only.
	h.api.jobs["copy-x-3"] = map[string]any{"metadata": map[string]any{"name": "copy-x-3", "creationTimestamp": "2026-12-05T07:00:00Z",
		"labels": map[string]any{"lifecycle": "volume-job", "session": "0123abcd"}}}
	objs, err := h.runner.Objects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range objs {
		names = append(names, fmt.Sprintf("%v %s %s %s", o.Volume, o.Name, o.Session, o.Created.Format(time.Kitchen)))
	}
	if want := "[true " + vol + " 0123abcd-0000-4000-8000-000000000002 12:00AM false copy-x-3 0123abcd 7:00AM]"; fmt.Sprint(names) != want {
		t.Errorf("objects %v; want %s", names, want)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/"+vol) {
			h.api.mu.Lock()
			h.api.claims[vol]["metadata"].(map[string]any)["uid"] = "made-again"
			h.api.mu.Unlock()
		}
		h.api.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	h.runner.Kube.Base = srv.URL
	if err := h.runner.DeleteVolume(ctx, vol); err == nil {
		t.Error("a claim made again after it was read was deleted")
	}
	if _, ok := h.api.claims[vol]; !ok || len(h.api.deleted) != 1 {
		t.Errorf("claim left %v, deleted %v", ok, h.api.deleted)
	}
}

// A dispatcher the cluster lets make no volumes: an error, unless the
// installation (a trial) says its volumes are made elsewhere.
func TestR6_VolumeRefused(t *testing.T) {
	for _, elsewhere := range []bool{false, true} {
		h := newHarness(t)
		h.runner.VolumesElsewhere = elsewhere
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "persistentvolumeclaims") {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"reason":"Forbidden"}`)
				return
			}
			h.api.serve(w, r)
		}))
		t.Cleanup(srv.Close)
		h.runner.Kube.Base = srv.URL
		h.starter.Client.Base = srv.URL
		task, err := h.records.CreateAs(context.Background(), "owner", "", records.NewTask{Title: "x", Agent: "builder"})
		if err != nil {
			t.Fatal(err)
		}
		task, _, _ = h.records.Task(context.Background(), task.ID)
		if elsewhere {
			s, _, _ := h.records.Session(context.Background(), task.Sessions[0])
			if s.Volume != "session-"+s.ID || len(h.submitted) != 1 {
				t.Errorf("made elsewhere: volume %q, submitted %d", s.Volume, len(h.submitted))
			}
		} else if task.State != records.Escalated || len(h.submitted) != 0 {
			t.Errorf("refused: task %s (%s), submitted %d; want escalated, nothing started", task.State, task.Waits, len(h.submitted))
		}
	}
}

// TestR6_OnlyTheCurrentPodReports: a pod made for another session, or one
// of the session's own that a later pod replaced, does not change its
// record (found in review: a held session put hot, then woken twice).
func TestR6_OnlyTheCurrentPodReports(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := h.task("a").Sessions[0]
	b := h.task("b").Sessions[0]
	h.pod("pa", a)
	h.pod("pb", b)
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindPod, Lifecycle: Start}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: a, Kind: KindHot, Reason: "forged"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a report from a pod made for another session: %v; want forbidden", err)
	}
	h.pod("pa2", a)
	if _, err := h.runner.Report(ctx, "builder", "pa2", Report{Session: a, Kind: KindPod, Lifecycle: Woken}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot, Reason: "the old pod's grace"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a report from the pod a later one replaced: %v; want forbidden", err)
	}
	if s, _, _ := h.records.Session(ctx, a); s.Tier != records.TierPod || s.Pod != "pa2" {
		t.Errorf("record %s, pod %q; want pod, pa2", s.Tier, s.Pod)
	}
	if _, err := h.runner.Report(ctx, "builder", "pa2", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := h.records.Session(ctx, a); s.Tier != records.TierHot || s.Pod != "" {
		t.Errorf("after its pod's hot: %s, pod %q", s.Tier, s.Pod)
	}
}

// A hand-over (ADR 0099): the session's compactions are
// counted from its own pod only; once it has handed over, the next session
// starts on its volume, no new one made, and the old pod's end leaves the
// old session passed, not hot.
func TestR6_HandOverPassesTheVolume(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a long change")
	old := task.Sessions[0]
	h.pod("p1", old)
	h.pod("p9", "someone-else")
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: old, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"}); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.Compacted(ctx, "builder", "p9", old, "auto"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a compaction told from another session's pod: %v", err)
	}
	for range 2 {
		if err := h.runner.Compacted(ctx, "builder", "p1", old, "auto"); err != nil {
			t.Fatal(err)
		}
	}
	if asked, _, err := h.records.Handovers(ctx); err != nil || asked != 1 {
		t.Fatalf("asked %d, %v", asked, err)
	}
	s, _, _ := h.records.Session(ctx, old)
	vol := s.Volume
	claims := len(h.api.claims)
	task, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "p1"}, old, task.ID, "Done: A. Left: B.", "")
	if err != nil {
		t.Fatal(err)
	}
	next := task.Sessions[1]
	if len(h.api.claims) != claims {
		t.Errorf("a new volume was made for the next session: %d claims, had %d", len(h.api.claims), claims)
	}
	n, _, _ := h.records.Session(ctx, next)
	if n.Volume != vol || vol == "" {
		t.Errorf("the next session's volume %q; want the old one's, %q", n.Volume, vol)
	}
	found := false
	for _, ts := range h.submitted {
		found = found || ts.ID == "lifecycle-start/"+next
	}
	if !found {
		t.Errorf("the next session's start was not submitted: %+v", h.submitted)
	}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: old, Kind: KindHot, Reason: "it handed its task over"}); err != nil {
		t.Fatal(err)
	}
	s, _, _ = h.records.Session(ctx, old)
	if s.Tier != records.TierPassed || s.PassedTo != next {
		t.Errorf("the old session after its pod: %s, passed to %q", s.Tier, s.PassedTo)
	}
	h.pod("p2", next)
	reply, err := h.runner.Report(ctx, "builder", "p2", Report{Session: next, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	if err != nil {
		t.Fatal(err)
	}
	pr := reply.(PodReply)
	if !pr.First || len(pr.Task.Handovers) != 1 || pr.Task.Handovers[0].To != next || pr.Task.Handovers[0].Text != "Done: A. Left: B." {
		t.Errorf("the next session's pod is not given the hand-over: %+v", pr.Task.Handovers)
	}
}

// TestS5_ASessionsPodActsAsItsOwnSessionOnly is the review's scenario
// (S5): two sessions of one agent; the first's pod has gone, and the
// second's pod names the first's session to the tasks API. It is refused,
// as is a pod made for no session naming one of these records'; the
// session's own pod acts as it.
func TestS5_ASessionsPodActsAsItsOwnSessionOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.records.SessionOf = func(ctx context.Context, c message.Caller, session string) (bool, error) {
		return true, h.runner.Claim(ctx, c.Pod, c.PodUID, session)
	}
	ta, tb := h.task("a"), h.task("b")
	a, b := ta.Sessions[0], tb.Sessions[0]
	h.pod("pa", a)
	h.pod("pb", b)
	h.api.mu.Lock()
	h.api.pods["plain"] = map[string]any{"metadata": map[string]any{"name": "plain", "uid": "u-plain", "labels": map[string]any{"agent": "builder"}}}
	h.api.mu.Unlock()
	pb := message.Caller{Agent: "builder", Pod: "pb"}
	// Security review L4: a child named for the session, to take its budget.
	if _, err := h.records.Create(ctx, pb, records.NewTask{Title: "mine", Brief: "x", Done: "x", Session: a, Budget: 1000}); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a sibling's pod making a child of the session's task: %v; want forbidden", err)
	}
	if _, err := h.records.Finish(ctx, pb, a, ta.ID, records.Done, records.Result{First: "done, says its sibling"}); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a sibling's pod finishing the session's task: %v; want forbidden", err)
	}
	if _, err := h.records.Progress(ctx, message.Caller{Agent: "builder", Pod: "plain", PodUID: "u-plain"}, a, ta.ID, "x"); !errors.Is(err, records.ErrForbidden) {
		t.Errorf("a pod made for no session naming one: %v; want forbidden", err)
	}
	if err := h.runner.Claim(ctx, "pb", "", "not-of-these-records"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a session's pod naming a session of no record: %v; want forbidden", err)
	}
	if err := h.runner.Claim(ctx, "plain", "u-other", "not-of-these-records"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a pod's name with another pod's UID: %v; want forbidden", err)
	}
	if err := h.runner.Claim(ctx, "plain", "u-plain", "not-of-these-records"); err != nil {
		t.Errorf("a pod made for no session naming a session of no record: %v", err)
	}
	if _, err := h.records.Progress(ctx, pb, b, tb.ID, "its own"); err != nil {
		t.Errorf("a session's pod acting as it: %v", err)
	}
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "pa"}, a, ta.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Errorf("the session's own pod finishing its task: %v", err)
	}
}

// TestS4_AWakePastTheLimitWaits: with the agent's sessions with a pod at
// sessions.maxLive, a wake for work is not started: its attempt fails to
// start, which the dispatcher keeps and tries again; it starts once a
// session leaves its pod. A compaction is not held.
func TestS4_AWakePastTheLimitWaits(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, b := h.task("a").Sessions[0], h.task("b").Sessions[0]
	h.records.MaxLive = 1
	h.pod("pa", a)
	h.pod("pb", b)
	if _, err := h.runner.Report(ctx, "builder", "pb", Report{Session: b, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{EnvSession: b}
	Payload(env)
	payload, _ := json.Marshal(map[string]any{"env": env})
	wake := dispatch.TaskSpec{ID: "message-run/m1", Class: "agent-builder", Payload: payload}
	at := dispatch.Attempt{Task: wake, Number: 1, Name: dispatch.AttemptName(wake.ID, 1)}
	if err := h.starter.Start(ctx, at); !errors.Is(err, records.ErrNoRoom) {
		t.Fatalf("a wake past the limit: %v; want no room", err)
	}
	if s, _, _ := h.records.Session(ctx, b); s.Tier != records.TierHot || len(h.api.jobs) != 0 {
		t.Fatalf("the waiting wake left tier %s, jobs %d", s.Tier, len(h.api.jobs))
	}
	if _, err := h.runner.Report(ctx, "builder", "pa", Report{Session: a, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	if err := h.starter.Start(ctx, at); err != nil {
		t.Fatalf("the wake once a session left its pod: %v", err)
	}
	// It holds its place from its start, before its pod reports: another
	// wake for work waits.
	if s, _, _ := h.records.Session(ctx, b); s.Tier != records.TierPod {
		t.Fatalf("a started wake left tier %s; want pod", s.Tier)
	}
	envA := map[string]string{EnvSession: a}
	Payload(envA)
	pa, _ := json.Marshal(map[string]any{"env": envA})
	wa := dispatch.TaskSpec{ID: "message-run/m2", Class: "agent-builder", Payload: pa}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: wa, Number: 1, Name: dispatch.AttemptName(wa.ID, 1)}); !errors.Is(err, records.ErrNoRoom) {
		t.Fatalf("a second wake while the first's pod starts: %v; want no room", err)
	}
	// b holds the one place now; a compaction of a is not held.
	compact := map[string]string{EnvSession: a, EnvLifecycle: Compact, EnvInput: "/compact"}
	cp, _ := json.Marshal(map[string]any{"env": compact})
	cs := dispatch.TaskSpec{ID: "lifecycle-compact/x", Class: "agent-builder", Payload: cp}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: cs, Number: 1, Name: dispatch.AttemptName(cs.ID, 1)}); err != nil {
		t.Fatalf("a compaction at the limit: %v", err)
	}
}

type tiersFunc func(ctx context.Context, id string) (string, error)

func (f tiersFunc) Ensure(ctx context.Context, id string) (string, error) { return f(ctx, id) }

// A wake whose session hands its task over between the wake's read and its
// record of "starting" (review #3): no pod for the ended session, and its
// volume, passed on, is not given back to it.
func TestR6_AWakeRacingAHandOverStartsNoPod(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	task := h.task("a long change")
	old := task.Sessions[0]
	h.pod("p1", old)
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: old, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: old, Kind: KindHot}); err != nil {
		t.Fatal(err)
	}
	s, _, _ := h.records.Session(ctx, old)
	vol := s.Volume
	h.runner.Tiers = tiersFunc(func(ctx context.Context, id string) (string, error) {
		x, _, _ := h.records.Session(ctx, id)
		if id == old && x.Ended.IsZero() {
			if _, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "p1"}, old, task.ID, "Done: A. Left: B.", ""); err != nil {
				t.Errorf("the hand-over: %v", err)
			}
			return vol, nil
		}
		return x.Volume, nil
	})
	env := map[string]string{EnvSession: old}
	Payload(env)
	payload, _ := json.Marshal(map[string]any{"env": env})
	wake := dispatch.TaskSpec{ID: "message-run/m1", Class: "agent-builder", Payload: payload}
	if err := h.starter.Start(ctx, dispatch.Attempt{Task: wake, Number: 1, Name: dispatch.AttemptName(wake.ID, 1)}); err == nil {
		t.Fatal("a pod was started for a session that handed over as it started")
	}
	s, _, _ = h.records.Session(ctx, old)
	if s.Volume != "" || s.PassedTo == "" || s.Tier == records.TierPod {
		t.Errorf("the old session after the race: tier %s, volume %q, passed to %q", s.Tier, s.Volume, s.PassedTo)
	}
	task, _, _ = h.records.Task(ctx, task.ID)
	if n, _, _ := h.records.Session(ctx, task.Sessions[1]); n.Volume != vol {
		t.Errorf("the next session's volume %q; want %q", n.Volume, vol)
	}
}

// TestR7ASessionRecordsTheTierAskedAndAnswered (ADR 0106): a
// session's profile says the tier its task asked for (the agent's entry's
// where the task named no model, none where it named one) and the tier
// whose model and effort it starts on; its pod's runs are told the tier
// asked, in place of the entry's; a routine with a ladder of its own asks
// for that ladder's tier, or none, at that tier's effort where the entry
// says none.
func TestR7ASessionRecordsTheTierAskedAndAnswered(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	c := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	c["env"] = append(asList(c["env"]), map[string]any{"name": "AGENT_TIER", "value": "work"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_TIDY", "value": "claude-sonnet-5-5"}, map[string]any{"name": "AGENT_TIER_TIDY", "value": "scoped"}, map[string]any{"name": "AGENT_EFFORT_TIDY", "value": "medium"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_LOOK", "value": "claude-haiku-5-5"},
		map[string]any{"name": "AGENT_TIERS", "value": `{"work":{"model":"claude-opus-5-5","effort":"high"},"scoped":{"model":"claude-sonnet-5-5","effort":"medium"}}`})
	for _, x := range []struct {
		task            Task
		asked, answered string
	}{
		{Task{}, "work", "work"},
		{Task{Model: "claude-sonnet-5-5", Effort: "medium", TierAsked: "scoped"}, "scoped", "scoped"},
		{Task{Model: "claude-sonnet-5-5", Effort: "medium"}, "none", "scoped"},
		{Task{Model: "claude-sonnet-5-5"}, "none", "none"},
		{Task{Routine: "tidy"}, "scoped", "scoped"},
		{Task{Routine: "look"}, "none", "none"},
	} {
		p, err := h.runner.freeze(ctx, "agent-builder", x.task)
		if err != nil || p.TierAsked != x.asked || p.TierAnswered != x.answered {
			t.Errorf("%+v: %+v %v", x.task, p, err)
		}
	}
	// Its pod's runs are told the tier asked: the task's, or none in
	// place of the entry's where the task named a model.
	for asked, want := range map[string]string{"scoped": "scoped", "none": ""} {
		job := map[string]any{"spec": kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec")}
		if err := h.runner.amend(job, Session{ID: "s1", Agent: "builder", Profile: Profile{TierAsked: asked}}, "vol", "start"); err != nil {
			t.Fatal(err)
		}
		c := asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any)
		if e := env(c); e["AGENT_TIER"] != want {
			t.Errorf("asked %s: the pod's AGENT_TIER is %q", asked, e["AGENT_TIER"])
		}
	}
	// No tiers in the template: nothing said.
	h2 := newHarness(t)
	if p, _ := h2.runner.freeze(ctx, "agent-builder", Task{}); p.TierAsked != "" || p.TierAnswered != "" {
		t.Errorf("no tiers: %+v", p)
	}
}

// R4: a task that names its repository gives its sessions that scope in
// their pods (CMEM_SCOPE), over its agent's; its children and the task
// that follows it inherit it; a task that names none keeps its agent's,
// and with none of either its pod is given none (ADR 0111).
func TestR4ATasksScopeIsItsSessionsMemoryScope(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	scopeOf := func(task records.Task) (Profile, string, bool) {
		t.Helper()
		if len(task.Sessions) == 0 {
			t.Fatalf("task %s has no session", task.Title)
		}
		s, _, _ := h.records.Session(ctx, task.Sessions[0])
		var spec dispatch.TaskSpec
		for _, x := range h.submitted {
			if x.ID == "lifecycle-start/"+s.ID {
				spec = x
			}
		}
		a := dispatch.Attempt{Task: spec, Number: 1, Name: dispatch.AttemptName(spec.ID, 1)}
		if err := h.starter.Start(ctx, a); err != nil {
			t.Fatal(err)
		}
		c := asList(kube.Dig(h.api.jobs[kube.JobName(spec.ID, 1)], "spec", "template", "spec", "containers"))[0].(map[string]any)
		v, ok := env(c)["CMEM_SCOPE"]
		return s.Profile, v, ok
	}
	if _, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "x", Agent: "builder", Scope: "repo:work"}); err == nil {
		t.Errorf("a task named a scope that is no repository's tag")
	}
	parent, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "billing", Brief: "Do it", Agent: "builder", Scope: "repo:GitHub.com/Acme/Billing"})
	if err != nil {
		t.Fatal(err)
	}
	if parent.Scope != "repo:github.com/acme/billing" {
		t.Errorf("task scope = %q; want the canonical tag", parent.Scope)
	}
	if p, v, ok := scopeOf(parent); p.Scope != parent.Scope || !ok || v != parent.Scope {
		t.Errorf("profile scope %q, pod CMEM_SCOPE %q (%v); want the task's", p.Scope, v, ok)
	}
	child, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "a part", Brief: "Do a part", Parent: parent.ID, Budget: 1000})
	if err != nil {
		t.Fatal(err)
	}
	own, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "a part elsewhere", Brief: "Do it", Parent: parent.ID, Budget: 1000, Scope: "repo:github.com/acme/ledger"})
	if err != nil {
		t.Fatal(err)
	}
	if child.Scope != parent.Scope || own.Scope != "repo:github.com/acme/ledger" {
		t.Errorf("child scopes %q and %q; want the parent's, and its own where it names one", child.Scope, own.Scope)
	}

	// No scope named: the agent's, as its template has it; none, with none.
	// (A harness of its own each: an agent's sessions at once are few.)
	h = newHarness(t)
	plain := h.task("a newsletter")
	if p, _, ok := scopeOf(plain); p.Scope != "" || ok {
		t.Errorf("an agent with no scope: profile scope %q, CMEM_SCOPE set %v; want none", p.Scope, ok)
	}
	cj := cronJob("agent-builder")
	c := asList(kube.Dig(cj, "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	c["env"] = append(asList(c["env"]), map[string]any{"name": "CMEM_SCOPE", "value": "repo:github.com/acme/infra"})
	h = newHarness(t)
	h.api.cronjobs["agent-builder"] = cj
	if p, v, _ := scopeOf(h.task("infra work")); p.Scope != "repo:github.com/acme/infra" || v != "repo:github.com/acme/infra" {
		t.Errorf("an agent's scope: profile %q, CMEM_SCOPE %q", p.Scope, v)
	}
	h = newHarness(t)
	h.api.cronjobs["agent-builder"] = cj
	if p, v, _ := scopeOf(func() records.Task {
		x, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "billing too", Brief: "Do it", Agent: "builder", Scope: "repo:github.com/acme/billing"})
		if err != nil {
			t.Fatal(err)
		}
		return x
	}()); p.Scope != "repo:github.com/acme/billing" || v != "repo:github.com/acme/billing" {
		t.Errorf("a task's scope over its agent's: profile %q, CMEM_SCOPE %q", p.Scope, v)
	}
}

// failingStore is the records' store, its next update refused when asked.
type failingStore struct {
	*records.Memory
	failNext bool
}

func (f *failingStore) Update(ctx context.Context, fn func(records.Tx) error) error {
	if f.failNext {
		f.failNext = false
		return errors.New("the store is not there")
	}
	return f.Memory.Update(ctx, fn)
}

// A session told what ended with its pod, whose record then did not take
// it (a store error), is not told again at the next pass, which records it.
func TestReconcileDoesNotTellTwiceOnAStoreError(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	store := &failingStore{Memory: h.mem}
	h.records.Store = store
	var told []string
	h.runner.Tell = func(_ context.Context, to, body string) error {
		told = append(told, to)
		store.failNext = true // the record of it, next, fails
		return nil
	}
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	since := h.now
	for _, r := range []Report{
		{Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"},
		{Kind: KindRegistered, Command: &Command{ID: "1", Cmd: "go test ./...", Started: since}},
		{Kind: KindHeld},
	} {
		r.Session = sid
		if _, err := h.runner.Report(ctx, "builder", "p1", r); err != nil {
			t.Fatal(err)
		}
	}
	h.api.pods["p1"]["status"] = map[string]any{"phase": "Failed"}
	h.now = h.now.Add(5 * time.Minute)
	list, _ := h.records.Sessions(ctx, records.SessionFilter{})
	if _, err := h.runner.Reconcile(ctx, list); err == nil {
		t.Fatal("reconcile, its record refused: no error")
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Tier != records.TierHeld || !runningCommands(s) {
		t.Fatalf("its record refused, the session is %s, commands %+v", s.Tier, s.Commands)
	}
	h.runner.Tell = func(_ context.Context, to, body string) error {
		told = append(told, to)
		return nil
	}
	list, _ = h.records.Sessions(ctx, records.SessionFilter{})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("reconcile: %d, %v", n, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); runningCommands(s) || s.Tier == records.TierHeld {
		t.Errorf("not recorded at the next pass: %s, %+v", s.Tier, s.Commands)
	}
	if len(told) != 1 {
		t.Errorf("told %d times: %q", len(told), told)
	}
}

// TestM8ASessionsProfileSaysItsHarness (ADR 0148, decision 1): a session's
// profile says the kind of harness it runs (harness_name), its task's, else
// its tier's, the first harness where nothing names one; one on Codex
// says codex (a task's session on Codex is built, B3b).
func TestM8ASessionsProfileSaysItsHarness(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	c := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	c["env"] = append(asList(c["env"]), map[string]any{"name": "AGENT_TIER", "value": "work"},
		map[string]any{"name": "AGENT_TIERS", "value": `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`})
	for _, task := range []Task{{}, {HarnessName: "claude", TierAsked: "work", Model: "claude-opus-5-5"}, {Model: "claude-sonnet-5-5"}} {
		if p, err := h.runner.freeze(ctx, "agent-builder", task); err != nil || p.HarnessName != "claude" {
			t.Errorf("%+v: %+v %v", task, p, err)
		}
	}
	for _, task := range []Task{{HarnessName: "codex"}, {TierAsked: "work-codex", Model: "gpt-6.3-astra"}} {
		if p, err := h.runner.freeze(ctx, "agent-builder", task); err != nil || p.HarnessName != "codex" {
			t.Errorf("%+v: %+v %v", task, p, err)
		}
	}
	// No tiers in the template: the first harness.
	if p, _ := newHarness(t).runner.freeze(ctx, "agent-builder", Task{}); p.HarnessName != "claude" {
		t.Errorf("no tiers: %+v", p)
	}
}

func TestM8SplitUsesReleaseOfAssignedTier(t *testing.T) {
	h := newHarness(t)
	c := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	setEnv(c, map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "other",
		"AGENT_TIERS": `{"work":{"model":"plain"},"other":{"model":"gpt-example","harness":"codex","effort":"medium"}}`})
	task := Task{Model: "gpt-example", Effort: "medium", TierAsked: "work", TierAnswered: "other", HarnessName: "codex", Split: &modeltier.Choice{Asked: "work", Answered: "other"}}
	p, err := h.runner.freeze(t.Context(), "agent-builder", task)
	if err != nil || p.TierAsked != "work" || p.AssignedTier() != "other" || p.HarnessName != "codex" {
		t.Fatal(p, err)
	}
	if err := h.runner.submitStart(t.Context(), Session{ID: "s1", Agent: "builder", Profile: p}); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(h.lastSubmitted().Payload, &payload); err != nil || payload.Env["TASK_SPLIT"] != task.Split.String() {
		t.Fatal(payload, err)
	}
	setEnv(c, map[string]string{"AGENT_MODE_RELEASED": "work"})
	if _, err := h.runner.freeze(t.Context(), "agent-builder", task); err == nil {
		t.Fatal("a release for work let other through")
	}
}

// R6, M8. Restore a pre-upgrade session with a split. The side that
// answered is the assignment, even after the weights have changed.
func TestR6TierAtPodAndLaunch(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	sid := h.task("follow").Sessions[0]
	h.pod("p1", sid)
	h.pod("p2", sid)
	_, err := h.records.SessionEvent(ctx, sid, "old", nil, func(s *Session) error {
		s.Profile = Profile{TierAsked: "work", TierAnswered: "other", HarnessName: "codex", Model: "gpt-old", Effort: "medium", Harness: "old-version", Cwd: "/kept", Split: &modeltier.Choice{Asked: "work", Answered: "other"}}
		s.Conversation = "same-thread"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h.runner.ModelTiers = modeltier.Set{"other": {Model: "gpt-next", Effort: "high", Harness: "codex"}, "work": {Model: "plain"}}
	a := dispatch.Attempt{Task: h.submitted[0], Number: 1, Name: dispatch.AttemptName(h.submitted[0].ID, 1)}
	if err := h.starter.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	job := h.api.jobs[kube.JobName(a.Task.ID, 1)]
	e := env(asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any))
	var setup Profile
	if json.Unmarshal([]byte(e[EnvProfile]), &setup) != nil || setup.Model != "gpt-next" || e["AGENT_EFFORT"] != "high" || e["AGENT_TIER"] != "other" {
		t.Fatal(e)
	}
	if x, _, _ := h.records.Session(ctx, sid); x.Profile.Model != "gpt-old" {
		t.Fatal("a submitted Job consumed the change")
	}
	report := func(pod, kind string) Profile {
		t.Helper()
		out, err := h.runner.Report(ctx, "builder", pod, Report{Session: sid, Kind: kind, Lifecycle: Attach, Harness: "new-version"})
		if err != nil {
			t.Fatal(err)
		}
		p := out.(PodReply)
		if kind == KindPod && p.HarnessConversation != "same-thread" {
			t.Fatal(p)
		}
		if p.Profile.AssignedTier() != "other" || p.Profile.HarnessName != "codex" || p.Profile.Harness != "old-version" || p.Profile.Cwd != "/kept" {
			t.Fatal(p)
		}
		return p.Profile
	}
	if p := report("p1", KindPod); p.Model != "gpt-next" || p.Effort != "high" {
		t.Fatal(p)
	}
	report("p1", KindLaunch)
	h.runner.ModelTiers["other"] = modeltier.Tier{Harness: "codex", Model: "gpt-next", Effort: "low"}
	if p := report("p1", KindLaunch); p.Effort != "low" {
		t.Fatal(p)
	}
	h.runner.ModelTiers = nil
	if p := report("p2", KindPod); !p.Follow.Missing || p.Model != "gpt-next" || p.Effort != "low" {
		t.Fatal(p)
	}
	report("p2", KindLaunch)
	if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindLaunch}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	changes := 0
	for _, e := range h.mem.Events() {
		if strings.Contains(string(e.Data), `"tier_change"`) {
			changes++
		}
	}
	if changes != 3 {
		t.Fatalf("%d changes, want model, effort and missing once each", changes)
	}
}

// R1, R7. Identical settings at go --new can mean three different
// things by the time the terminal opens.
func TestR1AttendedTierAndPins(t *testing.T) {
	for _, tc := range []struct{ name, tier, model, effort, wantModel, wantEffort string }{
		{"tier", "work", "", "", "claude-next", "high"},
		{"effort", "work", "", "low", "claude-next", "low"},
		{"model", "", "claude-prev", "low", "claude-prev", "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.records.Attended = map[string][]string{"builder": nil}
			h.records.Tiers = modeltier.Set{"work": {Model: "claude-prev", Effort: "low"}}
			ctx := t.Context()
			_, ss, err := h.records.Open(ctx, message.Caller{Owner: true}, records.NewConversation{Agent: "builder", Name: "notes", Tier: tc.tier, Model: tc.model, Effort: tc.effort})
			if err != nil {
				t.Fatal(err)
			}
			if ss.Profile.Model != "claude-prev" || ss.Profile.Effort != "low" {
				t.Fatal(ss.Profile)
			}
			h.runner.ModelTiers = modeltier.Set{"work": {Model: "claude-next", Effort: "high"}}
			h.pod("p1", ss.ID)
			out, err := h.runner.Report(ctx, "builder", "p1", Report{Session: ss.ID, Kind: KindPod, Lifecycle: Attach, Harness: "2.1.332"})
			if err != nil {
				t.Fatal(err)
			}
			got := out.(PodReply)
			if got.Session != ss.ID || got.Profile.Model != tc.wantModel || got.Profile.Effort != tc.wantEffort || !got.Profile.Attended {
				t.Fatal(got.Profile)
			}
		})
	}
}

func TestR6NamedTierUsesEntryBeforeGlobalEffort(t *testing.T) {
	h := newHarness(t)
	c := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	setEnv(c, map[string]string{"AGENT_EFFORT": "xhigh", "AGENT_SESSION_EFFORT_OVERRIDE": "xhigh", "AGENT_SESSION_EFFORT_DEFAULT": "medium", "AGENT_TIERS": `{"work":{"model":"plain"}}`})
	p, err := h.runner.freeze(t.Context(), "agent-builder", Task{TierAsked: "work", Model: "plain", HarnessName: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tier, want string }{{"", "xhigh"}, {"high", "high"}, {"", "xhigh"}} {
		p.Refresh(modeltier.Set{"work": {Model: "plain", Effort: tc.tier}})
		if p.Effort != tc.want {
			t.Fatalf("tier %q, want %s: %+v", tc.tier, tc.want, p)
		}
	}
}

// R7. Check the Job's settings, the first pod report and later turns.
// A tier edit is not a new grant. A paid assignment follows its rename.
func TestR7RefreshRespectsHardRequest(t *testing.T) {
	for _, charged := range []bool{true, false} {
		t.Run(fmt.Sprintf("charged=%v", charged), func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			h.records.Strongest = "strong-1"
			h.records.Strong = func(model string) bool { return model == h.records.Strongest }
			old, want := "plain", "plain"
			if charged {
				old, want = "strong-1", "strong-2"
			}
			h.records.Tiers = modeltier.Set{"named": {Model: old, Effort: "low"}}
			tk, err := h.records.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "task", Done: "done", Agent: "builder", Tier: "named"})
			if err != nil {
				t.Fatal(err)
			}
			sid := tk.Sessions[0]
			h.pod("p", sid)
			h.records.Strongest = "strong-2"
			h.runner.ModelTiers = modeltier.Set{"named": {Model: "strong-2", Effort: "high"}}
			h.records.Tiers = h.runner.ModelTiers
			a := dispatch.Attempt{Task: h.submitted[0], Number: 1, Name: dispatch.AttemptName(h.submitted[0].ID, 1)}
			if err := h.starter.Start(ctx, a); err != nil {
				t.Fatal(err)
			}
			job := h.api.jobs[kube.JobName(a.Task.ID, 1)]
			e := env(asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any))
			var setup Profile
			if json.Unmarshal([]byte(e[EnvProfile]), &setup) != nil || setup.Model != want {
				t.Fatal(setup)
			}
			report := func(kind string) Profile {
				t.Helper()
				v, err := h.runner.Report(ctx, "builder", "p", Report{Session: sid, Kind: kind, Lifecycle: Start, Harness: "version"})
				if err != nil {
					t.Fatal(err)
				}
				return v.(PodReply).Profile
			}
			for _, kind := range []string{KindPod, KindLaunch, KindLaunch} {
				got := report(kind)
				if got.Model != want || got.Follow.Missing == charged || !charged && (got.Effort != "low" || !strings.Contains(got.Follow.Change, "not granted")) {
					t.Fatal(got)
				}
			}
			n := 0
			for _, e := range h.mem.Events() {
				if strings.Contains(string(e.Data), `"tier_change"`) {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%d transitions", n)
			}
			h.runner.ModelTiers["named"] = modeltier.Tier{Model: "ordinary", Effort: "medium"}
			if p := report(KindLaunch); p.Model != "ordinary" || p.Follow.Missing || p.Effort != "medium" {
				t.Fatal(p)
			}
		})
	}
}

func TestR7StrongestEntryFollowsRename(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.records.Strongest = "strong-1"
	h.records.Strong = func(model string) bool { return model == h.records.Strongest }
	c := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	setEnv(c, map[string]string{"CMEM_ROUTINE_MODELS": "strong-1", "AGENT_TIER": "custom", "AGENT_TIERS": `{"custom":{"model":"strong-1"}}`})
	h.records.Tiers = modeltier.Set{"custom": {Model: "strong-1"}}
	tk, err := h.records.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "entry", Done: "done", Agent: "builder"})
	if err != nil {
		t.Fatal(err)
	}
	ss, _, err := h.records.Session(ctx, tk.Sessions[0])
	if err != nil || ss.Profile.Model != "strong-1" || !ss.Profile.HardRequest {
		t.Fatal(ss.Profile, err)
	}
	h.records.Strongest = "strong-2"
	h.records.RefreshProfile(&ss.Profile, modeltier.Set{"custom": {Model: "strong-2"}})
	if ss.Profile.Model != "strong-2" {
		t.Fatal(ss.Profile)
	}
}
