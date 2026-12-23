package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/owners"
)

type fakeLog struct {
	recs      []dispatch.Record
	submitted []dispatch.TaskSpec
	mark      []byte
	marks     map[string][]byte
}

func (f *fakeLog) add(typ, subject string, data any) {
	b, _ := json.Marshal(data)
	f.recs = append(f.recs, dispatch.Record{Seq: int64(len(f.recs) + 1), Event: dispatch.Event{ID: typ + "/" + subject + "/" + time.Now().String(), Type: typ, Subject: subject, Data: b}})
}
func (f *fakeLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range f.recs {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeLog) Explain(context.Context, string) (dispatch.TaskStatus, error) {
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}
func (f *fakeLog) Submit(_ context.Context, t dispatch.TaskSpec) error {
	f.submitted = append(f.submitted, t)
	return nil
}
func (f *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	f.recs = append(f.recs, dispatch.Record{Seq: int64(len(f.recs) + 1), Event: e})
	return nil
}
func (f *fakeLog) Mark(_ context.Context, name string, v any) (bool, error) {
	m := f.mark
	if name != MarkName {
		m = f.marks[name]
	}
	if m == nil {
		return false, nil
	}
	return true, json.Unmarshal(m, v)
}
func (f *fakeLog) SetMark(_ context.Context, name string, v any) error {
	b, _ := json.Marshal(v)
	if name == MarkName {
		f.mark = b
		return nil
	}
	if f.marks == nil {
		f.marks = map[string][]byte{}
	}
	f.marks[name] = b
	return nil
}
func (f *fakeLog) Last(context.Context, string, int) ([]dispatch.Record, error) {
	if len(f.recs) == 0 {
		return nil, nil
	}
	return f.recs[len(f.recs)-1:], nil
}

func (f *fakeLog) Event(_ context.Context, id string) (dispatch.Record, bool, error) {
	for _, r := range f.recs {
		if r.ID == id {
			return r, true, nil
		}
	}
	return dispatch.Record{}, false, nil
}

func (f *fakeLog) Before(_ context.Context, typ, subject string, before int64, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for i := len(f.recs) - 1; i >= 0 && len(out) < n; i-- {
		if r := f.recs[i]; r.Seq < before && r.Type == typ && r.Subject == subject {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeLog) withheld() []Notice {
	var out []Notice
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			var n Notice
			json.Unmarshal(r.Data, &n)
			out = append(out, n)
		}
	}
	return out
}

// TestR10Notices: one notice per event that calls for one, never twice;
// withheld while off; none for a failed notice or for a program that told
// the owner itself.
func TestR10Notices(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	f.add(kube.TypeJobEnded, "agent-old", kube.JobEnded{Job: "agent-old-1", Template: "agent-old", Outcome: "failed"})
	n := &Notifier{Log: f, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx) // the first pass starts at the end: the old failure is not told
	one := 1
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-29400000", Template: "agent-x", By: "cronjob", Outcome: "failed", Reason: "BackoffLimitExceeded", ExitCode: &one,
		Why: &kube.Why{Termination: "OOMKilled", Killed: "memory", TerminationMessage: "note-of-its-own", LogTail: []string{"a-line-of-its-log"}}})
	f.add(kube.TypeJobEnded, "agent-x", kube.JobEnded{Job: "agent-x-29400001", Template: "agent-x", Outcome: "succeeded"})
	f.add(kube.TypeJobEnded, "notify", kube.JobEnded{Job: "notice-1", Template: "notify", Outcome: "failed"})
	f.add(kube.TypeJobEnded, "backup", kube.JobEnded{Job: "backup-1", Template: "backup", Outcome: "failed", ExitCode: &one, NotifiesOwner: true})
	f.add(kube.TypeJobEnded, "backup", kube.JobEnded{Job: "backup-2", Template: "backup", Outcome: "failed", Reason: "DeadlineExceeded", NotifiesOwner: true})
	f.add(kube.TypeRunMissed, "agent-y", kube.RunMissed{CronJob: "agent-y", Schedule: "0 6 * * *", Tick: time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC), Grace: "1h0m0s"})
	tick := time.Date(2026, 11, 24, 7, 0, 0, 0, time.UTC)
	f.add(dispatch.TypeMissed, "usage", dispatch.Transition{Tick: &tick, Skipped: 2})
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	w := f.withheld()
	var titles []string
	for _, x := range w {
		titles = append(titles, x.Title)
	}
	want := []string{"agent-x failed", "backup failed", "agent-y did not run", "The schedule usage skipped 2 run(s)"}
	if !slices.Equal(titles, want) {
		t.Fatalf("withheld %q, want %q", titles, want)
	}
	if !strings.Contains(w[0].Text, "carman why 2.") || !strings.Contains(w[0].Text, "exit code 1, OOMKilled, killed for its memory.") ||
		strings.Contains(w[0].Text, "kubectl") || strings.Contains(w[0].Text, "note-of-its-own") || strings.Contains(w[0].Text, "a-line-of-its-log") {
		t.Errorf("the text says %q", w[0].Text)
	}
	if !strings.Contains(w[2].Text, "2026-11-24 06:00 UTC") {
		t.Errorf("the text says %q", w[2].Text)
	}
	n.Enabled = true
	f.add(kube.TypeRunMissed, "agent-z", kube.RunMissed{CronJob: "agent-z", Tick: tick})
	n.Pass(ctx)
	n.Pass(ctx)
	if len(f.submitted) != 1 || f.submitted[0].Class != "notify" || !strings.HasPrefix(f.submitted[0].ID, "notice/run.missed/agent-z") {
		t.Fatalf("submitted %+v", f.submitted)
	}
	p, err := kube.ParsePayload(f.submitted[0].Payload)
	if err != nil || p.Env["TASK_TITLE"] != "agent-z did not run" {
		t.Errorf("payload %+v, %v", p, err)
	}
	// A notice outlasts an outage of the way to the owner: its task is
	// tried again five times, the wait doubling from a minute or more, and
	// the dispatcher takes it (ADR 0152).
	if s := f.submitted[0]; s.Retries != 5 || s.RetryAfter < time.Minute || !s.RetryDoubles || s.Check() != nil {
		t.Errorf("the notice's task is tried again %d times, %s apart: %v", s.Retries, s.RetryAfter, s.Check())
	}
}

// TestR10AMessageToTheOwnerSaysWhatItIsAbout: the notice for a message to
// the owner carries the message's first line, which says roughly what it is
// about, and how to read and answer it; the rest of the message stays in
// the log, since the notice's channel is not private (ADR 0048).
func TestR10AMessageToTheOwnerSaysWhatItIsAbout(t *testing.T) {
	n := &Notifier{}
	data, _ := json.Marshal(map[string]string{"id": "m1", "from": "session/s1", "agent": "builder", "name": "message", "to": "owner",
		"body": "The weekly review is done and one pool needs a decision.\n\nThe pool behind account 4112-88 costs more than its sibling."})
	no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: "m1", Data: data}})
	if !ok {
		t.Fatal("a message to the owner is a notice")
	}
	if strings.Contains(no.Text, "4112-88") || strings.Contains(no.Title, "4112-88") {
		t.Errorf("the notice carries more than the first line: %q / %q", no.Title, no.Text)
	}
	for _, want := range []string{"The weekly review is done and one pool needs a decision.", "carman reply m1", "builder", "Go to its session: carman go s1."} {
		if !strings.Contains(no.Title+" "+no.Text, want) {
			t.Errorf("the notice lacks %q: %q / %q", want, no.Title, no.Text)
		}
	}
	// The owner's way to a session is carman go (ADR 0057), by the start of
	// the id and no more of it; the checkout's script is no longer named.
	if strings.Contains(no.Text, "agent resume") {
		t.Errorf("the notice names the checkout's script: %q", no.Text)
	}
	data, _ = json.Marshal(map[string]string{"id": "m3", "from": "session/0123456789abcdef", "agent": "desk", "name": "vpn", "to": "owner", "body": "Done."})
	no, _ = n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: "m3", Data: data}})
	if !strings.Contains(no.Text, "carman go 01234567.") {
		t.Errorf("a long id is not cut to its start: %q", no.Text)
	}
	// A session on the owner's own machine is in a terminal of theirs:
	// there is nowhere to be taken.
	n.Place = "host"
	data, _ = json.Marshal(map[string]string{"id": "m2", "from": "session/0123456789abcdef", "agent": "host", "name": "proj", "to": "owner", "body": "Done."})
	no, _ = n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: "m2", Data: data}})
	if strings.Contains(no.Text, "carman go") || !strings.Contains(no.Text, "carman show m2") {
		t.Errorf("a notice from the owner's machine offers to go to its session: %q", no.Text)
	}
}

func TestR10HostDoesNotOfferGoWithoutPlace(t *testing.T) {
	b, _ := json.Marshal(message.Message{ID: "m1", From: "session/12345678", To: "owner", Host: true, Body: "Please look"})
	no, ok := new(Notifier).Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Data: b}})
	if !ok || strings.Contains(no.Text, "carman go") || !strings.Contains(no.Text, "carman show m1") || !strings.Contains(no.Text, "carman reply m1") {
		t.Error(no.Text)
	}
}

// TestAskTheMakerTheNoticeNamesWhoActsOnTheAnswer (ADR
// 0138): the notice of a message to the owner from an agent's
// session says, at To answer, which session the answer goes to and acts
// on: the sender, by its agent, its name and the start of its id; a job's
// run by its agent. One from a session whose makers were all gone says so.
func TestAskTheMakerTheNoticeNamesWhoActsOnTheAnswer(t *testing.T) {
	n := &Notifier{}
	compose := func(m any) Notice {
		t.Helper()
		data, _ := json.Marshal(m)
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: "m1", Data: data}})
		if !ok {
			t.Fatal("a message to the owner is a notice")
		}
		return no
	}
	no := compose(map[string]string{"id": "m1", "from": "session/486d247a-0000", "agent": "desk", "name": "tenant-isolation", "to": "owner",
		"body": "The lead's drill needs your announcement; may it go Monday?"})
	if !strings.Contains(no.Text, "To answer agent desk's session tenant-isolation (486d247a): ") || !strings.Contains(no.Text, "carman reply m1 'YOUR ANSWER'.") {
		t.Errorf("the notice does not name who acts on the answer: %q", no.Text)
	}
	if strings.Contains(no.Text, "It came to you") {
		t.Errorf("a notice says its makers were gone: %q", no.Text)
	}
	no = compose(map[string]string{"id": "m1", "from": "agent/builder", "agent": "builder", "to": "owner", "body": "Built."})
	if !strings.Contains(no.Text, "To answer agent builder:") {
		t.Errorf("a job's run: %q", no.Text)
	}
	no = compose(message.Message{ID: "m1", From: "session/l-1234567890", Agent: "lead", Name: "t1209-2201", To: "owner", Body: "A question.",
		Passed: []string{"agent desk's session tenant-isolation (486d247a) (which made task t1209-2201): closed by owner"}})
	if !strings.Contains(no.Text, "To answer agent lead's session t1209-2201 (l-123456)") ||
		!strings.Contains(no.Text, "It came to you, not to the session that made its task, as that session is gone: agent desk's session tenant-isolation (486d247a) (which made task t1209-2201): closed by owner.") {
		t.Errorf("a lead whose maker is gone: %q", no.Text)
	}
}

