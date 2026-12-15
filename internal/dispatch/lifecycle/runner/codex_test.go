package runner

import (
	seam "carman/internal/harness"
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// M8: the id Codex chose for a session's conversation (ADR 0148,
// decision 8, slice B3a) is kept on the session's record as first said,
// said again by a pod that found it again with nothing recorded, never
// replaced by another, and given to every later pod of the session, which
// resumes it.
func TestM8TheConversationIsKeptOnceAndGivenToTheNextPod(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	reply := h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"}).(PodReply)
	if reply.HarnessConversation != "" {
		t.Fatalf("a session that has not begun is given a conversation: %+v", reply)
	}
	const id = "01a2784f-413c-7e72-8d58-2623d407f099"
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindConversation, Conversation: id})
	before := len(h.mem.Events())
	h.report(t, "p1", Report{Session: sid, Kind: KindConversation, Conversation: id})
	if len(h.mem.Events()) != before {
		t.Error("the same id said again was recorded again")
	}
	for _, bad := range []string{"01a2784b-0000-7000-8000-000000000000", "", "a/b", strings.Repeat("x", 201)} {
		if _, err := h.runner.Report(ctx, "builder", "p1", Report{Session: sid, Kind: KindConversation, Conversation: bad}); err == nil {
			t.Errorf("the conversation %q was taken", bad)
		}
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.Conversation != id {
		t.Fatalf("kept %q", s.Conversation)
	}
	var said int
	for _, e := range h.mem.Events() {
		if e.Type == "lifecycle.session.conversation" && strings.Contains(string(e.Data), id) {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the conversation recorded %d times", said)
	}
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.pod("p2", sid)
	reply = h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "0.177.4"}).(PodReply)
	if reply.HarnessConversation != id {
		t.Fatalf("the next pod is not given the conversation: %+v", reply)
	}
}

