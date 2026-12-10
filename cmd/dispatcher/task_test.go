package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

type cliStarter struct{ s *records.Service }

func (st cliStarter) Begin(ctx context.Context, task string) (records.Session, error) {
	return st.s.StartSession(ctx, task, records.Profile{Model: "opus"})
}

// The owner's view of the lifecycle's tasks (carman queue): a tree, what
// needs him first, with what each waits on, its age, tier, children done
// of all, tokens and progress (ADR 0099).
func TestR10TheOwnersTreeOfTasks(t *testing.T) {
	l := &records.Service{Store: records.NewMemory()}
	l.Starter = cliStarter{l}
	// Messaging's reading of a session's turn: each a headless turn on
	// its task's brief, nothing else come into it (ADR new-root-giver).
	l.OwnRequest = func(_ context.Context, c message.Caller, session string, base *message.Base) message.Request {
		b := message.Base{Request: message.Unknown("no task")}
		if base != nil {
			b = *base
		}
		return message.Session{Turn: &message.Turn{Open: true}}.TurnRequest(b, c.Agent+"/"+session)
	}
	srv := httptest.NewServer((&api.Server{Tokens: map[string]api.Role{"o": api.RoleOwner}, Lifecycle: l,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	c := &api.Client{URL: srv.URL, Token: "o"}
	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		pos, flags, err := parse(args)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := taskCmd(ctx, c, pos, flags, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	t.Setenv("DISPATCHER_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	out := run("create", "build", "the", "records", "--done", "the checks pass", "--agent", "platform", "--budget", "2M", "--deadline", "6h")
	if !strings.Contains(out, "open: build the records (agent platform)") {
		t.Fatalf("create: %s", out)
	}
	id := strings.Fields(out)[0]
	root, _, _ := l.Task(ctx, id)
	pod := message.Caller{Agent: "platform", Pod: "agent-platform-0"}
	kid, err := l.Create(ctx, pod, records.NewTask{Title: "the store", Done: "d", Session: root.Sessions[0]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Progress(ctx, pod, root.Sessions[0], id, "store done, API next"); err != nil {
		t.Fatal(err)
	}
	other := run("create", "which account", "--done", "d", "--agent", "platform")
	oid := strings.Fields(other)[0]
	run("state", oid, "escalated", "which account do I use?")
	tree := run("list")
	esc, open := strings.Index(tree, "ESCALATED "+oid), strings.Index(tree, "OPEN      "+id)
	if esc < 0 || open < esc || !strings.Contains(tree, "waits: which account do I use?") ||
		!strings.Contains(tree, "platform, 0s old, pod, children 0/1, 0 tokens; children: 1 running") || !strings.Contains(tree, "progress: store done, API next") ||
		!strings.Contains(tree, "  OPEN      "+kid.ID+" the store") {
		t.Fatalf("tree:\n%s", tree)
	}
	shown := run("show", id)
	for _, w := range []string{"done when: the checks pass", "budget of 2.0M", "session 1 " + root.Sessions[0] + ": pod, none, on opus", "child " + kid.ID,
		"  request from owner (made with his token, "} {
		if !strings.Contains(shown, w) {
			t.Fatalf("show lacks %q:\n%s", w, shown)
		}
	}
	// R9: a child made in its parent's turn on its brief has the parent's
	// request (ADR new-root-giver).
	if shown := run("show", kid.ID); !strings.Contains(shown, "  request from owner (made with his token, ") || !strings.Contains(shown, "through task "+id+")") {
		t.Fatalf("the child's request:\n%s", shown)
	}
	if out := run("settle", kid.ID, "hand", "mine now"); !strings.Contains(out, "handed") {
		t.Fatalf("settle: %s", out)
	}
	// The owner raises a task's children and its children on the
	// strongest model (ADR 0102).
	if out := run("extend", id, "--children", "12", "--strongest", "2"); !strings.Contains(out, id) {
		t.Fatalf("extend: %s", out)
	}
	if r, _, _ := l.Task(ctx, id); r.ChildLimit != 12 || r.HardLimit != 2 {
		t.Fatalf("raised to %d children, %d on the strongest model", r.ChildLimit, r.HardLimit)
	}
	pos, flags, err := parse([]string{"create", "DECIDE: x", "--decide", "--brief-file", "f"})
	if err != nil || !has(flags, "decide") || one(flags, "brief-file", "") != "f" || len(pos) != 2 {
		t.Fatalf("a decision child's flags: %v %v %v", pos, flags, err)
	}
	if _, _, err := parse([]string{"create", "x", "--deadline"}); err == nil {
		t.Fatal("a flag with no value")
	}
	if _, err := parseWhen("tomorrow", time.Now()); err == nil {
		t.Fatal("a deadline in words")
	}
}

// The lifecycle reads the item adders' grant as the chart writes it (ADR
// 0095), so that a dispatcher with both starts.
func TestTheLifecycleReadsTheGrantAsTheChartWritesIt(t *testing.T) {
	g, err := parseCreators(`{"platform":{"items":10,"hard":2},"desk":{"items":3}}`)
	if err != nil || g["platform"].Items != 10 || g["platform"].Hard != 2 || g["desk"].Items != 3 {
		t.Fatalf("grant: %+v %v", g, err)
	}
	if _, err := parseCreators(`{"platform":10}`); err == nil {
		t.Fatal("the old shape is taken")
	}
}

// S4 of the lifecycle's review: the limits on what sessions make, as the
// chart writes them.
func TestTheLifecycleReadsItsLimitsAsTheChartWritesThem(t *testing.T) {
	env := map[string]string{"DISPATCHER_SESSION_MAX_CHILDREN": "10", "DISPATCHER_SESSION_MAX_LIVE": "5",
		"DISPATCHER_SESSION_MESSAGE_BUDGET": "20000000", "DISPATCHER_SESSION_HARD_CHILDREN": `{"platform":1}`,
		"DISPATCHER_SESSION_HANDOVER_MAX": "5", "DISPATCHER_SESSION_HANDOVER_CUT": "10m", "DISPATCHER_SESSION_FOLLOW_UP_BUDGET": "5000000",
		"DISPATCHER_SESSION_HARD_PER_TASK": "1", "DISPATCHER_SESSION_WARN_AT": "80"}
	var s records.Service
	if err := lifecycleLimits(func(k string) string { return env[k] }, &s); err != nil {
		t.Fatal(err)
	}
	if s.MaxChildren != 10 || s.MaxLive != 5 || s.MessageBudget != 20000000 || s.HardChildren["platform"] != 1 ||
		s.MaxHandovers != 5 || s.CutAfter != 10*time.Minute || s.FollowUpBudget != 5_000_000 || s.HardPerTask != 1 || s.WarnAt != 80 {
		t.Fatalf("limits: %+v", s)
	}
	for k, bad := range map[string]string{"DISPATCHER_SESSION_MAX_LIVE": "0", "DISPATCHER_SESSION_MAX_CHILDREN": "ten",
		"DISPATCHER_SESSION_MESSAGE_BUDGET": "-1", "DISPATCHER_SESSION_HARD_CHILDREN": "1",
		"DISPATCHER_SESSION_HANDOVER_MAX": "0", "DISPATCHER_SESSION_HANDOVER_CUT": "0s", "DISPATCHER_SESSION_FOLLOW_UP_BUDGET": "0",
		"DISPATCHER_SESSION_HARD_PER_TASK": "-1", "DISPATCHER_SESSION_WARN_AT": "100"} {
		if err := lifecycleLimits(func(x string) string { return map[string]string{k: bad}[x] }, &records.Service{}); err == nil {
			t.Errorf("%s=%s is taken", k, bad)
		}
	}
	// None a task: written 0, kept as below zero (zero is the default, one).
	var none records.Service
	if err := lifecycleLimits(func(k string) string { return map[string]string{"DISPATCHER_SESSION_HARD_PER_TASK": "0"}[k] }, &none); err != nil || none.HardPerTask >= 0 {
		t.Fatalf("no child on the strongest model a task: %d, %v", none.HardPerTask, err)
	}
}
