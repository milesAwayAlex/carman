package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// fakeLifecycle stands for the session runner, for messaging.
type fakeLifecycle struct {
	mu      sync.Mutex
	made    []string // messages a task was made of
	ended   map[string]bool
	next    map[string]string // a session that handed its task over, and who took it
	held    map[string]string // a session that handed over, and its task no session has taken yet
	timeout time.Duration
	pods    map[string]string // a session's pod, and the session it was made for
	full    bool              // the agent has no room: a task waits to start
	notYet  int               // FromMessage and Wakeable say ErrRetry so many times
	// finished: a session whose task finished, which a message resumes
	// for a follow-up (or latest, the task's latest session, for one that
	// handed it over); refuse: one not resumed, and why; resumed: what was.
	finished map[string]bool
	latest   map[string]string
	refuse   map[string]string
	resumed  []string
	// forbid: a message that starts under its sender's grant is refused,
	// saying this (ADR 0117).
	forbid string
	// yield: a session's idle pod asked to end, and why.
	yield map[string]string
	// gone: pods the cluster no longer has, which the runner's Claim
	// cannot look at (its labels are read from the pod).
	gone map[string]bool
}

func (f *fakeLifecycle) retry() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notYet > 0 {
		f.notYet--
		return fmt.Errorf("the session runner is not ready yet: %w", message.ErrRetry)
	}
	return nil
}

func (f *fakeLifecycle) Runs(agent string) bool        { return agent == "life" }
func (f *fakeLifecycle) Payload(env map[string]string) { env["TASK_LIFECYCLE"] = "wake" }
func (f *fakeLifecycle) Place(context.Context, string) (string, time.Duration) {
	return "sessions", f.timeout
}
func (f *fakeLifecycle) FromMessage(_ context.Context, m message.Message, agent string) (string, string, error) {
	if err := f.retry(); err != nil {
		return "", "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.forbid != "" && message.StartsUnderGrant(m) {
		return "", "", fmt.Errorf("%w: %s", message.ErrForbidden, f.forbid)
	}
	f.made = append(f.made, m.ID)
	if f.full {
		return "", "t1", nil
	}
	return "sess-new", "t1", nil
}
func (f *fakeLifecycle) Successor(_ context.Context, session string) (string, bool, error) {
	next, ok := f.next[session]
	return next, ok, nil
}

func (f *fakeLifecycle) Held(_ context.Context, session string) (string, bool, error) {
	task, ok := f.held[session]
	return task, ok, nil
}

func (f *fakeLifecycle) Yielding(_ context.Context, session string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.yield[session], nil
}

func (f *fakeLifecycle) Claim(_ context.Context, c message.Caller, session string) error {
	if f.gone[c.Pod] {
		// As the runner says it: the cluster's answer, not a refusal.
		return fmt.Errorf("pod %s: the server could not find the requested resource", c.Pod)
	}
	if want, ok := f.pods[c.Pod]; ok && want != session {
		return fmt.Errorf("%w: pod %s was made for session %s", message.ErrForbidden, c.Pod, want)
	}
	return nil
}
func (f *fakeLifecycle) FollowUp(_ context.Context, session string, m message.Message) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if why, ok := f.refuse[session]; ok {
		return "", false, errors.New(why)
	}
	if !f.finished[session] {
		return "", false, nil
	}
	to := session
	if l, ok := f.latest[session]; ok {
		to = l
	}
	delete(f.finished, to)
	delete(f.ended, to)
	f.resumed = append(f.resumed, to+" by "+m.From)
	return to, true, nil
}

func (f *fakeLifecycle) Wakeable(_ context.Context, session string) error {
	if err := f.retry(); err != nil {
		return err
	}
	if f.ended[session] {
		return errors.New("it ended with its task")
	}
	return nil
}

