package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch/kube"
)

// copyEnded is the end of a copy Job of the session tiers, as the job
// watcher records it.
func copyEnded(session string, ended time.Time, outcome, said string) kube.JobEnded {
	one := 1
	job := fmt.Sprintf("copy-%s-%d", session, ended.Unix()-150)
	j := kube.JobEnded{Job: job, Template: job, By: "by-hand", Outcome: outcome, Ended: ended, StepOf: session}
	if outcome == "failed" {
		j.Reason, j.ExitCode = "BackoffLimitExceeded", &one
		j.Why = &kube.Why{Termination: "Error", TerminationMessage: said, LogTail: strings.Split(said, "\n")}
	}
	return j
}

// roomSaid is what the copies said on 2026-12-10/11: a kept snapshot's
// read-back would not fit the scratch.
func roomSaid(snap string, gib float64) string {
	return fmt.Sprintf("session-tier: the cold copy leaves out what 98 directories named .pnpm-store or node_modules hold: 727421 files, 11228733249 bytes\n"+
		"session-tier: %s is not read back: restored it takes %.1f GiB, more than the scratch may hold (10.0 GiB, SESSION_SCRATCH_LIMIT)", snap, gib)
}

func given(f *fakeLog, typ string) []Given {
	var out []Given
	for _, r := range f.recs {
		if r.Type == typ {
			var g Given
			json.Unmarshal(r.Data, &g)
			out = append(out, g)
		}
	}
	return out
}

