package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// The peers a dispatcher gives the owner's machine, as its JSON says them.
func somePeers(now time.Time) []message.Peer {
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	return []message.Peer{
		{Address: "owner", Kind: "owner"},
		{Address: "agent/desk", Kind: "agent", Agent: "desk"},
		{Address: "session/aaaa1111-0000", Kind: "session", Agent: "desk", Name: "vpn", Named: "desk/vpn", Running: true, State: "busy", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(1)},
		{Address: "session/bbbb2222-0000", Kind: "session", Agent: "desk", Name: "prices", Named: "desk/prices", Running: true, State: "idle, not listening: it gets messages at its next turn", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(30)},
		{Address: "session/cccc3333-0000", Kind: "session", Agent: "platform", Name: "build", Named: "platform/build", Running: true, State: "idle", Pod: "agent-platform-0", Mode: "interactive", Standing: true, ForOwner: 2, Seen: at(90)},
		{Address: "session/dddd4444-0000", Kind: "session", Agent: "platform", Name: "vpn", Named: "platform/vpn", Running: true, State: "busy", Pod: "agent-platform-0", Mode: "interactive", Standing: true, ForOwner: 1, Seen: at(2)},
		{Address: "session/eeee5555-0000", Kind: "session", Agent: "review", Running: true, State: "busy", Pod: "review-1-abcde", Mode: "headless", Seen: at(3)},
		{Address: "session/ffff6666-0000", Kind: "session", Agent: "host", Name: "code", Named: "host/code", Running: true, State: "idle", Where: "interactive on the owner's machine", Seen: at(0)},
		{Address: "session/aaaa7777-0000", Kind: "session", Agent: "review", State: "not running (kept)", Pod: "review-0-zzzzz", Mode: "headless", Seen: at(600)},
		{Address: "session/9999aaaa-0000", Kind: "session", Agent: "desk", Name: "notes", Named: "desk/notes", State: "not running (kept)", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(500)},
		{Address: "session/8888bbbb-0000", Kind: "session", Agent: "desk", Name: "notes", State: "not running (kept)", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(900)},
	}
}

