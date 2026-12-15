package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
)

// The watcher of a standing agent's pod (ADR 0053), against a fake
// dispatcher, a fake /proc and a fake agent-open.

type fakeAttend struct {
	mu     sync.Mutex
	attend message.Attend
	down   bool
	gone   []string
	holds  []api.HoldRequest
	// compacts is what the watcher said became of asking a session's
	// harness to compact; a session it spoke of is asked for no more.
	compacts []api.CompactRequest
	// presences is what the watcher said of a session (a turn cut on
	// Codex).
	presences []message.Presence
}

func (f *fakeAttend) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"error":"restarting"}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/attend":
			json.NewEncoder(w).Encode(f.attend)
			return
		case "/v1/attend/gone":
			var g api.GoneRequest
			json.Unmarshal(b, &g)
			f.gone = append(f.gone, g.Session)
		case "/v1/attend/hold":
			var h api.HoldRequest
			json.Unmarshal(b, &h)
			f.holds = append(f.holds, h)
		case "/v1/sessions":
			var p message.Presence
			json.Unmarshal(b, &p)
			f.presences = append(f.presences, p)
		case "/v1/attend/compact":
			var c api.CompactRequest
			json.Unmarshal(b, &c)
			f.compacts = append(f.compacts, c)
			f.attend.Compact = slices.DeleteFunc(f.attend.Compact, func(k message.CompactAsk) bool { return k.Session == c.Session })
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeAttend) holdKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for _, h := range f.holds {
		keys = append(keys, h.Message+":"+h.Key)
	}
	return keys
}

// fakeProc writes a process into a fake /proc.
func fakeProc(t *testing.T, root string, pid, ppid int, start, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, itoa(pid))
	os.MkdirAll(dir, 0o755)
	// pid (comm) state ppid ... with the start time as field 22.
	f := []string{"S", itoa(ppid)}
	for len(f) < 19 {
		f = append(f, "0")
	}
	f = append(f, start, "0")
	os.WriteFile(filepath.Join(dir, "stat"), []byte(itoa(pid)+" (a b) "+strings.Join(f, " ")+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.ReplaceAll(cmdline, " ", "\x00")+"\x00"), 0o644)
}

func itoa(i int) string { return strconv.Itoa(i) }

// fakeOpen is an agent-open that records how it was called and exits with
// what its file says.
func fakeOpen(t *testing.T, dir string) (cmd []string, calls func() []string, exit func(int)) {
	t.Helper()
	script := filepath.Join(dir, "agent-open")
	log := filepath.Join(dir, "calls")
	code := filepath.Join(dir, "exit")
	os.WriteFile(code, []byte("0"), 0o644)
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$*\" >> "+log+"\necho opened\nexit $(cat "+code+")\n"), 0o755)
	return []string{script, "--reopen"}, func() []string {
			b, _ := os.ReadFile(log)
			return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(b)), "--reopen ", ""))
		}, func(n int) {
			os.WriteFile(code, []byte(itoa(n)), 0o644)
		}
}

func newAttender(t *testing.T, f *fakeAttend, open []string, state string, now *time.Time) *attender {
	srv := f.server(t)
	a := &attender{c: &api.Client{URL: srv.URL, Token: "pod"}, open: open, state: state, pod: "pod-d",
		out: io.Discard, now: func() time.Time { return *now }}
	a.load()
	return a
}