// M-lifecycle: a message to an agent whose sessions live apart from pods
// becomes a task (once); a message to one of its sessions that has no pod
// wakes it in a new one, for as long as a pod may run; one that ended is
// not woken.
func TestR2LifecycleMessages(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: 12 * time.Hour}
	s.Lifecycle = lc

	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Fix the thing\nin detail", "")
	if err != nil {
		t.Fatal(err)
	}
	// Routed again (a router's second look), nothing more is made.
	if _, err := s.Route(ctx, message.Message{ID: res.ID, From: message.Owner, To: "agent/life", Body: "Fix the thing\nin detail"}); err != nil {
		t.Fatal(err)
	}
	if len(lc.made) != 1 || lc.made[0] != res.ID {
		t.Errorf("tasks made of %v; want one, of %s", lc.made, res.ID)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("a message run was submitted beside the task: %v", err)
	}

	// A session of the agent, whose pod has gone.
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "and then this", "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := inst.Explain(ctx, message.TaskPrefix+res.ID)
	if err != nil {
		t.Fatalf("no wake for a session with no pod: %v (%+v)", err, res)
	}
	var payload struct{ Env map[string]string }
	json.Unmarshal(st.Spec.Payload, &payload)
	if payload.Env["TASK_LIFECYCLE"] != "wake" || payload.Env["TASK_SESSION"] != "sess-1" || st.Spec.AttemptTimeout != 12*time.Hour ||
		st.Spec.Class != "agent-life" || st.Spec.Pool != "sessions" {
		t.Errorf("the wake: %+v, env %v", st.Spec, payload.Env)
	}

	// One that ended with its task is not woken, and the sender is told.
	if err := s.Present(ctx, p, message.Presence{Session: "sess-2", Kind: "headless", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	lc.ended["sess-2"] = true
	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-2", "still there?", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("an ended session was woken: %v", err)
	}
	if !strings.Contains(res.Detail, "ended with its task") {
		t.Errorf("the sender was told %q", res.Detail)
	}
}

