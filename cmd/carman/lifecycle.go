package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"carman/internal/dispatch/api"
)

// A session of a task (ADR 0099) lives on its own volume and is in a pod
// only while it works. Going to one asks the dispatcher to wake it for
// the owner where it has no pod (restored from the store first, if it is
// there), waits for the pod, and goes to it there: the pod's supervisor
// opens the session at this terminal (ADR 0104).

// lifecycle says the session is one of a task's.
func (s session) lifecycle() bool { return s.Lifecycle != nil }

// How often the dispatcher is asked again while a session's pod comes, how
// long that is waited for, and how often the wait is said again.
var (
	wakeEvery  = 2 * time.Second
	wakeWithin = 20 * time.Minute
	wakeSay    = 15 * time.Second
)

// askAttach asks the dispatcher to attach the owner to a session: as the
// owner where his token is at hand (the opening is then his), else as this
// machine.
type askAttach func(ctx context.Context, session string) (api.Attached, error)

func attachAsker(c config) (askAttach, error) {
	// It says its keys where it can (keys.go): only then is what he
	// types there recorded as his.
	return attachAskerWith(c, canSayKeys())
}

func attachAskerWith(c config, keys bool) (askAttach, error) {
	cl, err := ownerOrMachine(c)
	if err != nil {
		return nil, err
	}
	from := whereFrom(c)
	return func(ctx context.Context, id string) (api.Attached, error) {
		var out api.Attached
		err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/attach", nil, api.AttachRequest{Session: id, From: from, Keys: keys}, &out)
		return out, err
	}, nil
}

// unkeyed tells the dispatcher that this terminal, whose attach said it
// says its keys, cannot after all: it asks to go there again without
// them (ADR new-root-giver), so that what he types there is recorded as
// typed at a terminal that does not say its keys, not as a prompt no key
// of his submitted. It says so where it cannot.
func unkeyed(c config, s session, out io.Writer) {
	ask, err := attachAskerWith(c, false)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), unkeyedWithin)
		defer cancel()
		_, err = ask(ctx, s.ID)
	}
	if err != nil {
		fmt.Fprintf(out, "carman go: the dispatcher could not be told your keys are not said (%v): each prompt you type there is recorded as one no key of yours confirmed\n", err)
	}
}

// unkeyedWithin is how long telling the dispatcher a terminal does not
// say its keys may take, before kubectl starts.
var unkeyedWithin = 5 * time.Second

// goInto wakes a session of a task for the owner, if it has no pod, and
// gives it with the pod it is in once that pod is there. It says what the
// session waits for while it waits, and goes on to the session that took
// its task over when it handed it over.
func goInto(ctx context.Context, ask askAttach, s session, find func(id string) (session, bool), out io.Writer) (session, error) {
	var said string
	var saidAt time.Time
	for end := time.Now().Add(wakeWithin); ; {
		st, err := ask(ctx, s.ID)
		if err != nil {
			return s, fmt.Errorf("going into %s: %w", s.By(), err)
		}
		if st.PassedTo != "" && st.PassedTo != s.ID {
			fmt.Fprintf(out, "carman go: %s handed its task over; going to the session that has it, %s\n", s.By(), short(st.PassedTo))
			next, ok := find(st.PassedTo)
			if !ok {
				next = session{ID: st.PassedTo, Agent: s.Agent, Lifecycle: s.Lifecycle}
			}
			s = next
			continue
		}
		if st.Ready {
			if st.FollowUp {
				fmt.Fprintf(out, "carman go: its task %s is %s: this is a follow-up by you (it stays %s), within %d weighted tokens\n",
					st.Task, st.TaskState, st.TaskState, st.Budget)
			}
			if st.OpeningError != "" {
				fmt.Fprintf(out, "carman go: the dispatcher did not record you as opening it (%s): what you say there is not recorded as yours\n", st.OpeningError)
			}
			s.Pod, s.Running = st.Pod, true
			return s, nil
		}
		now := time.Now()
		if st.Doing != said || now.Sub(saidAt) >= wakeSay {
			fmt.Fprintln(out, "carman go: "+waitWords(s, st, now))
			said, saidAt = st.Doing, now
		}
		if now.After(end) {
			return s, fmt.Errorf("%s did not come within %s: %s", s.By(), wakeWithin, st.Doing)
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-time.After(wakeEvery):
		}
	}
}

// waitWords says what a session woken for the owner waits for, and how
// long it has.
func waitWords(s session, st api.Attached, now time.Time) string {
	what := s.By()
	if st.Tier != "" {
		what += " (" + or(tierWords[st.Tier], st.Tier) + ")"
	}
	line := what + ": waiting for " + or(st.Doing, "its pod")
	if st.Bytes > 0 {
		line += fmt.Sprintf(", a copy of %s", bytesWords(st.Bytes))
	}
	if !st.Since.IsZero() {
		line += fmt.Sprintf(" (%s so far)", now.Sub(st.Since).Round(time.Second))
	}
	return line
}

func bytesWords(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", b)
}

// intoLifecycle readies a session of a task for attach: woken, and in its
// pod. Any other session is given as it is.
func intoLifecycle(ctx context.Context, c config, s session) (session, error) {
	if !s.lifecycle() {
		return s, nil
	}
	ask, err := attachAsker(c)
	if err != nil {
		return s, err
	}
	find := func(id string) (session, bool) {
		all, err := fetch(ctx, c)
		if err != nil {
			return session{}, false
		}
		for _, x := range all {
			if x.ID == id {
				return x, true
			}
		}
		return session{}, false
	}
	return goInto(ctx, ask, s, find, os.Stderr)
}

var errNoPod = errors.New("the session has no pod to go to")
