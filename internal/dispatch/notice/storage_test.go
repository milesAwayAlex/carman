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
	"carman/internal/dispatch/maintenance"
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
	checkShortNotice(t, first.Notice)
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
	if !strings.Contains(again.Title, "still fails after six hours") || again.Importance != "high" || len(again.Sessions) != 1 || !strings.HasSuffix(again.Task, "/again") {
		t.Errorf("again: %+v", again)
	}
	now = now.Add(time.Hour)
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	fail(b, "45c6de08dfb98c6fcc7fa8887608631755941c6ee6c81ff01c00000de426679d", 17.6)
	pass()
	// b at its own six hours; a not a third time.
	if len(f.submitted) != 4 || given(f, TypeSent)[3].Sessions[0] != b {
		t.Fatalf("after the second: %d", len(f.submitted))
	}
	now = now.Add(time.Hour)
	fail(a, "115934366ce8ba6c6d58a70f5f5c1ff9e32f2522a5c95d100ba9d554d59296a1", 15.7)
	fail(b, "45c6de08dfb98c6fcc7fa8887608631755941c6ee6c81ff01c00000de426679d", 17.6)
	pass()
	if len(f.submitted) != 4 {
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
	if len(f.submitted) != 5 || given(f, TypeSent)[4].Sessions[0] != a {
		t.Fatalf("not told afresh after a success: %d", len(f.submitted))
	}

	// Read again from the start (a restart that lost its place): nothing
	// told twice.
	f.mark = []byte(`{"seq":0}`)
	pass()
	if len(f.submitted) != 5 {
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

// TestR10StorageResticWordsStayInTheLog: what restic said, which
// session-tier's line carries after "; restic said:", is not told (ADR
// 0048), nor makes each try a kind of its own (review finding 1, 2); a
// pod the cluster ended is told by the cluster's words, not by an
// informational line of its log (finding 3).
func TestR10StorageResticWordsStayInTheLog(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	s := "81e02a52-f653-4a1b-bf00-48bfd2176bfa"
	for i, holder := range []string{"x7k2p", "q9z4m", "a1b2c"} {
		said := fmt.Sprintf("session-tier: the repository cannot be read; restic said: Fatal: unable to open config file: Stat: googleapi: Error 403: copier@acme-prod-123456.iam.gserviceaccount.com does not have storage.objects.get access | repository is already locked exclusively by PID 7 on copy-4a1cec0a-5949-4b7f-9899-137571031261-1796956356-%s", holder)
		f.add(kube.TypeJobEnded, "copy", copyEnded(s, now.Add(time.Duration(i)*11*time.Minute), "failed", said))
	}
	evicted := copyEnded("d9b5636b-b5ab-438f-bedc-8a6e6ff15532", now, "failed", roomSaid("45c6de08dfb98c6f", 17.6))
	evicted.Why.PodReason, evicted.Why.TerminationMessage = "Evicted", ""
	evicted.Why.LogTail = []string{"session-tier: the cold copy leaves out what 98 directories named node_modules hold: 727421 files, 11228733249 bytes"}
	evicted.ExitCode = nil
	f.add(kube.TypeJobEnded, "copy", evicted)
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	sent := given(f, TypeSent)
	if len(sent) != 2 {
		t.Fatalf("not one notice per session: %d", len(sent))
	}
	all := sent[0].Text + "\n" + sent[1].Text
	for _, bad := range []string{"acme-prod", "gserviceaccount", "googleapi", "restic said", "x7k2p", "leaves out"} {
		if strings.Contains(all, bad) {
			t.Errorf("told %q:\n%s", bad, all)
		}
	}
	for _, want := range []string{"the repository cannot be read.", "BackoffLimitExceeded, Evicted"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in:\n%s", want, all)
		}
	}
}

// TestR10StorageAgainOnlyAfterSixHours: the second notice names only the
// sessions that have themselves failed for six hours; a session told
// later is told again at its own six hours (review finding 5).
func TestR10StorageAgainOnlyAfterSixHours(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	now := t0
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	a, b := "7f2cd5db-f8f0-4a05-8951-1090abbd639a", "d9b5636b-b5ab-438f-bedc-8a6e6ff15532"
	fail := func(s string) {
		f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", roomSaid("115934366ce8ba6c", 15.7)))
		n.Pass(ctx)
	}
	fail(a)
	now = t0.Add(StorageWindow)
	n.Pass(ctx)
	now = t0.Add(5 * time.Hour)
	fail(b)
	now = t0.Add(6 * time.Hour)
	n.Pass(ctx) // b told in its batch
	now = t0.Add(6*time.Hour + 5*time.Minute)
	fail(b)
	fail(a)
	sent := given(f, TypeSent)
	if len(sent) != 3 || len(sent[2].Sessions) != 1 || sent[2].Sessions[0] != a {
		t.Fatalf("the second notice: %+v", sent)
	}
	now = t0.Add(11 * time.Hour)
	fail(b)
	sent = given(f, TypeSent)
	if len(sent) != 4 || sent[3].Sessions[0] != b || !strings.Contains(sent[3].Title, "still fails after six hours") {
		t.Fatalf("b at its own six hours: %+v", sent)
	}
}

// TestR10StorageColdFailedReadAgain: read again after a restart, ADR
// 0141's third failed copy withheld before is not sent though the copy
// succeeded since (review finding 6).
func TestR10StorageColdFailedReadAgain(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	a := "7f2cd5db-f8f0-4a05-8951-1090abbd639a"
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", roomSaid("115934366ce8ba6c", 15.7)))
	f.add(TypeColdFailed, a, map[string]any{"detail": map[string]any{"tries": 3, "agent": "director", "task": "t1"}})
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now.Add(time.Minute), "succeeded", ""))
	n.Pass(ctx)
	f.mark = []byte(`{"seq":0}`) // the place lost: all of it read again
	n.Pass(ctx)
	if len(f.submitted) != 0 {
		t.Errorf("sent on reading again: %+v", f.submitted)
	}
}

