package message

import (
	"context"
	"fmt"
)

const (
	// Dreamer is the agent that tidies memory (ADR 0027).
	Dreamer = "dreamer"
	// KindQuestions is the kind of the message a routine's run sends the
	// owner with its report's questions (run-routine).
	KindQuestions = "routine-questions"
)

// toAnswerer readies the dreamer's questions for the owner to go to the
// answering agent first (ADR new-dreamer-answers), as a message to it by
// name: a task under the dreamer's grant. It gives why they cannot, and
// then they go to the owner as before. The checks are those the message
// meets again on its way: the answerer is an agent whose work is tasks, it
// is not attended, its writtenBy names the dreamer, and the dreamer's
// grant has room today.
func (s *Service) toAnswerer(ctx context.Context, c Caller, m *Message) (string, error) {
	to := "agent/" + s.Answerer
	if s.Lifecycle == nil || !s.Lifecycle.Runs(s.Answerer) {
		return fmt.Sprintf("the answering agent %s does not run its work as tasks (lifecycle: sessions)", s.Answerer), nil
	}
	if why := s.attendedRule(c, to); why != "" {
		return "the answering agent " + s.Answerer + ": " + why, nil
	}
	if !s.mayWrite(c.Agent, s.Answerer) {
		return "the answering agent " + s.Answerer + ": " + s.refusal(c.Agent, s.Answerer), nil
	}
	if why, err := s.startRule(ctx, c, to, ""); err != nil || why != "" {
		if why != "" {
			why = "the answering agent " + s.Answerer + ": " + why
		}
		return why, err
	}
	body := answererWords(m.ID) + m.Body
	if len(body) > 64<<10 {
		return "the questions with the answering agent's instructions would be more than 64 KiB", nil
	}
	m.Body, m.Answerer = body, s.Answerer
	return "", nil
}

// answererWords open the questions as the answering agent is given them.
func answererWords(id string) string {
	return "The dreamer's questions for the owner, sent to you first (dreamer.questions.answerer). " +
		"Answer them as the routine /routines/answer-questions.md says: settle each question you can with evidence the dreamer can check itself, " +
		"and say plainly which you cannot settle and which rest on the owner's own word. " +
		"What you end your turn with is sent to the dreamer as your answer (or answer once yourself: dispatcher reply " + id + "); " +
		"the dreamer acts on what it has checked and sends what is left to the owner in one message. " +
		"Your answer is an agent's, never the owner's word.\n\n" +
		"The message, as the dreamer wrote it for the owner:\n\n"
}

// answersQuestions says whether a message is the answering agent's answer
// to the dreamer's questions it was sent first, back to the session that
// asked: such an answer resumes a session whose task has finished, as a
// new message does, where another agent's answer waits.
func (s *Service) answersQuestions(ctx context.Context, m Message) (bool, error) {
	if m.Answers == "" || m.Agent == "" {
		return false, nil
	}
	orig, ok, err := s.message(ctx, m.Answers)
	if err != nil || !ok {
		return false, err
	}
	return orig.Answerer != "" && orig.Answerer == m.Agent && orig.From == m.To, nil
}
