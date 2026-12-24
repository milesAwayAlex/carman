package modeltier

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestM8SessionFollowsOnePair(t *testing.T) {
	both, err := Parse(`{"work":{"claude":{"config":{"model":"claude-next"},"weight":999},"codex":{"config":{"model":"gpt-next","effort":"high"},"weight":1}}}`)
	if err != nil {
		t.Fatal(err)
	}
	only, err := Parse(`{"work":{"codex":{"config":{"model":"gpt-only","effort":"medium"},"weight":1}}}`)
	if err != nil {
		t.Fatal(err)
	}
	// The fixed name used for releases doesn't change when a bare name
	// becomes qualified or vice versa. Cross the standing pod's wire too.
	b, _ := json.Marshal(both)
	var received Set
	if err := json.Unmarshal(b, &received); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"work", "work-codex"} {
		a := Start{Tier: name, Harness: "codex", Model: "gpt-old", Effort: "low"}
		got, note := received.Refresh(a)
		if got.Model != "gpt-next" || got.Effort != "high" || got.Harness != a.Harness || got.Tier != name || !strings.Contains(note, "without cache") {
			t.Fatal(got, note)
		}
		if again, n := both.Refresh(got); again != got || n != "" {
			t.Fatal(again, n)
		}
		next, _ := only.Refresh(got)
		if next.Model != "gpt-only" || next.Effort != "medium" {
			t.Fatal(next)
		}
		gone, n := Set{"work": {Model: "claude-only"}}.Refresh(next)
		if gone.Model != next.Model || gone.Effort != next.Effort || !gone.Follow.Missing || n == "" {
			t.Fatal(gone, n)
		}
		if _, n := (Set{}).Refresh(gone); n != "" {
			t.Fatal(n)
		}
		if back, n := only.Refresh(gone); back.Follow.Missing || n == "" {
			t.Fatal(back, n)
		}
	}
	for _, a := range []Start{{Model: "gpt-old", Harness: "codex"}, {Tier: "work", Model: "unknown"}, {Tier: None, Model: "claude-next", Harness: "claude"}} {
		if b, n := both.Refresh(a); b != a || n != "" {
			t.Fatal(b, n)
		}
	}
}

func TestR7SessionEffort(t *testing.T) {
	s := Set{"work": {Model: "same", Effort: "high"}}
	a := Start{Tier: "work", Harness: "claude", Model: "same", Effort: "low"}
	b, n := s.Refresh(a)
	if b.Effort != "high" || n == "" || strings.Contains(n, "cache") {
		t.Fatal(b, n)
	}
	a.Follow.Override = "low"
	if b, n = s.Refresh(a); a != b || n != "" {
		t.Fatal(b, n)
	}
	a.Follow = Follow{Default: "medium"}
	s["work"] = Tier{Model: "same"}
	if b, _ = s.Refresh(a); b.Effort != "medium" {
		t.Fatal(b)
	}
	a.Follow = Follow{}
	if b, _ = s.Refresh(a); b.Effort != "" {
		t.Fatal(b)
	}
}

func TestR6StandingSelection(t *testing.T) {
	for _, a := range []Start{{Harness: "other"}, {Harness: "claude", Tier: "two words"}, {Harness: "codex", Effort: "bogus"}, {Harness: "claude", Model: "--help"}, {Harness: "codex", Follow: Follow{Change: "line\nbreak"}}} {
		if a.ValidSelection() {
			t.Errorf("accepted %+v", a)
		}
	}
}