// TestR2GoOrder: the sessions are listed by how much each needs the owner:
// idle with something unread for him, then working with something unread,
// then idle, then busy, then those not running that can be gone to. The
// owner's own machine's sessions, and a standing agent's session that no
// name reaches any more, are not listed.
func TestR2GoOrder(t *testing.T) {
	now := time.Now()
	var got []string
	for _, s := range sessions(somePeers(now)) {
		got = append(got, s.By())
	}
	want := "platform/build platform/vpn desk/prices desk/vpn session/eeee5555-0000 desk/notes session/aaaa7777-0000"
	if strings.Join(got, " ") != want {
		t.Errorf("order:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	first := sessions(somePeers(now))[0].line(now)
	if !strings.HasPrefix(first, "platform/build ") || !strings.Contains(first, "2 unread for you") || !strings.Contains(first, "cccc3333") {
		t.Errorf("a line: %q", first)
	}
}

// TestR2GoNeedsYou: the list says of each idle session whether the owner
// has seen what it finished: it went idle after he last went to it, or he
// never went. Those are listed before the idle ones he has seen, after the
// ones with something unread for him, and a line above says how many need
// him. A busy session, a headless run and one not running are not judged.
func TestR2GoNeedsYou(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	idle := func(id, name string, finished, visited time.Time, unread int) message.Peer {
		return message.Peer{Address: "session/" + id, Kind: "session", Agent: "desk", Name: name, Named: "desk/" + name, Running: true, State: "idle",
			Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(1), IdleSince: finished, Visited: visited, ForOwner: unread}
	}
	all := sessions([]message.Peer{
		idle("aaaa0001", "seen", at(300), at(200), 0),
		idle("aaaa0002", "finished-since", at(275), at(400), 0),
		idle("aaaa0003", "never-gone-to", at(60*30), time.Time{}, 0),
		idle("aaaa0004", "wrote", at(10), at(5), 2),
		// One that went idle before the dispatcher kept when: by when it was heard from.
		idle("aaaa0005", "old-and-seen", time.Time{}, at(0), 0),
		{Address: "session/aaaa0006", Kind: "session", Agent: "desk", Name: "working", Named: "desk/working", Running: true, State: "busy", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(1)},
		{Address: "session/aaaa0007", Kind: "session", Agent: "review", Running: true, State: "idle", Pod: "review-1", Mode: "headless", Seen: at(1)},
		{Address: "session/aaaa0008", Kind: "session", Agent: "desk", Name: "closed", Named: "desk/closed", State: "not running (kept)", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(9)},
	})
	var got []string
	lines := map[string]string{}
	for _, s := range all {
		got = append(got, s.By())
		lines[s.By()] = strings.Join(strings.Fields(s.line(now)), " ")
	}
	want := "desk/wrote desk/finished-since desk/never-gone-to desk/seen desk/old-and-seen session/aaaa0007 desk/working desk/closed"
	if strings.Join(got, " ") != want {
		t.Errorf("order:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	for by, has := range map[string]string{
		"desk/finished-since": "idle, finished 07:25, not seen aaaa0002",
		"desk/never-gone-to":  "idle, finished Nov 28 06:00, not seen aaaa0003",
		"desk/seen":           "idle, seen aaaa0001",
		"desk/old-and-seen":   "idle, seen aaaa0005",
		"desk/wrote":          "idle, seen, 2 unread for you aaaa0004",
		"desk/working":        "busy aaaa0006",
		"session/aaaa0007":    "idle, headless aaaa0007",
		"desk/closed":         "closed, opens again when gone to aaaa0008",
	} {
		if !strings.Contains(lines[by], has) {
			t.Errorf("%s: %q lacks %q", by, lines[by], has)
		}
	}
	if needing(all) != "3 need you" || needing(all[:1]) != "1 needs you" || needing(all[3:]) != "none needs you" {
		t.Errorf("the total: %q, %q, %q", needing(all), needing(all[:1]), needing(all[3:]))
	}
	// A dispatcher from before it told of this says it of no session:
	// then none is judged, and the list is as it was.
	for _, s := range sessions(somePeers(now)) {
		if l := s.line(now); strings.Contains(l, "seen") || s.unseen() {
			t.Errorf("judged with a dispatcher that does not tell: %q", l)
		}
	}
	// The numbered list begins with it.
	var out bytes.Buffer
	pick(all, strings.NewReader("\n"), &out, false)
	if !strings.HasPrefix(out.String(), "3 need you\n 1  desk/wrote") {
		t.Errorf("the list: %q", out.String())
	}
}

// TestR2GoNeedsYouOnlyWhatIsHis (ADR 0057): a turn finished and not seen
// needs the owner only where it is his to see. One another opened that he
// never went to (an agent's session, a task's another made: the
// dispatcher says why) is listed among the idle ones, said to be not his,
// and not counted; so is one open at his terminal now, which he sees as
// it finishes. One of those that sent him a message he has not read, or
// that its harness put off its model, still needs him. Where the
// dispatcher does not say who opened it, it is his.
func TestR2GoNeedsYouOnlyWhatIsHis(t *testing.T) {
	now := time.Date(2026, 12, 11, 21, 50, 0, 0, time.UTC)
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	idle := func(id, agent, name, notHis string) message.Peer {
		return message.Peer{Address: "session/" + id, Kind: "session", Agent: agent, Name: name, Named: agent + "/" + name, Running: true, State: "idle",
			Pod: "agent-" + agent + "-0", Mode: "interactive", Standing: true, Seen: at(1), IdleSince: at(10), NotHis: notHis}
	}
	loop := idle("aaaa0001", "platform", "loop", "opened by pod agent-platform-0, no session said")
	mine := idle("aaaa0002", "desk", "vpn", "")
	wrote := idle("aaaa0003", "platform", "wake", "opened by platform/carman (said)")
	wrote.ForOwner = 1
	moved := idle("aaaa0004", "platform", "side", "opened by platform/carman (said)")
	moved.Switched = "asked for claude-opus-5-5, on claude-sonnet-5-5"
	task := idle("aaaa0005", "director", "t1211-2036-f7764235", "opened by the dispatcher, for task lifecycle-start/aaaa0005")
	task.Standing = false
	task.Lifecycle = &message.LifecyclePeer{Task: "t1211-2036-f7764235", Tier: "pod", TaskState: "open"}
	attached := idle("aaaa0006", "director", "main", "")
	attached.Standing = false
	attached.Visited = at(60)
	attached.Lifecycle = &message.LifecyclePeer{Task: "t1209-2124-8a87ef2c", Tier: "pod", TaskState: "open", Conversation: "main", Attached: true}
	all := sessions([]message.Peer{loop, mine, wrote, moved, task, attached})
	var got []string
	lines := map[string]string{}
	for _, s := range all {
		got = append(got, s.By())
		lines[s.By()] = strings.Join(strings.Fields(s.line(now)), " ")
	}
	want := "platform/wake desk/vpn platform/side platform/loop director/t1211-2036-f7764235 director/main"
	if strings.Join(got, " ") != want {
		t.Errorf("order:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	for by, has := range map[string]string{
		"platform/loop":                "idle, finished 21:40, not yours aaaa0001",
		"desk/vpn":                     "idle, finished 21:40, not seen aaaa0002",
		"platform/wake":                "idle, finished 21:40, not yours, 1 unread for you aaaa0003",
		"platform/side":                "its model was changed",
		"director/t1211-2036-f7764235": "idle, finished 21:40, not yours, task t1211-2036-f7764235 open",
		"director/main":                "open at a terminal, task t1209-2124-8a87ef2c open",
	} {
		if !strings.Contains(lines[by], has) {
			t.Errorf("%s: %q lacks %q", by, lines[by], has)
		}
	}
	needs := map[string]bool{}
	for _, s := range all {
		needs[s.By()] = s.needs()
	}
	if !needs["desk/vpn"] || !needs["platform/wake"] || !needs["platform/side"] || needs["platform/loop"] || needs["director/t1211-2036-f7764235"] || needs["director/main"] {
		t.Errorf("which need him: %v", needs)
	}
	if needing(all) != "3 need you" {
		t.Errorf("the total: %q", needing(all))
	}
	// Gone from his terminal, his conversation's turn since is his to see.
	attached.Lifecycle.Attached = false
	if s := sessions([]message.Peer{attached})[0]; !s.needs() || !strings.Contains(s.line(now), "not seen") {
		t.Errorf("his conversation, left: %q", s.line(now))
	}
}

// TestR2GoOlderDispatcher: a dispatcher that does not yet say a session's
// pod and how it runs apart says them in words, which are read.
func TestR2GoOlderDispatcher(t *testing.T) {
	got := sessions([]message.Peer{
		{Address: "session/aaaa1111", Kind: "session", Agent: "desk", Name: "vpn", Named: "desk/vpn", Running: true, State: "idle", Where: "interactive in agent-desk-0"},
		{Address: "session/bbbb2222", Kind: "session", Agent: "review", Running: true, State: "busy", Where: "headless in review-1-abc"},
	})
	if len(got) != 2 || got[0].Pod != "agent-desk-0" || got[0].Mode != "interactive" || got[1].Mode != "headless" || got[1].Pod != "review-1-abc" {
		t.Errorf("read from words: %+v", got)
	}
	// It does not say which agents are standing: a session at a terminal
	// is gone to at a view, as it was then.
	c := config{Context: "local", Namespace: "agents", Kubectl: "kubectl"}
	if argv, _, err := attach(c, got[0]); err != nil || !strings.Contains(strings.Join(argv, " "), " agent-view aaaa1111 vpn") {
		t.Errorf("gone to: %v, %v", argv, err)
	}
}

// TestR2GoResolve: a session is named by AGENT/NAME, by its name alone when
// one session has it, by session/ID, or by the start of its id; a name two
// have says which, and one nobody has is an error.
func TestR2GoResolve(t *testing.T) {
	all := sessions(somePeers(time.Now()))
	for word, want := range map[string]string{
		"desk/vpn": "desk/vpn", "prices": "desk/prices", "cccc": "platform/build", "session/dddd4444-0000": "platform/vpn",
		"aaaa7": "session/aaaa7777-0000", "notes": "desk/notes", "eeee5555-0000": "session/eeee5555-0000",
		// What a notice names (the first eight characters of the id): a
		// session that runs, a standing agent's that does not, a job's
		// kept conversation.
		"cccc3333": "platform/build", "9999aaaa": "desk/notes", "aaaa7777": "session/aaaa7777-0000",
	} {
		s, err := resolve(all, word)
		if err != nil || s.By() != want {
			t.Errorf("%q: %q, %v; want %q", word, s.By(), err, want)
		}
	}
	if _, err := resolve(all, "vpn"); err == nil || !strings.Contains(err.Error(), "desk/vpn") || !strings.Contains(err.Error(), "platform/vpn") {
		t.Errorf("a name two sessions have: %v", err)
	}
	if _, err := resolve(all, "aaaa"); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("the start of two ids: %v", err)
	}
	for _, none := range []string{"nosuch", "aa", "host/code"} {
		if _, err := resolve(all, none); err == nil {
			t.Errorf("%q names a session", none)
		}
	}
}

// TestR2GoWhatIsRun: a session in a standing agent's pod is gone to with
// kubectl exec into the pod, at a view of its own; a job's kept
// conversation with the checkout's script, and says so when no checkout is
// named; a headless run has nothing to go to; nothing is run with no context.
func TestR2GoWhatIsRun(t *testing.T) {
	all := sessions(somePeers(time.Now()))
	by := func(word string) session {
		s, err := resolve(all, word)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// A kubectl that knows of no pod (it is asked whether a kept
	// conversation is open in one).
	kubectl := filepath.Join(t.TempDir(), "kubectl")
	os.WriteFile(kubectl, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	c := config{Context: "local", Namespace: "agents", Kubectl: kubectl, Term: "xterm-256color", Host: "laptop"}
	argv, _, err := attach(c, by("platform/build"))
	argv[0] = "kubectl"
	want := "kubectl --context local --namespace agents exec -it agent-platform-0 -- env AGENT_TERM=xterm-256color AGENT_ATTACH_ID=laptop/platform/build AGENT_VIEW_BEAT=1 agent-view cccc3333-0000 build"
	if err != nil || strings.Join(argv, " ") != want {
		t.Errorf("a standing session:\n got %s, %v\nwant %s", strings.Join(argv, " "), err, want)
	}
	// Beside it, with no terminal, the word that this end is there.
	if got := strings.Join(beat(argv), " "); got != "kubectl --context local --namespace agents exec -i agent-platform-0 -- env AGENT_TERM=xterm-256color AGENT_ATTACH_ID=laptop/platform/build agent-view --beat" {
		t.Errorf("the beat: %s", got)
	}
	if beat([]string{"/src/scripts/deploy.sh", "local", "agent", "resume", "x"}) != nil {
		t.Error("a beat beside what is not a view")
	}
	// Not running, remembered by its pod: the same, and the pod opens it again.
	if argv, _, err = attach(c, by("desk/notes")); err != nil || !strings.HasSuffix(strings.Join(argv, " "), "agent-view 9999aaaa-0000 notes") || argv[7] != "agent-desk-0" {
		t.Errorf("a standing session that is not running: %v, %v", argv, err)
	}
	if _, _, err = attach(c, by("aaaa7")); err == nil || !strings.Contains(err.Error(), "CARMAN_CHECKOUT") || !strings.Contains(err.Error(), "agent resume aaaa7777") {
		t.Errorf("a job's conversation with no checkout named: %v", err)
	}
	c.Checkout = "/src/checkout"
	argv, dir, err := attach(c, by("aaaa7"))
	if err != nil || strings.Join(argv, " ") != "/src/checkout/scripts/deploy.sh local agent resume aaaa7777-0000" || dir != "/src/checkout" {
		t.Errorf("a job's conversation: %v in %s, %v", argv, dir, err)
	}
	if _, _, err = attach(c, by("eeee")); err == nil || !strings.Contains(err.Error(), "headless") {
		t.Errorf("a headless run: %v", err)
	}
	c.Context = ""
	if _, _, err = attach(c, by("platform/build")); err == nil || !strings.Contains(err.Error(), "CARMAN_CONTEXT") {
		t.Errorf("with no context: %v", err)
	}
}

// TestR2GoConfiguration: the program's own variables, with the client's as
// the fallback for the dispatcher.
func TestR2GoConfiguration(t *testing.T) {
	env := map[string]string{"CARMAN_CONTEXT": "local", "DISPATCHER_URL": "http://d", "DISPATCHER_TOKEN": "t", "TERM": "xterm"}
	c := configFrom(func(k string) string { return env[k] })
	if c.Context != "local" || c.Namespace != "carman" || c.Kubectl != "kubectl" || c.URL != "http://d" || c.Token != "t" || c.Checkout != "" {
		t.Errorf("defaults: %+v", c)
	}
	env["CARMAN_DISPATCHER_URL"], env["CARMAN_DISPATCHER_TOKEN"], env["CARMAN_NAMESPACE"], env["CARMAN_KUBECTL"] = "http://other", "u", "agents", "/bin/k"
	c = configFrom(func(k string) string { return env[k] })
	if c.URL != "http://other" || c.Token != "u" || c.Namespace != "agents" || c.Kubectl != "/bin/k" {
		t.Errorf("its own variables: %+v", c)
	}
}

// TestR2GoNumberedList: with no fzf or no terminal, a numbered list; a
// number chooses, anything else is nothing chosen.
func TestR2GoNumberedList(t *testing.T) {
	all := sessions(somePeers(time.Now()))
	var out bytes.Buffer
	s, err := pick(all, strings.NewReader("3\n"), &out, false)
	if err != nil || s.By() != "desk/prices" || !strings.Contains(out.String(), " 1  platform/build") {
		t.Errorf("the third: %q, %v\n%s", s.By(), err, out.String())
	}
	for _, in := range []string{"\n", "0\n", "99\n", "x\n", ""} {
		if _, err := pick(all, strings.NewReader(in), &out, false); err != errCancelled {
			t.Errorf("%q: %v, want nothing chosen", in, err)
		}
	}
}

// TestR2GoKeep: how the attach ended says what to do. Status 0 is a leave;
// the pod's refusal is given back and not tried again; anything else is a
// drop, which without --keep ends in an error and with it is attached
// again, at the session its name reaches by then, until it is left.
func TestR2GoKeep(t *testing.T) {
	now := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(somePeers(now))
	}))
	defer srv.Close()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	// A kubectl that ends as the next line of a file says.
	script := filepath.Join(dir, "kubectl")
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in *--beat) cat >/dev/null; exit 0 ;; esac\necho \"$*\" >> "+calls+"\ncode=$(head -1 "+dir+"/codes)\nsed -i.bak 1d "+dir+"/codes\nexit ${code:-0}\n"), 0o755)
	codes := func(s string) { os.WriteFile(filepath.Join(dir, "codes"), []byte(s), 0o644); os.Remove(calls) }
	count := func() int {
		b, _ := os.ReadFile(calls)
		return strings.Count(string(b), "agent-view")
	}
	firstWait, quickFailure = 10*time.Millisecond, 0
	defer func() { firstWait, quickFailure = 2*time.Second, 5*time.Second }()
	c := config{Context: "local", Namespace: "agents", Kubectl: script, URL: srv.URL, Token: "t"}
	all, err := fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := resolve(all, "platform/build")

	codes("0\n")
	if got := stay(context.Background(), c, s, true); got != exitLeft || count() != 1 {
		t.Errorf("left: status %d after %d attaches", got, count())
	}
	codes("1\n0\n")
	if got := stay(context.Background(), c, s, false); got != exitError || count() != 1 {
		t.Errorf("a drop without --keep: status %d after %d attaches", got, count())
	}
	codes("1\n137\n255\n0\n")
	if got := stay(context.Background(), c, s, true); got != exitLeft || count() != 4 {
		t.Errorf("three drops, then left, with --keep: status %d after %d attaches", got, count())
	}
	// This end goes while attached (its window is closed): what it runs is
	// ended with it, and that is a leave, whatever kubectl would have done.
	said := filepath.Join(dir, "said")
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in *--beat) ps -o pgid= -p $$ > "+said+".group; while read w; do [ \"$w\" = bye ] && { echo bye > "+said+"; exit 0; }; done; exit 0 ;; esac\necho \"$*\" >> "+calls+"\ntrap '' HUP\nexec sleep 30\n"), 0o755)
	os.Remove(calls)
	began := time.Now()
	go func() {
		time.Sleep(300 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGHUP)
	}()
	if got := stay(context.Background(), c, s, true); got != exitLeft || count() != 1 || time.Since(began) > 10*time.Second {
		t.Errorf("hung up while attached: status %d after %d attaches and %s", got, count(), time.Since(began))
	}
	// And the pod was told that this end left, so its view goes at once.
	if b, _ := os.ReadFile(said); strings.TrimSpace(string(b)) != "bye" {
		t.Errorf("the pod was not told that this end left: %q", b)
	}
	// The beat is not of this program's process group: a terminal that goes
	// hangs its foreground group up all at once (so it is when the program
	// runs under a shell), and the beat must still be there to carry the bye.
	if _, err := exec.LookPath("ps"); err == nil {
		b, _ := os.ReadFile(said + ".group")
		if g := strings.TrimSpace(string(b)); g == "" || g == strconv.Itoa(syscall.Getpgrp()) {
			t.Errorf("the beat runs in process group %q, this program's is %d", g, syscall.Getpgrp())
		}
	}
	// The hang-up reaches what it runs first, and this program a moment
	// later (both are of the terminal's foreground group): still a leave,
	// said to the pod, and not a drop to attach again after.
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in *--beat) while read w; do [ \"$w\" = bye ] && { echo bye > "+said+"; exit 0; }; done; exit 0 ;; esac\necho \"$*\" >> "+calls+"\nsleep 0.3\nkill -HUP $$\n"), 0o755)
	os.Remove(calls)
	os.Remove(said)
	go func() {
		time.Sleep(400 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGHUP)
	}()
	if got := stay(context.Background(), c, s, true); got != exitLeft || count() != 1 {
		t.Errorf("what it runs hung up just before it: status %d after %d attaches", got, count())
	}
	if b, _ := os.ReadFile(said); strings.TrimSpace(string(b)) != "bye" {
		t.Errorf("the pod was not told that this end left, its attach having ended first: %q", b)
	}
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in *--beat) cat >/dev/null; exit 0 ;; esac\necho \"$*\" >> "+calls+"\ncode=$(head -1 "+dir+"/codes)\nsed -i.bak 1d "+dir+"/codes\nexit ${code:-0}\n"), 0o755)
	// Nothing to show (the pod has no tmux session yet, or not that
	// window): given back at once without --keep; with it, gone to again,
	// as a pod that has restarted opens its sessions one by one.
	codes("3\n0\n")
	if got := stay(context.Background(), c, s, false); got != viewRefused || count() != 1 {
		t.Errorf("nothing to show, without --keep: status %d after %d attaches", got, count())
	}
	codes("1\n3\n3\n0\n")
	if got := stay(context.Background(), c, s, true); got != exitLeft || count() != 4 {
		t.Errorf("a drop, nothing to show twice, then left: status %d after %d attaches", got, count())
	}
	// Not for ever: a way that has not held for long enough is given up,
	// with what it last ended as.
	quickFailure, keepTrying = time.Hour, 60*time.Millisecond
	defer func() { keepTrying = 5 * time.Minute }()
	codes("3\n3\n3\n3\n3\n3\n3\n3\n3\n3\n3\n3\n")
	began = time.Now()
	if got := stay(context.Background(), c, s, true); got != viewRefused || count() < 2 || count() > 8 || time.Since(began) < keepTrying {
		t.Errorf("nothing to show for too long: status %d after %d attaches and %s", got, count(), time.Since(began))
	}
	codes("1\n1\n1\n1\n1\n1\n1\n1\n1\n1\n1\n1\n")
	if got := stay(context.Background(), c, s, true); got != exitError || count() < 2 || count() > 8 {
		t.Errorf("dropped at once for too long: status %d after %d attaches", got, count())
	}
}

