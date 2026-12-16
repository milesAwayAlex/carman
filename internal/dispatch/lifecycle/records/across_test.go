package records

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// admitting is a Starter that stops pods and says which tiers its agents'
// pods would refuse, as the runner does (Admitter).
type admitting struct {
	stopping
	refuse map[string]error
}

func (a *admitting) AdmitsTier(_ context.Context, agent, tier string, _ harness.Kind) error {
	return a.refuse[agent+"/"+tier]
}

// acrossService is a service with tiers on both harnesses.
func acrossService(t *testing.T) (*Service, *Memory, *clock, *told, *admitting) {
	t.Helper()
	s, m, c, tl := newService(t)
	s.MaxLive = 100
	s.Tiers = modeltier.Set{"work": {Model: "opus", Effort: "high"}, "hard": {Model: "fable", Effort: "high"},
		"work-codex": {Model: "gpt-6.3-astra", Effort: "medium", Harness: "codex"}}
	s.Strong = func(model string) bool { return model == "fable" }
	st := &admitting{stopping: stopping{starter: starter{s: s}}, refuse: map[string]error{}}
	s.Starter = st
	return s, m, c, tl, st
}

// M8, R6 (ADR 0148, decision 12): a hand-over names the next session's
// tier, whose harness it starts on, afresh, with the volume; the task runs
// on that tier from then; and back, the same way. The hand-over's record
// and event say the tier, its harness and the one before.
func TestM8AHandoverNamesTheNextSessionsTier(t *testing.T) {
	s, m, _, _, _ := acrossService(t)
	ctx := context.Background()
	pa := agent("platform")
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "x", Done: "d", Agent: "platform", Tier: "work"}))
	first := running(t, s, tk, "vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: A. Left: B.", "work-codex"))
	if tk.State != Open || len(tk.Sessions) != 2 || tk.Model != "gpt-6.3-astra" || tk.TierAsked != "work-codex" || tk.HarnessName != "codex" || tk.Effort != "medium" {
		t.Fatalf("the task after a hand-over to work-codex: %+v", tk)
	}
	h := tk.Handovers[0]
	if h.Tier != "work-codex" || h.Model != "gpt-6.3-astra" || h.Effort != "medium" || h.Harness != "codex" || h.Before != "claude" || h.Volume != "vol-1" || h.Why != ByOwn {
		t.Fatalf("the hand-over: %+v", h)
	}
	next := must[Session](t)(func() (Session, error) { ss, _, err := s.Session(ctx, tk.Sessions[1]); return ss, err }())
	p := next.Profile
	if p.Model != "gpt-6.3-astra" || p.Effort != "medium" || p.TierAsked != "work-codex" || p.TierAnswered != "work-codex" || p.HarnessName != "codex" ||
		p.Image != "agent@sha256:1" || next.Volume != "vol-1" {
		t.Fatalf("the next session: %+v %+v", next, p)
	}
	var ev string
	for _, e := range m.Events() {
		if e.Type == TaskHandover {
			ev = string(e.Data)
		}
	}
	for _, w := range []string{`"tier":"work-codex"`, `"harness_name":"codex"`, `"before":"claude"`, `"across":true`} {
		if !strings.Contains(ev, w) {
			t.Fatalf("the hand-over's event has no %s: %s", w, ev)
		}
	}
	// Back, by an ordinary hand-over naming the first harness's tier.
	running(t, s, tk, "vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, next.ID, tk.ID, "Done: B.", "work"))
	third, _, _ := s.Session(ctx, tk.Sessions[2])
	if third.Profile.HarnessName != "claude" || third.Profile.Model != "opus" || tk.HarnessName != "claude" || tk.Handovers[1].Before != "codex" || third.Volume != "vol-1" {
		t.Fatalf("back on the first harness: %+v, task %+v", third.Profile, tk)
	}
	// A hand-over that names none keeps the profile, as before.
	running(t, s, tk, "vol-1")
	tk = must[Task](t)(s.Handover(ctx, pa, third.ID, tk.ID, "Done: C.", ""))
	fourth, _, _ := s.Session(ctx, tk.Sessions[3])
	if fourth.Profile.HarnessName != "claude" || fourth.Profile.TierAsked != "work" || tk.Handovers[2].Tier != "" {
		t.Fatalf("a hand-over naming no tier: %+v %+v", fourth.Profile, tk.Handovers[2])
	}
}

