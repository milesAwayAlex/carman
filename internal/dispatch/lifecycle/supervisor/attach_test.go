package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// termHarness is a harness that also opens at a person's terminal.
type termHarness struct {
	*fakeHarness
	tm      sync.Mutex
	opened  []Turn
	clients int
	alive   bool
	closed  int
}

func (h *termHarness) Open(_ context.Context, t Turn) (int, error) {
	h.tm.Lock()
	defer h.tm.Unlock()
	h.opened = append(h.opened, t)
	h.alive = true
	return 4242, nil
}

func (h *termHarness) Clients() int { h.tm.Lock(); defer h.tm.Unlock(); return h.clients }
func (h *termHarness) Alive() bool  { h.tm.Lock(); defer h.tm.Unlock(); return h.alive }
func (h *termHarness) Close(time.Duration) {
	h.tm.Lock()
	h.alive = false
	h.closed++
	h.tm.Unlock()
}
func (h *termHarness) Own() []int { return []int{99999} }

func (h *termHarness) set(clients int, alive bool) {
	h.tm.Lock()
	h.clients, h.alive = clients, alive
	h.tm.Unlock()
}

func (h *termHarness) state() (opened, closed int) {
	h.tm.Lock()
	defer h.tm.Unlock()
	return len(h.opened), h.closed
}

// quickAttach shortens how long a terminal may be away, how long a pod
// waits for a person, and how often the window is looked at.
func quickAttach(t *testing.T, linger, within time.Duration) {
	l, w, look, poll := attachLinger, attachWait, attachLook, attachPoll
	attachLinger, attachWait, attachLook, attachPoll = linger, within, 20*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { attachLinger, attachWait, attachLook, attachPoll = l, w, look, poll })
}

func termSupervisor(t *testing.T, lifecycle string) (*Supervisor, *fakeD, *termHarness) {
	s, d, h := newSupervisor(t, lifecycle)
	th := &termHarness{fakeHarness: h}
	s.Harness = th
	// The conversation is there: it is resumed.
	p := filepath.Join(s.Dir, "projects", "-session-work", sid+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o750)
	os.WriteFile(p, []byte("{}\n"), 0o640)
	return s, d, th
}

// askUntilOpen asks the pod's supervisor to open the session at a terminal
// until it is, as dispatcher attach does.
func askUntilOpen(t *testing.T, s *Supervisor) []string {
	t.Helper()
	var said []string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		resp, err := Ask(s.Socket, Request{Op: "attach", Session: sid})
		if err != nil && resp.Error == "" {
			continue // the pod is still setting up its socket
		}
		if err != nil {
			t.Fatalf("attach: %v", err)
		}
		if resp.Attach.Ready {
			return said
		}
		said = append(said, resp.Attach.Waiting)
	}
	t.Fatal("the session was not opened at the terminal")
	return nil
}

func until(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("not within %s: %s", within, what)
}