// TestR2GoResumePods: a job's kept conversation that is open, in the pod
// made for it, is gone to there with agent-attach (that pod has no window
// for a view to find), whether the dispatcher knows a session that runs in
// the pod or only the cluster knows the pod, by its label. No other pod is
// made and no checkout is needed. One that is open nowhere is opened by
// the checkout's script, once: going again never makes a pod.
func TestR2GoResumePods(t *testing.T) {
	now := time.Now()
	peers := []message.Peer{
		{Address: "session/abcd1111-0000", Kind: "session", Agent: "review", Name: "resumed", Named: "review/resumed", Running: true, State: "idle", Pod: "resume-review-abcd1111-1-x", Mode: "interactive", Seen: now},
		{Address: "session/abcd2222-0000", Kind: "session", Agent: "review", Name: "nightly", Named: "review/nightly", State: "not running (kept)", Pod: "review-0-zzzzz", Mode: "headless", Seen: now.Add(-time.Hour)},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(peers)
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	read := func(name string) string { b, _ := os.ReadFile(file(name)); return string(b) }
	// A kubectl that says which pods have a conversation open as a file
	// says, and ends an exec as the next line of another says.
	script := file("kubectl")
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in\n*--beat) cat >/dev/null; exit 0 ;;\n*' get pods '*) echo \"$*\" >> "+file("asked")+
		"; [ ! -f "+file("fails")+" ] || { echo 'no such context' >&2; exit 1; }; cat "+file("open")+" 2>/dev/null; exit 0 ;;\nesac\n"+
		"echo \"$*\" >> "+file("calls")+"\ncode=$(head -1 "+file("codes")+")\nsed -i.bak 1d "+file("codes")+"\nexit ${code:-0}\n"), 0o755)
	// The checkout's script, which only says it was run.
	checkout := file("checkout")
	os.MkdirAll(filepath.Join(checkout, "scripts"), 0o755)
	os.WriteFile(filepath.Join(checkout, "scripts", "deploy.sh"), []byte("#!/bin/sh\necho \"$*\" >> "+file("made")+"\nexit 1\n"), 0o755)
	c := config{Context: "local", Namespace: "agents", Kubectl: script, URL: srv.URL, Token: "t", Term: "xterm", Host: "laptop"}
	all := sessions(peers)
	by := func(word string) session {
		s, err := resolve(all, word)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// The dispatcher knows the session that runs in the pod.
	argv, _, err := attach(c, by("review/resumed"))
	if want := script + " --context local --namespace agents exec -it resume-review-abcd1111-1-x -- env AGENT_TERM=xterm AGENT_ATTACH_ID=laptop/review/resumed agent-attach"; err != nil || strings.Join(argv, " ") != want {
		t.Errorf("a conversation open in its pod:\n got %s, %v\nwant %s", strings.Join(argv, " "), err, want)
	}
	if beat(argv) != nil || read("asked") != "" {
		t.Errorf("beside it: a beat %v, the cluster asked %q", beat(argv), read("asked"))
	}
	// Only the cluster knows: a pod that carries the conversation's id.
	os.WriteFile(file("open"), []byte("resume-review-abcd2222-7-y"), 0o644)
	argv, _, err = attach(c, by("review/nightly"))
	if err != nil || !strings.HasSuffix(strings.Join(argv, " "), " exec -it resume-review-abcd2222-7-y -- env AGENT_TERM=xterm AGENT_ATTACH_ID=laptop/review/nightly agent-attach") {
		t.Errorf("a kept conversation a pod has open: %v, %v", argv, err)
	}
	if asked := read("asked"); !strings.Contains(asked, "--context local --namespace agents get pods --selector conversation=abcd2222-0000 --field-selector status.phase!=Succeeded,status.phase!=Failed") {
		t.Errorf("what the cluster was asked: %q", asked)
	}
	if got := stay(context.Background(), c, by("review/nightly"), false); got != exitLeft || read("made") != "" || !strings.Contains(read("calls"), "resume-review-abcd2222-7-y") {
		t.Errorf("going to it: status %d, made %q, ran %q", got, read("made"), read("calls"))
	}
	// Open nowhere: the checkout's script opens it, and is said when no
	// checkout is named; so is a cluster that could not be asked.
	os.Remove(file("open"))
	if _, _, err = attach(c, by("review/nightly")); err == nil || !strings.Contains(err.Error(), "CARMAN_CHECKOUT") || strings.Contains(err.Error(), "could not be asked") {
		t.Errorf("open nowhere, no checkout named: %v", err)
	}
	os.WriteFile(file("fails"), nil, 0o644)
	if _, _, err = attach(c, by("review/nightly")); err == nil || !strings.Contains(err.Error(), "could not be asked") || !strings.Contains(err.Error(), "no such context") {
		t.Errorf("a cluster that could not be asked: %v", err)
	}
	os.Remove(file("fails"))
	c.Checkout = checkout
	if argv, in, err := attach(c, by("review/nightly")); err != nil || strings.Join(argv, " ") != checkout+"/scripts/deploy.sh local agent resume abcd2222-0000" || in != checkout {
		t.Errorf("open nowhere: %v in %s, %v", argv, in, err)
	}
	// With --keep the script that makes a pod is run once, however it ends.
	firstWait, quickFailure = 10*time.Millisecond, 0
	defer func() { firstWait, quickFailure = 2*time.Second, 5*time.Second }()
	if got := stay(context.Background(), c, by("review/nightly"), true); got != exitError || strings.Count(read("made"), "agent resume") != 1 {
		t.Errorf("a pod that could not be made, with --keep: status %d, made %q", got, read("made"))
	}
	// A pod it did make, whose connection then dropped, is gone to again there.
	os.Remove(file("made"))
	os.Remove(file("calls"))
	os.WriteFile(filepath.Join(checkout, "scripts", "deploy.sh"), []byte("#!/bin/sh\necho \"$*\" >> "+file("made")+"\necho resume-review-abcd2222-9-z > "+file("open")+"\nexit 1\n"), 0o755)
	if got := stay(context.Background(), c, by("review/nightly"), true); got != exitLeft || strings.Count(read("made"), "agent resume") != 1 || !strings.Contains(read("calls"), "exec -it resume-review-abcd2222-9-z") {
		t.Errorf("a pod made, then dropped, with --keep: status %d, made %q, ran %q", got, read("made"), read("calls"))
	}
}

