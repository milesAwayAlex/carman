package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestR10QuestionsForTheOwner: a routine's report asks the owner something
// only under a line that is the heading alone, with at least one item that
// is a question; a report that says it has none, or names the phrase in a
// sentence, asks nothing.
func TestR10QuestionsForTheOwner(t *testing.T) {
	for name, c := range map[string]struct {
		report string
		asks   []string // in what Questions gives; none: it gives nothing
	}{
		"numbered":         {"Did things.\n\n## Questions for the owner\n\n1. Which day?\n2. Keep it?\n\nUndo: cmem consolidate revert R", []string{"1. Which day?", "2. Keep it?"}},
		"lettered":         {"Questions for the owner:\na. Production cadence: is it daily?\nb. Keep the old one?\n", []string{"a. Production cadence", "b. Keep the old one?"}},
		"bulleted, bold":   {"**Questions for the owner**\n- Which day?\n", []string{"- Which day?"}},
		"a later heading":  {"Questions for the owner\nnone\n\n## Questions for the owner\n1. Which?\n", []string{"1. Which?"}},
		"none":             {"Did things.\n\n## Questions for the owner\n\nNone.\n", nil},
		"none as an item":  {"## Questions for the owner\n- None\n- n/a\n", nil},
		"(none)":           {"## Questions for the owner\n1. (none)\n", nil},
		"inline none":      {"Did things.\n\nQuestions for the owner: none.\n", nil},
		"no questions":     {"Did things. No questions for the owner.\n", nil},
		"in prose":         {"Did things. I left out the heading Questions for the owner since I have none.\n- Kept the entry.\n", nil},
		"a heading, prose": {"## Questions for the owner\nI have none this time.\n", nil},
		"empty":            {"## Questions for the owner\n\n## Undo\ncmem consolidate revert R\n", nil},
		"no heading":       {"Did things.\n", nil},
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
