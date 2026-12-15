package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// reviving is the harness with the runner's ways to tell a session and to
// escalate a task, and the dispatcher's states of the tasks submitted.
type reviving struct {
	*harness
	told      []string
	escalated []string
	states    map[string]dispatch.State
}

func newReviving(t *testing.T) *reviving {
	h := &reviving{harness: newHarness(t), states: map[string]dispatch.State{}}
	h.runner.Tell = func(_ context.Context, to, body string) error {
		h.told = append(h.told, to+": "+body)
		return nil
	}
	h.runner.Escalate = func(ctx context.Context, task, why string) error {
		h.escalated = append(h.escalated, task+": "+why)
		_, err := h.records.SetStateAs(ctx, "dispatcher", task, records.Escalated, why)
		return err
	}
	h.runner.Explain = func(_ context.Context, id string) (dispatch.TaskStatus, error) {
		st, ok := h.states[id]
		if !ok {
			return dispatch.TaskStatus{}, dispatch.ErrNotFound
		}
		return dispatch.TaskStatus{State: st}, nil
	}
	return h
}

func (h *reviving) revive(t *testing.T, after time.Duration) int {
	t.Helper()
	h.now = h.now.Add(after)
	n, err := h.runner.Revive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *reviving) report(t *testing.T, pod string, r Report) any {
	t.Helper()
	reply, err := h.runner.Report(context.Background(), "builder", pod, r)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// S1: a session whose turn failed (an error of the model's API) is woken
// again by a message from the dispatcher, three times with a growing
// wait, and then its task is escalated; a turn that ends well starts the
// count again.
func TestS1_ACutTurnIsResumedThenEscalated(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "API Error: 529 overloaded"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	if s, _, _ := h.records.Session(ctx, sid); s.TurnFailed.IsZero() || !strings.Contains(s.TurnError, "529") {
		t.Fatalf("the failed turn is not on record: %+v", s)
	}
	at := h.now // the failure
	for i, wait := range []time.Duration{2 * time.Minute, 8 * time.Minute, 32 * time.Minute} {
		h.now = at
		h.revive(t, wait-time.Second)
		if len(h.told) != i {
			t.Fatalf("try %d came before its wait (%s): %v", i+1, wait, h.told)
		}
		h.revive(t, time.Second)
		if len(h.told) != i+1 || !strings.HasPrefix(h.told[i], message.SessionAddress(sid)+": ") || !strings.Contains(h.told[i], "529") {
			t.Fatalf("try %d: told %v", i+1, h.told)
		}
		at = h.now
	}
	h.now = at
	h.revive(t, 32*time.Minute-time.Second)
	if len(h.escalated) != 0 {
		t.Fatalf("escalated before the last wait: %v", h.escalated)
	}
	h.revive(t, time.Second)
	if len(h.escalated) != 1 || len(h.told) != 3 {
		t.Fatalf("after three tries: escalated %v, told %d", h.escalated, len(h.told))
	}
	if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Escalated || !strings.Contains(got.Waits, "529") {
		t.Fatalf("the task: %s %q", got.State, got.Waits)
	}
	// Escalated, it is left alone.
	if n := h.revive(t, time.Hour); n != 0 {
		t.Fatalf("an escalated task was acted on")
	}
	// The owner sets it open again: its tries start again, and a turn that
	// ends well clears the failure.
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Open, ""); err != nil {
		t.Fatal(err)
	}
	h.revive(t, 2*time.Minute)
	if len(h.told) != 4 {
		t.Fatalf("not woken again once open: %v", h.told)
	}
	h.pod("p2", sid)
	h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Woken})
	h.report(t, "p2", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p2", Report{Session: sid, Kind: KindIdle})
	if s, _, _ := h.records.Session(ctx, sid); !s.TurnFailed.IsZero() || s.Retries != 0 {
		t.Fatalf("a good turn did not clear it: %+v", s)
	}
	if n := h.revive(t, time.Hour); n != 0 {
		t.Fatal("a session whose last turn was good was woken")
	}
}

// S1: a pod that ends during a turn (evicted, killed) leaves the turn on
// record as failed, for Revive.
func TestS1_APodGoneInATurnIsAFailedTurn(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	delete(h.api.pods, "p1")
	h.now = h.now.Add(2 * time.Minute)
	list, _ := h.records.Sessions(ctx, records.SessionFilter{})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	s, _, _ := h.records.Session(ctx, sid)
	if s.Tier != records.TierHot || s.TurnFailed.IsZero() || !strings.Contains(s.TurnError, "during the turn") {
		t.Fatalf("%+v", s)
	}
	h.revive(t, 2*time.Minute)
	if len(h.told) != 1 {
		t.Fatalf("not woken: %v", h.told)
	}
}