// A message for a session that handed its task over goes to the session
// that took it, once, quoted by the dispatcher, whether or not the old
// session's pod is still there.
func TestR6LifecycleMessagesFollowAHandOver(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{"sess-old": true}, next: map[string]string{"sess-old": "sess-next"}, timeout: 12 * time.Hour}
	s.Lifecycle = lc
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	for _, id := range []string{"sess-old", "sess-next"} {
		if err := s.Present(ctx, p, message.Presence{Session: id, Kind: "headless", State: message.Idle}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-old", "the timer you asked for", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, "sent on to session sess-nex") {
		t.Errorf("the sender was told %q", res.Detail)
	}
	if _, err := s.Route(ctx, message.Message{ID: res.ID, From: message.Owner, To: "session/sess-old", Body: "the timer you asked for"}); err != nil {
		t.Fatal(err)
	}
	recs, err := inst.EventsOf(ctx, 0, message.TypeSent, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var quoted []string
	for _, r := range recs {
		var m message.Message
		json.Unmarshal(r.Data, &m)
		if m.To == "session/sess-next" {
			quoted = append(quoted, m.Body)
		}
	}
	if len(quoted) != 1 || !strings.Contains(quoted[0], "the timer you asked for") || !strings.Contains(quoted[0], "dispatcher reply ") || !strings.Contains(quoted[0], "(its sender, owner, gets it)") {
		t.Errorf("messages to the next session: %q", quoted)
	}

	// An attempt cut off after the forwarded message was sent and before
	// the original was marked delivered: routed again, it is not sent
	// again, and the original is marked delivered.
	cut := message.Message{ID: "1205-1100-0000cut", From: message.Owner, To: "session/sess-old", Body: "cut off", Sent: time.Now()}
	fwd, _ := json.Marshal(message.Message{ID: "fwd-" + cut.ID, From: "dispatcher", To: "session/sess-next", Body: "cut off, quoted"})
	if err := inst.Emit(ctx, dispatch.Event{ID: message.TypeSent + "/fwd-" + cut.ID, Type: message.TypeSent, Source: message.Source, Subject: "fwd-" + cut.ID, Data: fwd}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Route(ctx, cut); err != nil {
			t.Fatal(err)
		}
	}
	sends, _ := inst.OfTypeAbout(ctx, message.TypeSent, "fwd-"+cut.ID)
	if len(sends) != 1 {
		t.Errorf("the cut-off forward was sent %d times", len(sends))
	}
	if ds, _ := inst.OfTypeAbout(ctx, message.TypeDelivered, cut.ID); len(ds) != 1 {
		t.Errorf("the cut-off original's delivered marks: %d", len(ds))
	}
	// One cut off after its forward was recorded and before anything was
	// sent: routed again, it is sent then.
	lost := message.Message{ID: "1205-1100-000lost", From: message.Owner, To: "session/sess-old", Body: "not lost", Sent: time.Now()}
	if err := inst.Emit(ctx, dispatch.Event{ID: message.TypeForwarded + "/" + lost.ID, Type: message.TypeForwarded, Source: message.Source, Subject: lost.ID, Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Route(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if sends, _ := inst.OfTypeAbout(ctx, message.TypeSent, "fwd-"+lost.ID); len(sends) != 1 {
		t.Errorf("a forward recorded before its send was sent %d times", len(sends))
	}
}

// A message for a session that handed over at a limit, its task held for
// the owner with no next session yet, waits, and resumes nothing; once a
// session takes the task over it goes on to it (review #4).
func TestR6AMessageForAHeldHandOverWaits(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{"sess-held": true}, held: map[string]string{"sess-held": "t9"}, next: map[string]string{}, timeout: time.Hour}
	s.Lifecycle = lc
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-held", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-held", "the child is done", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, "task extend t9") {
		t.Errorf("the sender was told %q", res.Detail)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("the ended session was resumed for it: %v", err)
	}
	// The owner extends the task; a session takes it over.
	if err := s.Present(ctx, pod("life", "life-pod-2"), message.Presence{Session: "sess-next", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	delete(lc.held, "sess-held")
	lc.next["sess-held"] = "sess-next"
	for range 2 {
		if err := s.RouteWaiting(ctx, "sess-held"); err != nil {
			t.Fatal(err)
		}
	}
	if sends, _ := inst.OfTypeAbout(ctx, message.TypeSent, "fwd-"+res.ID); len(sends) != 1 {
		t.Errorf("sent on %d times once the task was taken over", len(sends))
	}
}

// R7 (ADR 0118): an idle pod waiting for a wake is told it is asked to end
// for the owner's attach to a full pool, in place of messages; a start's
// take, or one with messages, is not.
func TestR7AnIdlePodIsToldItIsAskedToEnd(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour,
		yield: map[string]string{"sess-conv": "suspended for the owner's attach"}}
	s.Lifecycle = lc
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-conv", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Take(ctx, p, "sess-conv", "wake", nil, 0); err != nil || got.Yield != "suspended for the owner's attach" || len(got.Messages) != 0 {
		t.Errorf("an idle pod's wait: %+v, %v", got, err)
	}
	if got, err := s.Take(ctx, p, "sess-conv", "wake", nil, time.Second); err != nil || got.Yield == "" {
		t.Errorf("an idle pod's long wait: %+v, %v", got, err)
	}
	if got, err := s.Take(ctx, p, "sess-conv", "start", nil, 0); err != nil || got.Yield != "" {
		t.Errorf("a start's take: %+v, %v", got, err)
	}
	if _, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-conv", "one more thing", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Take(ctx, p, "sess-conv", "wake", nil, 0); err != nil || got.Yield != "" || len(got.Messages) != 1 {
		t.Errorf("a wait with a message: %+v, %v", got, err)
	}
}

// S2: a lifecycle runner not ready yet (a dispatcher restarting) does not
// swallow a message: the router stops its pass at it and routes it again,
// the task is made of it once, and a wake is not refused as ended.
func TestS2RestartDoesNotSwallowAWake(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: 12 * time.Hour}
	s.Lifecycle = lc
	router := &message.Router{Service: s, Logger: slog.Default()}
	if err := router.Pass(ctx); err != nil { // sets the router's mark
		t.Fatal(err)
	}

	lc.notYet = 1
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Fix the thing", "")
	if err != nil || res.State != "waiting" {
		t.Fatalf("sent while the runner is not ready: %+v %v", res, err)
	}
	if len(lc.made) != 0 {
		t.Fatalf("made %v", lc.made)
	}
	if ws, _ := inst.OfTypeAbout(ctx, message.TypeWaiting, res.ID); len(ws) != 0 {
		t.Fatalf("the message was given up on: %+v", ws)
	}
	// A message only the router routes (sent as the dispatcher stopped),
	// behind the one to be routed again, is not held by it.
	behind := message.Message{ID: "behind-1", From: message.Owner, To: "agent/trial", Body: "hello"}
	data, _ := json.Marshal(behind)
	if err := inst.Emit(ctx, dispatch.Event{ID: message.TypeSent + "/" + behind.ID, Type: message.TypeSent, Source: message.Source, Subject: behind.ID, Data: data}); err != nil {
		t.Fatal(err)
	}
	lc.notYet = 1
	if err := router.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+behind.ID); err != nil {
		t.Fatalf("a message behind one routed again was held: %v", err)
	}
	if len(lc.made) != 0 {
		t.Fatalf("made %v", lc.made)
	}
	if err := router.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(lc.made) != 1 || lc.made[0] != res.ID {
		t.Fatalf("made %v, want one task of %s", lc.made, res.ID)
	}
	if err := router.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(lc.made) != 1 {
		t.Fatalf("made again: %v", lc.made)
	}

	// One that is never routed is given up after RouteTries passes, on
	// record, and holds nothing.
	lc.notYet = 1 << 20
	never, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Never", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < message.RouteTries; i++ {
		if err := router.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if ws, _ := inst.OfTypeAbout(ctx, message.TypeWaiting, never.ID); len(ws) != 1 || !strings.Contains(string(ws[0].Data), "could not be routed") {
		t.Fatalf("not given up after %d passes: %+v", message.RouteTries, ws)
	}
	lc.notYet = 0

	// A session with no pod: its wake is not refused as ended.
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	lc.notYet = 1
	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "and then this", "")
	if err != nil {
		t.Fatal(err)
	}
	if ws, _ := inst.OfTypeAbout(ctx, message.TypeWaiting, res.ID); len(ws) != 0 {
		t.Fatalf("the wake was given up on: %+v", ws)
	}
	if err := router.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); err != nil {
		t.Fatalf("no wake after the retry: %v", err)
	}
}

