package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The live screen of carman top. No library: the terminal is put in raw
// mode by stty, which every machine this runs on has, and drawn with the
// few escape sequences every terminal and tmux knows.

// stty runs stty on this terminal and gives what it printed.
func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// size is the terminal's rows and columns; 40 by 100 when it does not say.
func size() (rows, cols int) {
	out, err := stty("size")
	f := strings.Fields(out)
	if err != nil || len(f) != 2 {
		return 40, 100
	}
	rows, _ = strconv.Atoi(f[0])
	cols, _ = strconv.Atoi(f[1])
	if rows < 5 || cols < 20 {
		return 40, 100
	}
	return rows, cols
}

// screenState is what the keys change: the pane shown, the cursor in the
// sessions' pane, and how far each pane is scrolled.
type screenState struct {
	Pane   int
	Cursor int
	Scroll [6]int
}

// key applies a key to the state. It says whether to quit, and whether the
// session under the cursor is to be gone to.
func (st *screenState) key(k string, d topData) (quit, enter bool) {
	switch k {
	case "q", "\x03":
		return true, false
	case "\t":
		st.Pane = (st.Pane + 1) % len(paneNames)
	case "\x1b[Z": // shift+tab
		st.Pane = (st.Pane + len(paneNames) - 1) % len(paneNames)
	case "1", "2", "3", "4", "5", "6":
		st.Pane = int(k[0] - '1')
	case "j", "\x1b[B":
		if st.Pane == 0 {
			st.Cursor++
		} else {
			st.Scroll[st.Pane]++
		}
	case "k", "\x1b[A":
		if st.Pane == 0 {
			st.Cursor--
		} else {
			st.Scroll[st.Pane]--
		}
	case "\r", "\n":
		return false, st.Pane == 0 && d.SessionsErr == nil && len(d.Sessions) > 0
	}
	st.Cursor = max(0, min(st.Cursor, len(d.Sessions)-1))
	return false, false
}

// draw is the screen as text: a line of what matters, the panes' names
// with the one shown marked, that pane's lines to the screen's height,
// and the keys.
func draw(d topData, st *screenState, rows, cols int, note string) []string {
	var tabs []string
	for i, n := range paneNames {
		t := fmt.Sprintf("%d %s", i+1, n)
		if i == st.Pane {
			t = "[" + t + "]"
		}
		tabs = append(tabs, t)
	}
	out := []string{cut("carman top | "+d.summary(), cols), cut(strings.Join(tabs, "  "), cols), ""}
	cursor := -1
	if st.Pane == 0 {
		cursor = st.Cursor
	}
	lines := d.pane(st.Pane, cols, cursor)
	room := max(1, rows-len(out)-2)
	// The sessions' pane follows its cursor (its first line is the total);
	// the others are scrolled by hand.
	scroll := &st.Scroll[st.Pane]
	if st.Pane == 0 {
		if st.Cursor+1 >= *scroll+room {
			*scroll = st.Cursor + 2 - room
		}
		if st.Cursor+1 < *scroll+1 {
			*scroll = st.Cursor
		}
	}
	*scroll = max(0, min(*scroll, len(lines)-room))
	end := min(len(lines), *scroll+room)
	out = append(out, lines[*scroll:end]...)
	for len(out) < rows-2 {
		out = append(out, "")
	}
	more := ""
	if end < len(lines) {
		more = fmt.Sprintf("  (%d more lines: j)", len(lines)-end)
	}
	keys := "q quit  tab/1-6 panes  j/k move"
	if st.Pane == 0 {
		keys += "  enter go to the session"
	}
	return append(out, cut(note+more, cols), cut(keys, cols))
}

// readKey waits a fifth of a second for a key (the terminal's own
// timeout, set by stty) and gives it; nothing when none came.
func readKey() string {
	buf := make([]byte, 16)
	n, err := syscall.Read(0, buf)
	if err != nil || n <= 0 {
		return ""
	}
	return string(buf[:n])
}

// screen runs the live screen until it is left.
func screen(ctx context.Context, c config, every time.Duration) int {
	saved, err := stty("-g")
	if err != nil {
		fmt.Fprintln(os.Stderr, "carman top: this needs a terminal; carman top --once prints one reading")
		return exitError
	}
	raw := func() {
		stty("raw", "-echo", "min", "0", "time", "2")
		fmt.Print("\x1b[?1049h\x1b[?25l") // the other screen, no cursor
	}
	cooked := func() {
		fmt.Print("\x1b[?25h\x1b[?1049l")
		stty(saved)
	}
	raw()
	defer cooked()
	// Told to end, or its terminal closed: the terminal is given back.
	left := make(chan os.Signal, 2)
	signal.Notify(left, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(left)

	readings := make(chan topData, 1)
	ask := make(chan struct{}, 1)
	go func() {
		for {
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			d := gather(rctx, c, time.Now(), runCommand)
			cancel()
			readings <- d
			select {
			case <-ask:
			case <-time.After(every):
			}
		}
	}()

	var d topData
	st := &screenState{}
	have, dirty, drawn := false, true, time.Time{}
	for {
		select {
		case <-left:
			return exitLeft
		case d = <-readings:
			have, dirty = true, true
		default:
		}
		if k := readKey(); k != "" {
			quit, enter := st.key(k, d)
			if quit {
				return exitLeft
			}
			if enter {
				// As carman go does, and back to the screen on leaving.
				cooked()
				signal.Stop(left)
				pause(stay(ctx, c, d.Sessions[st.Cursor], true))
				signal.Notify(left, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
				raw()
				select {
				case ask <- struct{}{}:
				default:
				}
			}
			dirty = true
		}
		// Drawn again each second too: the size may have changed, and the
		// ages count up.
		if !dirty && time.Since(drawn) < time.Second {
			continue
		}
		rows, cols := size()
		note := "reading..."
		if have {
			note = fmt.Sprintf("read %s ago, again every %s", span(time.Since(d.At)), span(every))
		}
		var b strings.Builder
		b.WriteString("\x1b[H")
		for _, l := range draw(d, st, rows, cols, note) {
			b.WriteString(l + "\x1b[K\r\n")
		}
		out := strings.TrimSuffix(b.String(), "\r\n")
		os.Stdout.WriteString(out + "\x1b[J")
		dirty, drawn = false, time.Now()
	}
}

// topCmd is `carman top [--once] [--every SECONDS]`.
func topCmd(args []string) int {
	once, every := false, 5*time.Second
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--once":
			once = true
		case a == "--every" && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				fmt.Fprintln(os.Stderr, "carman top: --every takes a number of seconds, 1 or more")
				return exitNoMatch
			}
			every = time.Duration(n) * time.Second
		default:
			fmt.Fprintf(os.Stderr, "carman top: %q is not understood: carman top [--once] [--every SECONDS]\n", a)
			return exitNoMatch
		}
	}
	c := configFrom(os.Getenv)
	ctx := context.Background()
	if once {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cols := 100
		if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n >= 40 {
			cols = n
		}
		fmt.Print(gather(rctx, c, time.Now(), runCommand).frame(cols))
		return exitLeft
	}
	return screen(ctx, c, every)
}