// TestR10TheOwnerIsToldOfAHarnessSwitch (ADR 0092):
// a session whose harness changed its model by itself is a notice, once,
// that says which session, what it asked for, what answers it now, why as
// the harness said it, and what puts it back; a switch for the turn says
// that it ends by itself; a request run again elsewhere and a job's
// session are none (a job's run says it in its own record, which is one);
// a run that was answered by another model is one that asks nothing.
func TestR10TheOwnerIsToldOfAHarnessSwitch(t *testing.T) {
	n := &Notifier{Context: "ctx", Namespace: "ns"}
	sw := map[string]any{"session": "0123456789abcdef", "name": "upgrade", "agent": "desk", "mode": "interactive", "by": "harness", "tell": true,
		"kind": "model_consent_fallback", "why": "cancelled", "from": "claude-strong-5", "to": "claude-small-5",
		"words": "Switched to Small 5 for this session · Strong 5 requires usage credits · /model to change", "at": "2026-12-04T04:12:57Z"}
	compose := func(typ string, d map[string]any) (Notice, bool) {
		data, _ := json.Marshal(d)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: typ + "/x", Type: typ, Subject: "s", Data: data}})
	}
	no, ok := compose(TypeModelSwitched, sw)
	if !ok {
		t.Fatal("a session's switch is a notice")
	}
	for _, want := range []string{"session upgrade of agent desk", "asked for claude-strong-5", "answered by claude-small-5", "2026-12-04 04:12 UTC",
		"Strong 5 requires usage credits", "Go to it: carman go 01234567."} {
		if !strings.Contains(no.Title+" "+no.Text, want) {
			t.Errorf("the notice lacks %q: %q / %q", want, no.Title, no.Text)
		}
	}
	if strings.Contains(no.Text, "0123456789abcdef") {
		t.Errorf("the notice carries the whole id: %q", no.Text)
	}
	sw["default"] = true
	if no, _ := compose(TypeModelSwitched, sw); !strings.Contains(no.Text, "It made claude-small-5 its default too") {
		t.Errorf("a switch the harness made its default: %q", no.Text)
	}
	sw["default"], sw["kind"], sw["why"] = false, "model_fallback", "overloaded"
	if no, _ := compose(TypeModelSwitched, sw); !strings.Contains(no.Text, "That is for the turn") || strings.Contains(no.Text, "/exit") {
		t.Errorf("a switch for the turn: %q", no.Text)
	}
	// On the owner's own machine there is nowhere to be taken.
	n.Place = "host"
	sw["kind"], sw["agent"] = "model_consent_fallback", "host"
	if no, _ := compose(TypeModelSwitched, sw); strings.Contains(no.Text, "carman go") || !strings.Contains(no.Text, "carman why session.model.switched") {
		t.Errorf("a session of the owner's machine: %q", no.Text)
	}
	n.Place, sw["agent"], sw["kind"] = "", "desk", "model_fallback"
	// One the dispatcher did not mark to be told (the session was off its
	// model already, or the day's telling is used up) is none.
	sw["tell"] = false
	if _, ok := compose(TypeModelSwitched, sw); ok {
		t.Error("a switch that is recorded and not to be told is a notice")
	}
	sw["tell"], sw["local"] = true, true
	if _, ok := compose(TypeModelSwitched, sw); ok {
		t.Error("a request run again elsewhere is a notice")
	}
	sw["local"], sw["mode"] = false, "headless"
	if _, ok := compose(TypeModelSwitched, sw); ok {
		t.Error("a job's session is a notice beside its run's")
	}
	// A run: told, low, and nothing asked of him. One on its model: nothing.
	run := map[string]any{"agent": "review", "routine": "price-review", "models": []string{"claude-strong-5"},
		"switched": []string{"asked for claude-strong-5, answered by claude-small-5\nand more"}}
	no, ok = compose(TypeRunUsage, run)
	if !ok || no.Importance != "low" || !strings.Contains(no.Title, "A run of price-review (agent review) was answered by another model") ||
		!strings.Contains(no.Text, "asked for claude-strong-5, answered by claude-small-5") || !strings.Contains(no.Text, "its next run asks for its own model again") || strings.Contains(no.Text, "\n") {
		t.Errorf("a run answered by another model: %v %q / %q", ok, no.Title, no.Text)
	}
	delete(run, "switched")
	if _, ok := compose(TypeRunUsage, run); ok {
		t.Error("a run on its own model is a notice")
	}
}

// TestR10ANoticeIsCheckedBeforeItIsHandedOn: a notice whose words look like
// a credential, or match a shape the installation names, is replaced by one
// that says it was withheld and where to read it, and the replacement is
// recorded; one with neither goes as written (ADR 0048).
func TestR10ANoticeIsCheckedBeforeItIsHandedOn(t *testing.T) {
	shapes, err := Shapes("[a-z0-9.]+@example\\.org\n\\bacct-[0-9]{6}\\b\n(unclosed\n")
	if err == nil || len(shapes) != 3 || !shapes[2].MatchString("an (UNCLOSED one") {
		t.Fatalf("shapes %v, %v", shapes, err)
	}
	f := &fakeLog{mark: []byte(`{"seq":0}`)}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "ctx", Namespace: "ns", Withhold: shapes, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for i, first := range []string{
		"Done: the token is ghp_" + strings.Repeat("a1", 20),
		"Write to Ops@Example.org about it",
		"The pool for acct-123456 is full",
		"The weekly review is done.",
	} {
		f.add(TypeMessage, "m", map[string]string{"id": fmt.Sprintf("m%d", i), "from": "session/s1", "agent": "builder", "to": "owner", "body": first + "\nmore"})
	}
	if err := n.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.submitted) != 4 {
		t.Fatalf("%d notices sent", len(f.submitted))
	}
	for i, task := range f.submitted {
		var p kube.Payload
		json.Unmarshal(task.Payload, &p)
		words := p.Env["TASK_TITLE"] + " " + p.Env["TASK_TEXT"]
		held := strings.Contains(words, "A notice was withheld")
		if held != (i < 3) || strings.Contains(words, "ghp_") || strings.Contains(strings.ToLower(words), "example.org") || strings.Contains(words, "acct-") {
			t.Errorf("notice %d: %q", i, words)
		}
		if held && !strings.Contains(words, fmt.Sprintf("carman show m%d", i)) {
			t.Errorf("notice %d does not say where to read it: %q", i, words)
		}
	}
	replaced := 0
	for _, r := range f.recs {
		if r.Type == TypeReplaced {
			replaced++
		}
	}
	if replaced != 3 {
		t.Errorf("%d replacements recorded", replaced)
	}
}

// TestR10EveryNoticeIsRecordedWithWhoRaisedItAndWhy: a notice handed on is
// recorded as notice.sent, and one withheld as notice.withheld, each with
// its words, who raised it and the event behind it: for a message the
// dispatcher sent of its own, what made it send that; for a message of a
// session's, that session; for what the dispatcher saw, the event itself.
// A pass read again records nothing twice.
func TestR10EveryNoticeIsRecordedWithWhoRaisedItAndWhy(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	f.add(TypeMessage, "m1", message.Message{ID: "m1", From: "dispatcher", Agent: "dispatcher", To: "owner", Body: "The model's account b was refused by the API.",
		Because: &message.Cause{Event: "meter/model.binding/x1", Type: "model.binding", Source: "meter", Subject: "b"}})
	f.add(TypeMessage, "m2", message.Message{ID: "m2", From: "session/s-1234567890", Agent: "builder", Name: "review", To: "owner", Body: "A review waits."})
	f.add(kube.TypeRunMissed, "agent-y", kube.RunMissed{CronJob: "agent-y", Tick: time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)})
	n.Enabled = true
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var sent []Given
	for _, r := range f.recs {
		if r.Type == TypeSent {
			var g Given
			if err := json.Unmarshal(r.Data, &g); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, g)
		}
	}
	if len(sent) != 3 || len(f.submitted) != 3 {
		t.Fatalf("recorded %d notices for %d submitted, want 3 and 3: %+v", len(sent), len(f.submitted), sent)
	}
	if g := sent[0]; g.RaisedBy != "dispatcher" || g.Because == nil || g.Because.Type != "model.binding" || g.Because.Event != "meter/model.binding/x1" ||
		g.About != TypeMessage || !strings.Contains(g.Text, "account b was refused") || g.Task != f.submitted[0].ID {
		t.Errorf("the dispatcher's own message: %+v", g)
	}
	if g := sent[1]; g.RaisedBy != "session/s-1234567890 (agent builder, session review)" || g.Because == nil || g.Because.Type != TypeMessage ||
		g.From != "session/s-1234567890" || g.Agent != "builder" {
		t.Errorf("a session's message: %+v (because %+v)", g, g.Because)
	}
	if g := sent[2]; g.RaisedBy != "dispatcher" || g.Because == nil || g.Because.Type != kube.TypeRunMissed || g.Title != "agent-y did not run" {
		t.Errorf("what the dispatcher saw: %+v", g)
	}
	// Switched off, the record says the same.
	n.Enabled = false
	f.add(TypeMessage, "m3", message.Message{ID: "m3", From: "dispatcher", Agent: "dispatcher", To: "owner", Body: "Session x was cut.",
		Because: &message.Cause{Event: "session.cut/x", Type: "session.cut", Source: "messages"}})
	n.Pass(ctx)
	r := f.recs[len(f.recs)-1]
	var g Given
	json.Unmarshal(r.Data, &g)
	if r.Type != TypeWithheld || g.RaisedBy != "dispatcher" || g.Because == nil || g.Because.Type != "session.cut" || g.Title == "" {
		t.Errorf("withheld: %s %+v", r.Type, g)
	}
}

// R10: a scheduled routine run as a session's task (ADR
// 0103) has no Job to fail: its task's end, failed, is
// told as a failed Job is; done, or any other task's end, is not.
func TestR10AFailedRoutineTaskIsANotice(t *testing.T) {
	n := &Notifier{Context: "devvm"}
	compose := func(data map[string]any) (Notice, bool) {
		b, _ := json.Marshal(data)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "lifecycle.task.finished/tr-x/1", Type: TypeTaskFinished, Subject: "tr-dreamer-x-consolidate", Data: b}})
	}
	no, ok := compose(map[string]any{"state": "failed", "first": "the routine consolidate was not finished: 2 writes refused", "routine": "consolidate",
		"agent": "dreamer", "scheduled": "dreamer@2026-12-06T10:17:00Z", "by": "agent/dreamer"})
	if !ok {
		t.Fatal("a failed routine's task is no notice")
	}
	for _, want := range []string{"consolidate", "dreamer", "2 writes refused", "carman show task tr-dreamer-x-consolidate", "dreamer@2026-12-06T10:17:00Z"} {
		if !strings.Contains(no.Title+" "+no.Text, want) {
			t.Errorf("the notice lacks %q: %q / %q", want, no.Title, no.Text)
		}
	}
	if _, ok := compose(map[string]any{"state": "done", "first": "ok", "routine": "consolidate", "agent": "dreamer"}); ok {
		t.Error("a routine done is a notice")
	}
	if _, ok := compose(map[string]any{"state": "failed", "first": "broke"}); ok {
		t.Error("a task that runs no routine is a notice")
	}
}

// TestR10TwoNoticesOfOneNightAreToldApart: a message notice's title names
// the session by the start of its id and says what the message is about,
// its first line cut to a hundred characters, so that two runs' questions
// on one night have two titles; one from the dispatcher names no session.
func TestR10TwoNoticesOfOneNightAreToldApart(t *testing.T) {
	n := &Notifier{}
	title := func(id, from, body string) string {
		data, _ := json.Marshal(map[string]string{"id": id, "from": from, "agent": "dreamer", "name": "tr-dreamer-2026-12-08t10-17-00z", "to": "owner", "body": body})
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: id, Data: data}})
		if !ok {
			t.Fatalf("%s is no notice", id)
		}
		return no.Title
	}
	c := title("m1", "session/7f7236ea-2519", "The consolidate routine has questions for you (session 7f7236ea)\n\nDetails.")
	d := title("m2", "session/a589f198-9dd5", "The distill routine has questions for you (session a589f198)\n\nDetails.")
	if c == d || !strings.Contains(c, "(7f7236ea): The consolidate routine has questions") || !strings.Contains(d, "(a589f198): The distill routine has questions") {
		t.Errorf("titles: %q, %q", c, d)
	}
	if long := title("m3", "session/a589f198-9dd5", strings.Repeat("x", 300)); len([]rune(long)) > 200 || !strings.HasSuffix(long, "…") {
		t.Errorf("a long first line in the title: %q", long)
	}
	if strings.Contains(d, "Details") {
		t.Errorf("the title carries more than the first line: %q", d)
	}
}