// S1: a task recorded with no session (the dispatcher stopped between the
// record and Begin) is begun; a session whose first pod never came is
// started again once its start has ended, not while it waits for a place.
func TestS1_AnInterruptedStartIsTriedAgain(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	h.records.Starter = nil // as if it stopped before Begin
	task, err := h.records.CreateAs(ctx, "owner", "", records.NewTask{Title: "a change", Brief: "Do it", Agent: "builder"})
	if err != nil {
		t.Fatal(err)
	}
	h.records.Starter = h.runner
	if n := h.revive(t, time.Minute); n != 0 {
		t.Fatal("begun before the wait")
	}
	h.revive(t, 5*time.Minute)
	task, _, _ = h.records.Task(ctx, task.ID)
	if len(task.Sessions) != 1 || len(h.submitted) != 1 || h.submitted[0].ID != "lifecycle-start/"+task.Sessions[0] {
		t.Fatalf("not begun: sessions %v, submitted %+v", task.Sessions, h.submitted)
	}
	sid := task.Sessions[0]
	h.states["lifecycle-start/"+sid] = dispatch.Pending
	h.revive(t, 10*time.Minute)
	if len(h.submitted) != 1 {
		t.Fatalf("started again while its start waits for a place: %+v", h.submitted)
	}
	h.states["lifecycle-start/"+sid] = dispatch.Failed
	h.revive(t, time.Minute)
	if len(h.submitted) != 2 || h.submitted[1].ID != "lifecycle-start/"+sid+"/1" || h.submitted[1].Pool != Pool {
		t.Fatalf("not started again: %+v", h.submitted)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Retries != 1 {
		t.Fatalf("retries %d", s.Retries)
	}
}

// S3: Stop deletes the session's pods and only its, and leaves its Jobs
// to end of themselves (so the dispatcher's attempt ends and frees its
// place); a session that ended and still has a pod after StopAfter (its
// own task finished in a turn that went on) has it ended by Reconcile; a
// pod is told at its start, and in reply to every report, that its
// session has ended.
func TestS3_AnEndedSessionsPodIsEnded(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.api.jobs["j1"] = map[string]any{"metadata": map[string]any{"name": "j1", "labels": map[string]any{"session": sid, "lifecycle": "session"}}}
	h.pod("p1", sid)
	h.pod("other", "another")
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	// Its own session finishes it: the pod stays for the turn's end, and
	// is told at its next report.
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p1"}, sid, task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; !ok {
		t.Fatal("its pod was deleted mid-turn")
	}
	reply := h.report(t, "p1", Report{Session: sid, Kind: KindIdle}).(map[string]string)
	if !strings.Contains(reply["ended"], "done") {
		t.Fatalf("the reply to a report: %v", reply)
	}
	if pr := h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Woken}).(PodReply); !strings.Contains(pr.Ended, "done") {
		t.Fatalf("the reply to a pod's start: %+v", pr)
	}
	list := func() []Session {
		l, _ := h.records.Sessions(ctx, records.SessionFilter{Tier: records.TierPod, Ended: true})
		return l
	}
	h.now = h.now.Add(5 * time.Minute)
	if _, err := h.runner.Reconcile(ctx, list()); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; !ok {
		t.Fatal("ended before StopAfter")
	}
	h.now = h.now.Add(StopAfter)
	if n, err := h.runner.Reconcile(ctx, list()); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod of an ended session was not ended")
	}
	if _, ok := h.api.jobs["j1"]; !ok {
		t.Fatal("its Job was deleted: its end would never be told, and its attempt would hold its place")
	}
	if _, ok := h.api.pods["other"]; !ok {
		t.Fatal("another session's pod was deleted")
	}

	// Cancelled by the owner: its pod goes at once.
	another := h.task("another")
	h.pod("p3", another.Sessions[0])
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", another.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p3"]; ok {
		t.Fatal("a cancelled task's pod was not ended")
	}
}

// A wake to compact that is no longer asked for, when its pod comes, is
// told to do nothing.
func TestS8_AStaleCompactionPodSkips(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.pod("p2", sid)
	if pr := h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Compact, Key: "k1"}).(PodReply); pr.Skip == "" {
		t.Fatalf("a compaction nobody asked for was not skipped: %+v", pr)
	}
	if _, err := h.records.SessionEvent(ctx, sid, "compact.due", nil, func(x *Session) error {
		x.Tier = records.TierHot
		x.Tiering = &records.Tiering{Op: Compact, Ref: "k1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pr := h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Compact, Key: "k1"}).(PodReply); pr.Skip != "" {
		t.Fatalf("the compaction asked for was skipped: %+v", pr)
	}
	if pr := h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Compact, Key: "k0"}).(PodReply); pr.Skip == "" {
		t.Fatalf("an earlier try was not skipped: %+v", pr)
	}
}

// What goes on record of a command line is 200 characters at most: a
// registered command's, and what the gate saw running.
func TestCommandLinesAreClippedOnRecord(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	long := "deploy --token=" + strings.Repeat("x", 500)
	h.report(t, "p1", Report{Session: sid, Kind: KindRegistered, Command: &Command{ID: "1", Cmd: long, Started: h.now}})
	h.report(t, "p1", Report{Session: sid, Kind: KindRefused, What: []string{long}})
	s, _, _ := h.records.Session(ctx, sid)
	if n := len([]rune(s.Commands[0].Cmd)); n > MaxCmd {
		t.Errorf("the record keeps %d characters of a command line", n)
	}
	for _, e := range h.mem.Events() {
		if strings.Contains(string(e.Data), strings.Repeat("x", MaxCmd)) {
			t.Errorf("event %s keeps a whole command line", e.Type)
		}
	}
	if got := ClipCmd("short"); got != "short" {
		t.Errorf("ClipCmd(short) = %q", got)
	}
	_ = errors.New
}

