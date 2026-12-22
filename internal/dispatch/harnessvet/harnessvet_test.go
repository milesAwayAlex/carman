package harnessvet

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

type fakeLog struct {
	mu  sync.Mutex
	rs  []dispatch.Record
	ids map[string]bool
	// fail is a type whose write fails, as with the database away.
	fail string
}

func (l *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != "" && e.Type == l.fail {
		return errors.New("the database is away")
	}
	if l.ids == nil {
		l.ids = map[string]bool{}
	}
	if l.ids[e.ID] {
		return nil
	}
	l.ids[e.ID] = true
	l.rs = append(l.rs, dispatch.Record{Seq: int64(len(l.rs) + 1), Event: e})
	return nil
}

func (l *fakeLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []dispatch.Record
	for _, r := range l.rs {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (l *fakeLog) of(typ string) []dispatch.Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []dispatch.Record
	for _, r := range l.rs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

type fakeTasks struct {
	made     []Task
	ended    map[string]string
	states   map[string]string
	sessions map[string]string
	fail     error
}

func (f *fakeTasks) Make(_ context.Context, t Task) error {
	if f.fail != nil {
		return f.fail
	}
	f.made = append(f.made, t)
	if _, ok := f.states[t.ID]; !ok {
		f.states[t.ID] = "open"
	}
	return nil
}
func (f *fakeTasks) State(_ context.Context, id string) (string, string, bool, error) {
	s, ok := f.states[id]
	return s, "", ok, nil
}
func (f *fakeTasks) End(_ context.Context, id, why string) error {
	if f.ended == nil {
		f.ended = map[string]string{}
	}
	f.ended[id] = why
	if s, ok := f.states[id]; ok && !finished(s) {
		f.states[id] = "cancelled"
	}
	return nil
}
func (f *fakeTasks) TaskOf(_ context.Context, session string) (string, bool, error) {
	t, ok := f.sessions[session]
	return t, ok, nil
}

const (
	baseA = "sha256:aaaa000000000000000000000000000000000000000000000000000000000000"
	baseB = "sha256:bbbb000000000000000000000000000000000000000000000000000000000000"
)

func image(n string) string {
	return "registry.example/agent@sha256:" + strings.Repeat(n, 64)[:64]
}

type rig struct {
	s     *Service
	log   *fakeLog
	tasks *fakeTasks
	warm  []string
	now   time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	cfg, err := ParseConfig(`{"agent":"lead","warmClass":"agent-warm","rows":["check-skills.sh CONTEXT","check-cut.sh CONTEXT"],"behindAfter":"168h","repository":"https://example.com/carman"}`)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{log: &fakeLog{}, tasks: &fakeTasks{states: map[string]string{}, sessions: map[string]string{}}, now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	r.s = &Service{Log: r.log, Tasks: r.tasks, Config: cfg, Now: func() time.Time { return r.now },
		StartWarm: func(_ context.Context, id string) error { r.warm = append(r.warm, id); return nil },
		Commit:    func(context.Context) string { return "abc1234" }}
	return r
}

func (r *rig) report(t *testing.T, channel, warm string, cand *Build) Answer {
	t.Helper()
	a, err := r.s.Reported(context.Background(), Report{Channel: "stable", ChannelVersion: channel, Target: channel, Base: baseA,
		Warm: Build{Version: warm, Base: baseA}, Candidate: cand})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestR1_ANewVersionIsACandidateVettedThenPromoted(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// The first report: what the warm tag holds is taken as promoted.
	a := r.report(t, "2.1.356", "2.1.356", nil)
	if a.Promoted.Version != "2.1.356" {
		t.Fatalf("the first report's warm version is not taken as promoted: %+v", a)
	}
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	a = r.report(t, "2.1.360", "2.1.356", cand)
	if a.Candidate != Vetting || len(r.tasks.made) != 1 {
		t.Fatalf("a new version is not taken for vetting: %+v, tasks %d", a, len(r.tasks.made))
	}
	task := r.tasks.made[0]
	if task.Agent != "lead" || task.Tier != "check" || !strings.Contains(task.Brief, "harness-vet --candidate 2.1.360@"+baseA) ||
		!strings.Contains(task.Brief, "abc1234") || !strings.Contains(task.Brief, "--checkout /session/work/platform") {
		t.Fatalf("the vetting task is not as it should be: %+v", task)
	}
	// The same candidate reported again is not taken twice.
	if a = r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Vetting || len(r.tasks.made) != 1 {
		t.Fatalf("the same candidate is taken again: %+v", a)
	}
	// A verdict from another session is refused; one with a row missing too.
	r.tasks.sessions["s1"] = task.ID
	r.tasks.sessions["other"] = "t-other"
	g := Given{Candidate: cand.Key(), Rows: []Row{{Row: "check-skills.sh CONTEXT", Result: "pass"}, {Row: "check-cut.sh CONTEXT", Result: "pass"}}}
	if _, err := r.s.Vetted(ctx, "other", g); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a verdict from another session is not refused: %v", err)
	}
	if _, err := r.s.Vetted(ctx, "s1", Given{Candidate: cand.Key(), Rows: g.Rows[:1]}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a verdict missing a row is not refused: %v", err)
	}
	v, err := r.s.Vetted(ctx, "s1", g)
	if err != nil || !v.Pass || !v.Current {
		t.Fatalf("the verdict is not taken: %+v %v", v, err)
	}
	if _, err := r.s.Vetted(ctx, "s1", g); err == nil {
		t.Fatal("a second verdict is taken")
	}
	st, _ := r.s.State(ctx)
	if st.PromotedVersion() != "2.1.360" || st.Candidate.State != Promoted || st.Promoted.Image != cand.Image || len(r.warm) != 1 {
		t.Fatalf("a passed candidate is not promoted with the warm job started: %+v, warm %v", st, r.warm)
	}
	if p, _ := r.s.Promotion(ctx); p.Image != cand.Image {
		t.Fatalf("the warm job is not told the promoted build: %+v", p)
	}
}

func TestR1_AFailedCandidateIsHeldToldOnceAndNotTriedAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.report(t, "2.1.356", "2.1.356", nil)
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	r.report(t, "2.1.360", "2.1.356", cand)
	r.tasks.sessions["s1"] = r.tasks.made[0].ID
	v, err := r.s.Vetted(ctx, "s1", Given{Candidate: cand.Key(), Rows: []Row{{Row: "check-skills.sh CONTEXT", Result: "pass"},
		{Row: "check-cut.sh CONTEXT", Result: "fail", Tail: "step 3: the cut was not seen"}}})
	if err != nil || v.Pass {
		t.Fatalf("a failed verdict: %+v %v", v, err)
	}
	held := r.log.of(TypeHeld)
	if len(held) != 1 || !strings.Contains(string(held[0].Data), "the cut was not seen") || !strings.Contains(string(held[0].Data), `"by":"vetting"`) {
		t.Fatalf("the hold does not carry the failed row's tail: %v", held)
	}
	st, _ := r.s.State(ctx)
	if st.PromotedVersion() != "2.1.356" || st.Candidate.State != Held || len(r.warm) != 0 {
		t.Fatalf("a failed candidate moved warm: %+v", st)
	}
	// Reported again: not vetted again.
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Held || len(r.tasks.made) != 1 {
		t.Fatalf("a held candidate is taken again: %+v", a)
	}
	// A new agent image makes it a new candidate; so does a newer version.
	again := &Build{Version: "2.1.360", Image: image("2"), Base: baseB}
	if a := r.report(t, "2.1.360", "2.1.356", again); a.Candidate != Vetting || len(r.tasks.made) != 2 {
		t.Fatalf("a held version on a new agent image is not a new candidate: %+v", a)
	}
	newer := &Build{Version: "2.1.361", Image: image("3"), Base: baseB}
	if a := r.report(t, "2.1.361", "2.1.356", newer); a.Candidate != Vetting || len(r.tasks.made) != 3 {
		t.Fatalf("a newer version is not a new candidate: %+v", a)
	}
	if _, ok := r.tasks.ended[r.tasks.made[1].ID]; !ok || len(r.log.of(TypeEnded)) != 1 {
		t.Fatalf("the older candidate's vetting is not ended by a newer one: %v", r.tasks.ended)
	}
	// The ended one's verdict is recorded and not acted on.
	r.tasks.sessions["s2"] = r.tasks.made[1].ID
	v, err = r.s.Vetted(ctx, "s2", Given{Candidate: again.Key(), Rows: []Row{{Row: "check-skills.sh CONTEXT", Result: "pass"}, {Row: "check-cut.sh CONTEXT", Result: "pass"}}})
	if err != nil || v.Current {
		t.Fatalf("a verdict on an ended candidate: %+v %v", v, err)
	}
	if st, _ := r.s.State(ctx); st.PromotedVersion() != "2.1.356" || st.Candidate.Version != "2.1.361" {
		t.Fatalf("a verdict on an ended candidate is acted on: %+v", st)
	}
}

func TestR1_AVettingThatEndsWithNoVerdictHoldsTheCandidate(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.report(t, "2.1.356", "2.1.356", nil)
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	r.report(t, "2.1.360", "2.1.356", cand)
	if err := r.s.Tick(ctx); err != nil || len(r.log.of(TypeHeld)) != 0 {
		t.Fatalf("a vetting under way is held: %v", err)
	}
	r.tasks.states[r.tasks.made[0].ID] = "failed"
	if err := r.s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	held := r.log.of(TypeHeld)
	if len(held) != 1 || !strings.Contains(string(held[0].Data), "with no verdict") || !strings.Contains(string(held[0].Data), `"by":"dispatcher"`) {
		t.Fatalf("a vetting that ended with no verdict is not held: %v", held)
	}
	_ = r.s.Tick(ctx)
	if len(r.log.of(TypeHeld)) != 1 {
		t.Fatal("held twice")
	}
}

func TestR1_TheOwnerPromotesAndHoldsByHand(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.report(t, "2.1.356", "2.1.356", nil)
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	r.report(t, "2.1.360", "2.1.356", cand)
	if _, err := r.s.Hold(ctx, "2.1.356", "no"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the promoted version is held: %v", err)
	}
	if _, err := r.s.Hold(ctx, "2.1.360", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a hold with no why is taken: %v", err)
	}
	d, err := r.s.Hold(ctx, "2.1.360", "a regression the changelog names")
	if err != nil || d.By != ByOwner || d.Key != "" {
		t.Fatalf("the owner's hold: %+v %v", d, err)
	}
	if _, ok := r.tasks.ended[r.tasks.made[0].ID]; !ok {
		t.Fatal("the owner's hold does not end the vetting")
	}
	// Held on every agent image.
	if a := r.report(t, "2.1.360", "2.1.356", &Build{Version: "2.1.360", Image: image("2"), Base: baseB}); a.Candidate != Held || len(r.tasks.made) != 1 {
		t.Fatalf("the owner's hold does not hold the version on a new agent image: %+v", a)
	}
	// His promotion lifts it, takes the candidate's build, starts the warm job.
	d, err = r.s.Promote(ctx, "2.1.360", "checked by hand")
	if err != nil || d.Image != image("1") || len(r.warm) != 1 {
		t.Fatalf("the owner's promotion: %+v %v %v", d, err, r.warm)
	}
	st, _ := r.s.State(ctx)
	if st.PromotedVersion() != "2.1.360" || st.HeldFor(Build{Version: "2.1.360", Base: baseB}) != nil {
		t.Fatalf("the promotion does not lift the hold: %+v", st)
	}
	// Going back is a promotion of the version to go back to, with no build at hand.
	if d, err = r.s.Promote(ctx, "2.1.356", "back"); err != nil || d.Image != "" {
		t.Fatalf("a promotion back: %+v %v", d, err)
	}
	if _, err := r.s.Promote(ctx, "2.1.356", "again"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("promoting the promoted version is taken: %v", err)
	}
}

func TestR10_AGapOlderThanBehindAfterIsToldOnce(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.report(t, "2.1.356", "2.1.356", nil)
	// The channel moves ahead with no candidate taken (none built: say, the
	// installer failed).
	r.report(t, "2.1.360", "2.1.356", nil)
	st, _ := r.s.State(ctx)
	if !st.BehindSince.Equal(r.now) {
		t.Fatalf("behind since: %v", st.BehindSince)
	}
	r.now = r.now.Add(6 * 24 * time.Hour)
	r.report(t, "2.1.360", "2.1.356", nil)
	_ = r.s.Tick(ctx)
	if len(r.log.of(TypeBehind)) != 0 {
		t.Fatal("a gap younger than behindAfter is told")
	}
	// In vetting: not told.
	r.now = r.now.Add(2 * 24 * time.Hour)
	r.report(t, "2.1.360", "2.1.356", &Build{Version: "2.1.360", Image: image("1"), Base: baseA})
	_ = r.s.Tick(ctx)
	if len(r.log.of(TypeBehind)) != 0 {
		t.Fatal("a gap with a candidate in vetting is told")
	}
	r.tasks.states[r.tasks.made[0].ID] = "cancelled"
	_ = r.s.Tick(ctx)
	_ = r.s.Tick(ctx)
	if b := r.log.of(TypeBehind); len(b) != 1 || !strings.Contains(string(b[0].Data), `"held":"2.1.360"`) {
		t.Fatalf("the gap is not told once, with the held candidate: %v", b)
	}
	// Caught up: the gap ends; a later gap is told again.
	r.report(t, "2.1.360", "2.1.360", nil)
	if st, _ := r.s.State(ctx); !st.BehindSince.IsZero() {
		t.Fatalf("caught up, still behind: %+v", st.BehindSince)
	}
}

func TestParseConfig(t *testing.T) {
	if _, err := ParseConfig(`{"warmClass":"agent-warm"}`); err == nil {
		t.Fatal("no agent taken")
	}
	if _, err := ParseConfig(`{"agent":"lead"}`); err == nil {
		t.Fatal("no warm job taken")
	}
	if _, err := ParseConfig(`{"agent":"lead","warmClass":"w","rows":["rm -rf /"]}`); err == nil {
		t.Fatal("a row that is no check taken")
	}
	c, err := ParseConfig(`{"agent":"lead","warmClass":"w"}`)
	if err != nil || len(c.Rows) != len(DefaultRows) || c.Parallel != 2 || c.Tier != "check" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	if !Below("2.1.99", "2.1.356") || Below("2.1.356", "2.1.356") || Below("", "2.1.1") {
		t.Fatal("Below")
	}
}

// vetting is a rig with 2.1.356 promoted and 2.1.360 in vetting, session
// s1 of its task.
func vetting(t *testing.T) (*rig, *Build, string) {
	t.Helper()
	r := newRig(t)
	r.report(t, "2.1.356", "2.1.356", nil)
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	r.report(t, "2.1.360", "2.1.356", cand)
	task := TaskID(*cand, 1)
	r.tasks.sessions["s1"] = task
	return r, cand, task
}

func given(b *Build, cut string) Given {
	return Given{Candidate: b.Key(), Rows: []Row{{Row: "check-skills.sh CONTEXT", Result: "pass"}, {Row: "check-cut.sh CONTEXT", Result: cut}}}
}

func (r *rig) tick(t *testing.T) State {
	t.Helper()
	if err := r.s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r.state(t)
}

// state is the service's, which is to be the one a dispatcher started now
// reads from the log.
func (r *rig) state(t *testing.T) State {
	t.Helper()
	st, err := r.s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	again, err := (&Service{Log: r.log, Tasks: r.tasks, Config: r.s.Config, Now: r.s.Now}).State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st, again) {
		t.Fatalf("after a restart the state is another:\n%+v\n%+v", st, again)
	}
	return st
}

// A verdict recorded whose promotion or hold was not (the dispatcher
// stopped between the two) is decided from, by the verdict given again or
// by Tick, once.
func TestR1_AVerdictWithNoDecisionIsDecidedFrom(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		cut, typ, state string
		again           bool
	}{{"pass", TypePromoted, Promoted, false}, {"pass", TypePromoted, Promoted, true}, {"fail", TypeHeld, Held, false}, {"fail", TypeHeld, Held, true}} {
		r, cand, _ := vetting(t)
		r.log.fail = c.typ
		if _, err := r.s.Vetted(ctx, "s1", given(cand, c.cut)); err == nil {
			t.Fatal("a decision that was not written is not said")
		}
		if err := r.s.Tick(ctx); err == nil {
			t.Fatal("a decision not written is not said by Tick")
		}
		r.log.fail = ""
		if c.again {
			// The rows of the first verdict stand, whatever the second says.
			v, err := r.s.Vetted(ctx, "s1", given(cand, "skipped"))
			if err != nil || v.Pass != (c.cut == "pass") {
				t.Fatalf("the verdict given again: %+v %v", v, err)
			}
		}
		st := r.tick(t)
		r.tick(t)
		if st.Candidate.State != c.state || st.Candidate.Decision.By != ByVetting || len(r.log.of(c.typ)) != 1 || len(r.log.of(TypeVetted)) != 1 {
			t.Fatalf("%+v: not decided once from the verdict: %+v", c, st.Candidate)
		}
		if want := c.cut == "pass"; (len(r.warm) == 1) != want {
			t.Fatalf("%+v: the warm job: %v", c, r.warm)
		}
		if _, err := r.s.Vetted(ctx, "s1", given(cand, c.cut)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("a verdict on a decided candidate: %v", err)
		}
	}
}

