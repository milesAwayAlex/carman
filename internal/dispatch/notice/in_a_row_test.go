package notice

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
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
	end := func(day, routine, state string) (told []Notice) {
		t.Helper()
		before := len(f.withheld())
		run := "dreamer@2026-12-" + day + "T10:17:00Z"
		f.add(TypeTaskFinished, "tr-"+day+"-"+routine, map[string]string{"state": state, "first": "it broke", "routine": routine, "agent": "dreamer", "scheduled": run})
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
	// Its end taken in again (a restart between the count and the notice)
	// does not count twice.
	first(end("24", "consolidate", "failed"))
}