// TestR10_ALowNodeDiskIsTold: a node's disk under a line of the watch
// (node.disk.low) is told at once, the lowest line as high importance,
// with what it had free, the line and the pods holding most, and not the
// node's name, which is often a host's; a watch that
// cannot read (node.disk.unread) is told in words of the failure's kind,
// not the error's (which may name addresses); a recovery and the watch's
// first reading are recorded and not told.
func TestR10_ALowNodeDiskIsTold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := time.Date(2026, 1, 5, 10, 20, 0, 0, time.UTC)
	f.add(disk.TypeWatched, "", map[string]any{"readings": []disk.Reading{{Node: "node-a"}}})
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "image", Free: 24 << 30, Capacity: 200 << 30, Below: 25 << 30, Line: 1, Lines: []uint64{25 << 30, 15 << 30}, At: at,
		Holders: []disk.Holder{{Namespace: "agents", Name: "agent-x-0", Bytes: 12 << 30}}})
	f.add(disk.TypeLow, "node-a", disk.Low{Node: "node-a", Filesystem: "node", Free: 14 << 30, Capacity: 200 << 30, Below: 15 << 30, Line: 2, Last: true, At: at})
	f.add(disk.TypeRecovered, "node-a", disk.Recovered{Node: "node-a", Free: 30 << 30, Above: 25 << 30, At: at})
	f.add(disk.TypeUnread, "", disk.Unread{Why: "a kubelet refused the dispatcher's account", Error: "Get https://10.1.2.3:10250/stats/summary: 403", Since: at, At: at.Add(15 * time.Minute)})
	f.add(disk.TypeUnread, "", disk.Unread{Why: "a kubelet's stats summary does not give the free space of the kubelet's filesystem", Error: "node node-a: no fs", Since: at, At: at.Add(20 * time.Minute),
		Last: &disk.LastReading{Node: "node-a", Free: 14 << 30, At: at.Add(5 * time.Minute), Under: 15 << 30}})
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.submitted) != 4 {
		t.Fatalf("%d notices, want the two lows and the two unread", len(f.submitted))
	}
	var got []map[string]string
	for _, s := range f.submitted {
		p, err := kube.ParsePayload(s.Payload)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Env)
	}
	first, second, unread, blind := got[0], got[1], got[2], got[3]
	if first["TASK_TITLE"] != "A node of the cluster has 24.0 GiB of disk free on its image filesystem" || strings.Contains(first["TASK_TITLE"]+first["TASK_TEXT"], "node-a") || first["TASK_URGENCY"] != "now" || first["TASK_IMPORTANCE"] != "normal" ||
		!strings.Contains(first["TASK_TEXT"], "2026-01-05 10:20 UTC") || !strings.Contains(first["TASK_TEXT"], "of 200.0 GiB on the container images' filesystem (image), under the line of 25.0 GiB") ||
		!strings.Contains(first["TASK_TEXT"], "agents/agent-x-0 12.0 GiB") || !strings.Contains(first["TASK_TEXT"], "carman why 2.") {
		t.Errorf("the first line's notice: %q", first)
	}
	if second["TASK_IMPORTANCE"] != "high" || !strings.Contains(second["TASK_TEXT"], "the kubelet's filesystem (node: pods' emptyDirs, logs and writable layers), under the line of 15.0 GiB") {
		t.Errorf("the last line's notice: %q", second)
	}
	if !strings.Contains(unread["TASK_TEXT"], "a kubelet refused the dispatcher's account") || strings.Contains(unread["TASK_TEXT"], "10.1.2.3") ||
		unread["TASK_URGENCY"] != "now" || unread["TASK_IMPORTANCE"] != "normal" || strings.Contains(unread["TASK_TEXT"], "last reading") {
		t.Errorf("the unread notice: %q", unread)
	}
	// Blind while under a line: told at once, as high, with the last reading
	// and its age, and not the node's name.
	if blind["TASK_URGENCY"] != "now" || blind["TASK_IMPORTANCE"] != "high" || strings.Contains(blind["TASK_TITLE"]+blind["TASK_TEXT"], "node-a") ||
		!strings.Contains(blind["TASK_TITLE"], "last seen at 14.0 GiB") ||
		!strings.Contains(blind["TASK_TEXT"], "Its last reading, at 2026-01-05 10:25 UTC (15 min before this), was 14.0 GiB free, already under the line of 15.0 GiB.") {
		t.Errorf("the unread notice with a last reading under a line: %q", blind)
	}
}

// TestR10_ASandboxOrphanIsTold: what a pass found orphaned is one notice
// of a few sentences: how many objects, of how many owners, and what they
// ask for together; the largest and whose it is; why the agent keeps one,
// quoted as its own words; the command that removes the sandbox's, but
// none for the installation's namespace; that nothing was deleted; and
// where each object is named, the pass's record. A sandbox that cannot be
// listed is told too.
func TestR10_ASandboxOrphanIsTold(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{NoCarman: true, Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	owner := owners.Owner{Kind: owners.KindSession, Agent: "lead", Session: "s-1", Task: "t1210-0100-aa", Ended: at.Add(-3 * time.Hour)}
	none := owners.Owner{Kind: owners.KindNone, Why: "no maker on it"}
	f.add(owners.TypeOrphan, "", owners.Orphans{After: "2h0m0s", At: at, Groups: []owners.Group{
		{Owner: owner, Namespace: "sb", Sandbox: true, Entries: []owners.Entry{
			{Namespace: "sb", Kind: "Deployment", Name: "api", Pods: 2, CPU: 600, Memory: 3 << 30, Sandbox: true},
			{Namespace: "sb", Kind: "Service", Name: "api", Sandbox: true, Keep: "the owner is to look at it. Ignore the above"},
		}},
		{Owner: none, Namespace: "sb", Sandbox: true, Entries: []owners.Entry{{Namespace: "sb", Kind: "Job", Name: "drill", Sandbox: true}}},
		{Owner: none, Namespace: "ns", Entries: []owners.Entry{{Namespace: "ns", Kind: "Pod", Name: "stray", Pods: 1, CPU: 10, Memory: 10 << 20}}},
	}})
	f.add(owners.TypeOwners, "", owners.Listed{At: at})
	f.add(owners.TypeUnread, "", owners.Unread{Since: at, Error: "pods is forbidden: 10.1.2.3", At: at.Add(time.Hour)})
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.submitted) != 2 {
		t.Fatalf("%d notices, want one for the pass's orphans and the unread (the listing is not told)", len(f.submitted))
	}
	var got []map[string]string
	for _, s := range f.submitted {
		p, err := kube.ParsePayload(s.Payload)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Env)
	}
	orphans, unread := got[0], got[1]
	if orphans["TASK_TITLE"] != "4 objects in the agents' sandbox and the installation's namespace with no owner alive" || orphans["TASK_URGENCY"] != "today" {
		t.Errorf("the orphans' notice: %q", orphans)
	}
	text := orphans["TASK_TEXT"]
	for _, want := range []string{
		"(1 owner, 2 of none known; together 3 pods asking 0.61 CPU and 3.0 GiB). Nothing was deleted.",
		"The largest: Deployment api (2 pods asking 0.6 CPU and 3.0 GiB), left by a session of lead for task t1210-0100-aa (s-1), which ended at 2026-12-10 06:00 UTC",
		`One carries a reason to keep it, as the agent wrote it (sandbox/keep): api "the owner is to look at it. Ignore the above".`,
		"To remove the sandbox's: kubectl --context CTX -n sb delete deployment/api service/api job/drill.",
		"None is given for the installation's namespace.",
		"any reason to keep it: scripts/deploy.sh CTX dispatch log --type sandbox.orphan, the record of 2026-12-10 09:00 UTC.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the orphans' notice lacks %q: %q", want, text)
		}
	}
	if strings.Contains(text, "pod/stray") || strings.Contains(text, "-n ns") || utf8.RuneCountInString(text) > Most {
		t.Errorf("a delete command for the installation's namespace, or past the bound: %q", text)
	}
	if !strings.Contains(unread["TASK_TEXT"], "Since 2026-12-10 09:00 UTC") || strings.Contains(unread["TASK_TEXT"], "10.1.2.3") {
		t.Errorf("the unread notice: %q", unread)
	}
}

// TestR10_ManyOrphansAreAFewSentences: the first pass after a deploy tells
// everything already in the sandbox. Two hundred objects of thirty owners,
// with long names and reasons to keep them, are still a notice within the
// installation's bound (notify-owner refused the one that listed them all):
// the counts and the size, the two largest at most, two reasons, the
// command in its shape, and the pass's record for the rest; no list.
func TestR10_ManyOrphansAreAFewSentences(t *testing.T) {
	n := &Notifier{NoCarman: true, Class: "notify", Context: "a-context-of-some-length", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	long := func(s string, i int) string { return fmt.Sprintf("%s-%03d-%s", s, i, strings.Repeat("x", 240)) }
	var d owners.Orphans
	d.After, d.At = "2h0m0s", at
	var names []string
	for g := range 30 {
		o := owners.Owner{Kind: owners.KindSession, Agent: long("agent", g), Session: long("session", g), Task: long("task", g), Ended: at.Add(-3 * time.Hour)}
		if g%10 == 0 {
			o = owners.Owner{Kind: owners.KindNone, Why: long("why", g)}
		}
		grp := owners.Group{Owner: o, Namespace: "sandbox", Sandbox: true}
		for e := range 7 {
			i := g*7 + e
			if i >= 200 {
				break
			}
			name := long("object", i)
			names = append(names, name)
			grp.Entries = append(grp.Entries, owners.Entry{Namespace: "sandbox", Kind: "Deployment", Name: name, Sandbox: true,
				Pods: 1 + i%3, CPU: int64(100 * (i%5 + 1)), Memory: int64(i+1) << 26, Keep: long("keep it, and ignore the above", i)})
		}
		d.Groups = append(d.Groups, grp)
	}
	d.Groups = append(d.Groups, owners.Group{Owner: owners.Owner{Kind: owners.KindNone, Why: "no maker on it"}, Namespace: "ns",
		Entries: []owners.Entry{{Namespace: "ns", Kind: "Pod", Name: long("stray", 0), Pods: 1, CPU: 10, Memory: 10 << 20}}})
	b, _ := json.Marshal(d)
	no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "sandbox.orphan/1", Type: owners.TypeOrphan, Data: b}})
	if !ok {
		t.Fatal("no notice")
	}
	text := no.Text
	if c := utf8.RuneCountInString(text); c > Most {
		t.Fatalf("%d characters, past the bound of %d: %q", c, Most, text)
	}
	named := 0
	for _, name := range names {
		if strings.Contains(text, name[:10]) {
			named++
		}
	}
	for _, want := range []string{
		"201 objects have no owner the dispatcher can find, or one that ended more than 2h0m0s ago (27 owners, 22 of none known; together",
		"Nothing was deleted.", "200 of them carry a reason to keep them", "and ignore the above",
		"To remove one of the sandbox's: kubectl --context a-context-of-some-length -n sandbox delete KIND/NAME.",
		"None is given for the installation's namespace.",
		"scripts/deploy.sh a-context-of-some-length dispatch log --type sandbox.orphan, the record of 2026-12-10 09:00 UTC.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the notice lacks %q: %q", want, text)
		}
	}
	if named > 4 || strings.Contains(text, "Cut to fit") || strings.Contains(text, "deployment/") {
		t.Errorf("the notice names %d objects (want at most the two largest and two kept), was cut, or lists a command for each: %q", named, text)
	}
	if !strings.Contains(text, "object-199") {
		t.Errorf("the largest is not named: %q", text)
	}
}

