package records

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// running puts a task's latest session in a pod on a volume, as the runner
// would, and gives it.
func running(t *testing.T, s *Service, tk Task, volume string) Session {
	t.Helper()
	id := tk.Sessions[len(tk.Sessions)-1]
	return must[Session](t)(s.SessionEvent(context.Background(), id, "pod", nil, func(x *Session) error {
		x.Tier, x.Activity, x.Volume, x.Pod = TierPod, Idle, volume, "pod-1"
		return nil
	}))
}

func asked(t *testing.T, tl *told, session string) string {
	t.Helper()
	tl.mu.Lock()
	defer tl.mu.Unlock()
	var out string
	for _, m := range tl.msgs {
		if strings.HasPrefix(m, message.SessionAddress(session)+": ") {
			out = m
		}
	}
	return out
}

func TestR6ASessionHandsItsTaskOverAtItsSecondCompaction(t *testing.T) {
	s, m, _, tl := newService(t)
	ctx := context.Background()
	st := s.Starter.(*starter)
	tk := top(t, s, owner, "a long task")
	first := running(t, s, tk, "session-vol-1")

	must[Session](t)(s.Compacted(ctx, first.ID, "manual"))
	if a, h, err := s.Handovers(ctx); err != nil || a+h != 0 {
		t.Fatalf("after one compaction: asked %d, handed %d, %v", a, h, err)
	}
	must[Session](t)(s.Compacted(ctx, first.ID, "auto"))
	if a, _, err := s.Handovers(ctx); err != nil || a != 1 {
		t.Fatalf("after the second compaction: asked %d, %v", a, err)
	}
	words := asked(t, tl, first.ID)
	if !strings.Contains(words, "dispatcher task handover "+tk.ID) || !strings.Contains(words, "compacted the conversation 2 times") {
		t.Fatalf("the request: %q", words)
	}
	if a, _, _ := s.Handovers(ctx); a != 0 {
		t.Fatal("a session was asked twice")
	}

	// Only the task's own session hands it over.
	if _, err := s.Handover(ctx, owner, "", tk.ID, "x", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the owner handing over: %v", err)
	}
	pa := agent("platform")
	if _, err := s.Handover(ctx, pa, first.ID, tk.ID, "  ", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an empty hand-over: %v", err)
	}
	begun := st.begun
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: the records. Left: the view. Where: /session/work/repo, branch views.", ""))
	if tk.State != Open || len(tk.Sessions) != 2 || len(tk.Handovers) != 1 || st.begun != begun+1 {
		t.Fatalf("task after the hand-over: %+v (begun %d)", tk, st.begun-begun)
	}
	h := tk.Handovers[0]
	if h.From != first.ID || h.To != tk.Sessions[1] || h.Why != ByCompactions || h.Volume != "session-vol-1" || h.By != "agent/platform" {
		t.Fatalf("hand-over: %+v", h)
	}
	old, _, _ := s.Session(ctx, first.ID)
	next, _, _ := s.Session(ctx, tk.Sessions[1])
	if old.Ended.IsZero() || old.Volume != "" || old.PassedTo != next.ID || old.Tier != TierPod {
		t.Fatalf("the old session: %+v", old)
	}
	if next.Seq != 2 || next.Volume != "session-vol-1" || next.Profile.Model != "opus" || next.Compactions != 0 || !next.Ended.IsZero() {
		t.Fatalf("the next session: %+v", next)
	}
	// It holds the old one's volume, whose copies go with its own (review N7).
	if !slices.Equal(next.VolumeFrom, []string{first.ID}) {
		t.Fatalf("the next session's volume is from %v", next.VolumeFrom)
	}
	// The old one acts on the task no more, and its messages go to the next.
	if _, err := s.Progress(ctx, pa, first.ID, tk.ID, "x"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the old session acting: %v", err)
	}
	if to, ok, err := s.Successor(ctx, first.ID); err != nil || !ok || to != next.ID {
		t.Fatalf("successor: %q %v %v", to, ok, err)
	}
	if _, ok, _ := s.Successor(ctx, next.ID); ok {
		t.Fatal("a live session has a successor")
	}
	var types []string
	for _, e := range m.Events() {
		if strings.HasPrefix(e.Type, TaskHandover) || e.Type == SessionPrefix+"ended" || e.Type == SessionPrefix+KindHandoverAsked {
			types = append(types, e.Type)
		}
	}
	if strings.Join(types, " ") != SessionPrefix+KindHandoverAsked+" "+SessionPrefix+"ended "+TaskHandover {
		t.Fatalf("events: %v", types)
	}
}

