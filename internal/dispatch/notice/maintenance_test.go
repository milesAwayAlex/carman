package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/owners"
)

// windowLog is a log in memory for the notices and the maintenance
// windows both: an ID it has is not written again.
type windowLog struct {
	recs      []dispatch.Record
	submitted []dispatch.TaskSpec
	tasks     map[string]dispatch.TaskStatus
	marks     map[string][]byte
}

func (l *windowLog) Emit(_ context.Context, e dispatch.Event) error {
	for _, r := range l.recs {
		if r.ID == e.ID {
			return nil
		}
	}
	l.recs = append(l.recs, dispatch.Record{Seq: int64(len(l.recs) + 1), Event: e})
	return nil
}
func (l *windowLog) add(typ, subject string, at time.Time, data any) dispatch.Record {
	b, _ := json.Marshal(data)
	e := dispatch.Event{ID: fmt.Sprintf("%s/%s/%d", typ, subject, len(l.recs)), Type: typ, Subject: subject, Time: at, Data: b}
	l.Emit(context.Background(), e)
	return l.recs[len(l.recs)-1]
}
func (l *windowLog) Last(_ context.Context, typ string, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if typ == "" || r.Type == typ {
			out = append(out, r)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}
func (l *windowLog) Before(_ context.Context, typ, subject string, before int64, n int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for i := len(l.recs) - 1; i >= 0 && len(out) < n; i-- {
		if r := l.recs[i]; r.Seq < before && r.Type == typ && r.Subject == subject {
			out = append(out, r)
		}
	}
	return out, nil
}
func (l *windowLog) Event(_ context.Context, id string) (dispatch.Record, bool, error) {
	for _, r := range l.recs {
		if r.ID == id {
			return r, true, nil
		}
	}
	return dispatch.Record{}, false, nil
}
func (l *windowLog) EventsOfTypes(_ context.Context, after int64, types []string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range l.recs {
		if r.Seq > after && slices.Contains(types, r.Type) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (l *windowLog) Explain(_ context.Context, id string) (dispatch.TaskStatus, error) {
	if st, ok := l.tasks[id]; ok {
		return st, nil
	}
	return dispatch.TaskStatus{}, dispatch.ErrNotFound
}
func (l *windowLog) Submit(_ context.Context, t dispatch.TaskSpec) error {
	for _, s := range l.submitted {
		if s.ID == t.ID {
			return nil
		}
	}
	l.submitted = append(l.submitted, t)
	return nil
}
func (l *windowLog) Mark(_ context.Context, name string, v any) (bool, error) {
	b, ok := l.marks[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}
func (l *windowLog) SetMark(_ context.Context, name string, v any) error {
	l.marks[name], _ = json.Marshal(v)
	return nil
}

// sent are the notices handed on since the n-th, by title and text.
func (l *windowLog) sent(from int) []Notice {
	var out []Notice
	for _, t := range l.submitted[from:] {
		var p kube.Payload
		json.Unmarshal(t.Payload, &p)
		out = append(out, Notice{Title: p.Env["TASK_TITLE"], Text: p.Env["TASK_TEXT"], Urgency: p.Env["TASK_URGENCY"], Event: t.ID})
	}
	return out
}

func (l *windowLog) of(typ string) []Given {
	var out []Given
	for _, r := range l.recs {
		if r.Type == typ {
			var g Given
			json.Unmarshal(r.Data, &g)
			out = append(out, g)
		}
	}
	return out
}

func titles(ns []Notice) []string {
	var out []string
	for _, n := range ns {
		out = append(out, n.Title)
	}
	return out
}

var w0 = time.Date(2026, 12, 10, 7, 40, 0, 0, time.UTC)

func windowed(t *testing.T) (*windowLog, *Notifier, *maintenance.Service, *time.Time) {
	t.Helper()
	now := w0.Add(-time.Hour)
	l := &windowLog{tasks: map[string]dispatch.TaskStatus{}, marks: map[string][]byte{}}
	clock := func() time.Time { return now }
	svc := &maintenance.Service{Log: l, Namespace: "agents", Readings: []string{"agent-usage"}, Now: clock}
	n := &Notifier{Log: l, Enabled: true, Class: "notify", Context: "CTX", Namespace: "agents", Maintenance: svc, Now: clock,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := n.Pass(context.Background()); err != nil { // the first pass starts at the end
		t.Fatal(err)
	}
	return l, n, svc, &now
}

func failed(l *windowLog, tmpl, task string, at time.Time) dispatch.Record {
	one := 255
	return l.add(kube.TypeJobEnded, tmpl, at, kube.JobEnded{Job: tmpl + "-" + at.Format("150405"), Template: tmpl, By: "dispatcher", Task: task, Outcome: "failed",
		Reason: "BackoffLimitExceeded", ExitCode: &one, Ended: at})
}

// TestR10AMaintenanceWindowTellsTheOwnerOnce: the incident's planned stop
// again. While the window is open, the Jobs the stop ended are recorded
// as failed and their notices held, each recorded with the window
// (notice.withheld); a message to the owner, a disk low, objects with no
// owner and a failure from before the window opened are told at once. At
// its end one notice says what failed, what came back and what has not,
// and not what the closer said of the resumption; after the grace, what
// has still not come back is told as usual, once.
func TestR10AMaintenanceWindowTellsTheOwnerOnce(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	session := func(id string) dispatch.TaskSpec {
		return dispatch.TaskSpec{Payload: json.RawMessage(`{"env":{"TASK_SESSION":"` + id + `"}}`)}
	}
	for _, s := range []string{"s1", "s2", "s3", "s4"} {
		l.tasks["lifecycle-start/"+s] = dispatch.TaskStatus{Spec: session(s), State: dispatch.Failed}
	}
	// A failure from before: told, and not held by a window opened after.
	failed(l, "agent-old", "", w0.Add(-time.Minute))
	*now = w0
	if _, err := svc.Open(ctx, "place/host", "", "the VM is given 8 CPUs", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	*now = w0.Add(6 * time.Minute)
	for _, s := range []string{"s1", "s2", "s3", "s4"} {
		failed(l, "agent-platform", "lifecycle-start/"+s, w0.Add(4*time.Minute))
	}
	failed(l, "session-tier", "", w0.Add(4*time.Minute))
	l.add(TypeMessage, "m1", w0.Add(5*time.Minute), map[string]string{"id": "m1", "from": "session/abcdef0123", "agent": "desk", "to": "owner", "body": "The report is ready"})
	l.add(disk.TypeLow, "", w0.Add(5*time.Minute), disk.Low{Node: "n1", Free: 10 << 30, Capacity: 100 << 30, Below: 15 << 30, Filesystem: "node"})
	l.add(owners.TypeOrphan, "", w0.Add(5*time.Minute), owners.Orphans{Groups: []owners.Group{{Sandbox: true, Namespace: "box", Owner: owners.Owner{Kind: owners.KindNone, Why: "none"},
		Entries: []owners.Entry{{Kind: "Pod", Name: "p"}}}}})
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := titles(l.sent(0)), []string{"agent-old failed", "A message from agent desk (abcdef01): The report is ready", "A node of the cluster has 10.0 GiB of disk free on its node filesystem", "1 object in the agents' sandbox with no owner alive"}; !slices.Equal(got, want) {
		t.Fatalf("told while the window is open: %q, want %q", got, want)
	}
	held := l.of(TypeWithheld)
	if len(held) != 5 {
		t.Fatalf("held: %+v", held)
	}
	for _, g := range held {
		if g.Window != "1" || g.EventSeq == 0 || g.Title == "" {
			t.Errorf("a hold not recorded with its window: %+v", g)
		}
	}
	// Two sessions come back (one woken, one opened again), and the
	// copy is made again; then the opener closes it, saying all is back.
	l.tasks["message/m2"] = dispatch.TaskStatus{Spec: session("s1"), State: dispatch.Running}
	l.tasks["lifecycle-start/s2/1"] = dispatch.TaskStatus{Spec: session("s2"), State: dispatch.Running}
	l.add(dispatch.TypeStarted, "message/m2", w0.Add(7*time.Minute), dispatch.Transition{})
	l.add(dispatch.TypeStarted, "lifecycle-start/s2/1", w0.Add(7*time.Minute), dispatch.Transition{})
	l.add(kube.TypeJobEnded, "session-tier", w0.Add(8*time.Minute), kube.JobEnded{Job: "tier-2", Template: "session-tier", Outcome: "succeeded"})
	*now = w0.Add(9 * time.Minute)
	if _, err := svc.Close(ctx, "place/host", false, "everything is back, I watched it"); err != nil {
		t.Fatal(err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	end := l.sent(4)
	if len(end) != 1 {
		t.Fatalf("at the end: %q", titles(end))
	}
	s := end[0]
	if s.Title != "Maintenance ended: 5 failed, 2 not back yet" || len([]rune(s.Text)) > Most || s.Urgency != "today" {
		t.Errorf("the notice at the end: %q (%d characters, %s)", s.Title, len([]rune(s.Text)), s.Urgency)
	}
	for _, want := range []string{"Maintenance window 1, opened by place/host at 2026-12-10 07:40 UTC (the VM is given 8 CPUs), ended at 2026-12-10 07:49 UTC, closed by place/host, after 9 min.",
		"5 things failed (5 Jobs or pods)", "Back, as the dispatcher checked: 3.", "Not back yet: session s3's pod (agent-platform); session s4's pod (agent-platform).",
		"What is not back by 2026-12-10 08:04 UTC is told then as usual.", "The detail: scripts/deploy.sh CTX dispatch maintenance show 1."} {
		if !strings.Contains(s.Text, want) {
			t.Errorf("the notice at the end lacks %q: %s", want, s.Text)
		}
	}
	if strings.Contains(s.Text, "I watched it") {
		t.Errorf("the closer's word is told as the dispatcher's: %s", s.Text)
	}
	// One more comes back within the grace; the other has not by its end.
	l.tasks["lifecycle-start/s3"] = dispatch.TaskStatus{Spec: session("s3"), State: dispatch.Running}
	*now = w0.Add(9*time.Minute + maintenance.Grace - time.Second)
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := l.sent(5); len(got) != 0 {
		t.Fatalf("told within the grace: %q", titles(got))
	}
	*now = w0.Add(9*time.Minute + maintenance.Grace)
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after := l.sent(5)
	if len(after) != 1 || after[0].Title != "agent-platform failed" || !strings.Contains(after[0].Text, "Held in maintenance window 1, and not back within 15 min of its end.") ||
		!strings.HasPrefix(after[0].Event, "notice/job.ended/") || !strings.HasSuffix(after[0].Event, "/after/1") || len([]rune(after[0].Text)) > Most {
		t.Fatalf("told after the grace: %+v", after)
	}
	w, _, _ := svc.Window(ctx, "1")
	if w.Settled == nil || len(w.Settled.Back) != 4 || len(w.Settled.Told) != 1 {
		t.Errorf("settled: %+v", w.Settled)
	}
	if sent := l.of(TypeSent); sent[len(sent)-1].Window != "1" {
		t.Errorf("the notice told after the grace is not recorded with its window: %+v", sent[len(sent)-1])
	}
	// A failure in the window recorded after it is settled is told as
	// usual: nothing is held after.
	failed(l, "agent-late", "", w0.Add(8*time.Minute))
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := l.sent(6); len(got) != 1 || got[0].Title != "agent-late failed" || strings.Contains(got[0].Text, "maintenance") {
		t.Errorf("after the window was settled: %q", titles(got))
	}
}

// TestR10AWindowEndsAtItsCap: nobody closed it; it ends at the cap
// whatever happens, and what fails after is told at once. With nothing
// held, the notice at its end says so, briefly.
func TestR10AWindowEndsAtItsCap(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	*now = w0
	if _, err := svc.Open(ctx, "owner", "", "a deploy", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// The dispatcher was itself down past the cap: what failed after the
	// cap is told, what failed before it is held.
	*now = w0.Add(maintenance.Cap + 5*time.Minute)
	failed(l, "agent-before", "", w0.Add(maintenance.Cap-time.Minute))
	failed(l, "agent-after", "", w0.Add(maintenance.Cap+time.Minute))
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := l.sent(0)
	if len(got) != 2 || got[0].Title != "agent-after failed" || !strings.HasPrefix(got[1].Title, "Maintenance ended: 1 failed") {
		t.Fatalf("past the cap: %q", titles(got))
	}
	if !strings.Contains(got[1].Text, "at its cap of 30 min, after 30 min, expected 10 min.") {
		t.Errorf("the notice at its end: %s", got[1].Text)
	}
	w, _, _ := svc.Window(ctx, "1")
	if w.Closed == nil || w.Closed.By != "cap" {
		t.Errorf("closed: %+v", w.Closed)
	}
	// One with nothing held, once the first is settled: what it held
	// and did not come back is told first.
	*now = w0.Add(maintenance.Cap + maintenance.Cooldown)
	if _, err := svc.Open(ctx, "owner", "", "a quiet one", 5*time.Minute); err == nil || !strings.Contains(err.Error(), "not yet settled") {
		t.Fatalf("opened over an unsettled one: %v", err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Open(ctx, "owner", "", "a quiet one", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(3 * time.Minute)
	if _, err := svc.Close(ctx, "owner", true, ""); err != nil {
		t.Fatal(err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got = l.sent(2)
	if len(got) != 2 || got[0].Title != "agent-before failed" {
		t.Fatalf("after the first window's grace, and the second's end: %q", titles(got))
	}
	last := got[1]
	if last.Title != "Maintenance ended: nothing failed" || last.Urgency != "whenever" || !strings.Contains(last.Text, "Nothing that a stop explains failed while it was open.") {
		t.Errorf("a quiet window: %+v", last)
	}
}

// TestR10WhileNoticesAreOffAWindowStillRecords: with notices off, the
// holds, the notice at the end and what is told after are each recorded
// as notice.withheld, under IDs of their own.
func TestR10WhileNoticesAreOffAWindowStillRecords(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	n.Enabled = false
	*now = w0
	svc.Open(ctx, "owner", "", "a deploy", 10*time.Minute)
	failed(l, "agent-x", "", w0.Add(time.Minute))
	*now = w0.Add(2 * time.Minute)
	svc.Close(ctx, "owner", true, "")
	n.Pass(ctx)
	*now = w0.Add(2*time.Minute + maintenance.Grace)
	n.Pass(ctx)
	ws := l.of(TypeWithheld)
	if len(l.submitted) != 0 || len(ws) != 3 || ws[0].Window != "1" || !strings.HasPrefix(ws[1].Title, "Maintenance ended") || ws[2].Title != "agent-x failed" || ws[2].Window != "1" {
		t.Errorf("with notices off: %d sent, %+v", len(l.submitted), ws)
	}
	w, _, _ := svc.Window(ctx, "1")
	if held, err := svc.Held(ctx, w); err != nil || len(held) != 1 {
		t.Errorf("held, listed with notices off: %+v %v", held, err)
	}
}

// TestR10TheNoticeAtTheEndIsShort: a long reason and many held still
// fit what notify-owner takes.
func TestR10TheNoticeAtTheEndIsShort(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	*now = w0
	if _, err := svc.Open(ctx, "place/host", "", strings.Repeat("a very long reason ", 15), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		failed(l, strings.Repeat("agent-with-a-long-name-", 4)+string(rune('a'+i%26)), "", w0.Add(time.Duration(i)*time.Second))
	}
	*now = w0.Add(5 * time.Minute)
	svc.Close(ctx, "place/host", false, "")
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := l.sent(0)
	if len(got) != 1 || len([]rune(got[0].Text)) > Most || !strings.Contains(got[0].Text, "and 37 more") || !strings.HasSuffix(got[0].Text, "dispatch maintenance show 1.") {
		t.Fatalf("%d notices; the one at the end, %d characters: %s", len(got), len([]rune(got[0].Text)), got[0].Text)
	}
}

// TestR10ANoticeFitsInBytes: the limit is kept in bytes, so that a text
// of characters wider than a byte fits whatever notify-owner counts, and
// is cut at a character's start.
func TestR10ANoticeFitsInBytes(t *testing.T) {
	tail := " The detail: x."
	got := fit(strings.Repeat("é", Most), tail)
	if len(got) > Most || !utf8.ValidString(got) || !strings.HasSuffix(got, "…"+tail) {
		t.Fatalf("%d bytes, valid %v: %q", len(got), utf8.ValidString(got), got[len(got)-40:])
	}
	if short := fit("short", tail); short != "short"+tail {
		t.Errorf("a short text: %q", short)
	}
}

// TestR10AHoldWhoseEventIsGoneIsTold: a hold whose event the log no
// longer has where the hold says is not back, and is told after the
// grace rather than dropped.
func TestR10AHoldWhoseEventIsGoneIsTold(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	*now = w0
	w, err := svc.Open(ctx, "place/host", "", "a deploy", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	l.add(TypeWithheld, "x", w0.Add(time.Minute), map[string]any{"title": "agent-x failed", "event": "job.ended/agent-x/7", "about": kube.TypeJobEnded, "window": w.ID, "event_seq": 999})
	*now = w0.Add(5 * time.Minute)
	if _, err := svc.Close(ctx, "place/host", false, ""); err != nil {
		t.Fatal(err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if end := l.sent(0); len(end) != 1 || !strings.Contains(end[0].Title, "1 not back yet") {
		t.Fatalf("at the end: %+v", end)
	}
	*now = w0.Add(5*time.Minute + maintenance.Grace)
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after := l.sent(1)
	if len(after) != 1 || after[0].Title != "agent-x failed" || !strings.Contains(after[0].Text, "not in the log") || !strings.Contains(after[0].Text, "Held in maintenance window 1") {
		t.Fatalf("after the grace: %+v", after)
	}
	if w, _, _ := svc.Window(ctx, w.ID); w.Settled == nil || len(w.Settled.Told) != 1 {
		t.Errorf("settled: %+v", w.Settled)
	}
}

// windowSessions are the lifecycle's sessions as the windows read them.
type windowSessions map[string]records.Session

func (w windowSessions) Session(_ context.Context, id string) (records.Session, bool, error) {
	x, ok := w[id]
	return x, ok, nil
}
func (windowSessions) Children(context.Context, string) ([]records.Task, error) { return nil, nil }
func (windowSessions) Timed(context.Context, string) ([]message.Timed, error)   { return nil, nil }

// TestR10AnIdleSessionIsNotToldNotBack (ADR new-after-stop-noise): the
// planned stop of a VM where one session's pod was the owner's attended
// conversation, idle, and another's was in a turn. The notice at the
// window's end counts the idle one with what is back, saying it is not
// needed back, and names only the other as not back; after the grace only
// the other is told.
func TestR10AnIdleSessionIsNotToldNotBack(t *testing.T) {
	ctx := context.Background()
	l, n, svc, now := windowed(t)
	svc.Sessions = windowSessions{
		"417c2398-idle": {ID: "417c2398-idle", Task: "t-studio", Tier: records.TierHot, Activity: records.NoHarn},
		"7fcf7cf0-busy": {ID: "7fcf7cf0-busy", Task: "t-lead", Tier: records.TierHot, Activity: records.NoHarn, TurnFailed: w0.Add(5 * time.Minute)},
	}
	for _, s := range []string{"417c2398-idle", "7fcf7cf0-busy"} {
		l.tasks["lifecycle-wake/"+s] = dispatch.TaskStatus{Spec: dispatch.TaskSpec{Payload: json.RawMessage(`{"env":{"TASK_SESSION":"` + s + `"}}`)}, State: dispatch.Failed}
	}
	*now = w0
	if _, err := svc.Open(ctx, "place/host", "", "the VM is stopped", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	*now = w0.Add(3 * time.Minute)
	failed(l, "agent-studio", "lifecycle-wake/417c2398-idle", w0.Add(2*time.Minute))
	failed(l, "agent-lead", "lifecycle-wake/7fcf7cf0-busy", w0.Add(2*time.Minute))
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Close(ctx, "place/host", false, ""); err != nil {
		t.Fatal(err)
	}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	end := l.sent(0)
	if len(end) != 1 || end[0].Title != "Maintenance ended: 2 failed, 1 not back yet" {
		t.Fatalf("at the end: %q", titles(end))
	}
	for _, want := range []string{"Back, as the dispatcher checked: 1 (1 session idle when its pod went, not needed back: woken when something calls for it).",
		"Not back yet: session 7fcf7cf0's pod (agent-lead)."} {
		if !strings.Contains(end[0].Text, want) {
			t.Errorf("the notice at the end lacks %q: %s", want, end[0].Text)
		}
	}
	if strings.Contains(end[0].Text, "417c2398") {
		t.Errorf("the idle session is named: %s", end[0].Text)
	}
	*now = w0.Add(3*time.Minute + maintenance.Grace)
	for range 2 {
		if err := n.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after := l.sent(1)
	if len(after) != 1 || after[0].Title != "agent-lead failed" {
		t.Fatalf("told after the grace: %q", titles(after))
	}
	w, _, _ := svc.Window(ctx, "1")
	if w.Settled == nil || len(w.Settled.Back) != 1 || len(w.Settled.Told) != 1 {
		t.Errorf("settled: %+v", w.Settled)
	}
	// Cold since: still not needed back, and said so.
	svc.Sessions = windowSessions{"417c2398-idle": {ID: "417c2398-idle", Task: "t-studio", Tier: records.TierCold}}
	held, err := svc.Held(ctx, w)
	if err != nil || len(held) != 2 || !held[0].Back.OnDemand || !strings.Contains(held[0].Back.How, "(it is cold)") {
		t.Errorf("held: %+v %v", held, err)
	}
}
