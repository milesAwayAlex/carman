package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// session is one session the owner can go to, or is told why not.
type session struct {
	ID      string // the whole id
	Agent   string
	Name    string
	Pod     string
	Mode    string // interactive, or headless
	State   string // busy, idle, or not running
	Running bool
	// ForOwner is how many messages it sent the owner that are not read.
	ForOwner int
	Standing bool // in a standing agent's pod: gone to at its window
	Seen     time.Time
	// For an idle session: Finished is when it went idle (its turn ended),
	// zero when the dispatcher does not say; Visited when the owner last
	// went to it, zero if never. Told says the dispatcher tells these at
	// all: one from before it did says them of no session, and then no
	// session is judged.
	Finished, Visited time.Time
	Told              bool
	// NotHis says, of an idle session he never went to, why what it
	// finishes is not his to see: another opened it (an agent, or the
	// dispatcher for a task another made). Empty when it is his, when who
	// opened it is not known, and from a dispatcher that does not say.
	NotHis string
	// Latest says a name reaches this one: the last seen of its name.
	Latest bool
	// OpenedBy is who opened it, in a few words, as the dispatcher has it
	// (ADR 0091); empty where the dispatcher does not
	// say. Closed is who closed or forgot it, in a line, if somebody did.
	OpenedBy, Closed string
	// Switched says, of a session the dispatcher marks as put off its
	// model by its harness, what it asked for and what it is on (ADR
	// 0092); SwitchedAt since when.
	Switched   string
	SwitchedAt time.Time
	// Model is the model that last answered it and StartedOn the one it
	// started on, where the dispatcher says.
	Model, StartedOn string
	TierSettings     string
	// Lifecycle is, of a session of a task (ADR 0099), its task and tier:
	// gone to by waking it for the owner where it has no pod (ADR
	// 0104); nil for any other.
	Lifecycle *message.LifecyclePeer
}

// tierWords is where a lifecycle session is, in words.
var tierWords = map[string]string{
	"held":      "held for its commands",
	"hot":       "suspended (hot)",
	"cold":      "in the store (cold)",
	"archive":   "archived",
	"forgotten": "forgotten (only its record is kept)",
	"passed":    "handed over",
}

// models says which model the session started on and which answered it
// last, as far as the dispatcher says.
func (s session) models() string { return message.ModelWords(s.StartedOn, s.Model) }

// moved says the session's harness put it off its model and the dispatcher
// marks it so: it runs, at a terminal, on a model nobody chose. (The mark
// goes when it is back, when another model is chosen, and when the owner
// goes to it.) A job's session is not judged: its run's record says it.
func (s session) moved() bool {
	return s.Switched != "" && s.Running && s.Mode == "interactive"
}

// By is what a session is gone to by, and what --print gives: AGENT/NAME
// for the latest of a name, else session/ID.
func (s session) By() string {
	if s.Name != "" && s.Latest {
		return s.Agent + "/" + s.Name
	}
	return "session/" + s.ID
}

// unseen says the session finished a turn the owner has not seen: it is
// idle, at a terminal he can go to, his to see, and went idle after he
// last went to it (or he never did). One that went idle before the
// dispatcher kept when is judged by when it was last heard from.
func (s session) unseen() bool {
	if !s.judged() || !s.his() {
		return false
	}
	return s.Visited.IsZero() || s.finished().After(s.Visited)
}

// his says what the session finishes is the owner's to see: he opened it,
// went to it, or it is his conversation, or who opened it is not known
// (ADR 0057). One another opened that he never went to (an agent's, or
// the dispatcher's for a task another made) reports to whoever opened it,
// and one open at his terminal now he sees as it finishes.
func (s session) his() bool {
	if s.Lifecycle != nil && s.Lifecycle.Attached {
		return false
	}
	return s.NotHis == ""
}

// judged says the session is one of which seen or not seen is said: idle,
// at a terminal the owner can go to, with a dispatcher that tells.
func (s session) judged() bool {
	return s.Told && s.Running && s.State == message.Idle && s.Mode == "interactive"
}

func (s session) finished() time.Time {
	if s.Finished.IsZero() {
		return s.Seen
	}
	return s.Finished
}

// needs says the session needs the owner: it sent him something he has
// not read, finished a turn of his to see that he has not seen, or was
// put on another model by its harness since he was last at it.
func (s session) needs() bool { return s.ForOwner > 0 || s.unseen() || s.moved() }

