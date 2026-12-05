package pgxdispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/notice"
)

// modelSetup is a standing session of desk's, and what the tests of a
// harness's switch ask of it.
type modelSetup struct {
	t     *testing.T
	s     *message.Service
	d     *Dispatcher
	c     *clock
	cl    *fakeCluster
	desk  message.Caller
	owner message.Caller
}

func modelTest(t *testing.T) *modelSetup {
	s, cl, d := messaging(t)
	m := &modelSetup{t: t, s: s, d: d, cl: cl, c: clocked(s), desk: pod("desk", "agent-desk-0"), owner: message.Caller{Owner: true}}
	start(t, s, cl, m.desk, "s-up", "upgrade", message.Idle)
	return m
}

func (m *modelSetup) peer() message.Peer {
	m.t.Helper()
	ps, err := m.s.Peers(context.Background(), m.owner, 48*time.Hour, true)
	if err != nil {
		m.t.Fatal(err)
	}
	for _, p := range ps {
		if p.Address == message.SessionAddress("s-up") {
			return p
		}
	}
	m.t.Fatal("no peer")
	return message.Peer{}
}

func (m *modelSetup) report(r message.ModelReport) {
	m.t.Helper()
	r.Session = "s-up"
	if err := m.s.ModelReported(context.Background(), m.desk, r); err != nil {
		m.t.Fatal(err)
	}
}

// notices is how many of the session's switches the owner is told of: the
// records the notices make one of.
func (m *modelSetup) notices(session string) int {
	m.t.Helper()
	recs, err := m.s.Store.OfTypeAbout(context.Background(), message.TypeModelSwitched, session)
	if err != nil {
		m.t.Fatal(err)
	}
	n := &notice.Notifier{Context: "ctx", Namespace: "ns"}
	count := 0
	for _, r := range recs {
		if _, ok := n.Compose(context.Background(), dispatch.Record{Event: r.Event}); ok {
			count++
		}
	}
	return count
}

func (m *modelSetup) sw(entry, kind, from, to string) message.ModelSwitch {
	return message.ModelSwitch{Entry: entry, Kind: kind, From: from, To: to, At: m.c.now().UTC()}
}