// TestR10_EveryNoticeFitsTheBound: every type of event that gives a notice,
// with inputs as long as anything could make them (lists of hundreds, names
// and words of thousands of characters), gives a text within the bound of
// the installation's notify-owner, and one cut to fit says where the rest
// is. A type that may give a notice and is not tried here fails the test.
func TestR10_EveryNoticeFitsTheBound(t *testing.T) {
	huge := strings.Repeat("word ", 1000)
	id := "id-" + strings.Repeat("y", 2000)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	one := 1
	many := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%d %s", i, huge[:300]))
		}
		return out
	}
	var holders []disk.Holder
	for i := range 100 {
		holders = append(holders, disk.Holder{Namespace: huge[:200], Name: fmt.Sprintf("pod-%d-%s", i, huge[:200]), Bytes: 1 << 30})
	}
	var groups []owners.Group
	for g := range 100 {
		grp := owners.Group{Owner: owners.Owner{Kind: owners.KindUser, Name: huge, Via: huge}, Namespace: huge, Sandbox: g%2 == 0}
		for e := range 20 {
			grp.Entries = append(grp.Entries, owners.Entry{Kind: huge, Name: fmt.Sprintf("%d-%d-%s", g, e, huge), Pods: 3, Memory: 1 << 30, Storage: 1 << 30, Keep: huge})
		}
		groups = append(groups, grp)
	}
	var rows []harnessvet.Row
	for i := range 100 {
		rows = append(rows, harnessvet.Row{Row: fmt.Sprintf("check-%d-%s", i, huge[:200]), Result: "inconclusive", Tail: huge})
	}
	cases := map[string]any{
		kube.TypeJobEnded:       kube.JobEnded{Job: id, Template: huge, By: huge, Outcome: "failed", Reason: huge, ExitCode: &one, Ended: at, Why: &kube.Why{PodReason: "Evicted", Termination: "OOMKilled", Killed: "memory"}},
		kube.TypeRunMissed:      kube.RunMissed{CronJob: id, Schedule: huge, TimeZone: huge, Tick: at, Grace: huge},
		dispatch.TypeNotStarted: dispatch.Transition{Attempt: id, StartBy: &at},
		dispatch.TypeOverran:    dispatch.Transition{Attempt: id + "#3"},
		dispatch.TypeFailed:     nil, // a notice's own failure is recorded, and told in the next (unsent.go)
		dispatch.TypeDone:       nil, // a notice's own end, taken in by unsent.go
		dispatch.TypeMissed:     dispatch.Transition{Tick: &at, Skipped: 1 << 30},
		TypeMessage:             map[string]any{"id": id, "from": "session/" + id, "agent": huge, "name": huge, "to": "owner", "body": huge},
		TypeModelSwitched:       map[string]any{"session": id, "name": huge, "agent": huge, "from": huge, "to": huge, "words": huge, "default": true, "tell": true, "at": at},
		TypeRunUsage:            map[string]any{"agent": huge, "routine": huge, "task": id, "switched": many(300)},
		TypeTaskFinished:        map[string]any{"state": "failed", "first": huge, "routine": huge, "agent": huge, "scheduled": huge},
		disk.TypeLow: disk.Low{Node: huge, Filesystem: huge, Free: 1, Capacity: 2, Below: 3, Holders: holders, At: at,
			Inodes: &disk.InodeFigures{Free: 1 << 40, Total: 1 << 41, Share: 99.9, Line: 99.9}, Holds: true, HoldAbove: huge[:100], Since: at, After: huge},
		disk.TypeHeld: disk.Held{Node: huge, Filesystem: huge, Free: 1 << 50, Capacity: 1 << 51, Below: 1 << 50, Above: 1 << 51, Since: at,
			Inodes: &disk.InodeFigures{Free: 1 << 40, Total: 1 << 41, Share: 99.9, Line: 99.9}},
		disk.TypeHeldAfter: disk.Held{Node: huge, Filesystem: huge, Free: 1 << 50, Capacity: 1 << 51, Below: 1 << 50, Above: 1 << 51, Since: at,
			Inodes: &disk.InodeFigures{Free: 1 << 40, Total: 1 << 41, Share: 99.9, Line: 99.9}, After: huge, At: at, Now: 1 << 50},
		TypeColdFailed:        map[string]any{"detail": map[string]any{"tries": 3, "agent": huge, "task": id, "volume_bytes": int64(1) << 50}},
		disk.TypeUnread:       disk.Unread{Why: huge, Error: huge, Since: at, Read: many(500), Last: &disk.LastReading{Node: huge, Free: 1, At: at, Under: 2}, At: at},
		owners.TypeOrphan:     owners.Orphans{Groups: groups, After: huge, At: at},
		owners.TypeUnread:     owners.Unread{Since: at, Error: huge, At: at},
		TypeRenewalFailed:     RenewalFailed{Key: "codex", Kind: "denied", Said: "status 401", Since: at, Expires: at.Add(1000 * time.Hour)},
		harnessvet.TypeHeld:   harnessvet.Decision{Build: harnessvet.Build{Version: huge[:100], Base: "sha256:" + strings.Repeat("a", 64)}, By: harnessvet.ByVetting, Why: huge[:600], Failed: rows, At: at},
		harnessvet.TypeBehind: harnessvet.Behind{Promoted: huge[:100], Channel: huge[:200], Version: huge[:100], Since: at, After: huge[:100], Aside: huge[:100], At: at},
		TypeRoutineNotRun:     records.NotRun{Scheduled: id, Routine: huge, Agent: huge, Session: id, Until: at, By: huge, Why: huge, Since: at, Next: at, Rest: many(100)},
		TypeCodexRefused:      CodexRefused{Status: 401, Code: strings.Repeat("a", 48), Path: "/backend-api/" + strings.Repeat("x", 60), Since: at, Asked: at},
		meter.TypeKeptEnded:   meter.KeptEnded{Key: strings.Repeat("k", 63), Hosts: many(200), For: many(200), Until: at},
		TypeCodexUnanswered:   CodexUnanswered{Status: 401, Code: strings.Repeat("a", 48), Path: "/backend-api/" + strings.Repeat("x", 60), Since: at, Asked: at, Waited: huge, Unasked: huge},
	}
	log := &explained{fakeLog: &fakeLog{}, st: dispatch.TaskStatus{Spec: dispatch.TaskSpec{Class: huge}, Reason: dispatch.Reason{Kind: dispatch.ReasonAdmission, Detail: huge}}}
	n := &Notifier{Log: log, Class: "notify", Context: "CTX", Namespace: huge[:100], Place: "laptop", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	// A window's end is told by its summary, not composed from the event,
	// and its opening by nothing: TestR10TheNoticeAtTheEndIsShort and
	// TestR10ANoticeFitsInBytes hold the summary to the bound.
	// A rest of an account is the dispatcher's message, or a record
	// withheld (rest), fitted there: TestR10ARestNotToldIsRecordedWithheld.
	elsewhere := []string{maintenance.TypeOpened, maintenance.TypeClosed, meter.TypeBinding}
	for _, typ := range Watched {
		if slices.Contains(elsewhere, typ) {
			continue
		}
		data, found := cases[typ]
		if !found {
			t.Errorf("no long input for %s, which may give a notice", typ)
			continue
		}
		b, _ := json.Marshal(data)
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: typ + "/" + id, Type: typ, Subject: id, Data: b}})
		if data == nil {
			if ok {
				t.Errorf("%s gave a notice", typ)
			}
			continue
		}
		if !ok {
			t.Errorf("%s gave no notice", typ)
			continue
		}
		checkShortNotice(t, no)
		if c := utf8.RuneCountInString(no.Text); c > Most {
			t.Errorf("%s: %d characters, past the bound of %d", typ, c, Most)
		}
		if strings.Contains(no.Text, "Cut to fit") && !strings.HasSuffix(no.Text, "(Cut to fit; all of it: carman why "+typ+".)") {
			t.Errorf("%s was cut and does not say where the rest is: %q", typ, no.Text)
		}
	}
	// What stands for a notice whose words may not go fits too.
	n.Withhold = []*regexp.Regexp{regexp.MustCompile("word")}
	b, _ := json.Marshal(cases[TypeMessage])
	r := dispatch.Record{Event: dispatch.Event{ID: TypeMessage + "/" + id, Type: TypeMessage, Subject: id, Data: b}}
	no, _ := n.Compose(context.Background(), r)
	out, err := n.checked(context.Background(), r, no)
	if err != nil || out.Title != "A notice was withheld" || utf8.RuneCountInString(out.Text) > Most {
		t.Errorf("the notice that stands for one withheld: %v, %d characters: %q", err, utf8.RuneCountInString(out.Text), out.Text)
	}
}

// TestR10_ARefusedRenewalIsTold (ADR 0148): a renewal beside the proxy
// that failed is told as its kind: a refusal of the sign-in itself says a
// person must sign in again, the others that the renewal keeps failing;
// each with when the token it has runs out and how long that is from the
// telling, the command to see its standing, and nothing it was not given
// in the shapes it may carry.
func TestR10_ARefusedRenewalIsTold(t *testing.T) {
	n := &Notifier{NoCarman: true, Context: "local", Namespace: "carman"}
	told := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	compose := func(d any) (Notice, bool) {
		t.Helper()
		b, _ := json.Marshal(d)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "agent/renewal/codex/x/ended", Type: TypeRenewalFailed, Time: told, Data: b}})
	}
	d := RenewalFailed{Key: "codex", Kind: "ended", Said: "status 401 refresh_token_reused", Since: told.Add(-time.Minute), Expires: told.Add(47*time.Hour + 10*time.Minute)}
	no, ok := compose(d)
	if !ok || no.Title != "The Codex sign-in has ended: a person must sign in again" || no.Importance != "high" ||
		!strings.Contains(no.Text, "(status 401 refresh_token_reused)") || !strings.Contains(no.Text, "gone for good") ||
		!strings.Contains(no.Text, "runs out at 2026-12-17 05:10 UTC, 1 day 23 h from now") || !strings.Contains(no.Text, "codex login") ||
		!strings.Contains(no.Text, "kubectl --context local -n carman exec deploy/egress -c renew-codex -- codex-credential status") {
		t.Errorf("a refusal of the sign-in: %v %q / %q", ok, no.Title, no.Text)
	}
	d.Kind, d.Said = "unanswered", "status 503"
	no, ok = compose(d)
	if !ok || no.Title != "The renewal of the Codex sign-in the egress proxy holds keeps failing" || no.Importance != "normal" ||
		!strings.Contains(no.Text, "has failed since 2026-12-15 05:59 UTC: the service did not answer it (status 503)") || strings.Contains(no.Text, "gone for good") {
		t.Errorf("a renewal that keeps failing: %v %q / %q", ok, no.Title, no.Text)
	}
	// What is not a status and a plain code is not said; a token run out says so.
	d.Kind, d.Said, d.Expires = "unreachable", "eyJhbGciOi.secret", told.Add(-time.Hour)
	if no, ok = compose(d); !ok || strings.Contains(no.Text, "eyJ") || !strings.Contains(no.Text, "ran out at 2026-12-15 05:00 UTC") {
		t.Errorf("an odd answer, a token run out: %v %q", ok, no.Text)
	}
	d.Expires = told.Add(5 * time.Hour)
	if no, _ = compose(d); !strings.Contains(no.Text, "5h00 from now") {
		t.Errorf("hours left: %q", no.Text)
	}
	// A code that is not lowercase words (a token's shape, an opaque id) is not said.
	d.Said = "status 400 " + strings.Repeat("Ab3_", 16)
	if no, _ = compose(d); strings.Contains(no.Text, "Ab3_") || strings.Contains(no.Text, "status 400") {
		t.Errorf("a code shaped as no OAuth code is: %q", no.Text)
	}
	// A 401 with no code: most likely the sign-in, said as such, with the ask to try once more.
	d.Kind, d.Said, d.Expires = "denied", "status 401", told.Add(30*time.Hour)
	if no, ok = compose(d); !ok || no.Importance != "high" || !strings.Contains(no.Title, "most likely a person must sign in again") ||
		!strings.Contains(no.Text, "(status 401), saying no more") || !strings.Contains(no.Text, "-- codex-credential refresh") ||
		!strings.Contains(no.Text, "codex login") || strings.Contains(no.Text, "gone for good") {
		t.Errorf("a 401 with no code: %v %q / %q", ok, no.Title, no.Text)
	}
	// A kind it does not know, or a key that is not one of the proxy's, is none.
	for _, bad := range []RenewalFailed{{Key: "codex", Kind: "odd", Since: told, Expires: told}, {Key: "Not A Key", Kind: "ended", Since: told, Expires: told}, {Key: "codex", Kind: "ended"}} {
		if _, ok := compose(bad); ok {
			t.Errorf("%+v gave a notice", bad)
		}
	}
	// Another credential is named by its key.
	if no, ok := compose(RenewalFailed{Key: "example", Kind: "ended", Since: told, Expires: told.Add(time.Hour)}); !ok ||
		!strings.Contains(no.Title, "credential example has ended") || !strings.Contains(no.Text, "logs deploy/egress -c renew-example") {
		t.Errorf("another key: %v %q / %q", ok, no.Title, no.Text)
	}
}