// R6 (ADR 0104): a person goes into a session whose pod
// waits out its grace. The harness is opened at his terminal on the
// session's conversation, model and flags; while he is there the pod is
// not suspended and the supervisor takes nothing for the session (the
// harness's hooks do); a turn of it holds his leaving off; once he has
// gone, it is ended, the session is headless again, what waits is a turn
// as before, and the grace counts from his leaving.
func TestR6_APersonGoesInAndLeaves(t *testing.T) {
	quickAttach(t, 200*time.Millisecond, 5*time.Second)
	s, d, h := termSupervisor(t, runner.Woken)
	d.send(message.Message{ID: "m1", From: "owner", Body: "first"})
	done := run(t, s)
	until(t, "the first turn", 2*time.Second, func() bool { return len(h.all()) == 1 })
	askUntilOpen(t, s)
	h.set(1, true)
	opened, _ := h.state()
	if opened != 1 {
		t.Fatalf("opened %d times", opened)
	}
	h.tm.Lock()
	o := h.opened[0]
	h.tm.Unlock()
	if !o.Resume || o.Session != sid || o.Model != "claude-opus-5-5" || o.Name != "t1" || !slices.Contains(o.Flags, "bypassPermissions") || o.Cwd != filepath.Join(s.Dir, "work") {
		t.Fatalf("opened with %+v", o)
	}
	// Held well past the grace (300ms); a message is left for his harness.
	time.Sleep(700 * time.Millisecond)
	d.send(message.Message{ID: "m2", From: "agent/x", Body: "while he is there"})
	time.Sleep(200 * time.Millisecond)
	if len(h.all()) != 1 {
		t.Fatalf("a headless turn ran while he was there: %+v", h.all())
	}
	if got := d.kinds(); !slices.Contains(got, runner.KindAttached) || slices.Contains(got, runner.KindHot) {
		t.Fatalf("reports while he is there: %v", got)
	}
	// Ask again: open already. The gate keeps the pod's tmux out of strays.
	if resp, err := Ask(s.Socket, Request{Op: "attach", Session: sid}); err != nil || !resp.Attach.Ready {
		t.Fatalf("asked again: %+v, %v", resp, err)
	}
	if !slices.Contains(s.ownProcs(), 99999) {
		t.Errorf("the harness's tmux is not the pod's own: %v", s.ownProcs())
	}
	// A turn runs at his terminal as he leaves: not ended in it.
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Busy})
	h.set(0, true)
	time.Sleep(500 * time.Millisecond)
	if _, closed := h.state(); closed != 0 {
		t.Fatal("ended in a turn")
	}
	left := time.Now()
	Ask(s.Socket, Request{Op: "turn", Session: sid, State: message.Idle})
	until(t, "ended once he had gone", 2*time.Second, func() bool { _, c := h.state(); return c == 1 })
	// Headless again: the message that waited is a turn as before.
	until(t, "the message that waited, as a turn", 2*time.Second, func() bool { return len(h.all()) == 2 })
	if !strings.Contains(h.all()[1].Prompt, "while he is there") {
		t.Errorf("the turn after he left: %q", h.all()[1].Prompt)
	}
	wait(t, done, 5*time.Second)
	got := strings.Join(d.kinds(), ",")
	for _, want := range []string{"attached,turn,idle,left", "left,idle,turn,idle,hot"} {
		if !strings.Contains(got, want) {
			t.Errorf("reports %s; want %s in them", got, want)
		}
	}
	if time.Since(left) < 300*time.Millisecond {
		t.Errorf("the pod ended %s after he left; the grace is 300ms", time.Since(left))
	}
	// The session said it is headless again once he had left.
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.presence, message.Idle) {
		t.Errorf("presence %v", d.presence)
	}
}

// R6: a pod woken for a person runs no turn for it and waits for him longer
// than its grace; one he never reaches ends after that. One whose harness
// he ends himself is left at once.
func TestR6_APodWokenForAPersonWaitsForHim(t *testing.T) {
	quickAttach(t, 200*time.Millisecond, 800*time.Millisecond)
	s, d, h := termSupervisor(t, runner.Attach)
	start := time.Now()
	wait(t, run(t, s), 5*time.Second)
	if took := time.Since(start); took < 800*time.Millisecond {
		t.Errorf("a pod woken for a person ended after %s, before waiting for him", took)
	}
	if len(h.all()) != 0 {
		t.Errorf("turns ran for it: %+v", h.all())
	}
	if got := strings.Join(d.kinds(), ","); got != "pod,hot" {
		t.Errorf("reports %s", got)
	}

	// He comes, and ends the harness himself.
	s, d, h = termSupervisor(t, runner.Attach)
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	time.Sleep(100 * time.Millisecond)
	h.set(1, false)
	until(t, "left when its harness ended", 2*time.Second, func() bool { return slices.Contains(d.kinds(), runner.KindLeft) })
	wait(t, done, 5*time.Second)
	for _, r := range d.reports {
		if r.Kind == runner.KindLeft && !strings.Contains(r.Reason, "ended at the terminal") {
			t.Errorf("left because %q", r.Reason)
		}
	}
}

// R6: what cannot be opened at a terminal says why: a pod only to compact,
// another session's id, and a pod that is ending.
func TestR6_AttachRefusals(t *testing.T) {
	quickAttach(t, 200*time.Millisecond, time.Second)
	s, _, _ := termSupervisor(t, runner.Compact)
	if r := s.attachAsked(sid); !strings.Contains(r.Error, "only compacts") {
		t.Errorf("a pod to compact: %+v", r)
	}
	s, _, _ = termSupervisor(t, runner.Woken)
	if r := s.attachAsked("another"); r.Error == "" {
		t.Errorf("another session's id: %+v", r)
	}
	if !s.closingNow() {
		t.Fatal("not closing")
	}
	if r := s.attachAsked(sid); !strings.Contains(r.Error, "ending") {
		t.Errorf("a pod that is ending: %+v", r)
	}
	// Asked before it was ending: the person goes first.
	s.reopen()
	if r := s.attachAsked(sid); r.Attach == nil || r.Attach.Ready {
		t.Fatalf("asked: %+v", r)
	}
	if s.closingNow() {
		t.Error("closing while a person waits to go in")
	}
}