// A vetting past its deadline, or whose task waits for the owner, is held
// and its task ended.
func TestR1_AVettingPastItsDeadlineOrEscalatedIsHeld(t *testing.T) {
	r, _, task := vetting(t)
	r.now = r.now.Add(6*time.Hour + overdueGrace)
	if st := r.tick(t); st.Candidate.State != Vetting {
		t.Fatalf("held before the deadline and its grace: %+v", st.Candidate)
	}
	r.now = r.now.Add(time.Minute)
	st := r.tick(t)
	if d := st.Candidate.Decision; st.Candidate.State != Held || d.By != ByDispatcher || !strings.Contains(d.Why, "past its deadline (6h)") {
		t.Fatalf("a vetting past its deadline is not held: %+v", st.Candidate)
	}
	if r.tasks.ended[task] == "" {
		t.Fatal("the overdue task is not ended")
	}
	r, _, task = vetting(t)
	r.tasks.states[task] = "escalated"
	st = r.tick(t)
	if d := st.Candidate.Decision; st.Candidate.State != Held || d.By != ByDispatcher || !strings.Contains(d.Why, "escalated") || r.tasks.ended[task] == "" {
		t.Fatalf("an escalated vetting is not held, its task ended: %+v", st.Candidate)
	}
	r.tick(t)
	if len(r.log.of(TypeHeld)) != 1 {
		t.Fatal("held twice")
	}
}

