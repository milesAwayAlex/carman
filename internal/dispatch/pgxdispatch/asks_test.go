package pgxdispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// TestR7AnAskIsAnsweredByItsMessageOnPostgres (ADR new-carman-give): the
// ask's message is sent under the id its task keeps; the owner lists the
// open asks, reads one by that id or by its task's with the asker's
// words, says no (his own message to the asking session, answering the
// ask's, and the ask answered, a give of it refused after), and gives
// another as it was asked. Only the owner and his machine reach the asks;
// a message that carries none is not one.
func TestR7AnAskIsAnsweredByItsMessageOnPostgres(t *testing.T) {
	s, cl, inst := messaging(t)
	ctx := context.Background()
	cl.agents["platform"] = message.AgentInfo{Name: "platform", Class: "agent-platform", Deadline: time.Hour}
	l := &records.Service{Store: inst.Lifecycle(), Grace: time.Millisecond, Creators: map[string]budget.Grant{"platform": {Items: 1}}}
	l.Starter = lifeStarter{l}
	l.Tell = func(ctx context.Context, to, body string) error {
		return s.FromDispatcher(ctx, to, body, message.Cause{})
	}
	l.TellFor = s.FromDispatcherFor
	owner, me := message.Caller{Owner: true}, message.Caller{Agent: "platform", Pod: "agent-platform-0"}

	one, err := l.Create(ctx, owner, records.NewTask{Title: "build the parser", Done: "d", Agent: "platform", Budget: 4_000_000})
	if err != nil {
		t.Fatal(err)
	}
	two, err := l.Create(ctx, owner, records.NewTask{Title: "review the slice", Done: "d", Agent: "platform", Budget: 5_000_000})
	if err != nil {
		t.Fatal(err)
	}
	s1, s2 := one.Sessions[0], two.Sessions[0]
	start(t, s, cl, pod("platform", "pod-1"), s1, one.ID, message.Idle)
	start(t, s, cl, pod("platform", "pod-2"), s2, two.ID, message.Idle)
	if _, err := l.Ask(ctx, me, s1, one.ID, records.More{Children: 26}, "Done: the lexer.\nLeft: the parser's cases, one child each."); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Ask(ctx, me, s2, two.ID, records.More{Budget: 9_000_000}, "Left: the second pass."); err != nil {
		t.Fatal(err)
	}
	t1, _, _ := l.Task(ctx, one.ID)
	t2, _, _ := l.Task(ctx, two.ID)
	if m := sentMessage(t, inst, t1.Ask.Message); m.Asks == nil || m.Asks.Task != one.ID || m.To != "owner" || m.From != message.Dispatcher {
		t.Fatalf("the ask's message, by the id its task keeps: %+v", m)
	}

	srv := &api.Server{Store: inst, Messages: s, Lifecycle: l, Tokens: map[string]api.Role{"o": api.RoleOwner, "a": api.RoleAgent},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Verify: func(context.Context, string) (message.Caller, error) { return me, nil }}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	as := &api.Client{URL: hs.URL, Token: "o"}

	var all []records.AskView
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks", nil, nil, &all); err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Message != t2.Ask.Message || all[1].Message != t1.Ask.Message || all[1].Flags != "--children 26" ||
		!strings.Contains(all[1].Standing, "of 10 children ever made") {
		t.Fatalf("the open asks, newest first: %+v", all)
	}
	var v records.AskView
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+t1.Ask.Message, nil, nil, &v); err != nil {
		t.Fatal(err)
	}
	if v.Task != one.ID || v.State != records.AskOpen || v.Words != "Done: the lexer.\nLeft: the parser's cases, one child each." || v.What != "26 children" {
		t.Fatalf("an ask by its message: %+v", v)
	}
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+two.ID, nil, nil, &v); err != nil || v.Message != t2.Ask.Message || v.Words != "Left: the second pass." {
		t.Fatalf("an ask by its task: %+v %v", v, err)
	}

	// No: the owner's message to the asking session, answering the ask's.
	var no api.AskRefused
	if err := as.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+t1.Ask.Message, nil, api.AskAnswer{Action: "no", Words: "Collect the ten you have first."}, &no); err != nil {
		t.Fatal(err)
	}
	if no.Ask.State != records.AskRefused || no.Message.ID == "" || no.Message.State == "refused" {
		t.Fatalf("the no: %+v", no)
	}
	m := sentMessage(t, inst, no.Message.ID)
	if m.From != "owner" || m.To != "session/"+s1 || m.Answers != t1.Ask.Message ||
		m.Body != "No to your ask for more for task "+one.ID+" (26 children). Collect the ten you have first." {
		t.Fatalf("the no's message: %+v", m)
	}
	err = as.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+t1.Ask.Message, nil, api.AskAnswer{Action: "give"}, nil)
	if r := (*api.Refused)(nil); !errors.As(err, &r) || r.Status != http.StatusBadRequest || !strings.Contains(err.Error(), "answered already: refused by owner") {
		t.Errorf("a give after a no: %v", err)
	}
	if got, _, _ := l.Task(ctx, one.ID); got.ChildLimit != 0 {
		t.Errorf("a refused ask was given: %+v", got)
	}

	// Give: what it asked.
	var given api.AskGiven
	if err := as.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+t2.Ask.Message, nil, api.AskAnswer{Action: "give"}, &given); err != nil {
		t.Fatal(err)
	}
	if given.Task.Budget != 9_000_000 || given.Ask.State != records.AskGiven {
		t.Fatalf("given: %+v", given)
	}
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+t2.Ask.Message, nil, nil, &v); err != nil || v.State != records.AskGiven || v.AnsweredBy != "owner" {
		t.Errorf("a given ask, read again: %+v %v", v, err)
	}
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks", nil, nil, &all); err != nil || len(all) != 0 {
		t.Errorf("open asks after both were answered: %+v %v", all, err)
	}

	// A no whose message is refused (a session messaging does not know)
	// leaves the ask open, as it was.
	three, err := l.Create(ctx, owner, records.NewTask{Title: "unheard", Done: "d", Agent: "platform", Budget: 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Ask(ctx, me, three.Sessions[0], three.ID, records.More{Children: 12}, "Left: much."); err != nil {
		t.Fatal(err)
	}
	err = as.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+three.ID, nil, api.AskAnswer{Action: "no", Words: "no"}, nil)
	if err == nil || !strings.Contains(err.Error(), "the no was not sent, and the ask is open as it was") {
		t.Errorf("a no not sent: %v", err)
	}
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+three.ID, nil, nil, &v); err != nil || v.State != records.AskOpen {
		t.Errorf("an ask whose no was not sent: %+v %v", v, err)
	}

	// A message that carries no ask; an agent's token.
	res, err := s.Send(ctx, owner, "", "session/"+s1, "hello", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := as.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+res.ID, nil, nil, &v); err == nil || !strings.Contains(err.Error(), "carries no task's ask") {
		t.Errorf("a message that is no ask: %v", err)
	}
	if err := (&api.Client{URL: hs.URL, Token: "a"}).Do(ctx, http.MethodGet, "/v1/lifecycle/asks", nil, nil, &all); err == nil {
		t.Error("an agent's token reads the owner's asks")
	}
}