// TestR10StorageToldOnce: a session's copy that keeps failing is told
// once, with why; sessions failing the same way at once in one notice;
// again once after six hours; afresh after a success (R10: the owner can
// tell whether the system is working, without a notice for every try).
func TestR10StorageToldOnce(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 10, 23, 49, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pass := func() {
		t.Helper()
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	a, b, c := "7f2cd5db-f8f0-4a05-8951-1090abbd639a", "d9b5636b-b5ab-438f-bedc-8a6e6ff15532", "26767e5c-ecaf-46d0-9421-bf7a6a0228f4"
	fail := func(s, snap string, gib float64) {
		f.add(kube.TypeJobEnded, "copy-"+s, copyEnded(s, now, "failed", roomSaid(snap, gib)))
	}
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	pass()
	if len(f.submitted) != 0 {
		t.Fatalf("told before its window's end: %v", f.submitted)
	}
	now = now.Add(4 * time.Minute)
	fail(b, "45c6de08dfb98c6fcc7fa8887608631755941c6ee6c81ff01c00000de426679d", 17.6)
	pass()
	if len(f.submitted) != 0 {
		t.Fatalf("told before its window's end: %v", f.submitted)
	}
	now = now.Add(7 * time.Minute)
	pass()
	if len(f.submitted) != 1 {
		t.Fatalf("one notice for the two sessions, got %d", len(f.submitted))
	}
	sent := given(f, TypeSent)
	if len(sent) != 1 || len(sent[0].Sessions) != 2 {
		t.Fatalf("sent %+v", sent)
	}
	first := sent[0]
	for _, w := range []string{"2 sessions failed the same way", "11593436… is not read back: restored it takes 15.7 GiB, more than the scratch may hold", "7f2cd5db", "d9b5636b", "stays on the node", "six hours"} {
		if !strings.Contains(first.Title+" "+first.Text, w) {
			t.Errorf("the notice does not say %q: %s / %s", w, first.Title, first.Text)
		}
	}
	if strings.Contains(first.Text, "115934366ce8ba6c") || utf8.RuneCountInString(first.Text) > Most {
		t.Errorf("an identifier whole, or too long: %s", first.Text)
	}

	// Each retry, and a third session failing the same way, recorded.
	now = now.Add(30 * time.Minute)
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	fail(b, "45c6de08dfb98c6fcc7fa8887608631755941c6ee6c81ff01c00000de426679d", 17.6)
	fail(c, "0a67a82ecf10f4a365a6ebbb948506d82fa915bddf01ed01279aca3e1d7609cb", 22.1)
	f.add(TypeColdFailed, a, map[string]any{"detail": map[string]any{"tries": 3, "agent": "director", "task": "t1"}})
	pass()
	if len(f.submitted) != 1 {
		t.Fatalf("a retry was told: %d notices", len(f.submitted))
	}
	w := given(f, TypeWithheld)
	if len(w) != 4 {
		t.Fatalf("withheld %d, not 4 (the second session's first, held for the notice; two retries; the third in a row's record): %+v", len(w), w)
	}
	for _, x := range w {
		if x.Once == "" {
			t.Errorf("withheld without why: %+v", x)
		}
	}
	// The third session, new to the kind, is told in a batch an hour on.
	now = now.Add(StorageBatch)
	pass()
	if len(f.submitted) != 2 {
		t.Fatalf("the third session not told in its batch: %d notices", len(f.submitted))
	}
	sent = given(f, TypeSent)
	if s := sent[1]; len(s.Sessions) != 1 || s.Sessions[0] != c || !strings.Contains(s.Text, "as told at") || !strings.Contains(s.Text, "22.1 GiB") {
		t.Errorf("the third: %+v", s)
	}

	// Six hours after the first: told again, once, naming those that
	// still fail.
	now = time.Date(2026, 12, 11, 5, 50, 0, 0, time.UTC)
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	pass()
	if len(f.submitted) != 3 {
		t.Fatalf("not told again after six hours: %d", len(f.submitted))
	}
	again := given(f, TypeSent)[2]
	if !strings.Contains(again.Title, "still fails after six hours") || again.Importance != "high" || len(again.Sessions) != 3 || !strings.HasSuffix(again.Task, "/again") {
		t.Errorf("again: %+v", again)
	}
	now = now.Add(time.Hour)
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	fail(b, "45c6de08dfb98c6fcc7fa8887608631755941c6ee6c81ff01c00000de426679d", 17.6)
	pass()
	if len(f.submitted) != 3 {
		t.Fatalf("told a third time: %d", len(f.submitted))
	}

	// a's copy succeeds; it fails again later: told afresh.
	now = now.Add(time.Hour)
	f.add(kube.TypeJobEnded, "copy-"+a, copyEnded(a, now, "succeeded", ""))
	pass()
	now = now.Add(time.Hour)
	fail(a, "9999999999aaaaaaaaaa", 15.7)
	pass()
	now = now.Add(StorageBatch)
	pass()
	if len(f.submitted) != 4 || given(f, TypeSent)[3].Sessions[0] != a {
		t.Fatalf("not told afresh after a success: %d", len(f.submitted))
	}

	// Read again from the start (a restart that lost its place): nothing
	// told twice.
	f.mark = []byte(`{"seq":0}`)
	pass()
	if len(f.submitted) != 4 {
		t.Errorf("read again, told again: %d", len(f.submitted))
	}
}

// TestR10StorageKinds: a session whose step fails another way is told of
// that way too; a restore's failures are told as a copy's; a Job of no
// session tier is told as before; a step the dispatcher ended is not a
// failure of its own.
func TestR10StorageKinds(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	s := "81e02a52-f653-4a1b-bf00-48bfd2176bfa"
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", roomSaid("b77a274203ecf3620064a7b383ca3b76995073079bf0d48d060af5af361f4958", 17)))
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", "restic: Fatal: unable to open config file\nsession-tier: the repository at s3:https://store.example/bucket-x cannot be read"))
	r := copyEnded(s, now, "failed", "")
	r.Job, r.Template, r.Why = "restore-"+s+"-1796956356", "restore-"+s+"-1796956356", &kube.Why{Killed: "deadline"}
	r.Reason = "DeadlineExceeded"
	f.add(kube.TypeJobEnded, "restore", r)
	ended := copyEnded("4a1cec0a-5949-4b7f-9899-137571031261", now, "failed", roomSaid("c30a6c49", 15.6))
	ended.EndedBy = "the session was woken"
	f.add(kube.TypeJobEnded, "copy", ended)
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-1", Template: "agent-x", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("the Job of no tier told at once, got %d", len(f.submitted))
	}
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if len(f.submitted) != 4 {
		t.Fatalf("each kind told: got %d", len(f.submitted))
	}
	var texts []string
	for _, g := range given(f, TypeSent) {
		texts = append(texts, g.Title+": "+g.Text)
	}
	all := strings.Join(texts, "\n")
	for _, w := range []string{"The copy to the store of session 81e02a52 failed", "the repository at (the store) cannot be read", "The restore from the store of session 81e02a52 failed", "DeadlineExceeded, exit code 1", "agent-x failed"} {
		if !strings.Contains(all, w) {
			t.Errorf("no %q in\n%s", w, all)
		}
	}
	if strings.Contains(all, "store.example") || strings.Contains(all, "unable to open config") {
		t.Errorf("the store's address or another program's words told:\n%s", all)
	}
	if w := given(f, TypeWithheld); len(w) != 1 || w[0].EndedBy == "" {
		t.Errorf("the step the dispatcher ended: %+v", w)
	}
}

// TestR10StorageFit: many sessions failing at once come as one notice
// within the bound, the list cut.
func TestR10StorageFit(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "a-rather-long-context-name", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	for i := range 60 {
		id := fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
		f.add(kube.TypeJobEnded, "copy", copyEnded(id, now, "failed", roomSaid(strings.Repeat("ab", 32), 10+float64(i)/10)))
	}
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("not one notice: %d", len(f.submitted))
	}
	g := given(f, TypeSent)[0]
	if len(g.Sessions) != 60 || utf8.RuneCountInString(g.Text) > Most || !strings.Contains(g.Text, "more.") || strings.Contains(g.Text, "Cut to fit") {
		t.Errorf("%d sessions, %d characters: %s", len(g.Sessions), utf8.RuneCountInString(g.Text), g.Text)
	}
	var payload kube.Payload
	json.Unmarshal(f.submitted[0].Payload, &payload)
	if utf8.RuneCountInString(payload.Env["TASK_TEXT"]) > Most {
		t.Errorf("the payload's text is too long")
	}
}
