package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// A standing agent's pod opens again, at its start, the sessions that were
// open when its last pod went (ADR 0129).

type fakeLook struct {
	dirs  map[string]bool
	convs map[string]string // id: the folder its file is in
	cwds  map[string][]string
	codex map[string]string // id: the directory Codex's conversation says
}

func (f fakeLook) codexConversation(id string) (string, string, bool) {
	dir, ok := f.codex[id]
	return "/codex-home/sessions/2026/12/15/rollout-2026-12-15T00-00-00-" + id + ".jsonl", dir, ok
}

func (f fakeLook) dirThere(d string) bool { return f.dirs[d] }
func (f fakeLook) conversation(id string) (string, []string, bool) {
	folder, ok := f.convs[id]
	if !ok {
		return "", nil, false
	}
	return "/home/agent/.claude/projects/" + folder + "/" + id + ".jsonl", f.cwds[id], true
}

func openedNames(xs []toOpen) string {
	var b []string
	for _, x := range xs {
		b = append(b, x.Name)
	}
	return strings.Join(b, " ")
}

// TestR2ReopenPlan: what the pod's start opens, in what order, and what
// not and why. The dispatcher's sessions first and in its order, each on
// its conversation, in the directory its conversation's folder is named
// for, on the model it last started on unless the pod remembers one of its
// own; then those only the pod remembers; never one the dispatcher says
// was closed; one whose directory is gone, or whose conversation is not in
// this home and is not remembered, listed with why.
func TestR2ReopenPlan(t *testing.T) {
	look := fakeLook{
		dirs: map[string]bool{"/w/a": true, "/w/b": true, "/w/c": true, "/w/r": true, "/w/m": true},
		convs: map[string]string{
			"s-a": folderOf("/w/a"), "s-b": folderOf("/w/b"), "s-c": folderOf("/w/c"),
			"s-gone": folderOf("/w/gone"), "s-m": folderOf("/w/m"), "s-odd": folderOf("/w/elsewhere"),
		},
		cwds: map[string][]string{"s-c": {"/w/c/sub", "/w/c"}},
	}
	from := &message.Reopen{
		Sessions: []message.ToReopen{
			{ID: "s-b", Name: "beta", Cwd: "/w/b", Model: "claude-opus-5-5", Was: message.Busy},
			{ID: "s-a", Name: "alpha", Cwd: "/w/a", Model: "claude-opus-5-5", Was: message.Idle, Waited: []string{"a background shell of yours (pid 7): sleep 600"}},
			{ID: "s-c", Name: "gamma", Cwd: "/w/c/sub", Was: message.Idle},          // its harness moved: the folder says where
			{ID: "s-gone", Name: "gone", Cwd: "/w/gone", Was: message.Idle},         // directory removed
			{ID: "s-none", Name: "nowhere", Cwd: "/w/x", Was: message.Idle},         // no conversation, not remembered
			{ID: "s-none2", Name: "rem", Cwd: "/w/r", Was: message.Idle},            // no conversation, remembered
			{ID: "s-m", Name: "mine", Cwd: "/w/m", Model: "big", Was: message.Idle}, // its own model in the pod
			{ID: "s-odd", Name: "odd", Cwd: "/w/x", Was: message.Idle},              // the folder names no directory known
		},
		Closed: []string{"shut"},
	}
	list := []remembered{
		{Name: "rem", Dir: "/w/r"},
		{Name: "mine", Dir: "/w/m", Model: "small"},
		{Name: "shut", Dir: "/w/a"},
		{Name: "left", Dir: "/w/a"}, // its latest session ended of itself: the dispatcher names it not

		{Name: "lost", Dir: "/w/lost"},
		{Name: "solo", Dir: "/w/c"},
	}
	open, not := planReopen(from, list, look, "the pod's start")
	if got := openedNames(open); got != "beta alpha gamma rem mine left solo" {
		t.Fatalf("opened, in order: %s", got)
	}
	by := map[string]toOpen{}
	for _, o := range open {
		by[o.Name] = o
	}
	if o := by["beta"]; o.ID != "s-b" || o.Dir != "/w/b" || o.Model != "claude-opus-5-5" || !strings.Contains(o.Why, "busy when the last pod went") {
		t.Errorf("a session the dispatcher names: %+v", o)
	}
	// What it waited on is said in why it is opened (ADR new-reopen-busy).
	if o := by["alpha"]; !strings.HasSuffix(o.Why, "it was idle when the last pod went, waiting on a background shell of yours (pid 7): sleep 600") {
		t.Errorf("what a session waited on is not said: %q", o.Why)
	}
	if o := by["gamma"]; !strings.HasSuffix(o.Why, "it was idle when the last pod went") {
		t.Errorf("a session that waited on nothing: %q", o.Why)
	}
	if o := by["gamma"]; o.Dir != "/w/c" || o.ID != "s-c" {
		t.Errorf("opened in the directory its conversation is kept for: %+v", o)
	}
	if o := by["rem"]; o.ID != "" || o.Dir != "/w/r" {
		t.Errorf("remembered, its conversation not here: by its name in its directory: %+v", o)
	}
	if o := by["mine"]; o.Model != "small" {
		t.Errorf("a model of its own in the pod stays: %+v", o)
	}
	if o := by["solo"]; o.ID != "" || o.Model != "" || !strings.Contains(o.Why, "remembered in the pod") {
		t.Errorf("only remembered: %+v", o)
	}
	why := map[string]string{}
	for _, n := range not {
		why[n.Name] = n.Why
	}
	for name, says := range map[string]string{
		"gone":    "directory /w/gone is gone",
		"nowhere": "no conversation s-none",
		"odd":     "does not say which directory",
		"shut":    "closed or forgotten",
		"lost":    "directory /w/lost is gone",
	} {
		if !strings.Contains(why[name], says) {
			t.Errorf("%s not opened, why: %q", name, why[name])
		}
	}
	if len(not) != 5 {
		t.Errorf("not opened: %+v", not)
	}
	if o := by["left"]; o.ID != "" || !strings.Contains(o.Why, "remembered in the pod") {
		t.Errorf("remembered, its latest session ended of itself: opened as the pod remembers it: %+v", o)
	}
	// Run by hand in a session: that session opens them, not the pod's start.
	open, _ = planReopen(from, list, look, "agent-open --start, run in a session")
	for _, o := range open {
		if !strings.HasPrefix(o.Why, "agent-open --start, run in a session: ") {
			t.Errorf("run in a session, %s is said to be opened %q", o.Name, o.Why)
		}
	}

	// The dispatcher did not answer: what the pod remembers, as before.
	open, not = planReopen(nil, list, look, "the pod's start")
	if got := openedNames(open); got != "rem mine shut left solo" || len(not) != 1 {
		t.Errorf("without the dispatcher: %s; %+v", got, not)
	}
}

