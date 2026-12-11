package pgxdispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// TestR2AnAttendedAgentIsNotWrittenToByName (ADR 0118): an attended
// agent's top-level tasks are the owner's conversations, so a message to it
// by name, which would start one headless acting as him, is refused at the
// send from anyone but the owner and his machine: an agent its writtenBy
// names and that has a grant, a vouched brief, and a timed message when it
// is asked for. The refusal says to write to one of its sessions. The
// owner's own message by name, and his machine's, are sent as before;
// another lifecycle agent is written to by name as before.
func TestR2AnAttendedAgentIsNotWrittenToByName(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	s.Place = "host"
	cl.agents["studio"] = message.AgentInfo{Name: "studio", Class: "agent-studio", Deadline: time.Hour}
	cl.agents["life"] = message.AgentInfo{Name: "life", Class: "agent-life", Deadline: time.Hour}
	lc := &fakeLifecycle{ended: map[string]bool{}, timeout: time.Hour}
	s.Lifecycle = lc
	s.Writers = map[string][]string{"studio": {"platform"}, "life": {"platform"}}
	s.MayStart = func(context.Context, string) error { return nil }
	s.Attended = func(agent string) bool { return agent == "studio" }
	p := pod("platform", "pod-p")
	start(t, s, cl, p, "sess-p", "lead", message.Idle)
	hostStart(t, s, "h-1", "proj", message.Idle)

	for _, c := range []struct {
		what string
		send func() (message.Result, error)
	}{
		{"an agent with a grant", func() (message.Result, error) {
			return s.Send(ctx, p, "sess-p", "agent/studio", "post the summary", "")
		}},
		{"by its bare name", func() (message.Result, error) { return s.Send(ctx, p, "sess-p", "studio", "post the summary", "") }},
		{"a vouched brief", func() (message.Result, error) { return s.SendVouched(ctx, p, "sess-p", "agent/studio", "a brief") }},
	} {
		res, err := c.send()
		if err != nil || res.State != "refused" || !strings.Contains(res.Detail, "owner's conversations") || !strings.Contains(res.Detail, "studio/NAME") {
			t.Errorf("%s: %+v %v", c.what, res, err)
			continue
		}
		if recs, _ := inst.OfTypeAbout(ctx, message.TypeRefused, res.ID); len(recs) != 1 {
			t.Errorf("%s: its refusal is not recorded", c.what)
		}
	}
	if len(lc.made) != 0 {
		t.Errorf("a task was made of a refused message: %v", lc.made)
	}
	if _, err := s.SendAt(ctx, p, "sess-p", "agent/studio", "later", "90m", message.SendOptions{}); !errors.Is(err, message.ErrForbidden) || !strings.Contains(err.Error(), "owner's conversations") {
		t.Errorf("a timed message, asked for: %v", err)
	}
	// Another lifecycle agent, by name, as before.
	if res, err := s.Send(ctx, p, "sess-p", "agent/life", "lead this", ""); err != nil || res.State == "refused" || len(lc.made) != 1 {
		t.Errorf("to a lifecycle agent that is not attended: %+v %v, made %v", res, err, lc.made)
	}
	// The owner's own message by name is sent, as before (an ordinary
	// task where the lifecycle runs the agent; the fake here does not).
	if res, err := s.Send(ctx, message.Caller{Owner: true}, "", "agent/studio", "from the owner", ""); err != nil || res.State == "refused" {
		t.Errorf("the owner, by name: %+v %v", res, err)
	}
	if res, err := s.SendAt(ctx, message.Caller{Owner: true}, "", "agent/studio", "later", "90m", message.SendOptions{}); err != nil || res.State != "timed" {
		t.Errorf("the owner's timed message, by name: %+v %v", res, err)
	}
	// His machine's, as the owner's (ADR 0049's place).
	if res, err := s.Send(ctx, host, "h-1", "agent/studio", "look at this", ""); err != nil || res.State == "refused" {
		t.Errorf("his machine, by name: %+v %v", res, err)
	}
	if res, err := s.SendAt(ctx, host, "h-1", "agent/studio", "later", "90m", message.SendOptions{}); err != nil || res.State != "timed" {
		t.Errorf("his machine's timed message, by name: %+v %v", res, err)
	}
}