// S5 of the lifecycle's review: a pod of an agent under the lifecycle
// acts, in messaging, as the session it was made for and no other, even
// one of its agent's whose pod has gone.
func TestS5ALifecyclePodActsAsItsOwnSessionOnly(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life"}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, pods: map[string]string{"life-a": "sess-a", "life-b": "sess-b"}}
	s.Lifecycle = lc
	pa, pb := pod("life", "life-a"), pod("life", "life-b")
	cl.set(pa.Pod, true)
	if err := s.Present(ctx, pa, message.Presence{Session: "sess-a", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(pa.Pod, false)
	cl.set(pb.Pod, true)
	if err := s.Present(ctx, pb, message.Presence{Session: "sess-a", Kind: "headless", State: message.Busy}); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("a sibling's pod saying it is the session: %v; want forbidden", err)
	}
	if _, err := s.Send(ctx, pb, "sess-a", "owner", "from your sibling", ""); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("a sibling's pod sending as the session: %v; want forbidden", err)
	}
	if _, err := s.Send(ctx, pb, "sess-b", "owner", "from its own pod", ""); err != nil {
		t.Errorf("a session's pod sending as it: %v", err)
	}
}

// S4, as decided after the review: a message to an agent at its limit of
// sessions with a pod is made a task that waits for room, not refused;
// its sender is told so.
func TestR2ALifecycleMessageWaitsForRoom(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life"}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour, full: true}
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "life", "Fix the thing", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Detail, "waits for room") {
		t.Fatalf("the sender was told %s: %q", res.State, res.Detail)
	}
}

