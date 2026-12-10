package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestR9TheKeysThatSubmitAPrompt (ADR new-root-giver): Enter submits; a
// return inside a bracketed paste, Meta or Option with Enter (a new line
// in the prompt) and the keys around it do not; a paste may come in
// several reads.
func TestR9TheKeysThatSubmitAPrompt(t *testing.T) {
	for _, c := range []struct {
		reads []string
		want  int
	}{
		{[]string{"\r"}, 1},
		{[]string{"look at PR 5\r"}, 1},
		{[]string{"a\rb\r"}, 2},
		{[]string{"\x1b[A\r"}, 1},
		{[]string{"\x1b\r"}, 0},
		{[]string{"\x1b", "\r"}, 1},
		{[]string{"\x1b[200~one\rtwo\r\x1b[201~"}, 0},
		{[]string{"\x1b[200~one\r", "two\r", "\x1b[201~", "\r"}, 1},
		{[]string{"\n"}, 0},
		{[]string{"\x1b[13;2u"}, 0},
	} {
		var k submits
		n := 0
		for _, r := range c.reads {
			n += k.scan([]byte(r))
		}
		if n != c.want {
			t.Errorf("%q: %d keys that submit, want %d", c.reads, n, c.want)
		}
	}
}

// TestR9KeysAreSaidBesideWhatIsTyped: each key is said once, beside what
// is typed; what could not be said is told at the end.
func TestR9KeysAreSaidBesideWhatIsTyped(t *testing.T) {
	var said atomic.Int32
	k := sayingKeys(func(context.Context) error { said.Add(1); return nil })
	k.pressed()
	k.pressed()
	if words := k.end(); words != "" || said.Load() != 2 {
		t.Errorf("said %d: %q", said.Load(), words)
	}
	k = sayingKeys(func(context.Context) error { return errors.New("403 not yours") })
	k.pressed()
	if words := k.end(); !strings.Contains(words, "1 of your keys") || !strings.Contains(words, "403 not yours") || !strings.Contains(words, "not recorded as yours") {
		t.Errorf("a key not said: %q", words)
	}
}

// syncBuffer is a buffer written by one goroutine and read by another.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestR9KubectlRunsAtATerminalOfItsOwn: what is run has a terminal of its
// own; what is typed at this one reaches it, each key that submits a
// prompt is said, what it shows is shown, and this terminal is put back as
// it was.
func TestR9KubectlRunsAtATerminalOfItsOwn(t *testing.T) {
	his, in, err := openPTY()
	if err != nil {
		t.Skip("no pseudo-terminal here:", err)
	}
	defer his.Close()
	defer in.Close()
	before, err := sttyOn(in, "-g")
	if err != nil {
		t.Skip("no stty here:", err)
	}
	var out syncBuffer
	var pressed atomic.Int32
	cmd := exec.Command("sh", "-c", `test -t 0 && read x && echo "got:$x"`)
	k, err := startKeyed(cmd, in, &out, func() { pressed.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	if now, _ := sttyOn(in, "-g"); now == before {
		t.Errorf("this terminal was not made raw while it runs")
	}
	// What the terminal emulator sends as he types.
	go func() {
		time.Sleep(200 * time.Millisecond)
		his.Write([]byte("hello\r"))
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("what ran: %v (it showed %q)", err, out.String())
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("what ran did not end; it showed %q", out.String())
	}
	k.end()
	if !strings.Contains(out.String(), "got:hello") {
		t.Errorf("what it showed: %q", out.String())
	}
	if n := pressed.Load(); n != 1 {
		t.Errorf("%d keys that submit said, want 1", n)
	}
	if after, _ := sttyOn(in, "-g"); after != before {
		t.Errorf("this terminal was not put back: %q, was %q", after, before)
	}
}
