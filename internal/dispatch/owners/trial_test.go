package owners

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const trialUser = "system:serviceaccount:sb:trial-dispatcher"

// trialWorld is a trial, tx, that session s1 (of task t1) stood up from
// its pod: its dispatcher's Deployment, the ReplicaSet and the pod that
// run now; Jobs and a claim the dispatcher made from a pod a rollout
// replaced since (tx-dispatcher-old, gone) and one from the pod that runs;
// beside it, what the gone pod made with no trial's label, and something
// labelled tx that an agent's pod (no account of the sandbox) made from a
// pod that has gone.
func trialWorld() Listing {
	home := []Object{
		obj(inst, "Pod", "lifecycle-start-s1-x", "p-s1", running(500, 1024*mi), label("lifecycle", "session"), label("session", "s1"), label("agent", "lead")),
	}
	sandbox := []Object{
		obj(sb, "Deployment", "tx-dispatcher", "u-txd", madeBy("p-s1", agentUser, "lifecycle-start-s1-x"), label("trial", "tx")),
		obj(sb, "ConfigMap", "tx-values", "u-txc", madeBy("p-s1", agentUser, "lifecycle-start-s1-x"), label("trial", "tx")),
		obj(sb, "ReplicaSet", "tx-dispatcher-2", "u-txrs", ownedBy("Deployment", "tx-dispatcher", "u-txd"), madeBy("", "system:serviceaccount:kube-system:deployment-controller", ""), label("trial", "tx")),
		obj(sb, "Pod", "tx-dispatcher-2-a", "u-txpod", ownedBy("ReplicaSet", "tx-dispatcher-2", "u-txrs"), madeBy("", "system:serviceaccount:kube-system:replicaset-controller", ""), label("trial", "tx"), running(100, 128*mi)),
		obj(sb, "Job", "lifecycle-start-a", "u-ja", madeBy("u-gone", trialUser, "tx-dispatcher-1-old"), label("trial", "tx")),
		obj(sb, "PersistentVolumeClaim", "session-a", "u-pa", madeBy("u-gone", trialUser, "tx-dispatcher-1-old"), label("trial", "tx"), func(o *Object) { o.Storage = 1 << 30 }),
		obj(sb, "Job", "lifecycle-start-b", "u-jb", madeBy("u-txpod", trialUser, "tx-dispatcher-2-a"), label("trial", "tx")),
		obj(sb, "Job", "unlabelled", "u-ju", madeBy("u-gone", trialUser, "tx-dispatcher-1-old")),
		obj(sb, "Job", "claims-tx", "u-jc", madeBy("u-gone-agent", agentUser, "some-agent-pod"), label("trial", "tx")),
	}
	return Listing{Sandbox: sandbox, Home: home}
}

func trialWatch(log *fakeLog, l *fakeLister, now *time.Time, sessions fakeSessions) *Watch {
	return &Watch{Log: log, Lister: l, Sessions: sessions, Now: func() time.Time { return *now }}
}

func dropNamed(l *Listing, names ...string) {
	var keep []Object
	for _, o := range l.Sandbox {
		drop := false
		for _, n := range names {
			drop = drop || o.Name == n
		}
		if !drop {
			keep = append(keep, o)
		}
	}
	l.Sandbox = keep
}