func TestR7AtItsBudgetATaskHandsOverAndWaitsForTheOwner(t *testing.T) {
	s, _, _, tl := newService(t)
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, tk, "session-vol-1")
	must0(t, s.Observe(ctx, map[string]Seen{first.ID: {Seq: 1, Agent: "platform", Last: time.Now(), Prompt: 10, Weighted: 1200}}))
	if a, _, err := s.Handovers(ctx); err != nil || a != 1 {
		t.Fatalf("at the budget: asked %d, %v", a, err)
	}
	if w := asked(t, tl, first.ID); !strings.Contains(w, "budget is spent (1200 of 1000") || !strings.Contains(w, "It goes to the owner") {
		t.Fatalf("the request: %q", w)
	}
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: half. Left: half.", ""))
	if tk.State != Escalated || len(tk.Sessions) != 1 || tk.Handovers[0].To != "" || !strings.Contains(tk.Waits, "task extend") {
		t.Fatalf("task: %+v", tk)
	}
	if _, ok, _ := s.Successor(ctx, first.ID); ok {
		t.Fatal("a held task has a successor")
	}
	if _, err := s.Extend(ctx, agent("platform"), tk.ID, 5000, time.Time{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent extending: %v", err)
	}
	if _, err := s.Extend(ctx, owner, tk.ID, 1100, time.Time{}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "still held") {
		t.Fatalf("too little: %v", err)
	}
	if task, held, err := s.Held(ctx, first.ID); err != nil || !held || task != tk.ID {
		t.Fatalf("held: %q %v %v", task, held, err)
	}
	var continued [2]string
	s.Continued = func(_ context.Context, from, to string) error { continued = [2]string{from, to}; return nil }
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 5000, time.Time{}))
	if continued != [2]string{first.ID, tk.Sessions[1]} {
		t.Fatalf("continued %v", continued)
	}
	if _, held, _ := s.Held(ctx, first.ID); held {
		t.Fatal("still held once taken over")
	}
	if tk.State != Open || tk.Budget != 5000 || len(tk.Sessions) != 2 || tk.Handovers[0].To != tk.Sessions[1] || tk.Handovers[0].Volume != "session-vol-1" {
		t.Fatalf("after the owner gave more: %+v", tk)
	}
	old, _, _ := s.Session(ctx, first.ID)
	if old.PassedTo != tk.Sessions[1] || old.Volume != "" {
		t.Fatalf("the old session: %+v", old)
	}
	// Extended again with nothing held: only the limits change.
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 0, time.Now().Add(time.Hour)))
	if len(tk.Sessions) != 2 || tk.Deadline.IsZero() {
		t.Fatalf("a second extend: %+v", tk)
	}
}

func TestR7AtItsDeadlineAndWithNoHandOverTheDispatcherHandsOver(t *testing.T) {
	s, _, c, _ := newService(t)
	s.HandoverWait = 10 * time.Minute
	s.CutAfter = 20 * time.Minute // a turn at the limit is cut later than this test looks
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "timed", Done: "d", Agent: "platform", Deadline: c.now().Add(time.Hour)}))
	first := running(t, s, tk, "session-vol-1")
	must[Task](t)(s.Progress(ctx, owner, "", tk.ID, "half way"))
	c.add(time.Hour)
	if a, _, _ := s.Handovers(ctx); a != 1 {
		t.Fatal("not asked at the deadline")
	}
	c.add(5 * time.Minute)
	if _, h, _ := s.Handovers(ctx); h != 0 {
		t.Fatal("handed over before the wait")
	}
	c.add(6 * time.Minute)
	must[Session](t)(s.SessionEvent(ctx, first.ID, "turn", nil, func(x *Session) error { x.Activity = Turn; return nil }))
	if _, h, _ := s.Handovers(ctx); h != 0 {
		t.Fatal("handed over in a turn")
	}
	must[Session](t)(s.SessionEvent(ctx, first.ID, "idle", nil, func(x *Session) error { x.Activity = Idle; return nil }))
	if _, h, err := s.Handovers(ctx); h != 1 || err != nil {
		t.Fatalf("not handed over after the wait: %d %v", h, err)
	}
	tk, _, _ = s.Task(ctx, tk.ID)
	h := tk.Handovers[0]
	if tk.State != Escalated || h.By != "dispatcher" || h.Why != ByDeadline || !strings.Contains(h.Text, "half way") || !strings.Contains(h.Text, first.ID+".jsonl") {
		t.Fatalf("the dispatcher's hand-over: %+v %+v", tk, h)
	}
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 0, c.now().Add(time.Hour)))
	if tk.State != Open || len(tk.Sessions) != 2 {
		t.Fatalf("after a later deadline: %+v", tk)
	}
}

