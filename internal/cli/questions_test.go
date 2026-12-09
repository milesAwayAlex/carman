package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestR10QuestionsForTheOwner: a routine's report asks the owner what is
// under a heading "Question(s) for the owner" alone on its line (or going
// on inline after a colon), up to the next heading, sent whole. It fails
// toward sending: only an empty section, or a short one that begins with
// none, n/a, nothing or no question(s), asks nothing. A report that names
// the phrase in a sentence has no heading.
func TestR10QuestionsForTheOwner(t *testing.T) {
	long := "None of the entries disagree outright, but 20261204-235519-wolp and 20261128-073802-qbb5 say different things about the release train; which is right?"
	for name, c := range map[string]struct {
		report string
		asks   []string // in what Questions gives; none: it gives nothing
	}{
		"numbered":                             {"Did things.\n\n## Questions for the owner\n\n1. Which day?\n2. Keep it?\n\n## Undo\ncmem consolidate revert R", []string{"1. Which day?", "2. Keep it?"}},
		"lettered":                             {"Questions for the owner:\na. Production cadence: is it daily?\nb. Keep the old one?\n", []string{"a. Production cadence", "b. Keep the old one?"}},
		"bulleted, bold":                       {"**Questions for the owner**\n- Which day?\n", []string{"- Which day?"}},
		"a later heading":                      {"Questions for the owner\nnone\n\n## Questions for the owner\n1. Which?\n", []string{"1. Which?"}},
		"a plain sentence":                     {"## Questions for the owner\nShould the cadence be weekly?\n", []string{"Should the cadence be weekly?"}},
		"inline":                               {"Done.\n\nQuestions for the owner: should X be Y?\n", []string{"should X be Y?"}},
		"inline, bold":                         {"**Questions for the owner:** should X be Y?\n", []string{"should X be Y?"}},
		"singular":                             {"## Question for the owner\n1. Keep it?\n", []string{"1. Keep it?"}},
		"a parenthetical":                      {"## Questions for the owner (2)\n1. Keep it?\n2. Drop it?\n", []string{"1. Keep it?", "2. Drop it?"}},
		"none, then more":                      {"## Questions for the owner\n" + long + "\n", []string{"which is right?"}},
		"prose, then items":                    {"## Questions for the owner\nTwo things.\n\n1. Keep it?\n\n2. Drop it?\n", []string{"Two things.", "1. Keep it?", "2. Drop it?"}},
		"a bold label first":                   {"## Questions for the owner\n\n**Release cadence**\n1. Weekly or daily?\n\n**Left alone**\nThree entries.\n", []string{"**Release cadence**", "1. Weekly or daily?"}},
		"sub-headings":                         {"## Questions for the owner\n\n### 1. Release cadence\nWeekly or daily?\n\n### 2. The old note\nKeep it?\n\n## Undo\ncmem consolidate revert R\n", []string{"Weekly or daily?", "Keep it?"}},
		"a deeper heading":                     {"# Questions for the owner\n\n## Release cadence\nWeekly or daily?\n", []string{"Weekly or daily?"}},
		"a wrapped label":                      {"## Questions for the owner\n\nRelease cadence: one entry says weekly, the other\ndaily. Which is right?\n", []string{"Which is right?"}},
		"none, then a question":                {"## Questions for the owner\nNone.\n\nBut should we keep X?\n", []string{"should we keep X?"}},
		"none, except":                         {"## Questions for the owner\nNone, except: keep X?\n", []string{"keep X?"}},
		"none":                                 {"Did things.\n\n## Questions for the owner\n\nNone.\n", nil},
		"none this run":                        {"## Questions for the owner\n- None this run.\n", nil},
		"no questions item":                    {"## Questions for the owner\n- No questions for the owner.\n", nil},
		"none this time":                       {"## Questions for the owner\nNone this time.\n", nil},
		"none as items":                        {"## Questions for the owner\n- None\n- n/a\n", nil},
		"(none)":                               {"## Questions for the owner\n1. _none_\n", nil},
		"nothing":                              {"## Questions for the owner\nNothing to ask.\n", nil},
		"none, then undo":                      {"## Questions for the owner\nNone.\n\nUndo: cmem consolidate revert R 'why'\n", nil},
		"none, then the rest":                  {"## Questions for the owner\nNone.\n\nLeft alone: three scoped entries that look as if they might apply everywhere, each kept as it was, since nothing says otherwise.\n\nTo undo: cmem consolidate revert R 'why'\n", nil},
		"none, then the rest as items":         {"## Questions for the owner\nNone.\n\n- Left alone: three scoped entries that look as if they might apply everywhere, each kept as it was, since nothing says otherwise.\n- To undo: cmem consolidate revert R 'why'\n", nil},
		"none, then items at once":             {"## Questions for the owner\nNone.\n- Left alone: three scoped entries that look as if they might apply everywhere, each kept as it was.\n- To undo: cmem consolidate revert R 'why'\n", nil},
		"none, then a label that asks":         {"**Questions for the owner**\nNone.\n\n**Left alone**\nWas the old entry stale? No: it still holds for the release train, so it was kept as it was.\n", []string{"Was the old entry stale?"}},
		"a none lead-in, then a question item": {"## Questions for the owner\n- None of the merges needed you, but two entries disagree:\n- Which release cadence is right?\n", []string{"Which release cadence is right?"}},
		"nothing urgent, then a numbered one":  {"## Questions for the owner\n1. Nothing urgent, but one point:\n2. Keep the old note?\n", []string{"2. Keep the old note?"}},
		"none, then an item that asks":         {"## Questions for the owner\nNone.\n\n- Actually: keep X?\n", []string{"keep X?"}},
		"a labelled question":                  {"## Questions for the owner\n1. Keep it?\n\nRelease cadence: should it be weekly?\n\nTo undo: cmem consolidate revert R 'why'\n", []string{"1. Keep it?", "Release cadence: should it be weekly?"}},
		"inline none":                          {"Did things.\n\nQuestions for the owner: none.\n", nil},
		"no questions":                         {"Did things. No questions for the owner.\n", nil},
		"in prose":                             {"Did things. I left out the heading Questions for the owner since I have none.\n- Kept the entry.\n", nil},
		"a sentence opening":                   {"Questions for the owner were none this time.\n", nil},
		"empty":                                {"## Questions for the owner\n\n## Undo\ncmem consolidate revert R\n", nil},
		"no heading":                           {"Did things.\n", nil},
	} {
		got := Questions(c.report)
		if len(c.asks) == 0 {
			if got != "" {
				t.Errorf("%s: asks %q", name, got)
			}
			continue
		}
		if !strings.HasPrefix(got, "Questions for the owner:\n") {
			t.Errorf("%s: %q", name, got)
		}
		for _, a := range c.asks {
			if !strings.Contains(got, a) {
				t.Errorf("%s: %q does not ask %q", name, got, a)
			}
		}
		if strings.Contains(got, "revert") {
			t.Errorf("%s: what follows the questions is in them: %q", name, got)
		}
	}
}