// A candidate recorded whose task was never made has it made by Tick, by
// the same ID; one that cannot be made is held after a few tries, and the
// hold is tried again where it is not written.
func TestR1_ACandidateWithNoTaskHasItMade(t *testing.T) {
	cand := &Build{Version: "2.1.360", Image: image("1"), Base: baseA}
	r := newRig(t)
	r.report(t, "2.1.356", "2.1.356", nil)
	r.tasks.fail = errors.New("the database is away")
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Vetting || !strings.Contains(a.Why, "tried again") {
		t.Fatalf("a candidate whose task was not made: %+v", a)
	}
	r.tick(t)
	r.tasks.fail = nil
	// As after a restart: only the log says there is a candidate.
	r.s = &Service{Log: r.log, Tasks: r.tasks, Config: r.s.Config, Now: r.s.Now}
	r.tick(t)
	st := r.tick(t)
	if len(r.tasks.made) != 1 || r.tasks.made[0].ID != st.Candidate.Task || st.Candidate.State != Vetting ||
		!r.tasks.made[0].Deadline.Equal(st.Candidate.At.Add(6*time.Hour)) {
		t.Fatalf("the task is not made once, by its ID: %+v %+v", r.tasks.made, st.Candidate)
	}

	r = newRig(t)
	r.report(t, "2.1.356", "2.1.356", nil)
	r.tasks.fail = errors.New("no such agent")
	r.report(t, "2.1.360", "2.1.356", cand)
	for range makeTries - 2 {
		if st := r.tick(t); st.Candidate.State != Vetting {
			t.Fatalf("held before its tries: %+v", st.Candidate)
		}
	}
	r.log.fail = TypeHeld
	if err := r.s.Tick(context.Background()); err == nil {
		t.Fatal("a hold that was not written is not said")
	}
	r.log.fail = ""
	if st := r.tick(t); st.Candidate.State != Held || !strings.Contains(st.Candidate.Decision.Why, "no such agent") {
		t.Fatalf("a task that cannot be made does not hold the candidate: %+v", st.Candidate)
	}

	// Found late (the dispatcher was away): ended, and taken anew.
	r = newRig(t)
	r.report(t, "2.1.356", "2.1.356", nil)
	r.tasks.fail = errors.New("the database is away")
	r.report(t, "2.1.360", "2.1.356", cand)
	r.tasks.fail = nil
	r.now = r.now.Add(5 * time.Hour)
	if st := r.tick(t); st.Candidate.State != Ended || len(r.tasks.made) != 0 {
		t.Fatalf("a task never made is made with little of its time left: %+v", st.Candidate)
	}
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Vetting || len(r.tasks.made) != 1 || r.tasks.made[0].ID != TaskID(*cand, 2) {
		t.Fatalf("it is not taken anew: %+v %+v", a, r.tasks.made)
	}
}