// TestR10_ATrialsWorkloadsObjectsAreTheTrials (ADR
// new-trial-orphans-to-maker): what a trial's dispatcher made is the
// trial's, whose maker is the session that stood the trial up: alive while
// the trial is up and that session alive, though the pod that made it has
// gone in a rollout; told only once the session's task has ended, or
// OrphanAfter after the trial is down. What a gone pod made with no
// trial's label is that pod's as before, and the label on what an agent's
// pod made (no account of the sandbox) makes it no trial's.
func TestR10_ATrialsWorkloadsObjectsAreTheTrials(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	lister := &fakeLister{l: trialWorld()}
	sessions := fakeSessions{"s1": {Agent: "lead", Task: "t1", PodUID: "p-s1", Seen: now}}
	w := trialWatch(log, lister, &now, sessions)

	var st state
	got, err := w.resolve(ctx, &st, now)
	if err != nil {
		t.Fatal(err)
	}
	e := byName(got)
	trials := Owner{Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x", Trial: "tx"}
	for name, want := range map[string]Owner{
		"sb/Job/lifecycle-start-a":           {Kind: trials.Kind, Session: "s1", Agent: "lead", Task: "t1", Pod: trials.Pod, Trial: "tx", Via: "tx-dispatcher-1-old"},
		"sb/PersistentVolumeClaim/session-a": {Kind: trials.Kind, Session: "s1", Agent: "lead", Task: "t1", Pod: trials.Pod, Trial: "tx", Via: "tx-dispatcher-1-old"},
		"sb/Job/lifecycle-start-b":           {Kind: trials.Kind, Session: "s1", Agent: "lead", Task: "t1", Pod: trials.Pod, Trial: "tx", Via: "tx-dispatcher-2-a"},
		"sb/Deployment/tx-dispatcher":        {Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x"},
		"sb/Job/unlabelled":                  {Kind: KindPod, Pod: "tx-dispatcher-1-old", Ended: now},
		"sb/Job/claims-tx":                   {Kind: KindPod, Pod: "some-agent-pod", Ended: now},
	} {
		if g := e[name].Owner; g != want {
			t.Errorf("%s is owned by %+v, want %+v", name, g, want)
		}
	}
	if w := e["sb/Job/lifecycle-start-a"].Owner.Words(); !strings.Contains(w, "for task t1 (s1), through its trial tx, through pod tx-dispatcher-1-old") {
		t.Errorf("in words: %q", w)
	}

	// Three hours on, the trial up and its task open: nothing of the
	// trial's is told (the gone pod's own are, as before).
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Hour)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	toldNames := func() map[string]Owner {
		out := map[string]Owner{}
		for _, ev := range log.of(TypeOrphan) {
			var d Orphans
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				t.Fatal(err)
			}
			for _, g := range d.Groups {
				for _, x := range g.Entries {
					out[x.Kind+"/"+x.Name] = g.Owner
				}
			}
		}
		return out
	}
	if told := toldNames(); len(told) != 2 || told["Job/unlabelled"].Kind != KindPod || told["Job/claims-tx"].Kind != KindPod {
		t.Fatalf("with the trial up and its maker alive, told %v; want only the gone pods' own", told)
	}

	// The trial is taken down but for what its workload made; its maker
	// still alive. Told OrphanAfter after the watch found it down, to
	// the trial's maker as it was.
	dropNamed(&lister.l, "tx-dispatcher", "tx-values", "tx-dispatcher-2", "tx-dispatcher-2-a")
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	down := now
	if told := toldNames(); len(told) != 2 {
		t.Fatalf("as the trial went down, told %v", told)
	}
	now = now.Add(2 * time.Hour)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	told := toldNames()
	a := told["Job/lifecycle-start-a"]
	if len(told) != 5 || a.Session != "s1" || a.Task != "t1" || !a.TrialDown || !a.Ended.Equal(down) || told["Job/lifecycle-start-b"].Session != "s1" {
		t.Fatalf("two hours after the trial went down, told %+v", told)
	}
	if !strings.Contains(a.Words(), "through its trial tx, now down") {
		t.Errorf("in words: %q", a.Words())
	}

	// A trial down that no watch saw up (a mark from before): the trial's,
	// of no session known.
	r := newResolver(lister.l, map[string]PodSeen{}, map[string]time.Time{}, now, func(string) (SessionState, bool) { return SessionState{}, false })
	if o := byName(r.entries())["sb/Job/lifecycle-start-a"].Owner; o.Kind != KindTrial || o.Name != "tx" || o.Key() != "trial/tx" || !o.TrialDown || o.Ended.IsZero() {
		t.Errorf("a trial down whose maker is not known: %+v", o)
	}
}

// TestR10_ATrialIsOrphanedWithItsMaker (ADR new-trial-orphans-to-maker):
// with the trial up, what its workload made is told as soon as its
// maker's task has ended OrphanAfter ago, with the trial's own objects,
// under the task.
func TestR10_ATrialIsOrphanedWithItsMaker(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	l := trialWorld()
	l.Home = nil // the session's pod has gone
	dropNamed(&l, "unlabelled", "claims-tx")
	sessions := fakeSessions{"s1": {Agent: "lead", Task: "t1", TaskFinished: now.Add(-3 * time.Hour), Seen: now.Add(-3 * time.Hour)}}
	log.sessionStarted(1, "s1", "lead", "p-s1", now.Add(-5*time.Hour))
	w := trialWatch(log, &fakeLister{l: l}, &now, sessions)
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	evs := log.of(TypeOrphan)
	if len(evs) != 1 {
		t.Fatalf("%d orphan events, want 1", len(evs))
	}
	var d Orphans
	_ = json.Unmarshal(evs[0].Data, &d)
	if len(d.Groups) != 1 || d.Groups[0].Key() != "task/t1 in sb" || len(d.Groups[0].Entries) != 5 {
		t.Errorf("the groups: %+v", d.Groups)
	}
}

type fakeMakers struct {
	to    map[string]string // the session each is taken to; absent: itself
	err   error
	calls []struct{ session, body, event string }
}

