package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// M8 (ADR 0148, E2; ADR 0164, "Large cases"): a run held at the plan's
// limit and woken after the reset keeps its task; its wait is in no time,
// and the first call after the wait is said apart, with the plan's
// five-hour standing it and the next answer said.
func TestM8ARunWaitsOutThePlansLimit(t *testing.T) {
	dir := t.TempDir()
	task := `{"id": "t-run", "agent": "bench", "state": "done", "tree_usage": 5000000,
	 "created": "2030-01-01T10:00:00Z", "finished": "2030-01-01T17:00:00Z", "sessions": [{"id": "s-1"}],
	 "result": {"first": "done"}}`
	lines := []string{
		`1 2030-01-01T10:30:00Z lifecycle.session.idle s-1 dispatcher {"task":"t-run","detail":null}`,
		// Another trial's session, or one of no task of the run: not its wait.
		`2 2030-01-01T11:00:00Z lifecycle.session.idle s-9 dispatcher {"task":"t-other","detail":{"failed":true,"limited":true}}`,
		// Stopped by the plan's limit at 11:30; said again while it waits.
		`3 2030-01-01T11:30:00Z lifecycle.session.idle s-1 dispatcher {"task":"t-run","detail":{"failed":true,"limited":true,"resets":"2030-01-01T15:00:00Z"}}`,
		`4 2030-01-01T11:31:00Z lifecycle.session.pod.end s-1 dispatcher {"task":"t-run"}`,
		`5 2030-01-01T12:00:00Z lifecycle.session.idle s-1 dispatcher {"task":"t-run","detail":{"failed":true,"limited":true}}`,
		// A wake asked while the limit holds is not the end of the wait;
		// the dispatcher's revival a minute after the reset, and its pod.
		`6 2030-01-01T13:00:00Z lifecycle.session.wake s-1 dispatcher {"task":"t-run"}`,
		`7 2030-01-01T15:00:05Z lifecycle.session.revived s-1 dispatcher {"task":"t-run","detail":{"try":1}}`,
		`8 2030-01-01T15:01:00Z lifecycle.session.starting s-1 dispatcher {"task":"t-run"}`,
		`9 2030-01-01T16:59:00Z lifecycle.task.finished t-run dispatcher {"by":"agent/bench"}`,
	}
	os.WriteFile(filepath.Join(dir, "task.json"), []byte(task), 0o644)
	os.WriteFile(filepath.Join(dir, "log.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	// Its conversation (Codex's): an answer before the stop, then the
	// first after the wake, which reads its whole context uncached, then
	// the next.
	conv := filepath.Join(dir, "transcripts", "s-1", "codex", "sessions", "rollout-1.jsonl")
	os.MkdirAll(filepath.Dir(conv), 0o755)
	os.WriteFile(conv, []byte(strings.Join([]string{
		`{"timestamp":"2030-01-01T11:29:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":200000,"cached_input_tokens":190000,"output_tokens":1000}},"rate_limits":{"primary":{"used_percent":99.0,"window_minutes":300},"secondary":{"used_percent":40.0,"window_minutes":10080}}}}`,
		`{"timestamp":"2030-01-01T15:01:40.000Z","type":"response_item","payload":{"type":"message"}}`,
		`{"timestamp":"2030-01-01T15:02:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":210000,"cached_input_tokens":0,"output_tokens":2000}},"rate_limits":{"primary":{"used_percent":3.0,"window_minutes":300},"secondary":{"used_percent":41.0,"window_minutes":10080}}}}`,
		`{"timestamp":"2030-01-01T15:03:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":212000,"cached_input_tokens":209000,"output_tokens":500}},"rate_limits":{"primary":{"used_percent":4.0,"window_minutes":300}}}}`,
	}, "\n")+"\n"), 0o644)
	r, err := collectRun(Arm{Name: "cx", Harness: "codex", Model: "m"}, RunCase{ID: "c1"},
		filepath.Join(dir, "task.json"), filepath.Join(dir, "log.txt"), filepath.Join(dir, "transcripts"), 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.LimitWaits) != 1 {
		t.Fatalf("waits: %+v", r.LimitWaits)
	}
	w := r.LimitWaits[0]
	at := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	if w.Session != "s-1" || !w.From.Equal(at("2030-01-01T11:30:00Z")) || !w.To.Equal(at("2030-01-01T15:01:00Z")) ||
		!w.Resets.Equal(at("2030-01-01T15:00:00Z")) || w.Seconds != 3*3600+31*60 {
		t.Errorf("the wait: %+v", w)
	}
	// Seven hours made to finished, less the wait.
	if r.WaitSeconds != w.Seconds || r.WallSeconds != 7*3600-w.Seconds {
		t.Errorf("wall %v, waited %v", r.WallSeconds, r.WaitSeconds)
	}
	f := w.First
	if f == nil || !f.At.Equal(at("2030-01-01T15:02:00Z")) || f.Tokens["input_tokens"] != 210000 || f.Tokens["cache_read_input_tokens"] != 0 ||
		f.Tokens["output_tokens"] != 2000 || f.Weighted != 210000+5*2000 {
		t.Fatalf("the first call after the wait: %+v", f)
	}
	if f.FiveHour == nil || *f.FiveHour != 3 || f.FiveHourNext == nil || *f.FiveHourNext != 4 {
		t.Errorf("the five-hour standing said with it, and with the next: %v %v", f.FiveHour, f.FiveHourNext)
	}
}

// M8 (ADR 0164): a wait the runner reads while the run is held has no
// end yet and runs to now; one of the first harness's conversation is
// read from its assistant entries, an answer streamed in several entries
// counted once.
func TestM8AWaitNotYetEnded(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	// As the runner reads them, type by type: a wait ended before, then
	// one that has not.
	evs := []event{
		{Time: at("2030-01-01T11:30:00Z"), Type: "lifecycle.session.idle", Subject: "s-1",
			Data: map[string]any{"task": "t-run", "detail": map[string]any{"failed": true, "limited": true}}},
		{Time: at("2030-01-01T08:00:00Z"), Type: "lifecycle.session.idle", Subject: "s-1",
			Data: map[string]any{"task": "t-run", "detail": map[string]any{"failed": true, "limited": true}}},
		{Time: at("2030-01-01T09:00:00Z"), Type: "lifecycle.session.starting", Subject: "s-1", Data: map[string]any{"task": "t-run"}},
	}
	ws := limitWaits(evs, map[string]bool{"t-run": true}, at("2030-01-01T12:30:00Z"))
	if len(ws) != 2 || ws[0].Seconds != 3600 || !ws[1].To.IsZero() || ws[1].Seconds != 3600 || waitedSeconds(ws) != 7200 {
		t.Fatalf("an ended wait and an open one: %+v", ws)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "c.jsonl"), []byte(strings.Join([]string{
		`{"timestamp":"2030-01-01T15:02:00Z","type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"cache_creation_input_tokens":100000,"cache_read_input_tokens":0,"output_tokens":50}}}`,
		`{"timestamp":"2030-01-01T15:02:01Z","type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"cache_creation_input_tokens":100000,"cache_read_input_tokens":0,"output_tokens":400}}}`,
		// The harness's own words at the limit: no call.
		`{"timestamp":"2030-01-01T15:02:30Z","type":"assistant","message":{"id":"m9","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"timestamp":"2030-01-01T15:03:00Z","type":"assistant","message":{"id":"m2","usage":{"input_tokens":5,"cache_read_input_tokens":100000,"output_tokens":20}}}`,
	}, "\n")), 0o644)
	cs := calls(dir)
	if len(cs) != 2 || cs[0].Tokens["cache_creation_input_tokens"] != 100000 || cs[0].Tokens["output_tokens"] != 400 ||
		!cs[0].At.Equal(at("2030-01-01T15:02:00Z")) || cs[0].FiveHour != nil {
		t.Fatalf("the first harness's calls: %+v", cs)
	}
}

// M8 (ADR 0164): the report lists a run held at the plan's limit, its
// waits and the first call after each, apart from its wall time.
func TestM8ReportListsWaitsAtTheLimit(t *testing.T) {
	scores := runs("work", "ref", 2, all, dollar, never)
	five, next := 3.0, 4.0
	at, _ := time.Parse(time.RFC3339, "2030-01-01T11:30:00Z")
	scores[0].Run.Task = "t-run"
	scores[0].Run.WaitSeconds = 3600
	scores[0].Run.LimitWaits = []LimitWait{{Session: "s-1", From: at, To: at.Add(time.Hour), Seconds: 3600,
		First: &Call{Tokens: map[string]int64{"input_tokens": 210000, "output_tokens": 2000}, Weighted: 220000, FiveHour: &five, FiveHourNext: &next}}}
	kr := report(scores, reportConfig{Arms: []Arm{{Name: "ref", Reference: []string{"work"}}}, Seed: "s", Resamples: 100})[0]
	md := markdown([]KindReport{kr})
	if len(kr.Waits) != 1 || !strings.Contains(md, "held at the plan's limit") ||
		!strings.Contains(kr.Waits[0], "60 minutes") || !strings.Contains(kr.Waits[0], "220000 weighted") || !strings.Contains(kr.Waits[0], "3% with it and 4%") {
		t.Errorf("the waits: %v\n%s", kr.Waits, md)
	}
}

// M8 (ADR 0164; review 1): the plan's limit stops every session of a run
// at once: a parent's and its child's waits are one hold, not two.
func TestM8OverlappingWaitsAreOneHold(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	limited := func(t, s string) event {
		return event{Time: at(t), Type: "lifecycle.session.idle", Subject: s, Data: map[string]any{"task": "t-" + s, "detail": map[string]any{"limited": true}}}
	}
	start := func(t, s string) event {
		return event{Time: at(t), Type: "lifecycle.session.starting", Subject: s, Data: map[string]any{"task": "t-" + s}}
	}
	evs := []event{limited("2030-01-01T00:00:00Z", "a"), limited("2030-01-01T00:01:00Z", "b"),
		start("2030-01-01T05:00:00Z", "a"), start("2030-01-01T05:01:00Z", "b"),
		// A later stop of one alone.
		limited("2030-01-01T08:00:00Z", "a"), start("2030-01-01T09:00:00Z", "a")}
	ws := limitWaits(evs, map[string]bool{"t-a": true, "t-b": true}, at("2030-01-01T10:00:00Z"))
	if len(ws) != 3 {
		t.Fatalf("waits: %+v", ws)
	}
	if got := waitedSeconds(ws); got != (5*60+1)*60+3600 {
		t.Errorf("held %v seconds, want the union (5h01m and 1h)", got)
	}
}
