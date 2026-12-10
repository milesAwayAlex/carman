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
	"carman/internal/dispatch/message"
)

// A terminal that goes into a session of a task says, with the token that
// asked to go there, each key at it that submits a prompt (ADR
// new-root-giver): a prompt the session's harness takes at about that
// time is then known to be typed here, which a process in the pod, not
// holding that token, cannot say. kubectl runs at a terminal of its own
// (a pseudo-terminal) that this program passes the keys on to, reading
// them as they go.

// submits reads what is typed for the keys that submit a prompt he
// typed: a carriage return (Enter), but not inside a bracketed paste,
// nor right after an escape (Meta or Option with Enter, a new line in the
// prompt), nor right after a backslash (the harness's new line), nor
// inside a string the terminal sends of itself (an answer to what was
// asked of it: OSC, DCS, APC, PM or SOS, up to its ST or BEL); and only
// where printable input (typed or pasted) came since the Enter before,
// on a line that does not begin, after any spaces, with `/`, `!` or `#`
// (a command, a shell line, a note: no prompt). So an Enter in a dialog,
// a menu or a picker chosen by arrows, at an empty prompt, or on a prompt
// recalled from history unchanged, is not one; nor is the first Enter
// after Ctrl-R (history search: that Enter puts the prompt found at the
// prompt, and submits nothing) (ADR new-root-giver). An escape that
// ends what was read at once is the Escape key alone.
type submits struct {
	esc, inCSI, paste bool
	csi               []byte
	// inStr: inside a terminal's string, strEsc just after an escape in
	// it, strLen how long it has been (one that does not end is let go).
	inStr, strEsc bool
	strLen        int
	// line is how many characters were typed since the Enter before,
	// less those rubbed out; first the first of them but spaces, last
	// the latest.
	line        int
	first, last byte
	// search: Ctrl-R came since the Enter before.
	search bool
}

// maxStr is how long a terminal's string may be before what follows is
// read as typed again.
const maxStr = 4096

// scan says how many keys that submit a prompt b holds.
func (k *submits) scan(b []byte) (n int) {
	for _, c := range b {
		switch {
		case k.inStr:
			k.strLen++
			if c == 0x07 || (k.strEsc && c == '\\') || k.strLen > maxStr {
				k.inStr, k.strEsc = false, false
				continue
			}
			k.strEsc = c == 0x1b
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
			if c == ']' || c == 'P' || c == '_' || c == '^' || c == 'X' {
				k.inStr, k.strEsc, k.strLen = true, false, 0
			}
		case c == 0x1b:
			k.esc = true
		case c == '\r' && !k.paste:
			if k.last == '\\' {
				// A new line in the prompt, the backslash rubbed out.
				k.rubOut()
				continue
			}
			if !k.search && k.first != 0 && k.first != '/' && k.first != '!' && k.first != '#' {
				n++
			}
			k.line, k.first, k.last, k.search = 0, 0, 0, false
		case c == 0x12:
			// Ctrl-R: a history search, which its Enter ends.
			k.search = true
		case c == 0x7f || c == 0x08:
			k.rubOut()
		case c == 0x15 || c == 0x03:
			// Ctrl-U or Ctrl-C: the line is cleared.
			k.line, k.first, k.last = 0, 0, 0
		case c >= 0x20 && (c < 0x80 || c >= 0xc0):
			// A character (a UTF-8 one counted once, at its first byte).
			if k.first == 0 && c != ' ' {
				k.first = c
			}
			k.line++
			k.last = c
		}
	}
	// An escape, or the start of a terminal's string, that ends what was
	// read is typed (Escape; Meta or Option with a key): a terminal's
	// answer comes whole.
	k.esc, k.inStr = false, false
	return n
}

// rubOut is a character rubbed out of the line.
func (k *submits) rubOut() {
	if k.line > 0 {
		k.line--
	}
	k.last = 0
	if k.line == 0 {
		k.first = 0
	}
}

// keySayer says the keys to the dispatcher, one call each, beside what is
// typed: a key is never held up for it. Each is said with how long ago it
// was pressed (this machine's monotonic clock), and one that could not be
// said within keyFor of its pressing is not said at all: the dispatcher
// would refuse it. What it could not say is told when the attach ends;
// what is still to say then is dropped, as it is of no use once he has
// left.
type keySayer struct {
	say    func(ctx context.Context, age time.Duration) error
	ch     chan time.Time
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	failed int
	why    string
}

// keyQueue is how many keys may wait to be said; more are not said.
const keyQueue = 32

// keyFor is how long after its pressing a key is still said: no longer
// than the dispatcher takes it (ADR new-root-giver).
const keyFor = message.KeyFor

func sayingKeys(say func(ctx context.Context, age time.Duration) error) *keySayer {
	ctx, cancel := context.WithCancel(context.Background())
	k := &keySayer{say: say, ch: make(chan time.Time, keyQueue), done: make(chan struct{}), ctx: ctx, cancel: cancel}
	go func() {
		defer close(k.done)
		for at := range k.ch {
			if ctx.Err() != nil {
				continue
			}
			age := time.Since(at)
			if age > keyFor {
				k.fail("said too late, behind others the dispatcher was slow to take")
				continue
			}
			c, stop := context.WithTimeout(ctx, keyFor-age)
			err := k.say(c, age)
			stop()
			if err != nil && ctx.Err() == nil {
				k.fail(err.Error())
			}
		}
	}()
	return k
}

func (k *keySayer) fail(why string) {
	k.mu.Lock()
	k.failed++
	k.why = why
	k.mu.Unlock()
}

func (k *keySayer) pressed() {
	select {
	case k.ch <- time.Now():
	default:
		k.fail("too many at once")
	}
}

// end drops what is left to say, and says what could not be said: ""
// when every key was. It does not wait on the dispatcher.
func (k *keySayer) end() string {
	k.cancel()
	close(k.ch)
	<-k.done
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.failed == 0 {
		return ""
	}
	return fmt.Sprintf("%d of your keys that submit a prompt could not be said to the dispatcher (%s): what you typed then is not recorded as yours", k.failed, k.why)
}

// keysTo is how a session's terminal says its keys: with the token that
// asks to go there (the owner's, else this machine's).
func keysTo(c config, session, pod string) (func(ctx context.Context, age time.Duration) error, error) {
	cl, err := ownerOrMachine(c)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, age time.Duration) error {
		return cl.Do(ctx, http.MethodPost, "/v1/lifecycle/key", nil, api.KeyRequest{Session: session, Pod: pod, AgeMS: age.Milliseconds()}, nil)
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