// TestR2TheListSaysWhoOpenedASession: a session's line ends with who
// opened it, and who closed it, as the dispatcher has them (ADR
// 0091); one of which it says nothing is as before.
func TestR2TheListSaysWhoOpenedASession(t *testing.T) {
	now := time.Now()
	all := sessions([]message.Peer{
		{Address: "session/aaaa1111-0000", Kind: "session", Agent: "platform", Name: "trial", Named: "platform/trial", Running: true, State: message.Idle,
			Pod: "agent-platform-0", Mode: "interactive", Standing: true, Seen: now, OpenedBy: "platform/director", Closed: "the owner, agent-open --close"},
		{Address: "session/bbbb2222-0000", Kind: "session", Agent: "platform", Name: "old", Named: "platform/old", Running: true, State: message.Idle,
			Pod: "agent-platform-0", Mode: "interactive", Standing: true, Seen: now},
	})
	if len(all) != 2 {
		t.Fatalf("sessions: %+v", all)
	}
	for _, s := range all {
		line, row := s.line(now), s.row(now)
		switch s.Name {
		case "trial":
			if !strings.HasSuffix(line, "  opened by platform/director; closed by the owner, agent-open --close") || !strings.Contains(row, "opened by platform/director") {
				t.Errorf("who opened it is not said:\n%s\n%s", line, row)
			}
		case "old":
			if strings.Contains(line, "opened by") || strings.Contains(row, "opened by") {
				t.Errorf("an opener is said of a session the dispatcher says none of:\n%s\n%s", line, row)
			}
		}
	}
}