// M8, R6: a session on Codex resumed for a follow-up from forgotten
// (nothing of its volume kept) has its conversation cleared where it is
// given its new volume (the tiers' fresh; ADR 0148, decision 8, review
// S3): its pod is given none, so its first
// turn begins one, and the conversation that turn's pod reports is kept,
// once, as a first one would be.
func TestM8AFollowUpFromForgottenKeepsTheNewConversation(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	const first, second = "01a2784f-413c-7e72-8d58-2623d407f099", "01a279cd-0a71-7e91-87fc-1f5e1ed70b85"
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindConversation, Conversation: first})
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p1"}, sid, task.ID, records.Done, records.Result{First: "changed"}); err != nil {
		t.Fatal(err)
	}
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	if _, err := h.records.SessionEvent(ctx, sid, "forgotten", nil, func(x *records.Session) error {
		x.Tier, x.Volume, x.Pod = records.TierForgotten, "", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := h.records.FollowUpFor(ctx, sid, message.Owner, true, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	// Woken on a new volume, as the tiers' Ensure does for forgotten
	// (fresh), which clears the lost conversation in the same change.
	if _, err := h.records.SessionEvent(ctx, sid, "fresh", nil, func(x *records.Session) error {
		x.Tier, x.Volume = records.TierHot, "session-"+sid+"-2"
		x.Conversation, x.LastRequest, x.PromptTokens = "", time.Time{}, 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.wake(sid, "m1"); err != nil {
		t.Fatalf("the follow-up's wake: %v", err)
	}
	h.pod("p2", sid)
	reply := h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "0.177.4"}).(PodReply)
	if reply.HarnessConversation != "" || reply.Resumed == nil || reply.Resumed.From != records.TierForgotten {
		t.Fatalf("the follow-up's pod is given the forgotten conversation: %+v %+v", reply, reply.Resumed)
	}
	h.report(t, "p2", Report{Session: sid, Kind: KindTurn, Resume: true, Resumed: true})
	h.report(t, "p2", Report{Session: sid, Kind: KindConversation, Conversation: second})
	if s, _, _ := h.records.Session(ctx, sid); s.Conversation != second {
		t.Fatalf("the follow-up's conversation is not kept: %q", s.Conversation)
	}
	if _, err := h.runner.Report(ctx, "builder", "p2", Report{Session: sid, Kind: KindConversation, Conversation: first}); err == nil {
		t.Fatal("the new conversation was replaced by the forgotten one")
	}
}

// M8: a turn on Codex refused for the plan's usage limit, which Codex
// says by its code and not in words the first harness's reading knows, is
// woken again only once the reset its standing named has passed; a turn
// cut by an error of the model's API is on record as cut and woken as any
// failed turn.
func TestM8ATurnRefusedForThePlansLimitByItsCodeWaitsForTheReset(t *testing.T) {
	h := newReviving(t) // 08:00 UTC
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Limited: true, Resets: h.now.Add(3 * time.Hour),
		Reason: "You’ve hit your usage limit. Try again at Dec 5th, 2026 11:00 AM. (usage_limit_exceeded)"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	s, _, _ := h.records.Session(ctx, sid)
	if !s.TurnLimited || !s.TurnResets.Equal(h.now.Add(3*time.Hour)) {
		t.Fatalf("the record: limited %v, resets %v", s.TurnLimited, s.TurnResets)
	}
	h.revive(t, 2*time.Hour)
	if len(h.told) != 0 || len(h.escalated) != 0 {
		t.Fatalf("woken before the reset: told %v, escalated %v", h.told, h.escalated)
	}
	h.revive(t, time.Hour+time.Minute)
	if len(h.told) != 1 {
		t.Fatalf("not woken after the reset: %v", h.told)
	}
	// A turn that ends well clears it.
	h.pod("p2", sid)
	h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "0.177.4"})
	h.report(t, "p2", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p2", Report{Session: sid, Kind: KindIdle})
	if s, _, _ = h.records.Session(ctx, sid); s.TurnLimited || !s.TurnResets.IsZero() {
		t.Fatalf("a turn that ended well left the limit on record: %v %v", s.TurnLimited, s.TurnResets)
	}

	h = newReviving(t)
	sid = h.task("another").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Cut: true, Reason: "(The turn failed: stream disconnected before completion (other))"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	var cut bool
	for _, e := range h.mem.Events() {
		cut = cut || (e.Type == "lifecycle.session.idle" && strings.Contains(string(e.Data), `"cut":true`))
	}
	if !cut {
		t.Fatal("the cut turn is not on record as cut")
	}
	h.revive(t, RetryWait(0)+time.Minute)
	if len(h.told) != 1 || !strings.Contains(h.told[0], "your last turn did not finish") {
		t.Fatalf("the cut turn was not woken again: %v", h.told)
	}
}

// M8: a session on Codex keeps Codex's home on its volume (ADR 0148,
// decision 5): its pods are given CODEX_HOME there; the first harness's
// are not.
func TestM8ACodexSessionsHomeIsOnItsVolume(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ kind, want string }{{"codex", "/session/codex"}, {"claude", ""}, {"", ""}} {
		job := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "agent"}}}}}}
		s := Session{ID: "s1", Agent: "builder", Profile: Profile{HarnessName: c.kind}}
		if err := h.runner.amend(job, s, "session-s1", Start); err != nil {
			t.Fatal(err)
		}
		c0 := asList(kube.Dig(job, "spec", "template", "spec", "containers"))[0].(map[string]any)
		if got := env(c0)["CODEX_HOME"]; got != c.want {
			t.Errorf("%q: CODEX_HOME %q, want %q", c.kind, got, c.want)
		}
	}
}

// M8: a turn on Codex refused for the plan's limit by its code with no
// reset said waits an hour (LimitUnsaid) before each wake, not the
// retries' minutes, and one said too far off no longer than
// LimitHeldAtMost; and a later failure of another kind (its pod failed)
// takes the limit's mark off, so that it is woken as any failed turn.
func TestM8ALimitWithNoResetSaidWaitsAndAnotherFailureIsNoLimit(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Limited: true, Reason: "(The turn failed: quota exceeded (usage_limit_exceeded))"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.revive(t, RetryWait(2)+time.Minute)
	if len(h.told) != 0 || len(h.escalated) != 0 {
		t.Fatalf("woken at the retries' wait: told %v, escalated %v", h.told, h.escalated)
	}
	h.revive(t, LimitUnsaid-RetryWait(2))
	if len(h.told) != 1 {
		t.Fatalf("not woken an hour after: %v", h.told)
	}

	// A reset said further off than any window holds no longer than
	// LimitHeldAtMost.
	h = newReviving(t)
	sid = h.task("far").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Limited: true, Resets: h.now.Add(30 * 24 * time.Hour), Reason: "limited"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.revive(t, LimitHeldAtMost-time.Hour)
	if len(h.told) != 0 {
		t.Fatalf("woken before the most a limit is held: %v", h.told)
	}
	h.revive(t, 2*time.Hour)
	if len(h.told) != 1 {
		t.Fatalf("held past the most a limit is held: %v %v", h.told, h.escalated)
	}

	h = newReviving(t)
	sid = h.task("another").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Limited: true, Resets: h.now.Add(48 * time.Hour), Reason: "limited"})
	h.report(t, "p1", Report{Session: sid, Kind: KindFailed, Reason: "the harness did not start"})
	if s, _, _ := h.records.Session(ctx, sid); s.TurnLimited || !s.TurnResets.IsZero() || !strings.Contains(s.TurnError, "its pod failed") {
		t.Fatalf("another failure kept the limit's mark: %v %v %q", s.TurnLimited, s.TurnResets, s.TurnError)
	}
}