// S1: a turn stopped at the plan's usage limit is woken again only once
// the limit has reset, not 2, 8 and 32 minutes after.
func TestS1_ATurnAtTheLimitWaitsForTheReset(t *testing.T) {
	h := newReviving(t) // 08:00 UTC
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "You've hit your limit · resets 11am (UTC)"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot})
	h.revive(t, 2*time.Hour)
	if len(h.told) != 0 || len(h.escalated) != 0 {
		t.Fatalf("woken before the reset: told %v, escalated %v", h.told, h.escalated)
	}
	h.revive(t, time.Hour+time.Minute)
	if len(h.told) != 1 {
		t.Fatalf("not woken after the reset: %v", h.told)
	}
}

// N1: a session asked at its budget that goes on in its turn has its pod
// stopped by the dispatcher after the grace; the turn is on record as cut,
// not failed, whatever its pod says as it goes, so Revive does not take
// it up again.
func TestR7_ATurnCutAtTheBudgetIsNotResumed(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	if err := h.records.Observe(ctx, map[string]records.Seen{sid: {Seq: 1, Agent: "builder", Last: h.now, Weighted: task.Budget}}); err != nil {
		t.Fatal(err)
	}
	if a, _, err := h.records.Handovers(ctx); err != nil || a != 1 {
		t.Fatalf("asked %d, %v", a, err)
	}
	h.now = h.now.Add(10 * time.Minute)
	if _, n, err := h.records.Handovers(ctx); err != nil || n != 1 {
		t.Fatalf("handed over %d, %v", n, err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod of a session cut at its budget was not stopped")
	}
	// Its supervisor, ended in the turn, says the turn failed.
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "terminated"})
	h.report(t, "p1", Report{Session: sid, Kind: KindFailed, Reason: "SIGTERM"})
	s, _, _ := h.records.Session(ctx, sid)
	if s.Cut != records.ByBudget || !s.TurnFailed.IsZero() || s.Ended.IsZero() {
		t.Fatalf("the cut session: cut %q, failed %v %q, ended %v", s.Cut, s.TurnFailed, s.TurnError, s.Ended)
	}
	if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Escalated {
		t.Fatalf("the task: %s", got.State)
	}
	if n := h.revive(t, time.Hour); n != 0 || len(h.told) != 0 {
		t.Fatalf("a cut turn was taken up again: %d, %v", n, h.told)
	}
}

// N3: an ended session's pod is ended StopAfter after it ended, though the
// meter's records change its record each minute it spends.
func TestS3_AnEndedSessionsPodIsEndedThoughItsRecordChanges(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p1"}, sid, task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(StopAfter)
	if err := h.records.Observe(ctx, map[string]records.Seen{sid: {Seq: 1, Agent: "builder", Last: h.now, Weighted: 10}}); err != nil {
		t.Fatal(err)
	}
	list, _ := h.records.Sessions(ctx, records.SessionFilter{Tier: records.TierPod, Ended: true})
	if n, err := h.runner.Reconcile(ctx, list); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod of an ended session that still spends was not ended")
	}
}

// N2: a turn its pod's end cut (a drain, the Job's deadline, the pod
// deleted), which the supervisor reports failed, is taken up again by
// Revive; a session that had ended (it handed over, its pod stopped
// after) is not, whatever its pod says.
func TestN2_ATurnCutByThePodsEndIsResumed(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "ended from outside"})
	s, _, _ := h.records.Session(ctx, sid)
	if s.TurnFailed.IsZero() || s.Tier != records.TierHot {
		t.Fatalf("the cut turn: failed %v, tier %s", s.TurnFailed, s.Tier)
	}
	if n := h.revive(t, RetryWait(0)); n != 1 || len(h.told) != 1 || !strings.Contains(h.told[0], "ended during the turn") {
		t.Fatalf("a turn cut by the pod's end was not taken up again: %d, %v", n, h.told)
	}

	// A session that handed over in its turn, its pod stopped later.
	other := h.task("another")
	old := other.Sessions[0]
	h.pod("p2", old)
	h.report(t, "p2", Report{Session: old, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p2", Report{Session: old, Kind: KindTurn})
	if _, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "p2"}, old, other.ID, "Done: A. Left: B.", ""); err != nil {
		t.Fatal(err)
	}
	h.report(t, "p2", Report{Session: old, Kind: KindIdle, Failed: true, Reason: "its pod was ended during the turn"})
	h.report(t, "p2", Report{Session: old, Kind: KindFailed, Reason: "SIGTERM"})
	if s, _, _ := h.records.Session(ctx, old); !s.TurnFailed.IsZero() {
		t.Fatalf("an ended session's turn is on record as failed: %q", s.TurnError)
	}
}