// R6 (ADR 0101): a message for a session whose task finished is
// a follow-up: it wakes the session; one for a session that handed the
// task over goes on to the task's latest, which is woken; one the records
// will not resume a session for (a message of the dispatcher's, another
// agent's answer) waits, and its sender is told why.
func TestR6AMessageResumesASessionWhoseTaskFinished(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{"sess-done": true, "sess-answer": true, "sess-early": true, "sess-later": true},
		finished: map[string]bool{"sess-done": true, "sess-early": true}, latest: map[string]string{"sess-early": "sess-later"},
		refuse: map[string]string{"sess-answer": "task t2 is done, and an answer does not resume its session"}, timeout: 12 * time.Hour}
	s.Lifecycle = lc
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	for _, id := range []string{"sess-done", "sess-answer", "sess-early", "sess-later"} {
		if err := s.Present(ctx, p, message.Presence{Session: id, Kind: "headless", State: message.Ended}); err != nil {
			t.Fatal(err)
		}
	}
	cl.set(p.Pod, false)
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-done", "one more thing", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lc.resumed) != 1 || lc.resumed[0] != "sess-done by owner" {
		t.Fatalf("resumed %v", lc.resumed)
	}
	st, err := inst.Explain(ctx, message.TaskPrefix+res.ID)
	if err != nil {
		t.Fatalf("the resumed session was not woken: %v (%+v)", err, res)
	}
	var payload struct{ Env map[string]string }
	json.Unmarshal(st.Spec.Payload, &payload)
	if payload.Env["TASK_LIFECYCLE"] != "wake" || payload.Env["TASK_SESSION"] != "sess-done" {
		t.Errorf("the wake: env %v", payload.Env)
	}

	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-early", "what did the first round find?", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lc.resumed) != 2 || lc.resumed[1] != "sess-later by owner" || !strings.Contains(res.Detail, "sent on to session") {
		t.Fatalf("for an earlier session: resumed %v, told %q", lc.resumed, res.Detail)
	}
	st, err = inst.Explain(ctx, message.TaskPrefix+"fwd-"+res.ID)
	if err != nil {
		t.Fatalf("the latest session was not woken: %v (%+v)", err, res)
	}
	json.Unmarshal(st.Spec.Payload, &payload)
	if payload.Env["TASK_SESSION"] != "sess-later" {
		t.Errorf("the forwarded wake: env %v", payload.Env)
	}

	res, err = s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-answer", "and you?", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Explain(ctx, message.TaskPrefix+res.ID); !errors.Is(err, dispatch.ErrNotFound) {
		t.Errorf("a session not resumed was woken: %v", err)
	}
	if !strings.Contains(res.Detail, "not resumed") || !strings.Contains(res.Detail, "an answer does not resume") {
		t.Errorf("the sender was told %q", res.Detail)
	}
}

