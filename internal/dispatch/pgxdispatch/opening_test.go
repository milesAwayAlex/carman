package pgxdispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/message"
)

// TestR2WhoOpenedASession: a session's record says who opened it (ADR
// 0091). The opener says so before the session
// starts, and the dispatcher knows who speaks by the token; the opened
// session's own harness cannot say it. The owner's word comes before a
// pod's own; an agent's session is named as that pod said, and marked as
// said; a job's session is the dispatcher's, for its task, where the pod's
// name bears that out and not otherwise; one nobody spoke of says so. The
// first opener stays when the session is opened again; who closed it is
// recorded; a session from before says "not recorded".
func TestR2WhoOpenedASession(t *testing.T) {
	s, cl, d := messaging(t)
	s.Place, s.JobName = "host", kube.JobName
	ctx := context.Background()
	c := clocked(s)
	desk, owner := pod("desk", "agent-desk-0"), message.Caller{Owner: true}
	peer := func(id string) message.Peer {
		t.Helper()
		ps, err := s.Peers(ctx, owner, time.Hour, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.Address == message.SessionAddress(id) {
				return p
			}
		}
		t.Fatalf("no peer %s", id)
		return message.Peer{}
	}
	// A session from before openers were recorded: put there as the store
	// had them, with nothing said of who opened it.
	if _, _, err := d.PutSession(ctx, message.Session{ID: "old", Agent: "desk", Name: "old", Pod: desk.Pod, PodUID: desk.PodUID, Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	cl.set(desk.Pod, true)
	if p := peer("old"); !strings.HasPrefix(p.Opened, "not recorded (opened before "+c.now().UTC().Format("2006-01-02")+")") {
		t.Errorf("a session from before: %q", p.Opened)
	}

	// The owner opens one from his machine: he says so, and then the pod's
	// own script does, a moment later. His word is the opener.
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "desk", Name: "plan", How: "carman go --new", From: "host mac, terminal ttys003"}); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Second)
	if err := s.Opening(ctx, desk, message.OpeningRequest{Name: "plan", How: "agent-open"}); err != nil {
		t.Fatal(err)
	}
	c.add(3 * time.Second)
	start(t, s, cl, desk, "s-plan", "plan", message.Idle)
	p := peer("s-plan")
	if p.OpenedBy != "the owner" || !strings.Contains(p.Opened, "carman go --new, from host mac, terminal ttys003 (as said)") || p.Reopened != "" {
		t.Errorf("opened by the owner: %q, %q", p.OpenedBy, p.Opened)
	}
	started := eventsOf(t, s, message.TypeSessionStarted)
	if !strings.Contains(started[len(started)-1], `"opened":{"by":"owner"`) {
		t.Errorf("session.started does not say who opened it: %s", started[len(started)-1])
	}

	// A session of the pod opens another: the pod is known, which session
	// of it is its own word, known to run there.
	if err := s.Opening(ctx, desk, message.OpeningRequest{Name: "side", BySession: "s-plan", How: "agent-open"}); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, desk, "s-side", "side", message.Idle)
	if p := peer("s-side"); p.OpenedBy != "desk/plan (said)" || !strings.Contains(p.Opened, "(a session of pod agent-desk-0, by its own word), agent-open") {
		t.Errorf("opened by a session: %q, %q", p.OpenedBy, p.Opened)
	}
	// A pod that names a session nobody knows there is recorded as having said so.
	if err := s.Opening(ctx, desk, message.OpeningRequest{Name: "odd", BySession: "nobody-knows", How: "agent-open"}); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, desk, "s-odd", "odd", message.Idle)
	if p := peer("s-odd"); !strings.Contains(p.Opened, "the dispatcher knew no such session there") {
		t.Errorf("opened by a session nobody knows: %q", p.Opened)
	}
	// Another agent's pod cannot say it opens a session of this agent's.
	if err := s.Opening(ctx, pod("trial", "pod-t"), message.OpeningRequest{Agent: "desk", Name: "theirs"}); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("another agent's pod opening a session of desk's: %v", err)
	}

	// Nobody said: the record says so, and where it was reported from.
	start(t, s, cl, desk, "s-hand", "hand", message.Idle)
	if p := peer("s-hand"); p.OpenedBy != "nobody said" || !strings.Contains(p.Opened, "nobody had told the dispatcher of opening it") {
		t.Errorf("opened by nobody's word: %q, %q", p.OpenedBy, p.Opened)
	}
	// An opening said long before does not count for a session that starts later.
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "desk", Name: "late", How: "carman go --new"}); err != nil {
		t.Fatal(err)
	}
	c.add(10 * time.Minute)
	start(t, s, cl, desk, "s-late", "late", message.Idle)
	if p := peer("s-late"); p.OpenedBy != "nobody said" {
		t.Errorf("an opening said ten minutes before: %q", p.OpenedBy)
	}

	// A job the dispatcher started for a task: the pod's name bears out the
	// task its harness names. One that names a task its pod is not of is
	// not believed.
	task := "message/1204-2141-6ecd484fd214"
	job := pod("trial", kube.JobName(task, 1)+"-x7k2p")
	cl.set(job.Pod, true)
	if err := s.Present(ctx, job, message.Presence{Session: "s-job", Kind: "headless", State: message.Busy, Task: task, Attempt: task + "#1"}); err != nil {
		t.Fatal(err)
	}
	if p := peer("s-job"); p.OpenedBy != "the dispatcher, for task "+task {
		t.Errorf("a job's session: %q, %q", p.OpenedBy, p.Opened)
	}
	liar := pod("trial", "some-other-pod")
	cl.set(liar.Pod, true)
	if err := s.Present(ctx, liar, message.Presence{Session: "s-liar", Kind: "headless", State: message.Busy, Task: task, Attempt: task + "#1"}); err != nil {
		t.Fatal(err)
	}
	if p := peer("s-liar"); p.OpenedBy != "nobody said" {
		t.Errorf("a session that names a task its pod is not a job of: %q", p.OpenedBy)
	}
	// On the owner's machine: started there.
	hostStart(t, s, "h-1", "proj", message.Idle)
	if p := peer("h-1"); p.OpenedBy != "the owner's machine (host)" || !strings.Contains(p.Opened, "started there") {
		t.Errorf("a session of the owner's machine: %q, %q", p.OpenedBy, p.Opened)
	}

	// The pod starts again and opens its remembered sessions: the first
	// opener stays, and who opened it again is said beside it. A session
	// from before keeps "not recorded", with who opened it again.
	again := message.Caller{Agent: "desk", Pod: "agent-desk-0", PodUID: "another-uid"}
	for _, name := range []string{"plan", "old"} {
		if err := s.Opening(ctx, again, message.OpeningRequest{Name: name, How: "the pod's start (agent-open --all)"}); err != nil {
			t.Fatal(err)
		}
	}
	cl.set(desk.Pod, false) // the pod that was is gone (the tests' cluster knows a pod by its name)
	for id, name := range map[string]string{"s-plan": "plan", "old": "old"} {
		if err := s.Present(ctx, again, message.Presence{Session: id, Name: name, Kind: "interactive", State: message.Idle}); err != nil {
			t.Fatal(err)
		}
	}
	cl.set(desk.Pod, true)
	if p := peer("s-plan"); p.OpenedBy != "the owner" || !strings.Contains(p.Reopened, "pod agent-desk-0, no session said, the pod's start (agent-open --all)") {
		t.Errorf("opened again at the pod's start: by %q, again %q", p.OpenedBy, p.Reopened)
	}
	if p := peer("old"); !strings.HasPrefix(p.Opened, "not recorded (opened before ") || !strings.Contains(p.Reopened, "the pod's start") {
		t.Errorf("a session from before, opened again: %q, again %q", p.Opened, p.Reopened)
	}
	// The same word, a busy or an idle turn, changes none of it.
	if err := s.Present(ctx, again, message.Presence{Session: "s-plan", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if p := peer("s-plan"); p.OpenedBy != "the owner" || p.Reopened == "" {
		t.Errorf("after a turn began: by %q, again %q", p.OpenedBy, p.Reopened)
	}

	// Who closed it: said by a session of the pod, recorded on the session
	// and in the log; gone when it is opened again.
	if err := s.Closing(ctx, again, message.ClosingRequest{Name: "plan", BySession: "s-side", How: "agent-open --close"}); err != nil {
		t.Fatal(err)
	}
	if p := peer("s-plan"); !strings.Contains(p.Closed, "agent-open --close") || !strings.HasPrefix(p.Closed, "desk's session s-side") && !strings.HasPrefix(p.Closed, "desk/side") {
		t.Errorf("closed: %q", p.Closed)
	}
	if closed := eventsOf(t, s, message.TypeSessionClosed); len(closed) != 1 || !strings.Contains(closed[0], `"closed":{"by":"agent/desk"`) {
		t.Errorf("session.closed: %v", closed)
	}
	if err := s.Closing(ctx, pod("trial", "pod-t"), message.ClosingRequest{Agent: "desk", Name: "plan"}); !errors.Is(err, message.ErrForbidden) {
		t.Errorf("another agent's pod closing a session of desk's: %v", err)
	}
	if err := s.Closing(ctx, owner, message.ClosingRequest{Agent: "desk", Name: "nowhere"}); !errors.Is(err, message.ErrUnknown) {
		t.Errorf("closing a session nobody knows: %v", err)
	}
	if err := s.Present(ctx, again, message.Presence{Session: "s-plan", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	c.add(time.Second)
	if err := s.Opening(ctx, owner, message.OpeningRequest{Session: "s-plan", How: "carman go (opened again)"}); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, again, "s-plan", "plan", message.Idle)
	if p := peer("s-plan"); p.Closed != "" || p.OpenedBy != "the owner" || !strings.Contains(p.Reopened, "the owner, carman go (opened again)") {
		t.Errorf("opened again by the owner after it was closed: closed %q, by %q, again %q", p.Closed, p.OpenedBy, p.Reopened)
	}
}

// TestR2AWordOfOpeningIsUsedOnce (ADR 0091): a word
// of opening is of one start. It is not put on a later start of the same
// session, nor on another session of the name; a person's word goes
// before a pod's only where the two were said within a moment; which
// session of a pod spoke is marked as said and is no more than the pod's
// word; a session whose record was forgotten says that its first opener
// is no longer on record; and a closing leaves what the session's harness
// last said, and when it was heard from, as they were.
func TestR2AWordOfOpeningIsUsedOnce(t *testing.T) {
	s, cl, d := messaging(t)
	ctx := context.Background()
	c := clocked(s)
	desk, owner := pod("desk", "agent-desk-0"), message.Caller{Owner: true}
	peer := func(id string) message.Peer {
		t.Helper()
		ps, err := s.Peers(ctx, owner, time.Hour, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.Address == message.SessionAddress(id) {
				return p
			}
		}
		t.Fatalf("no peer %s", id)
		return message.Peer{}
	}
	say := func(c message.Caller, r message.OpeningRequest) {
		t.Helper()
		if err := s.Opening(ctx, c, r); err != nil {
			t.Fatal(err)
		}
	}
	end := func(id string) {
		t.Helper()
		if err := s.Present(ctx, desk, message.Presence{Session: id, State: message.Ended}); err != nil {
			t.Fatal(err)
		}
	}

	// The owner opens plan; it ends; two minutes later the pod's watcher
	// says it opens it again, and it starts: opened again by the watcher.
	say(owner, message.OpeningRequest{Agent: "desk", Name: "plan", How: "carman go --new"})
	c.add(3 * time.Second)
	start(t, s, cl, desk, "s-plan", "plan", message.Idle)
	c.add(time.Minute)
	end("s-plan")
	c.add(time.Minute)
	say(desk, message.OpeningRequest{Name: "plan", How: "opened again by the pod's watcher, for a message"})
	c.add(2 * time.Second)
	start(t, s, cl, desk, "s-plan", "plan", message.Idle)
	if p := peer("s-plan"); p.OpenedBy != "the owner" || !strings.HasPrefix(p.Reopened, "pod agent-desk-0, no session said, opened again by the pod's watcher, for a message") {
		t.Errorf("opened again by the watcher two minutes after the owner opened it: by %q, again %q", p.OpenedBy, p.Reopened)
	}
	// And started again by hand a minute later, nobody saying anything:
	// neither word is put on it.
	c.add(30 * time.Second)
	end("s-plan")
	c.add(30 * time.Second)
	start(t, s, cl, desk, "s-plan", "plan", message.Idle)
	if p := peer("s-plan"); p.OpenedBy != "the owner" || !strings.HasPrefix(p.Reopened, "nobody said") {
		t.Errorf("started again by hand: by %q, again %q", p.OpenedBy, p.Reopened)
	}

	// The owner opens twin; a second session of that name is started by
	// hand two minutes later: nobody said.
	say(owner, message.OpeningRequest{Agent: "desk", Name: "twin", How: "carman go --new"})
	start(t, s, cl, desk, "s-twin-1", "twin", message.Idle)
	c.add(2 * time.Minute)
	start(t, s, cl, desk, "s-twin-2", "twin", message.Idle)
	if p := peer("s-twin-1"); p.OpenedBy != "the owner" {
		t.Errorf("the first session of the name: %q", p.OpenedBy)
	}
	if p := peer("s-twin-2"); p.OpenedBy != "nobody said" {
		t.Errorf("a second session of the name, started by hand two minutes later: %q (%s)", p.OpenedBy, p.Opened)
	}

	// A person's word goes first only beside one said within a moment: a
	// minute before the pod's own word it is of something else.
	say(owner, message.OpeningRequest{Agent: "desk", Name: "slow", How: "carman go --new"})
	c.add(time.Minute)
	say(desk, message.OpeningRequest{Name: "slow", How: "the pod's start (agent-open --all)"})
	c.add(time.Second)
	start(t, s, cl, desk, "s-slow", "slow", message.Idle)
	if p := peer("s-slow"); !strings.HasPrefix(p.OpenedBy, "pod agent-desk-0") {
		t.Errorf("the owner's word a minute before the pod's: %q", p.OpenedBy)
	}

	// Which session of a pod spoke is the pod's word: marked as said in the
	// short form, and no more than the pod's own word said after it.
	start(t, s, cl, desk, "s-honest", "honest", message.Idle)
	say(desk, message.OpeningRequest{Name: "third", BySession: "s-honest", How: "agent-open"})
	start(t, s, cl, desk, "s-third", "third", message.Idle)
	if p := peer("s-third"); p.OpenedBy != "desk/honest (said)" || !strings.Contains(p.Opened, "by its own word") || strings.Contains(p.Opened, "(said) (") {
		t.Errorf("a session named by the pod: %q, %q", p.OpenedBy, p.Opened)
	}
	say(desk, message.OpeningRequest{Name: "fourth", BySession: "s-honest", How: "agent-open"})
	c.add(2 * time.Second)
	say(desk, message.OpeningRequest{Name: "fourth", How: "opened again by the pod's watcher, for a message"})
	start(t, s, cl, desk, "s-fourth", "fourth", message.Idle)
	if p := peer("s-fourth"); !strings.HasPrefix(p.OpenedBy, "pod agent-desk-0") {
		t.Errorf("a said word before the pod's own: %q", p.OpenedBy)
	}

	// A name that is none is refused: it would go into the event's id.
	for _, name := range []string{"a/b", "two words", strings.Repeat("x", 129)} {
		if err := s.Opening(ctx, desk, message.OpeningRequest{Name: name}); !errors.Is(err, message.ErrInvalid) {
			t.Errorf("opening a session named %q: %v", name, err)
		}
	}

	// A closing changes neither what the session's harness last said nor
	// when it was heard from.
	if err := s.Present(ctx, desk, message.Presence{Session: "s-third", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := d.GetSession(ctx, "s-third")
	time.Sleep(20 * time.Millisecond)
	if err := s.Closing(ctx, desk, message.ClosingRequest{Name: "third", BySession: "s-honest", How: "agent-open --forget"}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := d.GetSession(ctx, "s-third")
	if !after.Seen.Equal(before.Seen) || after.State != message.Busy || after.Closed == nil || !strings.Contains(peer("s-third").Closed, "agent-open --forget") {
		t.Errorf("after a closing: heard from %s (before: %s), state %s, closed %+v", after.Seen, before.Seen, after.State, after.Closed)
	}

	// The record is forgotten (not heard from for the time records are
	// kept), and the conversation is opened again: who opened it again is
	// said, and that its first opener is no longer on record.
	if err := d.ForgetSessions(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	c.add(time.Minute)
	say(desk, message.OpeningRequest{Name: "plan", How: "the pod's start (agent-open --all)"})
	cl.set(desk.Pod, true)
	if err := s.Present(ctx, desk, message.Presence{Session: "s-plan", Name: "plan", Kind: "interactive", State: message.Idle, Resumed: true}); err != nil {
		t.Fatal(err)
	}
	if p := peer("s-plan"); p.OpenedBy != "no longer on record" || !strings.HasPrefix(p.Opened, "no longer on record (") || !strings.Contains(p.Reopened, "the pod's start (agent-open --all)") {
		t.Errorf("after its record was forgotten: by %q (%s), again %q", p.OpenedBy, p.Opened, p.Reopened)
	}
}

// TestR2ASessionsPodAsksWhoOpenedItsStart: a session's own pod asks who
// opened the session's present start (ADR 0097),
// which memory relies on to take the owner's words from the dreamer. A
// job's conversation, run for a task, is the dispatcher's; resumed by the
// owner in a pod of its own, it is the owner's, asked from that pod. The
// job's old pod, another agent's pod, the meter and the owner's machine
// are not told; an ended or closed session is not running; the owner may
// ask of any.
func TestR2ASessionsPodAsksWhoOpenedItsStart(t *testing.T) {
	s, cl, _ := messaging(t)
	s.JobName = kube.JobName
	ctx := context.Background()
	c := clocked(s)
	task := "trial@2026-12-05T10:17:00Z"
	job := pod("trial", kube.JobName(task, 1)+"-fmsbf")
	cl.set(job.Pod, true)
	if err := s.Present(ctx, job, message.Presence{Session: "conv-1", Kind: "headless", State: message.Busy, Task: task, Attempt: task + "#1"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.StartOf(ctx, job, "conv-1")
	if err != nil || got.By != "dispatcher" || !got.Running || got.Agent != "trial" || !strings.Contains(got.Words, "for task "+task) {
		t.Errorf("a scheduled run's conversation, asked by its job's pod: %+v, %v", got, err)
	}
	if err := s.Present(ctx, job, message.Presence{Session: "conv-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.StartOf(ctx, job, "conv-1"); err != nil || got.Running {
		t.Errorf("an ended conversation: %+v, %v", got, err)
	}

	// The owner resumes it in a pod of its own: he says so first.
	c.add(12 * time.Hour)
	if err := s.Opening(ctx, message.Caller{Owner: true}, message.OpeningRequest{Agent: "trial", Session: "conv-1", How: "scripts/deploy.sh agent resume, in a pod of its own", From: "host mac"}); err != nil {
		t.Fatal(err)
	}
	resumed := pod("trial", "resume-trial-conv-1-224709-c5jfs")
	start(t, s, cl, resumed, "conv-1", "resumed", message.Idle)
	got, err = s.StartOf(ctx, resumed, "conv-1")
	if err != nil || got.By != message.Owner || !got.Running || got.How != "scripts/deploy.sh agent resume, in a pod of its own" || !strings.HasPrefix(got.Words, "the owner") {
		t.Errorf("the conversation the owner resumed, asked by its pod: %+v, %v", got, err)
	}
	if got, err := s.StartOf(ctx, message.Caller{Owner: true}, "conv-1"); err != nil || got.By != message.Owner {
		t.Errorf("the owner asking: %+v, %v", got, err)
	}
	// Not told: the job's old pod, another agent's pod, the meter, the
	// owner's machine; nor of a session nobody knows.
	for what, who := range map[string]message.Caller{
		"the job's old pod":   job,
		"another agent's pod": pod("desk", "agent-desk-0"),
		"the meter":           {Meter: true, Pod: "egress-0"},
		"the owner's machine": {Host: true, Agent: "host"},
	} {
		if got, err := s.StartOf(ctx, who, "conv-1"); err == nil {
			t.Errorf("%s was told: %+v", what, got)
		}
	}
	if _, err := s.StartOf(ctx, resumed, "nobody"); !errors.Is(err, message.ErrUnknown) {
		t.Errorf("a session nobody knows: %v", err)
	}
	if _, err := s.StartOf(ctx, resumed, "not a word!"); !errors.Is(err, message.ErrInvalid) {
		t.Errorf("a session's id that is none: %v", err)
	}

	// Started again in its pod with nobody saying so: no longer the owner's start.
	if err := s.Present(ctx, resumed, message.Presence{Session: "conv-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	c.add(10 * time.Minute)
	start(t, s, cl, resumed, "conv-1", "resumed", message.Idle)
	if got, err := s.StartOf(ctx, resumed, "conv-1"); err != nil || got.By != "" || !got.Running {
		t.Errorf("started again by nobody's word: %+v, %v", got, err)
	}
	// Closed: not running, whatever its harness last said.
	if err := s.Closing(ctx, resumed, message.ClosingRequest{Session: "conv-1", How: "agent-open --close"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.StartOf(ctx, resumed, "conv-1"); err != nil || got.Running {
		t.Errorf("a closed session: %+v, %v", got, err)
	}
}

// TestR2ARunForAMessageTakesNoOwnersWord: the owner says he resumes a
// conversation, and within the word's five minutes a job the dispatcher
// started for a message takes the conversation up first (ADR
// 0097, found in review). That start is the
// dispatcher's, for its task; the owner's word, naming the Job he opens it
// in, is taken by the start in that Job's pod, once, and by no start
// elsewhere.
func TestR2ARunForAMessageTakesNoOwnersWord(t *testing.T) {
	s, cl, _ := messaging(t)
	s.JobName = kube.JobName
	ctx := context.Background()
	c := clocked(s)
	owner := message.Caller{Owner: true}
	task := "trial@2026-12-05T10:17:00Z"
	job := pod("trial", kube.JobName(task, 1)+"-fmsbf")
	cl.set(job.Pod, true)
	if err := s.Present(ctx, job, message.Presence{Session: "conv-1", Kind: "headless", State: message.Busy, Task: task, Attempt: task + "#1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Present(ctx, job, message.Presence{Session: "conv-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	runFor := func(mtask, suffix string) message.Caller {
		t.Helper()
		mjob := pod("trial", kube.JobName(mtask, 1)+"-"+suffix)
		cl.set(mjob.Pod, true)
		if err := s.Present(ctx, mjob, message.Presence{Session: "conv-1", Kind: "headless", State: message.Busy, Task: mtask, Attempt: mtask + "#1", Resumed: true}); err != nil {
			t.Fatal(err)
		}
		return mjob
	}
	end := func(who message.Caller) {
		t.Helper()
		if err := s.Present(ctx, who, message.Presence{Session: "conv-1", State: message.Ended}); err != nil {
			t.Fatal(err)
		}
	}

	// A word that names no pod (a resume from before), and a run for a
	// message first: the run's start is the dispatcher's.
	c.add(12 * time.Hour)
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "trial", Session: "conv-1", How: "scripts/deploy.sh agent resume, in a pod of its own"}); err != nil {
		t.Fatal(err)
	}
	c.add(30 * time.Second)
	mjob := runFor("message/1206-0300-aaaa", "q8x2z")
	if got, err := s.StartOf(ctx, mjob, "conv-1"); err != nil || got.By != "dispatcher" || !strings.Contains(got.Words, "for task message/1206-0300-aaaa") {
		t.Errorf("a run for a message, after the owner's word: %+v, %v", got, err)
	}
	end(mjob)

	// The word names the Job: the run for a message is the dispatcher's, and
	// the owner's resume pod, starting after it, is his.
	c.add(time.Hour)
	resumeJob := "resume-trial-conv-1-224709"
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "trial", Session: "conv-1", InPod: resumeJob, How: "scripts/deploy.sh agent resume, in a pod of its own"}); err != nil {
		t.Fatal(err)
	}
	c.add(30 * time.Second)
	mjob = runFor("message/1206-0400-bbbb", "z9y8x")
	if got, err := s.StartOf(ctx, mjob, "conv-1"); err != nil || got.By != "dispatcher" {
		t.Errorf("a run for a message, before the owner's resume pod: %+v, %v", got, err)
	}
	end(mjob)
	c.add(30 * time.Second)
	// A pod of another name takes no word that names a Job.
	other := pod("trial", "resume-trial-conv-1-999999-abcde")
	start(t, s, cl, other, "conv-1", "resumed", message.Idle)
	if got, err := s.StartOf(ctx, other, "conv-1"); err != nil || got.By != "" {
		t.Errorf("a start in a pod the word does not name: %+v, %v", got, err)
	}
	end(other)
	resumed := pod("trial", resumeJob+"-c5jfs")
	start(t, s, cl, resumed, "conv-1", "resumed", message.Idle)
	if got, err := s.StartOf(ctx, resumed, "conv-1"); err != nil || got.By != message.Owner || !got.Running {
		t.Errorf("the owner's resume pod, after a run for a message: %+v, %v", got, err)
	}
	// Once: started again in that pod, nobody saying so, it is not his.
	end(resumed)
	c.add(time.Minute)
	start(t, s, cl, resumed, "conv-1", "resumed", message.Idle)
	if got, err := s.StartOf(ctx, resumed, "conv-1"); err != nil || got.By != "" {
		t.Errorf("started again in the pod the word named: %+v, %v", got, err)
	}
	// A name for the pod that is no pod's is refused.
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "trial", Session: "conv-1", InPod: "no pod/name"}); !errors.Is(err, message.ErrInvalid) {
		t.Errorf("a pod's name that is none: %v", err)
	}
}

// TestR6AttachedLifecycleSessionIsTheOwnersStart: the owner goes into a
// lifecycle session (ADR new-session-attach). Its pod is a
// Job the dispatcher started for a task: the supervisor's headless start
// there is the dispatcher's, for that task. The owner's word names the pod;
// the harness opened at his terminal there (the session's kind changing in
// the same pod) is a start of its own, and his: memory's check of ADR 0097
// passes. Once he has left, the headless start after it is the
// dispatcher's again. A scheduled run's pod, with his word for another
// pod, and an interactive start with no word, are not his.
func TestR6AttachedLifecycleSessionIsTheOwnersStart(t *testing.T) {
	s, cl, _ := messaging(t)
	s.JobName = kube.JobName
	ctx := context.Background()
	c := clocked(s)
	owner := message.Caller{Owner: true}
	headless := func(who message.Caller, task string) {
		t.Helper()
		if err := s.Present(ctx, who, message.Presence{Session: "life-1", Kind: "headless", State: message.Idle, Task: task, Attempt: task + "#1"}); err != nil {
			t.Fatal(err)
		}
	}
	interactive := func(who message.Caller, task string) {
		t.Helper()
		if err := s.Present(ctx, who, message.Presence{Session: "life-1", Kind: "interactive", State: message.Idle, Task: task, Attempt: task + "#1", Resumed: true}); err != nil {
			t.Fatal(err)
		}
	}
	by := func(who message.Caller) message.ThisStart {
		t.Helper()
		got, err := s.StartOf(ctx, who, "life-1")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// A scheduled run's session: its pod's start is the dispatcher's.
	sched := "lifecycle-start/life-1"
	spod := pod("dreamer", kube.JobName(sched, 1)+"-a1b2c")
	cl.set(spod.Pod, true)
	headless(spod, sched)
	if got := by(spod); got.By != "dispatcher" || !strings.Contains(got.Words, "for task "+sched) {
		t.Errorf("a scheduled run's start: %+v", got)
	}
	// His word for another pod, and an interactive start with none, are not his.
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "dreamer", Session: "life-1", InPod: "some-other-pod", How: "carman go"}); err != nil {
		t.Fatal(err)
	}
	interactive(spod, sched)
	if got := by(spod); got.By != "" || got.By == message.Owner {
		t.Errorf("an interactive start his word does not name: %+v", got)
	}
	if err := s.Present(ctx, spod, message.Presence{Session: "life-1", State: message.Ended}); err != nil {
		t.Fatal(err)
	}

	// Woken for him: the supervisor's headless start is the dispatcher's.
	c.add(time.Hour)
	wake := "lifecycle-attach/life-1/1765000000"
	apod := pod("dreamer", kube.JobName(wake, 1)+"-q8x2z")
	cl.set(apod.Pod, true)
	headless(apod, wake)
	if got := by(apod); got.By != "dispatcher" {
		t.Errorf("the pod woken for him, before he is in: %+v", got)
	}
	// His word names the pod itself; the harness at his terminal is his.
	c.add(5 * time.Second)
	if err := s.Opening(ctx, owner, message.OpeningRequest{Agent: "dreamer", Session: "life-1", InPod: apod.Pod, How: "carman go: attached to a lifecycle session", From: "host mac"}); err != nil {
		t.Fatal(err)
	}
	// He waits at his terminal while a headless turn runs, longer than an
	// opening waits elsewhere: a word for one pod lasts as long as the pod.
	if err := s.Present(ctx, apod, message.Presence{Session: "life-1", Kind: "headless", State: message.Busy, Task: wake, Attempt: wake + "#1"}); err != nil {
		t.Fatal(err)
	}
	c.add(20 * time.Minute)
	headless(apod, wake)
	interactive(apod, wake)
	if got := by(apod); got.By != message.Owner || !got.Running || got.How != "carman go: attached to a lifecycle session" {
		t.Errorf("the harness at his terminal, in the pod his word names: %+v", got)
	}
	started := eventsOf(t, s, message.TypeSessionStarted)
	if !strings.Contains(started[len(started)-1], `"opened":{"by":"owner"`) && !strings.Contains(started[len(started)-1], `"reopened":{"by":"owner"`) {
		t.Errorf("the start at his terminal is not in session.started: %s", started[len(started)-1])
	}
	// A turn of it there is no new start.
	if err := s.Present(ctx, apod, message.Presence{Session: "life-1", Kind: "interactive", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	if got := by(apod); got.By != message.Owner {
		t.Errorf("a turn at his terminal: %+v", got)
	}
	// He left: headless again, the dispatcher's; the same word is not taken again.
	c.add(10 * time.Minute)
	headless(apod, wake)
	if got := by(apod); got.By != "dispatcher" {
		t.Errorf("after he left: %+v", got)
	}
	interactive(apod, wake)
	if got := by(apod); got.By == message.Owner {
		t.Errorf("his word was taken twice: %+v", got)
	}
}