// M8, R6: what a hand-over may not name is refused before the session
// ends: a tier the installation has not, a kind of start not built on its
// harness (decision 1's list: an attended agent's), the strongest model's
// tier by a session whose task is not on it, and a tier the agent's pods
// would refuse (decision 9, the runner's word).
func TestM8AHandoverToATierItMayNotIsRefusedFirst(t *testing.T) {
	s, _, _, _, st := acrossService(t)
	ctx := context.Background()
	pa := agent("platform")
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "x", Done: "d", Agent: "platform", Tier: "work"}))
	first := running(t, s, tk, "vol-1")
	st.refuse["platform/work-codex"] = errors.New("harness codex: auto mode needs Codex's sandbox")
	for _, c := range []struct{ tier, want string }{
		{"nope", "no tier nope"},
		{"hard", "only the owner moves a task to"},
		{"work-codex", "do not start on tier work-codex: harness codex: auto mode"},
	} {
		if _, err := s.Handover(ctx, pa, first.ID, tk.ID, "Done: A.", c.tier); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("a hand-over to %s: %v, want %q", c.tier, err, c.want)
		}
	}
	if ss, _, _ := s.Session(ctx, first.ID); !ss.Ended.IsZero() {
		t.Fatalf("a refused hand-over ended the session: %+v", ss)
	}
}

// M8, R6 (ADR 0148, decision 12): a move ends a task's session, in its
// turn too (its pod stopped), and starts the next on the tier named with a
// hand-over the platform made from the records (its progress lines, the
// last hand-over, how its last turn failed), which says it made it; an
// escalated task goes on open. By the owner, his machine, its parent's
// session or the session that made it, with words why; not by its own
// session, which hands over, nor anyone else.
func TestM8AMoveStartsTheNextSessionOnTheTierNamed(t *testing.T) {
	s, m, _, _, st := acrossService(t)
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Tier: "work", Budget: 100_000}))
	rs := running(t, s, root, "vol-r")
	tk := must[Task](t)(child(t, s, root, "moved", NewTask{Tier: "work"}))
	first := running(t, s, tk, "vol-1")
	must[Task](t)(s.Progress(ctx, pa, first.ID, tk.ID, "begun"))
	must[Task](t)(s.Progress(ctx, pa, first.ID, tk.ID, "half way"))
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: the start. Left: the rest.", ""))
	second := tk.Sessions[1]
	running(t, s, tk, "vol-1")
	inTurn(t, s, second)
	must[Session](t)(s.SessionEvent(ctx, second, "idle", nil, func(x *Session) error {
		x.TurnError, x.TurnLimited = "API Error: 429 rate_limit_error", true
		return nil
	}))
	inTurn(t, s, second)
	must[Task](t)(s.SetStateAs(ctx, "dispatcher", tk.ID, Escalated, "its turns failed"))

	for _, c := range []struct {
		who     message.Caller
		session string
		why     string
		want    error
		words   string
	}{
		{pa, second, "x", ErrForbidden, "hands it over, naming the tier"},
		{agent("other"), "", "x", ErrForbidden, ""},
		{owner, "", "  ", ErrInvalid, "says why"},
		{owner, "", "x", ErrInvalid, "no tier nope"},
	} {
		tier := "work-codex"
		if strings.Contains(c.words, "nope") {
			tier = "nope"
		}
		if _, err := s.Move(ctx, c.who, c.session, tk.ID, tier, c.why); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.words) {
			t.Fatalf("a move by %+v: %v, want %v %q", c.who, err, c.want, c.words)
		}
	}
	// Its parent's session moves it.
	tk = must[Task](t)(s.Move(ctx, pa, rs.ID, tk.ID, "work-codex", "the first provider refuses every account"))
	if tk.State != Open || tk.Waits != "" || len(tk.Sessions) != 3 || tk.HarnessName != "codex" {
		t.Fatalf("the task after the move: %+v", tk)
	}
	h := tk.Handovers[1]
	if h.Why != ByMove || h.By != "agent/platform" || h.From != second || h.To != tk.Sessions[2] || h.Tier != "work-codex" || h.Harness != "codex" || h.Before != "claude" || h.Volume != "vol-1" {
		t.Fatalf("the move's hand-over: %+v", h)
	}
	for _, w := range []string{
		"The platform moved this task from session " + second + " (harness claude, tier work, model opus) to a session on tier work-codex (harness codex, model gpt-6.3-astra), at the word of agent/platform: the first provider refuses every account",
		"did not write this hand-over", "What was only in that session's context is lost",
		"Its last turn failed: API Error: 429 rate_limit_error",
		"The task was escalated when it was moved: its turns failed",
		"The task's progress lines, oldest first:\n- 2026-12-05T08:00:00Z begun\n- 2026-12-05T08:00:00Z half way",
		"The task's last hand-over, from session " + first.ID + " (own, by agent/platform", "Done: the start. Left: the rest.",
	} {
		if !strings.Contains(h.Text, w) {
			t.Fatalf("the made hand-over has no %q:\n%s", w, h.Text)
		}
	}
	old, _, _ := s.Session(ctx, second)
	if old.Ended.IsZero() || !strings.Contains(old.EndReason, "moved to tier work-codex by agent/platform") || old.PassedTo != tk.Sessions[2] {
		t.Fatalf("the moved session: %+v", old)
	}
	if got := st.got(); len(got) != 1 || got[0] != second {
		t.Fatalf("stopped %v, want the moved session's pod", got)
	}
	next, _, _ := s.Session(ctx, tk.Sessions[2])
	if next.Profile.HarnessName != "codex" || next.Volume != "vol-1" {
		t.Fatalf("the next session: %+v", next)
	}
	var ev string
	for _, e := range m.Events() {
		if e.Type == TaskHandover {
			ev = string(e.Data)
		}
	}
	for _, w := range []string{`"why":"move"`, `"made":true`, `"in_turn":true`, `"across":true`} {
		if !strings.Contains(ev, w) {
			t.Fatalf("the move's event has no %s: %s", w, ev)
		}
	}
	// The owner moves it back; a task with no live session is not moved.
	running(t, s, tk, "vol-1")
	tk = must[Task](t)(s.Move(ctx, owner, "", tk.ID, "work", "back"))
	if last, _, _ := s.Session(ctx, latest(tk)); last.Profile.HarnessName != "claude" || tk.Handovers[2].Before != "codex" {
		t.Fatalf("moved back: %+v", last.Profile)
	}
	done := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "y", Done: "d", Agent: "platform"}))
	must[Session](t)(s.SessionEvent(ctx, done.Sessions[0], "ended", nil, func(x *Session) error { x.Ended = time.Now(); return nil }))
	if _, err := s.Move(ctx, owner, "", done.ID, "work-codex", "x"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no live session") {
		t.Fatalf("a task with no live session moved: %v", err)
	}
}