func TestR6AHandOverUnaskedAndOneOfASessionWithNoVolume(t *testing.T) {
	s, _, _, _ := newService(t)
	ctx := context.Background()
	tk := top(t, s, owner, "x")
	first := must[Session](t)(s.SessionEvent(ctx, tk.Sessions[0], "cold", nil, func(x *Session) error {
		x.Tier, x.Volume = TierCold, ""
		return nil
	}))
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "all in the brief", ""))
	h := tk.Handovers[0]
	if h.Why != ByOwn || h.Volume != "" || h.To == "" {
		t.Fatalf("hand-over: %+v", h)
	}
	old, _, _ := s.Session(ctx, first.ID)
	if old.PassedTo != "" || old.Tier != TierCold {
		t.Fatalf("the old session: %+v", old)
	}
	// The old session hands over no more; the new one is the latest.
	if _, err := s.Handover(ctx, agent("platform"), first.ID, tk.ID, "again", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an ended session handing over: %v", err)
	}
}

func must0(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A task held after a hand-over at its budget, extended while another
// task of the agent holds the only place: no session is started past
// sessions.maxLive; the task waits for room with its hand-over open, and
// StartHeld continues it, with the hand-over and the volume, once there
// is room (the review's scenario).
func TestR7AnExtendedHandOverWaitsForRoom(t *testing.T) {
	s, _, _, _ := newService(t)
	s.MaxLive = 1
	ctx := context.Background()
	st := s.Starter.(*starter)
	a := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "bounded", Done: "d", Agent: "platform", Budget: 1000}))
	first := running(t, s, a, "session-vol-1")
	must0(t, s.Observe(ctx, map[string]Seen{first.ID: {Seq: 1, Agent: "platform", Last: time.Now(), Prompt: 10, Weighted: 1200}}))
	must[int](t)(func() (int, error) { n, _, err := s.Handovers(ctx); return n, err }())
	a = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, a.ID, "Done: half. Left: half.", ""))
	b := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "other", Done: "d", Agent: "platform"}))
	begun := st.begun
	a = must[Task](t)(s.Extend(ctx, owner, a.ID, 5000, time.Time{}))
	if a.State != Waiting || !strings.HasPrefix(a.Waits, WaitsRoom) || len(a.Sessions) != 1 || a.Handovers[0].To != "" || st.begun != begun {
		t.Fatalf("extended with no room: %s %q, sessions %v, hand-over to %q, begun %d", a.State, a.Waits, a.Sessions, a.Handovers[0].To, st.begun-begun)
	}
	if n, err := s.StartHeld(ctx); err != nil || n != 0 {
		t.Fatalf("StartHeld with the place still taken: %d, %v", n, err)
	}
	must[Session](t)(s.SessionEvent(ctx, b.Sessions[0], "hot", nil, func(x *Session) error { x.Tier = TierHot; return nil }))
	if n, err := s.StartHeld(ctx); err != nil || n != 1 {
		t.Fatalf("StartHeld once there is room: %d, %v", n, err)
	}
	a, _, _ = s.Task(ctx, a.ID)
	if a.State != Open || len(a.Sessions) != 2 || a.Handovers[0].To != a.Sessions[1] || a.Handovers[0].Volume != "session-vol-1" || st.begun != begun+1 {
		t.Fatalf("continued: %+v", a)
	}
}

// The platform's compaction not yet judged done (the meter's records come
// late) does not keep the volume from the session that takes over; a cold
// copy in flight does.
func TestR6AHandOverPassesTheVolumeThroughACompaction(t *testing.T) {
	for op, passes := range map[string]bool{"compact": true, "copy": false} {
		s, _, _, _ := newService(t)
		ctx := context.Background()
		tk := top(t, s, owner, "x")
		running(t, s, tk, "session-vol-1")
		must[Session](t)(s.SessionEvent(ctx, tk.Sessions[0], "x", nil, func(x *Session) error {
			x.Tiering = &Tiering{Op: op, Started: time.Now()}
			return nil
		}))
		tk = must[Task](t)(s.Handover(ctx, agent("platform"), tk.Sessions[0], tk.ID, "Done: A.", ""))
		if got := tk.Handovers[0].Volume == "session-vol-1"; got != passes {
			t.Errorf("with %s in flight the volume passed: %v; want %v", op, got, passes)
		}
	}
}

