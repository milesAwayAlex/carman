package cli

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// How much of the library one run is given follows from its window, and a
// run that cannot read it all is told where to stop, what to say and how to
// mark it; the next goes on from there (ADR 0177).
func TestM4_ARunReadsTheLibraryAsItsWindowAllows(t *testing.T) {
	laptop, worker, dreamer := newService(t)
	for i := range 120 {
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
	if len(seen) != 120 || parts < 2 || !strings.Contains(last, "READING IS DONE: it was given every current entry") {
		t.Errorf("a large window: %d of 120 entries in %d parts, ending %q", len(seen), parts, last[max(0, len(last)-300):])
	}
	small, _, last := read("100000")
	expectContains(t, last, "READING IS DONE: this is as much as one run is given", "Say in the report that", "of 120 entries were not read this time")
	if len(small) >= 120 || len(small) < 60 {
		t.Errorf("a window of 100,000 tokens is given %d of 120 entries", len(small))
	}
	if _, _, code := worker.run("", "consolidate", "read", markIt.FindStringSubmatch(last)[1]); code == 0 {
		t.Error("a worker marked the library as read")
	}
	dreamer.ok("", "consolidate", "read", markIt.FindStringSubmatch(last)[1])
	expectContains(t, dreamer.ok("", "consolidate", "entries"), "The last run that marked what it read did on")
	after, _, _ := read("100000")
	for i := range 120 {
		if s := fmt.Sprintf("Subject%d.", i); !small[s] && !after[s] {
			t.Errorf("neither night read %s", s)
		}
	}
	if _, stderr, code := dreamer.run("", "consolidate", "entries", "--from", "somewhere"); code == 0 || !strings.Contains(stderr, "is not a place in a reading of the library") {
		t.Errorf("a made-up place: %d %s", code, stderr)
	}
	// What a run is given fits before the harness compacts, 33,000 tokens
	// short of the window, with room to work in after it: also at 2.3 bytes
	// a token, the densest entries seen, and with its first prompt.
	for said, window := range map[string]int{"": 200_000, "20000": 100_000, "100000": 100_000, "200000": 200_000, "400000": 400_000, "1000000": 1_000_000} {
		c := &command{getenv: func(k string) string { return map[string]string{compactWindow: said}[k] }}
		share, part := c.share()
		if read, room := share*10/23+17_000, window-33_000; read > room*4/5 || part <= aroundPart || part > oneOutput {
			t.Errorf("window %q: a share of %d in parts of %d is some %d tokens of %d", said, share, part, read, room)
		}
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

// However long the lines around the texts are, a part is no longer than the
// store counts it: the harness keeps a longer output in a file, and the
// line that says what to do next, at its end, is not seen.
func TestM4_APartIsNoLongerThanItSays(t *testing.T) {
	laptop, _, dreamer := newService(t)
	run := regexp.MustCompile(`Run (\S+) is open`).FindStringSubmatch(dreamer.ok("", "consolidate", "start", "a merge"))[1]
	more := "And so on. "
	add := func(i int) string {
		args := []string{"note", "--kind", "procedure", "--separate"}
		for n := range 4 {
			args = append(args, "--scope", fmt.Sprintf("repo:git.example.org/%s/%d-%d", strings.Repeat("x", 60), i%2, n))
		}
		if i%3 == 0 {
			args = append(args, "--evidence", "seen")
		} else {
			args = append(args, "--human", strings.Repeat("n", 60))
		}
		return strings.Fields(laptop.ok("", append(args, fmt.Sprintf("Step of the same job about the shared archive, as before, in place %d. %s", i, strings.Repeat(more, i)))...))[1]
	}
	var ids []string
	for i := range 45 {
		ids = append(ids, add(i))
		if i%4 == 0 {
			laptop.ok("", "flag", ids[i], strings.Repeat("It is not so. ", i+1))
		}
	}
	merge := []string{"supersede", ids[1], "--run", run, "--kind", "procedure", "--from", ids[1], "--drops", "1: one", "--drops", "5: one", "--drops", "7: one", "--drops", "11: one", "--drops", "13: one"}
	for _, i := range []int{5, 7, 11, 13} {
		merge = append(merge, "--absorb", ids[i], "--from", ids[i])
	}
	if _, stderr, code := dreamer.run("", append(merge, "Step of the same job about the shared archive, as before, in places.")...); code != 0 {
		t.Fatalf("merge: %s", stderr)
	}
	// Letters of more than one byte, which the harness counts as bytes.
	more = "И так далее. "
	for i := range 40 {
		add(i + 45)
	}
	// Flags are never taken away: the newest are shown.
	for i := range 60 {
		laptop.ok("", "flag", ids[2], fmt.Sprintf("Reason %d. %s", i, strings.Repeat("It is not so. ", 80)))
	}
	for i := range 400 {
		laptop.ok("", "flag", ids[6], fmt.Sprintf("old %d", i))
	}
	laptop.ok("", "flag", ids[3], strings.Repeat("It is not so. ", 3000))
	for _, window := range []string{"100000", "400000"} {
		dreamer.env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = window
		share, size := (&command{getenv: func(k string) string { return dreamer.env[k] }}).share()
		total, parts, flagged := 0, 0, false
		for args := []string{"consolidate", "entries"}; ; {
			out := dreamer.ok("", args...)
			n := len(out)
			if strings.Contains(out, "Reason 59.") {
				flagged = true
				expectContains(t, out, " earlier flags: cmem get "+ids[2])
			}
			parts++
			if total += n; n > size {
				t.Errorf("window %s: a part is %d bytes, over %d", window, n, size)
			}
			m := regexp.MustCompile(`cmem consolidate entries --from (\S+)`).FindStringSubmatch(out)
			if m == nil {
				break
			}
			args = []string{"consolidate", "entries", "--from", m[1]}
		}
		if window == "400000" && !flagged {
			t.Error("the newest flag is not shown")
		}
		if total > share+parts*aroundPart {
			t.Errorf("window %s: a run is given %d bytes, over its share of %d", window, total, share)
		}
	}
}