// TestR2AHarnessSwitchOfModelIsRecorded (ADR 0092):
// what a session's hook found in its conversation's record is taken by
// the dispatcher: each switch recorded once, by its entry; the session
// marked as on another model than it asked for until that model answers
// it again; a request run again elsewhere recorded and nothing marked.
// Only the session's own pod says it.
func TestR2AHarnessSwitchOfModelIsRecorded(t *testing.T) {
	m := modelTest(t)
	s, ctx := m.s, context.Background()
	at := m.c.now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	consent := message.ModelSwitch{Entry: "67c9e5a0-c4c1", Kind: message.SwitchConsent, Why: "cancelled", From: "claude-strong-5", To: "claude-small-5",
		Words: "Switched to Small 5 for this session · Strong 5 requires usage credits · /model to change", At: at}
	// Who may say it: the session's own pod.
	for _, other := range []message.Caller{m.owner, {Meter: true}, pod("trial", "pod-t"), {Agent: "desk", Pod: "agent-desk-0", PodUID: "another"}} {
		if err := s.ModelReported(ctx, other, message.ModelReport{Session: "s-up", Switches: []message.ModelSwitch{consent}}); !errors.Is(err, message.ErrForbidden) {
			t.Errorf("%+v says a session's harness changed its model: %v", other, err)
		}
	}
	// What is no entry of a harness's, or names no model, is left out and
	// the rest taken: nothing a hook holds is refused for ever.
	m.report(message.ModelReport{Switches: []message.ModelSwitch{
		{Entry: "e", Kind: "model_picker", From: "a", To: "b"},
		{Entry: "e2", Kind: message.SwitchConsent, From: "", To: "b"},
	}})
	if evs := eventsOf(t, s, message.TypeModelSwitched); len(evs) != 0 || m.peer().Switched != "" {
		t.Fatalf("what is no switch recorded something: %v", evs)
	}

	// The harness moved it: recorded, to be told, and on the session's line.
	m.report(message.ModelReport{Switches: []message.ModelSwitch{consent}, Model: "claude-small-5"})
	evs := eventsOf(t, s, message.TypeModelSwitched)
	if len(evs) != 1 || !strings.Contains(evs[0], `"by":"harness"`) || !strings.Contains(evs[0], `"tell":true`) || !strings.Contains(evs[0], `"from":"claude-strong-5"`) || !strings.Contains(evs[0], `"to":"claude-small-5"`) ||
		!strings.Contains(evs[0], `"name":"upgrade"`) || !strings.Contains(evs[0], `"agent":"desk"`) || !strings.Contains(evs[0], `"mode":"interactive"`) || !strings.Contains(evs[0], `"why":"cancelled"`) {
		t.Fatalf("recorded: %v", evs)
	}
	p := m.peer()
	if !strings.HasPrefix(p.Switched, "asked for claude-strong-5, on claude-small-5 since ") || !strings.HasSuffix(p.Switched, "(the model needs usage credits on this account)") || !p.SwitchedAt.Equal(at) || !p.Visited.IsZero() {
		t.Fatalf("the session's line: %q, at %s, visited %s", p.Switched, p.SwitchedAt, p.Visited)
	}
	// Which model answers it is on its record and its line too, and which
	// it started on: the one its first word since its start, a switch,
	// says it was moved off.
	if x, _, _ := m.d.GetSession(ctx, "s-up"); x.Model != "claude-small-5" || m.peer().Model != "claude-small-5" || x.ModelAtStart != "claude-strong-5" || m.peer().StartedOn != "claude-strong-5" {
		t.Fatalf("the models: answered by %q, started on %q on the record; %q, %q on its line", x.Model, x.ModelAtStart, m.peer().Model, m.peer().StartedOn)
	}
	// The same entry told again (a hook that was not answered): once.
	m.report(message.ModelReport{Switches: []message.ModelSwitch{consent}})
	if evs := eventsOf(t, s, message.TypeModelSwitched); len(evs) != 1 || m.notices("s-up") != 1 {
		t.Fatalf("an entry told twice is recorded twice: %v", evs)
	}
	// A request run again elsewhere: recorded, not told, and the mark is as
	// it was, though that request's answer came from a third model.
	local := m.sw("local-1", message.SwitchRefusal, "claude-small-5", "claude-middle-5")
	local.Local = true
	m.report(message.ModelReport{Switches: []message.ModelSwitch{local}, Model: "claude-middle-5"})
	if evs := eventsOf(t, s, message.TypeModelSwitched); len(evs) != 2 || !strings.Contains(evs[1], `"local":true`) || strings.Contains(evs[1], `"tell":true`) || !strings.Contains(m.peer().Switched, "on claude-small-5") || m.peer().Model != "claude-small-5" {
		t.Fatalf("a request run again elsewhere: %v, %q, answered by %q", evs, m.peer().Switched, m.peer().Model)
	}
	// Moved again before it was back: recorded and not told; the line says
	// where it is now, what it first asked for, and since when it has been
	// off its model, which does not move.
	m.c.add(time.Minute)
	m.report(message.ModelReport{Switches: []message.ModelSwitch{m.sw("again-1", message.SwitchFallback, "claude-small-5", "claude-tiny-5")}, Model: "claude-tiny-5"})
	p = m.peer()
	if !strings.HasPrefix(p.Switched, "asked for claude-strong-5, on claude-tiny-5 since ") || !p.SwitchedAt.Equal(at) || m.notices("s-up") != 1 {
		t.Fatalf("moved again: %q at %s (first %s), %d notices", p.Switched, p.SwitchedAt, at, m.notices("s-up"))
	}
	if evs := eventsOf(t, s, message.TypeModelSwitched); !strings.Contains(evs[len(evs)-1], `"quiet":"the session was off its model already`) {
		t.Errorf("why the later one is not told: %s", evs[len(evs)-1])
	}
	// The model it is on answers on: nothing. Its own, with a date: back.
	m.report(message.ModelReport{Model: "claude-tiny-5"})
	if m.peer().Switched == "" || len(eventsOf(t, s, message.TypeModelBack)) != 0 {
		t.Fatal("back, on the model its harness moved it to")
	}
	m.report(message.ModelReport{Model: "claude-strong-5-20261101"})
	back := eventsOf(t, s, message.TypeModelBack)
	if p := m.peer(); p.Switched != "" || !p.SwitchedAt.IsZero() || len(back) != 1 || !strings.Contains(back[0], `"was_on":"claude-tiny-5"`) || !strings.Contains(back[0], `"asked":"claude-strong-5"`) {
		t.Fatalf("back on its model: %q, %v", p.Switched, back)
	}
	// And nothing more is said when it goes on on its model.
	m.report(message.ModelReport{Model: "claude-strong-5"})
	if len(eventsOf(t, s, message.TypeModelBack)) != 1 {
		t.Fatal("back said twice")
	}
	// A model named as the dispatcher has not met one is taken as said.
	m.report(message.ModelReport{Model: "provider.claude small v1:0", Switches: []message.ModelSwitch{m.sw("odd/entry id", message.SwitchConsent, "provider.claude-strong-5-v1:0", "provider.claude small v1:0")}})
	if p := m.peer(); !strings.Contains(p.Switched, "asked for provider.claude-strong-5-v1:0, on provider.claudesmallv1:0") {
		t.Fatalf("names of another kind: %q", p.Switched)
	}
	for a, b := range map[string]string{"claude-x-5": "claude-x-5-5", "claude-x-5[1m]": "claude-y-5", "": ""} {
		if message.SameModel(a, b) {
			t.Errorf("%q and %q are taken for one model", a, b)
		}
	}
	if !message.SameModel("claude-x-5[1m]", "claude-x-5-20261101") {
		t.Error("a name with a window and one with a date are not one model")
	}
}