// TestR2TheListSaysWhoseModelItsHarnessChanged (ADR
// 0092): a session the dispatcher marks as put off
// its model by its harness needs the owner, busy or idle, and its line
// says what it asked for and what it is on; a job's session and one that
// does not run do not.
func TestR2TheListSaysWhoseModelItsHarnessChanged(t *testing.T) {
	now := time.Now()
	says := "asked for claude-strong-5, on claude-small-5 since 2026-12-04 04:12 UTC (the model needs usage credits on this account)"
	peer := func(name, switched string) message.Peer {
		p := message.Peer{Address: "session/" + name + "-0000-1111", Kind: "session", Agent: "desk", Name: name, Named: "desk/" + name, Running: true, State: message.Busy,
			Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: now, Switched: switched}
		if switched != "" {
			p.SwitchedAt = now.Add(-time.Hour)
		}
		return p
	}
	job := peer("job", says)
	job.Mode, job.Standing = "headless", false
	gone := peer("gone", says)
	gone.Running, gone.State = false, "not running (kept)"
	fine := peer("fine", "")
	fine.Model, fine.StartedOn = "claude-strong-5", "claude-strong-5-20261101"
	all := sessions([]message.Peer{fine, job, peer("moved", says), gone})
	// The model a session started on and the one that answered it last, as
	// far as either is known.
	for _, c := range [][3]string{
		{"", "", ""},
		{"", "claude-a-5", "answered by claude-a-5"},
		{"claude-a-5", "claude-a-5", "on claude-a-5 since its start"},
		{"claude-a-5", "claude-b-5", "started on claude-a-5, answered by claude-b-5"},
	} {
		if got := (session{StartedOn: c[0], Model: c[1]}).models(); got != c[2] {
			t.Errorf("started on %q, answered by %q: %q, want %q", c[0], c[1], got, c[2])
		}
	}
	if len(all) != 4 || needing(all) != "1 needs you" || all[0].Name != "moved" {
		t.Fatalf("%s, first %s: %+v", needing(all), all[0].Name, all)
	}
	for _, s := range all {
		line, row := s.line(now), s.row(now)
		switch s.Name {
		case "moved":
			if !s.needs() || !strings.Contains(line, "busy, its model was changed") || !strings.HasSuffix(line, "  its harness changed its model: "+says) || !strings.Contains(row, "its harness changed its model: asked for claude-strong-5, on claude-small-5") {
				t.Errorf("%s:\n%s\n%s", s.Name, line, row)
			}
		case "job", "gone":
			if s.needs() || strings.Contains(line, "its model was changed") {
				t.Errorf("%s, which is not at a terminal he can go to:\n%s", s.Name, line)
			}
		case "fine":
			// One on its model says which, and no more.
			if s.needs() || strings.Contains(line, "changed") || !strings.HasSuffix(line, "  on claude-strong-5 since its start") || !strings.HasSuffix(row, "on claude-strong-5 since its start") {
				t.Errorf("one on its model:\n%s\n%s", line, row)
			}
		}
	}
}

func TestR10SessionShowsTierChange(t *testing.T) {
	words := "work/claude next (high), was old (low)"
	s := sessions([]message.Peer{{Kind: "session", Address: "session/one", Running: true, Mode: "interactive", TierSettings: words, Model: "actual"}})[0]
	for _, line := range []string{s.line(time.Now()), s.row(time.Now())} {
		if !strings.Contains(line, words) || !strings.Contains(line, "actual") || s.moved() {
			t.Fatal(line)
		}
	}
}
