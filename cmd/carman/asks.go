package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// A task's ask for more, answered in one short command (ADR
// new-carman-give): carman asks lists the open ones, carman give ASK
// shows one and gives what it asked, carman no ASK ['WHY'] says no to its
// session. ASK is the id of the message that carried it, which the
// notice names, or the task's id for its latest. As the owner
// (CARMAN_OWNER_TOKEN_FILE), as the inbox is read.

const asksUsage = "carman asks | carman give ASK [--yes] | carman no ASK ['WHY']   (ASK: the ask's message id, or its task's id)"

// asksCmd runs carman asks, give and no. in is read for the answer to
// give's question, only at a terminal; a refusal goes to errOut.
func asksCmd(word string, args []string, in io.Reader, out, errOut io.Writer, terminal bool) int {
	fail := func(code int, err error) int {
		fmt.Fprintln(errOut, "carman "+word+":", err)
		return code
	}
	var id, why string
	yes := false
	for _, a := range args {
		switch {
		case word == "give" && (a == "--yes" || a == "-y"):
			yes = true
		case strings.HasPrefix(a, "-") && id == "":
			return fail(exitNoMatch, fmt.Errorf("%q is not understood: %s", a, asksUsage))
		case word != "asks" && id == "":
			id = a
		case word == "no" && why == "" && a != "--yes" && a != "-y":
			why = a
		default:
			return fail(exitNoMatch, fmt.Errorf("%q is not understood: %s", a, asksUsage))
		}
	}
	if word != "asks" && id == "" {
		return fail(exitNoMatch, errors.New("say which ask: "+asksUsage+"; carman asks lists them"))
	}
	cl, err := asOwner(configFrom(os.Getenv))
	if err != nil {
		return fail(exitError, err)
	}
	ctx := context.Background()
	now := time.Now()
	if word == "asks" {
		var all []records.AskView
		if err := cl.Do(ctx, http.MethodGet, "/v1/lifecycle/asks", nil, nil, &all); err != nil {
			return fail(exitError, dispatcherSays(cl, err))
		}
		if len(all) == 0 {
			fmt.Fprintln(out, "no ask waits on you")
			return exitLeft
		}
		for _, v := range all {
			fmt.Fprintln(out, askLine(v, now))
		}
		return exitLeft
	}
	var v records.AskView
	if err := cl.Do(ctx, http.MethodGet, "/v1/lifecycle/asks/"+url.PathEscape(id), nil, nil, &v); err != nil {
		return fail(exitError, dispatcherSays(cl, err))
	}
	if v.State != records.AskOpen {
		return fail(exitError, fmt.Errorf("refused: %s", askRefusal(v)))
	}
	if word == "no" {
		var r api.AskRefused
		if err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+url.PathEscape(v.Message), nil, api.AskAnswer{Action: "no", Words: why}, &r); err != nil {
			return fail(exitError, dispatcherSays(cl, err))
		}
		fmt.Fprintf(out, "said no to ask %s of task %s: told %s (message %s, %s); a give of it is refused from now on\n",
			v.Message, v.Task, message.SessionAddress(v.Session), r.Message.ID, r.Message.State)
		return exitLeft
	}
	fmt.Fprint(out, askShown(v, now))
	if !yes {
		if !terminal {
			return fail(exitNoMatch, fmt.Errorf("not at a terminal, so not asked: carman give %s --yes gives it", v.Message))
		}
		fmt.Fprint(out, "Give it? [y/N] ")
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintf(out, "not given. To say no to it: carman no %s 'WHY'\n", v.Message)
			return exitCancelled
		}
	}
	var g api.AskGiven
	if err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/asks/"+url.PathEscape(v.Message), nil, api.AskAnswer{Action: "give"}, &g); err != nil {
		return fail(exitError, dispatcherSays(cl, err))
	}
	fmt.Fprintf(out, "given: task %s has %s\n", v.Task, v.What)
	if g.Held != "" {
		fmt.Fprintf(out, "what tells its session so is held by the run limit: %s\n", g.Held)
	}
	return exitLeft
}

// askLine is an open ask in one line: its id, the task, what it asks,
// when, and the command that gives it.
func askLine(v records.AskView, now time.Time) string {
	return fmt.Sprintf("%s  task %s (%s) asks for %s, %s   carman give %s",
		v.Message, v.Task, oneLine(v.Title, 50), oneLine(v.What, 80), ago(now.Sub(v.At)), v.Message)
}

// askShown is an ask in a few lines, before it is given: who asks, what
// (as the ask recorded it), in its words, and where the task stands.
func askShown(v records.AskView, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Task %s (%s) asks for %s.\n", v.Task, oneLine(v.Title, 80), oneLine(v.What, 200))
	asker := "agent " + v.Agent + "'s session " + short(v.Session)
	fmt.Fprintf(&b, "Asked by %s, %s", asker, ago(now.Sub(v.At)))
	if v.To != "" && v.To != message.Owner {
		fmt.Fprintf(&b, ", of %s (its parent's session), not you; as the owner you may give it all the same", v.To)
	}
	b.WriteString(".\n")
	if w := oneLine(v.Words, 400); w != "" {
		fmt.Fprintf(&b, "In its words: %s\n", w)
	}
	if v.Standing != "" {
		fmt.Fprintf(&b, "Where it stands: %s.\n", v.Standing)
	}
	fmt.Fprintf(&b, "It is given as dispatcher task extend %s %s", v.Task, v.Flags)
	if strings.Contains(v.Flags, "--budget") {
		b.WriteString(" (a budget is its whole new budget)")
	}
	b.WriteString(".\n")
	return b.String()
}

// askRefusal says why an ask is not given or refused now.
func askRefusal(v records.AskView) string {
	switch v.State {
	case records.AskGiven, records.AskRefused:
		return fmt.Sprintf("ask %s of task %s was answered already: %s by %s, %s", v.Message, v.Task, v.State, v.AnsweredBy, v.AnsweredAt.Local().Format("Jan 2 15:04"))
	case records.AskReplaced:
		return fmt.Sprintf("ask %s is not task %s's latest: it asked again since; carman give %s", v.Message, v.Task, v.Latest)
	case records.AskSettled:
		return fmt.Sprintf("task %s is %s, so nothing waits on its ask %s", v.Task, v.TaskState, v.Message)
	}
	if v.Why != "" {
		return v.Why
	}
	return fmt.Sprintf("ask %s is %s", v.Message, v.State)
}

// oneLine is a word somebody else wrote, as one line of modest length.
func oneLine(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > most {
		s = string(r[:most]) + "…"
	}
	return s
}

// dispatcherSays is the dispatcher's own words of a refusal, without the
// request it answered.
func dispatcherSays(cl *api.Client, err error) error {
	var r *api.Refused
	if errors.As(err, &r) {
		if parts := strings.SplitN(r.Error(), ": ", 3); len(parts) == 3 {
			return errors.New(parts[2])
		}
		return err
	}
	return fmt.Errorf("the dispatcher at %s: %w", cl.URL, err)
}
