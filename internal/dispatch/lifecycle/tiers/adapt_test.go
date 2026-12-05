package tiers

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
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