// TestR2ReopenBound: no more than so many harnesses start at once; the
// next is opened as one has started, or has had its time, in order; one
// that could not be opened takes no place and is listed.
func TestR2ReopenBound(t *testing.T) {
	var open []toOpen
	for i := range 8 {
		open = append(open, toOpen{Name: fmt.Sprintf("s%d", i), ID: fmt.Sprintf("id%d", i)})
	}
	open[2].ID = "" // known by its name only: given its time
	clock := time.Unix(0, 0)
	// Each harness starts this long after it is opened; s5's never does.
	startsAfter := map[string]time.Duration{"s0": 3 * time.Second, "s1": 10 * time.Second, "s3": 2 * time.Second, "s4": 4 * time.Second, "s6": time.Second, "s7": time.Second}
	ready := func(o toOpen, since time.Time) bool {
		d, ok := startsAfter[o.Name]
		return o.ID != "" && ok && !clock.Before(since.Add(d))
	}
	at := map[string]time.Time{}
	var order []string
	do := func(_ context.Context, o toOpen) (string, error) {
		if o.Name == "s6" {
			return "agent-open: s6: its directory /w/6 is gone", errors.New("exit status 5")
		}
		at[o.Name] = clock
		order = append(order, o.Name)
		return "opened", nil
	}
	// How many were opened and not yet started at each moment.
	most := 0
	up := func() int {
		n := 0
		for name, when := range at {
			d, ok := startsAfter[name]
			if !ok || name == "s2" {
				d = 30 * time.Second
			}
			if clock.Before(when.Add(d)) {
				n++
			}
		}
		return n
	}
	sleep := func(d time.Duration) {
		most = max(most, up())
		clock = clock.Add(d)
	}
	opened, _, not := startOpens(context.Background(), open, 3, 30*time.Second, do, ready, func() time.Time { return clock }, sleep, func(string, ...any) {})
	most = max(most, up())
	if strings.Join(order, " ") != "s0 s1 s2 s3 s4 s5 s7" || strings.Join(opened, " ") != "s0 s1 s2 s3 s4 s5 s7" {
		t.Fatalf("opened in order: %v, %v", order, opened)
	}
	if most > 3 {
		t.Errorf("%d harnesses started at once; at most 3", most)
	}
	if len(not) != 1 || not[0].Name != "s6" || !strings.Contains(not[0].Why, "is gone") {
		t.Errorf("not opened: %+v", not)
	}
	// s3 waits for the first of s0, s1, s2 to start (s0, at 3s).
	if at["s3"] != time.Unix(3, 0) {
		t.Errorf("s3 opened at %v, not as s0 had started", at["s3"])
	}
	// s5 never starts: it holds a place for its time, and no longer.
	if at["s7"].Sub(at["s5"]) > 30*time.Second {
		t.Errorf("one that never starts held its place for %v", at["s7"].Sub(at["s5"]))
	}

	// Stopped while it waits: the rest are listed, not opened.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	order, at = nil, map[string]time.Time{}
	never := func(toOpen, time.Time) bool { return false }
	opened, _, not = startOpens(ctx, open[:5], 2, time.Hour, do, never, func() time.Time { return clock }, func(d time.Duration) { clock = clock.Add(d) }, func(string, ...any) {})
	if len(opened) != 2 || len(not) != 3 {
		t.Errorf("stopped: opened %v, not %+v", opened, not)
	}

	// One whose window is there already holds no place: the next is
	// opened at once, and it is said apart, neither opened nor failed.
	clock = time.Unix(0, 0)
	at = map[string]time.Time{}
	open = []toOpen{{Name: "a", ID: "a"}, {Name: "there", ID: "t"}, {Name: "b", ID: "b"}}
	doAlready := func(_ context.Context, o toOpen) (string, error) {
		if o.Name == "there" {
			return "agent-open: there is open already (window there of the session)", errOpenAlready
		}
		at[o.Name] = clock
		return "opened", nil
	}
	opened, already, not := startOpens(context.Background(), open, 1, time.Hour, doAlready,
		func(o toOpen, since time.Time) bool { return !clock.Before(since.Add(5 * time.Second)) },
		func() time.Time { return clock }, func(d time.Duration) { clock = clock.Add(d) }, func(string, ...any) {})
	if strings.Join(opened, " ") != "a b" || strings.Join(already, " ") != "there" || len(not) != 0 {
		t.Errorf("with one open already: opened %v, already %v, not %+v", opened, already, not)
	}
	// b waits for a alone (5s), not for there's settle time (an hour).
	if at["b"] != time.Unix(5, 0) {
		t.Errorf("b opened at %v: one open already held a place", at["b"])
	}
}

