package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestR10_AKillForMemoryIsOnTheSessionsRecord: a pod's oom report is
// appended as lifecycle.session.oom with what its watcher saw, ten
// processes at most and each command clipped; one that says nothing was
// killed is refused (ADR new-oom-contain).
func TestR10_AKillForMemoryIsOnTheSessionsRecord(t *testing.T) {
	h := newReviving(t)
	sid := h.task("a change").Sessions[0]
	h.pod("p1", sid)
	h.report(t, "p1", Report{Session: sid, Kind: KindPod, Lifecycle: Start, Harness: "2.1.332"})
	var largest []OOMProcess
	for i := range 12 {
		largest = append(largest, OOMProcess{PID: 100 + i, RSS: int64(12-i) << 30, Cmd: "node tsc " + strings.Repeat("y", 500)})
	}
	largest[0].Gone = true
	h.report(t, "p1", Report{Session: sid, Kind: KindOOM, OOM: &OOM{Kills: 1, Total: 1, Limit: 8 << 30, Peak: 8 << 30, Largest: largest, InTurn: true}})
	var got struct{ Detail struct{ OOM OOM } }
	found := false
	for _, e := range h.mem.Events() {
		if e.Type == "lifecycle.session.oom" {
			found = true
			if err := json.Unmarshal(e.Data, &got); err != nil {
				t.Fatal(err)
			}
		}
	}
	o := got.Detail.OOM
	if !found || o.Kills != 1 || o.Limit != 8<<30 || o.Peak != 8<<30 || !o.InTurn || len(o.Largest) != 10 ||
		!o.Largest[0].Gone || len([]rune(o.Largest[0].Cmd)) > MaxCmd {
		t.Fatalf("on record (found %v): %+v", found, o)
	}
	if _, err := h.runner.Report(context.Background(), "builder", "p1", Report{Session: sid, Kind: KindOOM}); err == nil {
		t.Fatal("an oom report without the kill was taken")
	}
}
