package message

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"carman/internal/dispatch"
)

// Compaction at the limit (ADR 0088). Where an account is past a limit of
// its plan and answered all the same, on extra usage, the meter keeps a
// session with a large prompt there until its harness has compacted, so
// that the account it moves to writes a small prompt. The dispatcher is
// the way from the meter to the session's pod and back: it keeps, on the
// session's record, that a compaction is wanted, tells the pod's watcher,
// which types /compact into the session's window, hears from the
// harness's hook that it compacted, and tells the meter.
//
// The record is what keeps the asking to once: nothing is typed for a
// session whose record says it was asked, whatever restarted meanwhile.

// TypeSessionCompact is each step of it; subject the session's id, data a
// CompactRecord.
const TypeSessionCompact = "session.compact"

// The states a compaction goes through.
const (
	CompactWanted = "wanted" // the meter keeps the session to be compacted; nothing asked yet
	CompactTyped  = "typed"  // /compact was typed into its window (it runs at the end of a turn in flight)
	CompactTold   = "told"   // a person is at its window, and was told; nothing was typed
	CompactCannot = "cannot" // it cannot be asked: no window, not at a prompt, too late, not a standing session
	CompactWould  = "would"  // shadow: what would have been typed, and when
	CompactDone   = "done"   // its harness has compacted
	CompactLeft   = "left"   // the session moved as it was; if /compact was typed, it will run all the same
)

// Compaction is what is wanted of a session's harness, on its record.
type Compaction struct {
	// Account is the one it is to leave, Limit the limit that account is
	// past, Rest when that limit resets: together, the rest it is for.
	Account string `json:"account"`
	Limit   string `json:"limit"`
	Rest    int64  `json:"rest,omitempty"`
	// AskBy is until when asking is worth it: later, the prompt may be in
	// no cache, and a compaction would pay for all of it.
	AskBy  time.Time `json:"ask_by,omitzero"`
	Shadow bool      `json:"shadow,omitempty"`
	// Reason is why it is wanted, one of the reasons the dispatcher knows
	// (CompactAtLimit; none said is that one): it chooses the words.
	Reason string    `json:"reason,omitempty"`
	State  string    `json:"state"`
	Why    string    `json:"why,omitempty"`
	Wanted time.Time `json:"wanted"`
	Asked  time.Time `json:"asked,omitzero"`
	Done   time.Time `json:"done,omitzero"`
	// Left says the session moved before its harness had compacted.
	Left bool `json:"left,omitempty"`
}