// needing is the line above the list: how many need the owner.
func needing(all []session) string {
	n := 0
	for _, s := range all {
		if s.needs() {
			n++
		}
	}
	switch n {
	case 0:
		return "none needs you"
	case 1:
		return "1 needs you"
	}
	return fmt.Sprintf("%d need you", n)
}

// rank orders sessions by how much each needs the owner: one that sent him
// a message he has not read and now waits (idle), then one that sent him
// one and works on, then one that finished a turn he has not seen, then
// idle ones he has seen, then busy ones, then those not running. Within a
// rank, the one heard from last comes first.
func (s session) rank() int {
	switch {
	case s.ForOwner > 0 && s.Running && s.State == message.Idle:
		return 0
	case s.ForOwner > 0:
		return 1
	case s.unseen(), s.moved():
		return 2
	case !s.Running:
		return 5
	case s.State == message.Idle:
		return 3
	}
	return 4
}

// sessions are the peers the owner can go to, in order. Sessions on the
// owner's own machine are not among them: they are in a terminal of his
// already. A session not running is listed when it can be gone to: a
// standing agent's with a name (its window is opened again), or a job's
// kept conversation.
func sessions(peers []message.Peer) []session {
	var out []session
	told := false
	for _, p := range peers {
		told = told || !p.IdleSince.IsZero() || !p.Visited.IsZero()
	}
	for _, p := range peers {
		if p.Kind != "session" || strings.Contains(p.Where, "on the owner's machine") {
			continue
		}
		_, id := message.Split(p.Address)
		s := session{ID: id, Agent: p.Agent, Name: p.Name, Pod: p.Pod, Mode: p.Mode, Running: p.Running, ForOwner: p.ForOwner,
			Standing: p.Standing, Seen: p.Seen, Latest: p.Named != "", State: "not running", Finished: p.IdleSince, Visited: p.Visited, Told: told,
			NotHis: p.NotHis, OpenedBy: p.OpenedBy, Closed: p.Closed, Switched: p.Switched, SwitchedAt: p.SwitchedAt, Model: p.Model, StartedOn: p.StartedOn, TierSettings: p.TierSettings,
			Lifecycle: p.Lifecycle}
		if p.Lifecycle != nil && p.Lifecycle.PassedTo != "" && !p.Running {
			// It handed its task over: the session that took it is listed.
			continue
		}
		if p.Lifecycle != nil && !p.Running {
			// The pod it was last in has gone: it is woken in another.
			s.Pod = ""
		}
		// A dispatcher from before these were told apart says them in words:
		// "interactive in POD", "last in POD".
		// Such a one does not say which agents are standing either: a
		// session that runs at a terminal is gone to as one of theirs.
		if i := strings.LastIndex(p.Where, " in "); s.Pod == "" && i >= 0 {
			s.Pod = p.Where[i+len(" in "):]
			s.Standing = s.Standing || (p.Running && strings.HasPrefix(p.Where, "interactive "))
		}
		if s.Mode == "" {
			s.Mode = strings.Fields(p.Where + " ?")[0]
		}
		if p.Running {
			// "idle, not listening: ..." is idle.
			s.State = message.Busy
			if strings.HasPrefix(p.State, message.Idle) {
				s.State = message.Idle
			}
		} else if s.Standing && (s.Name == "" || !s.Latest) {
			// A standing agent's session with no window to open again.
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].rank(), out[j].rank(); a != b {
			return a < b
		}
		return out[i].Seen.After(out[j].Seen)
	})
	return out
}

// line is how a session is shown: what it is gone to by, then what it is doing.
func (s session) line(now time.Time) string {
	where := s.Pod
	if !s.Seen.IsZero() {
		where += ", " + ago(now.Sub(s.Seen))
	}
	what := s.what(now)
	if r := s.request(); r != "" {
		what += ", " + r
	}
	return fmt.Sprintf("%-32s %-40s %s  %s%s", s.By(), what, short(s.ID), where, s.opener())
}

// opener is who opened a session, and who closed it, as the end of its
// line; nothing where the dispatcher does not say.
func (s session) opener() string {
	var parts []string
	if s.OpenedBy != "" {
		parts = append(parts, "opened by "+s.OpenedBy)
	}
	if s.Closed != "" {
		parts = append(parts, "closed by "+s.Closed)
	}
	// The model its harness put it on, while it is marked so; else the
	// model it started on and the one that answered it last, where its
	// hook has said.
	switch {
	case s.Switched != "":
		parts = append(parts, "its harness changed its model: "+s.Switched)
	case s.models() != "":
		parts = append(parts, s.models())
	}
	if s.TierSettings != "" {
		parts = append(parts, s.TierSettings)
	}
	if len(parts) == 0 {
		return ""
	}
	return "  " + strings.Join(parts, "; ")
}

