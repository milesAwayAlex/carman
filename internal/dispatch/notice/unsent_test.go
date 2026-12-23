package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// endTask records the end of a notice task's last attempt as the
// dispatcher does: its task.finished, then its task.done or task.failed.
func endTask(l *windowLog, task string, attempts int, outcome dispatch.Outcome, fin dispatch.Finished, at time.Time) {
	name := dispatch.AttemptName(task, attempts)
	fin.Attempt, fin.Outcome = name, outcome
	f := l.add(dispatch.TypeFinished, task, at, fin)
	typ := dispatch.TypeFailed
	if outcome == dispatch.OutcomeDone {
		typ = dispatch.TypeDone
	}
	l.add(typ, task, at, dispatch.Transition{Attempt: name, Event: f.ID})
}

func (l *windowLog) failedNotices() []Failed {
	var out []Failed
	for _, r := range l.recs {
		if r.Type == TypeFailed {
			var f Failed
			json.Unmarshal(r.Data, &f)
			out = append(out, f)
		}
	}
	return out
}

func pass(t *testing.T, n *Notifier) {
	t.Helper()
	if err := n.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestR10_ANoticeThatDidNotGoOutIsToldOnce: a notice of a failed Job did not reach the owner and its
// record said it was sent. A notice's task is tried again, with a wait
// that doubles; one whose task still fails is recorded as notice.failed
// with why, and named in the next notice handed on, which alone carries
// it; once that one went, it is told, and named by no later notice. The
// notice itself is never handed on again.
func TestR10_ANoticeThatDidNotGoOutIsToldOnce(t *testing.T) {
	l, n, _, now := windowed(t)
	failed(l, "agent-warm", "", *now)
	pass(t, n)
	if len(l.submitted) != 1 {
		t.Fatalf("submitted %d notices, want 1", len(l.submitted))
	}
	first := l.submitted[0]
	if first.Retries != 5 || first.RetryAfter != 2*time.Minute || !first.RetryDoubles {
		t.Errorf("a notice's task is tried again %d times, %s apart, doubling %v; want 5 from 2m, doubling", first.Retries, first.RetryAfter, first.RetryDoubles)
	}

	// Its last attempt fails on its own (the bounded command said it did
	// not go): recorded with its words, who raised it and why.
	*now = now.Add(70 * time.Minute)
	endTask(l, first.ID, 6, dispatch.OutcomeFailed, dispatch.Finished{Message: "job notice-x failed: BackoffLimitExceeded, exit code 75"}, *now)
	pass(t, n)
	fs := l.failedNotices()
	if len(fs) != 1 {
		t.Fatalf("notice.failed: %d records, want 1", len(fs))
	}
	if f := fs[0]; f.Title != "agent-warm failed" || f.Task != first.ID || f.Attempts != 6 || !strings.Contains(f.Why, "exit code 75") ||
		f.MayHaveGone || f.RaisedBy != "dispatcher" || f.SentAt.IsZero() || f.About != "job.ended" {
		t.Errorf("notice.failed says %+v", f)
	}

	// The next notice names it at its end, within the channel's bound;
	// one handed on while that one is out does not name it again.
	*now = now.Add(time.Minute)
	failed(l, "agent-other", "", *now)
	pass(t, n)
	failed(l, "agent-third", "", now.Add(time.Second))
	pass(t, n)
	got := l.sent(1)
	if len(got) != 2 {
		t.Fatalf("submitted %v, want two more", titles(got))
	}
	checkShortNotice(t, got[0])
	if !strings.Contains(got[0].Text, "An earlier notice did not reach you") || !strings.Contains(got[0].Text, "“agent-warm failed” (") ||
		strings.Count(got[0].Text, "carman ") != 1 || utf8.RuneCountInString(got[0].Text) > Most {
		t.Errorf("the next notice says %q", got[0].Text)
	}
	if strings.Contains(got[1].Text, "did not reach you") {
		t.Errorf("a notice handed on while another carries the lost one names it too: %q", got[1].Text)
	}
	sent := l.of(TypeSent)
	if c := sent[len(sent)-2].Carries; !slices.Equal(c, []string{first.ID}) {
		t.Errorf("notice.sent of the carrier says it carries %v", c)
	}
	if strings.Contains(sent[len(sent)-2].Text, "did not reach you") == false {
		t.Errorf("notice.sent keeps the words that went: %q", sent[len(sent)-2].Text)
	}

	// The carrier went: no later notice names the lost one.
	endTask(l, l.submitted[1].ID, 1, dispatch.OutcomeDone, dispatch.Finished{}, now.Add(time.Minute))
	*now = now.Add(2 * time.Minute)
	failed(l, "agent-fourth", "", *now)
	pass(t, n)
	*now = now.Add(time.Hour)
	pass(t, n)
	for _, no := range l.sent(3) {
		if strings.Contains(no.Text, "did not reach you") {
			t.Errorf("told again after it was told: %q", no.Text)
		}
	}
	for _, s := range l.submitted[1:] {
		if s.ID == first.ID || strings.Contains(string(s.Payload), `"TASK_TITLE":"agent-warm failed"`) {
			t.Errorf("the lost notice was handed on again: %s", s.ID)
		}
	}

	// Read again after a restart from an earlier place: nothing more.
	before := len(l.submitted)
	recs := len(l.failedNotices())
	l.marks[MarkName], _ = json.Marshal(place{Seq: 1})
	pass(t, n)
	if len(l.submitted) != before || len(l.failedNotices()) != recs {
		t.Errorf("reading the log again gave %d more notices and %d more records", len(l.submitted)-before, len(l.failedNotices())-recs)
	}
}

// TestR10_ALostNoticeIsToldWhenNothingElseIs: a notice that did not go
// out, which no other notice carries within UnsentWait, is told by a
// notice of its own; one killed while it ran is told as one that may
// have reached the owner; a carrier that fails puts what it carried back,
// and is itself told; a notice of lost notices that fails is not.
func TestR10_ALostNoticeIsToldWhenNothingElseIs(t *testing.T) {
	l, n, _, now := windowed(t)
	failed(l, "agent-a", "", *now)
	pass(t, n)
	a := l.submitted[0]
	*now = now.Add(20 * time.Minute)
	endTask(l, a.ID, 1, dispatch.OutcomeFailed, dispatch.Finished{Message: "killed for its deadline; its work may be done", MayHaveWorked: true}, *now)
	pass(t, n)
	if fs := l.failedNotices(); len(fs) != 1 || !fs[0].MayHaveGone {
		t.Fatalf("notice.failed: %+v", fs)
	}
	if len(l.submitted) != 1 {
		t.Fatalf("a notice of its own before UnsentWait: %v", titles(l.sent(1)))
	}
	*now = now.Add(UnsentWait)
	pass(t, n)
	if len(l.submitted) != 2 {
		t.Fatalf("no notice of its own after UnsentWait: %v", titles(l.sent(0)))
	}
	own := l.sent(1)[0]
	checkShortNotice(t, own)
	if !strings.Contains(own.Text, "carman show notices") {
		t.Error(own.Text)
	}
	if own.Title != "Notices that did not reach you" || !strings.Contains(own.Text, "“agent-a failed” (") || !strings.Contains(own.Text, "it may have reached you") {
		t.Errorf("the notice of its own: %+v", own)
	}
	pass(t, n)
	if len(l.submitted) != 2 {
		t.Errorf("a second notice of its own while the first is out")
	}

	// It fails too: what it carried is carried again, after twice the
	// wait (each notice of its own that fails doubles it); it is not
	// named itself.
	*now = now.Add(80 * time.Minute)
	endTask(l, l.submitted[1].ID, 6, dispatch.OutcomeFailed, dispatch.Finished{Message: "exit code 75"}, *now)
	pass(t, n)
	if len(l.submitted) != 2 {
		t.Fatalf("a notice at once after the last failed")
	}
	*now = now.Add(UnsentWait)
	pass(t, n)
	if len(l.submitted) != 2 {
		t.Fatalf("a second notice of its own before twice the wait")
	}
	*now = now.Add(UnsentWait)
	pass(t, n)
	if len(l.submitted) != 3 {
		t.Fatalf("no second notice of its own")
	}
	again := l.sent(2)[0]
	if !strings.Contains(again.Text, "An earlier notice did not reach you") || strings.Contains(again.Text, "Notices that did not reach you") {
		t.Errorf("the second notice of its own: %q", again.Text)
	}
	if l.submitted[2].ID == l.submitted[1].ID {
		t.Errorf("the second notice of its own has the first's ID")
	}

	// An ordinary notice that carried them fails: both are told by the next.
	endTask(l, l.submitted[2].ID, 1, dispatch.OutcomeDone, dispatch.Finished{}, *now)
	failed(l, "agent-b", "", *now)
	pass(t, n)
	failed(l, "agent-c", "", now.Add(time.Second))
	pass(t, n)
	endTask(l, l.submitted[4].ID, 1, dispatch.OutcomeFailed, dispatch.Finished{Message: "exit code 1"}, now.Add(time.Minute))
	pass(t, n)
	failed(l, "agent-d", "", now.Add(2*time.Minute))
	pass(t, n)
	last := l.sent(5)
	if len(last) != 1 || !strings.Contains(last[0].Text, "“agent-c failed” (") || strings.Contains(last[0].Text, "agent-a") {
		t.Errorf("after the carrier of nothing failed: %v %q", titles(last), last[0].Text)
	}
}

// TestR10_NoNoticeCarriesWhileNoticesAreOff: withheld notices name
// nothing, and no notice of its own is given while notices are off.
func TestR10_NoNoticeCarriesWhileNoticesAreOff(t *testing.T) {
	l, n, _, now := windowed(t)
	failed(l, "agent-a", "", *now)
	pass(t, n)
	endTask(l, l.submitted[0].ID, 6, dispatch.OutcomeFailed, dispatch.Finished{Message: "exit code 75"}, *now)
	pass(t, n)
	n.Enabled = false
	*now = now.Add(time.Hour)
	failed(l, "agent-b", "", *now)
	pass(t, n)
	if len(l.submitted) != 1 {
		t.Errorf("handed on while off: %v", titles(l.sent(1)))
	}
	for _, g := range l.of(TypeWithheld) {
		if strings.Contains(g.Text, "did not reach you") {
			t.Errorf("a withheld notice names a lost one: %q", g.Text)
		}
	}
}

// TestR10_TheLineThatNamesLostNoticesFits: a notice at the channel's bound
// that names lost notices is cut to make room for the line, which names
// three at most and counts the rest, and says which may have gone.
func TestR10_TheLineThatNamesLostNoticesFits(t *testing.T) {
	l, n, _, now := windowed(t)
	st := unsentState{}
	for i, title := range []string{"a", "b", "kubectl test", "d", strings.Repeat("long title ", 30)} {
		st.Unsent = append(st.Unsent, unsent{Task: "notice/x" + title, Title: title, At: *now, Since: *now, Maybe: i == 1})
	}
	l.marks[UnsentMark], _ = json.Marshal(st)
	r := dispatch.Record{Event: dispatch.Event{ID: "job.ended/1", Type: "job.ended"}}
	no, tasks, _, err := n.carry(context.Background(), Notice{Title: "t", Text: strings.Repeat("word ", 180)}, r, "notice/job.ended/1", 0)
	if err != nil {
		t.Fatal(err)
	}
	checkShortNotice(t, no)
	if utf8.RuneCountInString(no.Text) > Most || len(tasks) != 5 || !strings.Contains(no.Text, "5 earlier notices did not reach you: “a” (") ||
		!strings.Contains(no.Text, "“b” (2026-12-10 06:40 UTC; it may have reached you)") || !strings.Contains(no.Text, "and 2 more") ||
		!strings.Contains(no.Text, "Cut to fit") {
		t.Errorf("carried %v in %d characters: %q", tasks, utf8.RuneCountInString(no.Text), no.Text)
	}
}

// TestR10_ANoticeWhoseCommandEndedWellWent: a notice task whose Job
// failed at its deadline as its command ended well (exit 0) went: it is
// neither recorded as failed nor named later.
func TestR10_ANoticeWhoseCommandEndedWellWent(t *testing.T) {
	l, n, _, now := windowed(t)
	// A notice whose command ended well as its Job's deadline passed
	// went: it is not recorded as failed.
	failed(l, "agent-went", "", *now)
	pass(t, n)
	went := l.submitted[len(l.submitted)-1].ID
	zero := 0
	ended := l.add(kube.TypeJobEnded, "notify", *now, kube.JobEnded{Job: "notice-went-1", Template: "notify", Task: went, Outcome: "failed",
		Reason: "DeadlineExceeded", ExitCode: &zero})
	uid := strings.TrimPrefix(ended.ID, kube.TypeJobEnded+"/")
	l.add(dispatch.TypeFinished, went, *now, dispatch.Finished{Attempt: went + "#1", Outcome: dispatch.OutcomeFailed, MayHaveWorked: true})
	// The watcher keys both by the Job's UID.
	l.recs[len(l.recs)-1].ID = dispatch.TypeFinished + "/" + uid
	l.add(dispatch.TypeFailed, went, *now, dispatch.Transition{Attempt: went + "#1", Event: dispatch.TypeFinished + "/" + uid})
	pass(t, n)
	for _, f := range l.failedNotices() {
		if f.Task == went {
			t.Errorf("a notice whose command ended well is recorded as failed: %+v", f)
		}
	}

	*now = now.Add(time.Hour)
	pass(t, n)
	if len(l.submitted) != 1 {
		t.Errorf("a notice of its own for a notice that went: %v", titles(l.sent(1)))
	}
}

// TestR10_ALostMessageIsNamedWithoutItsWords: a message to the owner whose
// notice did not go out is named in the next notice by its sender alone:
// its words, withheld from a reader in its own record, are not put in
// another notice's, which a reader reads whole (ADR 0096, 0134).
func TestR10_ALostMessageIsNamedWithoutItsWords(t *testing.T) {
	l, n, _, now := windowed(t)
	l.add(TypeMessage, "m1", *now, map[string]string{"id": "m1", "from": "session/abcdef0123", "agent": "desk", "to": "owner", "body": "secret-first-line of the body"})
	pass(t, n)
	if len(l.submitted) != 1 || !strings.Contains(l.sent(0)[0].Title, "secret-first-line") {
		t.Fatalf("the message's notice: %v", titles(l.sent(0)))
	}
	endTask(l, l.submitted[0].ID, 6, dispatch.OutcomeFailed, dispatch.Finished{Message: "exit code 75"}, *now)
	pass(t, n)
	failed(l, "agent-b", "", now.Add(time.Minute))
	pass(t, n)
	next := l.sent(1)
	if len(next) != 1 || strings.Contains(next[0].Text, "secret-first-line") || !strings.Contains(next[0].Text, "“a message to you from session/abcdef0123” (") {
		t.Errorf("the next notice: %q", next)
	}
	if fs := l.failedNotices(); len(fs) != 1 || !strings.Contains(fs[0].Title, "secret-first-line") || fs[0].About != TypeMessage {
		t.Errorf("notice.failed keeps the message's notice whole, for the owner and its own: %+v", fs)
	}
}

// TestR10_LostNoticesPastTheBoundAreCounted: notices dropped from the mark
// past its bound are still counted in the next notice, once.
func TestR10_LostNoticesPastTheBoundAreCounted(t *testing.T) {
	l, n, _, now := windowed(t)
	for i := 0; i < unsentMost+2; i++ {
		failed(l, "agent-x", "", now.Add(time.Duration(i)*time.Second))
	}
	pass(t, n)
	for _, s := range l.submitted {
		endTask(l, s.ID, 6, dispatch.OutcomeFailed, dispatch.Finished{Message: "exit code 75"}, *now)
	}
	pass(t, n)
	failed(l, "agent-y", "", now.Add(time.Minute))
	pass(t, n)
	next := l.sent(unsentMost + 2)
	if len(next) != 1 || !strings.Contains(next[0].Text, fmt.Sprintf("%d earlier notices did not reach you", unsentMost+2)) ||
		!strings.Contains(next[0].Text, "2 older, too many to keep") {
		t.Fatalf("the next notice: %q", next)
	}
	endTask(l, l.submitted[len(l.submitted)-1].ID, 1, dispatch.OutcomeDone, dispatch.Finished{}, now.Add(2*time.Minute))
	failed(l, "agent-z", "", now.Add(3*time.Minute))
	*now = now.Add(time.Hour)
	pass(t, n)
	for _, no := range l.sent(unsentMost + 3) {
		if strings.Contains(no.Text, "did not reach you") {
			t.Errorf("told again: %q", no.Text)
		}
	}
}
