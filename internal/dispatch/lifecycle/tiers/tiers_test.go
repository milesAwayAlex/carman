package tiers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// store is the records in memory: a change and its event together.
type store struct {
	mu       sync.Mutex
	sessions map[string]Session
	events   []string // KIND session
	details  []map[string]any
	notes    []string // KIND session object
	// afterList runs once after Sessions lists, as if between a tick's
	// read and its step.
	afterList func()
	// lists counts the calls of Sessions.
	lists int
}

func newStore(ss ...Session) *store {
	st := &store{sessions: map[string]Session{}}
	for _, s := range ss {
		st.sessions[s.ID] = s
	}
	return st
}

func clone(s Session) Session {
	if s.Tiering != nil {
		t := *s.Tiering
		s.Tiering = &t
	}
	if s.Cold != nil {
		c := *s.Cold
		s.Cold = &c
	}
	if s.Archive != nil {
		c := *s.Archive
		s.Archive = &c
	}
	return s
}

func (st *store) Sessions(_ context.Context, tier string) ([]Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lists++
	var out []Session
	for _, s := range st.sessions {
		if tier == "" || s.Tier == tier {
			out = append(out, clone(s))
		}
	}
	slices.SortFunc(out, func(a, b Session) int { return strings.Compare(a.ID, b.ID) })
	if f := st.afterList; f != nil && len(out) > 0 {
		st.afterList = nil
		st.mu.Unlock()
		f()
		st.mu.Lock()
	}
	return out, nil
}

func (st *store) Note(_ context.Context, id, kind string, detail any) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	d, _ := detail.(map[string]any)
	obj := fmt.Sprint(d["volume"], d["job"])
	st.notes = append(st.notes, kind+" "+id+" "+obj)
	return nil
}

func (st *store) Session(_ context.Context, id string) (Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	if !ok {
		return Session{}, fmt.Errorf("no session %s", id)
	}
	return clone(s), nil
}

func (st *store) Change(_ context.Context, id, kind string, detail any, change func(*Session) error) (Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	if !ok {
		return Session{}, fmt.Errorf("no session %s", id)
	}
	s = clone(s)
	if err := change(&s); err != nil {
		return Session{}, err
	}
	st.sessions[id] = s
	st.events = append(st.events, kind+" "+id)
	d, _ := detail.(map[string]any)
	st.details = append(st.details, d)
	return clone(s), nil
}

func (st *store) set(id string, f func(*Session)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.sessions[id]
	f(&s)
	st.sessions[id] = s
}

func (st *store) get(t *testing.T, id string) Session {
	t.Helper()
	s, err := st.Session(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (st *store) kinds() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []string
	for _, e := range st.events {
		out = append(out, strings.Fields(e)[0])
	}
	return out
}

func (st *store) detail(kind string) map[string]any {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := len(st.events) - 1; i >= 0; i-- {
		if strings.Fields(st.events[i])[0] == kind {
			return st.details[i]
		}
	}
	return nil
}

// fakeRunner is life-runner's side, in memory.
type fakeRunner struct {
	mu          sync.Mutex
	jobs        map[string]Job
	made        []string // job names, in the order made
	results     map[string]JobResult
	volumes     map[string]bool
	deleted     []string
	jobsDeleted []string
	pods        map[string]string // volume: pod
	wakes       []string          // session kind input
	keys        []string          // the key of each wake
	wakeState   map[string]string // key: the dispatcher's state of its task
	wakeErr     error
	runErr      error
	deleteErr   error
	volumeErr   error // NewVolume's
	nextVol     int
	onResult    func(name string) // called when a result is read
	objects     []Object
	refuse      map[string]bool // names DeleteVolume and DeleteJob refuse
}

func newFakeRunner(volumes ...string) *fakeRunner {
	r := &fakeRunner{jobs: map[string]Job{}, results: map[string]JobResult{}, volumes: map[string]bool{}, pods: map[string]string{}}
	for _, v := range volumes {
		r.volumes[v] = true
	}
	return r
}

func (r *fakeRunner) Wake(_ context.Context, session, kind, input, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wakes = append(r.wakes, session+" "+kind+" "+input)
	r.keys = append(r.keys, key)
	if r.wakeErr == nil {
		if r.wakeState == nil {
			r.wakeState = map[string]string{}
		}
		if r.wakeState[key] == "" {
			r.wakeState[key] = "pending"
		}
	}
	return r.wakeErr
}

func (r *fakeRunner) WakeState(_ context.Context, session, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wakeState[key], nil
}

func (r *fakeRunner) setWake(key, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wakeState == nil {
		r.wakeState = map[string]string{}
	}
	r.wakeState[key] = state
}

func (r *fakeRunner) lastKey(t *testing.T) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.keys) == 0 {
		t.Fatal("no wake to compact")
	}
	return r.keys[len(r.keys)-1]
}

func (r *fakeRunner) RunOnVolume(_ context.Context, j Job) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runErr != nil {
		return r.runErr
	}
	if _, ok := r.jobs[j.Name]; !ok {
		r.jobs[j.Name] = j
		r.made = append(r.made, j.Name)
		r.results[j.Name] = JobResult{Exists: true}
	}
	return nil
}

func (r *fakeRunner) VolumeJobResult(_ context.Context, name string) (JobResult, error) {
	r.mu.Lock()
	res := r.results[name]
	f := r.onResult
	r.mu.Unlock()
	if f != nil {
		f(name)
		r.mu.Lock()
		res = r.results[name]
		r.mu.Unlock()
	}
	return res, nil
}

func (r *fakeRunner) NewVolume(_ context.Context, session string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.volumeErr != nil {
		return "", r.volumeErr
	}
	r.nextVol++
	v := fmt.Sprintf("session-%s-%d", session, r.nextVol)
	r.volumes[v] = true
	return v, nil
}

func (r *fakeRunner) NewScratch(_ context.Context, session, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !strings.HasPrefix(name, "session-"+session+"-") {
		return fmt.Errorf("scratch %s is not session %s's", name, session)
	}
	r.volumes[name] = true
	return nil
}

func (r *fakeRunner) DeleteVolume(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleteErr != nil {
		return r.deleteErr
	}
	if r.refuse[name] {
		return fmt.Errorf("%w: volume %s is labelled lifecycle=\"\"", ErrRefused, name)
	}
	delete(r.volumes, name)
	r.deleted = append(r.deleted, name)
	return nil
}

func (r *fakeRunner) PodOnVolume(_ context.Context, volume string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pods[volume], nil
}

// last is the name of the latest Job made whose name begins so.
func (r *fakeRunner) last(t *testing.T, prefix string) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.lastLocked(prefix)
	if n == "" {
		t.Fatalf("no job %s*; made: %v", prefix, r.made)
	}
	return n
}

func (r *fakeRunner) lastLocked(prefix string) string {
	for i := len(r.made) - 1; i >= 0; i-- {
		if strings.HasPrefix(r.made[i], prefix) {
			return r.made[i]
		}
	}
	return ""
}

func (r *fakeRunner) Objects(context.Context) ([]Object, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.objects), nil
}

func (r *fakeRunner) DeleteJob(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse[name] {
		return fmt.Errorf("%w: job %s", ErrRefused, name)
	}
	r.jobsDeleted = append(r.jobsDeleted, name)
	delete(r.jobs, name)
	delete(r.results, name)
	return nil
}

func (r *fakeRunner) finish(name string, code int, last string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results[name] = JobResult{Exists: true, Done: true, Code: code, Last: last}
}

func (r *fakeRunner) job(t *testing.T, name string) Job {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[name]
	if !ok {
		t.Fatalf("no job %s; made: %v", name, r.made)
	}
	return j
}

var t0 = time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func setup(ss ...Session) (*Reconciler, *store, *fakeRunner, *clock) {
	st := newStore(ss...)
	var vols []string
	for _, s := range ss {
		if s.Volume != "" {
			vols = append(vols, s.Volume)
		}
	}
	rn := newFakeRunner(vols...)
	c := &clock{t: t0}
	p := Defaults()
	p.Repository = "s3:https://store.example/bucket"
	p.Poll = time.Millisecond
	return &Reconciler{Store: st, Runner: rn, Params: p, Now: c.now}, st, rn, c
}

const sid = "11111111-2222-4333-8444-555555555555"

func hot(f ...func(*Session)) Session {
	s := Session{ID: sid, Agent: "platform", Task: "t1", Tier: TierHot, Activity: NoHarness, Volume: "session-" + sid,
		LastRequest: t0.Add(-10 * time.Minute), PromptTokens: 50_000, LastWake: t0.Add(-20 * time.Minute),
		Created: t0.Add(-time.Hour), TaskState: "open"}
	for _, g := range f {
		g(&s)
	}
	return s
}

func finished(s *Session) {
	s.TaskState, s.TaskFinished, s.TaskEnded = "done", true, t0.Add(-5*time.Minute)
}

func tick(t *testing.T, r *Reconciler) {
	t.Helper()
	if err := r.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
}