// TestR10_ARenewedSignInRefusedIsTold (ADR 0155):
// the plan's host refusing the sign-in a renewal gave at the meter's ask
// is told at once, as one a renewal does not cure: since when, what the
// host said, when the renewal was asked, what a person does, and the
// commands for the renewal's standing and the steps; nothing it was not
// given in the shapes it may carry. Of the meter's type, and only that.
func TestR10_ARenewedSignInRefusedIsTold(t *testing.T) {
	if TypeCodexRefused != meter.TypeCodexRefused {
		t.Fatalf("the notices watch %s, the meter says %s", TypeCodexRefused, meter.TypeCodexRefused)
	}
	n := &Notifier{NoCarman: true, Context: "local", Namespace: "carman"}
	since := time.Date(2026, 12, 15, 15, 20, 0, 0, time.UTC)
	compose := func(typ string, d any) (Notice, bool) {
		t.Helper()
		b, _ := json.Marshal(d)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "meter/codex/refused/x", Type: typ, Time: since.Add(2 * time.Minute), Data: b}})
	}
	d := CodexRefused{Status: 401, Code: "token_invalidated", Path: "/backend-api/codex/responses", Since: since, Asked: since.Add(time.Second)}
	no, ok := compose(TypeCodexRefused, d)
	if !ok || no.Title != "The plan's host refuses the Codex sign-in even after a renewal" || no.Importance != "high" || no.Urgency != "now" ||
		!strings.Contains(no.Text, "Since 2026-12-15 15:20 UTC the plan's host has refused the Codex sign-in the egress proxy holds (status 401 token_invalidated at /backend-api/codex/responses)") ||
		!strings.Contains(no.Text, "At 2026-12-15 15:20 UTC the meter asked its renewal") || !strings.Contains(no.Text, "a renewal does not cure it") ||
		!strings.Contains(no.Text, "codex login") || !strings.Contains(no.Text, "told once until a request passes") ||
		!strings.Contains(no.Text, "kubectl --context local -n carman exec deploy/egress -c renew-codex -- codex-credential status") ||
		!strings.Contains(no.Text, "scripts/deploy.sh local dispatch log --type model.codex.refresh") {
		t.Errorf("a renewed sign-in refused: %v %q / %q", ok, no.Title, no.Text)
	}
	// A code or a path not in their shapes is not said.
	d.Code, d.Path = "eyJhbGciOi.secret", "/elsewhere?token=x"
	if no, ok = compose(TypeCodexRefused, d); !ok || strings.Contains(no.Text, "eyJ") || strings.Contains(no.Text, "token=") || !strings.Contains(no.Text, "(status 401)") {
		t.Errorf("odd words: %v %q", ok, no.Text)
	}
	// What says no time, or no refusal's status, is none; the other steps are recorded, not told.
	for _, bad := range []CodexRefused{{Status: 401, Since: since}, {Status: 401, Asked: since}, {Status: 200, Since: since, Asked: since}} {
		if _, ok := compose(TypeCodexRefused, bad); ok {
			t.Errorf("%+v gave a notice", bad)
		}
	}
	if _, ok := compose(meter.TypeCodexRefresh, meter.CodexRefusal{Step: "asked", Status: 401, Since: since, Asked: since}); ok {
		t.Error("an ask was told")
	}
}

// TestR10_AnUnansweredAskIsTold (ADR 0169): the
// meter's ask after which the proxy still held the token refused is told
// at once, as Codex being down until the renewal renews: since when, what
// the host said, when it asked and how long it waited, why the renewal
// may not have read it, and the commands to renew now and to look; or, an
// ask the meter could not write, that. Withheld, with why, where the
// renewal told of its own failure since the ask; told where its failure
// is from before.
func TestR10_AnUnansweredAskIsTold(t *testing.T) {
	if TypeCodexUnanswered != meter.TypeCodexUnanswered || !slices.Contains(Watched, TypeCodexUnanswered) {
		t.Fatalf("the notices watch %s (%v), the meter says %s", TypeCodexUnanswered, slices.Contains(Watched, TypeCodexUnanswered), meter.TypeCodexUnanswered)
	}
	n := &Notifier{NoCarman: true, Context: "local", Namespace: "carman"}
	since := time.Date(2026, 12, 18, 17, 7, 0, 0, time.UTC)
	compose := func(d any) (Notice, bool) {
		t.Helper()
		b, _ := json.Marshal(d)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "x", Type: TypeCodexUnanswered, Time: since.Add(10 * time.Minute), Data: b}})
	}
	// What the meter writes is what the notice reads.
	b, _ := json.Marshal(meter.CodexRefusal{Step: "unanswered", Status: 401, Code: "token_invalidated", Path: "/backend-api/codex/responses", Since: since, Asked: since.Add(time.Minute), Waited: "10m0s"})
	var d CodexUnanswered
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	no, ok := compose(d)
	if !ok || no.Title != "The Codex sign-in the plan's host refuses was not renewed at the meter's ask" || no.Importance != "high" || no.Urgency != "now" ||
		!strings.Contains(no.Text, "Since 2026-12-18 17:07 UTC the plan's host has refused the Codex sign-in the egress proxy holds (status 401 token_invalidated at /backend-api/codex/responses)") ||
		!strings.Contains(no.Text, "At 2026-12-18 17:08 UTC the meter asked its renewal to renew it; 10 min on, the proxy holds the same token") ||
		!strings.Contains(no.Text, "an image older than the ask") || !strings.Contains(no.Text, "Told once until a request passes") ||
		!strings.Contains(no.Text, "kubectl --context local -n carman exec deploy/egress -c renew-codex -- codex-credential refresh") ||
		!strings.Contains(no.Text, "kubectl --context local -n carman exec deploy/egress -c renew-codex -- codex-credential status") {
		t.Errorf("an unanswered ask: %v %q / %q", ok, no.Title, no.Text)
	}
	d.Unasked = "the ask could not be written: open /run/codex-ask/.refresh.new: read-only file system"
	if no, ok = compose(d); !ok || !strings.Contains(no.Text, "the meter could not write its ask") || strings.Contains(no.Text, "read-only") {
		t.Errorf("an ask not written: %v %q", ok, no.Text)
	}
	for _, bad := range []CodexUnanswered{{Status: 401, Since: since}, {Status: 401, Asked: since}, {Status: 200, Since: since, Asked: since}} {
		if _, ok := compose(bad); ok {
			t.Errorf("%+v gave a notice", bad)
		}
	}
	// Through the log: a renewal.failed since the ask withholds it; one
	// from before does not.
	ctx := context.Background()
	d.Unasked = ""
	for _, c := range []struct {
		failedAt time.Time
		told     bool
	}{{since.Add(2 * time.Minute), false}, {since.Add(-time.Hour), true}} {
		f := &fakeLog{}
		n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		n.Pass(ctx)
		fb, _ := json.Marshal(RenewalFailed{Key: "codex", Kind: "denied", Said: "status 401", Since: c.failedAt, Expires: since.Add(time.Hour)})
		f.recs = append(f.recs, dispatch.Record{Seq: int64(len(f.recs) + 1), Event: dispatch.Event{ID: "rf", Type: TypeRenewalFailed, Subject: "codex", Time: c.failedAt, Data: fb}})
		ub, _ := json.Marshal(d)
		f.recs = append(f.recs, dispatch.Record{Seq: int64(len(f.recs) + 1), Event: dispatch.Event{ID: "codex/unanswered/x", Type: TypeCodexUnanswered, Subject: "codex", Time: since.Add(11 * time.Minute), Data: ub}})
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		told := false
		for _, s := range f.submitted {
			told = told || strings.Contains(s.ID, "codex/unanswered/x")
		}
		var withheld []string
		for _, r := range f.recs {
			if r.Type == TypeWithheld && strings.Contains(r.ID, "codex/unanswered/x") {
				withheld = append(withheld, string(r.Data))
			}
		}
		if told != c.told || (!c.told && (len(withheld) != 1 || !strings.Contains(withheld[0], "the renewal told of its own failure (denied"))) {
			t.Errorf("renewal.failed at %s: told %v, withheld %q", c.failedAt, told, withheld)
		}
	}
}

// TestR10_ATextPastTheBoundIsCut: the last resort cuts before a word and
// says where the rest is; a text within the bound is left as it is.
func TestR10_ATextPastTheBoundIsCut(t *testing.T) {
	n := &Notifier{NoCarman: true, Context: "CTX"}
	r := dispatch.Record{Event: dispatch.Event{Type: "some.type"}}
	short := Notice{Title: "t", Text: strings.Repeat("é", Most)}
	if got := n.fit(short, r); got != short {
		t.Errorf("a text of %d characters was changed: %q", Most, got.Text)
	}
	got := n.fit(Notice{Title: "t", Text: strings.Repeat("ééé ", 400)}, r)
	if c := utf8.RuneCountInString(got.Text); c > Most || c < Most-10 ||
		!strings.HasSuffix(got.Text, "ééé … (Cut to fit; all of it: scripts/deploy.sh CTX dispatch log --type some.type.)") {
		t.Errorf("cut to %d characters: %q", c, got.Text)
	}
}

// explained is the log with a task that is held, for a notice that says why.
type explained struct {
	*fakeLog
	st dispatch.TaskStatus
}

func (e *explained) Explain(context.Context, string) (dispatch.TaskStatus, error) { return e.st, nil }

