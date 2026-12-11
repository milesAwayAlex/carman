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

// R10, a session's pod at its deadline (ADR new-deadline-not-failure): the
// Job of a lifecycle session's pod that its deadline ended (start, wake,
// attach, message; a held lead's after 12 hours, the owner's idle
// conversation's after 24, on 2026-12-11) is not told as a failure: its
// notice is recorded withheld, saying it is the pod's ordinary end, and
// not damped. A Job of no session at its deadline, and a session's pod
// that failed of itself (killed for memory, waited out its volume), are
// told as before.
func TestR10_ASessionsPodAtItsDeadlineIsNotToldAsAFailure(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	runs := true
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		SessionDeadlines: func() bool { return runs }}
	n.Pass(ctx)
	at := time.Date(2026, 12, 11, 9, 3, 16, 0, time.UTC)
	started := at.Add(-12 * time.Hour)
	code := 0
	deadline := &kube.Why{Message: "Job was active longer than specified deadline", Killed: "deadline"}
	f.add(kube.TypeJobEnded, "agent-lead", kube.JobEnded{Job: "lifecycle-start-5e5f4df7-fd03-4472-b709-dc4d750b2f0-xb5075a01-1", Template: "agent-lead",
		By: "dispatcher", Task: "lifecycle-start/5e5f4df7-fd03-4472-b709-dc4d750b2f0e", Attempt: "a1", Outcome: "failed", Reason: "DeadlineExceeded",
		ExitCode: &code, Started: &started, Ended: at, Session: "5e5f4df7-fd03-4472-b709-dc4d750b2f0e", Why: deadline})
	f.add(kube.TypeJobEnded, "agent-director", kube.JobEnded{Job: "lifecycle-attach-689bc97c-548a-4dea-be5e-cfbe68e051-x9a3284b3-1", Template: "agent-director",
		By: "dispatcher", Task: "lifecycle-attach/689bc97c-548a-4dea-be5e-cfbe68e05158/1796930528", Attempt: "a2", Outcome: "failed", Reason: "DeadlineExceeded",
		Ended: at, Session: "689bc97c-548a-4dea-be5e-cfbe68e05158", Why: deadline})
	// Told as before: a Job of no session at its deadline, a session's pod
	// killed for memory, and one that failed of itself.
	f.add(kube.TypeJobEnded, "backup", kube.JobEnded{Job: "backup-1", Template: "backup", By: "cronjob", Outcome: "failed", Reason: "DeadlineExceeded", Ended: at, Why: deadline})
	f.add(kube.TypeJobEnded, "agent-lead", kube.JobEnded{Job: "message-1-1", Template: "agent-lead", By: "dispatcher", Task: "message/1", Attempt: "a3",
		Outcome: "failed", Reason: "BackoffLimitExceeded", Ended: at, Session: "5e5f4df7-fd03-4472-b709-dc4d750b2f0e",
		Why: &kube.Why{Termination: "OOMKilled", Killed: "memory", MemoryLimit: "8Gi"}})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var told []string
	for _, s := range f.submitted {
		p, _ := kube.ParsePayload(s.Payload)
		told = append(told, p.Env["TASK_TITLE"])
	}
	slices.Sort(told)
	if want := []string{"agent-lead failed", "backup failed"}; !slices.Equal(told, want) {
		t.Errorf("told %q; want %q", told, want)
	}
	withheld := map[string]Given{}
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			var g Given
			json.Unmarshal(r.Data, &g)
			withheld[r.Subject] = g
		}
	}
	for _, who := range []string{"agent-lead", "agent-director"} {
		g, ok := withheld[who]
		if !ok || g.PodDeadline == "" || g.Damped != "" || !strings.Contains(g.Title, "a session's pod reached its deadline") ||
			!strings.Contains(g.Text, "an ordinary end of the pod, not a failure") || strings.Contains(g.Title, "failed") ||
			!strings.Contains(g.PodDeadline, "ordinary end of a session's pod") {
			t.Errorf("%s's pod at its deadline is recorded as %+v", who, g)
		}
	}
	if g := withheld["agent-lead"]; !strings.Contains(g.Text, "after 12h0m0s") || !strings.Contains(g.Text, "lifecycle.session.pod.deadline") {
		t.Errorf("the lead's: %s", g.Text)
	}
}

// R10 (review of ADR new-deadline-not-failure, 4): where no session runner
// runs to put the end on record and tell of cut work, a session's pod at
// its deadline is told as before.
func TestR10_WithoutTheRunnerASessionsPodAtItsDeadlineIsTold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		SessionDeadlines: func() bool { return false }}
	n.Pass(ctx)
	f.add(kube.TypeJobEnded, "agent-lead", kube.JobEnded{Job: "lifecycle-start-s-1", Template: "agent-lead", By: "dispatcher", Task: "lifecycle-start/s",
		Attempt: "a1", Outcome: "failed", Reason: "DeadlineExceeded", Ended: time.Now(), Session: "5e5f4df7-fd03-4472-b709-dc4d750b2f0e",
		Why: &kube.Why{Killed: "deadline"}})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.submitted) != 1 {
		t.Errorf("told %d", len(f.submitted))
	}
}
