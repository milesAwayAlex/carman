package message

import (
	"fmt"
	"slices"
	"strings"
)

// The line a pod puts into an idle Codex for a message that waits (ADR
// 0180): Codex has no hook that waits, so a turn has to be started for its
// hooks to take the message. The line is queued in Codex (harness.
// CodexQueue) or, where that starts none, typed into its window. It says
// whose message it is for and that nobody typed it, since Codex shows it as
// its user's words; and the hook knows it by its beginning and end, so that
// the turn is the message's and not typing (ADR 0127), and none is run for
// a line whose message was taken before it came up.
const (
	wakeBegins = "A message came for this session"
	wakeEnds   = "(The platform wrote this line; nobody typed it. The message comes with it.)"
)

// WakeLine is the line for messages from those senders (Unheard.From).
func WakeLine(from []string) string {
	line := wakeBegins + fromWords(from) + ". " + wakeEnds
	if Typable(line) != nil {
		return wakeBegins + ". " + wakeEnds
	}
	return line
}

// IsWakeLine says a prompt is a WakeLine, whole.
func IsWakeLine(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, wakeBegins) && strings.HasSuffix(p, wakeEnds) && !strings.ContainsAny(p, "\r\n")
}

// WakeTaken is what a person sees in place of a turn for a line whose
// message was taken before the line came up.
const WakeTaken = "The message this line was for has been given to the session already: nothing to do."

// WakeHeadless is what is on record in place of a turn for a line left in
// the queue that a headless turn's Codex came to: what waits for a headless
// session is its supervisor's to take, for a turn that is run to its end.
const WakeHeadless = "No window is open on this session now: what waits for it is given to it with a turn of its own. Nothing to do."

// WakeTell is what a person at the window is told, once for a message,
// where only a line of theirs brings it: whose it is, and what brings it.
func WakeTell(from []string) string {
	const comes = " waits for this session. It comes with the next line you send."
	tell := "A message" + fromWords(from) + comes
	if Typable(tell) != nil {
		return "A message" + comes
	}
	return tell
}

// fromWords says whose the messages are, each sender once, three at most.
func fromWords(from []string) string {
	var who []string
	for _, f := range from {
		if f != "" && !slices.Contains(who, f) {
			who = append(who, f)
		}
	}
	const most = 3
	if len(who) > most {
		who = append(who[:most:most], fmt.Sprintf("%d more", len(who)-most))
	}
	switch n := len(who); n {
	case 0:
		return ""
	case 1:
		return " from " + who[0]
	default:
		return " from " + strings.Join(who[:n-1], ", ") + " and " + who[n-1]
	}
}

// senderShort is whose message it is, in a few words, for a line at a
// terminal.
func senderShort(m Message) string {
	switch {
	case m.From == Owner && m.AddedBy != "":
		return "the owner's queue"
	case m.From == Owner:
		return "the owner"
	case m.From == Dispatcher:
		return "the dispatcher"
	case m.Name != "":
		return m.Agent + "/" + m.Name
	case m.Agent != "":
		return "agent " + m.Agent
	}
	return m.From
}
