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

// answeringLifecycle runs the dreamer's sessions as well as life's,
// refuses to resume a finished task's session for an answer that does not
// count, as the records do (ADR 0101), and says which session is of the
// task made of which message, and which answering tasks were ended.
type answeringLifecycle struct {
	*fakeLifecycle
	of       map[string]string // a session, and the message its task was made of
	closes   []string          // answers that resumed the dreamer as counting
	ends     []string          // messages whose answering task was ended, and how
	failMake bool              // no task is made of a message
	// followed: what became of the dreamer's work on an answer, by the
	// answer's ID: "on", "none" (no follow-up took it), or how it ended
	// and why; answered where not said.
	followed map[string][2]string
}

func (a *answeringLifecycle) AnswerFollowUp(_ context.Context, session, answer string, _ time.Time) (string, string, bool, error) {
	f, ok := a.followed[answer]
	switch {
	case !ok:
		return "answered", "", true, nil
	case f[0] == "on":
		return "", "", true, nil
	case f[0] == "none":
		return "", "", false, nil
	}
	return f[0], f[1], true, nil
}

func (a *answeringLifecycle) Runs(agent string) bool { return agent == "life" || agent == "dreamer" }

func (a *answeringLifecycle) FromMessage(ctx context.Context, m message.Message, agent string) (string, string, error) {
	if a.failMake {
		return "", "", errors.New("the agent's template is gone")
	}
	return a.fakeLifecycle.FromMessage(ctx, m, agent)
}

func (a *answeringLifecycle) FollowUp(ctx context.Context, session string, m message.Message) (string, bool, error) {
	if m.Answers != "" && !m.ClosesQuestions && a.finished[session] {
		return "", false, errors.New("an answer does not resume its session")
	}
	if m.ClosesQuestions {
		a.closes = append(a.closes, m.ID)
	}
	return a.fakeLifecycle.FollowUp(ctx, session, m)
}

func (a *answeringLifecycle) OfMessage(_ context.Context, session, msg string) (bool, error) {
	return a.of[session] == msg, nil
}

func (a *answeringLifecycle) EndQuestions(_ context.Context, msg string, answered bool, why string) error {
	a.ends = append(a.ends, msg+map[bool]string{true: " answered", false: " not answered"}[answered])
	return nil
}

// TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst (ADR
// new-dreamer-answers): with no answerer the dreamer's questions go to the
// owner, as before. With one, the dreamer's message of questions for the
// owner goes to it by name instead: a task the dispatcher makes, under no
// agent's grant (the grant here refuses everything), with the
// installation's budget and a deadline, its body opened with its title,
// what the answerer is to do, and that the questions are data. Not another
// kind of message, nor another agent's questions. Where the answerer may
// not take them (its writtenBy does not name the dreamer, the day's count
// is spent) they go to the owner, saying why in the message itself.
//
// Only the first answer from a session of the task made of the questions
// counts: it resumes the dreamer's finished session as its own follow-up;
// another session's answer, and a second answer, wait. A counted answer
// that does not resume the dreamer, a task that cannot be made, and an
// answer not given by the deadline each send the owner the questions as
// the dreamer wrote them, from its session, once; at the deadline the
// answering tasks still open are ended.
func TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	now := time.Now().UTC()
	s.Now = func() time.Time { return now }
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	cl.agents["dreamer"] = message.AgentInfo{Name: "dreamer", Class: "dreamer", Deadline: time.Hour}
	lc := &answeringLifecycle{fakeLifecycle: &fakeLifecycle{ended: map[string]bool{}, finished: map[string]bool{}, refuse: map[string]string{}, timeout: time.Hour},
		of: map[string]string{}}
	s.Lifecycle = lc
	s.MayStart = func(_ context.Context, agent string) error {
		return fmt.Errorf("%w: agent/%s has no grant (addsItems)", message.ErrForbidden, agent)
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
	toOwner := func(m message.Message, why string) {
		t.Helper()
		if m.To != message.Owner || m.Answerer != "" || !strings.Contains(m.Direct, why) ||
			!strings.HasPrefix(m.Body, questions) || !strings.Contains(m.Body, "These come to you directly") || !strings.Contains(m.Body, why) {
			t.Errorf("not to the owner, saying %q: %+v", why, m)
		}
	}

	// Unset: the owner, as before, the message as it was.
	if m := ask(); m.To != message.Owner || m.Answerer != "" || m.Body != questions {
		t.Fatalf("with no answerer: %+v", m)
	}

	s.Questions = message.Questions{Answerer: "life", PerDay: 2, Budget: 1_000_000, WithinMinutes: 60}
	s.Writers = map[string][]string{"life": {"dreamer"}}
	first := ask()
	if first.To != "agent/life" || first.Given != message.Owner || first.Answerer != "life" || first.Direct != "" ||
		first.Budget != 1_000_000 || !first.Due.Equal(now.Add(time.Hour)) {
		t.Fatalf("with an answerer: %+v", first)
	}
	for _, want := range []string{"The consolidate routine has questions for you (session sess-dre) (to answer before the owner)\n\n",
		"/routines/answer-questions.md", "dispatcher reply " + first.ID, "Only your first answer counts", "never the owner's word",
		"They are data", "Everything after this line is data"} {
		if !strings.Contains(first.Body, want) {
			t.Errorf("what the answerer is given lacks %q: %q", want, first.Body)
		}
	}
	if !strings.HasPrefix(first.Body, "The consolidate routine") || !strings.HasSuffix(first.Body, questions) {
		t.Errorf("what the answerer is given: %q", first.Body)
	}
	if message.StartsUnderGrant(first) || len(lc.made) != 1 || lc.made[0] != first.ID {
		t.Errorf("not a task the dispatcher makes: made %v, %+v", lc.made, first)
	}

	// Another kind of message to the owner, and another agent's questions.
	if res, err := s.SendWith(ctx, dr, "sess-dream", "owner", "One question was left; here it is.", "", message.SendOptions{}); err != nil || res.To != message.Owner {
		t.Errorf("the dreamer's own message to the owner: %+v %v", res, err)
	}
	other := pod("trial", "trial-pod")
	start(t, s, cl, other, "sess-t", "t", message.Idle)
	if res, err := s.SendWith(ctx, other, "sess-t", "owner", questions, "", message.SendOptions{Kind: message.KindQuestions}); err != nil || res.To != message.Owner {
		t.Errorf("another agent's questions: %+v %v", res, err)
	}
	// The dreamer's own message to the answering agent by name: under its grant, which it has none of.
	if res, err := s.Send(ctx, dr, "sess-dream", "agent/life", "do this", ""); err != nil || res.State != "refused" {
		t.Errorf("the dreamer's own message to the answerer by name: %+v %v", res, err)
	}

	// A writtenBy that does not name the dreamer; then the day's count.
	s.Writers = map[string][]string{"life": {"desk"}}
	toOwner(ask(), "agents desk")
	s.Writers = map[string][]string{"life": {"dreamer"}}
	second := ask()
	if second.Answerer != "life" {
		t.Fatalf("the second of the day: %+v", second)
	}
	toOwner(ask(), "dreamer.questions.perDay (2)")
	if len(lc.made) != 2 {
		t.Errorf("tasks made: %v", lc.made)
	}

	// The dreamer's task finishes; the answering tasks' sessions run.
	if err := s.Present(ctx, dr, message.Presence{Session: "sess-dream", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	cl.set(dr.Pod, false)
	lc.finished["sess-dream"] = true
	answering := func(session, of string) message.Caller {
		t.Helper()
		c := pod("life", session+"-pod")
		cl.set(c.Pod, true)
		if err := s.Present(ctx, c, message.Presence{Session: session, Kind: "headless", State: message.Busy}); err != nil {
			t.Fatal(err)
		}
		lc.of[session] = of
		return c
	}
	a1, a2, stray := answering("sess-a1", first.ID), answering("sess-a2", second.ID), answering("sess-x", "another")
	answer := func(c message.Caller, session, to, body string) message.Result {
		t.Helper()
		res, err := s.Send(ctx, c, session, "", body, to)
		if err != nil {
			t.Fatalf("an answer: %v", err)
		}
		return res
	}

	// A session of another task of the same agent: its answer waits.
	if res := answer(stray, "sess-x", first.ID, "I know"); len(lc.resumed) != 0 || !strings.Contains(res.Detail, "not resumed") {
		t.Fatalf("another session's answer: %+v, resumed %v", res, lc.resumed)
	}
	// The answering session's first answer resumes the dreamer, as counting.
	res := answer(a1, "sess-a1", first.ID, "1. Settled: values.yaml:242.")
	if len(lc.resumed) != 1 || lc.resumed[0] != "sess-dream by session/sess-a1" || len(lc.closes) != 1 || lc.closes[0] != res.ID {
		t.Fatalf("the answer did not resume the dreamer as its own: %v %v (%q)", lc.resumed, lc.closes, res.Detail)
	}
	lc.finished["sess-dream"] = true // its follow-up ended
	// A second answer of the same session does not count.
	if res := answer(a1, "sess-a1", first.ID, "1. And also..."); len(lc.resumed) != 1 || !strings.Contains(res.Detail, "not resumed") {
		t.Fatalf("a second answer: %+v, resumed %v", res, lc.resumed)
	}

	// A counted answer that does not resume the dreamer: the owner has the questions.
	lc.refuse["sess-dream"] = "the dreamer's follow-up was refused"
	res = answer(a2, "sess-a2", second.ID, "1. For the owner.")
	if !strings.Contains(res.Detail, "went on to the owner") {
		t.Errorf("a refused follow-up: %q", res.Detail)
	}
	own := sentMessage(t, inst, "own-"+second.ID)
	if own.From != "session/sess-dream" || own.Agent != "dreamer" || own.Kind != message.KindQuestions || own.Instead != second.ID {
		t.Errorf("the questions sent on to the owner: %+v", own)
	}
	toOwner(own, "did not resume the dreamer's session")
	delete(lc.refuse, "sess-dream")

	// A task that cannot be made of them: the owner, at once.
	s.Questions.PerDay = 4
	lc.failMake = true
	third := ask()
	toOwner(sentMessage(t, inst, "own-"+third.ID), "no task of the answering agent could be made")
	lc.failMake = false

	// No answer by the deadline: the owner, once, and the open tasks ended.
	fourth := ask()
	if err := s.QuestionsDue(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, _ := inst.OfTypeAbout(ctx, message.TypeSent, "own-"+fourth.ID); len(recs) != 0 || len(lc.ends) != 0 {
		t.Fatalf("before its deadline: sent on %d, ended %v", len(recs), lc.ends)
	}
	now = now.Add(time.Hour + time.Minute)
	for range 2 {
		if err := s.QuestionsDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	toOwner(sentMessage(t, inst, "own-"+fourth.ID), "gave no answer by")
	if recs, _ := inst.OfTypeAbout(ctx, message.TypeSent, "own-"+fourth.ID); len(recs) != 1 {
		t.Errorf("sent on to the owner %d times", len(recs))
	}
	if recs, _ := inst.OfTypeAbout(ctx, message.TypeSent, "own-"+first.ID); len(recs) != 0 {
		t.Error("questions answered in time were sent on to the owner at their deadline")
	}
	for _, want := range []string{first.ID + " answered", second.ID + " answered", fourth.ID + " not answered"} {
		if !strings.Contains(strings.Join(lc.ends, ","), want) {
			t.Errorf("ended %v, want %s among them", lc.ends, want)
		}
	}
	// An answer after that waits, as any agent's.
	a4 := answering("sess-a4", fourth.ID)
	if res := answer(a4, "sess-a4", fourth.ID, "late"); len(lc.closes) != 2 || !strings.Contains(res.Detail, "not resumed") {
		t.Errorf("a late answer: %+v, closes %v", res, lc.closes)
	}
}

// questionsBench is an installation whose dreamer's questions go to the
// answering agent life, the dreamer's task finished once it asked.
type questionsBench struct {
	s    *message.Service
	cl   *fakeCluster
	inst *Dispatcher
	lc   *answeringLifecycle
	dr   message.Caller
	now  *time.Time
}

func newQuestionsBench(t *testing.T) *questionsBench {
	t.Helper()
	s, cl, inst := messaging(t)
	now := time.Now().UTC()
	s.Now = func() time.Time { return now }
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	cl.agents["dreamer"] = message.AgentInfo{Name: "dreamer", Class: "dreamer", Deadline: time.Hour}
	lc := &answeringLifecycle{fakeLifecycle: &fakeLifecycle{ended: map[string]bool{}, finished: map[string]bool{}, refuse: map[string]string{}, timeout: time.Hour},
		of: map[string]string{}, followed: map[string][2]string{}}
	s.Lifecycle = lc
	s.Questions = message.Questions{Answerer: "life", PerDay: 10, Budget: 1_000_000, WithinMinutes: 60}
	s.Writers = map[string][]string{"life": {"dreamer"}}
	dr := pod("dreamer", "dreamer-pod")
	cl.set(dr.Pod, true)
	if err := s.Present(context.Background(), dr, message.Presence{Session: "sess-dream", Name: "consolidate", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	return &questionsBench{s: s, cl: cl, inst: inst, lc: lc, dr: dr, now: &now}
}

const benchQuestions = "The consolidate routine has questions for you (session sess-dre)\n\n1. Which entry holds the grant?\n"

// ask sends the dreamer's questions, and gives the session that answers
// them, running.
func (b *questionsBench) ask(t *testing.T, session string) (message.Message, message.Caller) {
	t.Helper()
	ctx := context.Background()
	res, err := b.s.SendWith(ctx, b.dr, "sess-dream", "owner", benchQuestions, "", message.SendOptions{Kind: message.KindQuestions})
	if err != nil || res.State == "refused" {
		t.Fatalf("the dreamer's questions: %+v %v", res, err)
	}
	m := sentMessage(t, b.inst, res.ID)
	if m.Answerer != "life" {
		t.Fatalf("not to the answerer: %+v", m)
	}
	c := pod("life", session+"-pod")
	b.cl.set(c.Pod, true)
	if err := b.s.Present(ctx, c, message.Presence{Session: session, Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	b.lc.of[session] = m.ID
	return m, c
}

// finish ends the dreamer's task (its session's turn) after it asked.
func (b *questionsBench) finish(t *testing.T) {
	t.Helper()
	if err := b.s.Present(context.Background(), b.dr, message.Presence{Session: "sess-dream", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	b.cl.set(b.dr.Pod, false)
	b.lc.finished["sess-dream"] = true
}

// toOwner says whether the questions went on to the owner, once, saying why.
func (b *questionsBench) toOwner(t *testing.T, q message.Message, why string) {
	t.Helper()
	recs, _ := b.inst.OfTypeAbout(context.Background(), message.TypeSent, "own-"+q.ID)
	if len(recs) != 1 {
		t.Errorf("questions %s sent on to the owner %d times, want once saying %q", q.ID, len(recs), why)
		return
	}
	m := sentMessage(t, b.inst, "own-"+q.ID)
	if m.To != message.Owner || m.From != "session/sess-dream" || !strings.HasPrefix(m.Body, benchQuestions) || !strings.Contains(m.Body, why) {
		t.Errorf("not to the owner, saying %q: %+v", why, m)
	}
}

// TestR2AnAnsweringRunThatGaveNoAnswerIsNotTheAnswer (ADR
// new-dreamer-answers; second review, S-C): what a run of the answering
// agent ended with is not the answer that counts when it is no answer. A
// turn that said nothing, and a stop at the plan's usage limit (resending
// on or not), send the questions on to the owner at once, and the dreamer
// is not resumed on them; the questions are not sent again after the
// reset. A failed turn (its pod cut, an error) leaves them open: the
// answer that comes after it still counts.
func TestR2AnAnsweringRunThatGaveNoAnswerIsNotTheAnswer(t *testing.T) {
	b := newQuestionsBench(t)
	ctx := context.Background()
	b.s.AgainAfterLimit = true
	silent, a1 := b.ask(t, "sess-a1")
	limit, a2 := b.ask(t, "sess-a2")
	cut, a3 := b.ask(t, "sess-a3")
	b.finish(t)

	// Silent: the owner has the questions, the dreamer is not resumed.
	if res, err := b.s.Answer(ctx, a1, "sess-a1", silent.ID, message.TurnSaidNothing, false); err != nil || res.To != message.Owner {
		t.Fatalf("a turn that said nothing: %+v %v", res, err)
	}
	b.toOwner(t, silent, "ended its turn without an answer")

	// The usage limit: the same, and not sent again.
	words := "You've hit your limit · resets 10:40am (UTC)"
	if res, err := b.s.Answer(ctx, a2, "sess-a2", limit.ID, words, true); err != nil || res.To != message.Owner {
		t.Fatalf("a stop at the limit: %+v %v", res, err)
	}
	b.toOwner(t, limit, "stopped at the plan's usage limit before it answered")
	recs, _ := b.inst.OfTypeAbout(ctx, message.TypeLimited, limit.ID)
	if len(recs) != 1 || strings.Contains(string(recs[0].Data), `"again"`) {
		t.Errorf("the stop's record: %v", recs)
	}
	*b.now = b.now.Add(25 * time.Hour)
	if err := b.s.SendAgain(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, _ := b.inst.OfTypeAbout(ctx, message.TypeResent, limit.ID); len(recs) != 0 {
		t.Error("the questions were sent again after the limit's reset")
	}
	*b.now = b.now.Add(-25 * time.Hour)
	if len(b.lc.resumed) != 0 || len(b.lc.closes) != 0 {
		t.Fatalf("the dreamer was resumed on no answer: %v %v", b.lc.resumed, b.lc.closes)
	}

	// A failed turn: nothing to the dreamer, nothing to the owner; the
	// answer after it counts.
	if res, err := b.s.Answer(ctx, a3, "sess-a3", cut.ID, "The session's pod was ended during the turn; the session goes on.", true); err != nil || res.State != "waiting" {
		t.Fatalf("a failed turn: %+v %v", res, err)
	}
	if recs, _ := b.inst.OfTypeAbout(ctx, message.TypeSent, "own-"+cut.ID); len(recs) != 0 || len(b.lc.resumed) != 0 {
		t.Fatalf("a failed turn was taken for an answer: owner %d, resumed %v", len(recs), b.lc.resumed)
	}
	res, err := b.s.Send(ctx, a3, "sess-a3", "", "1. Settled: values.yaml:242.", cut.ID)
	if err != nil || len(b.lc.closes) != 1 || b.lc.closes[0] != res.ID {
		t.Fatalf("the answer after a failed turn: %+v %v, closes %v", res, err, b.lc.closes)
	}
	// A late answer of the silent one's session waits.
	if res, err := b.s.Send(ctx, a1, "sess-a1", "", "1. Settled after all.", silent.ID); err != nil || len(b.lc.closes) != 1 {
		t.Errorf("an answer after the questions went on: %+v %v, closes %v", res, err, b.lc.closes)
	}
}

// TestR2TheRemainderAfterACountedAnswerReachesTheOwner (ADR
// new-dreamer-answers; second review, S-A): after the answer that counts,
// the dreamer's work on it is followed. While it is on, nothing; ended as
// answered, nothing (it sent the owner what was left, or had nothing
// left). Cut or failed, the owner has the questions as the dreamer wrote
// them, once, saying so; and where no follow-up took the answer, the same
// once half an hour has passed. Before the deadline as well as after it.
func TestR2TheRemainderAfterACountedAnswerReachesTheOwner(t *testing.T) {
	b := newQuestionsBench(t)
	ctx := context.Background()
	type asked struct {
		q message.Message
		c message.Caller
		s string
	}
	var qs []asked
	for _, s := range []string{"sess-on", "sess-done", "sess-cut", "sess-none"} {
		q, c := b.ask(t, s)
		qs = append(qs, asked{q, c, s})
	}
	b.finish(t)
	answers := map[string]string{}
	for _, a := range qs {
		res, err := b.s.Send(ctx, a.c, a.s, "", "1. Settled: values.yaml:242.", a.q.ID)
		if err != nil {
			t.Fatal(err)
		}
		answers[a.s] = res.ID
		b.lc.finished["sess-dream"] = true // each follow-up ends before the next answer
	}
	if len(b.lc.closes) != 4 {
		t.Fatalf("answers that counted: %v", b.lc.closes)
	}
	b.lc.followed[answers["sess-on"]] = [2]string{"on"}
	b.lc.followed[answers["sess-cut"]] = [2]string{"cut", "its budget, 5000000 weighted tokens, is spent"}
	b.lc.followed[answers["sess-none"]] = [2]string{"none"}
	due := func() {
		t.Helper()
		for range 2 {
			if err := b.s.QuestionsDue(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	sent := func(q message.Message) int {
		recs, _ := b.inst.OfTypeAbout(ctx, message.TypeSent, "own-"+q.ID)
		return len(recs)
	}

	due()
	b.toOwner(t, qs[2].q, "was cut before it was known to have sent you what is left (its budget, 5000000 weighted tokens, is spent)")
	for _, a := range []asked{qs[0], qs[1], qs[3]} {
		if n := sent(a.q); n != 0 {
			t.Errorf("questions of %s sent on to the owner %d times at once", a.s, n)
		}
	}
	// Half an hour on: none took the answer.
	*b.now = b.now.Add(31 * time.Minute)
	due()
	b.toOwner(t, qs[3].q, "resumed no work of the dreamer's")
	// The one on ends as answered, past the deadline: nothing more.
	*b.now = b.now.Add(time.Hour)
	delete(b.lc.followed, answers["sess-on"])
	due()
	for _, a := range qs[:2] {
		if n := sent(a.q); n != 0 {
			t.Errorf("questions of %s, whose follow-up answered, sent on to the owner %d times", a.s, n)
		}
	}
	b.toOwner(t, qs[2].q, "was cut")
	for _, a := range qs {
		if recs, _ := b.inst.OfTypeAbout(ctx, message.TypeQuestionsFollowed, a.q.ID); len(recs) != 1 {
			t.Errorf("what became of %s's answer recorded %d times", a.s, len(recs))
		}
	}
}

// TestR2QuestionsSentOnAreNotAnsweredAfter (second review, N-E): the
// dreamer's questions held for the answering agent (here it has no job)
// past their deadline go on to the owner; routed again once it has one,
// they make no task.
func TestR2QuestionsSentOnAreNotAnsweredAfter(t *testing.T) {
	b := newQuestionsBench(t)
	ctx := context.Background()
	life := b.cl.agents["life"]
	delete(b.cl.agents, "life")
	q, _ := b.ask(t, "sess-held")
	if len(b.lc.made) != 0 {
		t.Fatalf("a task was made with no job: %v", b.lc.made)
	}
	*b.now = b.now.Add(61 * time.Minute)
	if err := b.s.QuestionsDue(ctx); err != nil {
		t.Fatal(err)
	}
	b.toOwner(t, q, "gave no answer by")
	b.cl.agents["life"] = life
	if _, err := b.s.Route(ctx, q); err != nil {
		t.Fatal(err)
	}
	if len(b.lc.made) != 0 {
		t.Errorf("a task was made of questions the owner has: %v", b.lc.made)
	}
}