// TestR10StorageHeldByAWindow: copies a maintenance window held, not back
// after its grace, are told once, as out of a window (review finding 4).
func TestR10StorageHeldByAWindow(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	*now = w0
	if _, err := svc.Open(ctx, "place/host", "", "the store is moved", 25*time.Minute); err != nil {
		t.Fatal(err)
	}
	a, b := "7f2cd5db-f8f0-4a05-8951-1090abbd639a", "d9b5636b-b5ab-438f-bedc-8a6e6ff15532"
	for i, s := range []string{a, b, a, b, a} {
		at := w0.Add(time.Duration(5+i) * time.Minute)
		l.add(kube.TypeJobEnded, "copy-"+s, at, copyEnded(s, at, "failed", "session-tier: the repository cannot be read"))
	}
	*now = w0.Add(20 * time.Minute)
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Close(ctx, "place/host", false, "done"); err != nil {
		t.Fatal(err)
	}
	n.Pass(ctx)
	before := len(l.submitted) // the window's own notice
	*now = w0.Add(20*time.Minute + maintenance.Grace + time.Second)
	n.Pass(ctx)
	*now = now.Add(StorageWindow)
	n.Pass(ctx)
	got := l.sent(before)
	if len(got) != 1 || !strings.Contains(got[0].Title, "2 sessions failed the same way") {
		t.Fatalf("after the window: %q", titles(got))
	}
}

// deniedSaid is what a copy says when the store answers its first Stat
// with a refusal (a 403, which restic's S3 client words "Access Denied").
const deniedSaid = "session-tier: stale locks could not be removed; going on: s3:http://192.0.2.10:7070/bucket/state\n" +
	"Stat(<config/>) failed: Stat: Access Denied.\n" +
	"session-tier: the repository can be neither read nor made; restic said: Stat(<config/>) failed: Stat: Access Denied. | " +
	"Fatal: Fatal: create key in repository at s3:http://192.0.2.10:7070/***/state failed: Stat: Access Denied."