// N3, the reviewer's probe: a session that finished its own task and goes
// on in its turn, the meter's records changing it each minute just before
// the runner's look; its pod is ended StopAfter after it ended, not left
// alive 30 minutes on.
func TestN3_TheProbeAnEndedSessionsPodIsEndedThoughItSpends(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p1"}, sid, task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	ended := h.now
	list := func() []Session {
		l, _ := h.records.Sessions(ctx, records.SessionFilter{Tier: records.TierPod, Ended: true})
		return l
	}
	var stopped time.Time
	for i := 1; i <= 30 && stopped.IsZero(); i++ {
		h.now = h.now.Add(59 * time.Second)
		if err := h.records.Observe(ctx, map[string]records.Seen{sid: {Seq: int64(i), Agent: "builder", Last: h.now, Prompt: 10, Weighted: 100}}); err != nil {
			t.Fatal(err)
		}
		h.now = h.now.Add(time.Second)
		if _, err := h.runner.Reconcile(ctx, list()); err != nil {
			t.Fatal(err)
		}
		if _, alive := h.api.pods["p1"]; !alive {
			stopped = h.now
		}
	}
	if stopped.IsZero() {
		t.Fatal("30 minutes after the session ended, its pod is alive")
	}
	if d := stopped.Sub(ended); d < StopAfter || d > StopAfter+time.Minute {
		t.Errorf("its pod was ended %s after the session ended; want StopAfter (%s)", d, StopAfter)
	}
}

