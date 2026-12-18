package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/owners"
	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

// memLog is a log in memory: an ID it has is not written again.
type memLog struct {
	recs  []dispatch.Record
	tasks map[string]dispatch.TaskStatus
	marks map[string][]byte
	// before is called before an event is written.
	before func(e dispatch.Event)
}

func (l *memLog) Emit(_ context.Context, e dispatch.Event) error {
	if l.before != nil {
		l.before(e)
	}
	for _, r := range l.recs {
		if r.ID == e.ID {
			return nil
		}
	}
	l.recs = append(l.recs, dispatch.Record{Seq: int64(len(l.recs) + 1), Event: e})
	return nil
}

func (l *memLog) add(typ, subject string, at time.Time, data any) dispatch.Record {
	b, _ := json.Marshal(data)
	r := dispatch.Record{Seq: int64(len(l.recs) + 1), Event: dispatch.Event{ID: typ + "/" + subject + "/" + at.String(), Type: typ, Subject: subject, Time: at, Data: b}}
	l.recs = append(l.recs, r)
	return r
}

func (l *memLog) Last(_ context.Context, typ string, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if typ == "" || r.Type == typ {
			out = append(out, r)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}

func (l *memLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (l *memLog) Explain(_ context.Context, id string) (dispatch.TaskStatus, error) {
	if st, ok := l.tasks[id]; ok {
		return st, nil
	}
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}

func (l *memLog) Mark(_ context.Context, name string, v any) (bool, error) {
	b, ok := l.marks[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}

var t0 = time.Date(2026, 12, 10, 7, 40, 0, 0, time.UTC)

func service(l *memLog, now *time.Time) *Service {
	return &Service{Log: l, Namespace: "agents", Readings: []string{"agent-usage"}, Now: func() time.Time { return *now }}
}

// TestR10WhoOpensAWindowAndHowLong: the owner or his machine open one,
// with a reason and an expected length within the cap; nobody else does.
// One at a time; it is never extended: no call does, and it ends at the
// cap whatever happens.
func TestR10WhoOpensAWindowAndHowLong(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &memLog{}
	s := service(l, &now)
	for _, c := range []struct {
		by, reason string
		expected   time.Duration
		want       error
		words      string
	}{
		{"agent/platform", "a deploy", 10 * time.Minute, ErrForbidden, "owner or his machine"},
		{"session/abc", "a deploy", 10 * time.Minute, ErrForbidden, "owner or his machine"},
		{"owner", "  ", 10 * time.Minute, ErrRefused, "say why"},
		{"owner", "a deploy", 0, ErrRefused, "expected"},
		{"owner", "a deploy", 31 * time.Minute, ErrRefused, "30 min at most"},
		{"owner", strings.Repeat("x", ReasonMost+1), 10 * time.Minute, ErrRefused, "characters at most"},
	} {
		_, err := s.Open(ctx, c.by, "", c.reason, c.expected)
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s, %q, %s: %v", c.by, c.reason, c.expected, err)
		}
	}
	if len(l.recs) != 0 {
		t.Fatalf("a refusal wrote %d events", len(l.recs))
	}
	w, err := s.Open(ctx, "place/host", "5c5a8c1a", "the VM is given 8 CPUs", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if w.ID != "1" || w.By != "place/host" || w.Session != "5c5a8c1a" || !w.Ends.Equal(t0.Add(Cap)) || w.Expected != "10m0s" || w.Namespace != "agents" || !w.OpenAt(now) {
		t.Fatalf("the window: %+v", w)
	}
	now = now.Add(5 * time.Minute)
	if _, err := s.Open(ctx, "owner", "", "another", 5*time.Minute); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "one at a time") {
		t.Errorf("a second while one is open: %v", err)
	}
	// Its end is fixed at the opening: past the cap it is not open,
	// whether or not anybody closed it.
	now = t0.Add(Cap)
	if w, _, _ := s.Window(ctx, ""); w.OpenAt(now) || !w.OpenAt(now.Add(-time.Second)) {
		t.Errorf("at the cap: open %v", w.OpenAt(now))
	}
	if _, err := s.Close(ctx, "place/host", false, "all back"); !errors.Is(err, ErrNone) {
		t.Errorf("closing past the cap: %v", err)
	}
	if done, err := s.CloseAtCap(ctx); !done || err != nil {
		t.Fatalf("closed at the cap: %v %v", done, err)
	}
	w, _, _ = s.Window(ctx, "1")
	if w.Closed == nil || !w.Closed.Cap || w.Closed.By != "cap" || !w.Closed.At.Equal(t0.Add(Cap)) || !w.End().Equal(t0.Add(Cap)) {
		t.Errorf("closed at its cap: %+v", w.Closed)
	}
	if done, _ := s.CloseAtCap(ctx); done {
		t.Error("closed at its cap twice")
	}
}

// TestR10AWindowIsNotOpenedAgainAtOnce: after a window's end, none opens
// for an hour, and no more than three in 24 hours, so that windows one
// after another cannot hold what follows one. Its opener or the owner
// closes it; what the closer says is recorded as its word.
func TestR10AWindowIsNotOpenedAgainAtOnce(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &memLog{}
	s := service(l, &now)
	if _, err := s.Open(ctx, "place/host", "", "a deploy", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(8 * time.Minute)
	if _, err := s.Close(ctx, "place/other", false, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("closed by another place: %v", err)
	}
	w, err := s.Close(ctx, "place/host", false, "every pod is back")
	if err != nil || w.Closed == nil || w.Closed.By != "place/host" || w.Closed.Said != "every pod is back" || !w.End().Equal(t0.Add(8*time.Minute)) {
		t.Fatalf("closed by its opener: %+v, %v", w.Closed, err)
	}
	now = now.Add(time.Minute)
	if _, err := s.Open(ctx, "owner", "", "again", 10*time.Minute); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "from 2026-12-10 08:48 UTC") {
		t.Errorf("opened again at once: %v", err)
	}
	// Nor until the notices have settled it (told what it held and did
	// not come back): one never opens over another's untold failures.
	now = t0.Add(8*time.Minute + Cooldown)
	if _, err := s.Open(ctx, "owner", "", "the second", 10*time.Minute); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "not yet settled") {
		t.Errorf("opened before the last was settled: %v", err)
	}
	settle := func() {
		w, _, _ := s.Window(ctx, "")
		if w.Closed == nil {
			s.CloseWindowAtCap(ctx, w)
		}
		s.Settle(ctx, w, nil, nil)
	}
	settle()
	w, err = s.Open(ctx, "owner", "", "the second", 10*time.Minute)
	if err != nil || w.ID != "2" {
		t.Fatalf("an hour after: %+v %v", w, err)
	}
	// The owner closes his machine's, and his machine the owner's? No:
	// only its opener or the owner.
	now = now.Add(2 * time.Minute)
	if _, err := s.Close(ctx, "place/host", false, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("the machine closes the owner's: %v", err)
	}
	if _, err := s.Close(ctx, "owner", true, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(Cooldown)
	settle()
	if _, err := s.Open(ctx, "place/host", "", "the third", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(Cap + Cooldown)
	settle()
	if _, err := s.Open(ctx, "place/host", "", "the fourth", 10*time.Minute); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "3 windows opened in the last 24 hours") {
		t.Errorf("a fourth in a day: %v", err)
	}
	now = t0.Add(24 * time.Hour)
	if _, err := s.Open(ctx, "place/host", "", "the fourth", 10*time.Minute); err != nil {
		t.Errorf("a day after the first: %v", err)
	}
}

// TestR10TwoOpeningsAtOnce: two openings at one moment take one ID; the
// log keeps the first, and the other is refused.
func TestR10TwoOpeningsAtOnce(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &memLog{}
	s := service(l, &now)
	l.before = func(e dispatch.Event) {
		l.before = nil
		other := Opened{ID: "1", By: "owner", Reason: "the other", Expected: "5m0s", At: now, Ends: now.Add(Cap), Nonce: "theirs"}
		b, _ := json.Marshal(other)
		l.Emit(ctx, dispatch.Event{ID: e.ID, Type: e.Type, Source: Source, Subject: "1", Time: now, Data: b})
	}
	if _, err := s.Open(ctx, "place/host", "", "mine", 10*time.Minute); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "same moment") {
		t.Fatalf("the second at one moment: %v", err)
	}
	if w, _, _ := s.Window(ctx, ""); w.Reason != "the other" {
		t.Errorf("the window open: %+v", w)
	}
}

// TestR10ACloseThatComesAfterTheCaps: the cap's close and the opener's
// at one moment: the log keeps the first; the opener is told its word was
// not recorded.
func TestR10ACloseThatComesAfterTheCaps(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &memLog{}
	s := service(l, &now)
	if _, err := s.Open(ctx, "owner", "", "a deploy", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(Cap - time.Second)
	l.before = func(e dispatch.Event) {
		l.before = nil
		w, _, _ := s.Window(ctx, "1")
		s.CloseWindowAtCap(ctx, w)
	}
	if _, err := s.Close(ctx, "owner", true, "all back"); !errors.Is(err, ErrNone) || !strings.Contains(err.Error(), "had ended at its cap") {
		t.Fatalf("closed after the cap's close: %v", err)
	}
	if w, _, _ := s.Window(ctx, "1"); w.Closed == nil || w.Closed.By != "cap" || w.Closed.Said != "" {
		t.Errorf("closed: %+v", w.Closed)
	}
}

// TestR10WhatAWindowExplains: a Job, pod or session ended, a reading not
// taken, a missed run; never a message, a model switched, a disk low or
// objects with no owner. Its moment is when it happened.
func TestR10WhatAWindowExplains(t *testing.T) {
	s := &Service{Readings: []string{"agent-usage"}}
	at := t0.Add(3 * time.Minute)
	rec := func(typ string, data any) dispatch.Record {
		b, _ := json.Marshal(data)
		return dispatch.Record{Event: dispatch.Event{Type: typ, Time: at.Add(time.Minute), Data: b}}
	}
	for _, c := range []struct {
		r      dispatch.Record
		kind   Kind
		moment time.Time
	}{
		{rec(kube.TypeJobEnded, kube.JobEnded{Job: "j", Template: "agent-desk", Outcome: "failed", Ended: at}), KindJob, at},
		{rec(kube.TypeJobEnded, kube.JobEnded{Job: "j", Template: "agent-usage", Outcome: "failed", Ended: at}), KindReading, at},
		{rec(dispatch.TypeOverran, dispatch.Transition{Attempt: "t#1"}), KindTask, at.Add(time.Minute)},
		{rec(dispatch.TypeNotStarted, dispatch.Transition{}), KindTask, at.Add(time.Minute)},
		{rec(TypeTaskFinished, map[string]string{"state": "failed", "routine": "consolidate"}), KindSession, at.Add(time.Minute)},
		{rec(kube.TypeRunMissed, kube.RunMissed{CronJob: "backup", Tick: at}), KindSchedule, at},
		{rec(dispatch.TypeMissed, dispatch.Transition{}), KindSchedule, at.Add(time.Minute)},
		{rec(disk.TypeUnread, disk.Unread{Since: at}), KindReading, at},
		{rec(owners.TypeUnread, owners.Unread{Since: at}), KindReading, at},
	} {
		kind, moment, ok := s.Explained(c.r)
		if !ok || kind != c.kind || !moment.Equal(c.moment) {
			t.Errorf("%s: %v %s %s", c.r.Type, ok, kind, moment)
		}
	}
	for _, r := range []dispatch.Record{
		rec(kube.TypeJobEnded, kube.JobEnded{Job: "j", Template: "agent-desk", Outcome: "succeeded", Ended: at}),
		rec("message.sent", map[string]string{"from": "session/abc", "to": "owner", "body": "a job failed"}),
		rec("session.model.switched", map[string]any{"tell": true}),
		rec("run.usage", map[string]any{"switched": []string{"x"}}),
		rec(disk.TypeLow, disk.Low{Node: "n"}),
		rec(owners.TypeOrphan, owners.Orphans{}),
		rec(TypeTaskFinished, map[string]string{"state": "done", "routine": "consolidate"}),
	} {
		if kind, _, ok := s.Explained(r); ok {
			t.Errorf("%s is explained, as %s", r.Data, kind)
		}
	}
	// Held by a window its moment falls in, not yet settled: not one
	// from before it opened, nor after its end.
	w := Window{Opened: Opened{ID: "1", At: t0, Ends: t0.Add(Cap)}, Closed: &Closed{At: t0.Add(10 * time.Minute)}}
	for _, c := range []struct {
		at   time.Time
		held bool
	}{{t0.Add(-time.Second), false}, {t0, true}, {t0.Add(10 * time.Minute), true}, {t0.Add(10*time.Minute + time.Second), false}} {
		if _, held := Holds([]Window{w}, c.at); held != c.held {
			t.Errorf("at %s: held %v", c.at, held)
		}
	}
	// A Job that was running at the window's end and that the cluster
	// marked failed within the grace after it is held too; one started
	// after the end, or ended past the grace, is not.
	job := func(started, ended time.Time) dispatch.Record {
		b, _ := json.Marshal(kube.JobEnded{Job: "j", Template: "agent-desk", Outcome: "failed", Started: &started, Ended: ended})
		return dispatch.Record{Event: dispatch.Event{Type: kube.TypeJobEnded, Data: b}}
	}
	end := w.End()
	for _, c := range []struct {
		r    dispatch.Record
		held bool
	}{
		{job(t0.Add(-time.Hour), end.Add(2*time.Minute)), true},
		{job(end.Add(-time.Minute), end.Add(Grace)), true},
		{job(end.Add(time.Second), end.Add(2*time.Minute)), false},
		{job(t0.Add(-time.Hour), end.Add(Grace+time.Second)), false},
		{job(t0.Add(-time.Hour), t0.Add(-time.Minute)), false},
	} {
		if got, held := s.Holding([]Window{w}, c.r); held != c.held || (held && got.ID != "1") {
			t.Errorf("%s: held %v", c.r.Data, held)
		}
	}
	if _, held := s.Holding([]Window{w}, rec(disk.TypeLow, disk.Low{Node: "n"})); held {
		t.Error("a disk low held")
	}
	w.Settled = &Settled{}
	if _, held := Holds([]Window{w}, t0.Add(time.Minute)); held {
		t.Error("held by a settled window")
	}
	if _, held := s.Holding([]Window{w}, job(t0.Add(-time.Hour), end.Add(2*time.Minute))); held {
		t.Error("held by a settled window, after its end")
	}
}

// TestR10WhatCameBack: the dispatcher checks for itself: a task that runs
// or is done, a session with a pod again, a Job of the template that
// succeeded since, a reading taken since, a watch that reads again; not
// a missed run that has not run since.
func TestR10WhatCameBack(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(3 * time.Minute)
	session := func(id string) dispatch.TaskSpec {
		return dispatch.TaskSpec{Payload: json.RawMessage(`{"env":{"TASK_SESSION":"` + id + `"}}`)}
	}
	l := &memLog{tasks: map[string]dispatch.TaskStatus{
		"lifecycle-start/s1":   {Spec: session("s1"), State: dispatch.Failed},
		"message/m9":           {Spec: session("s1"), State: dispatch.Running},
		"lifecycle-start/s2":   {Spec: session("s2"), State: dispatch.Failed},
		"nightly":              {State: dispatch.Running},
		"backup-1":             {State: dispatch.Failed},
		"lifecycle-compact/s3": {Spec: session("s3"), State: dispatch.Done},
	}, marks: map[string][]byte{}}
	s := service(l, &at)
	jobOf := func(tmpl, task string) dispatch.Record {
		return l.add(kube.TypeJobEnded, tmpl, at, kube.JobEnded{Job: tmpl + "-1", Template: tmpl, Task: task, Outcome: "failed", Ended: at})
	}
	s1, s2, nightly, backup, s3 := jobOf("agent-lead", "lifecycle-start/s1"), jobOf("agent-lead", "lifecycle-start/s2"), jobOf("agent-dreamer", "nightly"), jobOf("backup", "backup-1"), jobOf("agent-lead", "lifecycle-compact/s3")
	copyJob := jobOf("session-tier", "")
	copyAgain := jobOf("session-tier", "")
	byName := func(name string, outcome string) dispatch.Record {
		return l.add(kube.TypeJobEnded, name, at, kube.JobEnded{Job: name, Template: name, By: "by-hand", Outcome: outcome, Ended: at})
	}
	copyS5 := byName("copy-s5-1765350000", "failed")
	copyS6 := byName("copy-s6-1765350000", "failed")
	usage := jobOf("agent-usage", "")
	missed := l.add(kube.TypeRunMissed, "agent-x", at, kube.RunMissed{CronJob: "agent-x", Tick: at})
	unread := l.add(disk.TypeUnread, "", at, disk.Unread{Since: at})
	sandbox := l.add(owners.TypeUnread, "", at, owners.Unread{Since: at})
	routine := l.add(TypeTaskFinished, "t-1", at, map[string]string{"state": "failed", "routine": "consolidate"})
	l.add(dispatch.TypeStarted, "message/m9", at.Add(time.Minute), dispatch.Transition{})
	l.add(kube.TypeJobEnded, "session-tier", at.Add(time.Minute), kube.JobEnded{Job: "tier-2", Template: "session-tier", Outcome: "succeeded"})
	l.add("usage.observed", "m", at.Add(time.Minute), map[string]any{}) // the meter's, from any call: not a reading taken
	l.recs[len(l.recs)-1].Source = "proxy"
	usageMissed := jobOf("agent-usage", "")
	l.add("usage.observed", "m", at.Add(2*time.Minute), map[string]any{})
	l.recs[len(l.recs)-1].Source = "agent/usage/usage-reading"
	usageLate := jobOf("agent-usage", "")
	l.add("usage.observed", "m", at.Add(3*time.Minute), map[string]any{})
	l.recs[len(l.recs)-1].Source = "proxy"
	byName("copy-s5-1765350400", "succeeded")
	l.marks[disk.MarkName] = []byte(`{"nodes":{}}`)
	l.marks[owners.MarkName] = []byte(`{"failing_since":"2026-12-10T07:43:00Z"}`)
	for _, c := range []struct {
		name string
		r    dispatch.Record
		back bool
		how  string
	}{
		{"a session woken by a message", s1, true, "its session has a pod again"},
		{"a session with no pod since", s2, false, "its session has no pod since"},
		{"a task that runs again", nightly, true, "its task runs again"},
		{"a failed task", backup, false, "its task is failed"},
		{"a task done", s3, true, "its task is done"},
		{"a copy, made again since", copyJob, true, "succeeded since"},
		{"the copy that succeeded is after both", copyAgain, true, "succeeded since"},
		{"a reading", usage, true, "a reading was taken since"},
		{"a reading the job took again", usageMissed, true, "a reading was taken since"},
		{"a reading after which only the meter's came", usageLate, false, "no Job of agent-usage succeeded since"},
		{"a session's copy made again by name", copyS5, true, "a Job of copy-s5 succeeded since"},
		{"a session's copy not made again", copyS6, false, "no Job of copy-s6 succeeded since"},
		{"a missed run not run since", missed, false, "it has not run since"},
		{"the disk watch reads again", unread, true, "it reads again"},
		{"the sandbox watch still cannot", sandbox, false, "it still cannot read"},
		{"a routine's failed task", routine, false, "does not run again by itself"},
	} {
		b, err := s.Came(ctx, c.r)
		if err != nil || b.Back != c.back || !strings.Contains(b.How, c.how) {
			t.Errorf("%s: %+v %v", c.name, b, err)
		}
	}
	// A Job of a template that failed after the last success is not back.
	late := jobOf("session-tier", "")
	if b, _ := s.Came(ctx, late); b.Back {
		t.Errorf("a copy that failed last: %+v", b)
	}
}

// TestR10WhatIsNotBack: what the dispatcher has not seen come back is not
// counted back: a missed run whose CronJob has not run since (or only a
// Job that started before the tick); a missed schedule whose latest
// tick's task has not run; a task that overran and runs no new attempt,
// or overran again; a Job whose kind succeeded only in a Job that was
// already running when it started.
func TestR10WhatIsNotBack(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(3 * time.Minute)
	l := &memLog{tasks: map[string]dispatch.TaskStatus{}, marks: map[string][]byte{}}
	s := service(l, &at)
	tick := at.Add(-time.Minute)
	before, after := tick.Add(-time.Hour), tick.Add(time.Minute)

	backup := l.add(kube.TypeRunMissed, "agent-backup", tick, kube.RunMissed{CronJob: "agent-backup", Tick: tick})
	l.add(kube.TypeJobEnded, "agent-backup", at.Add(time.Second), kube.JobEnded{Job: "agent-backup-1", Template: "agent-backup", Outcome: "succeeded", Started: &before})
	dreamer := l.add(kube.TypeRunMissed, "agent-dreamer", tick, kube.RunMissed{CronJob: "agent-dreamer", Tick: tick})
	l.add(kube.TypeJobEnded, "agent-dreamer", at.Add(2*time.Second), kube.JobEnded{Job: "agent-dreamer-2", Template: "agent-dreamer", Outcome: "succeeded", Started: &after})

	missed := func(name string, state dispatch.State) dispatch.Record {
		l.tasks[dispatch.ScheduledTaskID(name, tick)] = dispatch.TaskStatus{State: state}
		return l.add(dispatch.TypeMissed, name, at, dispatch.Transition{Tick: &tick, Skipped: 2})
	}
	waits, runs := missed("nightly", dispatch.Pending), missed("hourly", dispatch.Running)

	overran := func(id string, at time.Time) dispatch.Record {
		return l.add(dispatch.TypeOverran, id, at, dispatch.Transition{Attempt: dispatch.AttemptName(id, 1)})
	}
	l.tasks["hung"] = dispatch.TaskStatus{State: dispatch.Running}
	hung := overran("hung", at)
	l.tasks["retried"] = dispatch.TaskStatus{State: dispatch.Running}
	retried := overran("retried", at)
	l.add(dispatch.TypeStarted, "retried", at.Add(time.Minute), dispatch.Transition{Attempt: dispatch.AttemptName("retried", 2)})
	l.tasks["loops"] = dispatch.TaskStatus{State: dispatch.Running}
	loops := overran("loops", at)
	l.add(dispatch.TypeStarted, "loops", at.Add(time.Minute), dispatch.Transition{Attempt: dispatch.AttemptName("loops", 2)})
	l.add(dispatch.TypeOverran, "loops", at.Add(2*time.Minute), dispatch.Transition{Attempt: dispatch.AttemptName("loops", 2)})
	l.add(dispatch.TypeStarted, "loops", at.Add(3*time.Minute), dispatch.Transition{Attempt: dispatch.AttemptName("loops", 3)})
	l.tasks["finished"] = dispatch.TaskStatus{State: dispatch.Done}
	finished := overran("finished", at)

	started := at.Add(-time.Minute)
	earlier := at.Add(-time.Hour)
	tier := l.add(kube.TypeJobEnded, "session-tier", at, kube.JobEnded{Job: "tier-1", Template: "session-tier", Outcome: "failed", Started: &started, Ended: at})
	l.add(kube.TypeJobEnded, "session-tier", at.Add(time.Second), kube.JobEnded{Job: "tier-0", Template: "session-tier", Outcome: "succeeded", Started: &earlier})

	for _, c := range []struct {
		name string
		r    dispatch.Record
		back bool
		how  string
	}{
		{"a missed run whose only success since started before the tick", backup, false, "it has not run since"},
		{"a missed run run since", dreamer, true, "it has run since"},
		{"a missed schedule whose latest task waits", waits, false, "its task is pending"},
		{"a missed schedule whose latest task runs", runs, true, "its task runs again"},
		{"an overran task with no attempt since", hung, false, "no attempt started since it overran"},
		{"an overran task with a new attempt", retried, true, "a new attempt"},
		{"an overran task that overran again", loops, false, "overran again since"},
		{"an overran task done", finished, true, "its task is done"},
		{"a Job whose kind succeeded only in one already running", tier, false, "no Job of session-tier succeeded since"},
	} {
		b, err := s.Came(ctx, c.r)
		if err != nil || b.Back != c.back || !strings.Contains(b.How, c.how) {
			t.Errorf("%s: %+v %v", c.name, b, err)
		}
	}
}

// TestR10AHoldWhoseEventIsGoneIsNotDropped: a hold of the window whose
// event the log does not have where it says is listed, not back.
func TestR10AHoldWhoseEventIsGoneIsNotDropped(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &memLog{tasks: map[string]dispatch.TaskStatus{}, marks: map[string][]byte{}}
	s := service(l, &now)
	w, err := s.Open(ctx, "owner", "", "a deploy", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	l.add(TypeWithheld, "x", now, map[string]any{"title": "agent-x failed", "event": "job.ended/agent-x/1", "about": kube.TypeJobEnded, "window": w.ID, "event_seq": 99})
	held, err := s.Held(ctx, w)
	if err != nil || len(held) != 1 || held[0].Back.Back || !held[0].Missing || held[0].Event != "job.ended/agent-x/1" || held[0].Title != "agent-x failed" {
		t.Fatalf("held: %+v %v", held, err)
	}
}

// fakeSessions are the lifecycle's sessions as the windows read them.
type fakeSessions struct {
	sessions map[string]records.Session
	children map[string][]records.Task
	timed    []message.Timed
}

func (f fakeSessions) Session(_ context.Context, id string) (records.Session, bool, error) {
	x, ok := f.sessions[id]
	return x, ok, nil
}

func (f fakeSessions) Children(_ context.Context, task string) ([]records.Task, error) {
	return f.children[task], nil
}

func (f fakeSessions) Timed(_ context.Context, session string) ([]message.Timed, error) {
	var out []message.Timed
	for _, t := range f.timed {
		if t.To == message.SessionAddress(session) {
			out = append(out, t)
		}
	}
	return out, nil
}

type failingSessions struct{ fakeSessions }

func (failingSessions) Session(context.Context, string) (records.Session, bool, error) {
	return records.Session{}, false, errors.New("the records are down")
}

// TestR10AnIdleSessionWokenOnDemandIsNotNeededBack (ADR
// new-after-stop-noise): a lifecycle session idle when its pod failed in a
// window, whose pod is made only when it is woken (hot or cold, or still
// on record with the pod that went), with nothing that wakes it by
// itself, counts as back, said apart; one in a turn, or that held a
// registered command, an open child task, a message asked for at a time
// or a wake on its record, is expected back and not back until it has a
// pod again, saying what it waited on. Without the sessions' records, as
// before.
func TestR10AnIdleSessionWokenOnDemandIsNotNeededBack(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(3 * time.Minute)
	started := t0.Add(-2 * time.Hour)
	code := 0
	earlier := started.Add(-time.Hour)
	l := &memLog{tasks: map[string]dispatch.TaskStatus{}, marks: map[string][]byte{}}
	f := fakeSessions{sessions: map[string]records.Session{}, children: map[string][]records.Task{}}
	s := service(l, &at)
	s.Sessions = &f
	pod := func(id string, x records.Session) dispatch.Record {
		x.ID, x.Task = id, "t-"+id
		if x.Activity == "" {
			x.Activity = records.NoHarn
		}
		f.sessions[id] = x
		task := "lifecycle-wake/" + id
		l.tasks[task] = dispatch.TaskStatus{Spec: dispatch.TaskSpec{Payload: json.RawMessage(`{"env":{"TASK_SESSION":"` + id + `"}}`)}, State: dispatch.Failed}
		return l.add(kube.TypeJobEnded, "agent-studio", at, kube.JobEnded{Job: "wake-" + id, Template: "agent-studio", Task: task, Outcome: "failed", Started: &started, Ended: at})
	}
	exited := at.Add(time.Minute)
	idleHot := pod("idle-hot", records.Session{Tier: records.TierHot})
	idleCold := pod("idle-cold", records.Session{Tier: records.TierCold})
	idleUnreconciled := pod("idle-pod", records.Session{Tier: records.TierPod, Activity: records.Idle, Pod: "wake-idle-pod-x"})
	doneCommand := pod("done-command", records.Session{Tier: records.TierHot, Commands: []records.Command{
		{Cmd: "go test ./...", Started: earlier, Exited: &started, Code: &code}}})
	inTurn := pod("in-turn", records.Session{Tier: records.TierHot, TurnFailed: at.Add(time.Minute), TurnError: "its pod ended during the turn"})
	inTurnUnreconciled := pod("in-turn-pod", records.Session{Tier: records.TierPod, Activity: records.Turn})
	command := pod("command", records.Session{Tier: records.TierHot, Commands: []records.Command{
		{Cmd: "scripts/test.sh --strict", Started: started.Add(time.Minute), Exited: &exited}}})
	held := pod("held", records.Session{Tier: records.TierHeld, Activity: records.NoHarn})
	child := pod("child", records.Session{Tier: records.TierHot})
	f.children["t-child"] = []records.Task{{ID: "t-kid", State: records.Open}, {ID: "t-kid-done", State: records.Done}}
	timed := pod("timed", records.Session{Tier: records.TierHot})
	f.timed = []message.Timed{{ID: "tm1", To: message.SessionAddress("timed"), At: at.Add(time.Hour)}}
	waiting := pod("waiting", records.Session{Tier: records.TierHot, Wakes: []records.Wake{{Kind: "message", Ref: "m1", At: at}}})
	archived := pod("archived", records.Session{Tier: records.TierArchive})
	ended := pod("ended", records.Session{Tier: records.TierHot, Ended: at.Add(-time.Hour)})
	// A turn already cut at a limit when the stop came: the runner puts it
	// hot with no failed turn, its hot record saying it was in a turn.
	cutInTurn := pod("cut-in-turn", records.Session{Tier: records.TierHot, Cut: "budget"})
	l.add(TypeSessionHot, "cut-in-turn", at.Add(time.Minute), map[string]any{"detail": map[string]string{"activity": records.Turn}, "activity": records.NoHarn})
	// Idle when the runner put it hot; in a turn only in a pod before.
	idleHotRecord := pod("idle-hot-record", records.Session{Tier: records.TierHot})
	l.add(TypeSessionHot, "idle-hot-record", at.Add(time.Minute), map[string]any{"detail": map[string]string{"activity": records.Idle}})
	l.add(TypeSessionHot, "idle-hot-record", earlier, map[string]any{"detail": map[string]string{"activity": records.Turn}})
	woken := pod("woken", records.Session{Tier: records.TierPod, Activity: records.Turn})
	l.tasks["lifecycle-wake/woken-2"] = dispatch.TaskStatus{Spec: dispatch.TaskSpec{Payload: json.RawMessage(`{"env":{"TASK_SESSION":"woken"}}`)}, State: dispatch.Running}
	l.add(dispatch.TypeStarted, "lifecycle-wake/woken-2", at.Add(time.Minute), dispatch.Transition{})

	for _, c := range []struct {
		name           string
		r              dispatch.Record
		back, onDemand bool
		how            string
	}{
		{"idle and hot", idleHot, true, true, "not needed back: idle when its pod went"},
		{"idle and cold", idleCold, true, true, "(it is cold)"},
		{"idle, its record not yet off the pod that went", idleUnreconciled, true, true, "(it is hot)"},
		{"idle, a command that exited before", doneCommand, true, true, "not needed back"},
		{"in a turn", inTurn, false, false, "expected back: it was in a turn"},
		{"in a turn, its record not yet off the pod", inTurnUnreconciled, false, false, "it was in a turn"},
		{"a registered command that ended with its pod", command, false, false, "a registered command (scripts/test.sh --strict)"},
		{"a pod held for its commands", held, false, false, "its pod held its registered commands"},
		{"an open child task", child, false, false, "an open child task (t-kid)"},
		{"a message asked for at a time", timed, false, false, "a message asked for at"},
		{"a message waits for it", waiting, false, false, "a wake on its record (message)"},
		{"archived: as before", archived, false, false, "its session has no pod since"},
		{"ended: as before", ended, false, false, "its session has no pod since"},
		{"woken since", woken, true, false, "its session has a pod again"},
		{"a turn cut at a limit, put hot by the runner", cutInTurn, false, false, "expected back: it was in a turn"},
		{"idle as the runner put it hot", idleHotRecord, true, true, "not needed back"},
	} {
		b, err := s.Came(ctx, c.r)
		if err != nil || b.Back != c.back || b.OnDemand != c.onDemand || !strings.Contains(b.How, c.how) {
			t.Errorf("%s: %+v %v", c.name, b, err)
		}
	}
	// A record that cannot be read: expected back, said, and no error,
	// so that the other holds are told.
	s.Sessions = failingSessions{}
	if b, err := s.Came(ctx, idleHot); err != nil || b.Back || !strings.Contains(b.How, "its session's record could not be read") {
		t.Errorf("a record not read: %+v %v", b, err)
	}
	// Without the sessions' records every session's pod is expected back,
	// as before.
	s.Sessions = nil
	if b, err := s.Came(ctx, idleHot); err != nil || b.Back || b.How != "its session has no pod since" {
		t.Errorf("without the records: %+v %v", b, err)
	}
}