// TestR2TheOwnerIsToldOfASwitchOnceForARow: the owner is told when a
// session that was on its model is put onto another, and not for each
// switch that follows while it is off (a model not to be had for an hour
// falls back at every turn); a pod that says switches that did not happen
// gets no further; and what one session, and one agent's sessions, have
// him told in a day is bounded.
func TestR2TheOwnerIsToldOfASwitchOnceForARow(t *testing.T) {
	m := modelTest(t)
	s, ctx := m.s, context.Background()
	// Twelve turns, each falling back for the turn.
	var first time.Time
	for turn := 1; turn <= 12; turn++ {
		m.c.add(5 * time.Minute)
		if turn == 1 {
			first = m.c.now().UTC()
		}
		m.report(message.ModelReport{Switches: []message.ModelSwitch{m.sw(fmt.Sprintf("entry-%d", turn), message.SwitchFallback, "claude-strong-5", "claude-middle-5")}, Model: "claude-middle-5"})
	}
	if p := m.peer(); m.notices("s-up") != 1 || len(eventsOf(t, s, message.TypeModelSwitched)) != 12 || !p.SwitchedAt.Equal(first) {
		t.Fatalf("twelve turns, each a fallback for the turn: %d notices, %d records, marked since %s (the first: %s)", m.notices("s-up"), len(eventsOf(t, s, message.TypeModelSwitched)), p.SwitchedAt, first)
	}
	// Three reports of twenty, said by a process of the pod.
	for n := 0; n < 3; n++ {
		var ws []message.ModelSwitch
		for i := 0; i < 20; i++ {
			ws = append(ws, m.sw(fmt.Sprintf("forged-%d-%d", n, i), message.SwitchConsent, "claude-strong-5", "claude-small-5"))
		}
		m.report(message.ModelReport{Switches: ws})
	}
	if m.notices("s-up") != 1 {
		t.Fatalf("sixty switches said of a session that is off its model: %d notices", m.notices("s-up"))
	}
	// Back and off again, over and over: three in a day for a session.
	for n := 0; n < 6; n++ {
		m.c.add(10 * time.Minute)
		m.report(message.ModelReport{Model: "claude-strong-5"})
		m.report(message.ModelReport{Switches: []message.ModelSwitch{m.sw(fmt.Sprintf("row-%d", n), message.SwitchConsent, "claude-strong-5", "claude-small-5")}})
	}
	if m.notices("s-up") != message.TellsASession || m.peer().Switched == "" {
		t.Fatalf("back and off again six times: %d notices, want %d; marked %q", m.notices("s-up"), message.TellsASession, m.peer().Switched)
	}
	if evs := eventsOf(t, s, message.TypeModelSwitched); !strings.Contains(evs[len(evs)-1], `times in a day already`) {
		t.Errorf("why the last is not told: %s", evs[len(evs)-1])
	}
	// A day later he is told again.
	m.c.add(25 * time.Hour)
	m.report(message.ModelReport{Model: "claude-strong-5"})
	m.report(message.ModelReport{Switches: []message.ModelSwitch{m.sw("next-day", message.SwitchConsent, "claude-strong-5", "claude-small-5")}})
	if m.notices("s-up") != message.TellsASession+1 {
		t.Fatalf("a day later: %d notices", m.notices("s-up"))
	}
	// Many sessions of one agent, each off its model once: bounded for the agent.
	told := 1 // the one just above, within this day
	for i := 0; i < message.TellsAnAgent+4; i++ {
		id := fmt.Sprintf("s-many-%d", i)
		if err := s.Present(ctx, m.desk, message.Presence{Session: id, Name: id, Kind: "interactive", State: message.Idle}); err != nil {
			t.Fatal(err)
		}
		if err := s.ModelReported(ctx, m.desk, message.ModelReport{Session: id, Switches: []message.ModelSwitch{m.sw("e", message.SwitchConsent, "claude-strong-5", "claude-small-5")}}); err != nil {
			t.Fatal(err)
		}
		told += m.notices(id)
	}
	if told != message.TellsAnAgent {
		t.Fatalf("an agent's sessions in a day: %d notices, want %d", told, message.TellsAnAgent)
	}
}