func saidJSON(copy, snap string, extra string) string {
	return fmt.Sprintf(`restic said things
{"copy":%q,"snapshot":%q,"files":12,"bytes":4096%s}`, copy, snap, extra)
}

func TestDue(t *testing.T) {
	p := Defaults()
	p.Repository = "r"
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	cases := []struct {
		name string
		s    Session
		now  time.Time
		want string
	}{
		{"hot, early", hot(), at(0), OpNone},
		{"large prompt, open task, at last request plus 50 minutes: compact", hot(func(s *Session) { s.PromptTokens = 200_000 }), at(40 * time.Minute), OpCompact},
		{"a little before the point", hot(func(s *Session) { s.PromptTokens = 300_000 }), at(39 * time.Minute), OpNone},
		{"small prompt", hot(func(s *Session) { s.PromptTokens = 199_999 }), at(45 * time.Minute), OpNone},
		{"finished task: no compaction", hot(finished, func(s *Session) { s.PromptTokens = 300_000 }), at(45 * time.Minute), OpNone},
		{"past the lapse: no compaction, and not cold while the task is open", hot(func(s *Session) { s.PromptTokens = 300_000 }), at(56 * time.Minute), OpNone},
		{"compacted already since the last wake", hot(func(s *Session) {
			s.PromptTokens = 300_000
			s.Tiering = &Tiering{CompactedFor: t0.Add(-10 * time.Minute)}
		}), at(45 * time.Minute), OpNone},
		{"compacted before the last wake: again", hot(func(s *Session) {
			s.PromptTokens = 300_000
			s.Tiering = &Tiering{CompactedFor: t0.Add(-30 * time.Minute)}
			s.LastWake = t0.Add(-25 * time.Minute)
		}), at(45 * time.Minute), OpCompact},
		{"finished, binding lapsed: cold", hot(finished), at(55 * time.Minute), OpCopy},
		{"ended, its task gone on in another session: cold once lapsed", hot(func(s *Session) { s.Ended = true }), at(55 * time.Minute), OpCopy},
		{"ended: no compaction", hot(func(s *Session) { s.Ended, s.PromptTokens = true, 300_000 }), at(45 * time.Minute), OpNone},
		{"finished, binding not yet lapsed", hot(finished), at(54 * time.Minute), OpNone},
		{"open, nothing woke it for 24 h: cold", hot(), at(24*time.Hour - 10*time.Minute), OpCopy},
		{"open, a little less than 24 h", hot(), at(24*time.Hour - 11*time.Minute), OpNone},
		{"open, woken 23 h ago", hot(), at(23 * time.Hour), OpNone},
		{"a harness runs", hot(finished, func(s *Session) { s.Activity = "idle" }), at(2 * time.Hour), OpNone},
		{"in flight", hot(finished, func(s *Session) { s.Tiering = &Tiering{Op: OpCopy} }), at(2 * time.Hour), OpNone},
		{"failed lately: backoff", hot(finished, func(s *Session) { s.Tiering = &Tiering{Tries: 2, Started: t0.Add(time.Hour)} }), at(time.Hour + 29*time.Minute), OpNone},
		{"failed, backoff over", hot(finished, func(s *Session) { s.Tiering = &Tiering{Tries: 2, Started: t0.Add(time.Hour)} }), at(time.Hour + 30*time.Minute), OpCopy},
		{"cold, finished 14 days ago: archive", hot(finished, func(s *Session) { s.Tier, s.Cold = TierCold, &Copy{Snapshot: "abc"} }), at(14*24*time.Hour - 5*time.Minute), OpArchive},
		{"cold, finished 13 days ago", hot(finished, func(s *Session) { s.Tier, s.Cold = TierCold, &Copy{Snapshot: "abc"} }), at(13 * 24 * time.Hour), OpNone},
		{"cold, task open", hot(func(s *Session) { s.Tier, s.Cold = TierCold, &Copy{Snapshot: "abc"} }), at(30 * 24 * time.Hour), OpNone},
		{"pod", hot(finished, func(s *Session) { s.Tier = TierPod }), at(30 * time.Hour), OpNone},
		{"held", hot(finished, func(s *Session) { s.Tier = TierHeld }), at(30 * time.Hour), OpNone},
	}
	for _, c := range cases {
		if got := Due(c.s, c.now, p); got != c.want {
			t.Errorf("%s: due %q, want %q", c.name, got, c.want)
		}
	}
}

// R6 (ADR 0118): an owner's conversation is not compacted by the
// platform before its cache lapses, and goes cold after
// sessions.attended.coldAfter with nothing waking it, not coldAfter.
func TestR6_AConversationsOwnAges(t *testing.T) {
	p := Defaults()
	p.Repository = "r"
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	conv := func(s *Session) { s.Conversation = true }
	for _, c := range []struct {
		name string
		s    Session
		now  time.Time
		want string
	}{
		{"large prompt at the compaction point: not compacted", hot(conv, func(s *Session) { s.PromptTokens = 300_000 }), at(40 * time.Minute), OpNone},
		{"nothing woke it for 24 h: still hot", hot(conv), at(24 * time.Hour), OpNone},
		{"a little less than 7 days", hot(conv), at(7*24*time.Hour - 11*time.Minute), OpNone},
		{"nothing woke it for 7 days: cold", hot(conv), at(7*24*time.Hour - 10*time.Minute), OpCopy},
		{"closed by him: cold once lapsed", hot(conv, finished), at(55 * time.Minute), OpCopy},
	} {
		if got := Due(c.s, c.now, p); got != c.want {
			t.Errorf("%s: due %q, want %q", c.name, got, c.want)
		}
	}
	q, err := FromEnv(func(n string) string {
		if n == "DISPATCHER_ATTENDED_COLD_AFTER" {
			return "72h"
		}
		return ""
	})
	if err != nil || q.AttendedColdAfter != 72*time.Hour {
		t.Errorf("from the chart: %v, %v", q.AttendedColdAfter, err)
	}
	q.AttendedColdAfter = 0
	if err := q.Check(); err == nil {
		t.Error("no attended coldAfter is taken")
	}
}

// With no store, nothing goes cold or is archived; compaction still runs.
func TestDueWithoutAStore(t *testing.T) {
	p := Defaults()
	if got := Due(hot(finished), t0.Add(30*time.Hour), p); got != OpNone {
		t.Errorf("cold with no store: %q", got)
	}
	if got := Due(hot(finished, func(s *Session) { s.Tier, s.Cold = TierCold, &Copy{Snapshot: "a"} }), t0.Add(30*24*time.Hour), p); got != OpNone {
		t.Errorf("archived with no store: %q", got)
	}
	if got := Due(hot(func(s *Session) { s.PromptTokens = 300_000 }), t0.Add(45*time.Minute), p); got != OpCompact {
		t.Errorf("no compaction with no store: %q", got)
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{"DISPATCHER_SESSION_COMPACT_AFTER": "40m", "DISPATCHER_SESSION_COMPACT_AT": "150000",
		"DISPATCHER_SESSION_COLD_AFTER": "12h", "DISPATCHER_SESSION_ARCHIVE_AFTER": "720h", "DISPATCHER_SESSION_REPOSITORY": "s3:x"}
	p, err := FromEnv(func(k string) string { return env[k] })
	if err != nil || p.CompactAfter != 40*time.Minute || p.CompactAt != 150_000 || p.ColdAfter != 12*time.Hour ||
		p.ArchiveAfter != 720*time.Hour || p.BindingLapse != 65*time.Minute || p.Repository != "s3:x" || p.CompactInput != "/compact" {
		t.Fatalf("%+v %v", p, err)
	}
	env["DISPATCHER_SESSION_COMPACT_AFTER"] = "70m"
	if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Error("a compaction point past the lapse is taken")
	}
	env["DISPATCHER_SESSION_COMPACT_AFTER"] = "soon"
	if _, err := FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Error("a word for a duration is taken")
	}
}

func TestParamsCheck(t *testing.T) {
	if err := Defaults().Check(); err != nil {
		t.Fatal(err)
	}
	p := Defaults()
	p.CompactAfter = 70 * time.Minute
	if p.Check() == nil {
		t.Error("a compaction point after the binding lapses is taken")
	}
	p = Defaults()
	p.ColdAfter = 0
	if p.Check() == nil {
		t.Error("no cold age is taken")
	}
}