// TestR10StorageARetryFixesItUntold: a copy's first failure of a kind a
// retry can fix (the store refusing for a moment) is held, recorded as
// withheld with why, and never told when the next try succeeds (R10: a
// notice the owner can act on, not one a retry made moot).
func TestR10StorageARetryFixesItUntold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 17, 2, 31, 13, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	s := "a1a1a1a1-0000-4000-8000-000000000001"
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", deniedSaid))
	n.Pass(ctx)
	now = now.Add(StorageWindow + StorageBatch)
	n.Pass(ctx)
	if len(f.submitted) != 0 {
		t.Fatalf("a first failure a retry can fix was told before its next try: %v", f.submitted)
	}
	w := given(f, TypeWithheld)
	if len(w) != 1 || !strings.Contains(w[0].Once, "told only if the session's next try fails too") {
		t.Fatalf("withheld: %+v", w)
	}
	now = time.Date(2026, 12, 17, 3, 18, 56, 0, time.UTC)
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "succeeded", ""))
	n.Pass(ctx)
	now = now.Add(StorageBatch)
	n.Pass(ctx)
	// Never told, so nothing to say of its success either.
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-1", Template: "agent-x", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	n.Pass(ctx)
	if len(f.submitted) != 1 || len(given(f, TypeSent)[0].CarriesRecovered) != 0 || strings.Contains(given(f, TypeSent)[0].Text, s[:8]) {
		t.Fatalf("the copy a retry fixed was told: %+v", given(f, TypeSent))
	}
}

// TestR10StorageTheNextTryFailsToo: a held first failure is told once the
// next try fails too, as from the first failure, with the others of its
// kind; a lasting failure's first is told as before.
func TestR10StorageTheNextTryFailsToo(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	first := time.Date(2026, 12, 17, 2, 31, 13, 0, time.UTC)
	now := first
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	a, b := "a1a1a1a1-0000-4000-8000-000000000001", "b2b2b2b2-0000-4000-8000-000000000002"
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", deniedSaid))
	// Not of a kind a retry fixes: told from its first, as before.
	f.add(kube.TypeJobEnded, "copy", copyEnded(b, now, "failed", `session-tier: restic did not keep the copy; restic said: {"message_type":"exit_error","code":1,"message":"Fatal: unable to save snapshot: snapshot is empty"}`))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if sent := given(f, TypeSent); len(sent) != 1 || len(sent[0].Sessions) != 1 || sent[0].Sessions[0] != b {
		t.Fatalf("the lasting failure is not told alone at its window's end: %+v", sent)
	}
	// The next try fails the same way: told, from its first failure.
	now = first.Add(47 * time.Minute)
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", deniedSaid))
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("told before its window's end: %d", len(f.submitted))
	}
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	sent := given(f, TypeSent)
	if len(sent) != 2 || len(sent[1].Sessions) != 1 || sent[1].Sessions[0] != a ||
		!strings.Contains(sent[1].Text, "failed at 2026-12-17 02:31 UTC") || !strings.Contains(sent[1].Text, "the repository can be neither read nor made") {
		t.Fatalf("the second failure in a row: %+v", sent)
	}
	// Once told, its further failures are withheld as before.
	now = now.Add(time.Hour)
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", deniedSaid))
	n.Pass(ctx)
	if len(f.submitted) != 2 {
		t.Fatalf("a further failure told: %d", len(f.submitted))
	}

	// Held, and the next try fails another way: told, in that way's words.
	c := "c3c3c3c3-0000-4000-8000-000000000003"
	now = now.Add(time.Minute)
	f.add(kube.TypeJobEnded, "archive", archiveEnded(c, now, "session-tier: restic restore was ended at nine tenths of the Job's 3600s"))
	n.Pass(ctx)
	now = now.Add(StorageBatch)
	n.Pass(ctx)
	if len(f.submitted) != 2 {
		t.Fatalf("an archive's first failure a retry can fix was told: %d", len(f.submitted))
	}
	f.add(kube.TypeJobEnded, "archive", archiveEnded(c, now, roomSaid("5e5e5e5e5e5e", 11)))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	sent = given(f, TypeSent)
	if len(sent) != 3 || sent[2].Sessions[0] != c || !strings.Contains(sent[2].Text, "more than the scratch may hold") {
		t.Fatalf("the archive failing anew: %+v", sent[len(sent)-1])
	}
}

