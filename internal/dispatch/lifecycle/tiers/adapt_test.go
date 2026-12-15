package tiers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// R6: through the lifecycle's own records, a finished task's session goes
// cold, each step one lifecycle.session event with the record's change, and
// comes back on a new volume when woken.
func TestR6_ThroughTheRecords(t *testing.T) {
	ctx := context.Background()
	// The store in memory stamps the real clock's time (a task's end, a
	// session's start): the test's clock starts from it.
	base := time.Now().UTC().Truncate(time.Second)
	c := &clock{t: base}
	mem := records.NewMemory()
	svc := &records.Service{Store: mem, Now: c.now}
	task, err := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: "a task", Done: "it is done", Agent: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := svc.StartSession(ctx, task.ID, records.Profile{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	vol := "session-" + s.ID
	// The runner's part: its pod ended after a turn, its volume stays.
	if _, err := svc.SessionEvent(ctx, s.ID, "hot", nil, func(rs *records.Session) error {
		rs.Tier, rs.Volume, rs.LastRequest, rs.PromptTokens = records.TierHot, vol, base, 120_000
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FinishAs(ctx, "dispatcher", task.ID, records.Done, records.Result{First: "done"}); err != nil {
		t.Fatal(err)
	}
	rn := newFakeRunner(vol)
	p := Defaults()
	p.Repository, p.Poll = "s3:https://store.example/b", time.Millisecond
	r := &Reconciler{Store: Records{Service: svc}, Runner: rn, Params: p, Now: c.now}

	// A leftover the sweep deletes is on the log, under its session, which
	// need have no record.
	rn.objects = []Object{{Kind: ObjectVolume, Name: "session-0000aaaa-2", Session: "0000aaaa", Created: base.Add(-2 * time.Hour)},
		{Kind: ObjectVolume, Name: vol, Session: s.ID, Created: base.Add(-2 * time.Hour)}}
	if err := r.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	swept := 0
	for _, e := range mem.Events() {
		if e.Type == records.SessionPrefix+KindSwept {
			swept++
			if e.Subject != "0000aaaa" || !strings.Contains(string(e.Data), "session-0000aaaa-2") {
				t.Errorf("the sweep's event: %s %s", e.Subject, e.Data)
			}
		}
	}
	if swept != 1 || !rn.volumes[vol] {
		t.Fatalf("swept %d on record; the session's own volume kept: %v", swept, rn.volumes[vol])
	}
	rn.objects = nil

	c.add(66 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r)
	got, _, err := svc.Session(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tier != records.TierCold || got.Volume != "" || got.Cold == nil || got.Cold.Snapshot != "5e5e" || got.Cold.Repository != p.Repository || got.Tiering != nil {
		t.Fatalf("cold in the records: %+v cold %+v tiering %+v", got, got.Cold, got.Tiering)
	}
	var kinds []string
	for _, e := range mem.Events() {
		if strings.HasPrefix(e.Type, records.SessionPrefix) && e.Subject == s.ID {
			kinds = append(kinds, strings.TrimPrefix(e.Type, records.SessionPrefix))
		}
	}
	if want := []string{"started", "hot", "ended", KindCopying, KindCold, KindVolumeDeleted}; !slices.Equal(kinds, want) {
		t.Fatalf("events %v, want %v", kinds, want)
	}

	// Woken: restored to a new volume, hot on it.
	rn.onResult = func(n string) { rn.finish(n, 0, saidJSON("x", "5e5e", "")) }
	nv, err := r.Ensure(ctx, s.ID)
	if err != nil || nv != "session-"+s.ID+"-1" {
		t.Fatalf("ensure: %q %v", nv, err)
	}
	got, _, _ = svc.Session(ctx, s.ID)
	if got.Tier != records.TierHot || got.Volume != nv {
		t.Fatalf("restored in the records: %+v", got)
	}

	// The archive is given the record, the task's words with it.
	rn.onResult = nil
	c.add(15 * 24 * time.Hour)
	if _, err := svc.SessionEvent(ctx, s.ID, "cold-again", nil, func(rs *records.Session) error {
		rs.Tier, rs.Volume = records.TierCold, ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tick(t, r)
	j := rn.job(t, archiveSteps(t, r, rn))
	var rec struct {
		Session records.Session `json:"session"`
		Task    struct {
			Title string `json:"title"`
			Done  string `json:"done"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(j.Env["SESSION_RECORD"]), &rec); err != nil || rec.Session.ID != s.ID || rec.Task.Title != "a task" || rec.Task.Done != "it is done" {
		t.Fatalf("the archive's record: %v %s", err, j.Env["SESSION_RECORD"])
	}
}

// A trial whose dispatcher the cluster lets make and delete no volumes
// (sessions.volume.madeElsewhere): a restore names a volume for the
// trial's check to make, and a cold copy's volume is left for it to
// delete, which the record says.
func TestR6_VolumesMadeElsewhere(t *testing.T) {
	ctx := context.Background()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/persistentvolumeclaims") && r.Method != http.MethodGet {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"reason":"Forbidden"}`)
			return
		}
		if strings.Contains(r.URL.Path, "/persistentvolumeclaims/") {
			// Made by the trial's check, labelled as the runner labels its own.
			io.WriteString(w, `{"metadata":{"uid":"u1","labels":{"lifecycle":"session"}}}`)
			return
		}
		io.WriteString(w, `{"items":[]}`)
	}))
	defer api.Close()
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	run := &runner.Runner{Kube: &kube.Client{Base: api.URL, Namespace: "ns", HTTP: api.Client()}, Now: func() time.Time { return at }}
	p := Pods{Runner: run}
	if _, err := p.NewVolume(ctx, "0123abcd-1111"); !kube.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("not elsewhere, a refused volume is an error: %v", err)
	}
	if err := p.DeleteVolume(ctx, "session-0123abcd-1111"); !kube.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("not elsewhere, a refused delete is an error: %v", err)
	}
	run.VolumesElsewhere = true
	if name, err := p.NewVolume(ctx, "0123abcd-1111"); err != nil || name != fmt.Sprintf("session-0123abcd-1111-%d", at.Unix()) {
		t.Fatalf("elsewhere: %q %v", name, err)
	}
	if err := p.DeleteVolume(ctx, "session-0123abcd-1111"); !errors.Is(err, ErrLeftElsewhere) {
		t.Fatalf("elsewhere, a delete: %v", err)
	}

	// The cold copy's step, with the volume left for its maker.
	base := time.Now().UTC().Truncate(time.Second)
	c := &clock{t: base}
	mem := records.NewMemory()
	svc := &records.Service{Store: mem, Now: c.now}
	task, _ := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: "a task", Done: "it is done", Agent: "worker"})
	s, _ := svc.StartSession(ctx, task.ID, records.Profile{Model: "m"})
	vol := "session-" + s.ID
	svc.SessionEvent(ctx, s.ID, "hot", nil, func(rs *records.Session) error {
		rs.Tier, rs.Volume, rs.LastRequest = records.TierHot, vol, base
		return nil
	})
	svc.FinishAs(ctx, "dispatcher", task.ID, records.Done, records.Result{First: "done"})
	rn := newFakeRunner(vol)
	rn.deleteErr = ErrLeftElsewhere
	pr := Defaults()
	pr.Repository = "rest:http://store:8000/"
	r := &Reconciler{Store: Records{Service: svc}, Runner: rn, Params: pr, Now: c.now}
	c.add(66 * time.Minute)
	tick(t, r)
	name := rn.last(t, "copy-")
	rn.finish(name, 0, saidJSON(name, "5e5e", ""))
	tick(t, r)
	got, _, _ := svc.Session(ctx, s.ID)
	if got.Tier != records.TierCold || got.Tiering != nil {
		t.Fatalf("cold: %+v tiering %+v", got, got.Tiering)
	}
	var left string
	for _, e := range mem.Events() {
		if e.Type == records.SessionPrefix+KindVolumeDeleted {
			left = string(e.Data)
		}
	}
	if !strings.Contains(left, "left for whoever made it") {
		t.Fatalf("the record of the volume: %s", left)
	}
}