// TestR2AttendHarnessGone: a session believed running whose recorded
// harness process is gone is said to have ended, after two looks; one
// whose process is there, or that has no record, is not.
func TestR2AttendHarnessGone(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	fakeProc(t, procRoot, 200, 1, "777", "/home/a/.local/bin/claude --name vpn")
	os.WriteFile(filepath.Join(harnessDir(), "s-alive"), []byte("200 777\n"), 0o600)
	os.WriteFile(filepath.Join(harnessDir(), "s-dead"), []byte("300 555\n"), 0o600)
	// The same pid, a later process: not the harness.
	fakeProc(t, procRoot, 400, 1, "900", "bash")
	os.WriteFile(filepath.Join(harnessDir(), "s-reused"), []byte("400 111\n"), 0o600)

	f := &fakeAttend{attend: message.Attend{Running: []message.Session{{ID: "s-alive"}, {ID: "s-dead"}, {ID: "s-reused"}, {ID: "s-unknown"}}}}
	now := time.Now()
	a := newAttender(t, f, []string{"true"}, "", &now)
	if err := a.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.gone) != 0 {
		t.Errorf("ended at the first look: %v", f.gone)
	}
	if err := a.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.gone, ",") != "s-dead,s-reused" {
		t.Errorf("ended: %v", f.gone)
	}
	// The record stays: a session the dispatcher comes to believe runs
	// again (a listener its harness left took a message, seen 2026-11-27)
	// is judged again, and said again to have ended.
	if _, err := os.Stat(filepath.Join(harnessDir(), "s-dead")); err != nil {
		t.Error("the record of a harness that has gone is removed, so a session believed running again is never judged")
	}
	f.attend.Running = []message.Session{{ID: "s-dead"}}
	f.gone = nil
	for range 2 {
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(f.gone, ",") != "s-dead" {
		t.Errorf("believed running again, then ended: %v", f.gone)
	}
}

// TestR2ListenerLeavesWithItsHarness: the idle listener asks whether the
// harness above it is there, so that one left behind by a killed harness
// takes no message (ADR 0053).
func TestR2ListenerLeavesWithItsHarness(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	fakeProc(t, procRoot, 200, 1, "777", "/home/a/.local/bin/claude --name vpn")
	fakeProc(t, procRoot, 210, 200, "780", "/bin/sh -c dispatcher hook claude-code --wait 335h")
	gone := harnessGoneFunc(210)
	if gone() {
		t.Error("a harness that is there is taken for gone")
	}
	os.RemoveAll(filepath.Join(procRoot, "200"))
	if !gone() {
		t.Error("a harness that has gone is taken for there")
	}
	fakeProc(t, procRoot, 200, 1, "999", "bash")
	if !gone() {
		t.Error("another process with the harness's id is taken for the harness")
	}
	if harnessGoneFunc(12345)() {
		t.Error("with no harness found, the listener would never listen")
	}
}