// CompactRecord is a step as recorded.
type CompactRecord struct {
	Session string `json:"session"`
	Name    string `json:"name,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Pod     string `json:"pod,omitempty"`
	Compaction
}

// CompactAsk is one session of a pod whose harness is to be asked.
type CompactAsk struct {
	Session string    `json:"session"`
	Name    string    `json:"name,omitempty"`
	Account string    `json:"account"`
	Limit   string    `json:"limit"`
	AskBy   time.Time `json:"ask_by,omitzero"`
	Shadow  bool      `json:"shadow,omitempty"`
	// Words are what the watcher types after the harness's command, and
	// Tell what a person at the window is told when nothing is typed: the
	// dispatcher's own, by the reason (CompactWords).
	Words string `json:"words,omitempty"`
	Tell  string `json:"tell,omitempty"`
}

// CompactAtLimit is the reason of a compaction wanted because the
// session's account is past a limit and answers on usage credits.
const CompactAtLimit = "limit"

// CompactAtLine is the reason of a compaction wanted because the
// session's account is at its weekly line, short of the limit, and is
// used up for its sessions: they leave it before the API refuses it.
const CompactAtLine = "line"

// CompactWords are the words for a reason: what is typed after /compact
// (the harness takes it as what the summary is to keep; it also says, to
// whoever reads the window later, who typed it and why), and what a person
// at the window is told. They are written here and nowhere else: nothing a
// message, an event or a caller says is put into them, since the watcher
// types them into a session's window. A reason not known has none, and
// the watcher then types its own.
func CompactWords(reason string) (words, tell string) {
	switch reason {
	case "", CompactAtLimit:
		return "keep the open tasks, decisions, file paths and ids (typed by the platform's watcher, not by a person: this session's account is past a limit of its plan and is answered on paid usage credits, which pay for this compaction; the session moves to another account once it is done)",
			"This session's account is past a limit of its plan and is answered on paid usage credits. Type /compact now and it moves to another account small; otherwise it moves as it is at your next message."
	case CompactAtLine:
		return "keep the open tasks, decisions, file paths and ids (typed by the platform's watcher, not by a person: this session's account is nearly at its weekly limit and its sessions leave it before it is refused; the session moves to another account once this is done)",
			"This session's account is nearly at its weekly limit, and its sessions leave it before it is refused. Type /compact now and it moves to another account small; otherwise it moves as it is at your next message."
	}
	return "", ""
}

// MostTyped is the longest text the watcher types or shows, in bytes.
const MostTyped = 600

// Typable says whether a text that came over the wire may be typed into a
// session's window, or shown to a person there: not empty, MostTyped at
// most, valid UTF-8, one line, with no control character (a newline would
// send the line off and begin another), and nothing the terminal
// multiplexer that shows it reads as its own: no "#" (a format, which can
// run a command), no "%" (a time format, which can break the line), no
// "-" at the start (a flag). Nor a backslash at the end, which a prompt
// may take as the line going on.
func Typable(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return errors.New("empty")
	case len(s) > MostTyped:
		return fmt.Errorf("%d bytes, more than %d", len(s), MostTyped)
	case !utf8.ValidString(s):
		return errors.New("not valid UTF-8")
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.In(r, unicode.Cf) {
			return fmt.Errorf("a control character (%U)", r)
		}
		if r == '#' || r == '%' {
			return fmt.Errorf("a %q", string(r))
		}
	}
	switch t := strings.TrimSpace(s); {
	case strings.HasPrefix(t, "-"):
		return errors.New(`a "-" at the start`)
	case strings.HasSuffix(t, `\`):
		return errors.New("a backslash at the end")
	}
	return nil
}

func (s *Service) compactStep(ctx context.Context, x Session, key string) error {
	data, _ := json.Marshal(CompactRecord{Session: x.ID, Name: x.Name, Agent: x.Agent, Pod: x.Pod, Compaction: *x.Compact})
	return s.Store.Emit(ctx, dispatch.Event{ID: TypeSessionCompact + "/" + x.ID + "/" + key + "/" + s.now().UTC().Format(time.RFC3339Nano),
		Type: TypeSessionCompact, Source: Source, Subject: x.ID, Data: data})
}

// askable says a session's harness can be asked to compact: it has a
// window in a standing agent's pod, where the watcher types.
func (s *Service) askable(x Session) bool {
	return x.Kind == "interactive" && x.State != Ended && x.Pod != "" && x.PodUID != "" && !s.isPlace(x.Agent)
}

// Compactable are the sessions whose harness can be asked to compact.
func (s *Service) Compactable(ctx context.Context) ([]string, error) {
	all, err := s.Store.Sessions(ctx, "", s.now().Add(-s.keep()))
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, x := range all {
		if s.askable(x) {
			out = append(out, x.ID)
		}
	}
	return out, nil
}

// WantCompaction records that the meter keeps a session on an account to
// be compacted, and says what state that is in. For the same rest of the
// same account it changes nothing: a session is asked once. But a
// compaction the meter stopped waiting for before anything was asked (the
// session's agent was held by name meanwhile) is wanted anew.
func (s *Service) WantCompaction(ctx context.Context, session string, want Compaction) (string, error) {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil {
		return "", err
	}
	if !ok || !s.askable(x) {
		return CompactCannot, nil
	}
	if c := x.Compact; c != nil && c.Account == want.Account && c.Limit == want.Limit && c.Rest == want.Rest && !(c.Left && c.State == CompactWanted) {
		return c.State, nil
	}
	want.State, want.Wanted, want.Asked, want.Done, want.Left = CompactWanted, s.now().UTC(), time.Time{}, time.Time{}, false
	x.Compact = &want
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		return "", err
	}
	return CompactWanted, s.compactStep(ctx, x, CompactWanted)
}

// LeftUncompacted records that the meter moved a session, or let it be,
// without waiting longer for its harness to compact. Where /compact was
// typed already it cannot be taken back: it runs when the turn in flight
// ends, on the account the session is on by then.
func (s *Service) LeftUncompacted(ctx context.Context, session, why string) error {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil || !ok || x.Compact == nil || x.Compact.Left || x.Compact.State == CompactDone {
		return err
	}
	c := *x.Compact
	c.Left, c.Why = true, why
	if c.State == CompactTyped {
		c.Why = why + "; /compact was typed already and cannot be taken back: the compaction follows, on the account the session is on by then"
	}
	x.Compact = &c
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		return err
	}
	return s.compactStep(ctx, x, CompactLeft)
}

// compactsFor are the sessions of a pod whose harness is to be asked now.
func (s *Service) compactsFor(all []Session, c Caller) []CompactAsk {
	out := []CompactAsk{}
	for _, x := range all {
		if x.PodUID != c.PodUID || x.Compact == nil || x.Compact.State != CompactWanted || x.Compact.Left || !s.askable(x) {
			continue
		}
		ask := CompactAsk{Session: x.ID, Name: x.Name, Account: x.Compact.Account, Limit: x.Compact.Limit, AskBy: x.Compact.AskBy, Shadow: x.Compact.Shadow}
		ask.Words, ask.Tell = CompactWords(x.Compact.Reason)
		out = append(out, ask)
	}
	return out
}

// CompactAsked is the pod's watcher saying what became of asking a
// session's harness to compact: typed, told (a person is at its window),
// cannot, or would (shadow). Said once: a session that was asked is not
// asked again.
func (s *Service) CompactAsked(ctx context.Context, c Caller, session, state, why string) error {
	if err := s.podOnly(c); err != nil {
		return err
	}
	switch state {
	case CompactTyped, CompactTold, CompactCannot, CompactWould:
	default:
		return fmt.Errorf("%w: a compaction was typed, told, cannot or would", ErrInvalid)
	}
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil {
		return err
	}
	if !ok || x.Agent != c.Agent || x.PodUID != c.PodUID {
		return fmt.Errorf("%w: not a session of this pod", ErrForbidden)
	}
	if x.Compact == nil || x.Compact.State != CompactWanted {
		return nil // asked already, or nothing wanted any more
	}
	k := *x.Compact
	k.State, k.Why, k.Asked = state, why, s.now().UTC()
	x.Compact = &k
	if _, _, err := s.Store.PutSession(ctx, x); err != nil {
		return err
	}
	return s.compactStep(ctx, x, state)
}

// compacted takes the harness's word that it has compacted (its hook):
// whoever started it, the platform's line, a person, or the harness
// itself. It is the compaction that was wanted, if one was.
func (s *Service) compacted(x *Session) bool {
	if x.Compact == nil || x.Compact.State == CompactDone {
		return false
	}
	k := *x.Compact
	k.State, k.Done = CompactDone, s.now().UTC()
	x.Compact = &k
	return true
}

// CompactionOf says, for the meter, what became of the compaction wanted
// of a session: done, cannot, told, or nothing yet. A want nobody could
// act on in time is one that cannot be.
func (s *Service) CompactionOf(ctx context.Context, session string) (string, error) {
	x, ok, err := s.Store.GetSession(ctx, session)
	if err != nil {
		return "", err
	}
	if !ok || x.Compact == nil {
		return CompactCannot, nil
	}
	switch c := x.Compact; {
	case c.State == CompactDone, c.State == CompactCannot, c.State == CompactTold:
		return c.State, nil
	case c.State == CompactWould && x.State == Idle:
		// Shadow: what was typed would have run when the turn ended.
		return CompactDone, nil
	case c.State == CompactWanted && (!s.askable(x) || (!c.AskBy.IsZero() && s.now().After(c.AskBy))):
		return CompactCannot, nil
	}
	return "", nil
}