// TestR2ContainerStarted: when the container started, from its first
// process's start and the machine's boot; none where /proc says nothing.
func TestR2ContainerStarted(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "1"), 0o755)
	// 22 fields; the 22nd, the start, 12345 ticks: 123.45s after boot.
	os.WriteFile(filepath.Join(root, "1", "stat"), []byte("1 (sh agent-session) S 0 1 1 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 1 0 12345 1000 100\n"), 0o644)
	os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  1 2 3\nbtime 1765000000\nprocesses 9\n"), 0o644)
	want := time.Unix(1765000000, 0).Add(123450 * time.Millisecond).UTC()
	if got := containerStarted(root); !got.Equal(want) {
		t.Errorf("container started %v, not %v", got, want)
	}
	if got := containerStarted(filepath.Join(root, "none")); !got.IsZero() {
		t.Errorf("no /proc: %v", got)
	}
	if got := containerStarted("/proc"); got.IsZero() || got.After(time.Now()) {
		t.Errorf("this machine's: %v", got)
	}
}

// TestR2ReopenCommand: dispatcher reopen asks the dispatcher with the
// pod's token, opens each session with agent-open --start-one NAME DIR
// ID MODEL, saying why for the session's record, and ends with what was
// not opened and why. A dispatcher that refuses (or does not know the
// call) leaves what the pod remembers.
func TestR2ReopenCommand(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	work := filepath.Join(home, "work", "a")
	os.MkdirAll(work, 0o755)
	projects := filepath.Join(home, ".claude", "projects")
	os.MkdirAll(filepath.Join(projects, folderOf(work)), 0o755)
	os.WriteFile(filepath.Join(projects, folderOf(work), "s-a.jsonl"), []byte(`{"cwd":"`+work+`","type":"user"}`+"\n"), 0o644)
	t.Setenv("DISPATCHER_PROJECTS_DIR", projects)
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	token := filepath.Join(dir, "token")
	os.WriteFile(token, []byte("pod-token\n"), 0o600)
	t.Setenv("DISPATCHER_IDENTITY", token)
	list := filepath.Join(dir, "sessions")
	os.WriteFile(list, []byte("kept\t"+work+"\t\tthe owner\t2026-12-01T00:00Z\nold\t"+filepath.Join(dir, "nowhere")+"\t\t\t\n"), 0o644)
	calls := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "agent-open")
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$* [$AGENT_OPEN_HOW]\" >> "+calls+"\necho \"agent-open: $2 in $3\"\n"), 0o755)

	status := http.StatusOK
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/attend/reopen" || r.Header.Get("Authorization") != "Bearer pod-token" {
			http.Error(w, `{"error":"no"}`, http.StatusForbidden)
			return
		}
		asked = r.URL.Query().Get("started")
		if status != http.StatusOK {
			http.Error(w, `{"error":"no such call"}`, status)
			return
		}
		json.NewEncoder(w).Encode(message.Reopen{Sessions: []message.ToReopen{
			{ID: "s-a", Name: "alpha", Cwd: work, Model: "claude-opus-5-5", Was: message.Busy},
			{ID: "s-x", Name: "lost", Cwd: "/w/x", Was: message.Idle},
		}})
	}))
	defer srv.Close()
	t.Setenv("DISPATCHER_URL", srv.URL)

	var out bytes.Buffer
	t.Setenv("DISPATCHER_SESSION", "")
	flags := map[string][]string{"list": {list}, "open": {script + " --start-one"}, "settle": {"0s"}, "wait": {"0s"},
		"started": {"2026-12-10T04:00:00Z"}}
	if err := reopenCmd(context.Background(), flags, &out); err != nil {
		t.Fatal(err)
	}
	if asked != "2026-12-10T04:00:00Z" {
		t.Errorf("the dispatcher is told the container started at %q", asked)
	}
	b, _ := os.ReadFile(calls)
	want := "--start-one alpha " + work + " s-a claude-opus-5-5 [the pod's start: it was busy when the last pod went]\n" +
		"--start-one kept " + work + " - - [the pod's start: remembered in the pod]\n"
	if string(b) != want {
		t.Errorf("agent-open was asked:\n%s\nnot:\n%s", b, want)
	}
	for _, says := range []string{"opened 2: alpha, kept", "not opened 2:", "lost: this pod's home has no conversation s-x", "old: its directory " + filepath.Join(dir, "nowhere") + " is gone"} {
		if !strings.Contains(out.String(), says) {
			t.Errorf("it does not say %q:\n%s", says, out.String())
		}
	}

	// Run by hand in a session: that session's doing. One whose window is
	// there already (exit 6) is said so, not as one not opened.
	os.Remove(calls)
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$* [$AGENT_OPEN_HOW]\" >> "+calls+"\n[ \"$2\" != kept ] || { echo \"agent-open: $2 is open already\"; exit 6; }\necho \"agent-open: $2 in $3\"\n"), 0o755)
	t.Setenv("DISPATCHER_SESSION", "s-here")
	out.Reset()
	if err := reopenCmd(context.Background(), flags, &out); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(calls)
	want = "--start-one alpha " + work + " s-a claude-opus-5-5 [agent-open --start, run in a session: it was busy when the last pod went]\n" +
		"--start-one kept " + work + " - - [agent-open --start, run in a session: remembered in the pod]\n"
	if string(b) != want {
		t.Errorf("run in a session, agent-open was asked:\n%s\nnot:\n%s", b, want)
	}
	for _, says := range []string{"opened 1: alpha", "open already 1: kept", "not opened 2:"} {
		if !strings.Contains(out.String(), says) {
			t.Errorf("it does not say %q:\n%s", says, out.String())
		}
	}
	if strings.Contains(out.String(), "  kept:") {
		t.Errorf("one open already is listed as not opened:\n%s", out.String())
	}
	t.Setenv("DISPATCHER_SESSION", "")
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$* [$AGENT_OPEN_HOW]\" >> "+calls+"\necho \"agent-open: $2 in $3\"\n"), 0o755)

	// A dispatcher from before this: what the pod remembers.
	os.Remove(calls)
	status = http.StatusNotFound
	out.Reset()
	if err := reopenCmd(context.Background(), flags, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "--start-one kept "+work+" - - [the pod's start: remembered in the pod]\n" ||
		!strings.Contains(out.String(), "only the sessions this pod remembers") {
		t.Errorf("with a dispatcher that does not know the call: %s\n%s", b, out.String())
	}
}

