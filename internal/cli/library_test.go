package cli

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// How much of the library one run is given follows from its window, and a
// run that cannot read it all is told where to stop, what to say and how to
// mark it; the next goes on from there (ADR new-library-in-parts).
func TestM4_ARunReadsTheLibraryAsItsWindowAllows(t *testing.T) {
	laptop, worker, dreamer := newService(t)
	for i := range 60 {
		laptop.ok("", "note", "--kind", "fact", "--human", "alex", "--separate",
			fmt.Sprintf("Subject%d. %s", i, strings.Repeat(fmt.Sprintf("about%d ", i), 70)))
	}
	next := regexp.MustCompile(`Read the next part now, before you decide anything: cmem consolidate entries --from (\S+)`)
	markIt := regexp.MustCompile(`cmem consolidate read (\S+)`)
	subject := regexp.MustCompile(`Subject\d+\.`)
	read := func(window string) (seen map[string]bool, parts int, last string) {
		t.Helper()
		dreamer.env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = window
		seen = map[string]bool{}
		args := []string{"consolidate", "entries"}
		for {
			last = dreamer.ok("", args...)
			parts++
			if len(last) > 30_000 {
				t.Errorf("a part is %d characters: the harness shows no more than 30,000", len(last))
			}
			for _, s := range subject.FindAllString(last, -1) {
				seen[s] = true
			}
			m := next.FindStringSubmatch(last)
			if m == nil {
				return seen, parts, last
			}
			args = []string{"consolidate", "entries", "--from", m[1]}
		}
	}

	seen, parts, last := read("400000")
	if len(seen) != 60 || parts < 2 || !strings.Contains(last, "READING IS DONE: it was given the whole library") {
		t.Errorf("a large window: %d of 60 entries in %d parts, ending %q", len(seen), parts, last[max(0, len(last)-300):])
	}
	small, _, last := read("20000")
	expectContains(t, last, "READING IS DONE: this is as much as one run reads", "Say in the report that", "of 60 entries were not read this time")
	if len(small) >= 60 || len(small) < 20 {
		t.Errorf("a window of 20,000 tokens is given %d of 60 entries", len(small))
	}
	if _, _, code := worker.run("", "consolidate", "read", markIt.FindStringSubmatch(last)[1]); code == 0 {
		t.Error("a worker marked the library as read")
	}
	dreamer.ok("", "consolidate", "read", markIt.FindStringSubmatch(last)[1])
	expectContains(t, dreamer.ok("", "consolidate", "entries"), "It was last marked as read on")
	after, _, _ := read("20000")
	for i := range 60 {
		if s := fmt.Sprintf("Subject%d.", i); !small[s] && !after[s] {
			t.Errorf("neither night read %s", s)
		}
	}
	if _, stderr, code := dreamer.run("", "consolidate", "entries", "--from", "somewhere"); code == 0 || !strings.Contains(stderr, "is not a place in the library") {
		t.Errorf("a made-up place: %d %s", code, stderr)
	}
	// With no window said, the smallest a harness here works in.
	c := &command{getenv: func(string) string { return "" }}
	if share, part := c.share(); share != 300_000 || part != 28_000 {
		t.Errorf("with no window said: a share of %d in parts of %d", share, part)
	}
}

func TestM4_DistillingIsGivenTheLongEntriesOnly(t *testing.T) {
	laptop, _, dreamer := newService(t)
	laptop.ok("", "note", "--kind", "fact", "--human", "alex", "A short thing.")
	for i := range 40 {
		laptop.ok("", "note", "--kind", "fact", "--human", "alex", "--separate", fmt.Sprintf("Document%d. %s", i, strings.Repeat(fmt.Sprintf("day%d ", i), 600+i)))
	}
	first := dreamer.ok("", "consolidate", "entries", "--long")
	expectContains(t, first, "40 current entries are longer than 2500 characters", "Document0.", "more, longer than these: cmem consolidate entries --long --from ")
	if strings.Contains(first, "A short thing.") {
		t.Error("a short entry is listed for distilling")
	}
	m := regexp.MustCompile(`--long --from (\S+)`).FindStringSubmatch(first)
	expectContains(t, dreamer.ok("", "consolidate", "entries", "--long", "--from", m[1]), "Document39.", "That was the last of them.")
}
