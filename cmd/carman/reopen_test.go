package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestR2GoReopensClosed: going to a standing agent's session that is not
// running has it opened again in its pod first, the conversation's id and
// the session's name as arguments and not in the script's text, and then
// shows it as any session is shown. A pod that cannot open it again is not
// asked a second time, with --keep or without; one that is still starting
// is, with --keep. A session that runs, and a job's kept conversation, are
// gone to as before.
func TestR2GoReopensClosed(t *testing.T) {
	now := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(somePeers(now))
	}))
	defer srv.Close()
	script, calls, codes := fakeKubectl(t)
	c := config{Context: "local", Namespace: "agents", Kubectl: script, URL: srv.URL, Token: "t", Term: "xterm", Host: "laptop"}
	all, err := fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	by := func(word string) session {
		s, err := resolve(all, word)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	closed := by("desk/notes")
	if !closed.closed() || by("platform/build").closed() || by("aaaa7").closed() {
		t.Fatalf("which are closed: %v %v %v", closed.closed(), by("platform/build").closed(), by("aaaa7").closed())
	}
	if l := closed.line(now); !strings.Contains(l, "closed, opens again when gone to") {
		t.Errorf("how the list says it: %q", l)
	}
	firstWait, quickFailure = 10*time.Millisecond, 0
	defer func() { firstWait, quickFailure = 2*time.Second, 5*time.Second }()
	opens := func() int { return strings.Count(calls(), "\nagent-open\n9999aaaa-0000\nnotes\n") }
	views := func() int { return strings.Count(calls(), "\nagent-view\n9999aaaa-0000\nnotes\n") }

	codes("0\n0\n")
	if got := stay(context.Background(), c, closed, false); got != exitLeft {
		t.Errorf("a closed session: status %d", got)
	}
	want := strings.Join([]string{"call", "--context", "local", "--namespace", "agents", "exec", "agent-desk-0", "--", "sh", "-c"}, "\n") + "\n" +
		reopenInPod + "\nagent-open\n9999aaaa-0000\nnotes\ncall\n"
	if !strings.HasPrefix(calls(), want) || opens() != 1 || views() != 1 {
		t.Errorf("what opens it again, and then shows it:\n got %q\nwant it to start %q", calls(), want)
	}
	for _, in := range []string{"9999aaaa", "notes"} {
		if strings.Contains(reopenInPod, in) {
			t.Errorf("the pod's script holds %q", in)
		}
	}
	// The pod cannot open it again: said, no view, and no second try.
	for _, keep := range []bool{false, true} {
		codes(fmt.Sprintf("%d\n0\n0\n", cannotOpen))
		if got := stay(context.Background(), c, closed, keep); got != viewRefused || opens() != 1 || views() != 0 {
			t.Errorf("it cannot be opened again (keep %v): status %d after %d tries and %d views", keep, got, opens(), views())
		}
	}
	// The pod is still starting: given back without --keep; with it, asked
	// again, and the view after.
	codes("3\n0\n0\n")
	if got := stay(context.Background(), c, closed, false); got != viewRefused || opens() != 1 || views() != 0 {
		t.Errorf("a pod still starting, without --keep: status %d after %d tries and %d views", got, opens(), views())
	}
	codes("3\n1\n0\n0\n")
	if got := stay(context.Background(), c, closed, true); got != exitLeft || opens() != 3 || views() != 1 {
		t.Errorf("a pod still starting, with --keep: status %d after %d tries and %d views", got, opens(), views())
	}
	// A session that runs is only shown.
	codes("0\n")
	if got := stay(context.Background(), c, by("platform/build"), false); got != exitLeft || strings.Contains(calls(), "agent-open") {
		t.Errorf("a session that runs: status %d, ran %q", got, calls())
	}
}