// M8: a task's session on a Codex tier whose entry's pods may not run
// Codex (decision 9: auto not releasing the tier) is refused at its
// making with the reason, before any pod; one in bypass is made, under a
// deny rule too: the managed hook holds it from a file only its pod can
// read (slice B5), so that is the pod's to say. A hand-over or a move to
// such a tier is refused the same (AdmitsTier, slice C1).
func TestM8ACodexSessionsModeIsRefusedAtItsMaking(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions"}, ""},
		{map[string]string{"AGENT_EFFECTIVE_MODE": "auto", "AGENT_MODE_RELEASED": "work-codex"}, ""},
		{map[string]string{"AGENT_EFFECTIVE_MODE": "auto"}, "auto mode"},
		{map[string]string{"AGENT_EFFECTIVE_MODE": "bypassPermissions", "AGENT_DENIED_TOOLS": "WebFetch"}, ""},
		{map[string]string{}, ""}, // not said: left to the pod
	} {
		h := newHarness(t)
		ct := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
		env := append(asList(ct["env"]), map[string]any{"name": "AGENT_TIERS", "value": `{"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`})
		for k, v := range c.env {
			env = append(env, map[string]any{"name": k, "value": v})
		}
		ct["env"] = env
		p, err := h.runner.freeze(ctx, "agent-builder", Task{TierAsked: "work-codex", Model: "gpt-6.3-astra"})
		switch {
		case c.want == "" && (err != nil || p.HarnessName != "codex"):
			t.Errorf("%v: %+v %v", c.env, p, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%v: %v, want refused for %s", c.env, err, c.want)
		}
		// C1: a hand-over or a move to the tier is asked the same before
		// the session it would end has ended (records.Admitter); a tier of
		// the first harness is admitted whatever the mode.
		aerr := h.runner.AdmitsTier(ctx, "builder", "work-codex", seam.Codex)
		if (c.want == "") != (aerr == nil) || (aerr != nil && !strings.Contains(aerr.Error(), c.want)) {
			t.Errorf("%v: a hand-over to work-codex admitted: %v, want %q", c.env, aerr, c.want)
		}
		if err := h.runner.AdmitsTier(ctx, "builder", "work", seam.Claude); err != nil {
			t.Errorf("%v: a hand-over to the first harness's tier: %v", c.env, err)
		}
	}
}

