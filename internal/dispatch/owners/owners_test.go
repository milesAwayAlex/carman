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
		"sb/Job/trial-job":                   {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x", Via: "trial-dispatcher-1-a", Trial: "x", Workload: "Deployment/trial-dispatcher"},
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

// TestR10_SandboxOrphansAreToldOnce: what a task that finished over
// OrphanAfter ago left is told at the first pass; what has no owner once
// it has been seen so for NoneGrace, in one event, grouped by owner and
// namespace (what has no owner in the sandbox apart from what has none in
// the installation's namespace); a pod gone that no session recorded is
// told once OrphanAfter has passed since it was found gone; nothing is
// told twice, across a restart too; what is gone and comes back with a new
// UID is told again, once seen for the grace; the listing is recorded only
// when it changes.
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
			for _, g := range d.Groups {
				for _, x := range g.Entries {
					if x.Namespace != g.Namespace || x.Owner.Key() != g.Owner.Key() {
						t.Errorf("%s/%s is in the group %s", x.Namespace, x.Name, g.Key())
					}
					out[g.Key()] = append(out[g.Key()], x.Kind+"/"+x.Name)
				}
			}
		}
		return out
	}
	want := map[string][]string{
		"task/t2 in sb": {"Deployment/left"},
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
		t.Fatalf("the first pass told %v, want %v", got, want)
	}
	if n := len(log.of(TypeOrphan)); n != 1 {
		t.Fatalf("%d orphan events for one pass, want 1", n)
	}
	if n := len(log.of(TypeOwners)); n != 1 {
		t.Fatalf("%d listings recorded, want 1", n)
	}

	// Just short of the grace, and from a new watch (a restart): nothing
	// new, nor a listing.
	now = now.Add(NoneGrace - time.Minute)
	if err := newWatch(log, lister, &now).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := told(); !same(got, want) || len(log.of(TypeOwners)) != 1 {
		t.Fatalf("a pass within the grace told %v and recorded %d listings", got, len(log.of(TypeOwners)))
	}

	// Seen with no owner for the grace: told, in one event, the sandbox's
	// first.
	now = now.Add(time.Minute)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	want["none in inst"] = []string{"Pod/stray"}
	want["none in sb"] = []string{"Deployment/old", "Deployment/token"}
	if got := told(); !same(got, want) || len(log.of(TypeOrphan)) != 2 {
		t.Fatalf("after the grace told %v in %d events, want %v in 2", got, len(log.of(TypeOrphan)), want)
	}
	var second Orphans
	_ = json.Unmarshal(log.of(TypeOrphan)[1].Data, &second)
	if g := second.Groups; len(g) != 2 || !g[0].Sandbox || g[1].Sandbox {
		t.Errorf("the groups, the sandbox's first: %+v", g)
	}
	if n := len(log.of(TypeOwners)); n != 2 {
		t.Fatalf("%d listings recorded once they were orphans, want 2", n)
	}

	// Again, and again from a new watch (a restart): nothing new.
	now = now.Add(5 * time.Minute)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := newWatch(log, lister, &now).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := told(); !same(got, want) || len(log.of(TypeOwners)) != 2 {
		t.Fatalf("a pass with nothing new told %v and recorded %d listings", got, len(log.of(TypeOwners)))
	}

	// Two hours after the pod no session recorded was found gone, what it
	// made is told, with why it is kept.
	now = now.Add(2 * time.Hour)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := told()
	if len(got) != 4 || len(got["pod//some-pod in sb"]) != 1 {
		t.Fatalf("after two hours told %v; want the ghost too", got)
	}
	last := log.of(TypeOrphan)[2]
	var d Orphans
	_ = json.Unmarshal(last.Data, &d)
	if len(d.Groups) != 1 || d.Groups[0].Entries[0].Keep != "the owner is to look at it" || d.Groups[0].Owner.Kind != KindPod {
		t.Errorf("the ghost's notice data: %+v", d)
	}
	if n := len(log.of(TypeOwners)); n != 3 {
		t.Errorf("%d listings recorded after an entry became an orphan, want 3", n)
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
	if n := len(log.of(TypeOrphan)); n != 3 {
		t.Fatalf("%d orphan events as old came back, want 3: it is new, and seen with no owner only now", n)
	}
	now = now.Add(NoneGrace)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeOrphan)); n != 4 {
		t.Fatalf("%d orphan events once old came back for the grace, want 4", n)
	}
	e := log.of(TypeOrphan)[3]
	_ = json.Unmarshal(e.Data, &d)
	if e.ID != TypeOrphan+"/4" || len(d.Groups) != 1 || d.Groups[0].Key() != "none in sb" || d.Groups[0].Entries[0].UID != "u-old-2" {
		t.Errorf("the third: %s %+v", e.ID, d)
	}
}