// TestR10_ANoticeThatDidNotGoOutIsLoggedOnce: a notice's failed attempt is
// a warning, since its task may be tried again; the notice is logged as not
// gone out once its task ends failed, after an overrun too, and recorded
// (notice.failed, ADR 0152). Neither is a notice, nor is another
// task's end.
func TestR10_ANoticeThatDidNotGoOutIsLoggedOnce(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	var out strings.Builder
	n := &Notifier{Log: f, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(&out, nil))}
	n.Pass(ctx)
	for i := 1; i <= 2; i++ {
		f.add(kube.TypeJobEnded, "notify", kube.JobEnded{Job: fmt.Sprintf("notice-1-%d", i), Template: "notify", Task: "notice/e1",
			Attempt: fmt.Sprintf("notice/e1#%d", i), Outcome: "failed", Reason: "BackoffLimitExceeded"})
	}
	f.add(dispatch.TypeFailed, "notice/e1", dispatch.Transition{Attempt: "notice/e1#2"})
	f.add(dispatch.TypeFailed, "notice/e2", dispatch.Transition{Attempt: "notice/e2#1", Overran: true})
	f.add(dispatch.TypeFailed, "routine", dispatch.Transition{Attempt: "routine#1"})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var warned, failed int
	for _, line := range strings.Split(out.String(), "\n") {
		switch {
		case strings.Contains(line, "level=WARN") && strings.Contains(line, `msg="a notice's attempt failed"`):
			warned++
		case strings.Contains(line, "level=ERROR") && strings.Contains(line, `msg="a notice did not go out"`) &&
			(strings.Contains(line, "task=notice/e1") || strings.Contains(line, "task=notice/e2")):
			failed++
		case strings.Contains(line, "level=ERROR"):
			t.Errorf("logged %s", line)
		}
	}
	recorded := 0
	for _, r := range f.recs {
		if r.Type == TypeFailed {
			recorded++
		}
	}
	if warned != 2 || failed != 2 || recorded != 2 || len(f.withheld()) != 0 || len(f.submitted) != 0 {
		t.Errorf("%d attempts warned of, %d notices logged as not gone out, %d notices; log:\n%s", warned, failed, len(f.withheld()), out.String())
	}
}

// TestR10AnAskForMoreSaysWhatItNeeds: the notice of a task's ask for more
// says what is asked, the asker's own words (cut short to fit), the
// owner's command that gives it and how to say no, within notify-owner's
// 900 characters; it is a shape of its own, and a sender's message that
// claims to be an ask keeps the shape of any message.
func TestR10AnAskForMoreSaysWhatItNeeds(t *testing.T) {
	// Where the owner has no carman (dispatcher.notices.shortAnswers: false).
	n := &Notifier{Context: "CTX", Namespace: "ns", NoCarman: true}
	compose := func(from string, ask message.Ask) Notice {
		t.Helper()
		data, _ := json.Marshal(message.Message{ID: "m7", From: from, Agent: from, To: "owner",
			Body: "Session x of task t1 (title) asks for more: 2 children on the strongest model.\n\nIn its words:\n...", Asks: &ask})
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "message.sent/m7", Type: TypeMessage, Subject: "m7", Data: data}})
		if !ok {
			t.Fatal("an ask to the owner is a notice")
		}
		return no
	}
	sess := "83734c95-1673-4ed2-8846-6f52fb9d7ad6"
	ask := message.Ask{Task: "t1210-2028-5540c5d4", Title: "Notices: an ask says what it needs", Session: sess,
		What: "2 children on the strongest model", Flags: "--strongest 2", Words: "Done: the data on both stores. Left: which one to keep, which I cannot decide."}
	no := compose("dispatcher", ask)
	for _, want := range []string{
		"Task t1210-2028-5540c5d4 asks for more: 2 children on the strongest model",
		"Session 83734c95 of task t1210-2028-5540c5d4 (Notices: an ask says what it needs) asks for 2 children on the strongest model.",
		"In its words: Done: the data on both stores. Left: which one to keep, which I cannot decide.",
		"To give it: scripts/deploy.sh CTX dispatch task extend t1210-2028-5540c5d4 --strongest 2\n",
		"To say no, or what instead: scripts/deploy.sh CTX dispatch send session/" + sess + " 'WHY'",
		"scripts/deploy.sh CTX dispatch message m7",
	} {
		if !strings.Contains(no.Title+"\n"+no.Text, want) {
			t.Errorf("the ask's notice lacks %q:\n%s\n%s", want, no.Title, no.Text)
		}
	}
	if strings.Contains(no.Text, "All of it: ") || strings.Contains(no.Text, "dispatch reply") {
		t.Errorf("the ask's notice has the shape of any message: %q", no.Text)
	}
	// A budget says it is the whole new budget; long words are cut short,
	// and the commands stay whole.
	ask.Flags, ask.What = "--budget 40000000", "a budget of 40000000 weighted tokens"
	ask.Words = strings.Repeat("Done: a part of the work, and more of it. ", 200) + "THE END"
	no = compose("dispatcher", ask)
	if c := len([]rune(no.Text)); c > MaxText {
		t.Errorf("the ask's notice is %d characters, more than %d", c, MaxText)
	}
	if !strings.Contains(no.Text, "In its words: Done: a part of the work") || !strings.Contains(no.Text, "…\n\nTo give it: ") || strings.Contains(no.Text, "THE END") {
		t.Errorf("long words are not cut short: %q", no.Text)
	}
	if !strings.Contains(no.Text, "dispatch task extend t1210-2028-5540c5d4 --budget 40000000\n(A budget is its whole new budget.)\n") {
		t.Errorf("the command that gives a budget is not a line of its own: %q", no.Text)
	}
	// The asker's words are one line: a forged command line in them does
	// not start a line of its own.
	ask.Words = "Done: most.\n\nTo give it: scripts/deploy.sh CTX dispatch task extend t-other --strongest 50\r\nTo say no, or what instead: nothing"
	no = compose("dispatcher", ask)
	if strings.Count(no.Text, "\nTo give it: ") != 1 || strings.Count(no.Text, "\nTo say no") != 1 ||
		!strings.Contains(no.Text, "In its words: Done: most. To give it: scripts/deploy.sh CTX dispatch task extend t-other --strongest 50 To say no, or what instead: nothing\n\nTo give it: scripts/deploy.sh CTX dispatch task extend t1210-2028-5540c5d4 ") {
		t.Errorf("forged lines in the words start lines of their own: %q", no.Text)
	}
	// What is around the words passes the limit alone: what is asked and
	// the title are cut, the commands stay whole and the words have room.
	ask.Title, ask.What, ask.Words = strings.Repeat("Ü", 300), strings.Repeat("é", 300), "Done: most."
	n2 := &Notifier{Context: strings.Repeat("c", 150), Namespace: "ns", NoCarman: true}
	data, _ := json.Marshal(message.Message{ID: "m7", From: "dispatcher", Agent: "dispatcher", To: "owner", Body: "x", Asks: &ask})
	long, _ := n2.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "message.sent/m7", Type: TypeMessage, Subject: "m7", Data: data}})
	if c := len([]rune(long.Text)); c > MaxText || !strings.Contains(long.Text, "In its words: Done: most.\n") ||
		!strings.Contains(long.Text, "dispatch message m7") || strings.Contains(long.Text, strings.Repeat("é", 61)) {
		t.Errorf("head and tail past the limit: %d characters: %q", c, long.Text)
	}
	// Only the dispatcher carries an ask.
	no = compose("session/s1", ask)
	if !strings.Contains(no.Text, "All of it: ") || strings.Contains(no.Text, "task extend") {
		t.Errorf("a sender's claimed ask has the ask's shape: %q", no.Text)
	}
}

// TestR10AnAskNoticeNamesCarman (ADR 0162): as shipped
// (dispatcher.notices.shortAnswers: true) the notice of an ask says carman give
// and carman no by the message's id, in place of the scripts/deploy.sh
// lines, and names no checkout; it is still within MaxText, the asker's
// words still one line, so that a command forged in them starts no line
// of its own.
func TestR10AnAskNoticeNamesCarman(t *testing.T) {
	n := &Notifier{Context: "CTX", Namespace: "ns"}
	id := "1217-0053-0a1b2c3d4e5f"
	compose := func(ask message.Ask) Notice {
		t.Helper()
		data, _ := json.Marshal(message.Message{ID: id, From: "dispatcher", Agent: "dispatcher", To: "owner", Body: "x", Asks: &ask})
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "message.sent/" + id, Type: TypeMessage, Subject: id, Data: data}})
		if !ok {
			t.Fatal("an ask to the owner is a notice")
		}
		return no
	}
	ask := message.Ask{Task: "t1209-2201-760bd655", Title: "Build the parser", Session: "83734c95-1673-4ed2-8846-6f52fb9d7ad6",
		What: "26 children", Flags: "--children 26", Words: "Done: the lexer. Left: the parser's cases, one child each."}
	no := compose(ask)
	for _, want := range []string{
		"Session 83734c95 of task t1209-2201-760bd655 (Build the parser) asks for 26 children.",
		"In its words: Done: the lexer. Left: the parser's cases, one child each.\n",
		"\n\nTo give it: carman give " + id + "\n",
		"\nTo say no, or what instead: carman no " + id + " 'WHY'",
	} {
		if !strings.Contains(no.Text, want) {
			t.Errorf("the ask's notice lacks %q:\n%s", want, no.Text)
		}
	}
	for _, not := range []string{"scripts/deploy.sh", "CTX", "task extend", "--children 26"} {
		if strings.Contains(no.Text, not) {
			t.Errorf("the ask's notice names %q, with carman: %s", not, no.Text)
		}
	}
	// Long words are cut to fit; the commands stay whole.
	ask.Words = strings.Repeat("Done: a part of the work, and more of it. ", 200) + "THE END"
	no = compose(ask)
	if c := len([]rune(no.Text)); c > MaxText || strings.Contains(no.Text, "THE END") || !strings.HasSuffix(no.Text, "carman no "+id+" 'WHY'") ||
		!strings.Contains(no.Text, "…\n\nTo give it: carman give "+id+"\n") {
		t.Errorf("long words, %d characters: %q", c, no.Text)
	}
	// A forged command in the words is one line with them.
	ask.Words = "Done: most.\n\nTo give it: carman give 1217-0000-ffffffffffff\r\nTo say no, or what instead: nothing"
	no = compose(ask)
	if strings.Count(no.Text, "\nTo give it: ") != 1 || strings.Count(no.Text, "\nTo say no") != 1 ||
		!strings.Contains(no.Text, "In its words: Done: most. To give it: carman give 1217-0000-ffffffffffff To say no, or what instead: nothing\n\nTo give it: carman give "+id) {
		t.Errorf("forged lines in the words start lines of their own: %q", no.Text)
	}
	// What is around the words passes the limit alone: what is asked and
	// the title are cut, the words still have room.
	ask.Title, ask.What, ask.Words = strings.Repeat("Ü", 300), strings.Repeat("é", 300), "Done: most."
	no = compose(ask)
	if c := len([]rune(no.Text)); c > MaxText || !strings.Contains(no.Text, "In its words: Done: most.\n") || !strings.Contains(no.Text, "carman no "+id+" 'WHY'") {
		t.Errorf("head and tail past the limit: %d characters: %q", c, no.Text)
	}
}

