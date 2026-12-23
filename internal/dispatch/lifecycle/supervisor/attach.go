package supervisor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
)

// A person going into the session (ADR 0104):
// the harness is opened at his terminal, in the pod's tmux, and the pod
// is not suspended while he is there; once he has left and its turn is
// over, the harness is ended and the session is headless again, the grace
// counting from his leaving.

// Interactive is a harness that runs at a person's terminal.
type Interactive interface {
	// Open starts the harness on the session's conversation in the pod's
	// tmux, in a window named for the session, and gives its process id.
	Open(ctx context.Context, t Turn) (pid int, err error)
	// Clients says how many terminals are at its window now.
	Clients() int
	// Alive says the harness still runs.
	Alive() bool
	// Close ends it, waiting for it as long as within.
	Close(within time.Duration)
	// Own are the pod's processes kept for it that are not strays (its
	// tmux server, which the pod's first process adopts).
	Own() []int
}

// AttachInfo is the supervisor's answer to attach: Ready once the session
// is open at a terminal; else Waiting says for what. Note is what a
// follow-up's first turn would be told, for the person to read.
type AttachInfo struct {
	Ready   bool   `json:"ready"`
	Waiting string `json:"waiting,omitempty"`
	Note    string `json:"note,omitempty"`
	// Missing are what this pod's set-up could not put in place, which
	// the session goes on without (ADR 0118): plugins, and settings files
	// of the harness's that did not load.
	Missing []string `json:"missing,omitempty"`
}

// How long a terminal may be away before the person counts as gone (a
// dropped connection comes back sooner), how long a pod opened for a
// person waits for him, how often the harness's window is looked at, and
// how long an idle wait for messages is at most, so that a person who asks
// to go in is seen.
var (
	attachLinger = 15 * time.Second
	attachWait   = 5 * time.Minute
	attachLook   = 2 * time.Second
	attachPoll   = 3 * time.Second
)

// attachState is the supervisor's part of a person's terminal.
type attachState struct {
	wanted bool // asked, not opened yet
	open   bool // the harness runs at a terminal
	busy   bool // a turn of it runs, as its hooks say
	// closing: the pod is ending; nothing more is opened.
	closing bool
	// leftAt is when the person left the last time.
	leftAt time.Time
	// failed is why the harness could not be opened, told to the asker.
	failed string
	own    []int
	// note is what the pod's first turn is to be told, for a person.
	note string
	// Of Codex at the terminal (ADR 0148, slice C3), which calls no hook
	// for a turn an error cut or a person interrupted: ended is the end of
	// a turn last taken (or there when it was opened, or when a turn last
	// began); busyGen counts the turns begun, so that an end read before
	// one began does not end it; said is the conversation the hooks last
	// named; lookedAt when its conversation, and what waits for it, were
	// last looked at. Of the messages that wait for it idle (ADR 0181):
	// queuedAt when the line for them was queued in Codex, until they are
	// taken or a turn begins; typedAt when a line was last typed for them;
	// told those a person at its window was told of; heldAt when it was
	// last logged that nothing could be typed. lines is how many turns in a
	// row were queued for the messages lineFor, which still wait, and lineAt
	// when the last was (queueAgain). idleTold: the dispatcher has the
	// session as idle at a terminal, where no hook said so, since idleAsOf
	// (idleAtTerminal). staleAt is when a busy session was first seen with
	// no turn since the one last ended; overKey a turn seen over at an idle
	// one since overAt, whose end no hook may have said; elsewhere: another
	// conversation of the window (after a /new) is in a turn.
	ended, said                         string
	busyGen                             int
	lookedAt, queuedAt, typedAt, heldAt time.Time
	told                                map[string]bool
	lineAt, idleAsOf, staleAt, overAt   time.Time
	overKey                             string
	elsewhere                           bool
	lineFor                             []string
	lines                               int
	idleTold                            bool
	// missing are the plugins this pod's set-up could not install.
	missing []string
}