// R6 (ADR 0101): through the records, a follow-up resumes a
// session of a finished task that was archived, and the restore says on
// the record, for its next pod, that it came from the archive; once the
// follow-up has ended, its tiers' clocks start again from it (cold at the
// binding's lapse after its last request, archived ArchiveAfter after it
// ended). An archive at its age is forgotten, and a session resumed after
// is woken on a new volume, its record saying nothing was kept. N5: a session whose task is
// held after its hand-over is read as held, and is not taken cold.
func TestR6_ResumedThroughTheRecords(t *testing.T) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)
	c := &clock{t: base}
	mem := records.NewMemory()
	mem.Now = c.now
	svc := &records.Service{Store: mem, Now: c.now}
	p := Defaults()
	p.Repository, p.Poll = "s3:https://store.example/b", time.Millisecond
	rn := newFakeRunner()
	r := &Reconciler{Store: Records{Service: svc}, Runner: rn, Params: p, Now: c.now}
	archivedTask := func(title string) records.Session {
		task, err := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: title, Done: "it is done", Agent: "worker"})
		if err != nil {
			t.Fatal(err)
		}
		s, err := svc.StartSession(ctx, task.ID, records.Profile{Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.FinishAs(ctx, "dispatcher", task.ID, records.Done, records.Result{First: "done"}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SessionEvent(ctx, s.ID, "archived", nil, func(rs *records.Session) error {
			rs.Tier, rs.Volume = records.TierArchive, ""
			rs.Archive = &records.Copy{Repository: p.Repository, Snapshot: "a4a4a4a4", At: base, Kept: "work/x(commits)"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}

	s := archivedTask("archived")
	if _, ok, err := svc.FollowUpFor(ctx, s.ID, "owner", true, false, "m1"); err != nil || !ok {
		t.Fatalf("a follow-up: %v %v", ok, err)
	}
	rn.onResult = func(n string) { rn.finish(n, 0, saidJSON("x", "a4a4a4a4", "")) }
	vol, err := r.Ensure(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := svc.Session(ctx, s.ID)
	if got.Tier != records.TierHot || got.Volume != vol || got.Resumed == nil || got.Resumed.From != records.TierArchive ||
		got.Resumed.By != "owner" || got.Resumed.Archive == nil || got.Resumed.Archive.Snapshot != "a4a4a4a4" {
		t.Fatalf("resumed from the archive: %+v %+v", got, got.Resumed)
	}
	// It answers (a request now), its pod goes, and the follow-up ends.
	c.add(10 * 24 * time.Hour)
	if err := svc.Observe(ctx, map[string]records.Seen{s.ID: {Agent: "worker", Last: c.now(), Prompt: 10, Weighted: 50}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.EndFollowUp(ctx, s.ID, ""); err != nil || !ok {
		t.Fatalf("the follow-up ended: %v %v", ok, err)
	}
	fv, err := r.Store.Session(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := Due(fv, c.now().Add(p.BindingLapse-time.Minute), p); got != OpNone {
		t.Fatalf("due for %q before the binding's lapse after the follow-up", got)
	}
	if got := Due(fv, c.now().Add(p.BindingLapse), p); got != OpCopy {
		t.Fatalf("due for %q at the binding's lapse after the follow-up, want a copy", got)
	}
	fv.Tier, fv.Cold = TierCold, &Copy{Repository: p.Repository, Snapshot: "c0c0c0c0", At: c.now()}
	if got := Due(fv, c.now().Add(p.ArchiveAfter-time.Minute), p); got != OpNone {
		t.Fatalf("due for %q before ArchiveAfter from the follow-up's end (the task finished ten days before)", got)
	}
	if got := Due(fv, c.now().Add(p.ArchiveAfter), p); got != OpArchive {
		t.Fatalf("due for %q ArchiveAfter after the follow-up ended, want an archive", got)
	}

	s = archivedTask("forgotten")
	c.add(181 * 24 * time.Hour)
	rn.onResult = nil
	// The first session's copy, due as well, takes a place on the store.
	r.Params.TierJobs = 2
	tick(t, r)
	name := rn.last(t, "forget-")
	rn.finish(name, 0, saidJSON("", "a4a4a4a4", `,"forgot":"a4a4a4a4"`))
	tick(t, r)
	got, _, _ = svc.Session(ctx, s.ID)
	if got.Tier != records.TierForgotten || got.Archive == nil || got.Archive.Forgotten.IsZero() {
		t.Fatalf("forgotten: %+v", got)
	}
	if _, ok, err := svc.FollowUpFor(ctx, s.ID, "owner", true, false, "m2"); err != nil || !ok {
		t.Fatalf("a follow-up of a forgotten session: %v %v", ok, err)
	}
	if vol, err = r.Ensure(ctx, s.ID); err != nil || vol == "" {
		t.Fatalf("a forgotten session woken: %q %v", vol, err)
	}
	got, _, _ = svc.Session(ctx, s.ID)
	if got.Tier != records.TierHot || got.Volume != vol || got.Resumed == nil || got.Resumed.From != records.TierForgotten ||
		got.Resumed.Archive == nil || got.Resumed.Archive.Forgotten.IsZero() {
		t.Fatalf("woken after it was forgotten: %+v %+v", got, got.Resumed)
	}

	// Held after its hand-over at its budget: its volume is kept.
	task, err := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: "held", Done: "it is done", Agent: "worker", Budget: 100})
	if err != nil {
		t.Fatal(err)
	}
	hs, err := svc.StartSession(ctx, task.ID, records.Profile{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionEvent(ctx, hs.ID, "hot", nil, func(rs *records.Session) error {
		rs.Tier, rs.Volume, rs.LastRequest = records.TierHot, "session-"+hs.ID, c.now()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Observe(ctx, map[string]records.Seen{hs.ID: {Agent: "worker", Last: c.now(), Prompt: 10, Weighted: 200}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Handovers(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Handover(ctx, message.Caller{Agent: "worker", Pod: "p"}, hs.ID, task.ID, "Done: some.", ""); err != nil {
		t.Fatal(err)
	}
	view, err := r.Store.Session(ctx, hs.ID)
	if err != nil || !view.HeldOver || !view.Ended {
		t.Fatalf("the held session as the tiers read it: %+v %v", view, err)
	}
	c.add(48 * time.Hour)
	if got := Due(view, c.now(), p); got != OpNone {
		t.Fatalf("a held session's volume is due for %q", got)
	}
}

// R6, M8 (ADR 0148, decision 8; review S3): a session woken on a new
// volume after its archive was forgotten has the conversation its harness
// chose (Codex's, which was on the lost volume) cleared, with its last
// request and prompt, in the change that gives it the volume, and the
// fresh event says so; whichever came first, the follow-up that wakes it
// or the forget (a follow-up recorded while the forget was in flight
// found the tier archive). Its first turn then begins another.
func TestR6_AForgottenSessionsConversationIsClearedOnItsNewVolume(t *testing.T) {
	const conv = "01a2784f-413c-7e72-8d58-2623d407f099"
	for _, order := range []string{"follow-up after the forget", "follow-up during the forget"} {
		t.Run(order, func(t *testing.T) {
			ctx := context.Background()
			base := time.Now().UTC().Truncate(time.Second)
			c := &clock{t: base}
			mem := records.NewMemory()
			mem.Now = c.now
			svc := &records.Service{Store: mem, Now: c.now}
			p := Defaults()
			p.Repository, p.Poll = "s3:https://store.example/b", time.Millisecond
			rn := newFakeRunner()
			r := &Reconciler{Store: Records{Service: svc}, Runner: rn, Params: p, Now: c.now}
			task, err := svc.CreateAs(ctx, "owner", "", records.NewTask{Title: "a task", Done: "it is done", Agent: "worker"})
			if err != nil {
				t.Fatal(err)
			}
			s, err := svc.StartSession(ctx, task.ID, records.Profile{Model: "m", HarnessName: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.FinishAs(ctx, "dispatcher", task.ID, records.Done, records.Result{First: "done"}); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SessionEvent(ctx, s.ID, "archived", nil, func(rs *records.Session) error {
				rs.Tier, rs.Volume = records.TierArchive, ""
				rs.Conversation, rs.LastRequest, rs.PromptTokens = conv, base, 150_000
				rs.Archive = &records.Copy{Repository: p.Repository, Snapshot: "a4a4a4a4", At: base, Kept: "work/x(commits)"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c.add(181 * 24 * time.Hour)
			tick(t, r)
			name := rn.last(t, "forget-")
			if order == "follow-up during the forget" {
				// Its Job runs; the follow-up finds the archive.
				if _, ok, err := svc.FollowUpFor(ctx, s.ID, "owner", true, false, "m1"); err != nil || !ok {
					t.Fatalf("a follow-up while the archive is forgotten: %v %v", ok, err)
				}
				if got, _, _ := svc.Session(ctx, s.ID); got.Tier != records.TierArchive || got.Conversation != conv {
					t.Fatalf("the follow-up during the forget: tier %s, conversation %q", got.Tier, got.Conversation)
				}
				rn.finish(name, 0, saidJSON("", "a4a4a4a4", `,"forgot":"a4a4a4a4"`))
			} else {
				rn.finish(name, 0, saidJSON("", "a4a4a4a4", `,"forgot":"a4a4a4a4"`))
				tick(t, r)
				if got, _, _ := svc.Session(ctx, s.ID); got.Tier != records.TierForgotten {
					t.Fatalf("not forgotten: %+v", got)
				}
				if _, ok, err := svc.FollowUpFor(ctx, s.ID, "owner", true, false, "m1"); err != nil || !ok {
					t.Fatalf("a follow-up of a forgotten session: %v %v", ok, err)
				}
			}
			vol, err := r.Ensure(ctx, s.ID)
			if err != nil || vol == "" {
				t.Fatalf("woken: %q %v", vol, err)
			}
			got, _, _ := svc.Session(ctx, s.ID)
			if got.Tier != records.TierHot || got.Volume != vol || got.Resumed == nil || got.Resumed.From != records.TierForgotten {
				t.Fatalf("woken after it was forgotten: %+v %+v", got, got.Resumed)
			}
			if got.Conversation != "" || !got.LastRequest.IsZero() || got.PromptTokens != 0 {
				t.Fatalf("on its new volume, the record keeps the conversation %q, its last request %v and prompt %d", got.Conversation, got.LastRequest, got.PromptTokens)
			}
			fresh := 0
			for _, e := range mem.Events() {
				if e.Type == records.SessionPrefix+KindFresh {
					fresh++
					if !strings.Contains(string(e.Data), `"conversation_cleared":"`+conv+`"`) {
						t.Errorf("the fresh event does not say the conversation was cleared: %s", e.Data)
					}
				}
				if e.Type == records.TaskFollowUp && strings.Contains(string(e.Data), "conversation_cleared") {
					t.Errorf("the follow-up's event says a clear: %s", e.Data)
				}
			}
			if fresh != 1 {
				t.Fatalf("%d fresh events", fresh)
			}
		})
	}
}
