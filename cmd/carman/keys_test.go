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

// TestR9TheKeysThatSubmitAPrompt (ADR 0127): Enter submits a
// line typed or pasted since the Enter before; a return inside a
// bracketed paste, Meta or Option with Enter, or a backslash and Enter (a
// new line in the prompt), and the keys around it do not; a paste may
// come in several reads. An Enter with nothing typed before it (a
// dialog's, a menu's, an empty prompt's, a prompt recalled from history)
// and one on a line that begins, after any spaces, with /, ! or # (a
// command, a shell line, a note) is not one; nor is the Enter that ends a
// history search (Ctrl-R).
func TestR9TheKeysThatSubmitAPrompt(t *testing.T) {
	for _, c := range []struct {
		reads []string
		want  int
	}{
		{[]string{"look at PR 5\r"}, 1},
		{[]string{"a\rb\r"}, 2},
		{[]string{"l", "o", "o", "k", "\r"}, 1},
		{[]string{"\x1b\r"}, 0},
		{[]string{"a\x1b\r", "b\r"}, 1},
		{[]string{"a\x1b", "\r"}, 1},
		{[]string{"\x1b[200~one\rtwo\r\x1b[201~"}, 0},
		{[]string{"\x1b[200~one\r", "two\r", "\x1b[201~", "\r"}, 1},
		{[]string{"x\n"}, 0},
		{[]string{"x\x1b[13;2u"}, 0},
		{[]string{"one\\\rtwo\r"}, 1},
		{[]string{"héllo\r"}, 1},
		// A terminal's answers: a CR in their strings is not typed.
		{[]string{"x\x1bP>|term(1.0)\r\x1b\\\r"}, 1},
		{[]string{"\x1b]11;rgb:0000/0000/0000\r\x07"}, 0},
		{[]string{"\x1b_G;ok\r\x1b\\"}, 0},
		// Meta or Option with P, then Enter: nothing typed on the line.
		{[]string{"\x1bP", "\r"}, 0},
		// Nothing typed: a dialog's, a menu's or an empty prompt's Enter.
		{[]string{"\r"}, 0},
		{[]string{"\x1b[B\r", "\x1b[A\x1b[A\r"}, 0},
		{[]string{"hello\r", "\r"}, 1},
		// A prompt recalled from history, unchanged.
		{[]string{"\x1b[A\r"}, 0},
		// Rubbed out, cleared.
		{[]string{"ab\x7f\x7f\r"}, 0},
		{[]string{"abc\x15\r"}, 0},
		{[]string{"abc\x03\r"}, 0},
		{[]string{"x\x7f/model\r"}, 0},
		// A command, a shell line, a note.
		{[]string{"/model\r", "!ls\r", "#remember this\r"}, 0},
		{[]string{"/clear\r", "now this\r"}, 1},
		{[]string{"\x1b[200~/not typed\x1b[201~\r"}, 0},
		{[]string{"\x1b[200~pasted\x1b[201~\r"}, 1},
		// A command after spaces; spaces alone.
		{[]string{" /clear\r", "  !ls\r", "   \r"}, 0},
		{[]string{" look\r"}, 1},
		// Ctrl-R: its Enter puts the prompt found at the prompt; the
		// Enter that then submits it unchanged has nothing typed.
		{[]string{"\x12hel\r", "\r"}, 0},
		{[]string{"\x12hel", "\r", " more\r"}, 1},
		{[]string{"\x12hel\x1b", "new\r", "next\r"}, 1},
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
	// The call has begun, not ended: its error is counted once it returns,
	// and a key still being said when the attach ends is dropped, so end
	// only after the failure is counted.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		k.mu.Lock()
		failed := k.failed
		k.mu.Unlock()
		if failed == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the key said with an error was never counted as failed")
		}
	}
	if words := k.end(); !strings.Contains(words, "1 of your keys") || !strings.Contains(words, "403 not yours") || !strings.Contains(words, "not recorded as yours") {
		t.Errorf("a key not said: %q", words)
	}
}

// TestR9KeysAreSaidWithTheirAge (ADR 0127): each key is said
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

// TestR9AKeyedTerminalThatCannotStartSaysSo (ADR 0127): where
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
