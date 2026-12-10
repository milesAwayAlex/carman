package notice

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
)

// TestAJobTheDispatcherEndedOnPurposeIsNotToldAsAFailure: a Job whose end
// the watcher recorded as the dispatcher's (its task cancelled, its
// session ended) is not told to the owner as a failure: its notice is
// recorded as notice.withheld, with the cause, in words that say the
// dispatcher ended it. A Job that failed of itself is told as before, and
// a scheduled run the dispatcher ended does not stand for the run before
// a failure of the same schedule.
func TestAJobTheDispatcherEndedOnPurposeIsNotToldAsAFailure(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx) // its place: the log's end
	at := time.Date(2026, 12, 10, 20, 42, 0, 0, time.UTC)
	cause := "its session 5884b385 of task t1210-2017-0417091b ended: its task is cancelled"
	f.add(kube.TypeJobEnded, "agent-director", kube.JobEnded{Job: "message-1210-2027-fce780314132-xd4edfa1f-1", Template: "agent-director",
		By: "dispatcher", Task: "message-1210-2027", Attempt: "a1", Outcome: "failed", Reason: "BackoffLimitExceeded", Ended: at,
		Why: &kube.Why{PodReason: "Evicted"}, EndedBy: cause})
	f.add(kube.TypeJobEnded, "agent-builder", kube.JobEnded{Job: "message-2-1", Template: "agent-builder",
		By: "dispatcher", Task: "message-2", Attempt: "a1", Outcome: "failed", Reason: "BackoffLimitExceeded", Ended: at})
	// The hourly tool cache: a run the dispatcher ended, then one that
	// failed after a success before it is withheld as a first failure.
	started := func(h int) *time.Time { x := at.Add(time.Duration(h) * time.Hour); return &x }
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-1", Template: "tool-cache", By: "cronjob", Outcome: "succeeded", Started: started(-2)})
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-2", Template: "tool-cache", By: "cronjob", Outcome: "failed",
		Reason: "BackoffLimitExceeded", Started: started(-1), EndedBy: "the dispatcher ended it"})
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-3", Template: "tool-cache", By: "cronjob", Outcome: "failed",
		Reason: "BackoffLimitExceeded", Started: started(0)})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var told []string
	for _, s := range f.submitted {
		p, _ := kube.ParsePayload(s.Payload)
		told = append(told, p.Env["TASK_TITLE"])
	}
	if !slices.Equal(told, []string{"agent-builder failed"}) {
		t.Errorf("told %q; want only the Job that failed of itself", told)
	}
	withheld := map[string]Given{}
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			var g Given
			json.Unmarshal(r.Data, &g)
			withheld[r.Subject+"/"+g.Title] = g
		}
	}
	g, ok := withheld["agent-director/agent-director was ended by the dispatcher"]
	if !ok || g.EndedBy != cause || g.Damped != "" || g.About != kube.TypeJobEnded ||
		!strings.Contains(g.Text, "ended by the dispatcher on purpose") || !strings.Contains(g.Text, cause) || strings.Contains(g.Text, "failed") {
		t.Errorf("the Job the dispatcher ended is recorded as %+v (of %v)", g, withheld)
	}
	if g, ok := withheld["tool-cache/tool-cache failed"]; !ok || !strings.Contains(g.Damped, "tool-cache-1") {
		t.Errorf("the tool cache's failure after a run the dispatcher ended: %+v (of %v)", g, withheld)
	}
	if _, ok := withheld["tool-cache/tool-cache was ended by the dispatcher"]; !ok {
		t.Errorf("the tool cache's run the dispatcher ended is not recorded withheld: %v", withheld)
	}
}

// TestAnOverrunTheDispatcherEndedIsTold: a Job the dispatcher ended on
// purpose but asked to be told (a turn cut at its task's limit) is told,
// in words that say the dispatcher ended it, not withheld; and a failure
// after a run the dispatcher ended is told when the real run before that
// failed too.
func TestAnOverrunTheDispatcherEndedIsTold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := time.Date(2026, 12, 10, 20, 42, 0, 0, time.UTC)
	cause := "its session 5884b385 of task t1 ended: its turn was cut at its task's limit"
	f.add(kube.TypeJobEnded, "agent-director", kube.JobEnded{Job: "message-1-1", Template: "agent-director",
		By: "dispatcher", Task: "message-1", Attempt: "a1", Outcome: "failed", Reason: "BackoffLimitExceeded", Ended: at,
		EndedBy: cause, EndedTold: true})
	started := func(h int) *time.Time { x := at.Add(time.Duration(h) * time.Hour); return &x }
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-1", Template: "tool-cache", By: "cronjob", Outcome: "failed",
		Reason: "BackoffLimitExceeded", Started: started(-2)})
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-2", Template: "tool-cache", By: "cronjob", Outcome: "failed",
		Reason: "BackoffLimitExceeded", Started: started(-1), EndedBy: "the dispatcher ended it"})
	f.add(kube.TypeJobEnded, "tool-cache", kube.JobEnded{Job: "tool-cache-3", Template: "tool-cache", By: "cronjob", Outcome: "failed",
		Reason: "BackoffLimitExceeded", Started: started(0)})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var told []string
	for _, s := range f.submitted {
		p, _ := kube.ParsePayload(s.Payload)
		told = append(told, p.Env["TASK_TITLE"])
		if p.Env["TASK_TITLE"] == "agent-director was ended by the dispatcher" && !strings.Contains(p.Env["TASK_TEXT"], "cut at its task") {
			t.Errorf("the overrun is told without its cause: %s", p.Env["TASK_TEXT"])
		}
	}
	slices.Sort(told)
	if want := []string{"agent-director was ended by the dispatcher", "tool-cache failed", "tool-cache failed"}; !slices.Equal(told, want) {
		t.Errorf("told %q; want %q", told, want)
	}
}
