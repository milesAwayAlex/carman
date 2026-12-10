package pgxdispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/tiers"
)

// storeJobs is the cluster as the tiers see it: each Job made, ended when
// the test says.
type storeJobs struct {
	mu      sync.Mutex
	made    []string
	results map[string]tiers.JobResult
	vols    int
}

func (j *storeJobs) Wake(context.Context, string, string, string, string) error { return nil }
func (j *storeJobs) WakeState(context.Context, string, string) (string, error) {
	return "", nil
}
func (j *storeJobs) RunOnVolume(_ context.Context, job tiers.Job) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.results[job.Name]; !ok {
		j.made = append(j.made, job.Name)
		j.results[job.Name] = tiers.JobResult{Exists: true}
	}
	return nil
}
func (j *storeJobs) VolumeJobResult(_ context.Context, name string) (tiers.JobResult, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.results[name], nil
}
func (j *storeJobs) NewVolume(_ context.Context, session string) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.vols++
	return fmt.Sprintf("session-%s-%d", session, j.vols), nil
}
func (j *storeJobs) NewScratch(context.Context, string, string) error    { return nil }
func (j *storeJobs) DeleteVolume(context.Context, string) error          { return nil }
func (j *storeJobs) PodOnVolume(context.Context, string) (string, error) { return "", nil }
func (j *storeJobs) DeleteJob(context.Context, string) error             { return nil }
func (j *storeJobs) Objects(context.Context) ([]tiers.Object, error)     { return nil, nil }
func (j *storeJobs) finish(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.results[name] = tiers.JobResult{Exists: true, Done: true, Last: `{"copy":"x","snapshot":"5e5e","files":1,"bytes":1}`}
}

// of are the Jobs made for a step of a session, in order.
func (j *storeJobs) of(op, session string) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []string
	for _, n := range j.made {
		if strings.HasPrefix(n, op+"-"+session+"-") {
			out = append(out, n)
		}
	}
	return out
}

func (j *storeJobs) count() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.made)
}

// R6 (copies that complete): on Postgres, the steps on the store that
// wait their turn keep their places across a restart of the dispatcher: a
// new instance's reconciler starts the restore a wake asked for first,
// then the copy that has waited longest.
func TestR6StoreTurnsOutliveARestartOnPostgres(t *testing.T) {
	d := factory(t).(db)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	at := base
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return at }
	add := func(dd time.Duration) { mu.Lock(); at = at.Add(dd); mu.Unlock() }
	open := func() (*records.Service, *Dispatcher) {
		inst, err := OpenWith(ctx, d.url, newFake().config(1), "b1", Options{})
		if err != nil {
			t.Fatal(err)
		}
		return &records.Service{Store: inst.Lifecycle()}, inst
	}
	svc, inst := open()
	session := func(title string, change func(*records.Session)) string {
		task, err := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: title, Done: "it is done", Agent: "worker"})
		if err != nil {
			t.Fatal(err)
		}
		s, err := svc.StartSession(ctx, task.ID, records.Profile{Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.FinishAs(ctx, "dispatcher", task.ID, records.Done, records.Result{First: "done"}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SessionEvent(ctx, s.ID, "hot", nil, func(rs *records.Session) error {
			rs.Tier, rs.Volume, rs.LastRequest = records.TierHot, "session-"+s.ID, base
			change(rs)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	a := session("a", func(*records.Session) {})
	b := session("b", func(rs *records.Session) { rs.LastRequest = base.Add(10 * time.Minute) })
	c := session("c", func(*records.Session) {})
	x := session("x", func(rs *records.Session) {
		rs.Tier, rs.Volume, rs.Cold = records.TierCold, "", &records.Copy{Repository: "s3:x", Snapshot: "5e5e", At: base}
		// Resumed for a follow-up, as a woken session of a finished task
		// is: an ended session's restore is let go of (review S2).
		rs.Ended, rs.EndReason = time.Time{}, ""
	})
	jobs := &storeJobs{results: map[string]tiers.JobResult{}}
	p := tiers.Defaults()
	p.Repository, p.Poll = "s3:x", time.Millisecond
	r := &tiers.Reconciler{Store: tiers.Records{Service: svc}, Runner: jobs, Params: p, Now: now}
	tick := func(r *tiers.Reconciler) {
		t.Helper()
		if err := r.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}

	add(66 * time.Minute)
	tick(r) // a or c copies, the other waits
	first, second := a, c
	if len(jobs.of("copy", a)) == 0 {
		first, second = c, a
	}
	if jobs.count() != 1 || len(jobs.of("copy", first)) != 1 {
		t.Fatalf("one copy at once: %v", jobs.made)
	}
	secondWaited := now()
	add(10 * time.Minute)
	tick(r) // b waits, behind
	if _, err := r.Ensure(ctx, x); !errors.Is(err, tiers.ErrTurn) {
		t.Fatalf("a wake while the place is taken: %v", err)
	}
	inst.Kill()

	svc, inst = open()
	defer inst.Kill()
	for id, want := range map[string]string{second: "copy", b: "copy", x: "restore"} {
		s, ok, err := svc.Session(ctx, id)
		if err != nil || !ok || s.Tiering == nil || s.Tiering.Wait != want || s.Tiering.Waiting.IsZero() || s.Tiering.Tries != 0 {
			t.Fatalf("after the restart, %s waits for %s: %+v %v", id, want, s.Tiering, err)
		}
		if id == second && !s.Tiering.Waiting.Equal(secondWaited) {
			t.Fatalf("its place: %v, want %v", s.Tiering.Waiting, secondWaited)
		}
	}
	r = &tiers.Reconciler{Store: tiers.Records{Service: svc}, Runner: jobs, Params: p, Now: now}
	jobs.finish(jobs.of("copy", first)[0])
	tick(r)
	if jobs.count() != 2 || len(jobs.of("restore", x)) != 1 {
		t.Fatalf("the restore first: %v", jobs.made)
	}
	jobs.finish(jobs.of("restore", x)[0])
	tick(r)
	if s, _, _ := svc.Session(ctx, x); s.Tier != records.TierHot {
		t.Fatalf("restored: %+v", s)
	}
	if jobs.count() != 3 || len(jobs.of("copy", second)) != 1 {
		t.Fatalf("then the copy that waited longest: %v", jobs.made)
	}
	events, err := inst.EventsOfTypes(ctx, 0, []string{records.SessionPrefix + tiers.KindWaiting}, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Each wait said once; x, restored with no pod come for it, is due for
	// its copy again at once, and waits its turn.
	said := map[string]int{}
	for _, e := range events {
		said[e.Subject]++
	}
	if len(events) != 4 || said[second] != 1 || said[b] != 1 || said[x] != 2 {
		t.Fatalf("waits said: %v", said)
	}
}
