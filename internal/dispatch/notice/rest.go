package notice

import (
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/meter"
)

// Rest says whether the owner is told of a rest or a line of an account
// the meter's bindings recorded (model.binding), in which words, and, where
// not, why: no words for an event that is neither. Where the meter judged
// room, a rest or a line is told only when no account has room for a new
// session of its model, once until one has; one an account answers past
// its limit on extra usage, which is paid for, is told as before (ADR
// new-account-rest-notice). A meter that did not judge is taken as ADR
// 0096 had it.
func Rest(w meter.Would) (line string, tell bool, why string) {
	switch {
	case !w.Live:
		return "", false, ""
	case w.Kind == "rested":
	case w.Kind == "full" && (w.NoRoom != nil || w.Bound != nil && *w.Bound > 0):
	default:
		return "", false, ""
	}
	line = RestLine(w)
	switch {
	case w.NoRoom == nil:
		if w.Kind == "rested" && !w.Over && w.Reading && w.Bound != nil && *w.Bound == 0 {
			return line, false, "found by the usage reading with no session bound to the account: nothing moves"
		}
		return line, true, ""
	case w.Over:
		return line, true, ""
	case !*w.NoRoom:
		return line, false, fmt.Sprintf("an account still has room for %s (%s): the bindings move work there", sessionOf(w.Model), strings.Join(w.Room, ", "))
	case w.NoRoomSince != nil:
		return line, false, fmt.Sprintf("no account has had room for %s since %s, which was told then", sessionOf(w.Model), w.NoRoomSince.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return line, true, ""
}

// RestTitle is the title of a rest's notice, for its record.
func RestTitle(w meter.Would) string {
	if w.Kind == "full" {
		return "The model's account " + w.From + " is at its line"
	}
	return "The model's account " + w.From + " rests"
}

// RestLine is what the owner is told of a rest or a line, with no full
// stop: and, where no account has room, which has room again first.
func RestLine(w meter.Would) string {
	line := restedLine(w)
	if w.NoRoom == nil || !*w.NoRoom {
		return line
	}
	line += fmt.Sprintf(". No account has room for %s now: each rests, or is at its line or the five-hour ceiling, for it; ", sessionOf(w.Model))
	if w.RoomAt == 0 {
		return line + "when one has room again is not known"
	}
	return line + fmt.Sprintf("the first to have room again is account %s, at %s", w.RoomOn, time.Unix(w.RoomAt, 0).UTC().Format("2006-01-02 15:04 UTC"))
}

func sessionOf(model string) string {
	if model == "" {
		return "a new session"
	}
	return "a new session of " + model
}

// restedLine is what the owner is told when an account begins to rest
// where bindings decide: refused by the API, or answered past its limit on
// extra usage, which is not a refusal and is paid for apart from the plan.
func restedLine(w meter.Would) string {
	limit, until := strings.TrimPrefix(w.Limit, "own/"), time.Unix(w.Until, 0).UTC().Format("2006-01-02 15:04 UTC")
	if w.Kind == "full" {
		// Not refused: a reading shows it at its line, and its sessions
		// leave it before it is.
		return "The model's account " + w.From + " is at its line, short of its limit: " + w.Why
	}
	if w.Over {
		line := fmt.Sprintf("The model's account %s is past its limit for %s and the API answers it on extra usage, which is paid for apart from the plan. The sessions bound to it move to another account as they ask, where one has room; where none has, they stay and go on being answered on extra usage until %s",
			w.From, limit, until)
		if w.Extra == "use" {
			return line + ". New sessions are placed elsewhere while another account has room, and on it, on extra usage, when every account rests (extraUsage: use). " + restedBy(w)
		}
		if strings.HasPrefix(w.Extra, "compact") {
			// What it does, at its honest size.
			return fmt.Sprintf("The model's account %s is past its limit for %s and the API answers it on extra usage, which is paid for apart from the plan, until %s. "+
				"A session with a large prompt there is asked to compact first, which those usage credits pay for, and moves to another account after, small: one that is idle, and one whose turn in flight ends within the bound; "+
				"a longer turn moves as it is, and so does a small session, at once. No new session is placed on it (extraUsage: %s). %s",
				w.From, limit, until, w.Extra, restedBy(w))
		}
		return line + ". No new session is placed on it: when every other account is refused, new work waits (extraUsage: avoid). " + restedBy(w)
	}
	if w.Bound != nil && *w.Bound == 0 {
		return fmt.Sprintf("The model's account %s was refused by the API for %s and takes no new session that limit binds until %s. %s, so none moves",
			w.From, limit, until, restedBy(w))
	}
	return fmt.Sprintf("The model's account %s was refused by the API for %s and takes no new session that limit binds until %s; the sessions bound to it move to another account as they ask. %s",
		w.From, limit, until, restedBy(w))
}

// restedBy says what found an account resting and how many sessions were
// bound to it then.
func restedBy(w meter.Would) string {
	agent := orWord(w.Agent, "unknown")
	by := "a request of agent " + agent
	switch {
	case w.Reading:
		by = "the usage reading, which asks each account by name (agent " + agent + ")"
	case w.AskedBy != "":
		id := w.AskedBy
		if len(id) > 8 {
			id = id[:8]
		}
		by = fmt.Sprintf("a request of session %s (agent %s)", id, agent)
	}
	switch {
	case w.Bound == nil:
		return "Found by " + by
	case *w.Bound == 0:
		return fmt.Sprintf("Found by %s; no session was bound to it", by)
	case *w.Bound == 1:
		return fmt.Sprintf("Found by %s; 1 session was bound to it", by)
	}
	return fmt.Sprintf("Found by %s; %d sessions were bound to it", by, *w.Bound)
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
