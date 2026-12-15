// Package owners says whose everything is that runs in the agents' sandbox
// and in the installation's own namespace (ADR 0130), with no
// model.
//
// Every object made in the sandbox carries its maker as the API server
// wrote it from the request's credential (the chart's sandbox-makers
// policies): the UID of the pod whose token made it (made-by/pod-uid), and
// the account and the username. The dispatcher knows whose each of its
// pods is (a lifecycle session's, a run of a task, a standing agent's), and
// a session records each pod it runs in (session.started), so that a pod
// that has gone is still known. From those, each object's owner: the
// chart, a session and its task, a run, an agent, a user, or none.
//
// An object made by hand from the owner's machine says so with the label
// made-by/place, naming the host place (ADR 0049): it is the place's for
// as long as the installation has that place.
//
// An owner is alive while its task is open or its session runs (one with
// no task while its record has not ended). What has been seen with no
// owner for a grace (thirty minutes), or whose owner ended more than a set
// time ago, is an orphan: recorded as sandbox.orphan and told to the owner
// once, a pass's in one notice (the dispatcher's notices). So a probe that
// lives a few minutes is never told. Nothing is deleted.
//
// What a trial's workload made (its dispatcher's Jobs and claims) is the
// trial's maker's, alive while the trial is up, though the pod that made it
// has gone; and what a session left is told to that session first, or the
// session above its task, and to the owner only where none can take it or
// it is still there an hour later (ADR new-trial-orphans-to-maker).
package owners

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The labels and annotations the sandbox's policies write, and the one an
// agent writes on what it keeps.
const (
	LabelPodUID    = "made-by/pod-uid"
	LabelAccount   = "made-by/account"
	AnnotationUser = "made-by/user"
	AnnotationPod  = "made-by/pod"
	AnnotationKeep = "sandbox/keep"
	// LabelPlace is put by a person on what they make by hand from the
	// owner's machine: the host place's name (DISPATCHER_PLACE).
	LabelPlace = "made-by/place"
	// AnnotationRelease is the release helm made an object in.
	AnnotationRelease = "meta.helm.sh/release-name"
)

// The labels the dispatcher puts on the pods it makes (kube.LabelSession,
// kube.LabelLifecycle, kube.LabelTask), and the agent's.
const (
	labelSession   = "session"
	labelLifecycle = "lifecycle"
	labelTask      = "dispatcher/task"
	labelAgent     = "agent"
	// labelTrial is what scripts/trial.sh puts on everything of a trial,
	// and its dispatcher on everything it makes (its selector, ADR 0054).
	labelTrial = "trial"
)

// Ref is an owner reference of an object.
type Ref struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Controller bool   `json:"controller,omitempty"`
}