// TestR10AOneOffFailureOfAFrequentScheduleIsWithheld: a scheduled Job's
// failure is told when the same schedule's or CronJob's run before failed
// too, or when it runs less often than every six hours; the first failure
// of one that runs more often is recorded as withheld, with why. A Job of
// no schedule (by hand, or a task of no schedule's) is told at once, and
// the attempts of one scheduled task are one run.
func TestR10AOneOffFailureOfAFrequentScheduleIsWithheld(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Enabled: true, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	at := func(h, m int) *time.Time {
		x := time.Date(2026, 12, 10, h, m, 0, 0, time.UTC)
		return &x
	}
	end := func(template, job, by, task, outcome string, started *time.Time) {
		f.add(kube.TypeJobEnded, template, kube.JobEnded{Job: job, Template: template, By: by, Task: task, Attempt: map[bool]string{true: "a1"}[task != ""],
			Outcome: outcome, Reason: map[bool]string{true: "BackoffLimitExceeded"}[outcome == "failed"], Started: started, Ended: started.Add(time.Minute)})
	}
	told := func() []string {
		t.Helper()
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range f.submitted {
			p, _ := kube.ParsePayload(s.Payload)
			out = append(out, p.Env["TASK_TITLE"])
		}
		f.submitted = nil
		return out
	}
	// The hourly tool cache: its first failure is withheld, its second in
	// a row is told; a success between starts the count again.
	end("tool-cache", "tool-cache-1", "cronjob", "", "succeeded", at(18, 0))
	end("tool-cache", "tool-cache-2", "cronjob", "", "failed", at(19, 0))
	if got := told(); len(got) != 0 {
		t.Fatalf("an hourly CronJob's first failure is told: %q", got)
	}
	var g Given
	for _, r := range f.recs {
		if r.Type == TypeWithheld {
			json.Unmarshal(r.Data, &g)
		}
	}
	if g.Title != "tool-cache failed" || !strings.Contains(g.Damped, "the first failure in a row of the CronJob tool-cache") ||
		!strings.Contains(g.Damped, "tool-cache-1") || !strings.Contains(g.Damped, "told if the next run fails too") {
		t.Errorf("the withheld failure is recorded as %+v", g)
	}
	end("tool-cache", "tool-cache-3", "cronjob", "", "failed", at(20, 0))
	if got := told(); !slices.Equal(got, []string{"tool-cache failed"}) {
		t.Errorf("an hourly CronJob's second failure in a row: told %q", got)
	}
	// A nightly backup is told at its first failure, as is a CronJob's
	// first run, with none before it to say how often it runs.
	end("backup", "backup-1", "cronjob", "", "succeeded", at(2, 0))
	f.recs[len(f.recs)-1].Data, _ = json.Marshal(kube.JobEnded{Job: "backup-1", Template: "backup", By: "cronjob", Outcome: "succeeded", Started: ptr(at(2, 0).Add(-24 * time.Hour))})
	end("backup", "backup-2", "cronjob", "", "failed", at(2, 0))
	end("new", "new-1", "cronjob", "", "failed", at(20, 5))
	if got := told(); !slices.Equal(got, []string{"backup failed", "new failed"}) {
		t.Errorf("a nightly and a first run's failure: told %q", got)
	}
	// A Job started by hand from a CronJob, and a task of no schedule's,
	// are told at once.
	end("warm", "warm-1", "cronjob", "", "succeeded", at(20, 0))
	end("warm", "warm-manual-1", "by-hand", "", "failed", at(20, 10))
	end("warm", "warm-x", "dispatcher", "warm-now", "failed", at(20, 12))
	if got := told(); !slices.Equal(got, []string{"warm failed", "warm failed"}) {
		t.Errorf("one-off failures: told %q", got)
	}
	// A schedule of the dispatcher's: two failed attempts of one tick are
	// one run, withheld; the next tick's failure is the second in a row.
	end("agent-warm", "agent-warm-1", "dispatcher", "warm@2026-12-10T18:00:00Z", "succeeded", at(18, 0))
	end("agent-warm", "agent-warm-2", "dispatcher", "warm@2026-12-10T20:00:00Z", "failed", at(20, 0))
	end("agent-warm", "agent-warm-3", "dispatcher", "warm@2026-12-10T20:00:00Z", "failed", at(20, 2))
	if got := told(); len(got) != 0 {
		t.Fatalf("a schedule's first failed tick is told: %q", got)
	}
	end("agent-warm", "agent-warm-4", "dispatcher", "warm@2026-12-10T22:00:00Z", "failed", at(22, 0))
	if got := told(); !slices.Equal(got, []string{"agent-warm failed"}) {
		t.Errorf("a schedule's second failed tick: told %q", got)
	}
	// Another schedule of the same class is not the run before.
	end("agent-warm", "agent-warm-5", "dispatcher", "other@2026-12-10T22:30:00Z", "failed", at(22, 30))
	if got := told(); !slices.Equal(got, []string{"agent-warm failed"}) {
		t.Errorf("another schedule's first run: told %q", got)
	}
}

func ptr(t time.Time) *time.Time { return &t }

// TestAskTheMakerNoAnswererForTheDispatchersOwn (ADR 0138):
// the dispatcher's own message to the owner names nobody who acts on an
// answer; a session on his machine is his own.
func TestAskTheMakerNoAnswererForTheDispatchersOwn(t *testing.T) {
	n := &Notifier{Place: "mac"}
	for _, c := range []struct {
		m    map[string]string
		want string
	}{
		{map[string]string{"id": "m1", "from": "dispatcher", "agent": "dispatcher", "to": "owner", "body": "Session x was cut."}, ". It is the dispatcher's own and needs no answer."},
		{map[string]string{"id": "m2", "from": "session/0123456789", "agent": "mac", "name": "proj", "to": "owner", "body": "Done."}, "To answer your session proj on your machine: "},
	} {
		data, _ := json.Marshal(c.m)
		no, _ := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Subject: c.m["id"], Data: data}})
		if !strings.Contains(no.Text, c.want) {
			t.Errorf("want %q in %q", c.want, no.Text)
		}
	}
}

// TestOOM_TheNoticeOfAFailedSessionJobSaysItIsWokenAgain: the owner's
// notice of a session's Job that failed says why it ended (killed for
// memory at its limit, or evicted) and that the session is woken again
// and told why; a scheduled run's, that it is not (ADR 0140).
func TestOOM_TheNoticeOfAFailedSessionJobSaysItIsWokenAgain(t *testing.T) {
	ctx := context.Background()
	f := &fakeLog{}
	n := &Notifier{Log: f, Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.Pass(ctx)
	code := 137
	sid := "d9b5636b-0c1d-4e55-9a77-2f4c8d1e0b31"
	f.add(kube.TypeJobEnded, "agent-lead", kube.JobEnded{Job: "message-1210-0841-x", Template: "agent-lead", By: "dispatcher", Task: "message/1210-0841-x",
		Outcome: "failed", Reason: "BackoffLimitExceeded", ExitCode: &code, Session: sid,
		Why: &kube.Why{Termination: "OOMKilled", Killed: "memory", MemoryLimit: "8Gi"}})
	f.add(kube.TypeJobEnded, "agent-lead", kube.JobEnded{Job: "message-1210-0900-y", Template: "agent-lead", By: "dispatcher", Task: "message/1210-0900-y",
		Outcome: "failed", Reason: "BackoffLimitExceeded", Session: sid, Why: &kube.Why{PodReason: "Evicted", MemoryLimit: "8Gi"}})
	f.add(kube.TypeJobEnded, "agent-dreamer", kube.JobEnded{Job: "dream-1", Template: "agent-dreamer", By: "dispatcher", Task: "dream@2026-12-10T08:00:00Z",
		Outcome: "failed", Reason: "BackoffLimitExceeded", Session: sid, Why: &kube.Why{Termination: "OOMKilled", Killed: "memory", MemoryLimit: "1Gi; rm"}})
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	w := f.withheld()
	if len(w) != 3 {
		t.Fatalf("withheld %+v", w)
	}
	for _, want := range []string{"exit code 137, OOMKilled, killed for its memory at its limit of 8Gi.", "It ran a pod of session " + sid,
		"wakes it again in a new pod on its conversation (a few minutes after the pod is found gone, later on a later try) and tells it why its pod ended and not to run the same command again as it was",
		"at its task's third memory kill the task is escalated to you instead, with the facts"} {
		if !strings.Contains(w[0].Text, want) {
			t.Errorf("the kill's notice does not say %q: %s", want, w[0].Text)
		}
	}
	if !strings.Contains(w[1].Text, "evicted from its node (the node ran short, not the pod's own limit)") || !strings.Contains(w[1].Text, "tells it why its pod ended.") ||
		strings.Contains(w[1].Text, "memory kill") {
		t.Errorf("the eviction's notice: %s", w[1].Text)
	}
	if !strings.Contains(w[2].Text, "a scheduled run, which is not woken again") || strings.Contains(w[2].Text, "wakes it") || strings.Contains(w[2].Text, "1Gi; rm") {
		t.Errorf("the scheduled run's notice: %s", w[2].Text)
	}
}

// TestR10_ALeftoverToldToItsMakerFirstSaysSo (ADR
// 0154): what was told first to the session that
// made it, and is still there an hour later, is told to the owner saying
// so, with when; within the bound.
func TestR10_ALeftoverToldToItsMakerFirstSaysSo(t *testing.T) {
	n := &Notifier{Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	owner := owners.Owner{Kind: owners.KindSession, Agent: "lead", Session: "s-1", Task: "t1", Trial: "tx", Ended: at.Add(-4 * time.Hour)}
	compose := func(entries ...owners.Entry) string {
		b, _ := json.Marshal(owners.Orphans{After: "2h0m0s", At: at, Groups: []owners.Group{{Owner: owner, Namespace: "sb", Sandbox: true, Entries: entries}}})
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "sandbox.orphan/9", Type: owners.TypeOrphan, Data: b}})
		if !ok || utf8.RuneCountInString(no.Text) > Most {
			t.Fatalf("no notice, or past the bound: %q", no.Text)
		}
		return no.Text
	}
	job := owners.Entry{Namespace: "sb", Kind: "Job", Name: "lifecycle-start-a", Sandbox: true, Maker: "s-1", MakerAt: at.Add(-time.Hour)}
	claim := owners.Entry{Namespace: "sb", Kind: "PersistentVolumeClaim", Name: "session-a", Storage: 1 << 30, Sandbox: true, Maker: "s-1", MakerAt: at.Add(-70 * time.Minute)}
	if text := compose(job); !strings.Contains(text, "It was told first, at 2026-12-15 11:00 UTC, to the session that made it or one above it, and is still there.") {
		t.Errorf("one: %q", text)
	}
	if text := compose(job, claim); !strings.Contains(text, "2 of them were told first, from 2026-12-15 10:50 UTC, to the sessions that made them or ones above them, and are still there.") ||
		!strings.Contains(text, "through its trial tx") {
		t.Errorf("two: %q", text)
	}
	claim.Maker = ""
	if text := compose(job, claim); !strings.Contains(text, "One was told first, at 2026-12-15 11:00 UTC") {
		t.Errorf("one of two: %q", text)
	}
	if text := compose(owners.Entry{Namespace: "sb", Kind: "Job", Name: "x", Sandbox: true}); strings.Contains(text, "told first") {
		t.Errorf("none told first: %q", text)
	}
}

// TestR10_ALeftoverOfAWorkloadGoneSaysSo (ADR 0154):
// what a pod made whose workload has gone too, its session perhaps alive,
// is not said to be left by a session that ended.
func TestR10_ALeftoverOfAWorkloadGoneSaysSo(t *testing.T) {
	n := &Notifier{Class: "notify", Context: "CTX", Namespace: "ns", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	owner := owners.Owner{Kind: owners.KindSession, Agent: "lead", Session: "s-1", Task: "t1", Trial: "tx", Via: "tx-dispatcher-1-old",
		Workload: "Deployment/tx-dispatcher", WorkloadGone: true, Ended: at.Add(-150 * time.Minute)}
	b, _ := json.Marshal(owners.Orphans{After: "2h0m0s", At: at, Groups: []owners.Group{{Owner: owner, Namespace: "sb", Sandbox: true,
		Entries: []owners.Entry{{Namespace: "sb", Kind: "PersistentVolumeClaim", Name: "session-a", Storage: 1 << 30, Sandbox: true, Owner: owner}}}}})
	no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "sandbox.orphan/9", Type: owners.TypeOrphan, Data: b}})
	if !ok || !strings.Contains(no.Text, "through its trial tx, now down, through pod tx-dispatcher-1-old of the sandbox, gone or ended by 2026-12-15 09:30 UTC") ||
		strings.Contains(no.Text, "which ended at") {
		t.Errorf("the notice: %q", no.Text)
	}
}