// attachAsked answers a person's terminal that asks to go in: open, about
// to open, or why not.
func (s *Supervisor) attachAsked(session string) Response {
	if session != "" && session != s.Session {
		return Response{Error: "this pod runs session " + s.Session + ", not " + session}
	}
	if s.Lifecycle == runner.Compact {
		return Response{Error: "this pod only compacts the session and ends; go to the session again and it is woken for you"}
	}
	if _, ok := s.Harness.(Interactive); !ok {
		return Response{Error: "this pod's harness does not run at a terminal"}
	}
	if why := s.endedWhy(); why != "" {
		return Response{Error: "the session has ended (" + why + ")"}
	}
	if s.handedOverHere() {
		return Response{Error: "the session handed its task over; go to the session that took it"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := &s.attach
	switch {
	case a.failed != "":
		// Said before that the pod is ending: it is why.
		why := a.failed
		a.failed = ""
		return Response{Error: "the harness could not be opened: " + why}
	case a.closing:
		return Response{Error: "this pod is ending (its grace passed with nothing for the session); go to the session again and it is woken for you"}
	case a.open:
		return Response{Attach: &AttachInfo{Ready: true, Note: s.noteForPerson(), Missing: a.missing}}
	}
	a.wanted = true
	waiting := "the session is being opened for you"
	if s.harness != 0 {
		waiting = "a turn of the session runs (it was given something to do); you are let in when it ends"
	} else if s.cmds != nil && s.cmds.running() > 0 {
		waiting = "the session is being opened for you (its registered commands go on)"
	}
	return Response{Attach: &AttachInfo{Waiting: waiting}}
}

// noteForPerson is what the session's next turn is to be told of how it
// was resumed or how long its start waited, for the person to read (with
// s.mu held).
func (s *Supervisor) noteForPerson() string { return s.attach.note }

// keepMissing keeps what this pod's set-up could not install, for a
// person who goes to the session.
func (s *Supervisor) keepMissing(missing []string) {
	s.mu.Lock()
	s.attach.missing = missing
	s.mu.Unlock()
}

// keepNote keeps what the pod's first turn is to be told, for a person.
func (s *Supervisor) keepNote(resumed, waited string) {
	note := resumed
	if waited != "" {
		note = strings.TrimSpace(note + "\n" + waited)
	}
	s.mu.Lock()
	s.attach.note = note
	s.mu.Unlock()
}

// turnSaid takes what the hooks of the harness at a person's terminal say
// of its turns, and tells the dispatcher when that changes, as for a
// headless turn: its records know when a turn runs (a limit's cut is
// reckoned from it).
//
// On Codex its hooks also say the conversation the turn is in (Codex
// chooses its id, at the first line typed in a new one): kept as the
// session's, as a headless turn's is, once its file is there.
func (s *Supervisor) turnSaid(state, conversation string) {
	busy := state == message.Busy
	end := ""
	if conversation != "" && s.kind() == harness.Codex {
		s.mu.Lock()
		known := s.conversation
		if known == "" {
			s.attach.said = conversation
		}
		s.mu.Unlock()
		if known != "" && known != conversation {
			// A /new or /resume typed in the TUI: not the session's
			// conversation, whose turns alone hold the pod (decision 8:
			// a session has one conversation).
			s.mu.Lock()
			s.attach.elsewhere = busy
			s.mu.Unlock()
			s.logf("a turn in Codex's conversation %s, not the session's %s (a /new or /resume at the terminal): not the session's turn", conversation, known)
			return
		}
		s.learnAtTerminal(conversation, "named by Codex's hook at a person's terminal")
		if busy {
			end = s.codexEnd()
		}
	}
	s.mu.Lock()
	changed := s.attach.open && s.attach.busy != busy
	if s.attach.open {
		s.attach.busy = busy
		if changed && busy {
			// A turn begins: an end already in the conversation is the
			// turn's before.
			s.attach.busyGen++
			s.attach.idleTold = true // its hooks say it from here
			s.attach.staleAt = time.Time{}
			s.attach.ended = end
			s.attach.queuedAt = time.Time{}
		}
	}
	s.mu.Unlock()
	switch {
	case !changed:
	case busy:
		s.gate.turns()
		s.report(context.Background(), runner.Report{Kind: runner.KindTurn, Resume: true})
	default:
		s.report(context.Background(), runner.Report{Kind: runner.KindIdle})
	}
}

// attachWanted says a person asked to go in and the harness is not open.
func (s *Supervisor) attachWanted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attach.wanted && !s.attach.open
}

// closingNow says the pod ends now, unless a person asked to go in, which
// goes first: it gives false then.
func (s *Supervisor) closingNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attach.wanted {
		return false
	}
	s.attach.closing = true
	return true
}