// A release the channel takes back while it is in vetting is not promoted
// by its pass; one whose build failed this time, or a run that did not
// read the channel, takes nothing back.
func TestR1_AWithdrawnCandidateIsNotPromoted(t *testing.T) {
	ctx := context.Background()
	r, cand, task := vetting(t)
	r.report(t, "2.1.360", "2.1.356", nil) // its build failed this time
	if _, err := r.s.Reported(ctx, Report{Channel: "stable", Base: baseA, Warm: Build{Version: "2.1.356", Base: baseA}}); err != nil {
		t.Fatal(err)
	}
	if st := r.tick(t); st.Candidate.State != Vetting {
		t.Fatalf("a candidate still named is ended: %+v", st.Candidate)
	}
	r.report(t, "2.1.356", "2.1.356", nil)
	st := r.state(t)
	if st.Candidate.State != Ended || !strings.Contains(st.Candidate.Ended.Why, "no longer names it") || r.tasks.ended[task] == "" {
		t.Fatalf("a withdrawn candidate's vetting goes on: %+v", st.Candidate)
	}
	v, err := r.s.Vetted(ctx, "s1", given(cand, "pass"))
	if err != nil || v.Current {
		t.Fatalf("its verdict: %+v %v", v, err)
	}
	if st := r.tick(t); st.PromotedVersion() != "2.1.356" || len(r.warm) != 0 {
		t.Fatalf("a withdrawn release is promoted: %+v", st)
	}
	// Named again: a candidate again.
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Vetting || len(r.tasks.made) != 2 {
		t.Fatalf("named again: %+v", a)
	}

	// The channel goes back to a held version: the one in vetting is
	// withdrawn too.
	r, cand, task = vetting(t)
	r.tasks.states[task] = "failed"
	r.tick(t)
	newer := &Build{Version: "2.1.361", Image: image("2"), Base: baseA}
	r.report(t, "2.1.361", "2.1.356", newer)
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Held {
		t.Fatalf("a held version: %+v", a)
	}
	if st := r.state(t); st.Candidate.Version != "2.1.361" || st.Candidate.State != Ended {
		t.Fatalf("the newer one's vetting goes on: %+v", st.Candidate)
	}

	// Where its end could not be written, Tick ends it; and a verdict
	// before that is not acted on.
	r, cand, _ = vetting(t)
	r.log.fail = TypeEnded
	r.report(t, "2.1.356", "2.1.356", nil)
	r.log.fail = ""
	if v, err := r.s.Vetted(ctx, "s1", given(cand, "pass")); err != nil || v.Current {
		t.Fatalf("a verdict on a withdrawn candidate: %+v %v", v, err)
	}
	if st := r.tick(t); st.Candidate.State != Ended || st.PromotedVersion() != "2.1.356" {
		t.Fatalf("Tick does not end it: %+v", st.Candidate)
	}
}

