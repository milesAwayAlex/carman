package notice

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestR10ARoutineThatFailsNightAfterNightSaysSo: a scheduled routine's
// second failed run in a row, and each after it, is told as such and as of
// high importance, with the first of them and the last that finished; a run
// that finished ends the row, and one agent's or routine's says nothing of
// another's.
func TestR10ARoutineThatFailsNightAfterNightSaysSo(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	agent := "dreamer"
	end := func(day, routine, state string) (told []Notice) {
		t.Helper()
		before := len(f.withheld())
		run := "dreamer@2026-12-" + day + "T10:17:00Z"
		f.add(TypeTaskFinished, "tr-"+day+"-"+routine, map[string]string{"state": state, "first": "it broke", "routine": routine, "agent": agent, "scheduled": run})
		for range 2 {
			if err := n.Pass(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return f.withheld()[before:]
	}
	first := func(no []Notice) {
		t.Helper()
		if len(no) != 1 || no[0].Title != "The routine consolidate of dreamer failed" || no[0].Importance != "normal" {
			t.Errorf("a first failure is told as %+v", no)
		}
	}
	end("18", "consolidate", "done")
	first(end("19", "consolidate", "failed"))
	if no := end("19", "distill", "failed"); len(no) != 1 || strings.Contains(no[0].Title, "in a row") {
		t.Errorf("another routine's failure counts: %+v", no)
	}
	agent = "another"
	if no := end("19", "consolidate", "failed"); len(no) != 1 || strings.Contains(no[0].Title, "in a row") {
		t.Errorf("another agent's failure counts: %+v", no)
	}
	agent = "dreamer"
	end("20", "consolidate", "cancelled")
	for i, want := range []string{"2 runs in a row", "3 runs in a row"} {
		no := end([]string{"21", "22"}[i], "consolidate", "failed")
		if len(no) != 1 {
			t.Fatalf("told %d times", len(no))
		}
		if no[0].Title != "The routine consolidate of dreamer has failed "+want || no[0].Importance != "high" {
			t.Errorf("told as %q, of %s importance", no[0].Title, no[0].Importance)
		}
		for _, s := range []string{"the first dreamer@2026-12-19T10:17:00Z", "the last that finished was dreamer@2026-12-18T10:17:00Z", "has not been done since", "it broke", "dispatch task show tr-"} {
			if !strings.Contains(no[0].Text, s) {
				t.Errorf("the notice lacks %q: %s", s, no[0].Text)
			}
		}
	}
	if no := end("23", "consolidate", "done"); len(no) != 0 {
		t.Errorf("a run that finished is told: %+v", no)
	}
	first(end("24", "consolidate", "failed"))
	// A task of the routine's asked for by hand has no tick: it neither
	// counts nor ends the row, nor stops the count.
	f.add(TypeTaskFinished, "tr-hand", map[string]string{"state": "failed", "first": "it broke", "routine": "consolidate", "agent": agent, "scheduled": "dreamer-20261224-180000"})
	n.Pass(ctx)
	// An end taken in again (a restart between the count and the notice)
	// does not count twice, and an older one changes nothing.
	first(end("24", "consolidate", "failed"))
	end("23", "consolidate", "done")
	if no := end("25", "consolidate", "failed"); len(no) != 1 || !strings.Contains(no[0].Title, "2 runs in a row") {
		t.Errorf("after an older end taken in again: %+v", no)
	}
	// What the row adds goes before a text that filled the notice already:
	// it still fits, or the owner's command refuses it (a long name of the
	// cluster's context, in both commands the notice gives).
	n.Context = strings.Repeat("a-context", 12)
	f.add(TypeTaskFinished, "tr-26", map[string]string{"state": "failed", "first": strings.Repeat("it broke badly ", 90), "routine": "consolidate", "agent": agent, "scheduled": "dreamer@2026-12-26T10:17:00Z"})
	before := len(f.withheld())
	for range 2 {
		n.Pass(ctx)
	}
	if no := f.withheld()[before:]; len(no) != 1 || !strings.Contains(no[0].Text, "Its last 3 runs failed") || utf8.RuneCountInString(no[0].Text) > Most {
		t.Errorf("a long failure in a row, at most %d characters: %+v", Most, no)
	}
}