// M8, R6: the session that made an agent's top-level task moves it; the
// owner moves one to the strongest tier, a session does not; an owner's
// conversation is not moved.
func TestM8AWhoMovesATask(t *testing.T) {
	s, _, _, _, _ := acrossService(t)
	ctx := context.Background()
	lead := top(t, s, owner, "lead")
	ls := running(t, s, lead, "vol-l")
	made := must[Task](t)(s.Create(ctx, agent("platform"), NewTask{Title: "made", Done: "d", Agent: "platform", Top: true, Session: ls.ID, Tier: "work"}))
	running(t, s, made, "vol-m")
	if _, err := s.Move(ctx, agent("platform"), ls.ID, made.ID, "hard", "x"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "strongest") {
		t.Fatalf("a session moving a task to the strongest tier: %v", err)
	}
	made = must[Task](t)(s.Move(ctx, agent("platform"), ls.ID, made.ID, "work-codex", "its maker moves it"))
	running(t, s, made, "vol-m")
	made = must[Task](t)(s.Move(ctx, owner, "", made.ID, "hard", "the owner's word"))
	if made.Model != "fable" || made.TierAsked != "hard" {
		t.Fatalf("moved to the strongest by the owner: %+v", made)
	}
	// The owner's conversation (ADR 0118) is not moved.
	a := aideService(t)
	a.Tiers = s.Tiers
	conv, _ := conversationIn(t, a, "plan")
	if _, err := a.Move(ctx, owner, "", conv.ID, "work", "x"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not moved") {
		t.Fatalf("an owner's conversation moved: %v", err)
	}
}

// M8, R7: a move of a task its budget holds hands over and holds it, as a
// hand-over at the limit does; the owner's extension starts the next
// session on the tier the move named.
func TestM8AMovedAtALimitGoesOnOnTheTierNamedWhenExtended(t *testing.T) {
	s, _, _, tl, _ := acrossService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Tier: "work", Budget: 1000}))
	first := running(t, s, tk, "vol-1")
	spend(t, s, first.ID, 1200)
	tk = must[Task](t)(s.Move(ctx, owner, "", tk.ID, "work-codex", "refused"))
	if tk.State != Escalated || len(tk.Sessions) != 1 || tk.Handovers[0].To != "" || tk.Handovers[0].Tier != "work-codex" {
		t.Fatalf("moved at its budget: %+v", tk)
	}
	// The owner is told the hand-over is the platform's, not the session's.
	tl.mu.Lock()
	said := strings.Join(tl.msgs, "\n")
	tl.mu.Unlock()
	if !strings.Contains(said, "Its session was ended by a move owner made; the hand-over is the platform's") || strings.Contains(said, "wrapped up and wrote") {
		t.Fatalf("the hold told as: %s", said)
	}
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 5000, time.Time{}))
	if len(tk.Sessions) != 2 {
		t.Fatalf("extended: %+v", tk)
	}
	next, _, _ := s.Session(ctx, tk.Sessions[1])
	if next.Profile.HarnessName != "codex" || next.Profile.Model != "gpt-6.3-astra" || next.Volume != "vol-1" {
		t.Fatalf("the next session after the extension: %+v", next)
	}
}