// R6: cold, the volume copied, the copy recorded, the volume deleted.
func TestR6_ColdCopiesThenDeletes(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	j := rn.job(t, name)
	if !j.ReadOnly || j.Volume != "session-"+sid || strings.Join(j.Command, " ") != "session-tier copy "+sid+" "+name+" /session" {
		t.Fatalf("the copy's job: %+v", j)
	}
	if s := st.get(t, sid); s.Tier != TierHot || s.Tiering == nil || s.Tiering.Op != OpCopy || s.Tiering.Ref != name {
		t.Fatalf("in flight: %+v %+v", s, s.Tiering)
	}
	tick(t, r) // not done yet: nothing changes
	if got := st.kinds(); !slices.Equal(got, []string{KindCopying}) {
		t.Fatalf("events while copying: %v", got)
	}
	rn.finish(name, 0, saidJSON(name, "5e5e", `,"forgot":"c0c0"`))
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Volume != "" || s.Tiering != nil || s.Cold == nil || s.Cold.Snapshot != "5e5e" || s.Cold.Repository != "s3:https://store.example/bucket" || s.Cold.Bytes != 4096 {
		t.Fatalf("cold: %+v cold %+v tiering %+v", s, s.Cold, s.Tiering)
	}
	if d := st.detail(KindCold); d["forgot"] != "c0c0" {
		t.Fatalf("the cold event does not say what the copy replaced: %v", d)
	}
	if !slices.Equal(rn.deleted, []string{"session-" + sid}) {
		t.Fatalf("deleted %v", rn.deleted)
	}
	if got := st.kinds(); !slices.Equal(got, []string{KindCopying, KindCold, KindVolumeDeleted}) {
		t.Fatalf("events: %v", got)
	}
}

// A volume a pod has is neither copied nor deleted.
func TestColdWaitsForAPod(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	rn.pods["session-"+sid] = "something-0"
	c.add(56 * time.Minute)
	tick(t, r)
	if len(rn.made) != 0 || len(st.kinds()) != 0 {
		t.Fatalf("copied a volume a pod has: %v %v", rn.made, st.kinds())
	}
	delete(rn.pods, "session-"+sid)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	rn.pods["session-"+sid] = "late-0"
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Tiering == nil || s.Tiering.Op != OpDelete || len(rn.deleted) != 0 {
		t.Fatalf("deleted a volume a pod has: %+v %+v %v", s, s.Tiering, rn.deleted)
	}
	delete(rn.pods, "session-"+sid)
	tick(t, r)
	if s := st.get(t, sid); s.Tiering != nil || len(rn.deleted) != 1 {
		t.Fatalf("the volume was not deleted once free: %+v %v", s.Tiering, rn.deleted)
	}
}

// A copy that fails is kept on record, tried again after a backoff under a
// new name, and the volume is kept meanwhile.
func TestColdFailureBacksOff(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	rn.finish(rn.last(t, "copy-"), 1, "session-tier: the copy abc does not hold what /session holds")
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierHot || s.Volume == "" || s.Tiering == nil || s.Tiering.Op != OpNone || s.Tiering.Tries != 1 || !strings.Contains(s.Tiering.LastError, "does not hold") {
		t.Fatalf("after a failure: %+v %+v", s, s.Tiering)
	}
	c.add(14 * time.Minute)
	tick(t, r)
	if len(rn.made) != 1 {
		t.Fatalf("tried again before the backoff: %v", rn.made)
	}
	c.add(time.Minute)
	tick(t, r)
	if len(rn.made) != 2 || rn.made[0] == rn.made[1] || len(rn.deleted) != 0 {
		t.Fatalf("made %v deleted %v", rn.made, rn.deleted)
	}
	// Code 0 and no result line is a failure too.
	rn.finish(rn.last(t, "copy-"), 0, "no line")
	tick(t, r)
	if s := st.get(t, sid); s.Tiering.Tries != 2 || s.Tier != TierHot || !strings.Contains(s.Tiering.LastError, "not its result") {
		t.Fatalf("a copy with no result line: %+v", s.Tiering)
	}
	if got := st.kinds(); !slices.Equal(got, []string{KindCopying, KindColdFailed, KindCopying, KindColdFailed}) {
		t.Fatalf("events: %v", got)
	}
}

