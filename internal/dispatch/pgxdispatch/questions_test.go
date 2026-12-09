package pgxdispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// answeringLifecycle runs the dreamer's sessions as well as life's, and
// refuses to resume a finished task's session for an answer, as the
// records do (ADR 0101).
type answeringLifecycle struct{ *fakeLifecycle }

func (a answeringLifecycle) Runs(agent string) bool { return agent == "life" || agent == "dreamer" }

func (a answeringLifecycle) FollowUp(ctx context.Context, session string, m message.Message) (string, bool, error) {
	if m.Answers != "" && a.finished[session] {
		return "", false, errors.New("an answer does not resume its session")
	}
	return a.fakeLifecycle.FollowUp(ctx, session, m)
}

// TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst (ADR
// new-dreamer-answers): with no answerer the dreamer's questions go to the
// owner, as before. With one, the dreamer's message of questions for the
// owner goes to it by name instead, a task under the dreamer's grant, its
// body opened with what the answerer is to do; it is not the owner's. Not
// another kind of message, nor another agent's questions. Where the
// answerer may not take them (its writtenBy does not name the dreamer, the
// dreamer's grant has no room), they go to the owner, saying why. The
// answerer's answer resumes the dreamer's finished session, as a new
// message would; its answer to another of the dreamer's messages waits.
func TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	cl.agents["dreamer"] = message.AgentInfo{Name: "dreamer", Class: "dreamer", Deadline: time.Hour}
	lc := answeringLifecycle{&fakeLifecycle{ended: map[string]bool{}, finished: map[string]bool{}, timeout: time.Hour}}
	s.Lifecycle = lc
	room := true
	s.MayStart = func(_ context.Context, agent string) error {
		if agent == "dreamer" && room {
			return nil
		}
		return fmt.Errorf("%w: agent/%s has made 2 top-level tasks in the last 24 hours, as many as the installation lets it (addsItems: 2)", message.ErrForbidden, agent)
	}
	dr := pod("dreamer", "dreamer-pod")
	cl.set(dr.Pod, true)
	if err := s.Present(ctx, dr, message.Presence{Session: "sess-dream", Name: "consolidate", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	questions := "The consolidate routine has questions for you (session sess-dre)\n\n1. Which entry holds the grant?\n"
	ask := func() message.Message {
		t.Helper()
		res, err := s.SendWith(ctx, dr, "sess-dream", "owner", questions, "", message.SendOptions{Kind: message.KindQuestions})
		if err != nil || res.State == "refused" {
			t.Fatalf("the dreamer's questions: %+v %v", res, err)
		}
		return sentMessage(t, inst, res.ID)
	}

	// Unset: the owner, as before.
	if m := ask(); m.To != message.Owner || m.Answerer != "" || m.Body != questions {
		t.Fatalf("with no answerer: %+v", m)
	}

	s.Answerer = "life"
	s.Writers = map[string][]string{"life": {"dreamer"}}
	m := ask()
	if m.To != "agent/life" || m.Given != message.Owner || m.Answerer != "life" || m.Direct != "" {
		t.Fatalf("with an answerer: %+v", m)
	}
	if !strings.HasSuffix(m.Body, questions) || !strings.Contains(m.Body, "/routines/answer-questions.md") || !strings.Contains(m.Body, "dispatcher reply "+m.ID) ||
		!strings.Contains(m.Body, "never the owner's word") {
		t.Errorf("what the answerer is given: %q", m.Body)
	}
	if !message.StartsUnderGrant(m) || len(lc.made) != 1 || lc.made[0] != m.ID {
		t.Errorf("not a task under the dreamer's grant: made %v, %+v", lc.made, m)
	}
	routed := m

	// Another kind of message to the owner, and another agent's questions.
	if res, err := s.SendWith(ctx, dr, "sess-dream", "owner", "One question was left; here it is.", "", message.SendOptions{}); err != nil || res.To != message.Owner {
		t.Errorf("the dreamer's own message to the owner: %+v %v", res, err)
	}
	other := pod("trial", "trial-pod")
	start(t, s, cl, other, "sess-t", "t", message.Idle)
	if res, err := s.SendWith(ctx, other, "sess-t", "owner", questions, "", message.SendOptions{Kind: message.KindQuestions}); err != nil || res.To != message.Owner {
		t.Errorf("another agent's questions: %+v %v", res, err)
	}

	// No room in the dreamer's grant, and a writtenBy that does not name it.
	room = false
	if m := ask(); m.To != message.Owner || m.Answerer != "" || !strings.Contains(m.Direct, "addsItems: 2") || m.Body != questions {
		t.Errorf("past the dreamer's grant: %+v", m)
	}
	room = true
	s.Writers = map[string][]string{"life": {"desk"}}
	if m := ask(); m.To != message.Owner || !strings.Contains(m.Direct, "agents desk") {
		t.Errorf("an answerer whose writtenBy does not name the dreamer: %+v", m)
	}
	s.Writers = map[string][]string{"life": {"dreamer"}}

	// The dreamer's task finishes; the answer resumes its session.
	if err := s.Present(ctx, dr, message.Presence{Session: "sess-dream", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	cl.set(dr.Pod, false)
	lc.finished["sess-dream"] = true
	ans := pod("life", "life-pod")
	cl.set(ans.Pod, true)
	if err := s.Present(ctx, ans, message.Presence{Session: "sess-ans", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	// Its answer to another message of the dreamer's waits, as any agent's.
	plain, err := s.Send(ctx, dr, "sess-dream", "agent/life", "a question of my own", "")
	if err != nil || plain.State == "refused" {
		t.Fatalf("the dreamer's own message to the answerer: %+v %v", plain, err)
	}
	res, err := s.Send(ctx, ans, "sess-ans", "", "an answer to that", plain.ID)
	if err != nil || len(lc.resumed) != 0 || !strings.Contains(res.Detail, "not resumed") {
		t.Fatalf("an answer to another message resumed the dreamer: %+v %v, resumed %v", res, err, lc.resumed)
	}
	res, err = s.Send(ctx, ans, "sess-ans", "", "1. values.yaml:242 holds it.", routed.ID)
	if err != nil || res.State == "refused" || res.To != "session/sess-dream" {
		t.Fatalf("the answer: %+v %v", res, err)
	}
	if len(lc.resumed) != 1 || lc.resumed[0] != "sess-dream by session/sess-ans" {
		t.Fatalf("the answer did not resume the dreamer's session: %v (%q)", lc.resumed, res.Detail)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); err != nil {
		t.Errorf("the dreamer's session was not woken for the answer: %v", err)
	}
}