// TestR10_SandboxOwnerAliveWhileTaskOpenOrSessionRuns: a session's object
// is alive while its task is open or the session runs, and a session with
// no task (a conversation, resumed by a message) while its record has not
// ended; once those have ended, it is an orphan only OrphanAfter after the
// latest.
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
		{"no task, its pod gone, no lifecycle record", SessionState{PodUID: "p-old", Seen: now.Add(-5 * time.Hour)}, false, true},
		{"no task, its pod gone, its record not ended (a conversation)", SessionState{PodUID: "p-old", Seen: now.Add(-5 * time.Hour), Record: true}, true, false},
		{"no task, its record ended three hours ago", SessionState{PodUID: "p-old", Seen: now.Add(-5 * time.Hour), Record: true, Ended: now.Add(-3 * time.Hour)}, false, true},
		{"no task, its record ended an hour ago", SessionState{PodUID: "p-old", Seen: now.Add(-5 * time.Hour), Record: true, Ended: now.Add(-time.Hour)}, false, false},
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
		if e.Owner.Alive() != c.alive || Orphan(e, now, 2*time.Hour, NoneGrace) != c.orphan {
			t.Errorf("%s: alive %t orphan %t, want %t %t (%+v)", c.name, e.Owner.Alive(), Orphan(e, now, 2*time.Hour, NoneGrace), c.alive, c.orphan, e.Owner)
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
// dependents before their owners, as the dispatcher's account, and what is read of each: owner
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
	// Dependents before their owners, the sandbox before the pods that
	// made what is in it.
	wantAsked := []string{
		"/api/v1/namespaces/sb/pods", "/api/v1/namespaces/sb/persistentvolumeclaims", "/api/v1/namespaces/sb/services",
		"/apis/apps/v1/namespaces/sb/replicasets", "/apis/batch/v1/namespaces/sb/jobs",
		"/apis/apps/v1/namespaces/sb/deployments", "/apis/apps/v1/namespaces/sb/statefulsets", "/apis/batch/v1/namespaces/sb/cronjobs",
		"/api/v1/namespaces/inst/pods", "/apis/apps/v1/namespaces/inst/replicasets", "/apis/batch/v1/namespaces/inst/jobs",
		"/apis/apps/v1/namespaces/inst/deployments", "/apis/apps/v1/namespaces/inst/statefulsets", "/apis/batch/v1/namespaces/inst/cronjobs",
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

// TestR10_ANewObjectWithNoOwnerIsNotToldAtOnce: a pod listed while its
// ReplicaSet, made after the pods were listed, was not (a rollout as the
// pass lists) is its own entry with no owner for that pass, naming a
// controller not listed, and is not told. At the next pass its ReplicaSet
// is listed and it is the Deployment's. An entry with no owner is told
// only once the watch has seen it so for NoneGrace, however long ago it
// was made; outside the watch, from when it was made, or at once where
// that is not known.
func TestR10_ANewObjectWithNoOwnerIsNotToldAtOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	made := func(at time.Time) func(*Object) { return func(o *Object) { o.Created = at } }
	dep := obj(sb, "Deployment", "db", "u-db", madeBy("p-s1", agentUser, "lifecycle-start-s1-x"), made(now.Add(-time.Hour)))
	rs := obj(sb, "ReplicaSet", "db-2", "u-rs2", ownedBy("Deployment", "db", "u-db"), madeBy("", "system:serviceaccount:kube-system:deployment-controller", ""), made(now.Add(-30*time.Second)))
	pod := obj(sb, "Pod", "db-2-a", "u-pod2", ownedBy("ReplicaSet", "db-2", "u-rs2"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", ""),
		running(100, mi), made(now.Add(-20*time.Second)))
	old := obj(sb, "Deployment", "old", "u-old", made(now.Add(-24*time.Hour)))
	// Made with no maker a minute ago (the policies not yet in force).
	fresh := obj(sb, "Deployment", "fresh", "u-fresh", made(now.Add(-time.Minute)))
	home := []Object{obj(inst, "Pod", "lifecycle-start-s1-x", "p-s1", running(1, 1), label("lifecycle", "session"), label("session", "s1"))}
	lister := &fakeLister{l: Listing{Sandbox: []Object{pod, dep, old, fresh}, Home: home}}
	log := &fakeLog{}
	w := newWatch(log, lister, &now)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if ev := log.of(TypeOrphan); len(ev) != 0 {
		t.Fatalf("the first pass told %d events; nothing has been seen with no owner for the grace", len(ev))
	}
	var listed Listed
	if ev := log.of(TypeOwners); len(ev) != 1 || json.Unmarshal(ev[0].Data, &listed) != nil {
		t.Fatal("no listing recorded")
	}
	if e := byName(listed.Entries)["sb/Deployment/old"]; !e.Unowned.Equal(now) {
		t.Errorf("the listing says the old Deployment has been seen with no owner since %v, want %v", e.Unowned, now)
	}
	first := byName(mustResolve(t, w, now))
	if e := first["sb/Pod/db-2-a"]; e.Owner.Kind != KindNone || !e.Pending || Orphan(e, now, time.Hour, NoneGrace) {
		t.Errorf("the new pod: %+v, pending %t, an orphan %t", e.Owner, e.Pending, Orphan(e, now, time.Hour, NoneGrace))
	}
	if e := first["sb/Deployment/fresh"]; e.Owner.Kind != KindNone || Orphan(e, now, time.Hour, NoneGrace) || !Orphan(e, now.Add(NoneGrace), time.Hour, NoneGrace) {
		t.Errorf("the fresh Deployment: %+v, an orphan %t now, %t after the grace", e.Owner, Orphan(e, now, time.Hour, NoneGrace), Orphan(e, now.Add(NoneGrace), time.Hour, NoneGrace))
	}
	if !Orphan(Entry{Owner: Owner{Kind: KindNone}}, now, time.Hour, NoneGrace) {
		t.Error("an entry with no owner, made when is not known, is not told")
	}

	now = now.Add(5 * time.Minute)
	lister.l.Sandbox = []Object{pod, rs, dep, old, fresh}
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if ev := log.of(TypeOrphan); len(ev) != 0 {
		t.Errorf("five minutes on, told %d events", len(ev))
	}
	got := byName(mustResolve(t, w, now))
	if db := got["sb/Deployment/db"]; db.Pods != 1 || db.Owner.Kind != KindSession {
		t.Errorf("the Deployment: %+v", db)
	}
	if _, ok := got["sb/Pod/db-2-a"]; ok {
		t.Error("the pod is still an entry of its own")
	}

	// Seen with no owner for the grace: the old Deployment and the fresh
	// one, in one event; the pod, which has its owner, not.
	now = now.Add(NoneGrace - 5*time.Minute)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var d Orphans
	if ev := log.of(TypeOrphan); len(ev) != 1 || json.Unmarshal(ev[0].Data, &d) != nil || len(d.Groups) != 1 || len(d.Groups[0].Entries) != 2 {
		t.Fatalf("after the grace told %d events, %+v; want the two Deployments with no maker", len(ev), d)
	}
	for _, e := range d.Groups[0].Entries {
		if e.Name != "old" && e.Name != "fresh" {
			t.Errorf("told %s", e.Name)
		}
	}
}

// TestR10_AProbeThatEndsWithinTheGraceIsNeverTold: a pod made by hand in
// the installation's namespace, with no label of the dispatcher's and no
// workload of the deploy's (a measurement run from the owner's machine),
// that is gone within the grace is never told; one still there after it
// is, once. The grace is the watch's to set.
func TestR10_AProbeThatEndsWithinTheGraceIsNeverTold(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 22, 57, 0, 0, time.UTC)
	probe := obj(inst, "Pod", "capacity-probe", "u-probe", running(1000, 1<<30), func(o *Object) { o.Created = now })
	lister := &fakeLister{l: Listing{Home: []Object{probe}}}
	log := &fakeLog{}
	w := newWatch(log, lister, &now)
	w.Every = 5 * time.Minute
	for range 5 { // 22:57 to 23:17
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	lister.l.Home = nil // it ends at 23:20
	for range 12 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	if ev := log.of(TypeOrphan); len(ev) != 0 {
		t.Fatalf("a probe that lived 25 minutes was told: %d events", len(ev))
	}

	// The same, left running: told once the grace has passed, and once.
	probe.UID, probe.Created = "u-probe-2", now
	lister.l.Home = []Object{probe}
	start := now
	for range 12 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if n := len(log.of(TypeOrphan)); (now.Sub(start) < NoneGrace) != (n == 0) || n > 1 {
			t.Fatalf("%v after it was first seen, %d events", now.Sub(start), n)
		}
		now = now.Add(5 * time.Minute)
	}

	// A shorter grace, the watch's own.
	log2 := &fakeLog{}
	w2 := newWatch(log2, lister, &now)
	w2.NoneGrace = 10 * time.Minute
	for range 3 {
		if err := w2.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	if n := len(log2.of(TypeOrphan)); n != 1 {
		t.Errorf("with a grace of ten minutes, after ten, %d events", n)
	}
}

// TestR10_WhatWasToldIsNotToldAgainAfterADeploy: the watch's mark from
// before the grace was recorded (told entries, no record of since when they
// had no owner) tells none of them again, at the first pass after the
// deploy or after the grace; an entry it never told is told after the
// grace. And the clock of one with no owner is kept across a restart: a
// new watch on the same log tells it at the grace from when it was first
// seen, not from the restart.
func TestR10_WhatWasToldIsNotToldAgainAfterADeploy(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	made := func(o *Object) { o.Created = now.Add(-2 * time.Hour) }
	probe := obj(inst, "Pod", "capacity-probe", "u-probe", running(1000, 1<<30), made)
	left := obj(sb, "Deployment", "left-unmarked", "u-left", made)
	fresh := obj(sb, "Deployment", "never-told", "u-fresh", made)
	lister := &fakeLister{l: Listing{Home: []Object{probe}, Sandbox: []Object{left, fresh}}}
	log := &fakeLog{}
	none := Owner{Kind: KindNone}
	if err := log.SetMark(ctx, MarkName, state{Told: map[string]string{
		"u-probe": Group{Owner: none, Namespace: inst}.Key(),
		"u-left":  Group{Owner: none, Namespace: sb, Sandbox: true}.Key(),
	}, Orphans: 1}); err != nil {
		t.Fatal(err)
	}
	w := newWatch(log, lister, &now)
	start := now
	for now.Sub(start) <= 2*NoneGrace {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Minute)
	}
	var told []string
	for _, ev := range log.of(TypeOrphan) {
		var d Orphans
		_ = json.Unmarshal(ev.Data, &d)
		for _, g := range d.Groups {
			for _, x := range g.Entries {
				told = append(told, x.Name)
			}
		}
	}
	if !slices.Equal(told, []string{"never-told"}) {
		t.Errorf("after the deploy told %v, want only the one never told", told)
	}

	// A restart within the grace keeps the clock.
	probe2 := obj(inst, "Pod", "probe-2", "u-probe-2", running(1, 1))
	lister.l = Listing{Home: []Object{probe2}}
	first := now
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(log.of(TypeOrphan))
	now = now.Add(NoneGrace - 10*time.Minute)
	w = newWatch(log, lister, &now)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeOrphan)); n != before {
		t.Fatalf("%v after it was first seen, after a restart, told %d events", now.Sub(first), n-before)
	}
	now = first.Add(NoneGrace)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeOrphan)); n != before+1 {
		t.Errorf("at the grace from when it was first seen, after a restart, told %d events, want 1", n-before)
	}
}