// TestR2GoReopenInThePod: what runs in the pod, with an agent-open and a
// tmux that only say what they were asked. A session with a window, or
// whose harness runs, is left as it is; a conversation a harness has open
// is refused; otherwise agent-open is given the name, the conversation's
// id and the directory the conversation was held in, read from the
// conversation's own records and not from its folder's name. What cannot
// be opened again ends with 6, and a pod that is still starting with 3.
func TestR2GoReopenInThePod(t *testing.T) {
	for _, need := range []string{"awk", "grep", "sed"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skip("no " + need)
		}
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	state := filepath.Join(home, "state")
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(filepath.Join(state, "harness"), 0o755)
	file := func(name string) string { return filepath.Join(state, name) }
	// A directory whose name the folder's name does not give back: a dot
	// and a dash are both a dash there.
	held := filepath.Join(home, "work", "my.project", "v1-2")
	os.MkdirAll(held, 0o755)
	munge := func(dir string) string { return regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(dir, "-") }
	const id = "abcd1234-0000-4000-8000-000000000001"
	conversation := func(folder string, cwds ...string) {
		os.RemoveAll(filepath.Join(home, ".claude"))
		if folder == "" {
			return
		}
		dir := filepath.Join(home, ".claude", "projects", folder)
		os.MkdirAll(dir, 0o755)
		var lines []string
		for _, cwd := range cwds {
			b, _ := json.Marshal(map[string]string{"type": "user", "cwd": cwd, "sessionId": id})
			lines = append(lines, string(b))
		}
		os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	// agent-open says what it was asked and makes the window; it fails when told to.
	os.WriteFile(filepath.Join(bin, "agent-open"), []byte("#!/bin/sh\n[ ! -f "+file("fails")+" ] || { echo 'agent-open: it failed'; exit 1; }\nprintf '%s\\n' \"$@\" > "+file("asked")+"\necho \"$1\" >> "+file("windows")+"\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\ncase \"$3\" in\nhas-session) [ -f "+file("session")+" ] ;;\nlist-windows) cat "+file("windows")+" 2>/dev/null ;;\nesac\n"), 0o755)
	run := func() (int, string, string) {
		os.Remove(file("asked"))
		cmd := exec.Command("sh", "-c", reopenInPod, "agent-open", id, "notes")
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH"), "AGENT_TMUX=" + filepath.Join(bin, "tmux"),
			"AGENT_READY_FILE=" + file("ready"), "AGENT_ATTACH_DIR=" + file("attach"), "AGENT_HARNESS_DIR=" + file("harness")}
		var said strings.Builder
		cmd.Stderr = &said
		out, err := cmd.Output()
		code := 0
		if err != nil {
			code = cmd.ProcessState.ExitCode()
		}
		b, _ := os.ReadFile(file("asked"))
		return code, string(b), string(out) + said.String()
	}
	conversation(munge(held), held)

	// The pod is still starting: no ready mark, or no tmux session yet.
	if code, asked, said := run(); code != viewRefused || asked != "" {
		t.Errorf("a pod not ready: status %d, agent-open %q, %s", code, asked, said)
	}
	os.WriteFile(file("ready"), nil, 0o644)
	if code, asked, said := run(); code != viewRefused || asked != "" {
		t.Errorf("a pod with no tmux session: status %d, agent-open %q, %s", code, asked, said)
	}
	os.WriteFile(file("session"), nil, 0o644)

	// Closed: opened again where the conversation was held.
	opened := held + "\n"
	code, asked, said := run()
	if code != 0 || asked != "notes\n"+held+"\n"+id+"\n" || said != "opened "+opened {
		t.Errorf("a closed session: status %d, agent-open %q, said %q", code, asked, said)
	}
	// Its window is there now: a second terminal opens nothing.
	if code, asked, said := run(); code != 0 || asked != "" || said != "window\n" {
		t.Errorf("a session with a window: status %d, agent-open %q, said %q", code, asked, said)
	}
	os.Remove(file("windows"))
	// The directory is the one the folder is named for, among those the
	// conversation's records say (it worked in another for a while), and
	// is not made from the folder's name.
	other := filepath.Join(home, "work")
	conversation(munge(held), other, held, other)
	if code, asked, _ := run(); code != 0 || asked != "notes\n"+held+"\n"+id+"\n" {
		t.Errorf("a conversation that moved about: status %d, agent-open %q", code, asked)
	}
	os.Remove(file("windows"))

	// Its harness runs after all, in a window of another name: left alone.
	// The record is of a process that is there, with its start where the
	// system says it.
	start := "0"
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", os.Getpid())); err == nil {
		s := string(b)
		start = strings.Fields(s[strings.LastIndex(s, ")")+1:])[19]
	}
	record := filepath.Join(file("harness"), id)
	os.WriteFile(record, fmt.Appendf(nil, "%d %s\n", os.Getpid(), start), 0o644)
	if code, asked, said := run(); code != 0 || asked != "" || said != "harness\n" {
		t.Errorf("a session whose harness runs: status %d, agent-open %q, said %q", code, asked, said)
	}
	if start != "0" {
		// A record whose process has gone and whose number another has now.
		os.WriteFile(record, fmt.Appendf(nil, "%d %s\n", os.Getpid(), "1"), 0o644)
		if code, asked, _ := run(); code != 0 || asked == "" {
			t.Errorf("a record of a process that has gone: status %d, agent-open %q", code, asked)
		}
		os.Remove(file("windows"))
	}
	os.Remove(record)
	// A harness that has the conversation open with no record and no
	// window of the name: refused, never a second one beside it.
	if _, err := exec.LookPath("pgrep"); err == nil {
		fake := filepath.Join(bin, "claude")
		os.WriteFile(fake, []byte("#!/bin/sh\nsleep 30\n"), 0o755)
		harness := exec.Command(fake, "--name", "notes", "--resume", id)
		if err := harness.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		code, asked, said := run()
		harness.Process.Kill()
		harness.Wait()
		if code != cannotOpen || asked != "" || !strings.Contains(said, "has conversation "+id+" open") {
			t.Errorf("a conversation a harness has open: status %d, agent-open %q, said %q", code, asked, said)
		}
		// What only names the conversation on its command line is no harness.
		os.WriteFile(filepath.Join(bin, "lister"), []byte("#!/bin/sh\nsleep 30\n"), 0o755)
		lister := exec.Command(filepath.Join(bin, "lister"), "--resume", id)
		if err := lister.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		code, asked, said = run()
		lister.Process.Kill()
		lister.Wait()
		os.Remove(file("windows"))
		if code != 0 || asked == "" {
			t.Errorf("a command that only names the conversation: status %d, agent-open %q, said %q", code, asked, said)
		}
	}

	// What cannot be opened again, each with why.
	for _, c := range []struct {
		what, why string
		make      func()
	}{
		{"no such conversation in this home", "has no conversation " + id, func() { conversation("") }},
		{"no record says the folder's directory", "does not say which directory", func() { conversation(munge(held), other) }},
		{"the directory has gone", "no longer in this pod", func() {
			gone := filepath.Join(home, "work", "gone")
			conversation(munge(gone), gone)
		}},
		{"agent-open fails", "agent-open: it failed", func() {
			conversation(munge(held), held)
			os.WriteFile(file("fails"), nil, 0o644)
		}},
	} {
		c.make()
		if code, asked, said := run(); code != cannotOpen || asked != "" || !strings.Contains(said, c.why) || strings.HasPrefix(said, "opened ") {
			t.Errorf("%s: status %d, agent-open %q, said %q", c.what, code, asked, said)
		}
	}
}