// R6 (review M1): a wake whose pod ended before the session was handed
// its message is lost: once its task has ended, with no other wake open,
// the message is named for the runner to wake the session again; not
// while a wake runs, nor once the message is taken.
func TestR6ALostWakeIsNamed(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	res, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	wake := message.TaskPrefix + res.ID
	eventually(t, "the wake runs", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Running
	})
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 0 || !w.Open {
		t.Fatalf("a wake that runs: %+v %v", w, err)
	}
	finish(t, inst, wake+"#1", dispatch.OutcomeFailed, nil)
	eventually(t, "the wake failed", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Failed
	})
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 1 || w.Lost[0] != res.ID || w.Open {
		t.Fatalf("the lost wake's message: %+v %v", w, err)
	}
	emit(t, inst, deliveredEvent(res.ID))
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 0 || !w.Timer.IsZero() {
		t.Fatalf("a message taken is lost: %+v %v", w, err)
	}
	// A message it asked for itself at a time waits until it is sent
	// (review S2).
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if _, err := s.SendAt(ctx, p, "sess-1", "session/sess-1", "look again", at.Format(time.RFC3339), message.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if w, err := s.Waits(ctx, "sess-1"); err != nil || !w.Timer.Equal(at) {
		t.Fatalf("the timer it waits on: %+v %v", w, err)
	}
}

// A message that came while another's wake of the session was open waits
// for that wake; where the wake's pod goes after its own message was
// taken, before this one was, the message is lost as well, for the
// runner to wake the session again (ADR 0136: the
// dispatcher's note of what ended with a pod found gone, sent while that
// pod's wake was still on record as running).
func TestALostWakeLosesTheMessagesThatWaitedForIt(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	s.Lifecycle = &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)
	first, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your child has ended", "")
	if err != nil {
		t.Fatal(err)
	}
	wake := message.TaskPrefix + first.ID
	eventually(t, "the wake runs", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Running
	})
	emit(t, inst, deliveredEvent(first.ID))
	note, err := s.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", "your pod ended", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note.Detail, "already open") {
		t.Fatalf("the second message did not wait for the open wake: %+v", note)
	}
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 0 || !w.Open {
		t.Fatalf("a wake that runs: %+v %v", w, err)
	}
	finish(t, inst, wake+"#1", dispatch.OutcomeFailed, nil)
	eventually(t, "the wake failed", func() bool {
		st, err := inst.Explain(ctx, wake)
		return err == nil && st.State == dispatch.Failed
	})
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 1 || w.Lost[0] != note.ID || w.Open {
		t.Fatalf("the message that waited for the lost wake: %+v %v; want lost %s", w, err, note.ID)
	}
	// One held for another reason (no wake of its own, none it waited
	// for) is not lost.
	emit(t, inst, deliveredEvent(note.ID))
	if w, err := s.Waits(ctx, "sess-1"); err != nil || len(w.Lost) != 0 {
		t.Fatalf("a message taken is lost: %+v %v", w, err)
	}
}

// R2, one wake per session: messages routed at once for a session with no
// pod (a pod's registered commands, ended with it, each telling the
// session; on 2026-12-11 two such made two wakes and two Jobs) make one
// wake's task, whichever goroutine or dispatcher routes them: the others
// wait on that task before any Job is made, and their senders are told
// so. The look for an open task and the submit are under the session's
// lock in the database (Exclusive), not a check in one process.
func TestR2ConcurrentWakesOfASessionMakeOneTask(t *testing.T) {
	s, cl, inst, other := twoDispatchers(t)
	ctx := context.Background()
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: 12 * time.Hour}
	s.Lifecycle = lc
	s2 := &message.Service{Store: other, Cluster: cl, Log: slog.Default(), Timeout: time.Minute, Lifecycle: lc}

	p := pod("life", "life-pod-1")
	cl.set(p.Pod, true)
	if err := s.Present(ctx, p, message.Presence{Session: "sess-1", Kind: "headless", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(p.Pod, false)

	const n = 8
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)
	gate := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := s
			if i%2 == 1 {
				svc = s2
			}
			<-gate
			res, err := svc.Send(ctx, message.Caller{Owner: true}, "", "session/sess-1", fmt.Sprintf("command %d exited", i), "")
			ids[i], errs[i] = res.ID, err
		}()
	}
	close(gate)
	wg.Wait()
	var tasks, waiting []string
	for i, id := range ids {
		if errs[i] != nil {
			t.Fatalf("send %d: %v", i, errs[i])
		}
		if _, err := inst.Explain(ctx, message.TaskPrefix+id); err == nil {
			tasks = append(tasks, id)
		} else if !errors.Is(err, dispatch.ErrNotFound) {
			t.Fatal(err)
		} else {
			waiting = append(waiting, id)
		}
	}
	if len(tasks) != 1 {
		t.Fatalf("%d wakes' tasks for one session (%v); want one", len(tasks), tasks)
	}
	for _, id := range waiting {
		recs, err := inst.OfTypeAbout(ctx, message.TypeWaiting, id)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range recs {
			var w message.Wait
			json.Unmarshal(r.Data, &w)
			if w.Task == message.TaskPrefix+tasks[0] && strings.Contains(w.Reason, "by the task already open for it") {
				found = true
			}
		}
		if !found {
			t.Errorf("message %s does not wait on the one wake %s: %v", id, tasks[0], recs)
		}
	}
	recs, err := inst.OfTypeAbout(ctx, "message.task", message.SessionAddress("sess-1"))
	if err != nil || len(recs) != 1 {
		t.Errorf("wakes on record for the session: %d (%v)", len(recs), err)
	}
}

