package harnessvet

import (
	"context"
	"errors"
	"os"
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
}

func (l *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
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
	// A task that could not be made holds it at once.
	r2 := newRig(t)
	r2.tasks.fail = errors.New("no such agent")
	r2.report(t, "2.1.356", "2.1.356", nil)
	if a := r2.report(t, "2.1.360", "2.1.356", cand); a.Candidate != Held {
		t.Fatalf("a candidate whose task could not be made is not held: %+v", a)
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
