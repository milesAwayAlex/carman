package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"carman/internal/dispatch/api"
)

// A terminal that goes into a session of a task says, with the token that
// asked to go there, each key at it that submits a prompt (ADR
// new-root-giver): a prompt the session's harness takes at about that
// time is then known to be typed here, which a process in the pod, not
// holding that token, cannot say. kubectl runs at a terminal of its own
// (a pseudo-terminal) that this program passes the keys on to, reading
// them as they go.

// submits reads what is typed for the keys that submit a prompt: a
// carriage return (Enter), but not inside a bracketed paste, nor right
// after an escape (Meta or Option with Enter, a new line in the prompt).
// An escape that ends what was read at once is the Escape key alone.
type submits struct {
	esc, inCSI, paste bool
	csi               []byte
}

// scan says how many keys that submit a prompt b holds.
func (k *submits) scan(b []byte) (n int) {
	for _, c := range b {
		switch {
		case k.inCSI:
			k.csi = append(k.csi, c)
			if (c >= 0x40 && c <= 0x7e) || len(k.csi) > 32 {
				switch string(k.csi) {
				case "200~":
					k.paste = true
				case "201~":
					k.paste = false
				}
				k.inCSI, k.csi = false, k.csi[:0]
			}
		case k.esc:
			k.esc = c == 0x1b
			k.inCSI = c == '['
		case c == 0x1b:
			k.esc = true
		case c == '\r' && !k.paste:
			n++
		}
	}
	k.esc = false
	return n
}

// keySayer says the keys to the dispatcher, one call each, beside what is
// typed: a key is never held up for it. What it could not say is told
// when the attach ends.
type keySayer struct {
	say    func(ctx context.Context) error
	ch     chan struct{}
	done   chan struct{}
	mu     sync.Mutex
	failed int
	why    string
}

// keyQueue is how many keys may wait to be said; more are not said.
const keyQueue = 32

func sayingKeys(say func(ctx context.Context) error) *keySayer {
	k := &keySayer{say: say, ch: make(chan struct{}, keyQueue), done: make(chan struct{})}
	go func() {
		defer close(k.done)
		for range k.ch {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := k.say(ctx)
			cancel()
			if err != nil {
				k.mu.Lock()
				k.failed++
				k.why = err.Error()
				k.mu.Unlock()
			}
		}
	}()
	return k
}

func (k *keySayer) pressed() {
	select {
	case k.ch <- struct{}{}:
	default:
		k.mu.Lock()
		k.failed++
		k.why = "too many at once"
		k.mu.Unlock()
	}
}

// end says what is left to say, for a short while, and what could not be
// said: "" when every key was.
func (k *keySayer) end() string {
	close(k.ch)
	select {
	case <-k.done:
	case <-time.After(3 * time.Second):
		return "the dispatcher was still being told of your keys as you left"
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.failed == 0 {
		return ""
	}
	return fmt.Sprintf("%d of your keys that submit a prompt could not be said to the dispatcher (%s): what you typed then is not recorded as yours", k.failed, k.why)
}

// keysTo is how a session's terminal says its keys: with the token that
// asks to go there (the owner's, else this machine's).
func keysTo(c config, session, pod string) (func(ctx context.Context) error, error) {
	cl, err := ownerOrMachine(c)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		return cl.Do(ctx, http.MethodPost, "/v1/lifecycle/key", nil, api.KeyRequest{Session: session, Pod: pod}, nil)
	}, nil
}

// keysOf says the keys of this terminal at a session of a task, which
// the attach said it would (canSayKeys); nil for any other.
func keysOf(c config, s session) *keySayer {
	if !s.lifecycle() || s.Pod == "" || !canSayKeys() {
		return nil
	}
	say, err := keysTo(c, s.ID, s.Pod)
	if err != nil {
		return nil
	}
	return sayingKeys(say)
}

// canSayKeys says this terminal can say its keys: it is one, and kubectl
// can be given a terminal of its own here.
var canSayKeys = func() bool {
	if !isTerminal(os.Stdin) {
		return false
	}
	m, t, err := openPTY()
	if err != nil {
		return false
	}
	m.Close()
	t.Close()
	return true
}

// keyed is a command run at a terminal of its own whose keys are those of
// in, passed on as they come, each that submits a prompt said; what it
// shows goes to out.
type keyed struct {
	in, master *os.File
	saved      string
	stop       chan struct{}
	typed      sync.WaitGroup
	shown      chan struct{}
	winch      chan os.Signal
}

// startKeyed starts cmd so. Where it cannot, nothing is started.
func startKeyed(cmd *exec.Cmd, in *os.File, out io.Writer, pressed func()) (*keyed, error) {
	master, term, err := openPTY()
	if err != nil {
		return nil, err
	}
	saved, err := sttyOn(in, "-g")
	if err != nil {
		master.Close()
		term.Close()
		return nil, fmt.Errorf("the terminal's settings: %w", err)
	}
	copySize(in, master)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = term, term, term
	// Its own session, the terminal its own: kubectl sets it as it would
	// this one, and is told when its size changes.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	// Keys as they are typed, none of them taken here; a read gives up
	// ten times a second, so that it can be stopped.
	if _, err := sttyOn(in, "raw", "-echo", "min", "0", "time", "1"); err != nil {
		master.Close()
		term.Close()
		return nil, fmt.Errorf("the terminal's settings: %w", err)
	}
	if err := cmd.Start(); err != nil {
		sttyOn(in, saved)
		master.Close()
		term.Close()
		return nil, err
	}
	term.Close()
	k := &keyed{in: in, master: master, saved: saved, stop: make(chan struct{}), shown: make(chan struct{}), winch: make(chan os.Signal, 1)}
	go func() {
		defer close(k.shown)
		io.Copy(out, master)
	}()
	k.typed.Add(1)
	go func() {
		defer k.typed.Done()
		var sc submits
		buf := make([]byte, 4096)
		fd := int(in.Fd())
		for {
			select {
			case <-k.stop:
				return
			default:
			}
			began := time.Now()
			n, err := syscall.Read(fd, buf)
			if n > 0 {
				for i := sc.scan(buf[:n]); i > 0; i-- {
					pressed()
				}
				if _, err := master.Write(buf[:n]); err != nil {
					return
				}
			}
			switch {
			case err != nil && !errors.Is(err, syscall.EINTR) && !errors.Is(err, syscall.EAGAIN):
				return
			case n <= 0 && time.Since(began) < 10*time.Millisecond:
				// A terminal that has gone gives nothing at once.
				time.Sleep(100 * time.Millisecond)
			}
		}
	}()
	signal.Notify(k.winch, syscall.SIGWINCH)
	go func() {
		for range k.winch {
			copySize(in, master)
		}
	}()
	return k, nil
}

// end stops passing keys on, waits a little for what the command showed
// last, and puts the terminal back as it was. The command has ended.
func (k *keyed) end() {
	close(k.stop)
	signal.Stop(k.winch)
	close(k.winch)
	k.typed.Wait()
	select {
	case <-k.shown:
	case <-time.After(time.Second):
	}
	k.master.Close()
	sttyOn(k.in, k.saved)
}

// sttyOn runs stty on the terminal f.
func sttyOn(f *os.File, args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = f
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
