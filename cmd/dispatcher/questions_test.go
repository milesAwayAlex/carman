package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// R2 (ADR new-dreamer-answers), through the real records: the dreamer's
// questions sent to the answering agent are a task the dispatcher makes,
// under no agent's grant (the dreamer has none: its own message to the
// agent by name is refused), with the budget and the deadline the message
// carries. Only a session of that task is the answering one. Its answer
// that counts resumes the dreamer's finished session even when the
// answering task has spent its budget, as the dreamer's own follow-up of
// the whole followUpBudget, charged to no open task; the same answer, not
// counted, is refused as any agent's answer is. The records say what
// became of the dreamer's work on it (on, then how it ended). Once its
// time has passed, the answering task still open is ended.
func TestR2TheAnsweringTaskIsTheDispatchersAndItsAnswerIsNotChargedToIt(t *testing.T) {
	ctx := context.Background()
	w := &sessionRunning{cfg: runner.Config{Agents: map[string]bool{"dreamer": true, "answerer": true}}}
	rec := &records.Service{Store: records.NewMemory()}
	rec.Starter = &fakeBegin{rec: rec}
	w.records.Store(rec)

	dt, err := rec.Create(ctx, message.Caller{Owner: true}, records.NewTask{Title: "consolidate", Done: "d", Agent: "dreamer"})
	if err != nil {
		t.Fatal(err)
	}
	dreamer := dt.Sessions[0]
	if _, err := rec.Finish(ctx, message.Caller{Agent: "dreamer", Pod: "p"}, dreamer, dt.ID, records.Done, records.Result{First: "tidied"}); err != nil {
		t.Fatal(err)
	}

	// The dreamer's own message to the agent by name: under its grant, which it has none of.
	own := message.Message{ID: "1209-2300-aaaaaa", From: message.SessionAddress(dreamer), Agent: "dreamer", To: "agent/answerer", Body: "do something"}
	if _, _, err := w.FromMessage(ctx, own, "answerer"); !errors.Is(err, message.ErrForbidden) {
		t.Fatalf("the dreamer's own message made a task: %v", err)
	}

	due := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	m := message.Message{ID: "1209-2300-bbbbbb", From: message.SessionAddress(dreamer), Agent: "dreamer", To: "agent/answerer",
		Answerer: "answerer", Budget: 1_000_000, Due: due, Body: "The consolidate routine has questions for you (to answer before the owner)\n\n..."}
	answering, task, err := w.FromMessage(ctx, m, "answerer")
	if err != nil {
		t.Fatal(err)
	}
	at, _, _ := rec.Task(ctx, task)
	if task != TaskOfMessage(m.ID) || at.Budget != 1_000_000 || !at.Deadline.Equal(due) || at.Agent != "answerer" {
		t.Fatalf("the answering task: %s, budget %d, deadline %v, agent %s", task, at.Budget, at.Deadline, at.Agent)
	}
	if mine, err := w.OfMessage(ctx, answering, m.ID); err != nil || !mine {
		t.Errorf("the answering session is not of the questions' task: %v %v", mine, err)
	}
	if mine, _ := w.OfMessage(ctx, dreamer, m.ID); mine {
		t.Error("the dreamer's session is taken for the answering one")
	}

	// The answering task spends all its budget before it answers.
	if err := rec.Observe(ctx, map[string]records.Seen{answering: {Agent: "answerer", Last: time.Now(), Prompt: 10, Weighted: 1_200_000}}); err != nil {
		t.Fatal(err)
	}
	answer := message.Message{ID: "1209-2310-cccccc", From: message.SessionAddress(answering), Agent: "answerer", To: message.SessionAddress(dreamer),
		Answers: m.ID, Body: "1. Settled: values.yaml:242."}
	if _, ok, err := w.FollowUp(ctx, dreamer, answer); ok || err == nil || !strings.Contains(err.Error(), "an answer does not resume") {
		t.Fatalf("an answer that does not count resumed the dreamer: %v %v", ok, err)
	}
	answer.ClosesQuestions = true
	to, ok, err := w.FollowUp(ctx, dreamer, answer)
	if err != nil || !ok || to != dreamer {
		t.Fatalf("the answer that counts did not resume the dreamer: %q %v %v", to, ok, err)
	}
	ss, _, _ := rec.Session(ctx, dreamer)
	if f := ss.FollowUp; f == nil || f.Charged != "" || f.Budget != 5_000_000 || f.By != answer.From {
		t.Fatalf("the dreamer's follow-up: %+v, want charged to nobody with the whole follow-up budget", f)
	}

	// What became of the dreamer's work on it: on, then cut; an
	// answer no follow-up took is none's.
	if outcome, _, found, err := w.AnswerFollowUp(ctx, dreamer, answer.ID, time.Now()); err != nil || !found || outcome != "" {
		t.Errorf("the follow-up on: %q %v %v", outcome, found, err)
	}
	if _, found, _ := rec.FollowUpOf(ctx, dreamer, "1209-2320-dddddd", time.Now().Add(-time.Hour)); found {
		t.Error("an answer no follow-up took was found taken")
	}
	if ended, err := rec.EndFollowUp(ctx, dreamer, records.FollowUpCut); err != nil || !ended {
		t.Fatalf("the follow-up did not end: %v %v", ended, err)
	}
	if outcome, _, found, err := w.AnswerFollowUp(ctx, dreamer, answer.ID, time.Now()); err != nil || !found || outcome != records.FollowUpCut {
		t.Errorf("the follow-up ended: %q %v %v", outcome, found, err)
	}

	// Its time passes with the task open: it is ended, done as answered.
	if err := w.EndQuestions(ctx, m.ID, true, "its time to answer passed; its answer was taken"); err != nil {
		t.Fatal(err)
	}
	if at, _, _ = rec.Task(ctx, task); at.State != records.Done || !strings.Contains(at.Result.First, "time to answer passed") {
		t.Errorf("the answering task: %s, %+v", at.State, at.Result)
	}
	if err := w.EndQuestions(ctx, m.ID, false, "again"); err != nil {
		t.Errorf("ending it again: %v", err)
	}
}