// R6: the harness opened at a person's terminal asks nothing first: the
// directory it works in and each one its flags add are trusted in the home,
// as the dreamer's --add-dir of the installation's definitions.
func TestR6TheFirstStartAsksNothing(t *testing.T) {
	home := t.TempDir()
	flags := []string{"--permission-mode", "dontAsk", "--add-dir", "/etc/agent/definitions", "/etc/x", "--tools", "Bash"}
	if got := addedDirs(flags); len(got) != 2 || got[0] != "/etc/agent/definitions" || got[1] != "/etc/x" {
		t.Fatalf("added: %v", got)
	}
	if err := answerFirstStart(home, "/session/work", addedDirs(flags), permissionMode(flags)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/session/work", "/etc/agent/definitions", "/etc/x"} {
		if !d.Projects[dir].Trusted {
			t.Errorf("%s is not trusted: %s", dir, b)
		}
	}
}

// R6, ADR 0117: the warning of the session's own mode is answered, and only
// that mode's: auto's first-use warning for a job in auto, bypass's for one
// in bypass.
func TestR6TheFirstStartAnswersItsModesWarning(t *testing.T) {
	for _, mode := range []string{"auto", "bypassPermissions", "dontAsk"} {
		home := t.TempDir()
		flags := []string{"--permission-mode", mode}
		if err := answerFirstStart(home, "/session/work", addedDirs(flags), permissionMode(flags)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(home, ".claude.json"))
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Auto   bool `json:"hasSeenAutoModeEntryWarning"`
			Reads  bool `json:"hasSeenAutoModeOutsideReadPrompt"`
			Bypass bool `json:"bypassPermissionsModeAccepted"`
		}
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		if d.Auto != (mode == "auto") || d.Reads != (mode == "auto") || d.Bypass != (mode == "bypassPermissions") {
			t.Errorf("%s: %s", mode, b)
		}
	}
}

// R6: a forgotten session woken for a person (nothing of its conversation
// kept) runs no turn of its own, not its task's brief: he is let in, on a
// conversation that starts again.
func TestR6_AForgottenSessionWokenForAPersonRunsNoBrief(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, time.Second)
	s, _, h := termSupervisor(t, runner.Attach)
	os.RemoveAll(filepath.Join(s.Dir, "projects"))
	done := run(t, s)
	askUntilOpen(t, s)
	h.set(1, true)
	time.Sleep(100 * time.Millisecond)
	h.set(0, false)
	wait(t, done, 5*time.Second)
	if len(h.all()) != 0 {
		t.Errorf("turns ran for it: %+v", h.all())
	}
	h.tm.Lock()
	defer h.tm.Unlock()
	if len(h.opened) != 1 || h.opened[0].Resume {
		t.Errorf("opened %+v; want one, not resumed", h.opened)
	}
}

// failingTerm is a harness that cannot be opened at a terminal.
type failingTerm struct{ *termHarness }

func (failingTerm) Open(context.Context, Turn) (int, error) {
	return 0, errors.New("this pod has no tmux")
}

// R6: a harness that cannot be opened says why to the person who asked,
// and the pod is not ended under him first.
func TestR6_AHarnessThatCannotBeOpenedSaysWhy(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 300*time.Millisecond)
	s, _, h := termSupervisor(t, runner.Attach)
	s.Harness = failingTerm{h}
	s.Grace = 500 * time.Millisecond
	done := run(t, s)
	var last Response
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		resp, err := Ask(s.Socket, Request{Op: "attach", Session: sid})
		if err != nil && resp.Error == "" {
			continue
		}
		if last = resp; resp.Error != "" {
			break
		}
	}
	if !strings.Contains(last.Error, "could not be opened: this pod has no tmux") {
		t.Errorf("told %+v", last)
	}
	wait(t, done, 5*time.Second)
}