// reopen undoes closingNow: something came for the session after all.
func (s *Supervisor) reopen() {
	s.mu.Lock()
	s.attach.closing = false
	s.mu.Unlock()
}

func (s *Supervisor) ownProcs() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.attach.own...)
}

func (s *Supervisor) isBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attach.busy
}

// attend opens the harness at the person's terminal and keeps it until he
// has left and its turn is over, or it was ended there, or the pod ends.
// The session is then headless again; the grace counts from his leaving
// (attach.leftAt). It says whether the harness was opened at all.
func (s *Supervisor) attend(ctx context.Context) (bool, error) {
	ih := s.Harness.(Interactive)
	p := s.reply.Profile
	t := Turn{Session: s.Session, Resume: s.begun(), Model: p.Model, Effort: p.Effort, Flags: s.flags,
		Cwd: s.cwd(), Name: s.reply.Task.SessionName()}
	codex := s.kind() == harness.Codex
	if codex {
		// Codex's TUI on the conversation on record, in the session's mode
		// (ADR 0148, slice C3); a cut turn already at its end is not this
		// terminal's.
		s.mu.Lock()
		t.Harness, t.Conversation, t.Mode = harness.Codex, s.conversation, s.mode
		s.attach.said, s.attach.lookedAt, s.attach.idleTold = "", time.Time{}, false
		s.attach.overKey, s.attach.elsewhere = "", false
		s.attach.taken()
		s.mu.Unlock()
		end := s.codexEnd()
		s.mu.Lock()
		s.attach.ended = end
		s.mu.Unlock()
	}
	s.gate.starts()
	pid, err := ih.Open(ctx, t)
	if err != nil {
		s.logf("the harness could not be opened for a person: %v", err)
		s.mu.Lock()
		s.attach.wanted, s.attach.failed = false, err.Error()
		s.mu.Unlock()
		return false, nil
	}
	opened := s.now()
	s.mu.Lock()
	s.attach.idleAsOf = opened
	s.harness = pid
	s.attach.wanted, s.attach.open, s.attach.busy, s.attach.own = false, true, false, ih.Own()
	s.mu.Unlock()
	s.report(ctx, runner.Report{Kind: runner.KindAttached, Reason: "a person's terminal, by carman go"})
	s.logf("the session is open at a person's terminal (harness %d): not suspended while he is there", pid)

	var seen bool
	var away time.Time // since when no terminal is at it
	why := ""
	look := time.NewTicker(attachLook)
	defer look.Stop()
	for why == "" {
		select {
		case <-ctx.Done():
			why = "the pod is ending"
			continue
		case <-look.C:
		}
		now := s.now()
		if !ih.Alive() {
			why = "its harness was ended at the terminal"
			if away.IsZero() {
				away = now
			}
			continue
		}
		if ih.Clients() > 0 {
			seen, away = true, time.Time{}
		} else if away.IsZero() {
			away = now
		}
		if codex {
			s.codexAtTerminal(ctx, ih, now)
		}
		busy := s.isBusy()
		switch {
		case (s.handedOverHere() || s.endedWhy() != "") && !busy:
			why = "the session has ended"
		case seen && !away.IsZero() && now.Sub(away) >= attachLinger && !busy:
			why = fmt.Sprintf("nobody has been at its window for %s", attachLinger)
		case !seen && now.Sub(opened) >= attachWait && !busy:
			why = fmt.Sprintf("nobody came to it within %s", attachWait)
			away = opened
		}
	}
	ih.Close(20 * time.Second)
	if codex && !s.begun() {
		// A conversation begun at the terminal whose id no hook said
		// (one that ended before its turn's end, say): found again, as a
		// pod's start finds one (decision 8).
		s.recoverConversation(context.WithoutCancel(ctx))
	}
	if away.IsZero() {
		away = s.now()
	}
	s.mu.Lock()
	s.harness = 0
	s.attach.open, s.attach.busy, s.attach.own, s.attach.leftAt = false, false, nil, away
	s.mu.Unlock()
	actx := context.WithoutCancel(ctx)
	s.report(actx, runner.Report{Kind: runner.KindLeft, Reason: why})
	// Headless again: the start of what runs here next is the
	// dispatcher's, not the person's.
	_ = s.D.Present(actx, message.Idle)
	s.logf("the harness at the terminal was ended (%s); the session is headless again", why)
	return true, ctx.Err()
}

