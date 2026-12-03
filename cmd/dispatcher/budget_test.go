package main

import (
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// TestR7FreshReadingsSkipped: the reading job leaves out a model whose
// standing was read within its period, less a margin for its own last
// reading.
func TestR7FreshReadingsSkipped(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	latest := map[string]time.Time{
		"cheap":  now.Add(-20 * time.Minute), // the proxy saw it lately
		"hourly": now.Add(-55 * time.Minute), // the job's own, an hour ago
		"strong": now.Add(-4 * time.Hour),    // read every 6 hours: fresh
	}
	got := freshFilter([]string{"cheap=1", "hourly=1", "strong=6", "never=6"}, latest, now, io.Discard)
	if !slices.Equal(got, []string{"hourly=1", "never=6"}) {
		t.Errorf("due: %v", got)
	}
}

// TestR10EachAccountIsDueForItsOwnReading: where the proxy's meter reads
// an account by its name, the job is given each due model for each
// account, less those whose standing on that account was read within the
// period: the proxy sees the answers of the account sessions are on, so
// that one is seldom asked, and the other is asked each period. Where no
// account is named, or the job does not ask by account, it is as before.
func TestR10EachAccountIsDueForItsOwnReading(t *testing.T) {
	now := time.Date(2026, 12, 3, 18, 7, 0, 0, time.UTC)
	latest := api.UsageLatest{
		Models: map[string]time.Time{"cheap": now.Add(-5 * time.Minute), "strong": now.Add(-5 * time.Minute)},
		Named:  []string{"a", "b"},
		Accounts: map[string]map[string]time.Time{
			"a": {"cheap": now.Add(-5 * time.Minute), "strong": now.Add(-5 * time.Minute)}, // where the sessions are
			"b": {"cheap": now.Add(-9 * time.Hour), "strong": now.Add(-2 * time.Hour)},     // read by nothing since the morning
		},
	}
	due := []string{"cheap=1", "strong=6"}
	var said strings.Builder
	if got := dueOf(due, latest, now, &said, true, false); !slices.Equal(got, []string{"cheap=1@b"}) {
		t.Errorf("due by account: %v", got)
	}
	if !strings.Contains(said.String(), "account a: cheap was read 5m0s ago; not read now") {
		t.Errorf("said: %s", said.String())
	}
	if got := dueOf(due, latest, now, io.Discard, true, true); !slices.Equal(got, []string{"cheap=1@a", "strong=6@a", "cheap=1@b", "strong=6@b"}) {
		t.Errorf("all, by account: %v", got)
	}
	// An account never read is due for everything.
	latest.Named = []string{"a", "c"}
	if got := dueOf(due, latest, now, io.Discard, true, false); !slices.Equal(got, []string{"cheap=1@c", "strong=6@c"}) {
		t.Errorf("an account never read: %v", got)
	}
	// Not asked by account (a job older than this), or no account named
	// (one credential, or a meter that does not follow the name): by model.
	if got := dueOf(due, latest, now, io.Discard, false, false); len(got) != 0 {
		t.Errorf("not asked by account: %v", got)
	}
	latest.Named = nil
	latest.Models["cheap"] = now.Add(-55 * time.Minute)
	if got := dueOf(due, latest, now, io.Discard, true, false); !slices.Equal(got, []string{"cheap=1"}) {
		t.Errorf("no account named: %v", got)
	}
	if got := dueOf(due, latest, now, io.Discard, true, true); !slices.Equal(got, due) {
		t.Errorf("all, no account named: %v", got)
	}
}

func TestR7LimitWords(t *testing.T) {
	for in, want := range map[string]int64{"5M": 5_000_000, "800k": 800_000, "1.5m": 1_500_000, "1234": 1234} {
		if n, err := parseTokens(in); err != nil || n != want {
			t.Errorf("%s: %d %v", in, n, err)
		}
	}
	if _, err := parseTokens("lots"); err == nil {
		t.Error("lots read as a number")
	}
	lines := strings.Join(limitLines(meter.Standing{Day: "2026-11-27", Agents: map[string]meter.AgentStanding{
		"desk":    {Limit: meter.Limit{Day: 4_000_000}, Used: 4_100_000, By: "owner", Refused: 2},
		"dreamer": {Limit: meter.Limit{Pod: 1_000_000}, Pods: map[string]int64{"u1": 300_000}, By: "definition"},
	}}), "\n")
	for _, want := range []string{"desk: today 4.1M of 4.0M (102%) SPENT; 2 calls refused today (set by owner)", "dreamer: a pod at most 1.0M, the fullest 300k (set by definition)"} {
		if !strings.Contains(lines, want) {
			t.Errorf("no %q in:\n%s", want, lines)
		}
	}
}