// what is what a session is doing and whether it needs the owner.
func (s session) what(now time.Time) string {
	what := s.State
	// One the owner closed, which going to it opens again.
	if s.closed() {
		what = "closed, opens again when gone to"
	}
	// An idle session at a terminal: whether he has seen what it finished,
	// or that it is not his to see.
	switch {
	case !s.judged():
	case s.NotHis != "":
		what += ", finished " + clock(s.finished(), now) + ", not yours"
	case s.unseen():
		what += ", finished " + clock(s.finished(), now) + ", not seen"
	default:
		what += ", seen"
	}
	if s.ForOwner > 0 {
		what += fmt.Sprintf(", %d unread for you", s.ForOwner)
	}
	// On another model than it asked for, by its harness's own doing.
	if s.moved() {
		what += ", its model was changed"
	}
	switch {
	case s.Lifecycle != nil:
		what = s.lifecycleWhat(what, now)
	case !s.Running && !s.Standing:
		what += ", a job's conversation"
	case s.Running && s.Mode != "interactive":
		what += ", headless"
	}
	return what
}

// lifecycleWhat is what a session of a task is doing: where it is (in a
// pod, at somebody's terminal, suspended, in the store), and its task; of
// the owner's conversation, when he last went to it (ADR 0118).
// request is whose words a session's task traces to, its root as the
// dispatcher recorded it (ADR 0127): unknown for a task made
// before it was; "" for a session of no task.
func (s session) request() string {
	if s.Lifecycle == nil || s.Lifecycle.Task == "" {
		return ""
	}
	if s.Lifecycle.Request == "" {
		return "request unknown"
	}
	return "request " + s.Lifecycle.Request
}

func (s session) lifecycleWhat(what string, now time.Time) string {
	l := s.Lifecycle
	switch {
	case l.Attached:
		what = "open at a terminal"
	case s.Running:
		// busy or idle in its pod, as said
	case tierWords[l.Tier] != "":
		what = tierWords[l.Tier]
	}
	task := "task " + l.Task
	if l.TaskState != "" {
		task += " " + l.TaskState
	}
	if l.Title != "" {
		task += ": " + l.Title
	}
	if l.Conversation != "" && !l.Attached {
		if s.Visited.IsZero() {
			what += ", not visited"
		} else {
			what += ", visited " + clock(s.Visited, now)
		}
	}
	return what + ", " + task
}

// clock is a time as the owner's clock shows it: the hour and minute, with
// the day when it is not today.
func clock(t, now time.Time) string {
	t = t.In(now.Location())
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// resolve is the one session a word names: AGENT/NAME, session/ID, a name
// alone, or the start of an id (four characters or more). Of two agents'
// sessions of one name, the one that runs is meant when only one does. More than one,
// or none, is an error that says which.
func resolve(all []session, word string) (session, error) {
	var hits []session
	add := func(match func(session) bool) {
		if len(hits) > 0 {
			return
		}
		for _, s := range all {
			if match(s) {
				hits = append(hits, s)
			}
		}
	}
	word = strings.TrimPrefix(word, "session/")
	add(func(s session) bool { return s.ID == word })
	add(func(s session) bool { return s.Name != "" && s.Latest && s.Agent+"/"+s.Name == word })
	add(func(s session) bool { return s.Name != "" && s.Latest && s.Name == word })
	byName := len(hits) > 0
	add(func(s session) bool { return len(word) >= 4 && strings.HasPrefix(s.ID, word) })
	if len(hits) > 1 && byName {
		var running []session
		for _, s := range hits {
			if s.Running {
				running = append(running, s)
			}
		}
		if len(running) == 1 {
			hits = running
		}
	}
	switch len(hits) {
	case 0:
		return session{}, fmt.Errorf("no session is called %q (carman go --list shows them)", word)
	case 1:
		return hits[0], nil
	}
	var names []string
	for _, s := range hits {
		names = append(names, s.By())
	}
	return session{}, fmt.Errorf("%q is more than one session: %s", word, strings.Join(names, ", "))
}
