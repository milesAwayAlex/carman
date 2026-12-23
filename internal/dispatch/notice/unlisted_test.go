package notice

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// TestR10AToolItsServerDoesNotListIsToldOnce: a name a routine is allowed
// and its server does not list is told once for that agent and routine,
// beside whatever else the run's use tells; again only after the server
// has listed it in between.
func TestR10AToolItsServerDoesNotListIsToldOnce(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	runs := 0
	run := func(routine string, listed, unlisted []string, switched ...string) (told []string) {
		t.Helper()
		before := len(f.withheld())
		runs++
		f.add(TypeRunUsage, "u"+strings.Repeat("i", runs), map[string]any{"agent": "dreamer", "routine": routine,
			"tools_listed": listed, "tools_unlisted": unlisted, "switched": switched})
		for range 2 {
			if err := n.Pass(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for _, no := range f.withheld()[before:] {
			told = append(told, no.Title+": "+no.Text)
		}
		return told
	}
	const a, b = "mcp__tracker__get_issue", "mcp__tracker__list_issues"
	told := func(what string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: told %q", what, got)
			return
		}
		for i := range want {
			if !strings.Contains(got[i], want[i]) {
				t.Errorf("%s: %q lacks %q", what, got[i], want[i])
			}
		}
	}
	told("all listed", run("consolidate", []string{a, b}, nil))
	told("one gone", run("consolidate", []string{b}, []string{a}), a)
	told("the next night", run("consolidate", []string{b}, []string{a}))
	told("the server away", run("consolidate", nil, nil))
	told("a second gone, and another model", run("consolidate", nil, []string{a, b}, "asked for x, answered by y"), "is allowed "+b, "another model")
	told("another routine", run("distill", nil, []string{a}), a)
	told("both back", run("consolidate", []string{a, b}, nil))
	told("gone again", run("consolidate", []string{b}, []string{a}), a)
	var many []string
	for i := range 40 {
		many = append(many, fmt.Sprintf("mcp__tracker__some_longer_name_%d", i))
	}
	got := run("review", []string{a}, many)
	told("many", got, many[0])
	if !strings.Contains(got[0], " more (tools_unlisted") || !strings.Contains(got[0], "Each name is told once. The run: carman why ") {
		t.Errorf("many are told as %q", got[0])
	}
}
