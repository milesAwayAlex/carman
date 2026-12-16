package harness

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	// The pod's own rules for Codex are not the tests'.
	NoPermitFileInTests()
	os.Exit(m.Run())
}

// M8: a tier's harness word is claude (or nothing) or codex, and nothing
// else.
func TestM8AHarnessWordIsClaudeOrCodex(t *testing.T) {
	for word, want := range map[string]Kind{"": Claude, "claude": Claude, "codex": Codex, " codex ": Codex} {
		if k, err := Of(word); err != nil || k != want {
			t.Fatalf("%q: %s %v", word, k, err)
		}
	}
	for _, bad := range []string{"Claude", "openai", "gpt", "claude-code"} {
		if _, err := Of(bad); err == nil {
			t.Fatalf("%q taken for a harness", bad)
		}
	}
}

// M8: an effort is checked against the words its harness takes.
func TestM8AnEffortIsCheckedAgainstItsHarness(t *testing.T) {
	cases := []struct {
		k      Kind
		effort string
		ok     bool
	}{
		{Claude, "", true}, {Claude, "max", true}, {Claude, "ultra", false}, {Claude, "minimal", false},
		{Codex, "", true}, {Codex, "high", true}, {Codex, "ultra", true}, {Codex, "persistent", true}, {Codex, "huge", false},
	}
	for _, c := range cases {
		if got := c.k.TakesEffort(c.effort); got != c.ok {
			t.Fatalf("%s %q: %v", c.k, c.effort, got)
		}
	}
}

// M8: each row of decision 1's list refuses its kind of start on Codex,
// with its reason and the slice that takes it off; nothing is refused on
// the first harness.
func TestM8EachKindOfStartNotBuiltIsRefusedWithItsReason(t *testing.T) {
	// Slice C2 took standing sessions off: such a start is held by its
	// mode alone (StandingMode); slice C3 a session at the owner's
	// terminal and his conversations, held the same way (SessionMode).
	// Slices C1 and C7 took the move across harnesses and restricted
	// routines off; slice C5 an entry with plugins (their skills and MCP
	// servers given, the rest said: plugins.go).
	want := []Start{Auto, AsksPerson}
	l := List()
	if len(l) != len(want) {
		t.Fatalf("the list has %d rows, the ADR's table %d", len(l), len(want))
	}
	for i, s := range want {
		if l[i].Start != s || l[i].Harness != Codex || l[i].Reason == "" || l[i].Until == "" {
			t.Fatalf("row %d: %+v", i, l[i])
		}
		err := Refused(Codex, s)
		var r *Refusal
		if !errors.As(err, &r) || r.Start != s {
			t.Fatalf("%s is not refused on codex: %v", s, err)
		}
		if msg := err.Error(); !strings.HasPrefix(msg, "harness codex: ") || !strings.Contains(msg, l[i].Reason) || !strings.Contains(msg, l[i].Until) {
			t.Fatalf("%s: %q", s, msg)
		}
		if err := Refused(Claude, s); err != nil {
			t.Fatalf("%s refused on claude: %v", s, err)
		}
	}
	// Several kinds: the list's order says which is said.
	if err := Refused(Codex, AsksPerson, Auto); !strings.Contains(err.Error(), "auto mode needs Codex's sandbox") {
		t.Fatalf("the first of the list is not said first: %v", err)
	}
	if err := Refused(Codex, Attended); err != nil {
		t.Fatalf("C3: a session at the owner's terminal is refused: %v", err)
	}
	if err := Refused(Codex); err != nil {
		t.Fatalf("no kind is refused: %v", err)
	}
}

// M8: the chart refuses a render by the same list the seam refuses a start
// by: its file is this package's.
func TestM8TheChartReadsTheSameList(t *testing.T) {
	chart, err := os.ReadFile("../../charts/carman/files/harness.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(chart, SeamJSON()) {
		t.Fatal("charts/carman/files/harness.json differs from internal/harness/harness.json; copy the second over the first")
	}
	if len(Efforts[Claude]) == 0 || len(Efforts[Codex]) == 0 || len(ModelPrefixes) != 3 {
		t.Fatalf("the file's efforts or prefixes: %v %v", Efforts, ModelPrefixes)
	}
}