// A run that read the channel before the latest one that reported is
// recorded and changes nothing.
func TestR10_AStaleReportChangesNothing(t *testing.T) {
	ctx := context.Background()
	r, cand, _ := vetting(t)
	since := r.state(t).BehindSince
	if since.IsZero() {
		t.Fatal("not behind")
	}
	read := r.now.Add(-20 * time.Minute)
	r.now = r.now.Add(time.Minute)
	for _, rep := range []Report{
		{ChannelVersion: "2.1.356", Target: "2.1.356"},
		{ChannelVersion: "2.1.358", Target: "2.1.358", Candidate: &Build{Version: "2.1.358", Image: image("3"), Base: baseA}},
	} {
		rep.Channel, rep.Base, rep.Warm, rep.At = "stable", baseA, Build{Version: "2.1.356", Base: baseA}, read
		a, err := r.s.Reported(ctx, rep)
		if err != nil || rep.Candidate != nil && a.Candidate != Stale {
			t.Fatalf("%+v %v", a, err)
		}
	}
	st := r.tick(t)
	if st.Candidate.Key != cand.Key() || st.Candidate.State != Vetting || !st.BehindSince.Equal(since) || st.Report.ChannelVersion != "2.1.360" || len(r.tasks.made) != 1 {
		t.Fatalf("a stale report changed the state: %+v", st)
	}
	if len(r.log.of(TypeReport)) != 4 {
		t.Fatal("a stale report is not recorded")
	}
	// A time yet to come is the report's arrival, so the next is not stale.
	if _, err := r.s.Reported(ctx, Report{Channel: "stable", ChannelVersion: "2.1.360", Target: "2.1.360", At: r.now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); !st.Report.At.Equal(r.now) {
		t.Fatalf("a time yet to come is taken: %v", st.Report.At)
	}
}

// The owner's promotion of another version over the one promoted sets that
// one aside: not vetted again on the same agent image, until the owner
// promotes it; a newer version is a candidate as before.
func TestR1_AVersionTheOwnerReplacedIsSetAside(t *testing.T) {
	ctx := context.Background()
	r, cand, _ := vetting(t)
	if _, err := r.s.Vetted(ctx, "s1", given(cand, "pass")); err != nil {
		t.Fatal(err)
	}
	r.report(t, "2.1.360", "2.1.360", nil)
	r.now = r.now.Add(time.Hour)
	if _, err := r.s.Promote(ctx, "2.1.356", "a regression"); err != nil {
		t.Fatal(err)
	}
	a := r.report(t, "2.1.360", "2.1.356", cand)
	st := r.state(t)
	if a.Candidate != SetAside || !strings.Contains(a.Why, "a regression") || len(r.tasks.made) != 1 || st.PromotedVersion() != "2.1.356" ||
		st.Candidate.State != SetAside || st.Candidate.Decision.Version != "2.1.356" {
		t.Fatalf("the version gone back from: %+v %+v", a, st.Candidate)
	}
	r.now = r.now.Add(8 * 24 * time.Hour)
	r.report(t, "2.1.360", "2.1.356", cand)
	r.tick(t)
	if b := r.log.of(TypeBehind); len(b) != 1 || !strings.Contains(string(b[0].Data), `"aside":"2.1.360"`) {
		t.Fatalf("the gap does not say it was set aside: %v", b)
	}
	// Another agent image makes it a candidate, as a held one.
	if a := r.report(t, "2.1.360", "2.1.356", &Build{Version: "2.1.360", Image: image("4"), Base: baseB}); a.Candidate != Vetting {
		t.Fatalf("on another agent image: %+v", a)
	}
	if a := r.report(t, "2.1.361", "2.1.356", &Build{Version: "2.1.361", Image: image("5"), Base: baseA}); a.Candidate != Vetting {
		t.Fatalf("a newer version: %+v", a)
	}
	// The owner's promotion of it lifts it (and sets the other aside).
	if _, err := r.s.Promote(ctx, "2.1.360", "it was not that"); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t); st.AsideFor(*cand) != nil || st.AsideFor(Build{Version: "2.1.356", Base: baseA}) == nil {
		t.Fatalf("after its promotion: %+v", st.Asides)
	}

	// The version adopted at the first report, too, with no candidate.
	r = newRig(t)
	r.report(t, "2.1.360", "2.1.360", nil)
	if _, err := r.s.Promote(ctx, "2.1.356", "back"); err != nil {
		t.Fatal(err)
	}
	if a := r.report(t, "2.1.360", "2.1.356", cand); a.Candidate != SetAside || len(r.tasks.made) != 0 {
		t.Fatalf("an adopted version gone back from: %+v", a)
	}
}

