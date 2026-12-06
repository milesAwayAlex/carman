package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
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
	h.now = h.now.Add(5 * time.Minute)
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