// Object is what the watch reads of an object of the cluster.
type Object struct {
	Kind        string            `json:"kind"`
	Namespace   string            `json:"namespace"`
	Name        string            `json:"name"`
	UID         string            `json:"uid"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Owners      []Ref             `json:"owners,omitempty"`
	Created     time.Time         `json:"created,omitzero"`
	// A pod's phase and what its containers ask for: CPU in thousandths
	// of a core, memory in bytes.
	Phase  string `json:"phase,omitempty"`
	CPU    int64  `json:"cpu,omitempty"`
	Memory int64  `json:"memory,omitempty"`
	// A claim's storage asked for, in bytes.
	Storage int64 `json:"storage,omitempty"`
	// A StatefulSet's claim templates, by name.
	ClaimTemplates []string `json:"claim_templates,omitempty"`
}

// running says a pod has not ended.
func (o Object) running() bool {
	return o.Kind == "Pod" && o.Phase != "Succeeded" && o.Phase != "Failed"
}

func (o Object) controller() (Ref, bool) {
	for _, r := range o.Owners {
		if r.Controller {
			return r, true
		}
	}
	return Ref{}, false
}

// Listing is one reading of the cluster: the sandbox's objects of the
// kinds agents make (workloads, pods, services, claims), and the
// installation's own pods with the workloads they belong to.
type Listing struct {
	Sandbox []Object
	Home    []Object
}

// The kinds of owner.
const (
	KindChart   = "chart"   // the deploy made it
	KindSession = "session" // a session, and its task where it has one
	KindRun     = "run"     // a run of a dispatcher's task, in a Job
	KindRunner  = "runner"  // the session runner's own pods
	KindAgent   = "agent"   // a standing agent's pod
	KindPod     = "pod"     // a pod that has gone, of no session known
	KindUser    = "user"    // a person or a tool outside the pods
	KindPlace   = "place"   // made by hand from the owner's machine (made-by/place)
	KindTrial   = "trial"   // a trial taken down, its maker not known (ADR new-trial-orphans-to-maker)
	KindNone    = "none"
)

// Owner is whose an entry is.
type Owner struct {
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"` // the chart's release, the runner's role, the user
	Agent   string `json:"agent,omitempty"`
	Session string `json:"session,omitempty"`
	Task    string `json:"task,omitempty"`
	// Pod is the maker pod's name, and Via a pod of the sandbox the entry
	// was made by, whose own owner this is (a trial's dispatcher).
	Pod string `json:"pod,omitempty"`
	Via string `json:"via,omitempty"`
	// Trial is the trial whose workload made it (its dispatcher's Jobs and
	// claims): the owner is then the trial's maker, alive while the trial
	// is up and its maker alive.
	Trial string `json:"trial,omitempty"`
	// TrialDown says the trial is down: none of its own objects is listed.
	TrialDown bool `json:"trial_down,omitempty"`
	// Ended is when it ended; zero while it is alive.
	Ended time.Time `json:"ended,omitzero"`
	// Why says why there is no owner (KindNone).
	Why string `json:"why,omitempty"`
}

// Alive says the owner has not ended.
func (o Owner) Alive() bool { return o.Kind != KindNone && o.Ended.IsZero() }

// Key is whose it is, as a notice groups by: one per task, session, pod,
// user or none (and by namespace, Group).
func (o Owner) Key() string {
	switch {
	case o.Task != "":
		return "task/" + o.Task
	case o.Session != "":
		return "session/" + o.Session
	case o.Kind == KindPod || o.Kind == KindAgent:
		return o.Kind + "/" + o.Agent + "/" + o.Pod
	case o.Kind == KindNone:
		return "none"
	}
	return o.Kind + "/" + o.Name
}

// Words is the owner for a person.
func (o Owner) Words() string {
	var s string
	switch o.Kind {
	case KindChart:
		s = "the deploy (release " + o.Name + ")"
	case KindSession:
		s = "a session"
		if o.Agent != "" {
			s = "a session of " + o.Agent
		}
		if o.Task != "" {
			s += " for task " + o.Task
		}
		s += " (" + o.Session + ")"
	case KindRun:
		s = "a run of task " + o.Task
		if o.Agent != "" {
			s += " (" + o.Agent + ")"
		}
	case KindRunner:
		s = "the session runner (" + o.Name + ")"
	case KindAgent:
		s = "agent " + o.Agent + "'s pod " + o.Pod
	case KindPod:
		s = "pod " + o.Pod + ", now gone, of no session known"
		if o.Agent != "" {
			s = "pod " + o.Pod + " (account " + o.Agent + "), now gone, of no session known"
		}
	case KindUser:
		s = "user " + o.Name
	case KindPlace:
		// Ended: the place is no longer the installation's, said with when.
		s = "place " + o.Name + " (made by hand there)"
	case KindTrial:
		s = "trial " + o.Name + ", now down, of no session known"
	default:
		s = "nobody known"
		if o.Why != "" {
			s += ": " + o.Why
		}
	}
	if o.Trial != "" && o.Kind != KindTrial {
		s += ", through its trial " + o.Trial
		if o.TrialDown {
			s += ", now down"
		}
	}
	if o.Via != "" {
		s += ", through pod " + o.Via + " of the sandbox"
	}
	return s
}