// Exclusive holds one holder at a time per key, across dispatchers on one
// database; other keys are not held up, and a wait ends with its context.
func TestExclusiveIsOneHolderAtATime(t *testing.T) {
	_, _, inst, other := twoDispatchers(t)
	ctx := context.Background()
	var mu sync.Mutex
	in, most := 0, 0
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := inst
			if i%2 == 1 {
				d = other
			}
			err := d.Exclusive(ctx, "k", func(ctx context.Context) error {
				mu.Lock()
				in++
				most = max(most, in)
				mu.Unlock()
				// What a holder does uses the pool's other connections.
				if _, err := d.Last(ctx, "", 1); err != nil {
					return err
				}
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				in--
				mu.Unlock()
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if most != 1 {
		t.Errorf("%d holders at once", most)
	}
	// Holders of more keys at once than the pool has connections (two
	// here), each using the pool as it holds: none waits on another
	// (review of ADR new-deadline-not-failure, 1).
	within, cancelAll := context.WithTimeout(ctx, 20*time.Second)
	defer cancelAll()
	started := make(chan struct{})
	var all sync.WaitGroup
	for i := range 6 {
		all.Add(1)
		go func() {
			defer all.Done()
			err := inst.Exclusive(within, fmt.Sprintf("key %d", i), func(ctx context.Context) error {
				<-started
				_, err := inst.Last(ctx, "", 1)
				return err
			})
			if err != nil {
				t.Errorf("key %d: %v", i, err)
			}
		}()
	}
	time.Sleep(200 * time.Millisecond) // all six hold their keys
	close(started)
	all.Wait()
	held := make(chan struct{})
	release := make(chan struct{})
	go inst.Exclusive(ctx, "k", func(context.Context) error { close(held); <-release; return nil })
	<-held
	if err := other.Exclusive(ctx, "another key", func(context.Context) error { return nil }); err != nil {
		t.Errorf("another key was held up: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := other.Exclusive(short, "k", func(context.Context) error { t.Error("ran while held"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a wait for a held lock ended with %v", err)
	}
	close(release)
}

// twoDispatchers is messaging's, and a second dispatcher on its database.
func twoDispatchers(t *testing.T) (*message.Service, *fakeCluster, *Dispatcher, *Dispatcher) {
	t.Helper()
	d := factory(t).(db)
	var insts []*Dispatcher
	for _, build := range []string{"b1", "b2"} {
		inst, err := OpenWith(context.Background(), d.url, newFake().config(1), build, Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(inst.Kill)
		insts = append(insts, inst)
	}
	cl := &fakeCluster{alive: map[string]bool{}, agents: map[string]message.AgentInfo{}}
	return &message.Service{Store: insts[0], Cluster: cl, Log: slog.Default(), Timeout: time.Minute}, cl, insts[0], insts[1]
}