// A session woken while its copy is made keeps its volume: the copy is
// abandoned and nothing is deleted.
func TestWakeAbandonsACopy(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || vol != "session-"+sid {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	st.set(sid, func(s *Session) { s.Tier = TierPod })
	rn.finish(rn.last(t, "copy-"), 0, saidJSON(rn.last(t, "copy-"), "5e5e", ""))
	tick(t, r)
	st.set(sid, func(s *Session) { s.Tier = TierHot }) // back from its turn
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierHot || s.Volume != "session-"+sid || s.Cold != nil || len(rn.deleted) != 0 {
		t.Fatalf("after a wake during a copy: %+v %v", s, rn.deleted)
	}
	if got := st.kinds(); !slices.Equal(got, []string{KindCopying, KindColdAbandoned}) {
		t.Fatalf("events: %v", got)
	}
	// Ensure gave the volume lately: the next copy waits for the fakeRunner's pod.
	if len(rn.made) != 1 {
		t.Fatalf("copied again right after a wake: %v", rn.made)
	}
}

// R6: a cold session woken comes back on a new volume, restored from its copy.
func TestR6_WakeRestoresACold(t *testing.T) {
	r, st, rn, _ := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	rn.onResult = func(name string) {
		if strings.HasPrefix(name, "restore-") {
			rn.finish(name, 0, saidJSON("x", "5e5e", ""))
		}
	}
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || vol != "session-"+sid+"-1" {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	j := rn.job(t, rn.last(t, "restore-"))
	if j.ReadOnly || j.Volume != vol || strings.Join(j.Command, " ") != "session-tier restore "+sid+" 5e5e /session" {
		t.Fatalf("the restore's job: %+v", j)
	}
	s := st.get(t, sid)
	if s.Tier != TierHot || s.Volume != vol || s.Tiering != nil || s.Cold == nil {
		t.Fatalf("restored: %+v %+v", s, s.Tiering)
	}
	if got := st.kinds(); !slices.Equal(got, []string{KindRestoring, KindRestored}) {
		t.Fatalf("events: %v", got)
	}
}

// Woken after its copy was kept and before its volume went: that volume.
func TestWakeBeforeTheVolumeWent(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	rn.mu.Lock()
	rn.runErr = nil
	rn.mu.Unlock()
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	rn.pods["session-"+sid] = "leaving-0" // the delete waits
	tick(t, r)
	delete(rn.pods, "session-"+sid)
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || vol != "session-"+sid {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierHot || s.Volume != vol || len(rn.deleted) != 0 || len(rn.made) != 1 {
		t.Fatalf("after a wake on the volume not yet deleted: %+v deleted %v made %v", s, rn.deleted, rn.made)
	}
}

// A restore that fails deletes its volume, says why, and a wake tries again.
func TestRestoreFailure(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	rn.onResult = func(name string) { rn.finish(name, 1, "session-tier: restic did not restore 5e5e") }
	if _, err := r.Ensure(context.Background(), sid); err == nil || !strings.Contains(err.Error(), "did not restore") {
		t.Fatalf("a failed restore: %v", err)
	}
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Tiering == nil || s.Tiering.Op != OpNone || !slices.Equal(rn.deleted, []string{"session-" + sid + "-1"}) {
		t.Fatalf("after a failed restore: %+v %+v %v", s, s.Tiering, rn.deleted)
	}
	rn.onResult = func(name string) { rn.finish(name, 0, saidJSON("x", "5e5e", "")) }
	// Not tried again at every wake (each try makes a volume): after the backoff.
	if _, err := r.Ensure(context.Background(), sid); err == nil || !strings.Contains(err.Error(), "tried again from") || len(rn.made) != 1 {
		t.Fatalf("a wake right after a failed restore: %v, made %v", err, rn.made)
	}
	c.add(15 * time.Minute)
	if vol, err := r.Ensure(context.Background(), sid); err != nil || vol != "session-"+sid+"-2" {
		t.Fatalf("a wake after a failed restore: %q %v", vol, err)
	}
}

// Ensure that gives up waiting leaves the restore to Run.
func TestR6_RestoreFinishedByTick(t *testing.T) {
	r, st, rn, _ := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.Ensure(ctx, sid); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ensure with nothing finishing: %v", err)
	}
	// The dispatcher restarted: a new reconciler, the Job gone from the cluster.
	r2 := &Reconciler{Store: st, Runner: rn, Params: r.Params, Now: r.Now}
	rn.mu.Lock()
	restore := rn.lastLocked("restore-")
	delete(rn.results, restore)
	delete(rn.jobs, restore)
	rn.mu.Unlock()
	tick(t, r2)
	if len(rn.made) != 2 {
		t.Fatalf("a restore whose Job is gone is not made again: %v", rn.made)
	}
	rn.finish(restore, 0, saidJSON("x", "5e5e", ""))
	tick(t, r2)
	if s := st.get(t, sid); s.Tier != TierHot || s.Volume != "session-"+sid+"-1" {
		t.Fatalf("not restored by Run: %+v", s)
	}
}

// A copy whose Job went while the dispatcher was down is made again under
// its name (session-tier finds what it kept).
func TestR6_CopyJobLostIsMadeAgain(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.mu.Lock()
	delete(rn.jobs, name)
	delete(rn.results, name)
	rn.mu.Unlock()
	r2 := &Reconciler{Store: st, Runner: rn, Params: r.Params, Now: r.Now}
	tick(t, r2)
	if !slices.Equal(rn.made, []string{name, name}) {
		t.Fatalf("made %v", rn.made)
	}
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r2)
	if s := st.get(t, sid); s.Tier != TierCold {
		t.Fatalf("not cold: %+v", s)
	}
}

// Archive: 14 days after the task finished, from the store alone.
func TestArchive(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
		s.Record = map[string]any{"id": sid, "task": "t1"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	// Three Jobs on a scratch volume of the archive's own, one after the
	// other; the reduce, which reads the session's repositories, from the
	// bare template with nothing of the store's (review M1).
	fetch := rn.job(t, rn.last(t, "archive-"))
	name := strings.TrimSuffix(fetch.Name, "-fetch")
	scratch := fmt.Sprintf("session-%s-scratch-%d", sid, c.now().Unix())
	if fetch.WorkAgent != "" || fetch.Name == name || fetch.Bare || fetch.Scratch != scratch || !rn.volumes[scratch] || fetch.Volume != "" ||
		strings.Join(fetch.Command, " ") != "session-tier archive-fetch "+sid+" 5e5e "+name {
		t.Fatalf("the archive's fetch: %+v", fetch)
	}
	tick(t, r)
	if rn.last(t, "archive-") != fetch.Name {
		t.Fatalf("a step made before the fetch ended: %v", rn.made)
	}
	rn.finish(fetch.Name, 0, "fetched")
	tick(t, r)
	reduce := rn.job(t, rn.last(t, "archive-"))
	if reduce.WorkAgent != "platform" || reduce.Name != name+"-reduce" || !reduce.Bare || reduce.Scratch != scratch || len(reduce.Env) != 0 || reduce.Volume != "" ||
		strings.Join(reduce.Command, " ") != "session-tier archive-reduce" {
		t.Fatalf("the archive's reduce: %+v", reduce)
	}
	rn.finish(reduce.Name, 0, "work(commits)")
	tick(t, r)
	j := rn.job(t, rn.last(t, "archive-"))
	if j.WorkAgent != "" || j.Name != name || j.Bare || j.Scratch != scratch || strings.Join(j.Command, " ") != "session-tier archive "+sid+" 5e5e "+name ||
		!strings.Contains(j.Env["SESSION_RECORD"], `"task":"t1"`) {
		t.Fatalf("the archive's keep: %+v", j)
	}
	rn.finish(name, 0, saidJSON(name, "a4a4", `,"forgot":"5e5e","kept":"work(commits)"`))
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierArchive || s.Cold != nil || s.Archive == nil || s.Archive.Snapshot != "a4a4" || s.Archive.Kept != "work(commits)" || s.Tiering != nil {
		t.Fatalf("archived: %+v %+v", s, s.Archive)
	}
	if d := st.detail(KindArchived); d["forgot"] != "5e5e" {
		t.Fatalf("the archived event: %v", d)
	}
	if rn.volumes[scratch] {
		t.Fatalf("the scratch volume was left: deleted %v", rn.deleted)
	}
	// Woken from the archive: restored from it.
	rn.onResult = func(n string) { rn.finish(n, 0, saidJSON("x", "a4a4", "")) }
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || strings.Join(rn.job(t, rn.last(t, "restore-")).Command, " ") != "session-tier restore "+sid+" a4a4 /session" {
		t.Fatalf("woken from the archive: %q %v", vol, err)
	}
}

// A wake while the archive is made waits for it, and restores from it.
func TestWakeDuringArchive(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	name := strings.TrimSuffix(rn.last(t, "archive-"), "-fetch")
	reads := 0
	rn.onResult = func(n string) {
		rn.mu.Lock()
		_, made := rn.jobs[n]
		rn.mu.Unlock()
		switch {
		case !made:
		case n == name+"-fetch" || n == name+"-reduce":
			rn.finish(n, 0, "ok")
		case n == name:
			if reads++; reads == 3 {
				rn.finish(n, 0, saidJSON(n, "a4a4", `,"forgot":"5e5e"`))
			}
		case strings.HasPrefix(n, "restore-"):
			rn.finish(n, 0, saidJSON("x", "a4a4", ""))
		}
	}
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || rn.job(t, rn.last(t, "restore-")).Volume != vol {
		t.Fatal(vol, err)
	}
	if got := strings.Join(rn.job(t, rn.last(t, "restore-")).Command, " "); got != "session-tier restore "+sid+" a4a4 /session" {
		t.Fatalf("restored from %q", got)
	}
	if s := st.get(t, sid); s.Tier != TierHot || s.Archive == nil {
		t.Fatalf("%+v", s)
	}
}

// Compaction before the lapse: woken only to compact, once.
func TestCompaction(t *testing.T) {
	r, st, rn, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000 }))
	c.add(40 * time.Minute)
	tick(t, r)
	if !slices.Equal(rn.wakes, []string{sid + " compact /compact"}) {
		t.Fatalf("wakes: %v", rn.wakes)
	}
	s := st.get(t, sid)
	if s.Tiering == nil || s.Tiering.Op != OpCompact || !s.Tiering.CompactedFor.Equal(t0.Add(-10*time.Minute)) {
		t.Fatalf("in flight: %+v", s.Tiering)
	}
	tick(t, r) // the meter has not seen its request yet
	st.set(sid, func(s *Session) { s.LastRequest, s.PromptTokens = c.now(), 30_000 })
	tick(t, r)
	if got := st.kinds(); !slices.Equal(got, []string{KindCompactDue, KindCompacted}) {
		t.Fatalf("events: %v", got)
	}
	if d := st.detail(KindCompacted); d["prompt_tokens"] != int64(30_000) {
		t.Fatalf("compacted: %v", d)
	}
	// Large again with no wake for work in between: not again.
	st.set(sid, func(s *Session) { s.PromptTokens = 260_000 })
	c.add(51 * time.Minute)
	tick(t, r)
	if len(rn.wakes) != 1 {
		t.Fatalf("compacted twice between wakes: %v", rn.wakes)
	}
	// Woken for work, and large again: once more.
	st.set(sid, func(s *Session) { s.LastWake, s.LastRequest = c.now(), c.now() })
	c.add(50 * time.Minute)
	tick(t, r)
	if len(rn.wakes) != 2 {
		t.Fatalf("not compacted after a wake for work: %v", rn.wakes)
	}
}

// The meter's records come minutes late: a compaction its harness said it
// made (PostCompact) is done though the meter has shown no request yet,
// and is not judged failed at the lapse.
func TestR6_CompactionSaidByTheHarness(t *testing.T) {
	r, st, _, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000 }))
	c.add(40 * time.Minute)
	tick(t, r)
	c.add(time.Minute)
	st.set(sid, func(s *Session) { s.HarnessCompacted = c.now() })
	c.add(30 * time.Minute) // past the lapse, the meter still silent
	tick(t, r)
	if got := st.kinds(); !slices.Equal(got, []string{KindCompactDue, KindCompacted}) {
		t.Fatalf("events: %v", got)
	}
	// One said before the request it was asked for is not this compaction.
	r2, st2, _, c2 := setup(hot(func(s *Session) { s.PromptTokens = 250_000; s.HarnessCompacted = t0.Add(-20 * time.Minute) }))
	c2.add(40 * time.Minute)
	tick(t, r2)
	c2.add(30 * time.Minute)
	tick(t, r2)
	if got := st2.kinds(); !slices.Equal(got, []string{KindCompactDue, KindCompactFailed}) {
		t.Fatalf("events with an earlier compaction: %v", got)
	}
}

// A wake for work whose requests the meter has not shown yet: the
// compaction asked after it is the one between it and the next wake, and
// not asked again once done (the trial's second compaction, two minutes on).
func TestR6_CompactedOnceAfterAWakeTheMeterShowsLate(t *testing.T) {
	r, st, rn, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000; s.LastWake = t0.Add(-5 * time.Minute) }))
	c.add(40 * time.Minute)
	tick(t, r)
	c.add(time.Minute)
	st.set(sid, func(s *Session) { s.HarnessCompacted = c.now() })
	tick(t, r)
	c.add(2 * time.Minute)
	tick(t, r)
	tick(t, r)
	if len(rn.wakes) != 1 {
		t.Fatalf("compacted again with no wake for work between: %v", rn.wakes)
	}
	if got := st.kinds(); !slices.Equal(got, []string{KindCompactDue, KindCompacted}) {
		t.Fatalf("events: %v", got)
	}
}

