package harness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// M8 (ADR 0148, decision 12, slice C1): the digest's reader takes the
// assistant's texts from either harness's conversation file, recorded from
// real turns against the stand-in: Claude Code's transcript (a tool call
// and its result between, a second turn resumed) and Codex's rollout (its
// event_msg copies not counted twice); the last n, oldest first.
func TestM8LastSaidReadsEitherHarnesssConversation(t *testing.T) {
	for _, c := range []struct {
		file string
		want []string
	}{
		{"testdata/claude-transcript-two-turns.jsonl", []string{"result 1: LEG-ONE-SAID two", "result 1: LEG-ONE-SAID two"}},
		{"testdata/codex-session-rollout-two-turns.jsonl", []string{"result 1: Script completed Wall time 0.1 seconds Output:", "result 1: Script completed Wall time 0.1 seconds Output:"}},
	} {
		said, err := LastSaid(c.file, 5, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		var got []string
		for _, s := range said {
			got = append(got, s.Text)
		}
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%s: said %q, want %q", c.file, got, c.want)
		}
		one, _ := LastSaid(c.file, 1, 0)
		if len(one) != 1 {
			t.Fatalf("%s: the last one: %+v", c.file, one)
		}
	}
	// What each was asked last: the second turn's prompt (a tool's result,
	// Codex's environment context and instructions are not prompts); a
	// turn refused by Codex's limit leaves its prompt and no text.
	for file, want := range map[string]string{
		"testdata/claude-transcript-two-turns.jsonl":     "Again, with a second line.",
		"testdata/codex-session-rollout-two-turns.jsonl": "Again.",
		"testdata/codex-session-rollout-limit.jsonl":     "Hello again.",
	} {
		if asked, err := LastAsked(file, 0); err != nil || asked.Text != want {
			t.Fatalf("%s: asked %q (%v), want %q", file, asked.Text, err, want)
		}
	}
	if said, _ := LastSaid("testdata/codex-session-rollout-limit.jsonl", 5, 0); len(said) != 0 {
		t.Fatalf("a refused turn's text: %+v", said)
	}
}

// M8: the last prompt is the main conversation's, not a tool's result, a
// meta record, a subagent's or one in a tag; cut as a text is.
func TestM8LastAskedIsTheLastPrompt(t *testing.T) {
	f := filepath.Join(t.TempDir(), "c.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"the first"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"ACROSS-WAKE: go on"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"a result"}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"a caveat"}}`,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"a subagent's prompt"}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/x</command-name>"}}`,
		`{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 429"}]},"isApiErrorMessage":true}`,
	}
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a, err := LastAsked(f, 0); err != nil || a.Text != "ACROSS-WAKE: go on" {
		t.Fatalf("asked %+v, %v", a, err)
	}
	if a, _ := LastAsked(f, 10); !a.Cut || len(a.Text) > 10 {
		t.Fatalf("cut: %+v", a)
	}
	if _, err := LastAsked(f+".zst", 0); !errors.Is(err, ErrCompressed) {
		t.Fatalf("a compressed file: %v", err)
	}
}

// M8: what is not the session's own text is left out (a subagent's of the
// first harness, its thinking and tool calls, the user's, the harness's
// own words of an API error or a limit, a line that is no JSON); a long text is cut in the middle, its start and end kept,
// whole runes; the last n are kept; a compressed file is said, not read.
func TestM8LastSaidKeepsTheSessionsOwnTexts(t *testing.T) {
	dir := t.TempDir()
	long := "START " + strings.Repeat("é", 3000) + " END"
	lines := []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`,
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"a subagent's"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"tool_use","name":"Bash","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":"the assistant said nothing here"}}`,
		`{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 529 overloaded"}]},"isApiErrorMessage":true}`,
		`{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit"}]}}`,
		`not json "assistant"`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"second"},{"type":"text","text":"and more"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + long + `"}]}}`,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"the same again, from Codex's events"}}`,
		`{"type":"response_item","payload":{"type":"reasoning","role":"assistant","content":[{"type":"output_text","text":"no"}]}}`,
	}
	f := filepath.Join(dir, "c.jsonl")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := LastSaid(f, 2, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(said) != 2 || said[0].Text != "second\nand more" || said[0].Cut {
		t.Fatalf("said: %+v", said)
	}
	cut := said[1]
	if !cut.Cut || len(cut.Text) > 500 || !strings.HasPrefix(cut.Text, "START ") || !strings.HasSuffix(cut.Text, " END") || !strings.Contains(cut.Text, "[... cut here ...]") || !utf8.ValidString(cut.Text) {
		t.Fatalf("the long text, cut: %d bytes, %q...", len(cut.Text), cut.Text[:40])
	}
	all, _ := LastSaid(f, 10, 0)
	if len(all) != 3 || all[0].Text != "first" {
		t.Fatalf("all: %+v", all)
	}
	if _, err := LastSaid(f+".zst", 5, 0); !errors.Is(err, ErrCompressed) {
		t.Fatalf("a compressed file: %v", err)
	}
	if _, err := LastSaid(filepath.Join(dir, "none.jsonl"), 5, 0); err == nil {
		t.Fatal("a file that is not there was read")
	}
}
