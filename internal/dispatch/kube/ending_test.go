package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
)

// before reads the test log like the dispatcher's Before: events of a type
// about a subject, the latest first (seq is ignored: all are before).
func (l *log) before(_ context.Context, typ, subject string, _ int64, n int) ([]dispatch.Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []dispatch.Record
	for i := len(l.events) - 1; i >= 0 && len(out) < n; i-- {
		if e := l.events[i]; e.Type == typ && e.Subject == subject {
			out = append(out, dispatch.Record{Seq: int64(i + 1), Event: e})
		}
	}
	return out, nil
}

// TestAJobTheDispatcherEndedOnPurposeIsNotAFailure: a Job whose end the
// dispatcher recorded (job.ending) before it ended it is recorded in its
// job.ended as ended by the dispatcher, with that cause, and its
// attempt's end says so instead of a failure; a Job that failed of itself
// beside it is recorded as before; and while the log cannot be read,
// nothing is recorded, to be read again at the next look.
func TestAJobTheDispatcherEndedOnPurposeIsNotAFailure(t *testing.T) {
	f, c := newFakeAPI(t)
	f.jobs["message-1-1"] = endedJob("message-1-1", "u1", "failed", map[string]any{
		AnnotationTask: "message-1", AnnotationAttempt: "message-1#1", AnnotationClass: "agent-director"})
	f.jobs["message-2-1"] = endedJob("message-2-1", "u2", "failed", map[string]any{
		AnnotationTask: "message-2", AnnotationAttempt: "message-2#1", AnnotationClass: "agent-director"})
	var l log
	ctx := context.Background()
	cause := "its session 5884b385 of task t1210-2017-0417091b ended: its task is cancelled"
	// The Job failed at 10:03:00, half a minute after the mark.
	mark := time.Date(2026, 11, 24, 10, 2, 30, 0, time.UTC)
	if err := l.emit(ctx, Ending(JobEnding{Job: "message-1-1", UID: "u1", Cause: "an earlier cause"}, "lifecycle", mark.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	// The latest word on the Job is the one that counts.
	if err := l.emit(ctx, Ending(JobEnding{Job: "message-1-1", UID: "u1", Cause: cause}, "lifecycle", mark)); err != nil {
		t.Fatal(err)
	}

	failing := errors.New("the log is down")
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Before: func(context.Context, string, string, int64, int) ([]dispatch.Record, error) { return nil, failing }}
	if _, err := w.Sync(ctx); !errors.Is(err, failing) {
		t.Fatalf("a look with the log unread: %v", err)
	}
	for _, e := range l.all() {
		if e.Type == TypeJobEnded {
			t.Fatalf("recorded %s while the log could not say whether the dispatcher ended it", e.ID)
		}
	}

	w.Before = l.before
	if _, err := w.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	ended := map[string]JobEnded{}
	finished := map[string]dispatch.Finished{}
	for _, e := range l.all() {
		switch e.Type {
		case TypeJobEnded:
			var j JobEnded
			json.Unmarshal(e.Data, &j)
			ended[j.Job] = j
		case dispatch.TypeFinished:
			var fin dispatch.Finished
			json.Unmarshal(e.Data, &fin)
			finished[fin.Attempt] = fin
		}
	}
	if j := ended["message-1-1"]; j.Outcome != "failed" || j.EndedBy != cause {
		t.Errorf("the Job the dispatcher ended: %+v", j)
	}
	if fin := finished["message-1#1"]; fin.Outcome != dispatch.OutcomeFailed || fin.MayHaveWorked ||
		fin.Message != "job message-1-1 was ended by the dispatcher: "+cause {
		t.Errorf("its attempt's end: %+v", fin)
	}
	if j := ended["message-2-1"]; j.Outcome != "failed" || j.EndedBy != "" {
		t.Errorf("the Job that failed of itself: %+v", j)
	}
	if fin := finished["message-2#1"]; !strings.Contains(fin.Message, "failed: BackoffLimitExceeded") {
		t.Errorf("its attempt's end: %+v", fin)
	}
}

// TestAMarkCountsOnlyForItsJobAndItsTime: the dispatcher's mark is taken
// for a Job's end only when it is the latest about the Job and not
// withdrawn (the pod's delete failed, and the pod failed of itself
// after), of that Job (its UID; made after the Job was), readable, and
// before the failure by at most EndingWithin; a Job that failed before
// the dispatcher meant to end it failed of itself. Any other is told as a
// failure. A mark that asks to be told (a turn cut at its limit) is
// recorded as such.
func TestAMarkCountsOnlyForItsJobAndItsTime(t *testing.T) {
	failedAt := time.Date(2026, 11, 24, 10, 3, 0, 0, time.UTC) // endedJob's
	attempt := func(n string) map[string]any {
		return map[string]any{AnnotationTask: "message-" + n, AnnotationAttempt: "message-" + n + "#1", AnnotationClass: "agent-director"}
	}
	cases := []struct {
		name    string
		created string // the Job's creationTimestamp
		marks   []dispatch.Event
		want    string // the cause recorded; "" for a failure told
		told    bool
	}{
		{name: "a mark half a minute before", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-30*time.Second))},
			want: "its task is cancelled"},
		{name: "in the same second, the cluster's time truncated", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(700*time.Millisecond))},
			want: "its task is cancelled"},
		{name: "a mark withdrawn when the delete failed", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-40*time.Second)),
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its pod was not deleted", Withdrawn: true}, "lifecycle", failedAt.Add(-40*time.Second))}},
		{name: "marked again after a withdrawal", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-90*time.Second)),
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its pod was not deleted", Withdrawn: true}, "lifecycle", failedAt.Add(-90*time.Second)),
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-30*time.Second))},
			want: "its task is cancelled"},
		{name: "a mark of another Job of the same name", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "another", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-30*time.Second))}},
		{name: "a mark made before the Job was", created: "2026-11-24T10:02:00Z", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-2*time.Minute))}},
		{name: "a mark long before the failure", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(-EndingWithin-time.Second))}},
		{name: "a failure before the mark", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its task is cancelled"}, "lifecycle", failedAt.Add(3*time.Second))}},
		{name: "a mark that cannot be read", marks: []dispatch.Event{
			{ID: TypeJobEnding + "/j/x", Type: TypeJobEnding, Source: "lifecycle", Subject: "j", Time: failedAt.Add(-30 * time.Second), Data: []byte(`"?"`)}}},
		{name: "a turn cut at its task's limit, told", marks: []dispatch.Event{
			Ending(JobEnding{Job: "j", UID: "u", Cause: "its turn was cut at its task's limit", Tell: true}, "lifecycle", failedAt.Add(-30*time.Second))},
			want: "its turn was cut at its task's limit", told: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, cl := newFakeAPI(t)
			job := endedJob("j", "u", "failed", attempt("1"))
			if c.created != "" {
				job["metadata"].(map[string]any)["creationTimestamp"] = c.created
			}
			f.jobs["j"] = job
			var l log
			ctx := context.Background()
			for _, m := range c.marks {
				if err := l.emit(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			w := &Watcher{Client: cl, Emit: l.emit, Before: l.before, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if _, err := w.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			var got *JobEnded
			var fin dispatch.Finished
			for _, e := range l.all() {
				switch e.Type {
				case TypeJobEnded:
					var j JobEnded
					json.Unmarshal(e.Data, &j)
					got = &j
				case dispatch.TypeFinished:
					json.Unmarshal(e.Data, &fin)
				}
			}
			if got == nil {
				t.Fatal("no job.ended")
			}
			if got.EndedBy != c.want || got.EndedTold != c.told {
				t.Errorf("recorded ended_by_dispatcher %q, told %v; want %q, %v", got.EndedBy, got.EndedTold, c.want, c.told)
			}
			if c.want == "" && !strings.Contains(fin.Message, "failed: BackoffLimitExceeded") {
				t.Errorf("its attempt's end: %+v", fin)
			}
		})
	}
}