// fill sets every field of a profile to a value of its own, so that a field
// added later is in it without this test changing.
func fill(t *testing.T, p *Profile) {
	t.Helper()
	v := reflect.ValueOf(p).Elem()
	for i := 0; i < v.NumField(); i++ {
		f, name := v.Field(i), v.Type().Field(i).Name
		if name == "Follow" {
			p.Follow = modeltier.Follow{Group: "work", Override: "high"}
			continue
		}
		if name == "Split" {
			p.Split = &modeltier.Choice{Asked: "work", Answered: "other", Split: modeltier.Split{Tier: "other", Share: .4}}
			continue
		}
		switch f.Kind() {
		case reflect.String:
			f.SetString("the " + name)
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Slice:
			if f.Type().Elem().Kind() != reflect.String {
				t.Fatalf("Profile.%s: a field of a kind this test does not fill", name)
			}
			f.Set(reflect.ValueOf([]string{"the " + name}))
		default:
			t.Fatalf("Profile.%s: a field of a kind this test does not fill", name)
		}
	}
}

func TestR4AHandedOverTaskKeepsItsSessionsProfile(t *testing.T) {
	// What a first start fills in, and the next session's first start fills
	// again; every other field goes on, ADR 0111's scope among them.
	// Each start takes Attended and HardRequest from this task. It
	// is an ordinary task with no hard request.
	startFilled := map[string]bool{"ImageDigest": true, "Harness": true, "Flags": true, "MCP": true, "Attended": true, "HardRequest": true, "ChargeKnown": true}
	s, _, _, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")

	tk := top(t, s, owner, "a long task")
	first := running(t, s, tk, "session-vol-1")
	var full Profile
	fill(t, &full)
	if moved := nextProfile(tk, full, Handover{Tier: "named", Model: "second"}, s.Tiers.Answered); moved.Follow != (modeltier.Follow{}) || moved.Split != nil || moved.AssignedTier() != "named" {
		t.Fatal(moved)
	}
	first = must[Session](t)(s.SessionEvent(ctx, first.ID, "profile", nil, func(x *Session) error { x.Profile = full; return nil }))
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: half. Left: half.", ""))
	next, _, _ := s.Session(ctx, tk.Sessions[1])
	was, now := reflect.ValueOf(first.Profile), reflect.ValueOf(next.Profile)
	for i := 0; i < was.NumField(); i++ {
		name := was.Type().Field(i).Name
		want := was.Field(i).Interface()
		if startFilled[name] {
			want = reflect.Zero(was.Field(i).Type()).Interface()
		}
		if !reflect.DeepEqual(now.Field(i).Interface(), want) {
			t.Errorf("the next session's Profile.%s is %v, not %v", name, now.Field(i).Interface(), want)
		}
	}

	// A task's own scope wins over its last session's, which a hand-over
	// before this was mended may have lost.
	tk = must[Task](t)(s.Create(ctx, owner, NewTask{Title: "scoped", Done: "d", Agent: "platform", Scope: "repo:github.com/acme/billing"}))
	first = running(t, s, tk, "session-vol-2")
	first = must[Session](t)(s.SessionEvent(ctx, first.ID, "profile", nil, func(x *Session) error { x.Profile.Scope = ""; return nil }))
	tk = must[Task](t)(s.Handover(ctx, pa, first.ID, tk.ID, "Done: half. Left: half.", ""))
	if next, _, _ := s.Session(ctx, tk.Sessions[1]); next.Profile.Scope != "repo:github.com/acme/billing" {
		t.Fatalf("the next session's scope: %q", next.Profile.Scope)
	}
}

