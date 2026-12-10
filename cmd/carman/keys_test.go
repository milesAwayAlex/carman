package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
		// A terminal's answers: a CR in their strings is not typed.
		{[]string{"\x1bP>|term(1.0)\r\x1b\\\r"}, 1},
		{[]string{"\x1b]11;rgb:0000/0000/0000\r\x07"}, 0},
		{[]string{"\x1b_G;ok\r\x1b\\"}, 0},
		// Meta or Option with P, then Enter: typed.
		{[]string{"\x1bP", "\r"}, 1},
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
	all := make(chan struct{}, 2)
	k := sayingKeys(func(context.Context, time.Duration) error { said.Add(1); all <- struct{}{}; return nil })
	k.pressed()
	k.pressed()
	<-all
	<-all
	if words := k.end(); words != "" || said.Load() != 2 {
		t.Errorf("said %d: %q", said.Load(), words)
	}
	k = sayingKeys(func(context.Context, time.Duration) error { all <- struct{}{}; return errors.New("403 not yours") })
	k.pressed()
	<-all
	if words := k.end(); !strings.Contains(words, "1 of your keys") || !strings.Contains(words, "403 not yours") || !strings.Contains(words, "not recorded as yours") {
		t.Errorf("a key not said: %q", words)
	}
}

// TestR9KeysAreSaidWithTheirAge (ADR new-root-giver): each key is said
// with how long ago it was pressed; one behind a dispatcher slow to take
// the one before is said with its whole age, and one older than keyFor
// is not said at all. Leaving does not wait on the dispatcher.
func TestR9KeysAreSaidWithTheirAge(t *testing.T) {
	ages := make(chan time.Duration, 4)
	slow := make(chan struct{})
	first := true
	k := sayingKeys(func(ctx context.Context, age time.Duration) error {
		ages <- age
		if first {
			first = false
			select {
			case <-slow:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	k.pressed()
	time.Sleep(50 * time.Millisecond)
	k.pressed()
	time.Sleep(300 * time.Millisecond)
	close(slow)
	if a := <-ages; a > 50*time.Millisecond {
		t.Errorf("the first key's age: %s", a)
	}
	if a := <-ages; a < 250*time.Millisecond || a > keyFor {
		t.Errorf("the age of a key said behind a slow one: %s", a)
	}
	if words := k.end(); words != "" {
		t.Errorf("all said: %q", words)
	}

	// The dispatcher does not answer: the first key gives up at keyFor,
	// the one behind it is too old to say.
	k = sayingKeys(func(ctx context.Context, age time.Duration) error { <-ctx.Done(); return ctx.Err() })
	k.pressed()
	k.pressed()
	time.Sleep(keyFor + 300*time.Millisecond)
	if words := k.end(); !strings.Contains(words, "2 of your keys") || !strings.Contains(words, "too late") {
		t.Errorf("keys behind a dispatcher that does not answer: %q", words)
	}

	// He leaves as a key is being said: not waited for.
	k = sayingKeys(func(ctx context.Context, age time.Duration) error { <-ctx.Done(); return ctx.Err() })
	k.pressed()
	time.Sleep(20 * time.Millisecond)
	began := time.Now()
	if words := k.end(); words != "" || time.Since(began) > 100*time.Millisecond {
		t.Errorf("leaving waited %s: %q", time.Since(began), words)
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

// TestR9AKeyedTerminalThatCannotStartSaysSo (ADR new-root-giver): where
// the attach said this terminal says its keys and it cannot give kubectl
// a terminal of its own, the dispatcher is told (unkeyed) before kubectl
// runs, and kubectl runs at this terminal as before.
func TestR9AKeyedTerminalThatCannotStartSaysSo(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	was := os.Stdin
	os.Stdin = r // not a terminal: stty cannot set it
	defer func() { os.Stdin = was }()
	told := false
	ran := filepath.Join(t.TempDir(), "ran")
	keys := sayingKeys(func(context.Context, time.Duration) error { return nil })
	code, gone := run([]string{"sh", "-c", "touch " + ran}, "", make(chan os.Signal), keys, func() { told = true })
	if code != 0 || gone {
		t.Fatalf("run: %d %v", code, gone)
	}
	if !told {
		t.Errorf("the dispatcher was not told the keys are not said")
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("kubectl did not run at this terminal: %v", err)
	}
}