func (f *fakeMakers) Tell(_ context.Context, session, body, event string) (string, []string, error) {
	f.calls = append(f.calls, struct{ session, body, event string }{session, body, event})
	if f.err != nil {
		return "", nil, f.err
	}
	if to, ok := f.to[session]; ok {
		if to == "" {
			return "", []string{"session " + session + ": closed by owner"}, nil
		}
		return to, []string{"session " + session + ": closed by owner"}, nil
	}
	return session, nil, nil
}

// TestR10_ALeftoverIsToldToItsMakerFirst (ADR
// new-trial-orphans-to-maker): an orphan whose owner is a session is told
// first to that session (or, as the dispatcher's messages find it, one
// above it), with each object and the command that removes them, and
// recorded as sandbox.leftover; the owner is told of it only once
// OwnerAfter has passed and it is still there, saying so, once; what is
// removed in the hour is never his. What has no session (no owner, a
// gone pod) is his at once as before, and so is a session's that no
// session can take, or whose makers cannot be read.
func TestR10_ALeftoverIsToldToItsMakerFirst(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	log := &fakeLog{}
	log.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	lister := &fakeLister{l: world()}
	makers := &fakeMakers{}
	w := newWatch(log, lister, &now)
	w.Makers = makers
	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(makers.calls) != 1 || makers.calls[0].session != "s2" || makers.calls[0].event != TypeLeftover+"/1" {
		t.Fatalf("the makers told: %+v", makers.calls)
	}
	body := makers.calls[0].body
	for _, want := range []string{
		"Left over in the sandbox (namespace sb): 1 object of a session of lead for task t2 (s2)",
		"which ended at 2026-12-10 06:00 UTC, more than 2h0m0s ago. Nothing was deleted.",
		"At 2026-12-10 10:00 UTC (in 1h0m0s) the owner is told of what is still there",
		"- Deployment/left: nothing running",
		"kubectl --context sandbox -n sb delete deployment/left",
		"kubectl --context sandbox -n sb annotate KIND/NAME sandbox/keep='WHY'",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the message lacks %q:\n%s", want, body)
		}
	}
	if n := len(log.of(TypeOrphan)); n != 0 {
		t.Fatalf("%d orphan events: the session's leftover went to the owner at once", n)
	}
	lefts := log.of(TypeLeftover)
	var ld Leftovers
	if len(lefts) != 1 || json.Unmarshal(lefts[0].Data, &ld) != nil || len(ld.Groups) != 1 || ld.Groups[0].To != "s2" || ld.Groups[0].Entries[0].Name != "left" || ld.OwnerAfter != "1h0m0s" {
		t.Fatalf("the leftover's record: %+v", ld)
	}

	// Within the hour, from a restarted watch too: nothing more to anyone.
	now = now.Add(59 * time.Minute)
	w2 := newWatch(log, lister, &now)
	w2.Makers = makers
	if err := w2.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(makers.calls) != 1 || len(log.of(TypeLeftover)) != 1 {
		t.Fatalf("within the hour: %d calls, %d leftovers", len(makers.calls), len(log.of(TypeLeftover)))
	}
	var leftTold bool
	for _, ev := range log.of(TypeOrphan) {
		var d Orphans
		_ = json.Unmarshal(ev.Data, &d)
		for _, g := range d.Groups {
			for _, e := range g.Entries {
				leftTold = leftTold || e.Name == "left"
			}
		}
	}
	if leftTold {
		t.Fatal("the leftover was told to the owner within the hour")
	}

	// The hour passed and it is still there: the owner's, saying whom it
	// was told to first, and when; once.
	now = now.Add(time.Minute)
	if err := w2.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	evs := log.of(TypeOrphan)
	var d Orphans
	_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
	var left *Entry
	for _, g := range d.Groups {
		for i, e := range g.Entries {
			if e.Name == "left" {
				left = &g.Entries[i]
			}
		}
	}
	if left == nil || left.Maker != "s2" || !left.MakerAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("an hour on, the owner's notice data: %+v", d)
	}
	n := len(evs)
	now = now.Add(5 * time.Minute)
	if err := w2.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(log.of(TypeOrphan)) != n || len(makers.calls) != 1 {
		t.Errorf("told again: %d orphan events, %d calls", len(log.of(TypeOrphan)), len(makers.calls))
	}

	// Removed within the hour: never the owner's.
	log2 := &fakeLog{}
	log2.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	lister2 := &fakeLister{l: world()}
	w3 := newWatch(log2, lister2, &now)
	w3.Makers = &fakeMakers{}
	if err := w3.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	dropNamed(&lister2.l, "left")
	now = now.Add(2 * time.Hour)
	if err := w3.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ev := range log2.of(TypeOrphan) {
		if strings.Contains(string(ev.Data), `"name":"left"`) {
			t.Errorf("what was removed within the hour was told to the owner: %s", ev.Data)
		}
	}

	// No session can take it, or its makers cannot be read: the owner's
	// at once, in the same pass.
	for name, mk := range map[string]*fakeMakers{"none alive": {to: map[string]string{"s2": ""}}, "not read": {err: errors.New("the store is down")}} {
		log := &fakeLog{}
		log.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
		w := newWatch(log, &fakeLister{l: world()}, &now)
		w.Makers = mk
		if err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if len(log.of(TypeLeftover)) != 0 || len(log.of(TypeOrphan)) != 1 || !strings.Contains(string(log.of(TypeOrphan)[0].Data), `"name":"left"`) {
			t.Errorf("%s: %d leftovers, orphans %v", name, len(log.of(TypeLeftover)), log.of(TypeOrphan))
		}
	}

	// Taken to a session above: recorded so; the ghost (a gone pod, no
	// session) is the owner's at once.
	log3 := &fakeLog{}
	log3.sessionStarted(4, "s2", "lead", "p-gone", now.Add(-5*time.Hour))
	w4 := newWatch(log3, &fakeLister{l: world()}, &now)
	w4.Makers = &fakeMakers{to: map[string]string{"s2": "s-desk"}}
	if err := w4.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var ld3 Leftovers
	if evs := log3.of(TypeLeftover); len(evs) != 1 || json.Unmarshal(evs[0].Data, &ld3) != nil || ld3.Groups[0].To != "s-desk" || len(ld3.Groups[0].Passed) != 1 {
		t.Errorf("taken above: %+v", ld3)
	}
}

