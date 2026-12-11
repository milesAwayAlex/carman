package pgxdispatch

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/message"
)

// What `peers` lists: who is worth writing to, and what a message does.

func peers(t *testing.T, s *message.Service, c message.Caller, all bool) map[string]message.Peer {
	t.Helper()
	ps, err := s.Peers(context.Background(), c, time.Hour, all)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]message.Peer{}
	for _, p := range ps {
		out[p.Address] = p
	}
	return out
}

// run is one run of an agent in a pod of its own, which has ended.
func run(t *testing.T, s *message.Service, cl *fakeCluster, agent, session, name string) {
	t.Helper()
	p := pod(agent, "pod-"+session)
	start(t, s, cl, p, session, name, message.Busy)
	cl.set(p.Pod, false)
}

// TestR2PeersFinishedRunsDoNotCrowd: running sessions are listed, first;
// of those not running only the latest of each agent and name, or one a
// message was exchanged with; --all lists every one.
func TestR2PeersFinishedRunsDoNotCrowd(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	run(t, s, cl, "trial", "run-1", "")
	run(t, s, cl, "trial", "run-2", "")
	run(t, s, cl, "trial", "run-3", "")
	run(t, s, cl, "trial", "old-alpha", "alpha")
	start(t, s, cl, pod("trial", "pod-live"), "live", "beta", message.Busy)
	run(t, s, cl, "trial", "run-4", "")
	if res, err := s.Send(ctx, owner, "", "session/run-1", "how did it go?", ""); err != nil || res.State == "refused" {
		t.Fatalf("a message to an old run: %+v, %v", res, err)
	}

	got := peers(t, s, owner, false)
	for _, want := range []string{"session/live", "session/run-4", "session/old-alpha", "session/run-1"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s is not listed", want)
		}
	}
	for _, hidden := range []string{"session/run-2", "session/run-3"} {
		if _, ok := got[hidden]; ok {
			t.Errorf("%s, an older finished run nobody wrote to, is listed", hidden)
		}
	}
	ps, err := s.Peers(ctx, owner, time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, p := range ps {
		if p.Kind == "session" {
			order = append(order, p.Address)
		}
	}
	if len(order) == 0 || order[0] != "session/live" || !got["session/live"].Running {
		t.Errorf("running sessions first: %v", order)
	}
	if len(order) > 1 && order[1] != "session/run-4" {
		t.Errorf("then the one seen last: %v", order)
	}
	if every := peers(t, s, owner, true); len(every) != len(got)+2 {
		t.Errorf("all lists %d peers, want %d", len(every), len(got)+2)
	}
}

// TestR2PeersAgentsGone: an agent the cluster does not define is listed
// only while a session of it that the list shows runs; its finished
// sessions are not listed, for a message reaches nobody there.
func TestR2PeersAgentsGone(t *testing.T) {
	s, cl, _ := messaging(t)
	owner := message.Caller{Owner: true}
	run(t, s, cl, "trial-old", "gone-1", "x")
	start(t, s, cl, pod("trial-e", "pod-e"), "e-1", "y", message.Idle)

	got := peers(t, s, owner, false)
	if _, ok := got["agent/trial-old"]; ok {
		t.Errorf("an agent the cluster does not define, with nothing running, is listed")
	}
	if _, ok := got["session/gone-1"]; ok {
		t.Errorf("a finished session of an agent that is gone is listed")
	}
	if _, ok := got["agent/trial-e"]; !ok {
		t.Errorf("an agent with an interactive session running is not listed")
	}
	cl.set("pod-e", false)
	if _, ok := peers(t, s, owner, false)["agent/trial-e"]; ok {
		t.Errorf("an agent that is gone is listed once its session has stopped")
	}
	// Agents the cluster defines are listed whether or not they ran.
	for _, a := range []string{"agent/trial", "agent/slow", "agent/desk"} {
		if _, ok := got[a]; !ok {
			t.Errorf("%s is not listed", a)
		}
	}
	// A standing agent says so, with or without a session: a session can
	// be opened in its pod (ADR 0057). An agent of jobs does not.
	if !got["agent/desk"].Standing || got["agent/trial"].Standing || got["agent/trial-e"].Standing {
		t.Errorf("which agents are standing: desk %v, trial %v, trial-e %v", got["agent/desk"].Standing, got["agent/trial"].Standing, got["agent/trial-e"].Standing)
	}
}