// S8: a wake to compact that is refused is asked again at the next look,
// on record once for each error, with the same name (idempotent); one
// lost to a restart between its record and its wake is asked again; with
// no request before the lapse it fails, and the session goes cold as any
// would.
func TestCompactionWakeRetried(t *testing.T) {
	r, st, rn, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000 }))
	rn.wakeErr = errors.New("no pod")
	c.add(40 * time.Minute)
	if err := r.Tick(context.Background()); err == nil {
		t.Fatal("a refused wake is not said")
	}
	key := rn.lastKey(t)
	_ = r.Tick(context.Background())
	if got := st.kinds(); !slices.Equal(got, []string{KindCompactDue, KindCompactWake}) {
		t.Fatalf("events: %v", got)
	}
	if len(rn.wakes) != 2 || rn.lastKey(t) != key || st.get(t, sid).Tiering.Op != OpCompact {
		t.Fatalf("a refused wake is not asked again, by the same name: %v %v %+v", rn.wakes, rn.keys, st.get(t, sid).Tiering)
	}
	rn.wakeErr = nil
	c.add(time.Minute)
	tick(t, r)
	if len(rn.wakes) != 3 || rn.lastKey(t) != key {
		t.Fatalf("wakes: %v %v", rn.wakes, rn.keys)
	}
	tick(t, r) // pending: nothing more
	if len(rn.wakes) != 3 {
		t.Fatalf("asked again while pending: %v", rn.wakes)
	}
	st.set(sid, func(s *Session) { s.LastRequest, s.PromptTokens = c.now(), 30_000 })
	tick(t, r)
	if got := st.kinds(); got[len(got)-1] != KindCompacted {
		t.Fatalf("events: %v", got)
	}

	// The dispatcher restarted between the record and the wake: there is
	// no task of it, and it is asked for.
	r2, st2, rn2, c2 := setup(hot(func(s *Session) {
		s.PromptTokens = 250_000
		s.Tiering = &Tiering{Op: OpCompact, Ref: "compact-lost", Started: t0.Add(39 * time.Minute), Tries: 1, CompactedFor: t0.Add(-10 * time.Minute)}
	}))
	c2.add(40 * time.Minute)
	tick(t, r2)
	if len(rn2.keys) != 1 || rn2.keys[0] != "compact-lost" {
		t.Fatalf("a lost wake is not asked again: %v", rn2.keys)
	}
	// No request before the lapse: failed.
	c2.add(15 * time.Minute)
	tick(t, r2)
	if got := st2.kinds(); !slices.Equal(got, []string{KindCompactFailed}) {
		t.Fatalf("events: %v", got)
	}
	if s := st2.get(t, sid); s.Tiering == nil || s.Tiering.Op != OpNone || s.Tiering.CompactedFor.IsZero() {
		t.Fatalf("after the lapse: %+v", s.Tiering)
	}
}

// S8: a compaction's pod that comes and goes with no request (it found the
// volume held by a wake for work, or its harness failed) is followed by
// another, CompactTries in all, then the compaction is failed.
func TestCompactionPodAgain(t *testing.T) {
	r, st, rn, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000 }))
	c.add(40 * time.Minute)
	tick(t, r)
	for try := 1; try < CompactTries; try++ {
		rn.setWake(rn.lastKey(t), "failed")
		c.add(time.Minute)
		tick(t, r)
		if len(rn.keys) != try+1 || rn.keys[try] == rn.keys[try-1] {
			t.Fatalf("try %d: keys %v", try, rn.keys)
		}
		if s := st.get(t, sid); s.Tiering.Tries != try+1 || s.Tiering.Ref != rn.lastKey(t) {
			t.Fatalf("try %d: %+v", try, s.Tiering)
		}
	}
	rn.setWake(rn.lastKey(t), "done")
	c.add(time.Minute)
	tick(t, r)
	if len(rn.keys) != CompactTries {
		t.Fatalf("more than %d tries: %v", CompactTries, rn.keys)
	}
	want := []string{KindCompactDue, KindCompactAgain, KindCompactAgain, KindCompactFailed}
	if got := st.kinds(); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// A compaction a wake for work overtook: the request is the work's, and
// the record says so.
func TestCompactionOvertaken(t *testing.T) {
	r, st, _, c := setup(hot(func(s *Session) { s.PromptTokens = 250_000 }))
	c.add(40 * time.Minute)
	tick(t, r)
	c.add(time.Minute)
	st.set(sid, func(s *Session) { s.LastWake, s.LastRequest = c.now(), c.now() })
	tick(t, r)
	if d := st.detail(KindCompacted); d == nil || d["overtaken"] == nil {
		t.Fatalf("compacted: %v", d)
	}
}

// Ensure of a session that has its volume gives it at once.
func TestEnsureHot(t *testing.T) {
	r, st, rn, _ := setup(hot())
	if vol, err := r.Ensure(context.Background(), sid); err != nil || vol != "session-"+sid {
		t.Fatalf("%q %v", vol, err)
	}
	if len(st.kinds()) != 0 || len(rn.made) != 0 {
		t.Fatal("ensure of a hot session did something")
	}
	r, _, _, _ = setup(hot(func(s *Session) { s.Tier, s.Volume = TierCold, "" }))
	if _, err := r.Ensure(context.Background(), sid); !errors.Is(err, ErrNoCopy) {
		t.Fatalf("a cold session with no copy: %v", err)
	}
}

func TestBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{1: 15 * time.Minute, 2: 30 * time.Minute, 3: time.Hour, 6: 6 * time.Hour, 20: 6 * time.Hour} {
		if got := backoff(n); got != want {
			t.Errorf("backoff(%d) = %s, want %s", n, got, want)
		}
	}
}

// R6: a copy abandoned for a wake is not taken for the next one (platform/loop's
// probe): its Job is ended at the wake, the next copy has a name of its own,
// and the session goes cold on what that one kept.
func TestR6_AbandonedCopyDoesNotAnswerTheNext(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	first := rn.last(t, "copy-")
	if _, err := r.Ensure(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rn.jobsDeleted, []string{first}) {
		t.Fatalf("the abandoned copy's Job was not ended: %v", rn.jobsDeleted)
	}
	// Kept by the cluster all the same, with its result from before the wake.
	rn.mu.Lock()
	rn.results[first] = JobResult{Exists: true, Done: true, Last: saidJSON(first, "OLD-before-the-wake", "")}
	rn.mu.Unlock()
	c.add(10 * time.Minute)
	st.set(sid, func(s *Session) { s.LastRequest, s.LastWake = c.now(), c.now() })
	c.add(66 * time.Minute)
	tick(t, r)
	second := rn.last(t, "copy-")
	if second == first {
		t.Fatalf("the next copy took the abandoned one's name %s", first)
	}
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierHot || len(rn.deleted) != 0 {
		t.Fatalf("went cold on the abandoned copy: %+v %+v deleted %v", s, s.Cold, rn.deleted)
	}
	rn.finish(second, 0, saidJSON(second, "NEW-after-the-wake", ""))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "NEW-after-the-wake" {
		t.Fatalf("cold on %+v", s.Cold)
	}
}

