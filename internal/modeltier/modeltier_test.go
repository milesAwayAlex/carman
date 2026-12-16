package modeltier

import (
	"os"
	"strings"
	"testing"

	"carman/internal/harness"
	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

const four = `{"check":{"model":"claude-haiku-5-5","effort":"medium"},"scoped":{"model":"claude-sonnet-5-5","effort":"medium"},` +
	`"work":{"model":"claude-opus-5-5","effort":"high"},"hard":{"model":"claude-fable-5-2","effort":"high"}}`

// R7: a tier's name stands for its model and effort; a model's name is
// itself.
func TestR7ATierNameResolvesToItsModelAndEffort(t *testing.T) {
	s, err := Parse(four)
	if err != nil {
		t.Fatal(err)
	}
	if m, e, n := s.Resolve("work"); m != "claude-opus-5-5" || e != "high" || n != "work" {
		t.Fatalf("work: %s %s %s", m, e, n)
	}
	if m, e, n := s.Resolve("claude-opus-5-5"); m != "claude-opus-5-5" || e != "" || n != "" {
		t.Fatalf("a model's name: %s %s %s", m, e, n)
	}
	var none Set
	if m, _, n := none.Resolve("work"); m != "work" || n != "" {
		t.Fatalf("no tiers: %s %s", m, n)
	}
}

// R7: the tier that answered is the one whose model and effort the run
// had: the asked one first, none where no tier fits.
func TestR7TheTierThatAnsweredIsTheOneThatFits(t *testing.T) {
	s, _ := Parse(four)
	for _, c := range []struct{ model, effort, asked, want string }{
		{"claude-opus-5-5", "high", "work", "work"},
		{"claude-opus-5-5-20261101", "high", "", "work"},
		{"claude-fable-5-2", "high", "work", "hard"},
		{"claude-opus-5-5", "medium", "work", None},
		{"claude-opus-5-5", "unknown", "", None},
		{"", "high", "work", ""},
	} {
		if got := s.Answered(c.model, c.effort, c.asked); got != c.want {
			t.Errorf("%s at %s, asked %q: %q, want %q", c.model, c.effort, c.asked, got, c.want)
		}
	}
	// Two tiers alike: the one asked, else the first by name.
	twin, _ := Parse(`{"work":{"model":"m","effort":"high"},"hard":{"model":"m","effort":"high"}}`)
	if got := twin.Answered("m", "high", "work"); got != "work" {
		t.Fatalf("asked work: %s", got)
	}
	if got := twin.Answered("m", "high", ""); got != "hard" {
		t.Fatalf("none asked: %s", got)
	}
	// A tier that says no effort fits a run that said none.
	plain, _ := Parse(`{"work":{"model":"m"}}`)
	if got := plain.Answered("m", "unknown", ""); got != "work" {
		t.Fatalf("no effort: %s", got)
	}
	var empty Set
	if got := empty.Answered("m", "high", ""); got != "" {
		t.Fatalf("no tiers: %q", got)
	}
}

func TestR7TiersAreChecked(t *testing.T) {
	for _, raw := range []string{
		`{"Work":{"model":"m"}}`,
		`{"claude-opus":{"model":"m"}}`,
		`{"work":{"model":""}}`,
		`{"work":{"model":"m","effort":"huge"}}`,
		`[1]`,
	} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: taken", raw)
		}
	}
	if s, err := Parse(" "); err != nil || s != nil {
		t.Fatalf("empty: %v %v", s, err)
	}
	s, _ := Parse(four)
	if s.Known("work") != nil || s.Known("huge") == nil || !strings.Contains(s.Known("huge").Error(), "check, hard, scoped, work") {
		t.Fatalf("known: %v", s.Known("huge"))
	}
	var none Set
	if err := none.Known("work"); err == nil || !strings.Contains(err.Error(), "names no tiers") {
		t.Fatalf("no tiers: %v", err)
	}
}

// M8: a tier names its harness (ADR 0148, decision 1): claude where it
// names none, codex, nothing else; a model named directly runs on the
// first harness.
func TestM8ATierNamesItsHarness(t *testing.T) {
	s, err := Parse(`{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","effort":"ultra","harness":"codex"},"check":{"model":"claude-haiku-5-5","harness":"claude"}}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]harness.Kind{"work": harness.Claude, "work-codex": harness.Codex, "check": harness.Claude, "gpt-6.3-astra": harness.Claude, "claude-opus-5-5": harness.Claude, "": harness.Claude} {
		if got := s.Harness(name); got != want {
			t.Errorf("%q: %s, want %s", name, got, want)
		}
	}
	if m, e, n := s.Resolve("work-codex"); m != "gpt-6.3-astra" || e != "ultra" || n != "work-codex" {
		t.Fatalf("a Codex tier resolves as any: %s %s %s", m, e, n)
	}
	var none Set
	if none.Harness("work") != harness.Claude {
		t.Fatal("no tiers: not the first harness")
	}
}

// M8: a tier's name starts with no vendor's model prefix, its harness is
// one there is, and its effort is one its harness takes.
func TestM8TheNamesRuleAndEachHarnessesEfforts(t *testing.T) {
	for _, raw := range []string{
		`{"gpt-work":{"model":"m"}}`,
		`{"codex-work":{"model":"m","harness":"codex"}}`,
		`{"claude-work":{"model":"m"}}`,
		`{"work":{"model":"m","harness":"openai"}}`,
		`{"work":{"model":"m","effort":"ultra"}}`,
		`{"work":{"model":"m","effort":"minimal","harness":"codex"}}`,
	} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: taken", raw)
		}
	}
	for _, raw := range []string{
		`{"work-codex":{"model":"m","effort":"persistent","harness":"codex"}}`,
		`{"hard-codex":{"model":"m","effort":"max","harness":"codex"}}`,
		`{"work":{"model":"m","effort":"max","harness":"claude"}}`,
	} {
		if _, err := Parse(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// M8: a tier's else (ADR 0148, decision 12, slice C8) names another tier
// of the set, on the other harness; anything else is refused at parse.
func TestM8ATiersElseIsAnotherTierOnTheOtherHarness(t *testing.T) {
	s, err := Parse(`{"work":{"model":"claude-opus-5-5","effort":"high","else":"work-codex"},"work-codex":{"model":"gpt-5.6","effort":"high","harness":"codex","else":"work"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if s.Else("work") != "work-codex" || s.Else("work-codex") != "work" || s.Else("none") != "" {
		t.Fatalf("else: %q %q", s.Else("work"), s.Else("work-codex"))
	}
	for raw, want := range map[string]string{
		`{"work":{"model":"m","else":"gone"}}`:                                                    `else "gone" is no tier`,
		`{"work":{"model":"m","else":"work"}}`:                                                    "on the claude harness too",
		`{"work":{"model":"m","else":"check"},"check":{"model":"n"}}`:                             "on the claude harness too",
		`{"work":{"model":"m","harness":"codex","else":"w"},"w":{"model":"n","harness":"codex"}}`: "on the codex harness too",
	} {
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
}
