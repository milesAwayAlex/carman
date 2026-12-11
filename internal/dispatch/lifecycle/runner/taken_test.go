package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/records"
)

// R6, one wake per session: a wake's pod that waits for the session's
// volume is told the session is taken only by a pod that holds the
// volume, has the session on record, and was woken no earlier than this
// pod's wake was asked (it takes the wake's message); the note is on
// record. The pod before, still ending, is not one: the pod waits for it.
func TestR6_AWakeFindsItsSessionTakenOnlyByALaterPod(t *testing.T) {
	h := newReviving(t)
	ctx := context.Background()
	task := h.task("a change")
	sid := task.Sessions[0]
	asked := h.now
	h.now = h.now.Add(10 * time.Second)
	h.pod("p-holder", sid)
	h.report(t, "p-holder", Report{Session: sid, Kind: KindPod, Lifecycle: Woken, Harness: "2.1.332"})
	h.pod("p-late", sid)
	ask := func(holder string, asked time.Time) PodReply {
		t.Helper()
		return h.report(t, "p-late", Report{Session: sid, Kind: KindTaken, Holder: holder, Asked: asked, Message: "m2"}).(PodReply)
	}
	if r := ask("p-holder", asked); !strings.Contains(r.Taken, "runs in pod p-holder") || !strings.Contains(r.Taken, "this wake is not needed") {
		t.Fatalf("a session taken by a pod woken after the wake was asked: %+v", r)
	}
	noted := 0
	for _, e := range h.mem.Events() {
		if e.Type == records.SessionPrefix+"wake.taken" && strings.Contains(string(e.Data), `"holder":"p-holder"`) && strings.Contains(string(e.Data), `"message":"m2"`) {
			noted++
		}
	}
	if noted != 1 {
		t.Errorf("the note is on record %d times", noted)
	}
	// Asked after the holder was woken: the holder may be the pod before,
	// ending; another holder than the session's pod; none said.
	for _, c := range []struct {
		holder string
		asked  time.Time
	}{{"p-holder", h.now.Add(time.Second)}, {"p-other", asked}, {"", asked}, {"p-holder", time.Time{}}} {
		if r := ask(c.holder, c.asked); r.Taken != "" {
			t.Errorf("holder %q, asked %s: taken %q", c.holder, c.asked, r.Taken)
		}
	}
	// Hot: the holder no longer has it.
	h.report(t, "p-holder", Report{Session: sid, Kind: KindHot, Reason: "nothing for it within the grace"})
	if r := ask("p-holder", asked); r.Taken != "" {
		t.Errorf("a session gone hot is taken: %q", r.Taken)
	}
	// A pod not made for the session is refused.
	h.pod("p-stranger", "another-session")
	if _, err := h.runner.Report(ctx, "builder", "p-stranger", Report{Session: sid, Kind: KindTaken, Holder: "p-holder", Asked: asked}); err == nil {
		t.Error("a pod of another session was answered")
	}
}