// An archived session woken, cold again and archived again makes an archive
// Job of its own (platform/loop's probe), and the record keeps the second.
func TestSecondArchiveHasItsOwnName(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "cold-1"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	first := archiveSteps(t, r, rn)
	rn.finish(first, 0, saidJSON(first, "archive-1", `,"forgot":"cold-1"`))
	tick(t, r)
	rn.onResult = func(n string) {
		if strings.HasPrefix(n, "restore-") {
			rn.finish(n, 0, saidJSON("x", "archive-1", ""))
		}
	}
	if _, err := r.Ensure(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	rn.onResult = nil
	c.add(10 * time.Minute)
	st.set(sid, func(s *Session) { s.Tier, s.LastRequest, s.LastWake = TierHot, c.now(), c.now() })
	c.add(66 * time.Minute)
	tick(t, r)
	cp := rn.last(t, "copy-")
	rn.finish(cp, 0, saidJSON(cp, "cold-2", ""))
	tick(t, r)
	tick(t, r)
	second := archiveSteps(t, r, rn)
	if second == first {
		t.Fatalf("the second archive took the first one's name %s", first)
	}
	rn.finish(second, 0, saidJSON(second, "archive-2", `,"forgot":"cold-2"`))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierArchive || s.Archive == nil || s.Archive.Snapshot != "archive-2" || s.Cold != nil {
		t.Fatalf("after the second archive: %+v archive %+v cold %+v", s, s.Archive, s.Cold)
	}
}

// TestR6_CopyWatchReadsAgain: a wake that abandons a copy between the
// tick's read and its look at the copy's Job leaves no Job made again
// (review S9: copyWatch worked from the stale read and made the abandoned
// copy's Job again, which on several nodes holds the volume).
func TestR6_CopyWatchReadsAgain(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(2 * time.Hour)
	tick(t, r)
	name := rn.last(t, "copy-")
	// The Job is gone (removed after it ended, or never there): a look
	// at it makes it again, unless the copy was abandoned.
	rn.mu.Lock()
	delete(rn.jobs, name)
	delete(rn.results, name)
	rn.mu.Unlock()
	st.afterList = func() {
		if _, err := r.Ensure(context.Background(), sid); err != nil {
			t.Errorf("ensure: %v", err)
		}
	}
	tick(t, r)
	rn.mu.Lock()
	defer rn.mu.Unlock()
	if _, ok := rn.jobs[name]; ok {
		t.Fatalf("the abandoned copy's Job was made again: made %v", rn.made)
	}
	if s := st.sessions[sid]; s.Tier != TierHot || (s.Tiering != nil && s.Tiering.Op != OpNone) {
		t.Fatalf("after the wake: %+v %+v", s, s.Tiering)
	}
}

// TestR6_DeleteRefusedOnRecord: a volume the runner will not delete (not
// labelled a session's, review S10) is left, and that is on the record;
// the step is not tried again at every tick.
func TestR6_DeleteRefusedOnRecord(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	vol := "session-" + sid
	rn.refuse = map[string]bool{vol: true}
	c.add(2 * time.Hour)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Tiering != nil || !rn.volumes[vol] {
		t.Fatalf("after a refused delete: tier %s, tiering %+v, volume kept %v", s.Tier, s.Tiering, rn.volumes[vol])
	}
	if k := st.kinds(); k[len(k)-1] != KindDeleteRefused || st.detail(KindDeleteRefused)["volume"] != vol {
		t.Fatalf("events %v, detail %v", k, st.detail(KindDeleteRefused))
	}
	n := len(st.kinds())
	tick(t, r)
	if len(st.kinds()) != n {
		t.Errorf("tried again: %v", st.kinds()[n:])
	}
}

// TestR6_SweepsLeftovers: a session volume or volume Job no record names,
// older than an hour, is deleted on record; one a record names, a young
// one, one a pod mounts and one the runner refuses are left (review S9).
func TestR6_SweepsLeftovers(t *testing.T) {
	other, third := "22222222-2222-4333-8444-555555555555", "33333333-2222-4333-8444-555555555555"
	arch := opName(OpArchive, third, t0.Add(-2*time.Hour))
	r, st, rn, c := setup(hot(), hot(func(s *Session) {
		s.ID, s.Tier, s.Volume, s.Cold = other, TierCold, "", &Copy{Snapshot: "5e5e"}
		s.Tiering = &Tiering{Op: OpRestore, Ref: "session-" + other + "-3", Started: t0.Add(-2 * time.Hour)}
	}), hot(func(s *Session) {
		s.ID, s.Tier, s.Volume, s.Cold = third, TierCold, "", &Copy{Snapshot: "6e6e"}
		s.Tiering = &Tiering{Op: OpArchive, Ref: arch, Started: t0.Add(-2 * time.Hour)}
	}))
	old, young := t0.Add(-2*time.Hour), t0.Add(-10*time.Minute)
	restoreJob := opName(OpRestore, other, t0.Add(-2*time.Hour))
	rn.objects = []Object{
		{Kind: ObjectVolume, Name: "session-" + sid, Session: sid, Created: old},             // named: the hot session's
		{Kind: ObjectVolume, Name: "session-" + sid + "-2", Session: sid, Created: old},      // a leftover
		{Kind: ObjectVolume, Name: "session-" + sid + "-4", Session: sid, Created: young},    // too young to tell
		{Kind: ObjectVolume, Name: "session-" + other + "-3", Session: other, Created: old},  // named: a restore's
		{Kind: ObjectVolume, Name: "session-" + other + "-2", Session: other, Created: old},  // a pod has it
		{Kind: ObjectVolume, Name: "session-" + other + "-1", Session: other, Created: old},  // refused
		{Kind: ObjectJob, Name: restoreJob, Session: other, Created: old},                    // named: the restore's Job
		{Kind: ObjectJob, Name: "copy-" + sid + "-1700000000", Session: sid, Created: old},   // a leftover
		{Kind: ObjectJob, Name: "copy-" + sid + "-1800000000", Session: sid, Created: young}, // too young
	}
	for _, o := range rn.objects {
		if o.Kind == ObjectVolume {
			rn.volumes[o.Name] = true
		}
	}
	rn.pods["session-"+other+"-2"] = "someone"
	rn.refuse = map[string]bool{"session-" + other + "-1": true}
	if err := r.Sweep(context.Background()); err == nil || !errors.Is(err, ErrRefused) {
		t.Fatalf("sweep: %v; want the refusal said", err)
	}
	slices.Sort(rn.deleted)
	if want := []string{"session-" + sid + "-2"}; !slices.Equal(rn.deleted, want) {
		t.Errorf("volumes deleted %v; want %v", rn.deleted, want)
	}
	if want := []string{"copy-" + sid + "-1700000000"}; !slices.Equal(rn.jobsDeleted, want) {
		t.Errorf("jobs deleted %v; want %v", rn.jobsDeleted, want)
	}
	want := []string{KindDeleteRefused + " " + other + " session-" + other + "-1<nil>",
		KindSwept + " " + sid + " <nil>copy-" + sid + "-1700000000", KindSwept + " " + sid + " session-" + sid + "-2<nil>"}
	got := slices.Clone(st.notes)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("on record %q; want %q", got, want)
	}
	_ = c
}

// archiveSteps finishes an archive's fetch and reduce, a tick after each,
// and gives its keep's name.
func archiveSteps(t *testing.T, r *Reconciler, rn *fakeRunner) string {
	t.Helper()
	fetch := rn.last(t, "archive-")
	if !strings.HasSuffix(fetch, "-fetch") {
		t.Fatalf("the archive's first Job is %s", fetch)
	}
	keep := strings.TrimSuffix(fetch, "-fetch")
	rn.finish(fetch, 0, "fetched")
	tick(t, r)
	if got := rn.last(t, "archive-"); got != keep+"-reduce" {
		t.Fatalf("after the fetch: %s", got)
	}
	rn.finish(keep+"-reduce", 0, "kept")
	tick(t, r)
	if got := rn.last(t, "archive-"); got != keep {
		t.Fatalf("after the reduce: %s", got)
	}
	return keep
}

// TestR6_ArchiveReduceFails: a reduce that fails fails the archive, the
// keep never made and the scratch volume gone; the cold copy stays.
func TestR6_ArchiveReduceFails(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	scratch := rn.job(t, fetch).Scratch
	rn.finish(fetch, 0, "fetched")
	tick(t, r)
	const reason = "cannot keep work/clone whole: it borrows git objects from /home/agent/work/gone/.git/objects"
	rn.finish(rn.last(t, "archive-"), 1, "session-tier: "+reason)
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Cold == nil || s.Tiering == nil || s.Tiering.Op != OpNone || !strings.Contains(s.Tiering.LastError, "archive-reduce ended with code 1") || !strings.Contains(s.Tiering.LastError, reason) {
		t.Fatalf("after a failed reduce: %+v %+v", s, s.Tiering)
	}
	if rn.volumes[scratch] || strings.HasSuffix(rn.last(t, "archive-"), "-reduce") == false {
		t.Fatalf("scratch left %v, made %v", rn.volumes[scratch], rn.made)
	}
}

// R6: the cold copies of the sessions whose volume went to this one at
// hand-overs (review N7) are forgotten with its own cold copy and its
// archive, each cleared on record once session-tier says it forgot it.
func TestR6_PredecessorsCopiesGoWithTheSuccessors(t *testing.T) {
	const p1, p2 = "22222222-2222-4333-8444-555555555555", "33333333-2222-4333-8444-555555555555"
	passed := func(id, snap string) Session {
		return Session{ID: id, Agent: "platform", Task: "t1", Tier: "passed", Ended: true, Created: t0.Add(-2 * time.Hour),
			Cold: &Copy{Repository: "r", Snapshot: snap}}
	}
	r, st, rn, c := setup(hot(finished, func(s *Session) { s.From = []string{p1, p2} }), passed(p1, "p1p1"), passed(p2, "p2p2"))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	if j := rn.job(t, name); j.Env["SESSION_FROM"] != p1+" "+p2 {
		t.Fatalf("the copy's job does not name the predecessors: %+v", j)
	}
	rn.finish(name, 0, saidJSON(name, "5e5e", `,"forgot":"c0c0,p1p1"`))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" {
		t.Fatalf("not cold: %+v", s)
	}
	if p := st.get(t, p1); p.Cold != nil || p.Tier != "passed" {
		t.Fatalf("the predecessor whose copy was forgotten: %+v", p)
	}
	if d := st.detail(KindColdForgotten); d["snapshot"] != "p1p1" || d["with"] != sid {
		t.Fatalf("the forgotten event: %v", d)
	}
	if p := st.get(t, p2); p.Cold == nil {
		t.Fatal("a copy session-tier did not say it forgot was cleared on record")
	}
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	archive := strings.TrimSuffix(fetch, "-fetch")
	rn.finish(fetch, 0, "fetched")
	tick(t, r)
	rn.finish(archive+"-reduce", 0, "kept")
	tick(t, r)
	if j := rn.job(t, archive); j.Env["SESSION_FROM"] != p1+" "+p2 {
		t.Fatalf("the archive's keep does not name the predecessors: %+v", j)
	}
	if j := rn.job(t, archive+"-reduce"); len(j.Env) != 0 {
		t.Fatalf("the reduce was given an environment: %+v", j.Env)
	}
	rn.finish(archive, 0, saidJSON(archive, "a4a4", `,"forgot":"5e5e,p2p2"`))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierArchive {
		t.Fatalf("not archived: %+v", s)
	}
	if p := st.get(t, p2); p.Cold != nil {
		t.Fatalf("the predecessor whose copy went with the archive: %+v", p)
	}
}

