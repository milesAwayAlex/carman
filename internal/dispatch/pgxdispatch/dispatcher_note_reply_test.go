package pgxdispatch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
)

// TestR2AReplyToTheDispatchersNoteIsRefusedInPlainWords (ADR
// new-after-stop-noise): a session that answers a note the dispatcher
// sent of its own (here, the note after its pod restarted) is refused in
// words that say the note needs no answer, not as an unknown addressee
// "dispatcher"; the refusal is on record. A message the dispatcher sent
// on for a session that handed its task over names the one to answer
// instead. An answer to anybody else's message goes as before.
func TestR2AReplyToTheDispatchersNoteIsRefusedInPlainWords(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	a := pod("trial", "pod-a")
	start(t, s, cl, a, "sess-a", "alpha", message.Busy)
	note := func(id string) {
		m := message.Message{ID: id, From: message.Dispatcher, Agent: message.Dispatcher, To: message.SessionAddress("sess-a"),
			Sent: time.Now().UTC(), Body: message.ReopenNote(message.ReopenOwed{Was: message.Busy, Restarted: time.Now().UTC()})}
		data, _ := json.Marshal(m)
		if err := inst.Emit(ctx, dispatch.Event{ID: message.TypeSent + "/" + id, Type: message.TypeSent, Source: message.Source, Subject: id, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	note("1217-2354-079a510ff48c")
	res, err := s.Send(ctx, a, "sess-a", "", "Checked: nothing was running; carrying on.", "1217-2354-079a510ff48c")
	if err != nil || res.State != "refused" || res.To != message.Dispatcher {
		t.Fatalf("an answer to the dispatcher's note: %+v, %v", res, err)
	}
	for _, want := range []string{"the dispatcher's own note, which needs no answer", "dispatcher send TO"} {
		if !strings.Contains(res.Detail, want) {
			t.Errorf("the refusal lacks %q: %s", want, res.Detail)
		}
	}
	if strings.Contains(res.Detail, "no such addressee") || strings.Contains(res.Detail, `no agent "dispatcher"`) {
		t.Errorf("refused as an unknown addressee: %s", res.Detail)
	}
	refused, err := inst.OfTypeAbout(ctx, message.TypeRefused, res.ID)
	if err != nil || len(refused) != 1 {
		t.Errorf("the refusal is not on record: %v %v", refused, err)
	}
	// The owner's answer to one of the dispatcher's messages to him: the same.
	if res, err := s.Send(ctx, message.Caller{Owner: true}, "", "", "ok", "1217-2354-079a510ff48c"); err != nil || res.State != "refused" ||
		!strings.Contains(res.Detail, "needs no answer") {
		t.Errorf("the owner's answer: %+v, %v", res, err)
	}
	// A message sent on: answer the one it brings.
	note("fwd-1217-2350-aaaaaaaaaaaa")
	if res, err := s.Send(ctx, a, "sess-a", "", "done", "fwd-1217-2350-aaaaaaaaaaaa"); err != nil || res.State != "refused" ||
		!strings.Contains(res.Detail, "dispatcher reply 1217-2350-aaaaaaaaaaaa") {
		t.Errorf("an answer to a message sent on: %+v, %v", res, err)
	}
	note("fwd-fwd-1217-2350-bbbbbbbbbbbb")
	if res, err := s.Send(ctx, a, "sess-a", "", "done", "fwd-fwd-1217-2350-bbbbbbbbbbbb"); err != nil || res.State != "refused" ||
		!strings.Contains(res.Detail, "dispatcher reply 1217-2350-bbbbbbbbbbbb ") {
		t.Errorf("an answer to a message sent on twice: %+v, %v", res, err)
	}
	// Anybody else's is answered as before.
	b := pod("trial", "pod-b")
	start(t, s, cl, b, "sess-b", "beta", message.Busy)
	ping, err := s.Send(ctx, b, "sess-b", "trial/alpha", "ping", "")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.Send(ctx, a, "sess-a", "", "pong", ping.ID); err != nil || res.State == "refused" || res.To != message.SessionAddress("sess-b") {
		t.Errorf("an answer to a session's message: %+v, %v", res, err)
	}
}