// ADR 0117: a turn's result names the tools its permission mode refused,
// and a refusal alone does not fail the turn.
func TestTheTurnSaysWhatItsModeRefused(t *testing.T) {
	stream := filepath.Join(t.TempDir(), "turn.jsonl")
	lines := `{"type":"system","subtype":"init","permissionMode":"auto"}
{"type":"result","subtype":"success","is_error":false,"result":"Wrote the file; the other was refused.","permission_denials":[{"tool_name":"Bash","tool_use_id":"t1","tool_input":{"command":"x"}},{"tool_name":"Write","tool_use_id":"t2","tool_input":{}}]}
`
	if err := os.WriteFile(stream, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	res := lastResult(stream)
	if res.Failed || res.Result == "" || strings.Join(res.Denials, ",") != "Bash,Write" {
		t.Errorf("the turn's result: %+v", res)
	}
}

// R6 (ADR 0118): what a pod's set-up could not install is reported with
// the pod's start, for the session's record, and told to a person when he
// is let in.
func TestR6_WhatSetUpCouldNotInstallIsToldAtAttach(t *testing.T) {
	quickAttach(t, 200*time.Millisecond, 5*time.Second)
	s, d, h := termSupervisor(t, runner.Attach)
	h.missing = []string{"marketplace example/plugins", "tracker@example"}
	done := run(t, s)
	var got Response
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		resp, err := Ask(s.Socket, Request{Op: "attach", Session: sid})
		if err == nil && resp.Attach != nil && resp.Attach.Ready {
			got = resp
			break
		}
	}
	if got.Attach == nil || !slices.Equal(got.Attach.Missing, h.missing) {
		t.Fatalf("the person is told %+v", got.Attach)
	}
	h.set(1, true)
	time.Sleep(50 * time.Millisecond)
	h.set(1, false)
	wait(t, done, 5*time.Second)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.reports) == 0 || d.reports[0].Kind != runner.KindPod || !slices.Equal(d.reports[0].Missing, h.missing) {
		t.Errorf("the pod's start reports %+v", d.reports)
	}
}

func TestR6NewHarnessInSamePodRefreshesTier(t *testing.T) {
	quickAttach(t, 100*time.Millisecond, 5*time.Second)
	s, d, h := termSupervisor(t, runner.Woken)
	set := func(model, effort string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		p := &d.reply.Profile
		p.TierAsked, p.HarnessName, p.Model, p.Effort = "work", "claude", model, effort
	}
	set("first", "low")
	d.send(message.Message{ID: "m1", From: "owner", Body: "one"})
	done := run(t, s)
	until(t, "first turn", 2*time.Second, func() bool { return len(h.all()) == 1 })
	set("second", "high")
	askUntilOpen(t, s)
	h.set(1, true)
	h.tm.Lock()
	o := h.opened[0]
	h.tm.Unlock()
	if !o.Resume || o.Model != "second" || o.Effort != "high" {
		t.Fatal(o)
	}
	set("third", "medium")
	d.send(message.Message{ID: "m2", From: "owner", Body: "two"})
	h.set(0, false)
	wait(t, done, 5*time.Second)
	got := h.all()
	if len(got) != 2 || got[0].Model != "first" || got[1].Model != "third" || got[1].Effort != "medium" || !got[1].Resume || got[1].Session != o.Session {
		t.Fatal(got)
	}
}

type offlineLaunch struct{ *fakeD }

func (d offlineLaunch) Report(context.Context, runner.Report) (runner.PodReply, error) {
	return runner.PodReply{}, errors.New("dispatcher offline")
}

func TestR6LaunchKeepsLastGoodReply(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Woken)
	s.reply.Profile = runner.Profile{Model: "at-pod", TierAsked: "work", HarnessName: "claude"}
	d.reply.Profile = runner.Profile{Model: "new", Effort: "high", TierAsked: "work", HarnessName: "claude"}
	good := s.launch(t.Context())
	if good.Model != "new" {
		t.Fatal(good)
	}
	d.reply.Profile.HarnessName = "codex"
	if p := s.launch(t.Context()); p.Model != good.Model || p.HarnessName != "claude" {
		t.Fatal(p)
	}
	s.D = offlineLaunch{d}
	if p := s.launch(t.Context()); p.Model != good.Model || p.Effort != "high" {
		t.Fatal(p)
	}
}

func TestR6PreHarnessLaunchAcceptsOnlyClaude(t *testing.T) {
	s, d, _ := newSupervisor(t, runner.Woken)
	s.reply.Profile = runner.Profile{Model: "old", TierAsked: "work"}
	d.reply.Profile = runner.Profile{Model: "other", TierAsked: "work", HarnessName: "codex"}
	if p := s.launch(t.Context()); p.Model != "old" {
		t.Fatal(p)
	}
	d.reply.Profile = runner.Profile{Model: "next", TierAsked: "work", HarnessName: "claude"}
	if p := s.launch(t.Context()); p.Model != "next" {
		t.Fatal(p)
	}
}