// TestR6_ArchiveTriedAgainUnderItsName: a keep whose result is lost (cut,
// so not JSON) after the store kept the archive and forgot the cold copy
// is tried again under the same copy name, which finds the archive kept;
// the record names it (review H2: a new name fetched a forgotten copy).
func TestR6_ArchiveTriedAgainUnderItsName(t *testing.T) {
	r, st, rn, c := setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	first := archiveSteps(t, r, rn)
	rn.finish(first, 0, `{"copy":"`+first+`","snapshot":"a4a4","files":3,"bytes":9,"forgot":"5e5e","kept":"work(com`)
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Tiering == nil || s.Tiering.Op != OpNone || s.Tiering.Archive != first {
		t.Fatalf("after a keep whose result was cut: %+v %+v", s, s.Tiering)
	}
	// A wake meanwhile fails to restore from the forgotten copy, and keeps
	// the archive's name.
	rn.onResult = func(n string) {
		if strings.HasPrefix(n, "restore-") {
			rn.finish(n, 1, "no copy of the session is tagged copy=5e5e")
		}
	}
	c.add(backoff(1) + time.Minute)
	if _, err := r.Ensure(context.Background(), sid); err == nil {
		t.Fatal("restored from a forgotten copy")
	}
	rn.onResult = nil
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Archive != first {
		t.Fatalf("the failed restore lost the archive's name: %+v", s.Tiering)
	}
	c.add(6 * time.Hour)
	tick(t, r)
	fetch := rn.job(t, rn.last(t, "archive-"))
	second := strings.TrimSuffix(fetch.Name, "-fetch")
	if second == first || strings.Join(fetch.Command, " ") != "session-tier archive-fetch "+sid+" 5e5e "+first {
		t.Fatalf("the archive tried again: %s %v", second, fetch.Command)
	}
	if got := archiveSteps(t, r, rn); got != second {
		t.Fatalf("keep %s, want %s", got, second)
	}
	if j := rn.job(t, second); strings.Join(j.Command, " ") != "session-tier archive "+sid+" 5e5e "+first {
		t.Fatalf("the keep tried again: %v", j.Command)
	}
	rn.finish(second, 0, saidJSON(first, "a4a4", `,"kept":"(as an earlier try kept it)"`))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierArchive || s.Archive == nil || s.Archive.Snapshot != "a4a4" || s.Tiering != nil {
		t.Fatalf("not archived: %+v %+v", s, s.Archive)
	}
	if d := st.detail(KindArchived); d["copy"] != first {
		t.Fatalf("the archived event: %v", d)
	}
}

// R6 (review S5): a step whose Job never ends (its pod pending for ever)
// is failed at the bound, its Job ended, and tried again by the backoff;
// a step in flight would otherwise hold a successor's hand-over for ever.
func TestR6_AStepPastItsBoundIsFailed(t *testing.T) {
	stuck := func(s Session, what string) {
		t.Helper()
		if s.Tiering == nil || s.Tiering.Op != OpNone || !strings.Contains(s.Tiering.LastError, "had not ended") {
			t.Fatalf("%s past its bound: %+v %+v", what, s, s.Tiering)
		}
	}
	// A copy.
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	c.add(DefaultStepLimit - time.Minute)
	tick(t, r)
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Op != OpCopy {
		t.Fatalf("a copy failed within its bound: %+v", s.Tiering)
	}
	c.add(2 * time.Minute)
	tick(t, r)
	stuck(st.get(t, sid), "a copy")
	if s := st.get(t, sid); s.Tier != TierHot || s.Volume != "session-"+sid || !slices.Contains(rn.jobsDeleted, name) {
		t.Fatalf("a copy failed: %+v, jobs ended %v", s, rn.jobsDeleted)
	}

	// A restore: its new volume goes with it.
	r, st, rn, c = setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.Ensure(ctx, sid); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ensure with nothing finishing: %v", err)
	}
	restore := rn.last(t, "restore-")
	c.add(DefaultStepLimit + time.Minute)
	if err := r.Tick(context.Background()); err == nil || !strings.Contains(err.Error(), "had not ended") {
		t.Fatalf("a restore past its bound: %v", err)
	}
	stuck(st.get(t, sid), "a restore")
	if !slices.Contains(rn.jobsDeleted, restore) || !slices.Equal(rn.deleted, []string{"session-" + sid + "-1"}) {
		t.Fatalf("a restore failed: jobs ended %v, volumes deleted %v", rn.jobsDeleted, rn.deleted)
	}

	// An archive whose reduce never runs: failed, its scratch dropped.
	r, st, rn, c = setup(hot(finished, func(s *Session) {
		s.Tier, s.Volume, s.Cold = TierCold, "", &Copy{Repository: "r", Snapshot: "5e5e"}
	}))
	c.add(14 * 24 * time.Hour)
	tick(t, r)
	fetch := rn.last(t, "archive-")
	scratch := rn.job(t, fetch).Scratch
	rn.finish(fetch, 0, "fetched")
	tick(t, r)
	reduce := rn.last(t, "archive-")
	c.add(DefaultStepLimit + time.Minute)
	tick(t, r)
	stuck(st.get(t, sid), "an archive")
	if !slices.Contains(rn.jobsDeleted, reduce) || rn.volumes[scratch] {
		t.Fatalf("an archive failed: jobs ended %v, scratch left %v", rn.jobsDeleted, rn.volumes[scratch])
	}

	// A forget.
	r, st, rn, c = setup(hot(archived))
	c.add(180 * 24 * time.Hour)
	tick(t, r)
	forget := rn.last(t, "forget-")
	c.add(DefaultStepLimit + time.Minute)
	tick(t, r)
	stuck(st.get(t, sid), "a forget")
	if s := st.get(t, sid); s.Tier != TierArchive || !slices.Contains(rn.jobsDeleted, forget) {
		t.Fatalf("a forget failed: %+v, jobs ended %v", s, rn.jobsDeleted)
	}

	// A Job the runner will not end: the step stays in flight, on record.
	r, st, rn, c = setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name = rn.last(t, "copy-")
	rn.refuse = map[string]bool{name: true}
	c.add(DefaultStepLimit + time.Minute)
	if err := r.Tick(context.Background()); err == nil {
		t.Fatal("a refused end of a Job past its bound is not said")
	}
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Op != OpCopy {
		t.Fatalf("a copy whose Job was not ended: %+v", s.Tiering)
	}
}

// R6 (re-review of 3df422e): a forgot list cut to fit its line names only
// some predecessors' copies; session-tier forgot all of theirs in the
// store before it said it, so each of their own in this store is cleared
// on record; one in another store, or another session's copy, is not.
func TestR6_ACutForgotListClearsEveryPredecessorInTheStore(t *testing.T) {
	const p1, p2, p3, p4 = "22222222-2222-4333-8444-555555555555", "33333333-2222-4333-8444-555555555555", "44444444-2222-4333-8444-555555555555", "66666666-2222-4333-8444-555555555555"
	const p0 = "77777777-2222-4333-8444-555555555555"
	const repo = "s3:https://store.example/bucket"
	passed := func(id, store, snap string) Session {
		return Session{ID: id, Agent: "platform", Task: "t1", Tier: "passed", Ended: true, Created: t0.Add(-2 * time.Hour),
			Cold: &Copy{Repository: store, Snapshot: snap}}
	}
	// p4's record names the copy of p0's it was restored from, which the
	// store still has: session-tier forgot only p4's own.
	restored := passed(p4, repo, "p0p0")
	restored.Cold.Session = p0
	r, st, rn, c := setup(hot(finished, func(s *Session) { s.From = []string{p1, p2, p3, p4} }),
		passed(p1, repo, "p1p1"), passed(p2, repo, "p2p2"), passed(p3, "s3:https://elsewhere.example/b", "p3p3"), restored)
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", `,"forgot":"p1p1,..."`))
	tick(t, r)
	if p := st.get(t, p1); p.Cold != nil {
		t.Fatalf("a predecessor named in a cut list: %+v", p.Cold)
	}
	if p := st.get(t, p2); p.Cold != nil {
		t.Fatalf("a predecessor past the cut kept a forgotten copy on record: %+v", p.Cold)
	}
	if p := st.get(t, p3); p.Cold == nil {
		t.Fatal("a predecessor's copy in another store was cleared")
	}
	if p := st.get(t, p4); p.Cold == nil {
		t.Fatal("a predecessor's record of another session's copy, not forgotten, was cleared")
	}
}