// R7 (review M3): a task held after its hand-over that the owner sets open
// goes on in a new session when no limit holds it, and is refused, saying
// how to give it more, while one does; one set open before this was so is
// continued by an extend with nothing.
func TestR7AHeldTaskSetOpenGoesOn(t *testing.T) {
	s, _, c, _ := newService(t)
	s.HandoverWait = 10 * time.Minute
	s.CutAfter = 20 * time.Minute
	ctx := context.Background()
	tk := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "timed", Done: "d", Agent: "platform", Deadline: c.now().Add(time.Hour), Budget: 1000}))
	first := running(t, s, tk, "session-vol-1")
	c.add(time.Hour)
	must[int](t)(func() (int, error) { n, _, err := s.Handovers(ctx); return n, err }())
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: half.", ""))
	if tk.State != Escalated {
		t.Fatalf("not held: %+v", tk)
	}
	if _, err := s.SetState(ctx, owner, "", tk.ID, Open, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "task extend "+tk.ID) {
		t.Fatalf("set open while its deadline holds it: %v", err)
	}
	// Its deadline lifted, as a record from before this rule (set open
	// with no session after): an extend with nothing continues it.
	held, _, _ := s.Task(ctx, tk.ID)
	held.Deadline, held.State, held.Waits = time.Time{}, Open, ""
	must0(t, s.Store.Update(ctx, func(tx Tx) error { return tx.PutTask(held) }))
	tk = must[Task](t)(s.Extend(ctx, owner, tk.ID, 0, time.Time{}))
	if tk.State != Open || len(tk.Sessions) != 2 || tk.Handovers[0].To != tk.Sessions[1] {
		t.Fatalf("an open held task extended with nothing: %+v", tk)
	}
	// Held again, at its budget: set open once the budget is raised
	// goes on at once.
	second := running(t, s, tk, "session-vol-1")
	must0(t, s.Observe(ctx, map[string]Seen{second.ID: {Seq: 1, Agent: "platform", Last: c.now(), Prompt: 10, Weighted: 1200}}))
	must[int](t)(func() (int, error) { n, _, err := s.Handovers(ctx); return n, err }())
	tk = must[Task](t)(s.Handover(ctx, agent("platform"), second.ID, tk.ID, "Done: more.", ""))
	if tk.State != Escalated || len(tk.Sessions) != 2 {
		t.Fatalf("not held at the budget: %+v", tk)
	}
	raised, _, _ := s.Task(ctx, tk.ID)
	raised.Budget = 5000
	must0(t, s.Store.Update(ctx, func(tx Tx) error { return tx.PutTask(raised) }))
	tk = must[Task](t)(s.SetState(ctx, owner, "", tk.ID, Open, ""))
	if tk.State != Open || len(tk.Sessions) != 3 || tk.Handovers[1].To != tk.Sessions[2] {
		t.Fatalf("set open, no limit holding it: %+v", tk)
	}
}

// R6 (review M4): a hand-over that would go on while a step of the tiers
// is in flight on the session's storage does not start the next session
// on an empty volume: the task waits for the step, and StartHeld goes on
// once it is done, from the volume it left or the cold copy it made.
func TestR6AHandOverWaitsForItsStoragesStep(t *testing.T) {
	for _, after := range []string{"hot", "cold"} {
		s, _, _, _ := newService(t)
		ctx := context.Background()
		tk := top(t, s, owner, "x")
		first := running(t, s, tk, "session-vol-1")
		must[Session](t)(s.SessionEvent(ctx, first.ID, "x", nil, func(x *Session) error {
			x.Tier, x.Tiering = TierHot, &Tiering{Op: "copy", Ref: "copy-1", Started: time.Now()}
			return nil
		}))
		tk = must[Task](t)(s.Handover(ctx, agent("platform"), first.ID, tk.ID, "Done: A.", ""))
		if tk.State != Waiting || !strings.HasPrefix(tk.Waits, WaitsRoom) || !strings.Contains(tk.Waits, "copy") || len(tk.Sessions) != 1 || tk.Handovers[0].To != "" {
			t.Fatalf("handed over during a copy: %s %q, sessions %v, to %q", tk.State, tk.Waits, tk.Sessions, tk.Handovers[0].To)
		}
		if n, err := s.StartHeld(ctx); err != nil || n != 0 {
			t.Fatalf("went on during the copy: %d %v", n, err)
		}
		must[Session](t)(s.SessionEvent(ctx, first.ID, "x", nil, func(x *Session) error {
			x.Tiering = nil
			if after == "cold" {
				x.Tier, x.Volume, x.Cold = TierCold, "", &Copy{Snapshot: "5e5e"}
			}
			return nil
		}))
		if n, err := s.StartHeld(ctx); err != nil || n != 1 {
			t.Fatalf("did not go on once the copy ended (%s): %d %v", after, n, err)
		}
		tk, _, _ = s.Task(ctx, tk.ID)
		h := tk.Handovers[0]
		if tk.State != Open || len(tk.Sessions) != 2 || h.To != tk.Sessions[1] ||
			(after == "hot" && h.Volume != "session-vol-1") || (after == "cold" && h.FromCopy != "5e5e") {
			t.Fatalf("went on (%s): %+v %+v", after, tk, h)
		}
	}
}