// The supervisor at a person's terminal on Codex (ADR 0148, slice C3), as
// a standing pod's watcher is for its sessions (C2): Codex calls no hook
// for a turn an error cut, and none of its hooks waits for a message, so
// that an idle Codex hears nothing until a turn is started for it (ADR
// 0181).

// codexLook is how often, at most, the conversation and what waits for the
// session are looked at; codexTell how long after a line was typed for
// messages it is typed again, if they still wait; codexQueued how long a
// line queued in Codex, which looks every ten seconds, is given to start
// its turn before a line is typed or a person told; codexStale how long a
// busy session may have no turn before it is taken for idle.
var (
	codexLook   = 5 * time.Second
	codexTell   = time.Minute
	codexQueued = 30 * time.Second
	codexStale  = 30 * time.Second
)

// Queuer puts a line into the queue Codex keeps for a conversation, which
// an open, idle Codex starts a turn with by itself, a person at its window
// or not (harness.CodexQueue).
type Queuer interface {
	Queue(ctx context.Context, conversation, line string) error
}

// Waker types a line into the harness's window where nobody is at it and
// it is at an empty prompt (agent-wake), or tells a person who is there
// (tell): 0 typed, 4 a person is at the window (told), 5 not at an empty
// prompt, other codes as agent-wake has them.
type Waker interface {
	Wake(line, tell string) (code int, said string)
}

// Unheard is the dispatcher's word of the messages that wait for the
// session, which no listener of its harness takes, and whose they are (GET
// /v1/attend, as the pod's watcher asks it).
type Unheard interface {
	Unheard(ctx context.Context) (message.Unheard, error)
}

// CutTeller tells the dispatcher that a turn at the terminal was cut by
// an error of the model's API, as the first harness's StopFailure hook
// does (ADR 0080): the session idle, with Codex's words.
type CutTeller interface {
	PresentCut(ctx context.Context, words string) error
}

// IdleTeller tells the dispatcher that the session is idle at a person's
// terminal, resumed or begun there on that model.
type IdleTeller interface {
	// since is since when it is so: a turn begun since makes it old.
	PresentIdle(ctx context.Context, model string, resumed bool, since time.Time) error
}

// learnAtTerminal keeps the conversation Codex's hook named, where its
// file is under the session's CODEX_HOME (a conversation whose file is not
// there is none a later turn can go on in).
func (s *Supervisor) learnAtTerminal(id, how string) {
	s.mu.Lock()
	known := s.conversation
	s.mu.Unlock()
	if known == id {
		return
	}
	if f, err := harness.FindCodexConversation(s.codexHome(), id); err != nil || f.File == "" {
		return
	}
	s.learnConversation(context.Background(), id, how)
}

// codexEnd is the key of the end of the last turn of the session's
// conversation (harness.CodexTurnEnd), where it has one and no turn has
// begun since.
func (s *Supervisor) codexEnd() string {
	key, _, _ := s.codexTurnEnd()
	return key
}

func (s *Supervisor) codexTurnEnd() (key, cut string, ended bool) {
	s.mu.Lock()
	id := s.conversation
	s.mu.Unlock()
	if id == "" {
		return "", "", false
	}
	f, err := harness.FindCodexConversation(s.codexHome(), id)
	if err != nil || f.File == "" {
		return "", "", false
	}
	return harness.CodexTurnEnd(f.File)
}

