package notice

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
)

// TestR10_AScheduledRunHeldBeforeItStartsIsToldItDidNotRun: a schedule's
// routine that the platform held from starting until its time to start
// was over is told once as one that did not run, with why and since when,
// and not as a failure (ADR new-scheduled-held); its task's end
// (cancelled) is not told again. A scheduled Job's task not started by its
// start_by is told still waiting, since its tick.
func TestR10_AScheduledRunHeldBeforeItStartsIsToldItDidNotRun(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	log := &explained{fakeLog: &fakeLog{}, st: dispatch.TaskStatus{Spec: dispatch.TaskSpec{Class: "backup"},
		Reason: dispatch.Reason{Kind: dispatch.ReasonAdmission, Detail: "the five-hour window is at 93% and resets at 14:30 UTC; this task can wait"}}}
	n := &Notifier{Log: log, Class: "notify", Context: "a-context-of-some-length-that-a-real-cluster-often-has-0123456789", Namespace: "ns",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	nr := records.NotRun{Scheduled: "agent-assistant@2026-12-16T14:00:00Z", Routine: "newsletter", Agent: "assistant", Session: "e0117ffc",
		Until: time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC), By: "start_by",
		Why:   "for disk: new sessions wait while the free space of the disk where sessions' volumes are (image) is under 28.0 GiB (dispatcher.disk.admitBelow); held since 13:39 UTC, 29.0 GiB free at the last reading; they start, in order, once it is back above 30.8 GiB free",
		Since: since, Next: time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC), Rest: []string{"digest"}}
	b, _ := json.Marshal(nr)
	task := "tr-agent-assistant-2026-12-16t14-00-00z-newsletter"
	no, ok := n.Compose(ctx, dispatch.Record{Event: dispatch.Event{ID: TypeRoutineNotRun + "/" + task, Type: TypeRoutineNotRun, Subject: task, Data: b}})
	if !ok {
		t.Fatal("no notice for a routine that did not run")
	}
	if no.Title != "The routine newsletter of assistant did not run" {
		t.Errorf("title %q", no.Title)
	}
	for _, want := range []string{"did not run the routine newsletter of agent assistant", "held since 13:39 UTC", "(since 2026-12-16 14:00 UTC)",
		"until 2026-12-17 02:00 UTC (start_by)", "nothing of it ran, and it did not fail", "(digest)", "next run is at 2026-12-17 14:00 UTC",
		"dispatch task show " + task} {
		if !strings.Contains(no.Text, want) {
			t.Errorf("the notice lacks %q: %q", want, no.Text)
		}
	}
	if strings.Contains(no.Title+no.Text, "failed") {
		t.Errorf("told as a failure: %q", no.Text)
	}
	if c := utf8.RuneCountInString(no.Text); c > Most {
		t.Errorf("%d characters, past %d", c, Most)
	}
	// Its task's end, cancelled as not run, is no notice of its own.
	fin, _ := json.Marshal(map[string]any{"state": "cancelled", "first": "did not run: ...", "routine": "newsletter", "agent": "assistant", "scheduled": nr.Scheduled, "not_run": true})
	if _, ok := n.Compose(ctx, dispatch.Record{Event: dispatch.Event{ID: "lifecycle.task.finished/" + task, Type: TypeTaskFinished, Subject: task, Data: fin}}); ok {
		t.Error("the not-run routine's task's end was told too")
	}

	// A Job's tick not started by its start_by: still waiting, why, since its tick.
	at := time.Date(2026, 12, 16, 11, 17, 0, 0, time.UTC)
	tr, _ := json.Marshal(dispatch.Transition{StartBy: &at})
	no, ok = n.Compose(ctx, dispatch.Record{Event: dispatch.Event{ID: "x", Type: dispatch.TypeNotStarted, Subject: "backup@2026-12-16T10:47:00Z", Data: tr}})
	if !ok || !strings.Contains(no.Text, "still waiting to") || !strings.Contains(no.Text, "five-hour window is at 93%") ||
		!strings.Contains(no.Text, "waited since its tick at 2026-12-16 10:47 UTC") || strings.Contains(no.Text, "failed") {
		t.Errorf("a Job's tick not started: %v %q", ok, no.Text)
	}
}
