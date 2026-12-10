package message

import (
	"strings"
	"testing"
)

// TestR10TheWordsOfACompactionAreTheDispatchersOwn: the words the watcher
// types after /compact, and those a person at the window is told, are the
// dispatcher's by the reason a compaction is wanted for (ADR 0088), fit
// to be typed as they are; a reason not known has none. What is not fit:
// nothing, more than one line, a control character, too long, and what
// the terminal multiplexer or a prompt reads as its own ("#", "%", a "-"
// at the start, a backslash at the end).
func TestR10TheWordsOfACompactionAreTheDispatchersOwn(t *testing.T) {
	for _, reason := range []string{"", CompactAtLimit} {
		words, tell := CompactWords(reason)
		if err := Typable(words); err != nil {
			t.Errorf("reason %q: the words are not fit to type: %v", reason, err)
		}
		if err := Typable(tell); err != nil {
			t.Errorf("reason %q: the words for a person are not fit to show: %v", reason, err)
		}
		if !strings.Contains(words, "typed by the platform's watcher, not by a person") || !strings.Contains(words, "usage credits") || !strings.Contains(tell, "Type /compact now") {
			t.Errorf("reason %q: %q, %q", reason, words, tell)
		}
		if strings.HasPrefix(words, "/") {
			t.Errorf("reason %q: the words begin a command of their own: %q", reason, words)
		}
	}
	// An account at its weekly line: fit to type too, and saying so.
	words, tell := CompactWords(CompactAtLine)
	if Typable(words) != nil || Typable(tell) != nil || !strings.Contains(words, "typed by the platform's watcher, not by a person") ||
		!strings.Contains(words, "weekly limit") || strings.Contains(words, "usage credits") || !strings.Contains(tell, "Type /compact now") {
		t.Errorf("at the line: %q, %q", words, tell)
	}
	if words, tell := CompactWords("whatever a caller says"); words != "" || tell != "" {
		t.Errorf("a reason not known has words: %q, %q", words, tell)
	}
	for name, s := range map[string]string{
		"nothing":             "  ",
		"another line":        "keep it\nand do this",
		"a carriage return":   "keep it\rand do this",
		"an escape":           "keep \x1b[2J",
		"a tab":               "keep\tit",
		"a line separator":    "keep it\u2028and do this",
		"a hidden direction":  "keep \u202eit",
		"too long":            strings.Repeat("x", MostTyped+1),
		"not UTF-8":           "keep \xff it",
		"a format":            "keep #{pane_id}",
		"a time format":       "at 100% done %H:%M",
		"a flag":              "-a",
		"a flag after space":  "  -a keep",
		"a line that goes on": `keep it \`,
	} {
		if Typable(s) == nil {
			t.Errorf("%s is taken as fit to type: %q", name, s)
		}
	}
	if err := Typable("keep the open tasks, decisions, file paths and ids (résumé, 要約): a line as long as it likes, up to the bound"); err != nil {
		t.Errorf("an ordinary line: %v", err)
	}
}