// codexAtTerminal looks, every codexLook, at the session on Codex open at
// a person's terminal: a busy turn whose end is in the conversation ended
// with no Stop hook (an error cut it: told once; or he interrupted it), so
// the session is idle; an idle one that messages wait for is given a turn
// (codexWaits).
func (s *Supervisor) codexAtTerminal(ctx context.Context, ih Interactive, now time.Time) {
	s.mu.Lock()
	due := now.Sub(s.attach.lookedAt) >= codexLook
	if due {
		s.attach.lookedAt = now
	}
	busy, gen, said := s.attach.busy, s.attach.busyGen, s.attach.said
	s.mu.Unlock()
	if !due {
		return
	}
	if busy {
		if said != "" && !s.begun() {
			// Its file came after the hook that named it: kept now, so
			// that the turn's end is read.
			s.learnAtTerminal(said, "named by Codex's hook at a person's terminal")
		}
		key, cut, ended := s.codexTurnEnd()
		if !ended {
			return
		}
		s.mu.Lock()
		if !s.attach.busy || s.attach.busyGen != gen {
			s.mu.Unlock()
			return
		}
		stale := key == s.attach.ended
		if stale {
			// Busy with no turn since the one that ended: the hook of a
			// command that outlived its turn said it, and no Stop follows;
			// or a turn's record is not written yet.
			if s.attach.staleAt.IsZero() {
				s.attach.staleAt = now
			}
			if now.Sub(s.attach.staleAt) < codexStale {
				s.mu.Unlock()
				return
			}
			s.attach.idleAsOf, cut = s.attach.staleAt, ""
		} else {
			s.attach.idleAsOf = s.codexEndedAt(now)
		}
		s.attach.ended = key
		s.attach.idleTold = cut != ""
		s.mu.Unlock()
		if stale {
			s.logf("the session at the terminal was busy with no turn since %s ended: it is idle", key)
		} else if cut == "" {
			s.logf("the turn %s at the terminal ended with no Stop (interrupted): the session is idle", key)
		} else {
			s.logf("the turn %s at the terminal was cut by an error (%s): the session is idle, and the dispatcher is told", key, cut)
		}
		s.turnSaid(message.Idle, "")
		if ct, ok := s.D.(CutTeller); ok && cut != "" {
			if err := ct.PresentCut(context.WithoutCancel(ctx), cut); err != nil {
				s.logf("the cut turn could not be told: %v", err)
			}
		}
		return
	}
	s.overUnsaid(now)
	s.idleAtTerminal(ctx)
	s.codexWaits(ctx, ih, now)
}

// overUnsaid sees that a turn of the idle session is over, at the second
// look that finds it so, for idleAtTerminal to tell as of the first: one
// stopped before its prompt's hook had told the supervisor it began, or
// whose line was refused, has only its SessionStart's busy at the
// dispatcher. Where a Stop told it, telling it again changes nothing.
func (s *Supervisor) overUnsaid(now time.Time) {
	key, cut, ended := s.codexTurnEnd()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !ended || cut != "" || key == s.attach.ended || s.attach.busy || s.attach.elsewhere:
		s.attach.overKey = ""
	case s.attach.overKey != key:
		s.attach.overKey, s.attach.overAt = key, now
	default:
		s.attach.ended, s.attach.overKey = key, ""
		s.attach.idleAsOf, s.attach.idleTold = s.attach.overAt, false
	}
}

// idleAtTerminal tells the dispatcher, until it has heard, that the session
// on Codex is idle at a person's terminal, where no hook of Codex's says
// so: once it was opened there, since Codex calls its first hook with the
// first turn, and after a turn a person interrupted, which calls none. The
// dispatcher has it headless, or busy, until then, and says of neither that
// a message waits for it (Unheard).
func (s *Supervisor) idleAtTerminal(ctx context.Context) {
	it, ok := s.D.(IdleTeller)
	s.mu.Lock()
	due, since := ok && !s.attach.idleTold && !s.attach.busy, s.attach.idleAsOf
	s.mu.Unlock()
	if !due {
		return
	}
	if err := it.PresentIdle(ctx, s.reply.Profile.Model, s.begun(), since); err != nil {
		s.logf("the session's idling at the terminal could not be told: %v", err)
		return
	}
	s.mu.Lock()
	s.attach.idleTold = true
	s.mu.Unlock()
}

// taken forgets what was done for messages that wait: none do.
func (a *attachState) taken() {
	a.queuedAt, a.typedAt, a.heldAt, a.told = time.Time{}, time.Time{}, time.Time{}, nil
	a.lineAt, a.lineFor, a.lines = time.Time{}, nil, 0
}

// queueAgain is how long after the last line queued for messages the next
// may be, where the turns begun with lines did not take them (the hook out
// of time, a dispatcher that answers its looks and not its takes): a
// codexTell, twice as long for each line, an hour at most. A turn is a
// model's work, and one that brings nothing is not repeated at every look.
func (a *attachState) queueAgain(messages []string) time.Duration {
	if slices.ContainsFunc(messages, func(m string) bool { return !slices.Contains(a.lineFor, m) }) {
		a.lines = 0 // a new message is not held back by one before it
	}
	if a.lines == 0 {
		return 0
	}
	return min(codexTell<<min(a.lines-1, 10), time.Hour)
}

