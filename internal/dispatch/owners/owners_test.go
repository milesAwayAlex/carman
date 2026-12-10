package owners

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

type fakeLog struct {
	events []dispatch.Event
	ids    map[string]bool
	mark   []byte
	// started are the session.started records the log has.
	started []dispatch.Record
}

func (f *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	if f.ids == nil {
		f.ids = map[string]bool{}
	}
	if !f.ids[e.ID] {
		f.ids[e.ID] = true
		f.events = append(f.events, e)
	}
	return nil
}
func (f *fakeLog) Mark(_ context.Context, _ string, v any) (bool, error) {
	if f.mark == nil {
		return false, nil
	}
	return true, json.Unmarshal(f.mark, v)
}
func (f *fakeLog) SetMark(_ context.Context, _ string, v any) error {
	f.mark, _ = json.Marshal(v)
	return nil
}
func (f *fakeLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range f.started {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeLog) of(typ string) []dispatch.Event {
	var out []dispatch.Event
	for _, e := range f.events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}
func (f *fakeLog) sessionStarted(seq int64, session, agent, podUID string, at time.Time) {
	b, _ := json.Marshal(map[string]string{"id": session, "agent": agent, "pod_uid": podUID})
	f.started = append(f.started, dispatch.Record{Seq: seq, Event: dispatch.Event{ID: "s/" + podUID, Type: typeSessionStarted, Time: at, Data: b}})
}

type fakeLister struct {
	l   Listing
	err error
}

func (f *fakeLister) List(context.Context) (Listing, error) { return f.l, f.err }

type fakeSessions map[string]SessionState

func (f fakeSessions) Session(_ context.Context, id string) (SessionState, bool, error) {
	s, ok := f[id]
	return s, ok, nil
}

const (
	sb   = "sb"
	inst = "inst"
	mi   = int64(1) << 20
)

func obj(ns, kind, name, uid string, opts ...func(*Object)) Object {
	o := Object{Kind: kind, Namespace: ns, Name: name, UID: uid, Labels: map[string]string{}, Annotations: map[string]string{}}
	for _, f := range opts {
		f(&o)
	}
	return o
}
func madeBy(podUID, user, pod string) func(*Object) {
	return func(o *Object) {
		o.Labels[LabelPodUID], o.Labels[LabelAccount] = podUID, ""
		o.Annotations[AnnotationUser], o.Annotations[AnnotationPod] = user, pod
	}
}
func label(k, v string) func(*Object) { return func(o *Object) { o.Labels[k] = v } }
func annotate(k, v string) func(*Object) {
	return func(o *Object) { o.Annotations[k] = v }
}
func ownedBy(kind, name, uid string) func(*Object) {
	return func(o *Object) { o.Owners = append(o.Owners, Ref{Kind: kind, Name: name, UID: uid, Controller: true}) }
}
func running(cpu, mem int64) func(*Object) {
	return func(o *Object) { o.Phase, o.CPU, o.Memory = "Running", cpu, mem }
}

const agentUser = "system:serviceaccount:inst:agent"

// world is an installation's namespace and its sandbox: the chart's
// dispatcher, a CronJob of the chart's, a lifecycle session's pod (s1, of
// task t1), a run of a dispatcher's task, a standing agent's pod and a pod
// nobody made; in the sandbox, what the session made (a Deployment with
// two pods, its Service, a trial whose dispatcher made a Job), what a
// session made whose pod has gone (s2, of task t2), what a pod no session
// recorded made, a StatefulSet a standing agent made with its claim, a
// claim a person made, something made with an account's token that is no
// pod's, and something made before makers were recorded.
func world() Listing {
	home := []Object{
		obj(inst, "Deployment", "dispatcher", "d1", annotate(AnnotationRelease, "carman")),
		obj(inst, "ReplicaSet", "dispatcher-abc", "rs1", ownedBy("Deployment", "dispatcher", "d1")),
		obj(inst, "Pod", "dispatcher-abc-x", "p-disp", ownedBy("ReplicaSet", "dispatcher-abc", "rs1"), running(100, 128*mi)),
		obj(inst, "CronJob", "backup", "cj1", annotate(AnnotationRelease, "carman")),
		obj(inst, "Job", "backup-1", "j-b", ownedBy("CronJob", "backup", "cj1")),
		obj(inst, "Pod", "backup-1-x", "p-backup", ownedBy("Job", "backup-1", "j-b"), running(50, 64*mi)),
		obj(inst, "Job", "lifecycle-start-s1", "j-s1"),
		obj(inst, "Pod", "lifecycle-start-s1-x", "p-s1", ownedBy("Job", "lifecycle-start-s1", "j-s1"), running(500, 1024*mi),
			label("lifecycle", "session"), label("session", "s1"), label("agent", "lead")),
		obj(inst, "Job", "run-t9", "j-t9"),
		obj(inst, "Pod", "run-t9-x", "p-t9", ownedBy("Job", "run-t9", "j-t9"), running(100, 256*mi), label("dispatcher/task", "t9"), label("agent", "assistant")),
		obj(inst, "StatefulSet", "agent-desk", "sts-desk", annotate(AnnotationRelease, "carman")),
		obj(inst, "Pod", "agent-desk-0", "p-desk", ownedBy("StatefulSet", "agent-desk", "sts-desk"), running(200, 512*mi), label("agent", "desk")),
		obj(inst, "Pod", "stray", "p-stray", running(10, 10*mi)),
		obj(inst, "Pod", "done-run", "p-done", label("dispatcher/task", "t8"), func(o *Object) { o.Phase = "Succeeded" }),
	}
	sandbox := []Object{
		obj(sb, "Deployment", "db", "u-db", madeBy("p-s1", agentUser, "lifecycle-start-s1-x")),
		obj(sb, "ReplicaSet", "db-1", "u-db-rs", ownedBy("Deployment", "db", "u-db"), madeBy("", "system:serviceaccount:kube-system:deployment-controller", "")),
		obj(sb, "Pod", "db-1-a", "u-db-a", ownedBy("ReplicaSet", "db-1", "u-db-rs"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", ""), running(300, 1536*mi)),
		obj(sb, "Pod", "db-1-b", "u-db-b", ownedBy("ReplicaSet", "db-1", "u-db-rs"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", ""), running(300, 1536*mi)),
		obj(sb, "Service", "db", "u-db-svc", madeBy("p-s1", agentUser, "lifecycle-start-s1-x")),
		obj(sb, "Deployment", "trial-dispatcher", "u-td", madeBy("p-s1", agentUser, "lifecycle-start-s1-x"), label("trial", "x")),
		obj(sb, "ReplicaSet", "trial-dispatcher-1", "u-td-rs", ownedBy("Deployment", "trial-dispatcher", "u-td"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", "")),
		obj(sb, "Pod", "trial-dispatcher-1-a", "u-td-pod", ownedBy("ReplicaSet", "trial-dispatcher-1", "u-td-rs"), madeBy("", "x", ""), running(100, 128*mi)),
		obj(sb, "Job", "trial-job", "u-tj", madeBy("u-td-pod", "system:serviceaccount:sb:trial-dispatcher", "trial-dispatcher-1-a")),
		obj(sb, "Deployment", "left", "u-left", madeBy("p-gone", agentUser, "lifecycle-start-s2-x")),
		obj(sb, "Deployment", "ghost", "u-ghost", madeBy("p-unknown", agentUser, "some-pod"), annotate(AnnotationKeep, "the owner is to look at it")),
		obj(sb, "StatefulSet", "pg", "u-pg", madeBy("p-desk", agentUser, "agent-desk-0"), func(o *Object) { o.ClaimTemplates = []string{"data"} }),
		obj(sb, "PersistentVolumeClaim", "data-pg-0", "u-pvc", madeBy("", "system:serviceaccount:kube-system:statefulset-controller", ""), func(o *Object) { o.Storage = 1 << 30 }),
		obj(sb, "PersistentVolumeClaim", "manual", "u-manual", madeBy("", "alice", "")),
		obj(sb, "Deployment", "token", "u-token", madeBy("", "system:serviceaccount:sb:default", "")),
		obj(sb, "Deployment", "old", "u-old"),
	}
	return Listing{Sandbox: sandbox, Home: home}
}

func byName(entries []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range entries {
		ns := "home"
		if e.Sandbox {
			ns = "sb"
		}
		out[ns+"/"+e.Kind+"/"+e.Name] = e
	}
	return out
}

func newWatch(log *fakeLog, l *fakeLister, now *time.Time) *Watch {
	sessions := fakeSessions{
		"s1": {Agent: "lead", Task: "t1", PodUID: "p-s1", Seen: *now},
		"s2": {Agent: "lead", Task: "t2", TaskFinished: now.Add(-3 * time.Hour), Seen: now.Add(-3 * time.Hour)},
	}
	return &Watch{Log: log, Lister: l, Sessions: sessions, Now: func() time.Time { return *now }}
}

// TestR10_SandboxOwnersAreFoundFromTheirMakers: each entry's owner, from
// the maker the API server wrote on it and what the dispatcher knows of
// its pods and sessions.
func TestR10_SandboxOwnersAreFoundFromTheirMakers(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	log.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	w := newWatch(log, &fakeLister{l: world()}, &now)
	var st state
	if err := w.pods(context.Background(), &st, now); err != nil {
		t.Fatal(err)
	}
	got, err := w.resolve(context.Background(), &st, now)
	if err != nil {
		t.Fatal(err)
	}
	e := byName(got)
	want := map[string]Owner{
		"home/Deployment/dispatcher":         {Kind: KindChart, Name: "carman"},
		"home/CronJob/backup":                {Kind: KindChart, Name: "carman"},
		"home/Job/lifecycle-start-s1":        {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x"},
		"home/Job/run-t9":                    {Kind: KindRun, Task: "t9", Agent: "assistant", Pod: "run-t9-x"},
		"home/StatefulSet/agent-desk":        {Kind: KindAgent, Agent: "desk", Pod: "agent-desk-0"},
		"home/Pod/stray":                     {Kind: KindNone},
		"sb/Deployment/db":                   {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x"},
		"sb/Service/db":                      {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x"},
		"sb/Deployment/trial-dispatcher":     {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x"},
		"sb/Job/trial-job":                   {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x", Via: "trial-dispatcher-1-a"},
		"sb/Deployment/left":                 {Kind: KindSession, Session: "s2", Agent: "lead", Task: "t2", Pod: "lifecycle-start-s2-x", Ended: now.Add(-3 * time.Hour)},
		"sb/Deployment/ghost":                {Kind: KindPod, Pod: "some-pod", Ended: now},
		"sb/StatefulSet/pg":                  {Kind: KindAgent, Agent: "desk", Pod: "agent-desk-0"},
		"sb/PersistentVolumeClaim/data-pg-0": {Kind: KindAgent, Agent: "desk", Pod: "agent-desk-0"},
		"sb/PersistentVolumeClaim/manual":    {Kind: KindUser, Name: "alice"},
		"sb/Deployment/token":                {Kind: KindNone},
		"sb/Deployment/old":                  {Kind: KindNone},
	}
	for k, o := range want {
		g, ok := e[k]
		if !ok {
			t.Errorf("%s is not an entry", k)
			continue
		}
		g.Owner.Why = ""
		if g.Owner != o {
			t.Errorf("%s is owned by %+v, want %+v", k, g.Owner, o)
		}
	}
	if len(e) != len(want) {
		var names []string
		for k := range e {
			names = append(names, k)
		}
		slices.Sort(names)
		t.Errorf("entries %v, want %d (a ReplicaSet, a pod of a workload, an ended pod is no entry)", names, len(want))
	}
	if db := e["sb/Deployment/db"]; db.Pods != 2 || db.CPU != 600 || db.Memory != 3072*mi {
		t.Errorf("db holds %d pods, %d mCPU, %d bytes; want its two pods' requests", db.Pods, db.CPU, db.Memory)
	}
	if s := e["sb/Deployment/db"].Size(); s != "2 pods asking 0.6 CPU and 3.0 GiB" {
		t.Errorf("db's size in words: %q", s)
	}
	if pvc := e["sb/PersistentVolumeClaim/data-pg-0"]; pvc.Storage != 1<<30 {
		t.Errorf("the claim's storage is %d", pvc.Storage)
	}
	if g := e["sb/Deployment/ghost"]; g.Keep != "the owner is to look at it" {
		t.Errorf("the kept entry says %q", g.Keep)
	}
	if why := e["sb/Deployment/old"].Owner.Why; why == "" {
		t.Error("an entry with no owner does not say why")
	}
}

// TestR10_SandboxOrphansAreToldOnce: what has no owner and what a task
// that finished over OrphanAfter ago left are told at the first pass, one
// event for each owner; a pod gone that no session recorded is told once
// OrphanAfter has passed since it was found gone; nothing is told twice,
// across a restart too; what is gone and comes back with a new UID is
// told again; the listing is recorded only when it changes.
func TestR10_SandboxOrphansAreToldOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	log.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	lister := &fakeLister{l: world()}
	w := newWatch(log, lister, &now)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	told := func() map[string][]string {
		out := map[string][]string{}
		for _, e := range log.of(TypeOrphan) {
			var d Orphans
			if err := json.Unmarshal(e.Data, &d); err != nil {
				t.Fatal(err)
			}
			for _, x := range d.Entries {
				out[e.Subject] = append(out[e.Subject], x.Kind+"/"+x.Name)
			}
		}
		return out
	}
	want := map[string][]string{
		"none":    {"Pod/stray", "Deployment/old", "Deployment/token"},
		"task/t2": {"Deployment/left"},
	}
	same := func(a, b map[string][]string) bool {
		if len(a) != len(b) {
			return false
		}
		for k, v := range a {
			x, y := slices.Clone(v), slices.Clone(b[k])
			slices.Sort(x)
			slices.Sort(y)
			if !slices.Equal(x, y) {
				return false
			}
		}
		return true
	}
	if got := told(); !same(got, want) {
		t.Fatalf("told %v, want %v", got, want)
	}
	if n := len(log.of(TypeOwners)); n != 1 {
		t.Fatalf("%d listings recorded, want 1", n)
	}

	// Again, and again from a new watch (a restart): nothing new.
	now = now.Add(5 * time.Minute)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := newWatch(log, lister, &now).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := told(); !same(got, want) || len(log.of(TypeOwners)) != 1 {
		t.Fatalf("a pass with nothing new told %v and recorded %d listings", got, len(log.of(TypeOwners)))
	}

	// Two hours after the pod no session recorded was found gone, what it
	// made is told, with why it is kept.
	now = now.Add(2 * time.Hour)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := told()
	if len(got) != 3 || len(got["pod//some-pod"]) != 1 {
		t.Fatalf("after two hours told %v; want the ghost too", got)
	}
	last := log.of(TypeOrphan)[2]
	var d Orphans
	_ = json.Unmarshal(last.Data, &d)
	if d.Entries[0].Keep != "the owner is to look at it" || d.Owner.Kind != KindPod {
		t.Errorf("the ghost's notice data: %+v", d)
	}
	if n := len(log.of(TypeOwners)); n != 2 {
		t.Errorf("%d listings recorded after an entry became an orphan, want 2", n)
	}

	// old goes, and something of the same name comes back, unmade by
	// anyone known: told again.
	for i, o := range lister.l.Sandbox {
		if o.Name == "old" {
			lister.l.Sandbox[i].UID = "u-old-2"
		}
	}
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeOrphan)); n != 4 {
		t.Fatalf("%d orphan events after old came back, want 4", n)
	}
	if e := log.of(TypeOrphan)[3]; e.Subject != "none" || e.ID != TypeOrphan+"/4" {
		t.Errorf("the fourth: %s %s", e.ID, e.Subject)
	}
}

// TestR10_SandboxOwnerAliveWhileTaskOpenOrSessionRuns: a session's object
// is alive while its task is open or the session runs; once both have
// ended, it is an orphan only OrphanAfter after the later of the two.
func TestR10_SandboxOwnerAliveWhileTaskOpenOrSessionRuns(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		st     SessionState
		alive  bool
		orphan bool
	}{
		{"task open, session not running", SessionState{Task: "t", Seen: now.Add(-10 * time.Hour)}, true, false},
		{"task finished, session still running (a follow-up)", SessionState{Task: "t", TaskFinished: now.Add(-5 * time.Hour), PodUID: "p-s"}, true, false},
		{"no task, its pod running", SessionState{PodUID: "p-s", Seen: now.Add(-5 * time.Hour)}, true, false},
		{"no task, its pod gone", SessionState{PodUID: "p-old", Seen: now.Add(-5 * time.Hour)}, false, true},
		{"task finished an hour ago", SessionState{Task: "t", TaskFinished: now.Add(-time.Hour), Seen: now.Add(-time.Hour)}, false, false},
		{"task finished five hours ago, session seen an hour ago", SessionState{Task: "t", TaskFinished: now.Add(-5 * time.Hour), Seen: now.Add(-time.Hour)}, false, false},
		{"task finished three hours ago", SessionState{Task: "t", TaskFinished: now.Add(-3 * time.Hour), Seen: now.Add(-3 * time.Hour)}, false, true},
		{"a session of no task, ended three hours ago", SessionState{Seen: now.Add(-3 * time.Hour)}, false, true},
	}
	for _, c := range cases {
		l := Listing{Sandbox: []Object{obj(sb, "Deployment", "x", "u-x", madeBy("p-x", agentUser, "pod-x"))}}
		if c.st.PodUID == "p-s" {
			// The session's pod runs (it says no session label: a standing
			// agent's, or the follow-up's).
			l.Home = []Object{obj(inst, "Pod", "pod-s", "p-s", running(1, 1))}
		}
		r := newResolver(l, map[string]PodSeen{"p-x": {Session: "s"}}, map[string]time.Time{}, now,
			func(string) (SessionState, bool) { return c.st, true })
		e := r.entries()[0]
		if e.Owner.Alive() != c.alive || Orphan(e, now, 2*time.Hour) != c.orphan {
			t.Errorf("%s: alive %t orphan %t, want %t %t (%+v)", c.name, e.Owner.Alive(), Orphan(e, now, 2*time.Hour), c.alive, c.orphan, e.Owner)
		}
	}
}

// TestR10_SandboxWatchThatCannotListIsTold: failing to list for an hour
// is told once, until it lists again.
func TestR10_SandboxWatchThatCannotListIsTold(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	lister := &fakeLister{err: errors.New("pods is forbidden")}
	w := newWatch(log, lister, &now)
	for range 12 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	if n := len(log.of(TypeUnread)); n != 0 {
		t.Fatalf("told after 55 minutes: %d", n)
	}
	for range 3 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	if n := len(log.of(TypeUnread)); n != 1 {
		t.Fatalf("%d unread events after an hour, want 1", n)
	}
	lister.err, lister.l = nil, Listing{}
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	lister.err = errors.New("again")
	now = now.Add(61 * time.Minute)
	for range 2 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(61 * time.Minute)
	}
	if n := len(log.of(TypeUnread)); n != 2 {
		t.Fatalf("%d unread events after it listed and failed again, want 2", n)
	}
}

// TestR10_ATaskFinishSaysWhatItLeaves: what a task's sessions made and the
// sandbox still has, the trial's dispatcher's Job included; not another
// task's, nor anything of the installation's namespace.
func TestR10_ATaskFinishSaysWhatItLeaves(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	log.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	w := newWatch(log, &fakeLister{l: world()}, &now)
	got, err := w.MadeFor(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.Kind+"/"+e.Name)
	}
	want := []string{"Deployment/db", "Deployment/trial-dispatcher", "Job/trial-job", "Service/db"}
	if !slices.Equal(names, want) {
		t.Errorf("t1 leaves %v, want %v", names, want)
	}
	if got, _ := w.MadeFor(context.Background(), "t2"); len(got) != 1 || got[0].Name != "left" {
		t.Errorf("t2 leaves %v", got)
	}
	if log.mark != nil || len(log.events) != 0 {
		t.Error("a task's finish changed the watch's mark or recorded something")
	}
}

// TestR10_QuantitiesAsKubernetesWritesThem: CPU and memory requests.
func TestR10_QuantitiesAsKubernetesWritesThem(t *testing.T) {
	for in, want := range map[string]float64{"500m": 0.5, "2": 2, "0.25": 0.25, "512Mi": 512 << 20, "1Gi": 1 << 30, "1G": 1e9, "100k": 1e5, "1e3": 1000} {
		if got, ok := Quantity(in); !ok || got != want {
			t.Errorf("%s: %v %t, want %v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "x", "-1", "1Zi"} {
		if _, ok := Quantity(bad); ok {
			t.Errorf("%q read as a quantity", bad)
		}
	}
	cpu, mem := podRequests([]container{{resources{map[string]string{"cpu": "250m", "memory": "256Mi"}}}, {resources{map[string]string{"cpu": "250m", "memory": "256Mi"}}}},
		[]container{{resources{map[string]string{"cpu": "1", "memory": "128Mi"}}}})
	if cpu != 1000 || mem != 512<<20 {
		t.Errorf("a pod asks %d mCPU and %d bytes; want its largest init container's CPU and its containers' memory", cpu, mem)
	}
}

// TestR10_SandboxIsListedThroughTheAPI: the kinds listed in each namespace,
// as the dispatcher's account, and what is read of each: owner
// references, the maker, a pod's requests and phase, a claim's storage, a
// StatefulSet's claim templates. A refusal is an error, not an empty
// sandbox.
func TestR10_SandboxIsListedThroughTheAPI(t *testing.T) {
	var asked []string
	refuse := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer the-token" {
			t.Errorf("asked %s without the account's token", r.URL.Path)
		}
		if r.URL.Path == refuse {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","message":"forbidden"}`)
			return
		}
		items := "[]"
		switch r.URL.Path {
		case "/api/v1/namespaces/sb/pods":
			items = `[{"metadata":{"name":"db-1-a","uid":"u1","labels":{"made-by/pod-uid":""},"annotations":{"made-by/user":"system:serviceaccount:kube-system:replicaset-controller"},
				"ownerReferences":[{"kind":"ReplicaSet","name":"db-1","uid":"u-rs","controller":true}],"creationTimestamp":"2026-12-10T05:00:00Z"},
				"spec":{"containers":[{"resources":{"requests":{"cpu":"300m","memory":"1536Mi"}}},{"resources":{}}]},"status":{"phase":"Running"}}]`
		case "/api/v1/namespaces/sb/persistentvolumeclaims":
			items = `[{"metadata":{"name":"data-pg-0","uid":"u2"},"spec":{"resources":{"requests":{"storage":"1Gi"}}}}]`
		case "/apis/apps/v1/namespaces/sb/statefulsets":
			items = `[{"metadata":{"name":"pg","uid":"u3","labels":{"made-by/pod-uid":"p1"}},"spec":{"volumeClaimTemplates":[{"metadata":{"name":"data"}}]}}]`
		case "/api/v1/namespaces/inst/pods":
			items = `[{"metadata":{"name":"lifecycle-x","uid":"p1","labels":{"lifecycle":"session","session":"s1"}},"spec":{"containers":[]},"status":{"phase":"Running"}}]`
		}
		fmt.Fprintf(w, `{"items":%s}`, items)
	}))
	defer srv.Close()
	k := Kube{Client: &kube.Client{Base: srv.URL, HTTP: srv.Client(), Token: func() (string, error) { return "the-token", nil }}, Sandbox: sb, Home: inst}
	l, err := k.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantAsked := []string{
		"/apis/apps/v1/namespaces/sb/deployments", "/apis/apps/v1/namespaces/sb/statefulsets", "/apis/apps/v1/namespaces/sb/replicasets",
		"/apis/batch/v1/namespaces/sb/cronjobs", "/apis/batch/v1/namespaces/sb/jobs", "/api/v1/namespaces/sb/services",
		"/api/v1/namespaces/sb/persistentvolumeclaims", "/api/v1/namespaces/sb/pods",
		"/apis/apps/v1/namespaces/inst/deployments", "/apis/apps/v1/namespaces/inst/statefulsets", "/apis/apps/v1/namespaces/inst/replicasets",
		"/apis/batch/v1/namespaces/inst/cronjobs", "/apis/batch/v1/namespaces/inst/jobs", "/api/v1/namespaces/inst/pods",
	}
	if !slices.Equal(asked, wantAsked) {
		t.Errorf("asked %v, want %v", asked, wantAsked)
	}
	var pod, pvc, sts Object
	for _, o := range l.Sandbox {
		switch o.Kind {
		case "Pod":
			pod = o
		case "PersistentVolumeClaim":
			pvc = o
		case "StatefulSet":
			sts = o
		}
	}
	if pod.CPU != 300 || pod.Memory != 1536*mi || pod.Phase != "Running" || len(pod.Owners) != 1 || !pod.Owners[0].Controller || pod.Owners[0].UID != "u-rs" ||
		pod.Annotations[AnnotationUser] == "" || pod.Created.IsZero() || pod.Namespace != sb {
		t.Errorf("the pod as read: %+v", pod)
	}
	if pvc.Storage != 1<<30 || !slices.Equal(sts.ClaimTemplates, []string{"data"}) || sts.Labels[LabelPodUID] != "p1" {
		t.Errorf("the claim and the StatefulSet as read: %+v %+v", pvc, sts)
	}
	if len(l.Home) != 1 || l.Home[0].Labels["session"] != "s1" || l.Home[0].Namespace != inst {
		t.Errorf("the home namespace as read: %+v", l.Home)
	}
	refuse = "/apis/batch/v1/namespaces/sb/jobs"
	if _, err := k.List(context.Background()); err == nil || !kube.IsStatus(errors.Unwrap(err), http.StatusForbidden) {
		t.Errorf("a refused list gave %v", err)
	}
}