// N3: the pod of a session that handed its task over and goes on in its
// turn is ended HandoverStopAfter later, within the next pod's wait for
// the volume; one whose task was cancelled meanwhile is ended at once,
// with the next session's.
func TestN3_AHandedOverSessionsPodIsEnded(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	list := func() []Session {
		l, _ := h.records.Sessions(ctx, records.SessionFilter{Tier: records.TierPod, Ended: true})
		return l
	}
	handOver := func(title, pod string) (records.Task, string) {
		t.Helper()
		task := h.task(title)
		old := task.Sessions[0]
		h.pod(pod, old)
		h.report(t, pod, Report{Session: old, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
		h.report(t, pod, Report{Session: old, Kind: KindTurn})
		task, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: pod}, old, task.ID, "Done: A. Left: B.", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(task.Sessions) != 2 {
			t.Fatalf("no next session: %+v", task.Sessions)
		}
		return task, old
	}
	_, _ = handOver("a change", "p1")
	h.now = h.now.Add(HandoverStopAfter - time.Second)
	if _, err := h.runner.Reconcile(ctx, list()); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; !ok {
		t.Fatal("ended before HandoverStopAfter")
	}
	h.now = h.now.Add(time.Second)
	if n, err := h.runner.Reconcile(ctx, list()); err != nil || n != 1 {
		t.Fatalf("reconciled %d, %v", n, err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod of a session that handed over was not ended")
	}

	task, _ := handOver("another", "p2")
	h.pod("p3", task.Sessions[1])
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", task.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"p2", "p3"} {
		if _, ok := h.api.pods[p]; ok {
			t.Errorf("pod %s of the cancelled task was not ended", p)
		}
	}
}

// N3: a session that finishes its own task keeps its pod for the turn's
// end, but the pod of the session that handed the task to it is ended.
func TestN3_AFinishByItsOwnSessionEndsItsPredecessorsPod(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	old := task.Sessions[0]
	h.pod("p1", old)
	h.report(t, "p1", Report{Session: old, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: old, Kind: KindTurn})
	task, err := h.records.Handover(ctx, message.Caller{Agent: "builder", Pod: "p1"}, old, task.ID, "Done: A. Left: B.", "")
	if err != nil {
		t.Fatal(err)
	}
	next := task.Sessions[1]
	h.pod("p2", next)
	h.report(t, "p2", Report{Session: next, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p2", Report{Session: next, Kind: KindTurn})
	if _, err := h.records.Finish(ctx, message.Caller{Agent: "builder", Pod: "p2"}, next, task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Error("the predecessor's pod was not ended")
	}
	if _, ok := h.api.pods["p2"]; !ok {
		t.Error("the pod of the session that finished its task was ended in its turn")
	}
}

// N6: a pod's start for a session that has ended (a wake that came as it
// handed over, a retry), is unknown, or is no longer run here is refused,
// and the dispatcher's attempt of it is ended failed, so that it is not
// tried again each second for ever.
func TestN6_AStartForAnEndedSessionEndsItsAttempt(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	var emitted []dispatch.Event
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		emitted = append(emitted, e)
		return nil
	}
	task := h.task("a change")
	sid := task.Sessions[0]
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", task.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"env": map[string]string{EnvSession: sid, EnvLifecycle: Woken}})
	a := dispatch.Attempt{Number: 1, Name: dispatch.AttemptName("wake-1", 1), Task: dispatch.TaskSpec{ID: "wake-1", Payload: payload}}
	job := map[string]any{"metadata": map[string]any{"name": "j1"}}
	for range 2 {
		if err := h.runner.Amend(ctx, a, job); err == nil || !strings.Contains(err.Error(), "has ended") {
			t.Fatalf("a start for an ended session: %v", err)
		}
	}
	if len(emitted) != 2 || emitted[0].ID != emitted[1].ID || emitted[0].Type != dispatch.TypeFinished || emitted[0].Subject != "wake-1" {
		t.Fatalf("emitted %+v", emitted)
	}
	var f dispatch.Finished
	if err := json.Unmarshal(emitted[0].Data, &f); err != nil || f.Attempt != a.Name || f.Outcome != dispatch.OutcomeFailed {
		t.Fatalf("the attempt's end: %+v, %v", f, err)
	}

	// A session these records do not have, and one of an agent no longer
	// run here (its entry switched off with wakes pending): ended too.
	emitted = nil
	b := h.task("b")
	for i, sess := range []string{"no-such-session", b.Sessions[0]} {
		if i == 1 {
			h.runner.Agents = map[string]bool{}
		}
		payload, _ := json.Marshal(map[string]any{"env": map[string]string{EnvSession: sess, EnvLifecycle: Woken}})
		name := fmt.Sprintf("wake-x%d", i)
		a := dispatch.Attempt{Number: 1, Name: dispatch.AttemptName(name, 1), Task: dispatch.TaskSpec{ID: name, Payload: payload}}
		if err := h.runner.Amend(ctx, a, job); err == nil || len(emitted) != i+1 || emitted[i].Subject != name {
			t.Fatalf("a start for %s: %v; emitted %+v", sess, err, emitted)
		}
	}
	h.runner.Agents = map[string]bool{"builder": true}

	// Another refusal, of a session that goes on, is tried again: no end.
	emitted = nil
	payload, _ = json.Marshal(map[string]any{"env": map[string]string{EnvSession: b.Sessions[0], EnvLifecycle: Woken}})
	a = dispatch.Attempt{Number: 1, Name: dispatch.AttemptName("wake-2", 1), Task: dispatch.TaskSpec{ID: "wake-2", Payload: payload}}
	if err := h.runner.Amend(ctx, a, job); err == nil || len(emitted) != 0 {
		t.Errorf("a start that may come later: %v; ended %+v", err, emitted)
	}
}

// R1: a new session whose start waits in the pool (review N4) keeps its
// place under sessions.maxLive however long it waits; once its start has
// ended with no pod, it is put on record as hot and its place is free.
func TestR1_AStartWaitingInThePoolKeepsItsPlace(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	h.records.MaxLive = 1
	sid := h.task("a change").Sessions[0]
	h.states["lifecycle-start/"+sid] = dispatch.Pending
	list := func() []Session {
		l, _ := h.records.Sessions(ctx, records.SessionFilter{})
		return l
	}
	for _, st := range []dispatch.State{dispatch.Pending, dispatch.Running, dispatch.Waiting} {
		h.states["lifecycle-start/"+sid] = st
		h.now = h.now.Add(5 * time.Minute)
		if n, err := h.runner.Reconcile(ctx, list()); err != nil || n != 0 {
			t.Fatalf("its start %s: reconciled %d, %v", st, n, err)
		}
		if err := h.records.Room(ctx, "builder", ""); !errors.Is(err, records.ErrNoRoom) {
			t.Fatalf("its start %s: another session was let in (%v)", st, err)
		}
	}
	h.states["lifecycle-start/"+sid] = dispatch.Failed
	if n, err := h.runner.Reconcile(ctx, list()); err != nil || n != 1 {
		t.Fatalf("its start failed: reconciled %d, %v", n, err)
	}
	if s, _, _ := h.records.Session(ctx, sid); s.Tier != records.TierHot {
		t.Fatalf("tier %s; want hot", s.Tier)
	}
	if err := h.records.Room(ctx, "builder", ""); err != nil {
		t.Fatalf("its place was not freed: %v", err)
	}
}

// settled is a task whose session started, ran a turn that ended well
// and whose pod went: its task left open.
func (h *reviving) settled(t *testing.T) (records.Task, string) {
	t.Helper()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle})
	h.report(t, "p1", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	return task, sid
}

// R6 (review M2): an open task whose session's turn ended well, with
// nothing waited on, is asked once to finish or say what it waits on,
// and then the owner is told once; not again until the task changes, and
// never while a child of it is open.
func TestR6_AnOpenTaskLeftIdleIsAskedThenTold(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task, sid := h.settled(t)
	h.revive(t, NudgeAfter-time.Minute)
	if len(h.told) != 0 {
		t.Fatalf("asked before %s: %v", NudgeAfter, h.told)
	}
	h.revive(t, time.Minute)
	if len(h.told) != 1 || !strings.HasPrefix(h.told[0], message.SessionAddress(sid)+": ") || !strings.Contains(h.told[0], "task finish "+task.ID) {
		t.Fatalf("not asked to finish: %v", h.told)
	}
	h.revive(t, NudgeAfter-time.Minute)
	if len(h.told) != 1 {
		t.Fatalf("told again before %s: %v", NudgeAfter, h.told)
	}
	h.revive(t, time.Minute)
	if len(h.told) != 2 || !strings.HasPrefix(h.told[1], message.Owner+": ") || !strings.Contains(h.told[1], task.ID) {
		t.Fatalf("the owner was not told: %v", h.told)
	}
	h.revive(t, 6*time.Hour)
	if len(h.told) != 2 || len(h.escalated) != 0 {
		t.Fatalf("told or escalated again with nothing changed: %v %v", h.told, h.escalated)
	}
	// The task changes (its session says it waits, then goes on): asked
	// again once quiet that long.
	for _, st := range []string{records.Waiting, records.Open} {
		if _, err := h.records.SetStateAs(ctx, "owner", task.ID, st, "x"); err != nil {
			t.Fatal(err)
		}
	}
	h.revive(t, NudgeAfter)
	if len(h.told) != 3 || !strings.HasPrefix(h.told[2], message.SessionAddress(sid)+": ") {
		t.Fatalf("not asked again after a change: %v", h.told)
	}
	// With a child open, its end wakes it: nothing is said.
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Waiting, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Open, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.records.CreateAs(ctx, "dispatcher", "", records.NewTask{Title: "a part", Brief: "b", Agent: "builder", Parent: task.ID}); err != nil {
		t.Fatal(err)
	}
	h.revive(t, 3*NudgeAfter)
	if len(h.told) != 3 {
		t.Fatalf("asked while a child is open: %v", h.told)
	}
}

// R6 (review M1): a wake whose pod ended before the session's turn (the
// message it was for never handed over) wakes the session again at once,
// then after the waits of a failed turn, and then the task is escalated.
func TestR6_ALostWakeIsMadeAgain(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task, sid := h.settled(t)
	lost := []string{"m1"}
	h.records.Waits = func(_ context.Context, session string) (message.SessionWaits, error) {
		if session != sid {
			return message.SessionWaits{}, nil
		}
		return message.SessionWaits{Lost: lost}, nil
	}
	h.revive(t, time.Minute)
	if len(h.told) != 1 || !strings.HasPrefix(h.told[0], message.SessionAddress(sid)+": ") || !strings.Contains(h.told[0], "try 1 of 3") {
		t.Fatalf("not woken again: %v", h.told)
	}
	for i, wait := range []time.Duration{8 * time.Minute, 32 * time.Minute} {
		h.revive(t, wait-time.Second)
		if len(h.told) != i+1 {
			t.Fatalf("try %d before its wait: %v", i+2, h.told)
		}
		h.revive(t, time.Second)
		if len(h.told) != i+2 {
			t.Fatalf("try %d not made: %v", i+2, h.told)
		}
	}
	h.revive(t, 32*time.Minute)
	if len(h.escalated) != 1 || !strings.Contains(h.escalated[0], "ended before they were given to it") {
		t.Fatalf("not escalated after three tries: %v", h.escalated)
	}
	if got, _, _ := h.records.Task(ctx, task.ID); got.State != records.Escalated {
		t.Fatalf("the task: %s", got.State)
	}
	// Once handed its messages, nothing is lost: nothing is done.
	lost = nil
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Open, ""); err != nil {
		t.Fatal(err)
	}
	if n := h.revive(t, time.Minute); n != 0 {
		t.Fatalf("acted on a session with nothing lost: %v", h.told)
	}
}