type convStarter struct{ s *records.Service }

func (st convStarter) Begin(ctx context.Context, task string) (records.Session, error) {
	return st.s.StartSession(ctx, task, records.Profile{})
}

func (st convStarter) Open(ctx context.Context, task, _ string) (records.Session, error) {
	return st.s.StartSession(ctx, task, records.Profile{})
}

// TestR10PeersSayWhenAConversationWasVisited (ADR 0118): the peers list
// says, to the owner, when he last went to his conversation, though it
// runs no more, and which conversation it is; to an agent, neither. It
// marks the attended agents, and the default for carman go --new (ADR
// 0119).
func TestR10PeersSayWhenAConversationWasVisited(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["aide"] = message.AgentInfo{Name: "aide", Class: "agent-aide", Deadline: time.Hour}
	cl.agents["atelier"] = message.AgentInfo{Name: "atelier", Class: "agent-atelier", Deadline: time.Hour}
	l := &records.Service{Store: inst.Lifecycle(), Attended: map[string][]string{"aide": nil, "atelier": nil}, AttendedDefault: "atelier"}
	l.Starter = convStarter{l}
	owner := message.Caller{Owner: true}
	task, sess, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	a := pod("aide", "pod-aide")
	start(t, s, cl, a, sess.ID, "plan", message.Idle)
	if err := s.Visit(ctx, owner, sess.ID); err != nil {
		t.Fatal(err)
	}
	cl.set(a.Pod, false) // its pod has gone: suspended
	srv := &api.Server{Store: inst, Messages: s, Lifecycle: l, Tokens: map[string]api.Role{"o": api.RoleOwner},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Verify: func(context.Context, string) (message.Caller, error) { return pod("other", "pod-o"), nil }}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	all := func(token string) []message.Peer {
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/v1/peers", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var ps []message.Peer
		if err := json.NewDecoder(resp.Body).Decode(&ps); err != nil {
			t.Fatalf("%s: %v", resp.Status, err)
		}
		return ps
	}
	list := func(token string, id ...string) message.Peer {
		want := append(id, sess.ID)[0]
		ps := all(token)
		for _, p := range ps {
			if p.Address == "session/"+want {
				return p
			}
		}
		t.Fatalf("the conversation's session is not listed: %+v", ps)
		return message.Peer{}
	}
	marks := map[string]string{}
	for _, p := range all("o") {
		if p.Kind == "agent" {
			marks[p.Agent] = fmt.Sprintf("%v/%v", p.Attended, p.AttendedDefault)
		}
	}
	if marks["aide"] != "true/false" || marks["atelier"] != "true/true" {
		t.Errorf("the agents' marks, attended/default: %v", marks)
	}
	p := list("o")
	if p.Running || p.Visited.IsZero() || p.Lifecycle == nil || p.Lifecycle.Conversation != "plan" || p.Lifecycle.Task != task.ID {
		t.Errorf("to the owner: running %v, visited %v, %+v", p.Running, p.Visited, p.Lifecycle)
	}
	cl.set("pod-o", true)
	start(t, s, cl, pod("other", "pod-o"), "sess-o", "x", message.Idle)
	if p := list("x.y.z"); !p.Visited.IsZero() {
		t.Errorf("an agent is told when the owner went to it: %v", p.Visited)
	}
	// A conversation of his he has not gone to yet, its session opened by
	// its pod's word: what it finishes is his to see all the same (ADR
	// 0057).
	_, draft, err := l.Open(ctx, owner, records.NewConversation{Agent: "aide", Name: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	b := pod("aide", "pod-aide-2")
	if err := s.Opening(ctx, b, message.OpeningRequest{Name: "draft", How: "agent-open"}); err != nil {
		t.Fatal(err)
	}
	start(t, s, cl, b, draft.ID, "draft", message.Idle)
	if p := peers(t, s, owner, false)["session/"+draft.ID]; p.NotHis == "" {
		t.Fatalf("opened by its pod, as the messages alone have it: %+v", p)
	}
	if p := list("o", draft.ID); p.NotHis != "" || p.Lifecycle == nil || p.Lifecycle.Conversation != "draft" {
		t.Errorf("his conversation is said not to be his: %q, %+v", p.NotHis, p.Lifecycle)
	}
}
