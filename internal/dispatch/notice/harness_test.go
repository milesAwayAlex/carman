package notice

import (
	"context"
	"fmt"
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

// TestR10_AHeldHarnessCountsTheRowsWithNoOutputHere: the held notice gives
// the output's end of the rows it has room for, four at most, whole, and
// says how many more did not pass: none is lost to the bound.
func TestR10_AHeldHarnessCountsTheRowsWithNoOutputHere(t *testing.T) {
	for _, long := range []bool{false, true} {
		for rows := 1; rows <= len(harnessvet.DefaultRows); rows++ {
			d := harnessvet.Decision{Build: harnessvet.Build{Version: "2.1.360", Base: "sha256:" + strings.Repeat("ab", 32)}, By: harnessvet.ByVetting}
			var names []string
			for i, r := range harnessvet.DefaultRows[:rows] {
				tail := fmt.Sprintf("the end of %d.", i)
				if long {
					tail = strings.Repeat("noise ", 200) + tail
				}
				d.Failed = append(d.Failed, harnessvet.Row{Row: r, Result: "fail", Tail: tail})
				names = append(names, r+" (fail)")
			}
			d.Why = "not every row passed: " + strings.Join(names, ", ")
			got := harnessNotice(t, harnessvet.TypeHeld, d)
			shown := strings.Count(got, "its output ends: ")
			if shown > 4 || shown != strings.Count(got, "the end of ") || strings.Contains(got, "Cut to fit") {
				t.Errorf("%d rows, long %v: %d shown: %s", rows, long, shown, got)
			}
			said := fmt.Sprintf("And %d more did not pass", rows-shown)
			if shown == 0 {
				said = fmt.Sprintf("What the %d that did not pass said is in the verdict", rows)
			}
			if shown < rows && !strings.Contains(got, said) || shown == rows && strings.Contains(got, "more did not pass") {
				t.Errorf("%d rows, long %v: %d shown, and the rest not counted: %s", rows, long, shown, got)
			}
			if rows == 1 && shown != 1 || rows <= 3 && shown < 1 {
				t.Errorf("%d rows, long %v: %d shown: %s", rows, long, shown, got)
			}
			t.Logf("%d rows, long %v: %d shown", rows, long, shown)
		}
	}
}

// TestR10_TheGapSaysWhatStandsInTheWay: no candidate built is said only
// where none was.
func TestR10_TheGapSaysWhatStandsInTheWay(t *testing.T) {
	const none = "No candidate was built"
	for want, b := range map[string]harnessvet.Behind{
		none:                             {},
		"2.1.360 is held":                {Held: "2.1.360"},
		"2.1.360 was set aside when you": {Aside: "2.1.360"},
		"2.1.360 is promoted, but":       {Unmoved: "2.1.360"},
	} {
		b.Channel, b.Version, b.Promoted, b.After = "stable", "2.1.360", "2.1.356", "168h0m0s"
		got := harnessNotice(t, harnessvet.TypeBehind, b)
		if !strings.Contains(got, want) || want != none && strings.Contains(got, none) {
			t.Errorf("%q: %s", want, got)
		}
	}
}

// harnessNotice is the text of the notice of one record.
func harnessNotice(t *testing.T, typ string, data any) string {
	t.Helper()
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_ = n.Pass(ctx)
	f.add(typ, "2.1.360", data)
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.submitted) != 1 {
		t.Fatalf("%d notices", len(f.submitted))
	}
	p, err := kube.ParsePayload(f.submitted[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	return p.Env["TASK_TEXT"]
}