// codexWaits starts a turn of the idle Codex at a person's terminal for the
// messages that wait for the session (ADR 0181): by a line queued in Codex,
// which its person need do nothing for and which changes nothing of what
// they type. Where that starts none (a conversation Codex has not begun or
// whose last turn was interrupted, a queue that failed, or a line not
// started within codexQueued), as before it: a line typed into its window
// where nobody is at it, at most once a codexTell, and a person at it told,
// once for each message.
func (s *Supervisor) codexWaits(ctx context.Context, ih Interactive, now time.Time) {
	u, ok := s.D.(Unheard)
	w, wok := ih.(Waker)
	if !ok || !wok {
		return
	}
	waits, err := u.Unheard(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	if len(waits.Messages) == 0 {
		s.attach.taken()
	}
	busy, gen, id := s.attach.busy, s.attach.busyGen, s.conversation
	queuedAt, typedAt, heldAt := s.attach.queuedAt, s.attach.typedAt, s.attach.heldAt
	fresh := message.Unheard{}
	for i, m := range waits.Messages {
		if !s.attach.told[m] {
			fresh.Messages = append(fresh.Messages, m)
			if i < len(waits.From) {
				fresh.From = append(fresh.From, waits.From[i])
			}
		}
	}
	s.mu.Unlock()
	if len(waits.Messages) == 0 || busy {
		return
	}
	line := message.WakeLine(waits.From)
	if q, ok := ih.(Queuer); ok && id != "" && queuedAt.IsZero() && now.Sub(typedAt) >= codexTell && !s.codexInterrupted(id) {
		s.mu.Lock()
		early := now.Sub(s.attach.lineAt) < s.attach.queueAgain(waits.Messages)
		if !early {
			s.attach.lines++
			s.attach.lineAt, s.attach.lineFor = now, waits.Messages
		}
		s.mu.Unlock()
		if early {
			return
		}
		err := q.Queue(ctx, id, line)
		s.mu.Lock()
		if s.attach.busyGen == gen { // else a turn began meanwhile
			s.attach.queuedAt = now
			if err != nil {
				s.attach.queuedAt = now.Add(-codexQueued)
			}
		}
		s.mu.Unlock()
		if err == nil {
			s.logf("a message waits for the session, idle at the terminal: a line was queued in Codex, which starts a turn with it")
			return
		}
		s.logf("a message waits for the session, idle at the terminal, and no line could be queued in Codex: %v", err)
		queuedAt = now.Add(-codexQueued)
	}
	if !queuedAt.IsZero() && now.Sub(queuedAt) < codexQueued {
		return // Codex starts it at its next look
	}
	if now.Sub(typedAt) < codexTell {
		// A line typed lately whose turn did not take what waits (its
		// hook out of time): not one every look.
		return
	}
	tell := ""
	if len(fresh.Messages) > 0 {
		tell = message.WakeTell(fresh.From)
	}
	code, out := w.Wake(line, tell)
	switch code {
	case 0:
		s.mu.Lock()
		s.attach.typedAt = now
		s.mu.Unlock()
		s.logf("a message waits for the session, idle at the terminal: a line was typed into its window")
	case 4:
		if tell != "" {
			s.mu.Lock()
			if s.attach.told == nil {
				s.attach.told = map[string]bool{}
			}
			for _, m := range fresh.Messages {
				s.attach.told[m] = true
			}
			s.mu.Unlock()
			s.logf("a message waits for the session, idle at the terminal, and a person is at its window: told there, once")
		}
	default:
		// Said once a while: it is looked at again every codexLook.
		if now.Sub(heldAt) >= codexTell {
			s.mu.Lock()
			s.attach.heldAt = now
			s.mu.Unlock()
			s.logf("a message waits for the session, idle at the terminal, and nothing was typed (%d): %s", code, out)
		}
	}
}

// codexEndedAt is when the last turn of the session's conversation ended,
// by its record; else now.
func (s *Supervisor) codexEndedAt(now time.Time) time.Time {
	if f, err := harness.FindCodexConversation(s.codexHome(), s.conversation); err == nil && f.File != "" {
		if at := harness.CodexTurnEndedAt(f.File); !at.IsZero() {
			return at
		}
	}
	return now
}

// codexInterrupted says the last turn of the session's conversation was
// interrupted (harness.CodexInterrupted).
func (s *Supervisor) codexInterrupted(id string) bool {
	f, err := harness.FindCodexConversation(s.codexHome(), id)
	return err == nil && f.File != "" && harness.CodexInterrupted(f.File)
}