// TestR10RoutineQuestionsCommand: cmem routine-questions prints a report's
// questions for the owner, from a file or standard input, and nothing
// where it has none.
func TestR10RoutineQuestionsCommand(t *testing.T) {
	dir := t.TempDir()
	asks := filepath.Join(dir, "asks.md")
	os.WriteFile(asks, []byte("Done.\n\n## Questions for the owner\n1. Which day?\n"), 0o644)
	none := filepath.Join(dir, "none.md")
	os.WriteFile(none, []byte("Done. No questions for the owner.\n"), 0o644)
	runQ := func(stdin string, args ...string) (string, int) {
		var out, errb bytes.Buffer
		code := runLocal(context.Background(), append([]string{"routine-questions"}, args...), func(string) string { return "" }, strings.NewReader(stdin), &out, &errb)
		return out.String(), code
	}
	if out, code := runQ("", asks); code != 0 || !strings.Contains(out, "1. Which day?") {
		t.Errorf("a file with questions: %d %q", code, out)
	}
	if out, code := runQ("", none); code != 0 || out != "" {
		t.Errorf("a file with none: %d %q", code, out)
	}
	if out, code := runQ("## Questions for the owner\n- Keep it?\n"); code != 0 || !strings.Contains(out, "Keep it?") {
		t.Errorf("standard input: %d %q", code, out)
	}
	if _, code := runQ("", filepath.Join(dir, "missing.md")); code == 0 {
		t.Errorf("a file that is not there is not an error")
	}
}