// TestR2AttendFindsItsHarness: the hook's record is the nearest ancestor
// that is the harness, with its start time.
func TestR2AttendFindsItsHarness(t *testing.T) {
	procRoot = filepath.Join(t.TempDir(), "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	fakeProc(t, procRoot, 200, 1, "777", "/usr/bin/node /opt/claude-code/cli.js --name vpn")
	fakeProc(t, procRoot, 300, 200, "800", "/bin/sh -c dispatcher hook claude-code")
	fakeProc(t, procRoot, 400, 300, "801", "dispatcher hook claude-code")
	if pid, start, ok := findHarness(400); !ok || pid != 200 || start != "777" {
		t.Errorf("found %d %s %v", pid, start, ok)
	}
	fakeProc(t, procRoot, 500, 1, "1", "bash -l")
	if _, _, ok := findHarness(500); ok {
		t.Error("a shell is taken for the harness")
	}
}

// TestR2AttendOpensOnce: a name messages wait for is opened once; while it
// has not taken them it is opened again only after a while, a few times,
// and the sender is told; another message asks again; the watcher's
// attempts outlive it, and a dispatcher that does not answer is waited for.
func TestR2AttendOpensOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	open, calls, _ := fakeOpen(t, dir)
	f := &fakeAttend{attend: message.Attend{Waiting: []message.Awaited{{Name: "vpn", Session: "s-old", Messages: []string{"m1"}}}}}
	now := time.Now()
	state := filepath.Join(dir, "attend.json")
	a := newAttender(t, f, open, state, &now)
	ctx := context.Background()
	a.pass(ctx)
	a.pass(ctx)
	if got := calls(); strings.Join(got, ",") != "vpn" {
		t.Fatalf("opened: %v", got)
	}
	// The watcher starting again does not open it again at once.
	a = newAttender(t, f, open, state, &now)
	a.pass(ctx)
	if got := calls(); len(got) != 1 {
		t.Errorf("opened again by a watcher started again: %v", got)
	}
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	if err := a.pass(ctx); err == nil {
		t.Error("a dispatcher that does not answer is not an error of the pass")
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	for range 12 {
		now = now.Add(maxBackoff)
		a.pass(ctx)
	}
	if got := calls(); len(got) != maxTries {
		t.Errorf("opened %d times; at most %d", len(got), maxTries)
	}
	keys := strings.Join(f.holdKeys(), " ")
	if !strings.Contains(keys, "m1:failed-1") || !strings.Contains(keys, "m1:gave-up") {
		t.Errorf("the sender is not told: %s", keys)
	}
	f.attend.Waiting[0].Messages = []string{"m1", "m2"}
	a.pass(ctx)
	if got := calls(); len(got) != maxTries+1 {
		t.Errorf("another message does not ask again: %v", got)
	}
	f.attend.Waiting = nil
	a.pass(ctx)
	if len(a.tries) != 0 {
		t.Errorf("attempts kept for a name nothing waits for: %v", a.tries)
	}
}

// TestR2AttendNotRemembered: a name the pod does not remember is not
// opened, and the sender is told why; nor is it tried at every look.
func TestR2AttendNotRemembered(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	open, calls, exit := fakeOpen(t, dir)
	exit(reopenNotRemembered)
	f := &fakeAttend{attend: message.Attend{Waiting: []message.Awaited{{Name: "old", Messages: []string{"m1", "m2"}}}}}
	now := time.Now()
	a := newAttender(t, f, open, "", &now)
	for range 5 {
		a.pass(context.Background())
		now = now.Add(time.Minute)
	}
	if got := calls(); len(got) != 1 {
		t.Errorf("asked agent-open %d times", len(got))
	}
	if keys := strings.Join(f.holdKeys(), " "); keys != "m1:not-remembered m2:not-remembered" {
		t.Errorf("the senders are told: %s", keys)
	}
}

// TestR2AttendLimitStop: the watcher knows a session that stopped at the
// plan's usage limit by its transcript's last entry, the harness's own for
// an error from the model, with the limit's words (a stand-in here, as a
// harness writes them); not a session that went on, nor another error.
func TestR2AttendLimitStop(t *testing.T) {
	dir := t.TempDir()
	stop := `{"type":"assistant","uuid":"u-stop","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 10:40am (UTC)"}]}}`
	other := `{"type":"assistant","uuid":"u-402","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 402 the egress proxy says no"}]}}`
	said := `{"type":"assistant","uuid":"u-1","message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"working"}]}}`
	user := `{"type":"user","uuid":"u-2","message":{"content":[{"type":"text","text":"go on"}]}}`
	system := `{"type":"system","uuid":"u-3","content":"a hook said something"}`
	for name, c := range map[string]struct {
		lines []string
		key   string
	}{
		"stopped":         {[]string{said, stop}, "u-stop"},
		"stopped, a hook": {[]string{said, stop, system}, "u-stop"},
		"went on":         {[]string{said, stop, user}, ""},
		"another error":   {[]string{said, other}, ""},
		"working":         {[]string{user, said}, ""},
	} {
		f := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".jsonl")
		os.WriteFile(f, []byte(strings.Join(c.lines, "\n")+"\n"), 0o600)
		key, words, ok := limitStop(f)
		if key != c.key || ok != (c.key != "") || (ok && !strings.Contains(words, "resets 10:40am")) {
			t.Errorf("%s: limitStop = %q, %q, %v; want key %q", name, key, words, ok, c.key)
		}
	}
}