// M8 (ADR 0148, slice C7): a routine with a ladder of its own (the
// dreamer's modelsFor) runs on that ladder's harness, named by its tier
// (AGENT_TIER_NAME), not by the entry's first tier; a restricted entry's
// session (the dreamer's: dontAsk, its tools not all) on a Codex tier is
// made, its hold the pod's to say.
func TestM8ARoutinesOwnLadderNamesItsSessionsHarness(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	ct := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
	ct["env"] = append(asList(ct["env"]),
		map[string]any{"name": "AGENT_TIERS", "value": `{"work":{"model":"claude-opus-5-5"},"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`},
		map[string]any{"name": "AGENT_TIER", "value": "work"}, map[string]any{"name": "AGENT_EFFECTIVE_MODE", "value": "dontAsk"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_TIDY", "value": "gpt-6.3-astra"}, map[string]any{"name": "AGENT_TIER_TIDY", "value": "work-codex"})
	for routine, want := range map[string]string{"tidy": "codex", "look": "claude", "": "claude"} {
		p, err := h.runner.freeze(ctx, "agent-builder", Task{Routine: routine})
		if err != nil || p.HarnessName != want {
			t.Errorf("routine %q: %+v %v, want on %s", routine, p, err, want)
		}
	}
}

// M8 (ADR 0148, decisions 8 and 9): a pod that says its session's bypass
// came by its entry's release of the session's tier has it on the
// session's record and in its pod's event, beside the flag; a release of
// another tier than the session's is no word of its; each pod's word
// replaces the one before's.
func TestM8TheReleaseOfTheTierIsOnRecord(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	if _, err := h.records.SessionEvent(ctx, sid, "profile", nil, func(x *records.Session) error {
		x.Profile.TierAsked, x.Profile.HarnessName = "work-codex", "codex"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "0.177.4",
		Flags: []string{"--dangerously-bypass-approvals-and-sandbox"}, ReleasedTier: "work-codex"})
	s, _, _ := h.records.Session(ctx, sid)
	if s.ReleasedTier != "work-codex" {
		t.Fatalf("the session's record: %+v", s)
	}
	var ev string
	for _, e := range h.mem.Events() {
		if e.Type == "lifecycle.session.pod" && e.Subject == sid {
			ev = string(e.Data)
		}
	}
	if !strings.Contains(ev, `"released_tier":"work-codex"`) || !strings.Contains(ev, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("the pod's event: %s", ev)
	}
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.pod("p2", sid)
	h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "0.177.4", ReleasedTier: "hard-codex"})
	if s, _, _ = h.records.Session(ctx, sid); s.ReleasedTier != "" {
		t.Fatalf("another tier's release was kept: %+v", s)
	}
	for _, e := range h.mem.Events() {
		ev = string(e.Data)
	}
	if strings.Contains(ev, "hard-codex") {
		t.Fatalf("the pod's event: %s", ev)
	}
}

// M8, C1 (ADR 0148, decisions 1 and 12; review S4): a session that takes a
// task over on another harness than the session before's (its tier changed
// harness since that one started) starts afresh on its own harness, in
// both directions, as a hand-over that names another tier does; on the
// same harness it starts, the first harness's own path as it was. (Until
// C1 the list's row "across" refused it.)
func TestM8ATakeOverOnAnotherHarnessStartsAfresh(t *testing.T) {
	ctx := context.Background()
	tierOf := map[string]string{"claude": "work", "codex": "work-codex"}
	for _, c := range []struct{ was, now string }{{"claude", "claude"}, {"codex", "codex"}, {"claude", "codex"}, {"codex", "claude"}} {
		t.Run(c.was+" to "+c.now, func(t *testing.T) {
			h := newHarness(t)
			ct := asList(kube.Dig(h.api.cronjobs["agent-builder"], "spec", "jobTemplate", "spec", "template", "spec", "containers"))[0].(map[string]any)
			setTier := func(tier string) {
				env := []any{}
				for _, e := range asList(ct["env"]) {
					if e.(map[string]any)["name"] != "AGENT_TIER" {
						env = append(env, e)
					}
				}
				ct["env"] = append(env, map[string]any{"name": "AGENT_TIER", "value": tier})
			}
			ct["env"] = append(asList(ct["env"]),
				map[string]any{"name": "AGENT_TIERS", "value": `{"work":{"model":"claude-opus-5-5","effort":"high"},"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}`})
			setTier(tierOf[c.was])
			task := h.task("a change")
			first, _, _ := h.records.Session(ctx, task.Sessions[0])
			if first.Profile.HarnessName != c.was {
				t.Fatalf("the first session's harness: %+v", first.Profile)
			}
			if _, err := h.records.SessionEvent(ctx, first.ID, "ended", nil, func(x *records.Session) error {
				x.Ended, x.EndReason, x.Tier = h.now, "handed over", records.TierHot
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// The entry's tier changed harness while the task was open.
			setTier(tierOf[c.now])
			next, err := h.runner.Begin(ctx, task.ID)
			after, _, _ := h.records.Task(ctx, task.ID)
			if err != nil || next.ID == first.ID || next.Profile.HarnessName != c.now || len(after.Sessions) != 2 {
				t.Fatalf("taken over from %s on %s: %+v %v", c.was, c.now, next.Profile, err)
			}
		})
	}
}