// TestReopenNote: dispatcher reopen --note says what a session opened
// again is told first (ADR 0136): the general line, when its conversation
// was last written before this container started; nothing when it was
// written since (its harness ran here), or the container's start or the
// conversation is not known.
func TestReopenNote(t *testing.T) {
	dir := t.TempDir()
	conv := filepath.Join(dir, "s-a.jsonl")
	os.WriteFile(conv, []byte("{}\n"), 0o644)
	written := time.Date(2026, 12, 10, 19, 50, 0, 0, time.UTC)
	os.Chtimes(conv, written, written)
	started := time.Date(2026, 12, 10, 20, 14, 30, 0, time.UTC)

	var out bytes.Buffer
	if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}, "started": {started.Format(time.RFC3339Nano)}}, &out); err != nil {
		t.Fatal(err)
	}
	note := strings.TrimSpace(out.String())
	want := "The dispatcher: this pod restarted at 2026-12-10 20:14 UTC, and this session was opened again on its conversation. " +
		"Any background shell, monitor or watcher you started there is gone, and its end will not wake you. " +
		"Your timed messages, watches (dispatcher watch) and child tasks are kept. Check what you were waiting on, and start again what you still need."
	if note != want {
		t.Errorf("note:\n%s\nwant:\n%s", note, want)
	}
	if strings.Contains(note, "\n") {
		t.Error("the note is more than one line, with no command to list")
	}
	// Written in the two seconds after the start as read: from before it
	// (the start is known to the second at best).
	out.Reset()
	reopenCmd(context.Background(), map[string][]string{"note": {conv}, "started": {written.Add(-time.Second).Format(time.RFC3339Nano)}}, &out)
	if !strings.HasPrefix(out.String(), "The dispatcher: this pod restarted at 2026-12-10 19:49 UTC,") {
		t.Errorf("written a second after the start as read: %q", out.String())
	}
	for name, at := range map[string]time.Time{"written since the start": written.Add(-3 * time.Second), "an hour since": written.Add(-time.Hour), "the start not known": {}} {
		out.Reset()
		started := "none"
		if !at.IsZero() {
			started = at.Format(time.RFC3339Nano)
		}
		if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}, "started": {started}}, &out); err != nil || out.Len() != 0 {
			t.Errorf("%s: %q, %v; want nothing", name, out.String(), err)
		}
	}
	// A harness started here on it (agent-open --run touched FILE since
	// the start) that wrote nothing: no note; FILE from before the start,
	// or none, changes nothing.
	ran := filepath.Join(dir, "ran-a")
	os.WriteFile(ran, nil, 0o644)
	for name, at := range map[string]time.Time{"ran here": started.Add(time.Minute), "ran at the start": started} {
		os.Chtimes(ran, at, at)
		out.Reset()
		if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}, "ran": {ran}, "started": {started.Format(time.RFC3339Nano)}}, &out); err != nil || out.Len() != 0 {
			t.Errorf("%s: %q, %v; want nothing", name, out.String(), err)
		}
	}
	for name, f := range map[string]string{"ran in the last pod": ran, "never ran": filepath.Join(dir, "ran-none")} {
		before := started.Add(-time.Minute)
		os.Chtimes(ran, before, before)
		out.Reset()
		if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}, "ran": {f}, "started": {started.Format(time.RFC3339Nano)}}, &out); err != nil || strings.TrimSpace(out.String()) != want {
			t.Errorf("%s: %q, %v; want the note", name, out.String(), err)
		}
	}
	out.Reset()
	if err := reopenCmd(context.Background(), map[string][]string{"note": {filepath.Join(dir, "none.jsonl")}, "started": {started.Format(time.RFC3339Nano)}}, &out); err != nil || out.Len() != 0 {
		t.Errorf("no conversation: %q, %v; want nothing", out.String(), err)
	}
	if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}, "started": {"soon"}}, &out); err == nil {
		t.Error("a start that is no time was taken")
	}
	// This container's own start, read from /proc where it is not given:
	// a conversation from before the machine started is older.
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(conv, old, old)
	out.Reset()
	if _, err := os.Stat("/proc/1/stat"); err == nil {
		if err := reopenCmd(context.Background(), map[string][]string{"note": {conv}}, &out); err != nil || !strings.HasPrefix(out.String(), "The dispatcher: this pod restarted at ") {
			t.Errorf("with this container's start: %q, %v", out.String(), err)
		}
	}
}