// TestR10_WhatAPlaceMadeIsItsWhileItIs: an object made by hand from the
// owner's machine says so with made-by/place, naming the host place: in
// the installation's namespace on the pod, its workload or a Job's
// CronJob, where no owner reference says a controller made it (a pod
// made from a labelled template of a workload that is not is not the
// place's); in the sandbox where one of the owner's own credentials
// (HostUsers) made it, whatever kind of user it is: not another person's,
// not an account's token that is not one of them, nor over an agent's pod
// named as its maker. It is the place's, alive, while the installation
// has the place; one naming a place it does not have is the place's,
// ended when that was first seen, and told OrphanAfter later.
func TestR10_WhatAPlaceMadeIsItsWhileItIs(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	l := world()
	l.Home = append(l.Home,
		obj(inst, "Pod", "capacity-probe", "p-probe", running(1000, 1<<30), label(LabelPlace, "host")),
		obj(inst, "Deployment", "measure", "d-m", label(LabelPlace, "host")),
		obj(inst, "ReplicaSet", "measure-1", "rs-m", ownedBy("Deployment", "measure", "d-m")),
		obj(inst, "Pod", "measure-1-a", "p-m", ownedBy("ReplicaSet", "measure-1", "rs-m"), running(10, mi)),
		obj(inst, "Pod", "elsewhere-probe", "p-else", running(10, mi), label(LabelPlace, "laptop")),
		obj(inst, "ReplicaSet", "templated-1", "rs-t"),
		obj(inst, "Pod", "templated-1-a", "p-t", ownedBy("ReplicaSet", "templated-1", "rs-t"), running(10, mi), label(LabelPlace, "host")),
	)
	l.Sandbox = append(l.Sandbox,
		obj(sb, "Deployment", "by-hand", "u-hand", madeBy("", "system:admin", ""), label(LabelPlace, "host")),
		obj(sb, "Deployment", "by-token", "u-tok", madeBy("", "system:serviceaccount:sb:default", ""), label(LabelPlace, "host")),
		obj(sb, "Deployment", "by-another", "u-another", madeBy("", "alice", ""), label(LabelPlace, "host")),
		obj(sb, "Deployment", "by-machine", "u-machine", madeBy("", "system:serviceaccount:kube-system:owner-mac", ""), label(LabelPlace, "host")),
		obj(sb, "Deployment", "by-agent", "u-agent", madeBy("p-s1", agentUser, "lifecycle-start-s1-x"), label(LabelPlace, "host")),
		obj(sb, "Deployment", "unmarked", "u-unmarked", label(LabelPlace, "host")),
	)
	log := &fakeLog{}
	lister := &fakeLister{l: l}
	w := newWatch(log, lister, &now)
	w.Places = []string{"host"}
	w.HostUsers = []string{"system:admin", "system:serviceaccount:kube-system:owner-mac"}
	e := byName(mustResolve(t, w, now))
	place := Owner{Kind: KindPlace, Name: "host"}
	for _, k := range []string{"home/Pod/capacity-probe", "home/Deployment/measure", "sb/Deployment/by-hand", "sb/Deployment/by-machine"} {
		if e[k].Owner != place || !e[k].Owner.Alive() {
			t.Errorf("%s is %+v, want the place's, alive", k, e[k].Owner)
		}
	}
	if o := e["home/Pod/elsewhere-probe"].Owner; o.Kind != KindPlace || o.Name != "laptop" || o.Alive() {
		t.Errorf("a place the installation does not have: %+v, want the place's, ended", o)
	}
	if o := e["sb/Deployment/by-token"].Owner; o.Kind != KindNone {
		t.Errorf("an account's token's object, labelled for the place: %+v", o)
	}
	if o := e["sb/Deployment/by-another"].Owner; o.Kind != KindUser || o.Name != "alice" {
		t.Errorf("another person's object, labelled for the place: %+v, want hers", o)
	}
	if o := e["home/ReplicaSet/templated-1"].Owner; o.Kind != KindNone {
		t.Errorf("a pod made from a labelled template of a workload that is not: %+v", o)
	}
	if o := e["sb/Deployment/by-agent"].Owner; o.Kind != KindSession || o.Session != "s1" {
		t.Errorf("an agent's object, labelled for the place: %+v", o)
	}
	if o := e["sb/Deployment/unmarked"].Owner; o.Kind != KindNone {
		t.Errorf("an object with no maker written, labelled for the place: %+v", o)
	}
	if w := place.Words(); w != "place host (made by hand there)" {
		t.Errorf("the place's words: %q", w)
	}

	// Never told while the place is; the one of a place it does not have,
	// OrphanAfter after it was first seen.
	toldOf := func() []string {
		var out []string
		for _, ev := range log.of(TypeOrphan) {
			var d Orphans
			_ = json.Unmarshal(ev.Data, &d)
			for _, g := range d.Groups {
				for _, x := range g.Entries {
					out = append(out, x.Name)
				}
			}
		}
		return out
	}
	for range 3 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	got := toldOf()
	for _, n := range []string{"capacity-probe", "measure", "by-hand"} {
		if slices.Contains(got, n) {
			t.Errorf("%s, the place's, was told", n)
		}
	}
	if !slices.Contains(got, "elsewhere-probe") || !slices.Contains(got, "by-token") {
		t.Errorf("told %v; want the other place's probe after two hours, and the token's", got)
	}

	// The installation no longer has the place (no host token): what it
	// made is told OrphanAfter after that was first seen.
	w.Places = nil
	for range 4 {
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	if got := toldOf(); !slices.Contains(got, "capacity-probe") || !slices.Contains(got, "measure") || !slices.Contains(got, "by-hand") {
		t.Errorf("once the place is gone, told %v", got)
	}
}

// TestR10_WhatIsBeingCollectedIsNotTold: a Deployment deleted between the
// pass's list of ReplicaSets and its list of Deployments leaves its old
// ReplicaSet, which names it, an entry with no owner; it is the garbage
// collector's to remove, and is not told. One whose controller is listed
// but of a kind that does not make it is told.
func TestR10_WhatIsBeingCollectedIsNotTold(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	long := func(o *Object) { o.Created = now.Add(-24 * time.Hour) }
	rs := obj(sb, "ReplicaSet", "db-1", "u-rs", ownedBy("Deployment", "db", "u-db-deleted"), madeBy("", "system:serviceaccount:kube-system:deployment-controller", ""), long)
	pod := obj(sb, "Pod", "db-1-a", "u-pod", ownedBy("ReplicaSet", "db-1", "u-rs"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", ""), running(100, mi), long)
	dep := obj(sb, "Deployment", "web", "u-web", long)
	misfit := obj(sb, "Pod", "misfit", "u-misfit", ownedBy("ReplicaSet", "web", "u-web"), running(1, mi), long)
	log := &fakeLog{}
	w := newWatch(log, &fakeLister{l: Listing{Sandbox: []Object{pod, misfit, rs, dep}}}, &now)
	for range 2 { // seen, and seen again after the grace
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(NoneGrace)
	}
	e := byName(mustResolve(t, w, now))
	if r := e["sb/ReplicaSet/db-1"]; !r.Pending || r.Pods != 1 || Orphan(r, now, time.Hour, NoneGrace) {
		t.Errorf("the ReplicaSet whose Deployment went: %+v", r)
	}
	if m := e["sb/Pod/misfit"]; m.Pending || !Orphan(m, now, time.Hour, NoneGrace) {
		t.Errorf("the pod naming a Deployment: %+v", m)
	}
	var d Orphans
	if ev := log.of(TypeOrphan); len(ev) != 1 || json.Unmarshal(ev[0].Data, &d) != nil || len(d.Groups) != 1 {
		t.Fatalf("told %d events", len(ev))
	}
	var told []string
	for _, x := range d.Groups[0].Entries {
		told = append(told, x.Name)
	}
	slices.Sort(told)
	if !slices.Equal(told, []string{"misfit", "web"}) {
		t.Errorf("told %v, want the misfit pod and the Deployment with no maker, not what is being collected", told)
	}
}

func mustResolve(t *testing.T, w *Watch, now time.Time) []Entry {
	t.Helper()
	var st state
	got, err := w.resolve(context.Background(), &st, now)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestR10_AControllerReferenceIsFollowedOnlyWhereItFits: an agent that
// names another's workload as the controller of what it made does not put
// it there: a reference is followed only from an object no pod made, to a
// listed object of a kind that makes it (a pod to its ReplicaSet, Job or
// StatefulSet; a ReplicaSet to its Deployment; a Job to its CronJob; a
// claim to its StatefulSet).
func TestR10_AControllerReferenceIsFollowedOnlyWhereItFits(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	l := world()
	l.Sandbox = append(l.Sandbox,
		// Made by the pod no session recorded, naming s1's ReplicaSet.
		obj(sb, "Pod", "hidden", "u-hidden", ownedBy("ReplicaSet", "db-1", "u-db-rs"), madeBy("p-unknown", agentUser, "some-pod"), running(1000, 1<<30)),
		// No maker, naming a Deployment, which makes no pod itself.
		obj(sb, "Pod", "skips", "u-skips", ownedBy("ReplicaSet", "db", "u-db"), running(1, mi)),
		// A Job of a CronJob, made by the cronjob controller.
		obj(sb, "CronJob", "nightly", "u-cj", madeBy("p-s1", agentUser, "lifecycle-start-s1-x")),
		obj(sb, "Job", "nightly-1", "u-cj-1", ownedBy("CronJob", "nightly", "u-cj"), madeBy("", "system:serviceaccount:kube-system:cronjob-controller", "")),
	)
	r := newResolver(l, map[string]PodSeen{}, map[string]time.Time{}, now, func(id string) (SessionState, bool) {
		return SessionState{Agent: "lead", Task: "t1"}, id == "s1"
	})
	e := byName(r.entries())
	if h := e["sb/Pod/hidden"]; h.Owner.Kind != KindPod || h.Owner.Pod != "some-pod" || h.CPU != 1000 {
		t.Errorf("the pod naming another's ReplicaSet: %+v", h)
	}
	if db := e["sb/Deployment/db"]; db.Pods != 2 || db.CPU != 600 {
		t.Errorf("db counts %d pods, %d mCPU: another's pod was put in it", db.Pods, db.CPU)
	}
	if s := e["sb/Pod/skips"]; s.Owner.Kind != KindNone {
		t.Errorf("the pod naming a Deployment: %+v", s)
	}
	if _, ok := e["sb/Job/nightly-1"]; ok || e["sb/CronJob/nightly"].Owner.Task != "t1" {
		t.Errorf("a CronJob's Job is not the CronJob's: %+v", e["sb/CronJob/nightly"])
	}
}
