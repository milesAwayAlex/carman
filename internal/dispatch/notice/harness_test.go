package notice

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/kube"
)

// TestR10_AHeldHarnessAndAGapAreToldOnce (ADR new-harness-vetting): a
// candidate held by its vetting is told with the rows that failed and the
// end of their output; the owner's own hold is not told back; a gap
// told once is told once.
func TestR10_AHeldHarnessAndAGapAreToldOnce(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := "sha256:" + strings.Repeat("ab", 32)
	f.add(harnessvet.TypeHeld, "2.1.360@"+base, harnessvet.Decision{Build: harnessvet.Build{Version: "2.1.360", Base: base}, By: harnessvet.ByVetting,
		Why: "not every row passed: check-cut.sh CONTEXT (fail)", At: at,
		Failed: []harnessvet.Row{{Row: "check-cut.sh CONTEXT", Result: "fail", Tail: strings.Repeat("noise ", 200) + "step 3: the cut was not seen\ncheck-cut: it does not end well"}}})
	f.add(harnessvet.TypeHeld, "2.1.361", harnessvet.Decision{Build: harnessvet.Build{Version: "2.1.361"}, By: harnessvet.ByOwner, Why: "mine", At: at})
	f.add(harnessvet.TypeBehind, "2.1.361", harnessvet.Behind{Promoted: "2.1.356", Channel: "stable", Version: "2.1.361", Since: at.Add(-8 * 24 * time.Hour), After: "168h0m0s", Held: "2.1.360", At: at})
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var got []map[string]string
	for _, s := range f.submitted {
		p, err := kube.ParsePayload(s.Payload)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Env)
		t.Logf("%s\n%s", p.Env["TASK_TITLE"], p.Env["TASK_TEXT"])
	}
	if len(got) != 2 {
		t.Fatalf("%d notices, want the vetting's hold and the gap", len(got))
	}
	if held := got[0]["TASK_TEXT"]; !strings.Contains(held, "check-cut.sh CONTEXT, fail") || !strings.Contains(held, "it does not end well") ||
		!strings.Contains(held, "dispatcher harness promote 2.1.360") {
		t.Fatalf("the hold does not say the failed row and its output's end: %s", held)
	}
	if gap := got[1]; !strings.Contains(gap["TASK_TITLE"], "behind") || !strings.Contains(gap["TASK_TEXT"], "2.1.360 is held") {
		t.Fatalf("the gap: %v", gap)
	}
}