// A session that finishes its task before its verdict lands is ordinary: a
// pass still promotes, though the candidate was held for want of it; not
// where the owner, or the channel, has said otherwise since.
func TestR1_APassAfterTheTaskWasDoneStillPromotes(t *testing.T) {
	ctx := context.Background()
	late := func(t *testing.T, between func(r *rig)) (*rig, Verdict) {
		r, cand, task := vetting(t)
		r.tasks.states[task] = "done"
		if st := r.tick(t); st.Candidate.State != Held || st.Candidate.Decision.By != ByDispatcher {
			t.Fatalf("not held for want of a verdict: %+v", st.Candidate)
		}
		r.now = r.now.Add(time.Minute)
		if between != nil {
			between(r)
		}
		v, err := r.s.Vetted(ctx, "s1", given(cand, "pass"))
		if err != nil {
			t.Fatal(err)
		}
		return r, v
	}
	r, v := late(t, nil)
	st := r.tick(t)
	if !v.Current || st.PromotedVersion() != "2.1.360" || st.Candidate.State != Promoted || len(st.Holds) != 0 || len(r.warm) != 1 {
		t.Fatalf("a late pass is not acted on: %+v %+v", v, st)
	}
	for name, between := range map[string]func(r *rig){
		"held by the owner":      func(r *rig) { _, _ = r.s.Hold(ctx, "2.1.360", "no") },
		"another promoted":       func(r *rig) { _, _ = r.s.Promote(ctx, "2.1.361", "mine") },
		"withdrawn":              func(r *rig) { r.report(t, "2.1.356", "2.1.356", nil) },
		"the task was cancelled": func(r *rig) { r.tasks.states[TaskID(Build{Version: "2.1.360", Base: baseA}, 1)] = "cancelled" },
	} {
		r, v := late(t, between)
		if st := r.tick(t); v.Current || st.PromotedVersion() == "2.1.360" {
			t.Errorf("%s: a late pass is acted on: %+v", name, st)
		}
	}
	// The promotion not written: Tick writes it.
	r, cand, task := vetting(t)
	r.tasks.states[task] = "done"
	r.tick(t)
	r.log.fail = TypePromoted
	if _, err := r.s.Vetted(ctx, "s1", given(cand, "pass")); err == nil {
		t.Fatal("not said")
	}
	r.log.fail = ""
	if st := r.tick(t); st.PromotedVersion() != "2.1.360" {
		t.Fatalf("a late pass recorded is not decided from: %+v", st)
	}
	// A late fail leaves the hold as it is, told once.
	r, cand, task = vetting(t)
	r.tasks.states[task] = "done"
	r.tick(t)
	if v, err := r.s.Vetted(ctx, "s1", given(cand, "fail")); err != nil || v.Current || len(r.log.of(TypeHeld)) != 1 {
		t.Fatalf("a late fail: %+v %v", v, err)
	}
}