// Entry is an object that is no other's part (no controller of it is
// listed), with what runs of it and whose it is.
type Entry struct {
	Namespace string    `json:"namespace"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	UID       string    `json:"uid"`
	Created   time.Time `json:"created,omitzero"`
	Owner     Owner     `json:"owner"`
	// What its pods that have not ended ask for, and how many there are;
	// a claim's storage.
	Pods    int   `json:"pods,omitempty"`
	CPU     int64 `json:"cpu,omitempty"`
	Memory  int64 `json:"memory,omitempty"`
	Storage int64 `json:"storage,omitempty"`
	// Keep is why an agent keeps it (sandbox/keep).
	Keep string `json:"keep,omitempty"`
	// Sandbox says it is of the sandbox, not the installation's namespace.
	Sandbox bool `json:"sandbox,omitempty"`
	// Pending says its controller reference names an object not listed:
	// one made after this was listed, or one deleted whose dependents the
	// garbage collector has yet to remove.
	Pending bool `json:"pending,omitempty"`
	// Unowned is since when the watch has seen it with no owner (the first
	// pass that did); zero where it has one, or the watch has not said.
	Unowned time.Time `json:"unowned,omitzero"`
	// Maker is the session it was told to first, as left over, and MakerAt
	// when: told to the owner, it is still there OwnerAfter later.
	Maker   string    `json:"maker,omitempty"`
	MakerAt time.Time `json:"maker_at,omitzero"`
}

// Size is what it holds, for a person.
func (e Entry) Size() string {
	var parts []string
	if e.Pods > 0 {
		p := fmt.Sprintf("%d pod", e.Pods)
		if e.Pods > 1 {
			p += "s"
		}
		parts = append(parts, fmt.Sprintf("%s asking %s CPU and %s", p, Cores(e.CPU), Bytes(e.Memory)))
	}
	if e.Storage > 0 {
		parts = append(parts, "a claim of "+Bytes(e.Storage))
	}
	if len(parts) == 0 {
		return "nothing running"
	}
	return strings.Join(parts, ", ")
}

// Cores is thousandths of a core for a person.
func Cores(m int64) string { return fmt.Sprintf("%.2g", float64(m)/1000) }

// Bytes is a size for a person.
func Bytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	default:
		return fmt.Sprintf("%d MiB", n>>20)
	}
}

// SessionState is what the dispatcher knows of a session: its agent, its
// task (a lifecycle session's), whether the task is finished and when,
// the pod it last said it runs in and when it was last heard from. Whether
// it runs is the listing's to say: a pod of it running.
type SessionState struct {
	Agent        string
	Task         string
	TaskFinished time.Time // zero while open
	PodUID       string
	Seen         time.Time
	// Record says the lifecycle records have the session, and Ended when
	// they ended it (zero while not): a session with no task (a
	// conversation) can be resumed until its record ends.
	Record bool
	Ended  time.Time
}

// PodSeen is a pod a session said it runs in (session.started).
type PodSeen struct {
	Session string    `json:"session"`
	Agent   string    `json:"agent,omitempty"`
	At      time.Time `json:"at"`
}

// resolver says whose each object is, from one listing.
type resolver struct {
	l       Listing
	sandbox map[string]Object // by UID
	home    map[string]Object
	pods    map[string]PodSeen // session.started's pods, by UID
	gone    map[string]time.Time
	now     time.Time
	session func(id string) (SessionState, bool)
	places  map[string]bool // the host places the installation has
	// hostUsers are the usernames of the owner's own credentials, whose
	// made-by/place in the sandbox is taken.
	hostUsers map[string]bool
	resolved  map[string]Owner // sandbox entries' owners, by UID
	// trials are the makers of trials as last found while each was up, by
	// the trial's name (the watch's mark keeps them), and trialOwners the
	// owners found this pass.
	trials      map[string]Owner
	trialOwners map[string]Owner
	busy        map[string]bool // cycles of made-by between sandbox pods
	touched     map[string]bool // the keys of gone read this pass
}

func newResolver(l Listing, pods map[string]PodSeen, gone map[string]time.Time, now time.Time, session func(string) (SessionState, bool), places ...string) *resolver {
	r := &resolver{l: l, sandbox: map[string]Object{}, home: map[string]Object{}, pods: pods, gone: gone, now: now, session: session,
		places: map[string]bool{}, hostUsers: map[string]bool{}, resolved: map[string]Owner{}, busy: map[string]bool{}, touched: map[string]bool{},
		trials: map[string]Owner{}, trialOwners: map[string]Owner{}}
	for _, p := range places {
		if p != "" {
			r.places[p] = true
		}
	}
	for _, o := range l.Sandbox {
		r.sandbox[o.UID] = o
	}
	for _, o := range l.Home {
		r.home[o.UID] = o
	}
	return r
}

// controls are the kinds of controller that make each kind: the only
// controller references followed.
var controls = map[string][]string{
	"Pod":                   {"ReplicaSet", "Job", "StatefulSet", "DaemonSet"},
	"ReplicaSet":            {"Deployment"},
	"Job":                   {"CronJob"},
	"PersistentVolumeClaim": {"StatefulSet"},
}

// top is the object an object is part of, following controllers that are
// listed, at most a few steps. A reference is followed only from an
// object no pod made (its made-by/pod-uid empty or absent: a
// controller's, or made before makers were recorded) to a listed object
// of a kind that makes it, so that an agent cannot put what it made under
// another's workload by naming that workload its controller.
func top(o Object, by map[string]Object) Object {
	for range 5 {
		if o.Labels[LabelPodUID] != "" {
			return o
		}
		ref, ok := o.controller()
		if !ok {
			return o
		}
		up, ok := by[ref.UID]
		if !ok || !slices.Contains(controls[o.Kind], up.Kind) {
			return o
		}
		o = up
	}
	return o
}

// pending says an object no pod made names a controller that is not
// listed.
func pending(o Object, by map[string]Object) bool {
	if o.Labels[LabelPodUID] != "" {
		return false
	}
	ref, ok := o.controller()
	if !ok {
		return false
	}
	_, listed := by[ref.UID]
	return !listed
}

// entries are the listing's entries with their owners: the sandbox's every
// object that is no other's, and the home namespace's workloads that have
// a pod running.
func (r *resolver) entries() []Entry {
	var out []Entry
	idx := map[string]int{}
	add := func(o Object) int {
		if i, ok := idx[o.UID]; ok {
			return i
		}
		out = append(out, Entry{Namespace: o.Namespace, Kind: o.Kind, Name: o.Name, UID: o.UID, Created: o.Created, Storage: o.Storage,
			Keep: o.Annotations[AnnotationKeep]})
		idx[o.UID] = len(out) - 1
		return len(out) - 1
	}
	for _, o := range r.l.Sandbox {
		t := top(o, r.sandbox)
		i := add(t)
		out[i].Sandbox, out[i].Pending = true, pending(t, r.sandbox)
		if o.running() {
			out[i].Pods++
			out[i].CPU += o.CPU
			out[i].Memory += o.Memory
		}
	}
	for i := range out {
		out[i].Owner = r.sandboxOwner(r.sandbox[out[i].UID], 0)
	}
	n := len(out)
	for _, o := range r.l.Home {
		if !o.running() {
			continue
		}
		t := top(o, r.home)
		i := add(t)
		out[i].Pending = pending(t, r.home)
		out[i].Pods++
		out[i].CPU += o.CPU
		out[i].Memory += o.Memory
		if out[i].Owner.Kind == "" {
			out[i].Owner = r.homeOwner(o, t)
		}
	}
	slices.SortStableFunc(out[n:], func(a, b Entry) int { return strings.Compare(a.Kind+"/"+a.Name, b.Kind+"/"+b.Name) })
	slices.SortStableFunc(out[:n], func(a, b Entry) int { return strings.Compare(a.Kind+"/"+a.Name, b.Kind+"/"+b.Name) })
	return out
}

// homeOwner is whose a pod of the installation's namespace is, and so the
// workload it is part of (t): the dispatcher's labels first, then what the
// deploy made.
func (r *resolver) homeOwner(p, t Object) Owner {
	switch {
	case p.Labels[labelLifecycle] == "session" && p.Labels[labelSession] != "":
		return r.sessionOwner(p.Labels[labelSession], p.Labels[labelAgent], p.Name)
	case p.Labels[labelTask] != "":
		o := Owner{Kind: KindRun, Task: p.Labels[labelTask], Agent: p.Labels[labelAgent], Pod: p.Name}
		if !p.running() {
			o.Ended = r.since(p.UID)
		}
		return o
	case p.Labels[labelLifecycle] != "":
		return Owner{Kind: KindRunner, Name: p.Labels[labelLifecycle]}
	case p.Labels[labelAgent] != "":
		// A standing agent's pod: alive while it runs.
		o := Owner{Kind: KindAgent, Agent: p.Labels[labelAgent], Pod: p.Name}
		if !p.running() {
			o.Ended = r.since(p.UID)
		}
		return o
	}
	// A workload the deploy made, or a Job of a CronJob it made.
	cron := r.cronJobOf(t)
	for _, o := range []Object{t, cron} {
		if rel := o.Annotations[AnnotationRelease]; rel != "" {
			return Owner{Kind: KindChart, Name: rel}
		}
	}
	// Made by hand from the owner's machine: the pod, its workload or the
	// Job's CronJob says so, where nothing made it (no owner reference):
	// what a controller made carries what its template says, which the
	// namespace's policy (made-by-place) does not hold to the owner's
	// credentials as it holds the object's own labels.
	for _, o := range []Object{p, t, cron} {
		if place := o.Labels[LabelPlace]; place != "" && len(o.Owners) == 0 {
			return r.placeOwner(place)
		}
	}
	return Owner{Kind: KindNone, Why: "no label of the dispatcher's, no workload the deploy made and no " + LabelPlace}
}

// placeOwner is a host place's, alive while the installation has it; one
// it does not have (any more) ended when the watch first found that.
func (r *resolver) placeOwner(place string) Owner {
	o := Owner{Kind: KindPlace, Name: place}
	if !r.places[place] {
		o.Ended = r.since("place/" + place)
	}
	return o
}

// cronJobOf is the CronJob a Job belongs to, when it is listed.
func (r *resolver) cronJobOf(o Object) Object {
	for _, ref := range o.Owners {
		if ref.Kind == "CronJob" {
			if c, ok := r.home[ref.UID]; ok {
				return c
			}
		}
	}
	return Object{}
}

// sandboxOwner is whose an entry of the sandbox is: its maker pod's, a
// StatefulSet's for a claim made from its template, a user's, or none.
func (r *resolver) sandboxOwner(o Object, depth int) Owner {
	if got, ok := r.resolved[o.UID]; ok {
		return got
	}
	if r.busy[o.UID] || depth > 4 {
		return Owner{Kind: KindNone, Why: "its makers name each other"}
	}
	r.busy[o.UID] = true
	defer delete(r.busy, o.UID)
	got := r.sandboxOwnerOf(o, depth)
	r.resolved[o.UID] = got
	return got
}

func (r *resolver) sandboxOwnerOf(o Object, depth int) Owner {
	if uid := o.Labels[LabelPodUID]; uid != "" {
		return r.podOwner(uid, o, depth)
	}
	user := o.Annotations[AnnotationUser]
	if o.Kind == "PersistentVolumeClaim" {
		for _, s := range r.l.Sandbox {
			if s.Kind != "StatefulSet" {
				continue
			}
			for _, t := range s.ClaimTemplates {
				if rest, ok := strings.CutPrefix(o.Name, t+"-"+s.Name+"-"); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
					return r.sandboxOwner(s, depth+1)
				}
			}
		}
	}
	// Made by hand from the owner's machine: by one of the owner's own
	// credentials (dispatcher.host.users), whatever kind of user it is;
	// the makers' policy writes the label empty for anyone else's.
	if place := o.Labels[LabelPlace]; place != "" && r.hostUsers[user] {
		return r.placeOwner(place)
	}
	switch {
	case user == "":
		return Owner{Kind: KindNone, Why: "no maker on it: made before the sandbox recorded makers, or where its policies were not in force"}
	case strings.HasPrefix(user, "system:"):
		// An account's token that is no pod's, or the cluster's own
		// controllers for an object no longer there.
		return Owner{Kind: KindNone, Why: "made by " + user + ", which is no pod's"}
	}
	return Owner{Kind: KindUser, Name: user}
}

// podOwner is whose the pod with this UID is, which made o.
func (r *resolver) podOwner(uid string, o Object, depth int) Owner {
	if p, ok := r.home[uid]; ok {
		return r.homeOwner(p, top(p, r.home))
	}
	if p, ok := r.sandbox[uid]; ok {
		if t := o.Labels[labelTrial]; t != "" && p.Labels[labelTrial] == t && r.bySandboxAccount(o) {
			// A trial's workload made it (its dispatcher's Job or claim).
			got := r.trialOwner(t, depth)
			got.Via = p.Name
			return got
		}
		got := r.sandboxOwner(top(p, r.sandbox), depth+1)
		if got.Via == "" {
			got.Via = p.Name
		}
		return got
	}
	pod := o.Annotations[AnnotationPod]
	if seen, ok := r.pods[uid]; ok {
		return r.sessionOwner(seen.Session, seen.Agent, pod)
	}
	if t := o.Labels[labelTrial]; t != "" && r.bySandboxAccount(o) {
		// A pod of the sandbox that has gone (a trial's dispatcher
		// replaced in a rollout) made it for its trial: the trial's,
		// while the trial is up, not the gone pod's.
		got := r.trialOwner(t, depth)
		got.Via = pod
		return got
	}
	return Owner{Kind: KindPod, Pod: pod, Agent: o.Labels[LabelAccount], Ended: r.since(uid)}
}

// bySandboxAccount says the API server wrote that an account of the
// sandbox's own namespace made o: a pod of the sandbox (a trial's
// dispatcher runs as trial-dispatcher there), not an agent's pod of the
// installation, nor a person.
func (r *resolver) bySandboxAccount(o Object) bool {
	return o.Namespace != "" && strings.HasPrefix(o.Annotations[AnnotationUser], "system:serviceaccount:"+o.Namespace+":")
}

// trialOwner is whose what a trial's workload made is: the trial's maker,
// the owner of the trial's own objects (what scripts/trial.sh made from an
// agent's pod or a person's machine, labelled trial=NAME, part of no other
// object listed, made by no account of the sandbox); the first alive of
// them, else the one that ended last (one of no maker known, or of a pod
// gone that no session recorded, is passed). With none of them listed
// the trial is down: the owner is its maker as last found, ended when the watch
// first found the trial down (or when the maker ended, if before), else
// the trial itself, of no session known.
func (r *resolver) trialOwner(t string, depth int) Owner {
	if got, ok := r.trialOwners[t]; ok {
		return got
	}
	var anchors []Object
	for _, o := range r.l.Sandbox {
		if o.Labels[labelTrial] != t || r.bySandboxAccount(o) || top(o, r.sandbox).UID != o.UID {
			continue
		}
		anchors = append(anchors, o)
	}
	slices.SortFunc(anchors, func(a, b Object) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.Kind+"/"+a.Name, b.Kind+"/"+b.Name)
	})
	var got Owner
	found := false
	for _, a := range anchors {
		o := r.sandboxOwner(a, depth+1)
		if o.Kind == KindNone || o.Kind == KindPod || o.Trial != "" {
			// Not a maker to stand for the trial: none known, or a pod
			// gone that no session recorded (an agent's pod may label
			// what it makes with any trial's name).
			continue
		}
		if !found || (o.Alive() && !got.Alive()) || (!o.Alive() && !got.Alive() && o.Ended.After(got.Ended)) {
			got, found = o, true
		}
	}
	switch {
	case found:
		got.Via, got.Trial = "", t
		r.trials[t] = Owner{Kind: got.Kind, Name: got.Name, Agent: got.Agent, Session: got.Session, Task: got.Task, Pod: got.Pod, Trial: t}
	default:
		down := r.since("trial/" + t)
		got = Owner{Kind: KindTrial, Name: t, Trial: t, Ended: down}
		if m, ok := r.trials[t]; ok {
			got = m
			if m.Kind == KindSession {
				got = r.sessionOwner(m.Session, m.Agent, m.Pod)
				got.Trial = t
			}
			if got.Ended.IsZero() || down.Before(got.Ended) {
				got.Ended = down
			}
		}
		got.TrialDown = true
	}
	r.trialOwners[t] = got
	return got
}

// sessionOwner is a session's, alive while its task is open or it runs.
func (r *resolver) sessionOwner(id, agent, pod string) Owner {
	o := Owner{Kind: KindSession, Session: id, Agent: agent, Pod: pod}
	st, ok := r.session(id)
	if !ok {
		// A session the dispatcher has no record of: as alive as its pod.
		if _, running := r.runningPodOf(id); !running {
			o.Ended = r.since("session/" + id)
		}
		return o
	}
	if st.Agent != "" {
		o.Agent = st.Agent
	}
	o.Task = st.Task
	_, running := r.runningPodOf(id)
	if p, ok := r.home[st.PodUID]; ok && p.running() {
		running = true
	}
	if running || (st.Task != "" && st.TaskFinished.IsZero()) {
		return o
	}
	if st.Task == "" && st.Record && st.Ended.IsZero() {
		// A conversation with no task, its pod gone: it is resumed by the
		// next message, and so alive until its record ends.
		return o
	}
	o.Ended = st.TaskFinished
	for _, t := range []time.Time{st.Seen, st.Ended} {
		if t.After(o.Ended) {
			o.Ended = t
		}
	}
	if o.Ended.IsZero() {
		o.Ended = r.since("session/" + id)
	}
	return o
}

// runningPodOf says a pod of the session runs in the home namespace.
func (r *resolver) runningPodOf(session string) (Object, bool) {
	for _, p := range r.l.Home {
		if p.running() && p.Labels[labelSession] == session {
			return p, true
		}
	}
	return Object{}, false
}

// since is when the watch first found something gone (a pod, a session),
// now if it has only just.
func (r *resolver) since(key string) time.Time {
	r.touched[key] = true
	if t, ok := r.gone[key]; ok {
		return t
	}
	r.gone[key] = r.now
	return r.now
}

// NoneGrace is how long an entry is seen with no owner before it is told,
// where the watch is not given another (dispatcher.sandbox.unownedAfter).
// A probe a person runs for a few minutes is gone before it; and a pass
// lists one kind after another, dependents before their owners, so what
// is made in the moment between is its own entry with no owner for a
// pass, and is not told for that.
const NoneGrace = 30 * time.Minute

// Orphan says an entry is told: no owner, seen so for at least grace (from
// Unowned, else from when it was made; at once where neither is known)
// and naming no controller that is not listed (one whose owner was deleted
// as the pass listed is the garbage collector's to remove, and one whose
// owner was made then is that owner's at the next pass); or its owner
// ended at least after ago.
func Orphan(e Entry, now time.Time, after, grace time.Duration) bool {
	if e.Owner.Kind == KindNone {
		since := e.Unowned
		if since.IsZero() {
			since = e.Created
		}
		return !e.Pending && (since.IsZero() || now.Sub(since) >= grace)
	}
	return !e.Owner.Ended.IsZero() && now.Sub(e.Owner.Ended) >= after
}