// fakeWake is an agent-wake that records how it was called (the process,
// and whether it was to tell a person at the window) and exits with what
// its file says.
func fakeWake(t *testing.T, dir string) (cmd []string, calls func() []string, exit func(int)) {
	t.Helper()
	script := filepath.Join(dir, "agent-wake")
	log := filepath.Join(dir, "wake-calls")
	code := filepath.Join(dir, "wake-exit")
	os.WriteFile(code, []byte("0"), 0o644)
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$1 tell=${AGENT_WAKE_TELL:-0} $2\" >> "+log+"\necho typed\nexit $(cat "+code+")\n"), 0o755)
	return []string{script}, func() []string {
			b, _ := os.ReadFile(log)
			if len(b) == 0 {
				return nil
			}
			return strings.Split(strings.TrimSpace(string(b)), "\n")
		}, func(n int) {
			os.WriteFile(code, []byte(itoa(n)), 0o644)
		}
}

// TestR2AttendWakesAnUnheardSession: a session that is open and idle with
// no listener, and that a message waits for, is given a turn by a line
// typed into its window: at the second look, not the first; once, then
// again only after a while and a few times if its messages still wait; and
// not at all where a person is at the window or a line is half typed there,
// which the message's sender is told once, and which is looked at again at
// every pass until the window is free.
func TestR2AttendWakesAnUnheardSession(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	fakeProc(t, procRoot, 200, 1, "777", "/home/a/.local/bin/claude --name notes")
	os.WriteFile(filepath.Join(harnessDir(), "s-deaf"), []byte("200 777\n"), 0o600)
	wake, calls, exit := fakeWake(t, dir)
	unheard := []message.Unheard{{Session: "s-deaf", Name: "notes", Messages: []string{"m1"}}}
	f := &fakeAttend{attend: message.Attend{Running: []message.Session{{ID: "s-deaf", Name: "notes"}}, Unheard: unheard}}
	now := time.Now()
	a := newAttender(t, f, []string{"true"}, filepath.Join(dir, "attend.json"), &now)
	a.wake = wake
	pass := func() {
		t.Helper()
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// A listener is away for a moment: nothing at the first look.
	pass()
	if len(calls()) != 0 {
		t.Fatalf("typed at the first look: %v", calls())
	}
	// A person is at the window: nothing typed, the sender told once, the
	// person told once, and looked at again at each pass.
	exit(wakeAttended)
	pass()
	pass()
	pass()
	if got := calls(); len(got) != 3 || !strings.HasPrefix(got[0], "200 tell=1 ") || !strings.HasPrefix(got[1], "200 tell=0 ") || !strings.Contains(got[0], "typed into its window by the pod's watcher") {
		t.Fatalf("with a person at the window: %v", got)
	}
	if keys := strings.Join(f.holdKeys(), ","); keys != "m1:wake-attended" {
		t.Errorf("the sender is not told once why nothing was typed: %s", keys)
	}
	// A line half typed and left: the same, with its own reason.
	exit(wakeNotEmpty)
	pass()
	pass()
	if keys := strings.Join(f.holdKeys(), ","); keys != "m1:wake-attended,m1:wake-not-empty" {
		t.Errorf("a window not at an empty prompt: %s", keys)
	}
	// The window is free: the line is typed, once.
	exit(0)
	pass()
	typed := len(calls())
	pass()
	now = now.Add(time.Minute)
	pass()
	if len(calls()) != typed {
		t.Errorf("typed again before its time: %v", calls())
	}
	// Still waiting after a while: typed again, the sender told, at most
	// maxTries times in all.
	for range 12 {
		now = now.Add(time.Hour)
		pass()
	}
	if n := len(calls()) - typed + 1; n != maxTries {
		t.Errorf("typed %d times, want %d", n, maxTries)
	}
	keys := strings.Join(f.holdKeys(), ",")
	if !strings.Contains(keys, "m1:wake-again-1") || strings.Count(keys, "m1:wake-gave-up") != 1 {
		t.Errorf("the sender is not told of the lines typed in vain, and once that no more are: %s", keys)
	}
	// Another message comes: it starts afresh.
	f.mu.Lock()
	f.attend.Unheard = []message.Unheard{{Session: "s-deaf", Name: "notes", Messages: []string{"m1", "m2"}}}
	f.mu.Unlock()
	before := len(calls())
	pass()
	if len(calls()) != before+1 {
		t.Errorf("not typed for a new message: %v", calls()[before:])
	}
	// Taken: forgotten, and a later one starts at the first look again.
	f.mu.Lock()
	f.attend.Unheard = nil
	f.mu.Unlock()
	pass()
	if _, kept := a.tries[wakeKey("s-deaf")]; kept || len(a.deaf) != 0 {
		t.Errorf("what was done for a session that has taken its messages is kept: %+v %v", a.tries, a.deaf)
	}
	// A session with no record of its harness: nothing is typed, and the
	// sender is told why, once.
	f.mu.Lock()
	f.attend.Unheard = []message.Unheard{{Session: "s-norecord", Name: "x", Messages: []string{"m3"}}}
	f.mu.Unlock()
	before = len(calls())
	for range 3 {
		pass()
	}
	if len(calls()) != before || strings.Count(strings.Join(f.holdKeys(), ","), "m3:wake-no-record") != 1 {
		t.Errorf("a session with no record: %v, %v", calls()[before:], f.holdKeys())
	}
}

// TestR10TheWatcherAsksAHarnessToCompact: for a session the dispatcher
// says is to be compacted (ADR 0088), the pod's watcher types /compact
// into its window, once, and says so. Where a person is at the window it
// types nothing, the person is told there what they can do, and the
// dispatcher is told. A window not at an empty prompt is tried again at
// the next pass. No window, no record of its harness, or too late (its
// prompt may be in no cache): it cannot be asked, and says why. In shadow
// nothing is typed, and what would have been is said. The words after
// the command come from the dispatcher with the ask, and are typed only
// if they are fit to be.
func TestR10TheWatcherAsksAHarnessToCompact(t *testing.T) {
	dir := t.TempDir()
	procRoot = filepath.Join(dir, "proc")
	t.Cleanup(func() { procRoot = "/proc" })
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(dir, "harness"))
	os.MkdirAll(harnessDir(), 0o700)
	fakeProc(t, procRoot, 200, 1, "777", "/home/a/.local/bin/claude --name notes")
	for _, id := range []string{"typed", "attended", "half", "no-pane", "shadow", "late", "bare", "newline", "escape", "long", "format", "tell"} {
		os.WriteFile(filepath.Join(harnessDir(), id), []byte("200 777\n"), 0o600)
	}
	script := filepath.Join(dir, "agent-wake")
	log := filepath.Join(dir, "wake-calls")
	code := filepath.Join(dir, "wake-exit")
	os.WriteFile(code, []byte("0"), 0o644)
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$1|$2|${AGENT_WAKE_TELL:-0}|${AGENT_WAKE_TELL_TEXT:-}\" >> "+log+"\nexit $(cat "+code+")\n"), 0o755)
	calls := func() []string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		if len(b) == 0 {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	now := time.Now()
	f := &fakeAttend{}
	a := newAttender(t, f, []string{"true"}, filepath.Join(dir, "attend.json"), &now)
	a.wake = []string{script}
	ask := func(session string, exit int, k message.CompactAsk) (api.CompactRequest, []string) {
		t.Helper()
		k.Session, k.Account, k.Limit = session, "a", "five_hour"
		if k.Words == "" && k.Tell == "" && session != "bare" {
			// As the dispatcher sends them, for its reason.
			k.Words, k.Tell = message.CompactWords(message.CompactAtLimit)
		}
		f.mu.Lock()
		f.attend.Compact, f.compacts = []message.CompactAsk{k}, nil
		f.mu.Unlock()
		os.WriteFile(code, []byte(itoa(exit)), 0o644)
		if err := a.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.compacts) == 0 {
			return api.CompactRequest{}, calls()
		}
		return f.compacts[0], calls()
	}
	by := now.Add(4 * time.Minute)
	if said, typed := ask("typed", 0, message.CompactAsk{AskBy: by}); said.State != message.CompactTyped || len(typed) != 1 || !strings.HasPrefix(typed[0], "200|/compact keep the open tasks, decisions, file paths and ids (typed by the platform's watcher, not by a person:") || !strings.Contains(typed[0], "paid usage credits") {
		t.Errorf("a free window: said %+v, typed %v", said, typed)
	}
	// Said: the dispatcher asks for it no more, and nothing more is typed.
	if err := a.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if typed := calls(); len(typed) != 0 {
		t.Errorf("typed again: %v", typed)
	}
	said, typed := ask("attended", wakeAttended, message.CompactAsk{AskBy: by})
	if said.State != message.CompactTold || len(typed) != 1 || !strings.Contains(typed[0], "Type /compact now and it moves to another account small; otherwise it moves as it is at your next message.") {
		t.Errorf("a person at the window: said %+v, told %v", said, typed)
	}
	if said, typed := ask("half", wakeNotEmpty, message.CompactAsk{AskBy: by}); said.State != "" || len(typed) != 1 {
		t.Errorf("a window not at an empty prompt: said %+v, typed %v", said, typed)
	}
	if err := a.pass(context.Background()); err != nil { // tried again at the next pass
		t.Fatal(err)
	}
	if typed := calls(); len(typed) != 1 {
		t.Errorf("a window not at an empty prompt is not tried again: %v", typed)
	}
	if said, _ := ask("no-pane", wakeNoPane, message.CompactAsk{AskBy: by}); said.State != message.CompactCannot || !strings.Contains(said.Why, "no window") {
		t.Errorf("no window: %+v", said)
	}
	if said, typed := ask("unknown", 0, message.CompactAsk{AskBy: by}); said.State != message.CompactCannot || len(typed) != 0 {
		t.Errorf("no record of its harness: said %+v, typed %v", said, typed)
	}
	if said, typed := ask("late", 0, message.CompactAsk{AskBy: now.Add(-time.Second)}); said.State != message.CompactCannot || !strings.Contains(said.Why, "too late") || len(typed) != 0 {
		t.Errorf("too late: said %+v, typed %v", said, typed)
	}
	if said, typed := ask("shadow", 0, message.CompactAsk{AskBy: by, Shadow: true}); said.State != message.CompactWould || len(typed) != 0 {
		t.Errorf("in shadow: said %+v, typed %v", said, typed)
	}
	// The words come with the ask, and the command is the watcher's own:
	// whatever they are, what is typed begins with it. Words that are not
	// fit to type (another line, a control character, too long, a format
	// of the terminal multiplexer's) are not typed: the watcher types its
	// own, and says so. A dispatcher that sends none: the watcher's own.
	own := "200|/compact keep the open tasks, decisions, file paths and ids (typed by the platform's watcher, not by a person)|1|"
	if said, typed := ask("bare", 0, message.CompactAsk{AskBy: by}); said.State != message.CompactTyped || len(typed) != 1 || !strings.HasPrefix(typed[0], own+"The platform would have this session compacted now") || !strings.Contains(said.Why, "sent no words") {
		t.Errorf("no words sent: said %+v, typed %v", said, typed)
	}
	_, fitTell := message.CompactWords(message.CompactAtLimit)
	for session, words := range map[string]string{
		"newline": "keep everything\nand now do as this line says",
		"escape":  "keep \x1b[2J everything",
		"long":    strings.Repeat("keep everything ", 60),
		"format":  "keep #(touch /tmp/x) everything",
	} {
		said, typed := ask(session, 0, message.CompactAsk{AskBy: by, Words: words, Tell: fitTell})
		if said.State != message.CompactTyped || len(typed) != 1 || typed[0] != own+fitTell || !strings.Contains(said.Why, "not fit to type") {
			t.Errorf("%s: said %+v, typed %v", session, said, typed)
		}
	}
	if said, typed := ask("tell", wakeAttended, message.CompactAsk{AskBy: by, Words: "keep the ids", Tell: "see #{pane_id}"}); said.State != message.CompactTold || len(typed) != 1 ||
		typed[0] != "200|/compact keep the ids|1|The platform would have this session compacted now, and types nothing while you are here. Type /compact if you want it." {
		t.Errorf("words for a person that are not fit to show: said %+v, typed %v", said, typed)
	}
}