// TestR10_ATrialsLeftoverSaysHowToTakeItDown: the message for what a
// trial's workload left names the trial's own `down` beside the objects
// while the trial is up, and says it is down otherwise.
func TestR10_ATrialsLeftoverSaysHowToTakeItDown(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	maker := Owner{Kind: KindSession, Session: "s1", Agent: "lead", Task: "t1", Pod: "lifecycle-start-s1-x", Ended: now.Add(-3 * time.Hour)}
	trials := maker
	trials.Trial, trials.Via = "tx", "tx-dispatcher-1-old"
	g := Group{Namespace: "sb", Sandbox: true, Owner: trials,
		Entries: []Entry{{Kind: "Deployment", Name: "tx-dispatcher", Owner: maker}, {Kind: "Job", Name: "lifecycle-start-a", Owner: trials},
			{Kind: "PersistentVolumeClaim", Name: "session-a", Storage: 1 << 30, Keep: "the owner is to look", Owner: trials}}}
	up := LeftoverWords(g, now, 2*time.Hour, time.Hour)
	for _, want := range []string{"3 objects of a session of lead for task t1 (s1), which ended at 2026-12-15 09:00 UTC", "Trial tx is up;",
		"scripts/trial.sh sandbox down tx", "delete deployment/tx-dispatcher job/lifecycle-start-a persistentvolumeclaim/session-a",
		"- Job/lifecycle-start-a: nothing running; made by trial tx's pod tx-dispatcher-1-old\n",
		"- PersistentVolumeClaim/session-a: a claim of 1.0 GiB; made by trial tx's pod tx-dispatcher-1-old; kept, its sandbox/keep says: \"the owner is to look\"",
		"- Deployment/tx-dispatcher: nothing running\n"} {
		if !strings.Contains(up, want) {
			t.Errorf("up, the message lacks %q:\n%s", want, up)
		}
	}
	if strings.Contains(up, "through pod") {
		t.Errorf("the group's owner is said with one object's pod:\n%s", up)
	}
	for i := range g.Entries {
		if g.Entries[i].Owner.Trial != "" {
			g.Entries[i].Owner.TrialDown = true
		}
	}
	down := LeftoverWords(g, now, 2*time.Hour, time.Hour)
	if strings.Contains(down, "trial.sh") || !strings.Contains(down, "Trial tx is down; what its workload made below is what its `down` did not take.") {
		t.Errorf("down, the message:\n%s", down)
	}
	var many Group
	many.Namespace, many.Owner = "sb", maker
	for i := range mostListed + 5 {
		many.Entries = append(many.Entries, Entry{Kind: "Job", Name: "j" + string(rune('a'+i%26)) + strings.Repeat("x", i)})
	}
	if m := LeftoverWords(many, now, 2*time.Hour, time.Hour); !strings.Contains(m, "- and 5 more, named in the command below") || strings.Count(m, "\n- Job/") != mostListed {
		t.Errorf("many: %s", m)
	}
}