// R1: a task keeps its latest progress lines, at most ProgressKept, for a
// hand-over the platform makes.
func TestATaskKeepsItsLatestProgressLines(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	for i := range ProgressKept + 5 {
		tk = must[Task](t)(s.Progress(ctx, owner, "", tk.ID, fmt.Sprintf("line %d", i)))
	}
	if n := len(tk.ProgressLines); n != ProgressKept || tk.ProgressLines[0].Line != "line 5" || tk.ProgressLines[n-1].Line != tk.Progress {
		t.Fatalf("progress lines: %+v", tk.ProgressLines)
	}
}

// M8, R7: a session's moves count toward the cap of hand-overs and are
// held at it, as hand-overs are; the owner's are not; a decision child is
// moved by the owner alone.
func TestM8ASessionsMovesAreCapped(t *testing.T) {
	s, _, _, _, _ := acrossService(t)
	s.MaxHandovers = 2
	s.Strongest = "fable"
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Tier: "work", Budget: 100_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "moved about", NewTask{Tier: "work"}))
	tiers := []string{"work-codex", "work"}
	for i := range 2 {
		running(t, s, k, "vol-k")
		k = must[Task](t)(s.Move(ctx, pa, rs.ID, k.ID, tiers[i%2], "again"))
		if k.State != Open || len(k.Sessions) != i+2 {
			t.Fatalf("move %d: %+v", i+1, k)
		}
	}
	running(t, s, k, "vol-k")
	k = must[Task](t)(s.Move(ctx, pa, rs.ID, k.ID, "work-codex", "once more"))
	if k.State == Open || len(k.Sessions) != 3 || k.Handovers[2].To != "" {
		t.Fatalf("a session's third move past a cap of two: %+v", k)
	}
	// The owner's move is not held.
	o := top(t, s, owner, "the owner's")
	for range 3 {
		running(t, s, o, "vol-o")
		o = must[Task](t)(s.Move(ctx, owner, "", o.ID, "work-codex", "his word"))
	}
	if o.State != Open || len(o.Sessions) != 4 {
		t.Fatalf("the owner's moves: %+v", o)
	}
	d := must[Task](t)(child(t, s, root, "DECIDE: x", NewTask{Decide: true, Brief: "data"}))
	running(t, s, d, "vol-d")
	if _, err := s.Move(ctx, pa, rs.ID, d.ID, "work", "cheaper"); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "decision child") {
		t.Fatalf("a decision child moved by its parent's session: %v", err)
	}
}

// M8, R7 (hard review M1): a child moved while its parent's budget holds
// the tree is held at that limit, as a hand-over is; the parent's
// extension starts its next session, on the tier the move named.
func TestM8AMovedUnderAnAncestorsLimitGoesOnWhenTheAncestorIsExtended(t *testing.T) {
	for _, how := range []string{"handover", "move"} {
		s, _, _, _, _ := acrossService(t)
		ctx := context.Background()
		pa := agent("platform")
		p := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "p", Done: "d", Agent: "platform", Tier: "work", Budget: 1000}))
		ps := running(t, s, p, "vol-p")
		k := must[Task](t)(child(t, s, p, "k", NewTask{Tier: "work"}))
		ks := running(t, s, k, "vol-k")
		spend(t, s, ps.ID, 1200)
		if how == "move" {
			k = must[Task](t)(s.Move(ctx, owner, "", k.ID, "work-codex", "refused"))
		} else {
			if _, _, err := s.Handovers(ctx); err != nil {
				t.Fatal(err)
			}
			k = must[Task](t)(s.Handover(ctx, pa, ks.ID, k.ID, "Done: A.", "work-codex"))
		}
		if len(k.Sessions) != 1 || k.Handovers[0].To != "" {
			t.Fatalf("%s: not held: %+v", how, k)
		}
		if how == "move" && k.Handovers[0].HeldAt != ByBudget {
			t.Fatalf("the move's limit is not on record: %+v", k.Handovers[0])
		}
		if _, err := s.Extend(ctx, owner, p.ID, 50_000, time.Time{}); err != nil {
			t.Fatal(err)
		}
		k, _, _ = s.Task(ctx, k.ID)
		if len(k.Sessions) != 2 || k.State != Open || k.HarnessName != "codex" {
			t.Fatalf("%s: the parent's extension did not let it go on, on the tier named: %s %q, %d sessions, harness %s", how, k.State, k.Waits, len(k.Sessions), k.HarnessName)
		}
	}
}