func archiveEnded(session string, ended time.Time, said string) kube.JobEnded {
	j := copyEnded(session, ended, "failed", said)
	j.Job = fmt.Sprintf("archive-%s-%d-fetch", session, ended.Unix())
	j.Template = j.Job
	return j
}

// TestR10StorageSuccessToldInTheNext: a copy told failing that then
// succeeds is not told on its own; the next notice that goes says so in a
// line, and the one after does not.
func TestR10StorageSuccessToldInTheNext(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 17, 2, 31, 13, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	s := "d4d4d4d4-0000-4000-8000-000000000004"
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", roomSaid("b77a274203ecf3620064a7b383ca3b76995073079bf0d48d060af5af361f4958", 17)))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("the failure not told: %d", len(f.submitted))
	}
	now = now.Add(2 * time.Hour)
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "succeeded", ""))
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("a success told on its own: %d", len(f.submitted))
	}
	// Read again after a restart: kept once.
	n.Pass(ctx)
	now = now.Add(time.Hour)
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-1", Template: "agent-x", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	n.Pass(ctx)
	sent := given(f, TypeSent)
	if len(sent) != 2 || len(sent[1].CarriesRecovered) != 1 || sent[1].CarriesRecovered[0] != s ||
		!strings.Contains(sent[1].Text, "Since told failing, these succeeded: the copy to the store of session d4d4d4d4 at 2026-12-17 04:41 UTC (told failing at 2026-12-17 02:41 UTC).") ||
		sent[1].Title != "agent-x failed" || utf8.RuneCountInString(sent[1].Text) > Most {
		t.Fatalf("the next notice: %+v", sent)
	}
	f.add(kube.TypeJobEnded, "agent-y", kube.JobEnded{Job: "agent-y-1", Template: "agent-y", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	n.Pass(ctx)
	if sent := given(f, TypeSent); len(sent) != 3 || len(sent[2].CarriesRecovered) != 0 || strings.Contains(sent[2].Text, "Since told") {
		t.Fatalf("the success said twice: %+v", sent[len(sent)-1])
	}
}

// TestR10StorageRetryableKinds: what a retry can fix is the store
// unreachable, refusing or slow, in session-tier's line with what restic
// said; not a lasting failure, nor a Job the cluster ended.
func TestR10StorageRetryableKinds(t *testing.T) {
	now := time.Date(2026, 12, 17, 2, 31, 13, 0, time.UTC)
	for said, want := range map[string]bool{
		deniedSaid: true,
		"session-tier: the repository can be neither read nor made; restic said: Fatal: unable to open config file: Stat: Get \"https://s/c\": dial tcp 192.0.2.1:443: connect: connection refused": true,
		"session-tier: restic did not keep the copy; restic said: Save(<data/1a2b>) returned error, retrying after 1s: 503 Service Unavailable":                                                     true,
		"session-tier: restic backup waited 1170s for a lock, and the repository is still locked":                                                                                                   true,
		"session-tier: the repository can be neither read nor made; restic said: Fatal: wrong password or no key found":                                                                             false,
		`session-tier: restic did not keep the copy; restic said: {"message_type":"exit_error","code":1,"message":"Fatal: unable to save snapshot: snapshot is empty"}`:                             false,
		roomSaid("5e5e5e5e5e5e", 500):             false,
		"Access Denied (not session-tier's line)": false,
	} {
		if got := retryable(copyEnded("a1a1a1a1-0000-4000-8000-000000000001", now, "failed", said)); got != want {
			t.Errorf("retryable = %v, want %v: %s", got, want, said)
		}
	}
	killed := copyEnded("a1a1a1a1-0000-4000-8000-000000000001", now, "failed", deniedSaid)
	killed.Why.Killed = "memory"
	if retryable(killed) {
		t.Errorf("a Job the cluster killed taken as one a retry can fix")
	}
}

// TestR10StorageCarriedLinesBothFit: a notice that carries both the
// notices that did not go out and a success after a told failure keeps
// both lines whole; the body alone is cut (review finding 1).
func TestR10StorageCarriedLinesBothFit(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	f.SetMark(ctx, UnsentMark, unsentState{Unsent: []unsent{{Task: "notice/x/1", Title: "An earlier notice", At: now.Add(-time.Hour), Since: now.Add(-time.Hour)}}})
	n.recovered(ctx, storageRecovered{Step: "copy", Session: "d4d4d4d4-0000-4000-8000-000000000004", Told: now.Add(-2 * time.Hour), At: now.Add(-time.Minute)})
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-1", Template: "agent-x", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	r := f.recs[len(f.recs)-1]
	if err := n.give(ctx, r, Notice{Title: "long", Text: strings.Repeat("word ", 300), Urgency: "today", Importance: "normal"}, giving{}); err != nil {
		t.Fatal(err)
	}
	g := given(f, TypeSent)
	if len(g) != 1 {
		t.Fatalf("sent %d", len(g))
	}
	text := g[0].Text
	if utf8.RuneCountInString(text) > Most || !strings.Contains(text, "\nAn earlier notice did not reach you: “An earlier notice”") ||
		!strings.HasSuffix(text, "(told failing at 2026-12-17 02:00 UTC).") || !strings.Contains(text, "Cut to fit") {
		t.Fatalf("both lines not kept whole within %d: %s", Most, text)
	}
}

// TestR10StorageHeldReplayedAndGroupTold: a held failure taken in again
// (a window's settling read after a restart) is not its own next try; a
// held session whose group's kind was told is told in the hour's batch, as
// told for others (review findings 4, 6).
func TestR10StorageHeldReplayedAndGroupTold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	a, b := "a1a1a1a1-0000-4000-8000-000000000001", "b2b2b2b2-0000-4000-8000-000000000002"
	f.add(kube.TypeJobEnded, "copy", copyEnded(b, now, "failed", deniedSaid))
	r := f.recs[len(f.recs)-1]
	for range 2 {
		if _, err := n.storageEnded(ctx, r, Notice{}, "w1"); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := n.storage(ctx)
	if _, hs := st.held("copy", b); hs == nil || hs.Tries != 1 {
		t.Fatalf("a held failure taken in twice is no longer held: %+v", st.Groups)
	}
	// a fails twice (told), then succeeds; b, held in the same group,
	// fails again: told in the hour's batch, as told before for others.
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", deniedSaid))
	n.Pass(ctx)
	now = now.Add(20 * time.Minute)
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "failed", deniedSaid))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("a not told once: %d", len(f.submitted))
	}
	now = now.Add(time.Minute)
	f.add(kube.TypeJobEnded, "copy", copyEnded(a, now, "succeeded", ""))
	f.add(kube.TypeJobEnded, "copy", copyEnded(b, now, "failed", deniedSaid))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	if len(f.submitted) != 1 {
		t.Fatalf("b told within the window of a kind told before: %d", len(f.submitted))
	}
	now = now.Add(StorageBatch)
	n.Pass(ctx)
	sent := given(f, TypeSent)
	if len(sent) != 2 || sent[1].Sessions[0] != b || !strings.Contains(sent[1].Text, "as told at") {
		t.Fatalf("b's batch: %+v", sent)
	}
}

// TestR10StorageNoSuccessLineForAWithheldNotice: a failure recorded while
// notices were off was never sent; its success is not said as "told
// failing" once they are on (review finding 7).
func TestR10StorageNoSuccessLineForAWithheldNotice(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	n := &Notifier{Log: f, Class: "notify", Context: "CTX", Namespace: "ns", Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	s := "d4d4d4d4-0000-4000-8000-000000000004"
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "failed", roomSaid("5e5e5e5e5e5e", 17)))
	n.Pass(ctx)
	now = now.Add(StorageWindow)
	n.Pass(ctx)
	n.Enabled = true
	now = now.Add(time.Hour)
	f.add(kube.TypeJobEnded, "copy", copyEnded(s, now, "succeeded", ""))
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-1", Template: "agent-x", By: "by-hand", Outcome: "failed", Reason: "BackoffLimitExceeded"})
	n.Pass(ctx)
	if sent := given(f, TypeSent); len(sent) != 1 || strings.Contains(sent[0].Text, "Since told failing") {
		t.Fatalf("a withheld notice's success said as told: %+v", sent)
	}
}
