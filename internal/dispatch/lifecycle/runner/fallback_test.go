package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/modeltier"
)

// falling is the reviving harness with tiers whose work has an else, and a
// reading of each tier's provider the test sets.
type falling struct {
	*reviving
	refused map[string]Refusal
}

func newFalling(t *testing.T) *falling {
	h := &falling{reviving: newReviving(t), refused: map[string]Refusal{}}
	set := modeltier.Set{"work": {Model: "claude-opus-5-5", Effort: "high", Harness: "claude", Else: "work-codex"},
		"work-codex": {Model: "gpt-6.3-astra", Effort: "high", Harness: "codex"}}
	h.records.Tiers, h.runner.ModelTiers = set, set
	h.runner.Refuses = func(_ context.Context, tier string) (Refusal, bool) {
		x, ok := h.refused[tier]
		return x, ok
	}
	return h
}

func (h *falling) task(t *testing.T, title string) records.Task {
	t.Helper()
	tk, err := h.records.CreateAs(context.Background(), "owner", "", records.NewTask{Title: title, Brief: "Do " + title, Agent: "builder", Tier: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tk, _, _ = h.records.Task(context.Background(), tk.ID)
	return tk
}

// failed has the task's first session's turn fail with the words given
// (cut: the harness said an error of the model's API).
func (h *falling) failed(t *testing.T, sid, pod, words string, cut bool) {
	t.Helper()
	h.pod(pod, sid)
	h.report(t, pod, Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, pod, Report{Session: sid, Kind: KindTurn})
	h.report(t, pod, Report{Session: sid, Kind: KindIdle, Failed: true, Reason: words, Cut: cut})
	h.report(t, pod, Report{Session: sid, Kind: KindHot})
}

func (h *falling) fallBack(t *testing.T, after time.Duration) int {
	t.Helper()
	h.now = h.now.Add(after)
	n, err := h.runner.FallBack(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// M8 (ADR 0148, decision 12, slice C8): a task of a tier with an else whose
// turn failed while every account of its provider refuses its model past
// the session's next wake is moved there by the dispatcher, the owner told
// in a line; nothing moves while one account answers, while the else's
// provider refuses too, or for a refusal that ends before the next wake.
func TestM8ARefusedEverywhereMovesATaskToItsTiersElse(t *testing.T) {
	h := newFalling(t) // 08:00 UTC
	ctx := context.Background()
	tk := h.task(t, "a change")
	sid := tk.Sessions[0]
	h.failed(t, sid, "p1", "You've hit your limit · resets 11am (UTC)", false)

	if n := h.fallBack(t, time.Minute); n != 0 {
		t.Fatal("moved while one account answers")
	}
	h.refused["work"] = Refusal{Until: h.now.Add(time.Minute), Why: "soon over"}
	if n := h.fallBack(t, 0); n != 0 {
		t.Fatal("moved for a refusal that ends before its next wake")
	}
	h.refused["work"] = Refusal{Until: h.now.Add(3 * time.Hour), Why: "the model's API refuses claude-opus-5-5 on every account"}
	h.refused["work-codex"] = Refusal{Until: h.now.Add(time.Hour), Why: "Codex's plan refuses"}
	if n := h.fallBack(t, 0); n != 0 {
		t.Fatal("moved to an else whose provider refuses too")
	}
	delete(h.refused, "work-codex")
	if n := h.fallBack(t, 0); n != 1 {
		t.Fatal("not moved while every account refuses")
	}
	got, _, _ := h.records.Task(ctx, tk.ID)
	if len(got.Sessions) != 2 || got.TierAsked != "work-codex" || got.HarnessName != "codex" {
		t.Fatalf("the moved task: %+v", got)
	}
	hv := got.Handovers[len(got.Handovers)-1]
	if hv.By != records.ByRule || hv.Why != records.ByMove || hv.Tier != "work-codex" || !strings.Contains(hv.Text, "tier work's provider refuses past its next wake: the model's API refuses claude-opus-5-5 on every account, until 2026-12-05 11:01 UTC") {
		t.Fatalf("its hand-over: %+v", hv)
	}
	if n := len(h.told); n == 0 || !strings.HasPrefix(h.told[n-1], "owner: The dispatcher moved task "+tk.ID+" (a change) from tier work to work-codex, session ") {
		t.Fatalf("the owner was not told: %v", h.told)
	}
	// The next session, on Codex, is not moved again by the rule: its
	// tier names no else.
	if n := h.fallBack(t, time.Minute); n != 0 {
		t.Fatal("moved again")
	}
}

// M8 (slice C8): a task whose turns were cut by errors of the model's API
// as often as Revive wakes it is moved to its tier's else where Revive
// would escalate it; one whose failures were not cuts, or not all of them
// (review M2), is escalated as before.
func TestM8ACutOutMovesATaskToItsTiersElse(t *testing.T) {
	h := newFalling(t)
	ctx := context.Background()
	cut := h.task(t, "cut").Sessions[0]
	other := h.task(t, "other").Sessions[0]
	broken := h.task(t, "broken").Sessions[0]
	h.failed(t, cut, "p1", "API Error: 529 overloaded", true)
	h.failed(t, other, "p2", "the harness ended: signal 9", false)
	h.failed(t, broken, "p3", "API Error: 529 overloaded", true)
	for i, wait := range []time.Duration{2 * time.Minute, 8 * time.Minute, 32 * time.Minute} {
		if n := h.fallBack(t, 0); n != 0 {
			t.Fatalf("moved before try %d", i+1)
		}
		h.revive(t, wait)
		between := "API Error: 529 overloaded"
		if i == 1 {
			between = "the harness ended: signal 9"
		}
		for _, s := range []struct{ id, pod, words string }{{cut, "p1", "API Error: 529 overloaded"}, {other, "p2", "the harness ended: signal 9"}, {broken, "p3", between}} {
			h.pod(s.pod, s.id)
			h.report(t, s.pod, Report{Session: s.id, Kind: KindTurn})
			h.report(t, s.pod, Report{Session: s.id, Kind: KindIdle, Failed: true, Reason: s.words, Cut: strings.HasPrefix(s.words, "API Error")})
			h.report(t, s.pod, Report{Session: s.id, Kind: KindHot})
		}
	}
	if n := h.fallBack(t, time.Minute); n != 1 {
		t.Fatalf("moved %d after the last try; want the cut one", n)
	}
	s, _, _ := h.records.Session(ctx, cut)
	tk, _, _ := h.records.Task(ctx, s.Task)
	if s.Ended.IsZero() || tk.TierAsked != "work-codex" || !strings.Contains(tk.Handovers[len(tk.Handovers)-1].Text, "were cut by the model's API not answering 4 times in a row") {
		t.Fatalf("the cut task: %+v", tk)
	}
	h.revive(t, 32*time.Minute)
	if len(h.escalated) != 2 {
		t.Fatalf("escalated %v; want the other and the broken one", h.escalated)
	}
}

// M8 (slice C8): a new task of a tier whose provider refuses starts on its
// else, recorded and told; while one account answers it starts on its own.
func TestM8ANewWorkStartsOnTheElseWhileRefused(t *testing.T) {
	h := newFalling(t)
	ctx := context.Background()
	own := h.task(t, "as asked")
	if s, _, _ := h.records.Session(ctx, own.Sessions[0]); s.Profile.HarnessName != "claude" || own.TierAsked != "work" {
		t.Fatalf("a task while its provider answers: %+v", s.Profile)
	}
	h.refused["work"] = Refusal{Until: h.now.Add(time.Hour), Why: "the model's API refuses claude-opus-5-5 on every account"}
	tk := h.task(t, "while refused")
	s, _, _ := h.records.Session(ctx, tk.Sessions[0])
	if tk.TierAsked != "work-codex" || s.Profile.HarnessName != "codex" || s.Profile.Model != "gpt-6.3-astra" {
		t.Fatalf("a new task while refused: %+v %+v", tk, s.Profile)
	}
	if n := len(h.told); n == 0 || !strings.Contains(h.told[n-1], "put task "+tk.ID+" (while refused) on tier work-codex, its tier work's else") {
		t.Fatalf("the owner was not told: %v", h.told)
	}
}

// M8 (slice C8, review A1): a cut that moves work is the provider's not
// answering, not the task's own error.
func TestM8AACutIsTheProvidersNotTheTasks(t *testing.T) {
	for words, want := range map[string]bool{
		"API Error: 529 overloaded":                                              true,
		"API Error: 500 Internal server error":                                   true,
		"API Error: Connection error.":                                           true,
		"(The turn failed: stream disconnected) (response_stream_disconnected)":  true,
		"API Error: 400 prompt is too long":                                      false,
		"API Error: 401 authentication_error":                                    false,
		"API Error":                                                              false,
		"API Error: 429 rate_limit_error":                                        false,
		"API Error: 402 the egress proxy refuses this call to the model: budget": false,
		"API Error: 503 the egress proxy refuses this call to the model: down":   false,
		"(The turn failed: denied) (inference_hook_denied)":                      false,
		"API Error: 502 the egress proxy has no credential for the model":        false,
		"API Error: 502 the egress proxy could not reach the model's API":        true,
		"(The turn failed: too long) (context_window_exceeded)":                  false,
	} {
		s := Session{TurnCut: true, TurnCuts: Retries + 1, Retries: Retries, TurnFailed: time.Unix(10, 0), RetriedAt: time.Unix(5, 0), TurnError: words}
		if got := cutOut(s); got != want {
			t.Errorf("%q: cut %v, want %v", words, got, want)
		}
		if s.TurnCuts = Retries; cutOut(s) {
			t.Errorf("%q: cut out after %d cuts", words, Retries)
		}
	}
}

// M8 (slice C8, review F1): a task Revive escalated after four cuts, its
// else refusing then, starts its count of cuts again: the owner who sets it
// open gives it its tries again, and one more cut does not move it.
func TestM8AnEscalationStartsTheCutsAgain(t *testing.T) {
	h := newFalling(t)
	ctx := context.Background()
	h.refused["work-codex"] = Refusal{Until: h.now.Add(time.Hour), Why: "Codex's plan refuses"}
	cut := h.task(t, "cut").Sessions[0]
	h.failed(t, cut, "p1", "API Error: 529 overloaded", true)
	for _, wait := range []time.Duration{2 * time.Minute, 8 * time.Minute, 32 * time.Minute} {
		h.revive(t, wait)
		h.pod("p1", cut)
		h.report(t, "p1", Report{Session: cut, Kind: KindTurn})
		h.report(t, "p1", Report{Session: cut, Kind: KindIdle, Failed: true, Reason: "API Error: 529 overloaded", Cut: true})
		h.report(t, "p1", Report{Session: cut, Kind: KindHot})
	}
	if s, _, _ := h.records.Session(ctx, cut); s.TurnCuts != Retries+1 {
		t.Fatalf("cuts %d; want %d", s.TurnCuts, Retries+1)
	}
	if n := h.fallBack(t, time.Minute); n != 0 {
		t.Fatal("moved to an else that refuses")
	}
	h.revive(t, 32*time.Minute)
	if len(h.escalated) != 1 {
		t.Fatalf("escalated %v", h.escalated)
	}
	if s, _, _ := h.records.Session(ctx, cut); s.TurnCuts != 0 {
		t.Fatalf("an escalation left %d cuts", s.TurnCuts)
	}
}
