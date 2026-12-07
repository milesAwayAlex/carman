package modeltier

import (
	"os"
	"strings"
	"testing"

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
