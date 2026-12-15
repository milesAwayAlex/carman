package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/supervisor"
)

// attachRefused is dispatcher attach's status when the session cannot be
// opened in this pod: what agent-view says when there is nothing to show,
// so that carman go --keep goes again (the session is woken anew).
const attachRefused = 3

// attachCmd is dispatcher attach in a lifecycle session's pod (ADR
// 0104): it asks the pod's supervisor to open
// the session at this terminal and waits until it is open, saying what it
// waits for. agent-view runs it before it shows the session's window.
func attachCmd(args []string) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("usage: dispatcher attach SESSION   (in a lifecycle session's pod: open it at this terminal)")
	}
	sock := or(os.Getenv("SESSION_SUPERVISOR"), "/tmp/session-supervisor.sock")
	if _, err := os.Stat(sock); err != nil {
		return errors.New("dispatcher attach: this is not a lifecycle session's pod (no supervisor here)")
	}
	code := attachWait(sock, args[0], os.Stderr, time.Second, time.Hour)
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// attachWait asks again every so often until the session is open, at most
// within; it gives 0 when it is, attachRefused when the supervisor will not
// open it, 1 when it does not answer.
func attachWait(sock, session string, out io.Writer, every, within time.Duration) int {
	said := ""
	quiet := 0
	for end := time.Now().Add(within); ; {
		resp, err := supervisor.Ask(sock, supervisor.Request{Op: "attach", Session: session})
		switch {
		case err != nil && resp.Error != "":
			fmt.Fprintf(out, "dispatcher attach: %s\n", resp.Error)
			return attachRefused
		case err != nil:
			// The supervisor between two answers: a few tries.
			if quiet++; quiet > 10 {
				fmt.Fprintf(out, "dispatcher attach: the session's supervisor does not answer: %v\n", err)
				return 1
			}
		case resp.Attach != nil && resp.Attach.Ready:
			if len(resp.Attach.Missing) > 0 {
				fmt.Fprintf(out, "dispatcher attach: this pod's set-up could not put in place %s; the session goes on without it (the pod's log says why)\n", strings.Join(resp.Attach.Missing, ", "))
			}
			if resp.Attach.Note != "" {
				fmt.Fprintf(out, "dispatcher attach: what the session's next turn would be told:\n%s\n", resp.Attach.Note)
			}
			return 0
		case resp.Attach != nil && resp.Attach.Waiting != said:
			said = resp.Attach.Waiting
			fmt.Fprintf(out, "dispatcher attach: %s\n", said)
		}
		if time.Now().After(end) {
			fmt.Fprintf(out, "dispatcher attach: not open after %s: %s\n", within, said)
			return attachRefused
		}
		time.Sleep(every)
	}
}