// M8: the mode that counts is the entry's own, else the chart's default.
func TestM8TheEffectiveModeIsTheChartsDefaultWhereUnset(t *testing.T) {
	cases := []struct {
		own                  string
		standing, restricted bool
		want                 string
	}{
		{"", true, false, AutoMode},
		{"acceptEdits", true, false, AcceptEdits},
		{"", false, false, Bypass},
		{"auto", false, false, AutoMode},
		{"", false, true, DontAsk},
	}
	for _, c := range cases {
		if got := Effective(c.own, c.standing, c.restricted); got != c.want {
			t.Fatalf("%+v: %s", c, got)
		}
	}
}

// M8: decision 9's table of modes, a test for each row. On the first
// harness every mode is itself.
func TestM8EachRowOfTheModesTable(t *testing.T) {
	type row struct {
		name       string
		mode       string
		restricted bool
		released   bool
		want       string
		refused    string
	}
	rows := []row{
		{"bypassPermissions: bypass, equal", Bypass, false, false, Bypass, ""},
		{"dontAsk on a restricted job: bypass, held by the managed hook (C4)", DontAsk, true, false, Bypass, ""},
		{"auto: refused until A7", AutoMode, false, false, "", "auto mode needs Codex's sandbox"},
		{"auto released for the tier: bypass", AutoMode, false, true, Bypass, ""},
		{"acceptEdits: refused", AcceptEdits, false, false, "", "asks a person"},
		{"default: refused", Default, false, false, "", "asks a person"},
		{"manual: refused", Manual, false, false, "", "asks a person"},
		{"plan: refused", Plan, false, false, "", "asks a person"},
		{"dontAsk anywhere else: refused", DontAsk, false, false, "", "asks a person"},
		{"a release does not widen a mode that asks", AcceptEdits, false, true, "", "asks a person"},
		{"any other: refused", "yolo", false, false, "", "no mode"},
	}
	for _, r := range rows {
		got, err := Mode(Codex, r.mode, r.restricted, r.released)
		if r.refused == "" {
			if err != nil || got != r.want {
				t.Fatalf("%s: %q %v", r.name, got, err)
			}
		} else if err == nil || got != "" || !strings.Contains(err.Error(), r.refused) {
			t.Fatalf("%s: %q %v", r.name, got, err)
		}
		if got, err := Mode(Claude, r.mode, r.restricted, r.released); err != nil || got != r.mode {
			t.Fatalf("%s, on claude: %q %v", r.name, got, err)
		}
	}
}

// M8: the start a mode makes is what Mode refuses by.
func TestM8TheModesStartIsWhatModeRefusesBy(t *testing.T) {
	for _, mode := range []string{Bypass, AutoMode, DontAsk, AcceptEdits, Default, Manual, Plan} {
		for _, restricted := range []bool{false, true} {
			for _, released := range []bool{false, true} {
				starts := ModeStart(Codex, mode, restricted, released)
				_, err := Mode(Codex, mode, restricted, released)
				if mode == DontAsk && restricted {
					continue // refused as a restricted agent, a start of its entry's kind
				}
				if (len(starts) > 0) != (err != nil) {
					t.Fatalf("%s restricted=%v released=%v: starts %v, mode's error %v", mode, restricted, released, starts, err)
				}
				if len(starts) > 0 && Refused(Codex, starts...) == nil {
					t.Fatalf("%s: %v not refused", mode, starts)
				}
			}
		}
		if s := ModeStart(Claude, mode, false, false); s != nil {
			t.Fatalf("claude: %s makes %v", mode, s)
		}
	}
}

// M8: a trial's dispatcher told to try a kind of start of the list
// (harness.trying, DISPATCHER_HARNESS_TRYING) starts it; every other row
// still refuses, and nothing else is told so.
func TestM8ATrialTriesAKindOfStartNotBuilt(t *testing.T) {
	t.Setenv(TryingEnv, " asks-person ,")
	if err := Refused(Codex, AsksPerson); err != nil {
		t.Fatalf("a kind tried is refused: %v", err)
	}
	var r *Refusal
	if err := Refused(Codex, AsksPerson, Auto); !errors.As(err, &r) || r.Start != Auto {
		t.Fatalf("the kinds not tried: %v", err)
	}
	t.Setenv(TryingEnv, "")
	if err := Refused(Codex, AsksPerson); err == nil {
		t.Fatal("refused no more once nothing is tried")
	}
}