// A verdict from a task cancelled or failed is recorded only.
func TestR1_AVerdictOfACancelledTaskIsRecordedOnly(t *testing.T) {
	for _, state := range []string{"cancelled", "failed"} {
		r, cand, task := vetting(t)
		r.tasks.states[task] = state
		v, err := r.s.Vetted(context.Background(), "s1", given(cand, "pass"))
		if err != nil || v.Current || len(r.log.of(TypeVetted)) != 1 {
			t.Fatalf("%s: %+v %v", state, v, err)
		}
		st := r.tick(t)
		if st.PromotedVersion() != "2.1.356" || st.Candidate.State != Held || !strings.Contains(st.Candidate.Decision.Why, "recorded only") {
			t.Fatalf("%s: %+v", state, st.Candidate)
		}
	}
}

// A gap told is written once, and says what stands in the way.
func TestR10_AGapToldIsNotWrittenAgain(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.report(t, "2.1.356", "2.1.356", nil)
	if _, err := r.s.Hold(ctx, "2.1.360", "mine"); err != nil {
		t.Fatal(err)
	}
	r.report(t, "2.1.360", "2.1.356", nil)
	r.now = r.now.Add(8 * 24 * time.Hour)
	st := r.tick(t)
	if st.Told == nil || st.Told.Held != "2.1.360" {
		t.Fatalf("the gap does not say the owner's hold of the channel's version: %+v", st.Told)
	}
	r.log.fail = TypeBehind // any write of it would now be an error
	r.now = r.now.Add(time.Minute)
	r.tick(t)

	// Promoted, and the warm job has not moved the tag.
	r2, cand, _ := vetting(t)
	if _, err := r2.s.Vetted(ctx, "s1", given(cand, "pass")); err != nil {
		t.Fatal(err)
	}
	r2.now = r2.now.Add(8 * 24 * time.Hour)
	if st := r2.tick(t); st.Told == nil || st.Told.Unmoved != "2.1.360" {
		t.Fatalf("the gap does not say the promotion not carried out: %+v", st.Told)
	}
}