// M8, ADR 0145 (hard review S2): a move of a session in no pod (here hot)
// is no swap of one pod for another: with no room for the agent, the next
// waits for room, its hand-over open, and starts on the tier named when
// there is room.
func TestM8AMoveOfASessionInNoPodWaitsForRoom(t *testing.T) {
	s, _, _, _, _ := acrossService(t)
	s.MaxLive = 1
	ctx := context.Background()
	a := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "a", Done: "d", Agent: "platform", Tier: "work"}))
	as := running(t, s, a, "vol-a")
	must[Session](t)(s.SessionEvent(ctx, as.ID, "hot", nil, func(x *Session) error { x.Tier, x.Activity, x.Pod = TierHot, NoHarn, ""; return nil }))
	b := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "b", Done: "d", Agent: "platform", Tier: "work"}))
	running(t, s, b, "vol-b")
	a = must[Task](t)(s.Move(ctx, owner, "", a.ID, "work-codex", "refused"))
	if a.State != Waiting || !strings.HasPrefix(a.Waits, WaitsRoom) || len(a.Sessions) != 1 || a.Handovers[0].To != "" {
		t.Fatalf("moved past sessions.maxLive: %s %q, %d sessions", a.State, a.Waits, len(a.Sessions))
	}
	s.MaxLive = 2
	if _, err := s.StartHeld(ctx); err != nil {
		t.Fatal(err)
	}
	a, _, _ = s.Task(ctx, a.ID)
	if a.State != Open || len(a.Sessions) != 2 || a.HarnessName != "codex" || a.Handovers[0].To != a.Sessions[1] {
		t.Fatalf("with room: %s %q, %d sessions, harness %s", a.State, a.Waits, len(a.Sessions), a.HarnessName)
	}
}

// M8 (hard review S3): a task that ran on the strongest model counts as
// one in its maker's count when moved down: a parent's session does not
// free its place by moving its child to a weaker tier.
func TestM8AMoveDownKeepsItsPlaceInTheStrongestCount(t *testing.T) {
	s, _, _, _, _ := acrossService(t)
	ctx := context.Background()
	p := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "p", Done: "d", Agent: "platform", Tier: "work"}))
	ps := running(t, s, p, "vol-p")
	k1 := must[Task](t)(child(t, s, p, "k1", NewTask{Tier: "hard"}))
	running(t, s, k1, "vol-k1")
	if _, err := child(t, s, p, "k2", NewTask{Tier: "hard"}); err == nil {
		t.Fatal("a second child on the strongest model was made with no grant")
	}
	k1 = must[Task](t)(s.Move(ctx, agent("platform"), ps.ID, k1.ID, "work", "down"))
	if !k1.RanStrong || k1.Model != "opus" {
		t.Fatalf("moved down: %+v", k1)
	}
	if k2, err := child(t, s, p, "k2", NewTask{Tier: "hard"}); err == nil {
		t.Fatalf("after k1 moved down, a second child %s on model %s", k2.ID, k2.Model)
	}
}

// M8 (hard review S1): a routine's task runs its entry's ladder of models:
// it is not handed over or moved to a tier.
func TestM8ARoutinesTaskIsNotMovedToATier(t *testing.T) {
	s, _, _, _, _ := acrossService(t)
	ctx := context.Background()
	rt := must[Task](t)(s.CreateAs(ctx, message.Owner, "", NewTask{Title: "the routine consolidate", Agent: "platform", Routine: "consolidate"}))
	rs := running(t, s, rt, "vol-r")
	if _, err := s.Move(ctx, owner, "", rt.ID, "work-codex", "refused"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ladder") {
		t.Fatalf("a routine's task moved: %v", err)
	}
	if _, err := s.Handover(ctx, agent("platform"), rs.ID, rt.ID, "Done: A.", "work-codex"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a routine's task handed over to a tier: %v", err)
	}
}