// TestR2PeersPlaceIsNoAgent: the owner's machine is a place, not an agent
// a message starts; its sessions are listed, by their durable address.
func TestR2PeersPlaceIsNoAgent(t *testing.T) {
	s, _, _ := messaging(t)
	s.Place = "host"
	ctx := context.Background()
	hostStart(t, s, "h-old", "proj", message.Busy)
	if err := s.Present(ctx, host, message.Presence{Session: "h-old", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	hostStart(t, s, "h-1", "proj", message.Busy)
	hostStart(t, s, "h-2", "other", message.Busy)
	if err := s.Present(ctx, host, message.Presence{Session: "h-2", State: message.Ended}); err != nil {
		t.Fatal(err)
	}

	got := peers(t, s, message.Caller{Owner: true}, false)
	if _, ok := got["agent/host"]; ok {
		t.Errorf("the place is listed as an agent")
	}
	if p := got["session/h-1"]; p.Named != "host/proj" || !p.Running {
		t.Errorf("the running session there: %+v", p)
	}
	if p, ok := got["session/h-2"]; !ok || p.Named != "host/other" || p.Running {
		t.Errorf("the latest of its name, not running: %+v", p)
	}
	if _, ok := got["session/h-old"]; ok {
		t.Errorf("an earlier session of a name a later one has is listed")
	}
}

// TestR2PeersNamedAddress: a session that its name reaches is listed with
// AGENT/NAME, which resolves to it, as its short id does; an earlier one
// of the same name is not reached by the name and does not carry it.
func TestR2PeersNamedAddress(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	run(t, s, cl, "desk", "0aaa1111-old", "paris-vpn")
	if _, err := s.Send(ctx, owner, "", "session/0aaa1111-old", "still there?", ""); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, pod("desk", "pod-d"), "0bbb2222-new", "paris-vpn", message.Idle)

	got := peers(t, s, owner, false)
	p := got["session/0bbb2222-new"]
	if p.Named != "desk/paris-vpn" {
		t.Fatalf("the session its name reaches: %+v", p)
	}
	for _, given := range []string{p.Named, "session/0bbb2222"} {
		if to, err := s.Resolve(ctx, given); err != nil || to != p.Address {
			t.Errorf("Resolve(%q) = %q, %v; want %s", given, to, err, p.Address)
		}
	}
	if old, ok := got["session/0aaa1111-old"]; !ok || old.Named != "" {
		t.Errorf("the earlier session, written to: %+v, listed %v", old, ok)
	}
}

// TestR2PeersRoutineNobodyWritesTo: an agent with no job to start and no
// session a person works in (a routine's headless runs) is not listed: a
// message to it would reach nobody.
func TestR2PeersRoutineNobodyWritesTo(t *testing.T) {
	s, cl, _ := messaging(t)
	owner := message.Caller{Owner: true}
	cl.agents["reading"] = message.AgentInfo{Name: "reading"}
	p := pod("usage", "pod-u")
	cl.set(p.Pod, true)
	if err := s.Present(context.Background(), p, message.Presence{Session: "u-1", Kind: "headless", State: message.Busy}); err != nil {
		t.Fatal(err)
	}
	got := peers(t, s, owner, false)
	if _, ok := got["agent/usage"]; ok {
		t.Errorf("an agent whose runs take no messages is listed")
	}
	if _, ok := got["agent/reading"]; ok {
		t.Errorf("a defined agent with neither a job nor a standing pod is listed")
	}
	if _, ok := got["session/u-1"]; !ok {
		t.Errorf("a running session is not listed")
	}
	cl.set(p.Pod, false)
	if _, ok := peers(t, s, owner, false)["session/u-1"]; ok {
		t.Errorf("a finished run of an agent the cluster does not define is listed")
	}
}

// TestR2PeersSayWhatWaitsOnTheOwner: for going to a session (ADR 0057), a
// peer says its pod, how it runs, whether its agent is a standing one,
// and, to the owner and the owner's machine only, how many messages it
// sent the owner that he has not read.
func TestR2PeersSayWhatWaitsOnTheOwner(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "s-asks", "vpn", message.Idle)
	start(t, s, cl, d, "s-quiet", "notes", message.Idle)
	for _, body := range []string{"which one?", "and this?"} {
		if _, err := s.Send(ctx, d, "s-asks", "owner", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	owner := message.Caller{Owner: true}
	got := peers(t, s, owner, false)
	if p := got["session/s-asks"]; p.ForOwner != 2 || p.Pod != "pod-d" || p.Mode != "interactive" {
		t.Errorf("a session with two messages for the owner: %+v", p)
	}
	if p := got["session/s-quiet"]; p.ForOwner != 0 {
		t.Errorf("a session with none: %+v", p)
	}
	if p := peers(t, s, message.Caller{Host: true, Agent: "host"}, false)["session/s-asks"]; p.ForOwner != 2 {
		t.Errorf("as the owner's machine sees it: %+v", p)
	}
	if p := peers(t, s, pod("other", "pod-o"), false)["session/s-asks"]; p.ForOwner != 0 {
		t.Errorf("another agent is told what waits on the owner: %+v", p)
	}
	// Read, it no longer waits.
	in, err := s.Inbox(ctx, owner, "", "")
	if err != nil || len(in) != 2 {
		t.Fatalf("the owner's inbox: %d, %v", len(in), err)
	}
	if _, err := s.Read(ctx, owner, "", []string{in[0].ID, in[1].ID}); err != nil {
		t.Fatal(err)
	}
	if p := peers(t, s, owner, false)["session/s-asks"]; p.ForOwner != 0 {
		t.Errorf("after the owner read them: %+v", p)
	}
}

// TestR2PeersSayWhatTheOwnerHasNotSeen: an idle session says when it went
// idle, and when the owner last went to it, to the owner and his machine;
// the time it went idle is kept while it stays idle, and begins again
// after a turn. A visit is the owner's to record, of a session there is.
func TestR2PeersSayWhatTheOwnerHasNotSeen(t *testing.T) {
	s, cl, _ := messaging(t)
	s.Place = "host"
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "seen-1", "a", message.Busy)
	start(t, s, cl, d, "busy-1", "b", message.Busy)
	start(t, s, cl, d, "seen-1", "a", message.Idle)
	first := peers(t, s, owner, false)["session/seen-1"]
	if first.IdleSince.IsZero() || !first.Visited.IsZero() {
		t.Fatalf("idle and never gone to: %+v", first)
	}
	if b := peers(t, s, owner, false)["session/busy-1"]; !b.IdleSince.IsZero() {
		t.Errorf("a busy session says it went idle: %+v", b)
	}
	// Idle again with no turn between: the same moment.
	time.Sleep(5 * time.Millisecond)
	start(t, s, cl, d, "seen-1", "a", message.Idle)
	if again := peers(t, s, owner, false)["session/seen-1"]; !again.IdleSince.Equal(first.IdleSince) {
		t.Errorf("idle since %s, then %s with no turn between", first.IdleSince, again.IdleSince)
	}
	if err := s.Visit(ctx, owner, "seen-1"); err != nil {
		t.Fatal(err)
	}
	seen := peers(t, s, owner, false)["session/seen-1"]
	if !seen.Visited.After(seen.IdleSince) {
		t.Errorf("gone to after it went idle: idle %s, visited %s", seen.IdleSince, seen.Visited)
	}
	// The owner's machine reads it too; an agent's pod does not.
	if h := peers(t, s, host, false)["session/seen-1"]; h.Visited.IsZero() || h.IdleSince.IsZero() {
		t.Errorf("the owner's machine is not told: %+v", h)
	}
	if a := peers(t, s, d, false)["session/seen-1"]; !a.Visited.IsZero() || !a.IdleSince.IsZero() {
		t.Errorf("an agent's pod is told when the owner looked: %+v", a)
	}
	// Another turn, finished after the visit.
	time.Sleep(5 * time.Millisecond)
	start(t, s, cl, d, "seen-1", "a", message.Busy)
	start(t, s, cl, d, "seen-1", "a", message.Idle)
	if later := peers(t, s, owner, false)["session/seen-1"]; !later.IdleSince.After(later.Visited) {
		t.Errorf("a turn finished after the visit: idle %s, visited %s", later.IdleSince, later.Visited)
	}
	for _, c := range []message.Caller{host, d} {
		if err := s.Visit(ctx, c, "seen-1"); err == nil {
			t.Errorf("%+v records a visit", c)
		}
	}
	if err := s.Visit(ctx, owner, "no-such"); err == nil {
		t.Error("a visit to a session there is not")
	}
}

// TestR2PeersCountEveryUnread: what a session sent the owner that he has
// not read is counted among all his unread messages, however many older
// ones there are (it was counted among the oldest 200).
func TestR2PeersCountEveryUnread(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	old := pod("trial", "pod-old")
	start(t, s, cl, old, "old-1", "", message.Busy)
	for i := 0; i < 201; i++ {
		if _, err := s.Send(ctx, old, "old-1", "owner", "an old notice", ""); err != nil {
			t.Fatal(err)
		}
	}
	d := pod("desk", "pod-d")
	start(t, s, cl, d, "today-1", "a", message.Idle)
	res, err := s.Send(ctx, d, "today-1", "owner", "done, and a question", "")
	if err != nil {
		t.Fatal(err)
	}
	got := peers(t, s, owner, false)
	if got["session/today-1"].ForOwner != 1 || got["session/old-1"].ForOwner != 201 {
		t.Errorf("unread for the owner: today's %d, the old one's %d; want 1 and 201", got["session/today-1"].ForOwner, got["session/old-1"].ForOwner)
	}
	// His inbox gives the latest, so today's is in it; and one sender's
	// alone, however much else is unread.
	in, err := s.Inbox(ctx, owner, "", "")
	if err != nil || len(in) != 200 || in[len(in)-1].ID != res.ID {
		t.Errorf("the inbox: %d, the last %v, %v; want the latest 200, today's last", len(in), in[len(in)-1].ID, err)
	}
	if in, err := s.Inbox(ctx, owner, "", "session/today-1"); err != nil || len(in) != 1 || in[0].ID != res.ID {
		t.Errorf("the inbox of one sender: %+v, %v", in, err)
	}
	if _, err := s.Read(ctx, owner, "", []string{res.ID}); err != nil {
		t.Fatal(err)
	}
	if n := peers(t, s, owner, false)["session/today-1"].ForOwner; n != 0 {
		t.Errorf("after it is read: %d", n)
	}
}

// TestR10PeersKeepAnOpenConversation (ADR 0118): the latest session of
// an owner's open conversation is listed however long ago it was seen,
// and not forgotten with the sessions past their retention; another
// session as old is neither.
func TestR10PeersKeepAnOpenConversation(t *testing.T) {
	s, cl, _ := messaging(t)
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	router := &message.Router{Service: s, Logger: slog.Default()}
	for _, r := range [][2]string{{"plan-1", "plan"}, {"plan-2", "plan"}, {"other-1", "other"}} {
		run(t, s, cl, "trial", r[0], r[1])
		// Its end is recorded before the next runs, as it is when they
		// are apart.
		if err := router.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	s.Kept = func(context.Context) (map[[2]string]bool, error) {
		return map[[2]string]bool{{"trial", "plan"}: true}, nil
	}
	later := time.Now().Add(3 * time.Hour)
	s.Now = func() time.Time { return later }
	got := peers(t, s, owner, false)
	if p, ok := got["session/plan-2"]; !ok || p.Named != "trial/plan" {
		t.Errorf("the open conversation's latest session: %+v (listed %v)", p, ok)
	}
	for _, hidden := range []string{"session/plan-1", "session/other-1"} {
		if _, ok := got[hidden]; ok {
			t.Errorf("%s, older than the list's hour, is listed", hidden)
		}
	}
	s.Retention = time.Hour
	if err := router.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	s.Kept = nil
	every, err := s.Peers(ctx, owner, 24*time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, p := range every {
		if p.Kind == "session" {
			left = append(left, p.Address)
		}
	}
	if len(left) != 1 || left[0] != "session/plan-2" {
		t.Errorf("after the sessions past their retention were forgotten: %v", left)
	}
}

// TestR2PeersSayWhatIsNotHisToSee (ADR 0057): of an idle session the
// owner never went to, the list says when what it finishes is not his to
// see: another opened it (a session of an agent's pod, the dispatcher for
// a task). One he opened, opened again or went to is his, and so is one
// whose opener is not known: nobody said, or opened before openers were
// recorded. Told to the owner and his machine, not to an agent.
func TestR2PeersSayWhatIsNotHisToSee(t *testing.T) {
	s, cl, d := messaging(t)
	s.Place, s.JobName = "host", kube.JobName
	ctx := context.Background()
	owner := message.Caller{Owner: true}
	desk := pod("desk", "agent-desk-0")
	opening := func(c message.Caller, req message.OpeningRequest) {
		t.Helper()
		if err := s.Opening(ctx, c, req); err != nil {
			t.Fatal(err)
		}
	}
	opening(owner, message.OpeningRequest{Agent: "desk", Name: "plan", How: "carman go --new"})
	start(t, s, cl, desk, "s-plan", "plan", message.Idle)
	opening(desk, message.OpeningRequest{Name: "side", BySession: "s-plan", How: "agent-open"})
	start(t, s, cl, desk, "s-side", "side", message.Idle)
	opening(desk, message.OpeningRequest{Name: "loop", How: "agent-open"})
	start(t, s, cl, desk, "s-loop", "loop", message.Idle)
	start(t, s, cl, desk, "s-hand", "hand", message.Idle)
	if _, _, err := d.PutSession(ctx, message.Session{ID: "s-old", Agent: "desk", Name: "old", Pod: desk.Pod, PodUID: desk.PodUID, Kind: "interactive", State: message.Idle}); err != nil {
		t.Fatal(err)
	}
	task := "message/1211-2150-6ecd484fd214"
	job := pod("trial", kube.JobName(task, 1)+"-x7k2p")
	cl.set(job.Pod, true)
	if err := s.Present(ctx, job, message.Presence{Session: "s-job", Kind: "headless", State: message.Idle, Task: task, Attempt: task + "#1"}); err != nil {
		t.Fatal(err)
	}
	got := peers(t, s, owner, false)
	for id, want := range map[string]string{
		"s-plan": "",
		"s-side": "opened by desk/plan (said)",
		"s-loop": "opened by pod agent-desk-0, no session said",
		"s-hand": "",
		"s-old":  "",
		"s-job":  "opened by the dispatcher, for task " + task,
	} {
		if p := got["session/"+id]; p.NotHis != want {
			t.Errorf("%s: not his %q, want %q", id, p.NotHis, want)
		}
	}
	if p := peers(t, s, host, false)["session/s-side"]; p.NotHis == "" {
		t.Errorf("the owner's machine is not told: %+v", p)
	}
	if p := peers(t, s, desk, false)["session/s-side"]; p.NotHis != "" {
		t.Errorf("an agent's pod is told: %+v", p)
	}
	// He goes to one: his from then on.
	if err := s.Visit(ctx, owner, "s-side"); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, desk, "s-side", "side", message.Busy)
	start(t, s, cl, desk, "s-side", "side", message.Idle)
	if p := peers(t, s, owner, false)["session/s-side"]; p.NotHis != "" || p.Visited.IsZero() {
		t.Errorf("gone to: %+v", p)
	}
	// He opens one again: his.
	if err := s.Present(ctx, desk, message.Presence{Session: "s-loop", State: message.Ended}); err != nil {
		t.Fatal(err)
	}
	opening(owner, message.OpeningRequest{Session: "s-loop", How: "carman go (opened again)"})
	start(t, s, cl, desk, "s-loop", "loop", message.Idle)
	if p := peers(t, s, owner, false)["session/s-loop"]; p.NotHis != "" {
		t.Errorf("opened again by him: %+v", p)
	}
}