// TestR6_AFailedCopyKeepsItsReason: a copy's Job that failed leaves on the
// record, before its Job goes, why: session-tier's reason with the last of
// what restic said, or the end of its log where it crashed before it said
// one, on one line, with no user or password of an address, bounded.
func TestR6_AFailedCopyKeepsItsReason(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	why := "session-tier: the copy abc cannot be read back; restic said: Load(<data/1a2b>, 0, 0) returned error, retrying after 1.3s: " +
		"Get \"https://store.example/data/1a2b\": dial tcp: i/o timeout | session-tier: restic dump was ended at nine tenths of the Job's 3600s"
	rn.finish(rn.last(t, "copy-"), 1, why)
	tick(t, r)
	got, _ := st.detail(KindColdFailed)["error"].(string)
	if !strings.Contains(got, why) || !strings.Contains(st.get(t, sid).Tiering.LastError, "nine tenths of the Job's 3600s") {
		t.Fatalf("the reason on record: %q; LastError %q", got, st.get(t, sid).Tiering.LastError)
	}
	// Crashed before it said a reason: the end of its log (kubelet's), its
	// lines joined, an address's password taken out, the whole bounded.
	c.add(15 * time.Minute)
	tick(t, r)
	crash := "Traceback (most recent call last):\n  File \"<string>\", line 3\n" + strings.Repeat("x", 3000) +
		"\nOSError: rest:https://user:hunter2@store.example/r cannot be read\n"
	rn.finish(rn.last(t, "copy-"), 1, crash)
	tick(t, r)
	got, _ = st.detail(KindColdFailed)["error"].(string)
	if strings.Contains(got, "hunter2") || strings.Contains(got, "\n") || len(got) > reasonBytes+10 ||
		!strings.Contains(got, "session-tier copy ended with code 1: Traceback (most recent call last): | File") {
		t.Fatalf("a crash's reason on record (%d bytes): %q", len(got), got)
	}
	if f := failure("x https://a:b@h/p y\nrest:http://u@h z\n"); f != "x https://***@h/p y | rest:http://***@h z" {
		t.Errorf("failure = %q", f)
	}
	// A token in an address's query, or in a parameter named for one (review
	// S4); taken out before the line is cut, so that no part of it is left
	// (review S3).
	for in, want := range map[string]string{
		"GET https://store.example/b/k?X-Amz-Signature=abc123&X-Amz-Credential=AKIA9 failed":  "GET https://store.example/b/k?*** failed",
		"azure: https://acct.blob.example/c?sv=2026&sig=s1gnature%3D: 403":                    "azure: https://acct.blob.example/c?*** 403",
		"refused: token=tok-998877 access_token=at-556677, sig=zz9 X-Amz-Signature=ff00 next": "refused: token=*** access_token=***, sig=*** X-Amz-Signature=*** next",
		"plain words = stay, key words stay":                                                  "plain words = stay, key words stay",
	} {
		if f := failure(in); f != want {
			t.Errorf("failure(%q) = %q; want %q", in, f, want)
		}
	}
	long := strings.Repeat("y", reasonBytes-20) + " https://store.example/r?token=0123456789abcdef0123456789"
	if f := failure(long); strings.Contains(f, "0123") || len(f) > reasonBytes+3 {
		t.Errorf("a token cut at the reason's end was left in part: %q", f[len(f)-60:])
	}
}

// A copy that failed in its read-back keeps its snapshot: the next try is
// given the same copy's name, and session-tier reads it back only rather
// than copy again; its Job has a name of its own. A wake between makes the
// next copy anew.
func TestCopyTriedAgainUnderItsName(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	first := rn.last(t, "copy-")
	copyArg := func(job string) string {
		rn.mu.Lock()
		defer rn.mu.Unlock()
		return rn.jobs[job].Command[3]
	}
	if got := copyArg(first); got != first {
		t.Fatalf("the first try's copy is %q, not its Job's name %q", got, first)
	}
	rn.finish(first, 1, "session-tier: the copy abc cannot be read back; restic said: context canceled")
	tick(t, r)
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Copy != first {
		t.Fatalf("a failed try did not keep its copy's name: %+v", s.Tiering)
	}
	c.add(15 * time.Minute)
	tick(t, r)
	second := rn.last(t, "copy-")
	if second == first || copyArg(second) != first {
		t.Fatalf("the second try is Job %s keeping copy %s; wanted a new Job keeping %s", second, copyArg(second), first)
	}
	rn.finish(second, 0, saidJSON(first, "5e5e", ""))
	tick(t, r)
	if s := st.get(t, sid); s.Tier != TierCold || s.Cold == nil || s.Cold.Snapshot != "5e5e" {
		t.Fatalf("the try that read back the copy did not make the session cold: %+v", s)
	}
	if d := st.detail(KindCold); d["copy"] != first {
		t.Fatalf("the cold event names copy %v, not %s", d["copy"], first)
	}

	// Woken after a failed try: the volume changes, the name is let go.
	r, st, rn, c = setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	rn.finish(rn.last(t, "copy-"), 1, "session-tier: the copy abc cannot be read back")
	tick(t, r)
	if vol, err := r.Ensure(context.Background(), sid); err != nil || vol != "session-"+sid {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	if s := st.get(t, sid); s.Tiering == nil || s.Tiering.Copy != "" || s.Tiering.Tries != 1 {
		t.Fatalf("a wake after a failed try kept its copy's name, or its tries: %+v", s.Tiering)
	}
}

// TestR6_AnEmptyVolumeNeedsNoCopy: a volume with nothing a cold copy keeps
// (a session that never started) is recorded cold and empty, with nothing
// in the store, and its volume goes as after a copy that read back; it is
// not archived, and a wake gives it a new, empty volume with no Job.
func TestR6_AnEmptyVolumeNeedsNoCopy(t *testing.T) {
	r, st, rn, c := setup(hot(finished))
	c.add(56 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	// The record names no copy of it in the store: session-tier is told,
	// and runs no restic for an empty volume.
	if j := rn.job(t, name); j.Env["SESSION_FIRST_COPY"] != "1" {
		t.Fatalf("the first copy's Job is not told it is the first: %+v", j.Env)
	}
	rn.finish(name, 0, fmt.Sprintf(`session-tier: /session holds nothing a cold copy keeps (it is empty): recorded as empty, with no snapshot
{"copy":%q,"snapshot":"","empty":true,"files":0,"bytes":0,"forgot":""}`, name))
	tick(t, r)
	s := st.get(t, sid)
	if s.Tier != TierCold || s.Volume != "" || s.Tiering != nil || s.Cold == nil || !s.Cold.Empty || s.Cold.Snapshot != "" {
		t.Fatalf("cold and empty: %+v cold %+v tiering %+v", s, s.Cold, s.Tiering)
	}
	if d := st.detail(KindCold); d["empty"] != true {
		t.Fatalf("the cold event does not say it was empty: %v", d)
	}
	if !slices.Equal(rn.deleted, []string{"session-" + sid}) {
		t.Fatalf("deleted %v", rn.deleted)
	}
	// Nothing in the store to reduce: never archived.
	c.add(15 * 24 * time.Hour)
	tick(t, r)
	if j := rn.lastLocked("archive-"); j != "" {
		t.Fatalf("an empty cold copy was archived: %s", j)
	}
	// Woken: a new, empty volume, no restore Job, no turn on the store.
	vol, err := r.Ensure(context.Background(), sid)
	if err != nil || vol != "session-"+sid+"-1" {
		t.Fatalf("ensure: %q %v", vol, err)
	}
	if j := rn.lastLocked("restore-"); j != "" {
		t.Fatalf("a restore Job for an empty copy: %s", j)
	}
	s = st.get(t, sid)
	if s.Tier != TierHot || s.Volume != vol || s.Tiering != nil {
		t.Fatalf("woken: %+v %+v", s, s.Tiering)
	}
	if d := st.detail(KindRestored); d["empty"] != true || d["volume"] != vol {
		t.Fatalf("the restored event: %v", d)
	}
	// Its next copy: still none in the store.
	if j := r.copyJob(s, "copy-x"); j.Env["SESSION_FIRST_COPY"] != "1" {
		t.Fatalf("a copy after an empty one is not told none is in the store: %+v", j.Env)
	}
}

// TestR6_AnEmptyCopyIsToldOfCopiesBefore: where the record names a
// copy in the store (an earlier round's, or a session it holds the volume
// of), the copy's Job is not told it is the first, so that an empty volume
// still forgets the copies it replaces.
func TestR6_AnEmptyCopyIsToldOfCopiesBefore(t *testing.T) {
	r := &Reconciler{}
	for _, s := range []Session{
		hot(func(s *Session) { s.Cold = &Copy{Repository: "r", Snapshot: "5e5e"} }),
		hot(func(s *Session) { s.From = []string{"22222222-2222-4333-8444-555555555555"} }),
	} {
		if j := r.copyJob(s, "copy-x"); j.Env["SESSION_FIRST_COPY"] != "" {
			t.Errorf("told it is the first copy, with %+v from %v: %+v", s.Cold, s.From, j.Env)
		}
	}
	// A line with no snapshot that does not say empty is no result; nor
	// one that says empty and names a snapshot.
	for _, l := range []string{`{"copy":"c","snapshot":"","files":0,"bytes":0}`, `{"copy":"c","snapshot":"5e5e","empty":true}`} {
		if _, err := parseSaid(l); err == nil {
			t.Errorf("taken as a result: %s", l)
		}
	}
}