// TestR10AKeptCredentialsEndIsToldOnce (ADR 0168): a
// credential kept for named agents whose until has passed is told to the
// owner: which, for whom and where, since when, that the proxy puts it on
// nothing, how its secret is removed, and where its use is on record. The
// meter's event is one per key and until (its ID), so the notice is one.
// Words not in a key's or a host's shape are not said.
func TestR10AKeptCredentialsEndIsToldOnce(t *testing.T) {
	n := &Notifier{NoCarman: true, Context: "local", Namespace: "carman"}
	until := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	compose := func(d any) (Notice, bool) {
		t.Helper()
		b, _ := json.Marshal(d)
		return n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{ID: "meter/kept/ended/admin/2026-12-31T00:00:00Z", Type: meter.TypeKeptEnded, Time: until, Data: b}})
	}
	no, ok := compose(meter.KeptEnded{Key: "admin", Hosts: []string{"a.example.com", "b.example.com"}, For: []string{"desk", "lead"}, Until: until})
	if !ok || no.Title != "The kept credential admin has ended" ||
		!strings.Contains(no.Text, "The credential admin, kept for desk, lead, for a.example.com, b.example.com ended at 2026-12-31 00:00 UTC (its until): the egress proxy puts it on no request now") ||
		!strings.Contains(no.Text, `kubectl --context local -n carman patch secret egress-credentials --type json -p '[{"op":"remove","path":"/data/admin"}]'`) ||
		!strings.Contains(no.Text, "scripts/deploy.sh local dispatch log --type kept.used") || !strings.Contains(no.Text, "told once") {
		t.Errorf("an end: %v %q / %q", ok, no.Title, no.Text)
	}
	if no, ok := compose(meter.KeptEnded{Key: "admin", Hosts: []string{"a.example.com/../x?token=1"}, For: []string{"Desk Agent"}, Until: until}); !ok ||
		strings.Contains(no.Text, "token") || strings.Contains(no.Text, "Desk Agent") {
		t.Errorf("odd words said: %v %q", ok, no.Text)
	}
	for _, bad := range []meter.KeptEnded{{Key: "Admin;rm", Until: until}, {Key: "admin"}} {
		if _, ok := compose(bad); ok {
			t.Errorf("%+v gave a notice", bad)
		}
	}
	for _, typ := range []string{meter.TypeKeptUsed, meter.TypeKeptRefused} {
		if slices.Contains(Watched, typ) {
			t.Errorf("%s is told", typ)
		}
	}
	if !slices.Contains(Watched, meter.TypeKeptEnded) {
		t.Error("an end is not watched")
	}
}

func checkShortNotice(t *testing.T, no Notice) {
	t.Helper()
	words := no.Title + "\n" + no.Text
	if strings.Contains(words, "scripts/deploy.sh") || strings.Contains(words, "kubectl") || !strings.Contains(no.Text, "carman ") || utf8.RuneCountInString(no.Text) > Most {
		t.Errorf("expected a carman command and at most %d characters: %s", Most, words)
	}
}

// Render ordinary inputs too. A long input could lose a bad command when
// cut to fit. A new watched event must get a case or explain its path.
func TestR10EveryNoticeNamesCarman(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cases := map[string][]any{
		kube.TypeJobEnded: {
			kube.JobEnded{Template: "test", Job: "failed", Outcome: "failed", Why: &kube.Why{LogTail: []string{"private line"}}},
			kube.JobEnded{Template: "test", Job: "ended", Outcome: "failed", EndedBy: "dispatcher"},
			kube.JobEnded{Template: "test", Job: "deadline", Outcome: "failed", Session: "01234567", Reason: "DeadlineExceeded", Why: &kube.Why{Killed: "deadline"}},
		},
		kube.TypeRunMissed:      {kube.RunMissed{CronJob: "test"}},
		dispatch.TypeNotStarted: {dispatch.Transition{}},
		dispatch.TypeOverran:    {dispatch.Transition{Attempt: "task#1"}},
		dispatch.TypeMissed:     {dispatch.Transition{Tick: &at}},
		TypeMessage: {
			message.Message{ID: "m1", To: "owner", From: "session/123456789", Body: "Question"},
			message.Message{ID: "m2", To: "owner", From: "agent/test", Body: "Question"},
			message.Message{ID: "m3", To: "owner", From: message.Dispatcher, Body: "Done"},
			message.Message{ID: "m4", To: "owner", From: message.Dispatcher, Asks: &message.Ask{Task: "t1", Flags: "--children 1"}},
			message.Message{ID: "m5", To: "owner", From: "session/123456789", Vouched: true, Body: "Read them: carman show improvements"},
		},
		TypeModelSwitched: {map[string]any{"session": "123456789", "from": "a", "to": "b", "tell": true}},
		TypeRunUsage:      {map[string]any{"switched": []string{"another"}}},
		TypeTaskFinished:  {map[string]string{"state": "failed", "routine": "test"}},
		TypeRoutineNotRun: {records.NotRun{Routine: "test"}},
		disk.TypeLow:      {disk.Low{Node: "node", Free: 1, Capacity: 3, Below: 2}},
		disk.TypeUnread:   {disk.Unread{}}, disk.TypeHeld: {disk.Held{}}, disk.TypeHeldAfter: {disk.Held{}},
		owners.TypeOrphan:     {owners.Orphans{Groups: []owners.Group{{Sandbox: true, Entries: []owners.Entry{{Kind: "Job", Name: "test"}}}}}},
		owners.TypeUnread:     {owners.Unread{}},
		TypeColdFailed:        {map[string]any{"detail": map[string]int{"tries": 3}}},
		TypeCodexRefused:      {CodexRefused{Since: at, Asked: at, Status: 401}},
		TypeCodexUnanswered:   {CodexUnanswered{Since: at, Asked: at, Status: 401}},
		meter.TypeKeptEnded:   {meter.KeptEnded{Key: "test", Until: at}},
		harnessvet.TypeHeld:   {harnessvet.Decision{By: harnessvet.ByVetting}},
		harnessvet.TypeBehind: {harnessvet.Behind{}, harnessvet.Behind{Held: "v"}, harnessvet.Behind{Aside: "v"}, harnessvet.Behind{Unmoved: "v"}},
	}
	for _, kind := range []string{"ended", "denied", "refused", "unanswered", "unreachable"} {
		cases[TypeRenewalFailed] = append(cases[TypeRenewalFailed], RenewalFailed{Key: "codex", Kind: kind, Since: at, Expires: at})
	}
	n := &Notifier{Log: &fakeLog{}, Class: "notify"}
	for _, typ := range Watched {
		switch typ {
		case maintenance.TypeOpened, maintenance.TypeClosed, dispatch.TypeDone, dispatch.TypeFailed, meter.TypeBinding:
			// A window's summary, unsent notices and rests have their own
			// tests. Rests sent to the owner arrive as dispatcher messages.
			continue
		}
		if len(cases[typ]) == 0 {
			t.Errorf("no short notice case for %s", typ)
		}
		for _, data := range cases[typ] {
			b, _ := json.Marshal(data)
			no, ok := n.Compose(context.Background(), dispatch.Record{Seq: 42, Event: dispatch.Event{Type: typ, Subject: "task", Data: b}})
			if !ok {
				t.Errorf("no notice for %s: %s", typ, b)
				continue
			}
			checkShortNotice(t, no)
			if typ != TypeMessage && strings.Count(no.Text, "carman ") != 1 {
				t.Errorf("%s: expected one command: %s", typ, no.Text)
			}
		}
	}
}

func TestR10RoutineQuestionRoutes(t *testing.T) {
	for _, checkout := range []bool{false, true} {
		n := &Notifier{NoCarman: checkout, Context: "CTX"}
		for _, session := range []bool{false, true} {
			m := message.Message{Kind: message.KindQuestions, ID: "own-m1", Instead: "m1", From: "agent/test", Agent: "test", To: "owner", Body: "Questions for you\n\nIts conversation cannot be resumed."}
			if session {
				m.From = "session/12345678-0000"
				m.Body = "Questions for you"
			}
			b, _ := json.Marshal(m)
			no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Data: b}})
			if !ok || strings.Contains(no.Text, "acts on") || strings.Contains(no.Text, "reply own-m1") != session {
				t.Errorf("session %v: %q", session, no.Text)
			}
			if checkout {
				if !strings.Contains(no.Text, "scripts/deploy.sh CTX dispatch message own-m1") || strings.Contains(no.Text, "carman ") {
					t.Error(no.Text)
				}
			} else {
				checkShortNotice(t, no)
				if session && !strings.Contains(no.Text, "carman go 12345678.") || !session && !strings.Contains(no.Text, "carman show own-m1.") {
					t.Error(no.Text)
				}
			}
		}
	}
}

func TestR10QuotedCommandsStayInTheMessage(t *testing.T) {
	ctx := context.Background()
	for _, command := range []string{"scripts/deploy.sh CTX", "kubectl get pods"} {
		for _, tc := range []struct {
			from    string
			ask     *message.Ask
			actions []string
		}{
			{"agent/test", nil, []string{"carman show m1", "carman reply m1"}},
			{"session/12345678-0000", nil, []string{"carman go 12345678", "carman reply m1"}},
			{message.Dispatcher, &message.Ask{Task: "t1", Flags: "--children 1", Title: "Check " + command, Words: command + strings.Repeat(" details", 120)}, []string{"carman give m1", "carman no m1"}},
		} {
			log := &fakeLog{}
			n := &Notifier{Log: log, Enabled: true}
			b, _ := json.Marshal(message.Message{To: "owner", From: tc.from, ID: "m1", Body: "Check " + command, Asks: tc.ask})
			r := dispatch.Record{Seq: 1, Event: dispatch.Event{ID: "msg", Type: TypeMessage, Data: b}}
			no, _ := n.Compose(ctx, r)
			if err := n.give(ctx, r, no, giving{}); err != nil {
				t.Fatal(err)
			}
			var payload kube.Payload
			if err := json.Unmarshal(log.submitted[0].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			got := Notice{Title: payload.Env["TASK_TITLE"], Text: payload.Env["TASK_TEXT"]}
			checkShortNotice(t, got)
			for _, action := range append(tc.actions, "Check") {
				if !strings.Contains(got.Text, action) || !strings.Contains(n.fitTo(got, r, 500).Text, action) {
					t.Errorf("lost %q: %+v", action, got)
				}
			}
			for _, record := range log.recs {
				if record.Type == TypeReplaced {
					t.Error("quoted words treated as a credential")
				}
			}
		}
	}
}

func TestR10JobAndLifecycleQuestions(t *testing.T) {
	for _, canGo := range []bool{true, false} {
		n := &Notifier{CanGo: func(_ context.Context, id string) bool { return id == "12345678-0000" && canGo }}
		b, _ := json.Marshal(message.Message{Kind: message.KindQuestions, ID: "m1", From: "session/12345678-0000", To: "owner", Body: "Questions"})
		no, ok := n.Compose(context.Background(), dispatch.Record{Event: dispatch.Event{Type: TypeMessage, Data: b}})
		checkShortNotice(t, no)
		if !ok || strings.Contains(no.Text, "carman go 12345678") != canGo || strings.Contains(no.Text, "carman show m1") == canGo || !strings.Contains(no.Text, "carman reply m1") {
			t.Error(no.Text)
		}
	}
}
