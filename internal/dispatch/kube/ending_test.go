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
	if err := l.emit(ctx, Ending("message-1-1", cause, "lifecycle", time.Now())); err != nil {
		t.Fatal(err)
	}
	// A second word on the same Job is refused: the first cause stands.
	_ = l.emit(ctx, Ending("message-1-1", "another cause", "lifecycle", time.Now()))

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