// R6 (review M2): a session gone cold, its task left open, is asked as a
// hot one is, not begun again as a start that did not finish.
func TestR6_AColdSessionsOpenTaskIsAsked(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task, sid := h.settled(t)
	if _, err := h.records.SessionEvent(ctx, sid, "cold", nil, func(x *Session) error {
		x.Tier, x.Volume, x.Cold = records.TierCold, "", &records.Copy{Snapshot: "5e5e"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	submitted := len(h.submitted)
	h.revive(t, NudgeAfter)
	if len(h.told) != 1 || !strings.Contains(h.told[0], "task finish "+task.ID) || len(h.submitted) != submitted {
		t.Fatalf("a cold session's open task: told %v, submitted %d more", h.told, len(h.submitted)-submitted)
	}
}

// R6 (review M1): a task its session set waiting (on its children, an
// answer) whose wake for that was lost is woken again too; one held for
// room or for its parent is not looked at.
func TestR6_AWaitingTasksLostWakeIsMadeAgain(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task, sid := h.settled(t)
	h.records.Waits = func(context.Context, string) (message.SessionWaits, error) {
		return message.SessionWaits{Lost: []string{"child-end"}}, nil
	}
	for _, waits := range []string{records.WaitsRoom + "x", records.WaitsMore + "x"} {
		if _, err := h.records.SetStateAs(ctx, "dispatcher", task.ID, records.Waiting, waits); err != nil {
			t.Fatal(err)
		}
		if n := h.revive(t, time.Minute); n != 0 || len(h.told) != 0 {
			t.Fatalf("a task held (%s) was woken: %v", waits, h.told)
		}
	}
	if _, err := h.records.SetStateAs(ctx, "owner", task.ID, records.Waiting, "its children"); err != nil {
		t.Fatal(err)
	}
	h.revive(t, time.Minute)
	if len(h.told) != 1 || !strings.HasPrefix(h.told[0], message.SessionAddress(sid)+": ") || !strings.Contains(h.told[0], "try 1 of 3") {
		t.Fatalf("a waiting task's lost wake: %v", h.told)
	}
}

// R6 (review of 02f713b, S1, S2 and its nits): an open task left idle is
// not asked while a wake of its session is on its way or a message it
// asked for at a time waits; the owner's visit counts as something
// happening; a task of the owner's queue is asked, and the queue, not
// this, tells the owner.
func TestR6_AnIdleTaskWaitingOnAWakeOrATimerIsNotAsked(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task, sid := h.settled(t)
	var w message.SessionWaits
	h.records.Waits = func(context.Context, string) (message.SessionWaits, error) { return w, nil }
	queued := false
	h.records.Queued = func(_ context.Context, msg string) (bool, error) { return queued, nil }
	w.Open = true
	h.revive(t, 2*NudgeAfter)
	w = message.SessionWaits{Timer: h.now.Add(3 * time.Hour)}
	h.revive(t, NudgeAfter)
	if len(h.told) != 0 {
		t.Fatalf("asked while a wake or a timer is on its way: %v", h.told)
	}
	w = message.SessionWaits{}
	h.pod("p2", sid)
	h.report(t, "p2", Report{Session: sid, Kind: KindPod, Lifecycle: Attach})
	h.report(t, "p2", Report{Session: sid, Kind: KindAttached, Reason: "owner"})
	h.now = h.now.Add(20 * time.Minute) // he stays a while
	h.report(t, "p2", Report{Session: sid, Kind: KindLeft})
	h.report(t, "p2", Report{Session: sid, Kind: KindHot})
	h.revive(t, NudgeAfter-time.Minute)
	if len(h.told) != 0 {
		t.Fatalf("asked within %s of the owner's visit: %v", NudgeAfter, h.told)
	}
	h.revive(t, time.Minute)
	if len(h.told) != 1 || !strings.Contains(h.told[0], "task finish "+task.ID) {
		t.Fatalf("not asked: %v", h.told)
	}
	queued = true
	if err := h.records.Store.Update(ctx, func(tx records.Tx) error {
		x, _, err := tx.Task(task.ID)
		x.Message = "m-queued"
		return errors.Join(err, tx.PutTask(x))
	}); err != nil {
		t.Fatal(err)
	}
	h.revive(t, 2*NudgeAfter)
	if len(h.told) != 1 {
		t.Fatalf("the owner was told of a task of his queue: %v", h.told)
	}
}

// ADR 0117: the tools a turn's permission mode refused are on the session's
// idle record, by name, and do not make the turn a failed one.
func TestADenialIsRecordedAndFailsNothing(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Denials: []string{"Bash", "Write"}})
	if s, _, _ := h.records.Session(ctx, sid); !s.TurnFailed.IsZero() {
		t.Fatalf("a turn with a denial is on record as failed: %+v", s)
	}
	found := false
	for _, e := range h.mem.Events() {
		if strings.HasSuffix(e.Type, ".idle") && strings.Contains(string(e.Data), `"denials":["Bash","Write"]`) {
			found = true
		}
	}
	if !found {
		t.Errorf("the idle event does not name the denied tools")
	}
	// A turn that was refused again and again: the first twenty, and the count.
	many := make([]string, 25)
	for i := range many {
		many[i] = fmt.Sprintf("T%d", i)
	}
	h.report(t, "p1", Report{Session: sid, Kind: KindTurn})
	h.report(t, "p1", Report{Session: sid, Kind: KindIdle, Denials: many})
	found = false
	for _, e := range h.mem.Events() {
		if strings.HasSuffix(e.Type, ".idle") && strings.Contains(string(e.Data), `"T19"],"denials_all":25`) && !strings.Contains(string(e.Data), `"T20"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("the idle event does not clip a long list of denials to twenty and their count")
	}
}

// A Job the dispatcher ends on purpose is not told as a failure: before
// Stop deletes a session's pod, it records the end of the pod's Job as
// the dispatcher's (job.ending), with the session's end for its cause; a
// pod whose Job could not be marked is left for the next look.
func TestStopMarksTheJobItEndsOnPurposeFirst(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.api.mu.Lock()
	h.api.pods["p1"]["metadata"].(map[string]any)["labels"].(map[string]any)["batch.kubernetes.io/job-name"] = "message-1-1"
	h.api.mu.Unlock()
	var marked []dispatch.Event
	refuse := errors.New("the log is down")
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		if refuse != nil {
			return refuse
		}
		h.api.mu.Lock()
		_, there := h.api.pods["p1"]
		h.api.mu.Unlock()
		if !there {
			t.Errorf("%s recorded after the pod was deleted", e.Type)
		}
		marked = append(marked, e)
		return nil
	}
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", task.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; !ok {
		t.Fatal("a pod was deleted whose Job's end could not be recorded as the dispatcher's")
	}
	refuse = nil
	if err := h.runner.Stop(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod was not ended")
	}
	if len(marked) != 1 || marked[0].Type != kube.TypeJobEnding || marked[0].Subject != "message-1-1" {
		t.Fatalf("recorded %+v", marked)
	}
	var e kube.JobEnding
	json.Unmarshal(marked[0].Data, &e)
	want := fmt.Sprintf("its session %s of task %s ended: its task is cancelled", sid[:8], task.ID)
	if e.Job != "message-1-1" || e.Cause != want {
		t.Errorf("the cause: %+v; want %q", e, want)
	}
}

// A mark is of its Job, and taken back when the pod was not ended: Stop
// names the Job's UID in its mark; when the pod's delete fails, it
// withdraws the mark (so that a failure of the pod's own before the next
// try is told), and the next try marks it again.
func TestStopWithdrawsItsMarkWhenTheDeleteFails(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	h.pod("p1", sid)
	h.api.mu.Lock()
	md := h.api.pods["p1"]["metadata"].(map[string]any)
	md["labels"].(map[string]any)["batch.kubernetes.io/job-name"] = "message-1-1"
	md["ownerReferences"] = []any{map[string]any{"kind": "Job", "name": "message-1-1", "uid": "job-uid-1"}}
	h.api.mu.Unlock()
	var marked []kube.JobEnding
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		var m kube.JobEnding
		json.Unmarshal(e.Data, &m)
		marked = append(marked, m)
		return nil
	}
	refuse := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse && r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/pods/p1") {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"reason":"InternalError"}`)
			return
		}
		h.api.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	h.runner.Kube.Base = srv.URL
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", task.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; !ok {
		t.Fatal("the pod is gone though its delete failed")
	}
	if len(marked) != 2 || marked[0].Withdrawn || marked[0].UID != "job-uid-1" || marked[0].Tell ||
		!marked[1].Withdrawn || marked[1].Job != "message-1-1" || marked[1].UID != "job-uid-1" {
		t.Fatalf("marks %+v; want the Job's, then withdrawn", marked)
	}
	refuse = false
	h.now = h.now.Add(time.Minute)
	if err := h.runner.Stop(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.api.pods["p1"]; ok {
		t.Fatal("the pod was not ended at the next try")
	}
	if len(marked) != 3 || marked[2].Withdrawn || marked[2].UID != "job-uid-1" {
		t.Fatalf("marks %+v; want it marked again", marked)
	}
}

// An overrun is told: the pod of a turn cut at its task's limit, or of a
// session with no end on record, is marked to be told all the same.
func TestStopMarksACutTurnToBeTold(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	var marked []kube.JobEnding
	h.runner.Emit = func(_ context.Context, e dispatch.Event) error {
		var m kube.JobEnding
		json.Unmarshal(e.Data, &m)
		marked = append(marked, m)
		return nil
	}
	job := func(pod, sid, name string) {
		h.pod(pod, sid)
		h.api.mu.Lock()
		h.api.pods[pod]["metadata"].(map[string]any)["labels"].(map[string]any)["batch.kubernetes.io/job-name"] = name
		h.api.mu.Unlock()
	}
	// A session cut at its task's limit.
	cut := h.task("an overrun")
	err := h.mem.Update(ctx, func(tx records.Tx) error {
		ss, _, err := tx.Session(cut.Sessions[0])
		if err != nil {
			return err
		}
		ss.Ended, ss.Cut, ss.EndReason = h.now, records.ByBudget, "its turn was cut at its task's limit, 10m0s after it was asked to hand over: its task's budget is spent"
		return tx.PutSession(ss)
	})
	if err != nil {
		t.Fatal(err)
	}
	job("p1", cut.Sessions[0], "message-1-1")
	if err := h.runner.Stop(ctx, cut.Sessions[0]); err != nil {
		t.Fatal(err)
	}
	// A session that has not ended.
	open := h.task("still open")
	job("p2", open.Sessions[0], "message-2-1")
	if err := h.runner.Stop(ctx, open.Sessions[0]); err != nil {
		t.Fatal(err)
	}
	// A session cancelled with its task: withheld.
	gone := h.task("cancelled")
	job("p3", gone.Sessions[0], "message-3-1")
	if _, err := h.records.Cancel(ctx, message.Caller{Owner: true}, "", gone.ID, "no longer"); err != nil {
		t.Fatal(err)
	}
	if len(marked) != 3 {
		t.Fatalf("marks %+v", marked)
	}
	if m := marked[0]; m.Job != "message-1-1" || !m.Tell || !strings.Contains(m.Cause, "cut at its task's limit") {
		t.Errorf("the cut turn's mark: %+v", m)
	}
	if m := marked[1]; m.Job != "message-2-1" || !m.Tell || !strings.Contains(m.Cause, "which had not ended") {
		t.Errorf("the open session's mark: %+v", m)
	}
	if m := marked[2]; m.Job != "message-3-1" || m.Tell || !strings.Contains(m.Cause, "its task is cancelled") {
		t.Errorf("the cancelled session's mark: %+v", m)
	}
}