// TestR2TheMarkOfASwitchIsSettled: the mark comes off when another model
// answers than the one asked for and the one the harness moved it to
// (somebody chose), and when the owner goes to the session; a job's
// session is recorded and never marked; and a writer of the whole record
// that read it before the mark changed does not undo the change.
func TestR2TheMarkOfASwitchIsSettled(t *testing.T) {
	m := modelTest(t)
	s, d, ctx := m.s, m.d, context.Background()
	off := func(entry string) {
		t.Helper()
		m.report(message.ModelReport{Switches: []message.ModelSwitch{m.sw(entry, message.SwitchConsent, "claude-strong-5", "claude-small-5")}, Model: "claude-small-5"})
		if m.peer().Switched == "" {
			t.Fatal("not marked")
		}
	}
	// Somebody chose a third model.
	off("e-1")
	m.report(message.ModelReport{Model: "claude-other-5"})
	settled := eventsOf(t, s, message.TypeModelSettled)
	if m.peer().Switched != "" || len(settled) != 1 || !strings.Contains(settled[0], "somebody chose") || !strings.Contains(settled[0], `"model":"claude-other-5"`) || len(eventsOf(t, s, message.TypeModelBack)) != 0 {
		t.Fatalf("after a third model answered: %q, %v", m.peer().Switched, settled)
	}
	// The owner goes to it: he has seen it, and no list says it any more.
	m.c.add(time.Minute)
	off("e-2")
	if err := s.Visit(ctx, m.owner, "s-up"); err != nil {
		t.Fatal(err)
	}
	settled = eventsOf(t, s, message.TypeModelSettled)
	if p := m.peer(); p.Switched != "" || !p.SwitchedAt.IsZero() || len(settled) != 2 || !strings.Contains(settled[1], "the owner went to it") {
		t.Fatalf("after he went to it: %q, %v", p.Switched, settled)
	}
	// A visit to a session that is on its model settles nothing.
	if err := s.Visit(ctx, m.owner, "s-up"); err != nil || len(eventsOf(t, s, message.TypeModelSettled)) != 2 {
		t.Fatalf("a visit to a session on its model: %v", err)
	}

	// A writer of the whole record that read it before the mark came off
	// (a report of the session's state, a sweep) does not put it back; nor
	// does one that read before it was set take it off.
	m.c.add(time.Minute)
	off("e-3")
	stale, _, _ := d.GetSession(ctx, "s-up")
	m.report(message.ModelReport{Model: "claude-strong-5"})
	stale.State = message.Busy
	if _, _, err := d.PutSession(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if x, _, _ := d.GetSession(ctx, "s-up"); x.Switched != nil || x.State != message.Busy || x.Model != "claude-strong-5" || x.ModelAtStart != "claude-strong-5" {
		t.Fatalf("a copy read before it was back, written after: marked %v, state %s, answered by %q, started on %q", x.Switched != nil, x.State, x.Model, x.ModelAtStart)
	}
	before, _, _ := d.GetSession(ctx, "s-up")
	off("e-4")
	before.State = message.Idle
	if _, _, err := d.PutSession(ctx, before); err != nil {
		t.Fatal(err)
	}
	if x, _, _ := d.GetSession(ctx, "s-up"); x.Switched == nil || x.Opened == nil {
		t.Fatalf("a copy read before the mark was set, written after: %+v", x)
	}
	// And the session's own words of busy and idle leave it.
	if err := s.Present(ctx, m.desk, message.Presence{Session: "s-up", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if m.peer().Switched == "" {
		t.Fatal("a turn took the mark off")
	}

	// The session starts again (its pod is another) and its harness says
	// no model: which answered it before is not said, as though it still
	// did, and which it started on is not known until its hook says which
	// answers it.
	again := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "another-uid"}
	m.cl.set(m.desk.Pod, false) // the pod that was is gone (the tests' cluster knows a pod by its name)
	if err := s.Present(ctx, again, message.Presence{Session: "s-up", Name: "upgrade", Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	m.cl.set(m.desk.Pod, true)
	if x, _, _ := d.GetSession(ctx, "s-up"); x.ModelAtStart != "" || x.Model != "" || m.peer().Model != "" {
		t.Fatalf("after a new start: started on %q, answered by %q", x.ModelAtStart, x.Model)
	}
	if err := s.ModelReported(ctx, again, message.ModelReport{Session: "s-up", Model: "claude-middle-5"}); err != nil {
		t.Fatal(err)
	}
	if x, _, _ := d.GetSession(ctx, "s-up"); x.ModelAtStart != "claude-middle-5" || x.Model != "claude-middle-5" {
		t.Fatalf("its first answer after the start: started on %q, answered by %q", x.ModelAtStart, x.Model)
	}
	if err := s.ModelReported(ctx, again, message.ModelReport{Session: "s-up", Model: "claude-strong-5"}); err != nil {
		t.Fatal(err)
	}
	if p := m.peer(); p.StartedOn != "claude-middle-5" || p.Model != "claude-strong-5" || message.ModelWords(p.StartedOn, p.Model) != "started on claude-middle-5, answered by claude-strong-5" {
		t.Fatalf("after another model answered: started on %q, answered by %q", p.StartedOn, p.Model)
	}

	// It starts again, and its harness says the model it starts on (an
	// interactive harness's SessionStart): the line says that one until
	// its hook says which answers it, and none answers it yet.
	third := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "a-third-uid"}
	m.cl.set(m.desk.Pod, false)
	if err := s.Present(ctx, third, message.Presence{Session: "s-up", Name: "upgrade", Kind: "interactive", State: "started", Model: " claude-small-5 "}); err != nil {
		t.Fatal(err)
	}
	m.cl.set(m.desk.Pod, true)
	if p := m.peer(); p.StartedOn != "claude-small-5" || p.Model != "" || message.ModelWords(p.StartedOn, p.Model) != "started on claude-small-5" {
		t.Fatalf("a start that says its model: started on %q, answered by %q", p.StartedOn, p.Model)
	}
	// A turn on it says nothing new of the start; another model that
	// answers is said beside it.
	if err := s.ModelReported(ctx, third, message.ModelReport{Session: "s-up", Model: "claude-strong-5"}); err != nil {
		t.Fatal(err)
	}
	if p := m.peer(); message.ModelWords(p.StartedOn, p.Model) != "started on claude-small-5, answered by claude-strong-5" {
		t.Fatalf("after its first answer: started on %q, answered by %q", p.StartedOn, p.Model)
	}
	// A word of busy, not a start, leaves the model it started on.
	if err := s.Present(ctx, third, message.Presence{Session: "s-up", State: message.Busy, Model: "claude-middle-5"}); err != nil {
		t.Fatal(err)
	}
	if p := m.peer(); p.StartedOn != "claude-small-5" || p.Model != "claude-strong-5" {
		t.Fatalf("a word that is no start changed the models: started on %q, answered by %q", p.StartedOn, p.Model)
	}

	// A job's session: recorded, not marked, not told.
	job := pod("review", "agent-review-x1")
	if err := s.Present(ctx, job, message.Presence{Session: "s-job", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if err := s.ModelReported(ctx, job, message.ModelReport{Session: "s-job", Switches: []message.ModelSwitch{m.sw("j-1", message.SwitchConsent, "claude-strong-5", "claude-small-5")}}); err != nil {
		t.Fatal(err)
	}
	recs, _ := s.Store.OfTypeAbout(ctx, message.TypeModelSwitched, "s-job")
	if x, _, _ := d.GetSession(ctx, "s-job"); x.Switched != nil || len(recs) != 1 || !strings.Contains(string(recs[0].Data), "a job's session") || m.notices("s-job") != 0 {
		t.Fatalf("a job's session: marked %v, %d records, %d notices", x.Switched != nil, len(recs), m.notices("s-job"))
	}
}
