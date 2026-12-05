package message

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"carman/internal/dispatch"
)

// A session's harness can change the session's model by itself: where the
// model asked for is not to be had, where it needs usage credits the
// account has no consent for, where a request was refused and is run
// again on another. It writes an entry of its own into the conversation's
// record each time, and the session's hook reads those entries as the
// record grows and tells the dispatcher (ADR 0092).
// Only the harness's entries are told: a person's /model is theirs.

const (
	// TypeModelSwitched: a session's harness changed its model by itself
	// (subject the session's id; data a SwitchRecord).
	TypeModelSwitched = "session.model.switched"
	// TypeModelBack: the session's main conversation is answered by the
	// model it was moved off again.
	TypeModelBack = "session.model.back"
	// TypeModelSettled: the session is no longer said to be on another
	// model than it asked for, though the model it asked for has not
	// answered again: another model was chosen for it, or the owner went
	// to it and has seen it (data: how).
	TypeModelSettled = "session.model.settled"
)

// How many switches the owner is told of in a day: for one session, and
// for all the sessions of one agent. What a pod says of its sessions is
// its own word, and a model that is not to be had for a day falls back
// at every turn: the record has them all, the owner hears of the first.
const (
	TellsASession = 3
	TellsAnAgent  = 12
)

// The harness's entries, by their subtype.
const (
	SwitchFallback = "model_fallback"         // the model was not to be had; for the turn
	SwitchConsent  = "model_consent_fallback" // the model needs usage credits; for the session
	SwitchRefusal  = "model_refusal_fallback" // a refused request run again on another
)

// ModelSwitch is one change of model by a harness, as its entry said it.
type ModelSwitch struct {
	// Entry is the entry's own id in the conversation's record: a switch
	// is told once by it.
	Entry string `json:"entry,omitempty"`
	// Kind is the entry's subtype; Why what it gives as the cause: the
	// trigger (model_not_found, permission_denied, overloaded,
	// server_error, last_resort, model_blocked, refusal) or, at usage
	// credits, how the question was answered (consent, switch_default,
	// cancelled).
	Kind string `json:"kind"`
	Why  string `json:"why,omitempty"`
	From string `json:"from"`
	To   string `json:"to"`
	// Words is the line the harness showed.
	Words string `json:"words,omitempty"`
	// Default says the harness made the other model its default too.
	Default bool `json:"default,omitempty"`
	// Local says it was for one request and the session stayed on its
	// model (a refused request run again elsewhere).
	Local bool      `json:"local,omitempty"`
	At    time.Time `json:"at"`
}

// SwitchRecord is a switch as recorded: whose session it is of.
type SwitchRecord struct {
	Session string `json:"session"`
	Name    string `json:"name,omitempty"`
	Agent   string `json:"agent"`
	Pod     string `json:"pod,omitempty"`
	// Mode is how the session runs: interactive, or headless (a job's
	// run, whose own record says the same of the run).
	Mode string `json:"mode,omitempty"`
	// By is who changed the model: always the harness. A person's change
	// is not recorded.
	By string `json:"by"`
	// Tell says the owner is to be told of this one: it put a session that
	// was on its model onto another. Quiet says why not, where not: the
	// session was off its model already, it is a job's, the request alone
	// was moved, or the day's telling is used up.
	Tell  bool   `json:"tell,omitempty"`
	Quiet string `json:"quiet,omitempty"`
	ModelSwitch
}

// ModelReport is what a session's hook says it found in what its
// conversation's record gained since it last looked.
type ModelReport struct {
	Session string `json:"session"`
	// Switches are the harness's entries, in their order.
	Switches []ModelSwitch `json:"switches,omitempty"`
	// Model is the model that last answered the main conversation after
	// the last of them; empty where nothing did.
	Model string `json:"model,omitempty"`
}

// MostSwitches is how many switches one report may carry.
const MostSwitches = 20

// modelName is a model's name as a harness said it, kept to a word of
// modest length: a name of a kind the dispatcher has not met (a
// provider's own) is taken as said, not refused.
func modelName(m string) string {
	m = strings.Join(strings.Fields(m), "")
	if len(m) > 128 {
		m = m[:128]
	}
	return m
}

var entryWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var dated = regexp.MustCompile(`^-[0-9]{8}$`)

// SameModel says two names are of one model: the same, or one the other
// with a date of eight digits after it; what stands in brackets after a
// name (a context window) is left out.
func SameModel(a, b string) bool {
	plain := func(m string) string {
		if i := strings.IndexByte(m, '['); i >= 0 {
			m = m[:i]
		}
		return strings.TrimSpace(m)
	}
	a, b = plain(a), plain(b)
	switch {
	case a == "" || b == "":
		return false
	case a == b:
		return true
	}
	return (strings.HasPrefix(a, b) && dated.MatchString(a[len(b):])) || (strings.HasPrefix(b, a) && dated.MatchString(b[len(a):]))
}

// Says is the switch in a line: for a list.
func (w *ModelSwitch) Says() string {
	if w == nil {
		return ""
	}
	out := fmt.Sprintf("asked for %s, on %s since %s", w.From, w.To, w.At.UTC().Format("2006-01-02 15:04 UTC"))
	if why := w.cause(); why != "" {
		out += " (" + why + ")"
	}
	return out
}

// cause is why the harness says it changed the model, in plain words.
func (w *ModelSwitch) cause() string {
	switch w.Kind {
	case SwitchConsent:
		return "the model needs usage credits on this account"
	case SwitchRefusal:
		return "a request was refused and run again"
	}
	switch w.Why {
	case "model_not_found":
		return "the model is retired or not known"
	case "permission_denied":
		return "the account may not use the model"
	case "overloaded":
		return "the model was overloaded"
	case "server_error":
		return "the model's API failed"
	case "last_resort":
		return "the model's API refused the request"
	case "model_blocked":
		return "the model is switched off"
	}
	return said(w.Why)
}

// ModelReported takes what a session's hook found in its conversation's
// record. Each switch is recorded once, by its entry. One that puts a
// session that was on its model onto another sets a mark on the session's
// record and is the one the owner is told of; those that follow while the
// mark is there are recorded, change what the mark says the session is on,
// and neither tell him again nor move the time the mark was set. The mark
// is taken off when the model first asked for answers the main
// conversation again, or another model than either does (somebody chose).
// What is not fit to be recorded (an entry of no kind a harness writes,
// one that names no model) is left out, not refused: the rest is taken.
func (s *Service) ModelReported(ctx context.Context, c Caller, r ModelReport) error {
	if c.Owner || c.Meter {
		return fmt.Errorf("%w: a session's own pod, or the owner's machine, says what its harness did", ErrForbidden)
	}
	if !sessionWord(r.Session) || r.Session == "" {
		return fmt.Errorf("%w: say which session", ErrInvalid)
	}
	if len(r.Switches) > MostSwitches {
		r.Switches = r.Switches[len(r.Switches)-MostSwitches:]
	}
	r.Model = modelName(r.Model)
	x, ok, err := s.Store.GetSession(ctx, r.Session)
	if err != nil {
		return err
	}
	if !ok || x.Agent != c.Agent || (!c.Host && x.PodUID != c.PodUID) {
		return fmt.Errorf("%w: not a session of this pod", ErrForbidden)
	}
	now := s.now().UTC()
	// The entries told before (a hook that was not answered tells them
	// again), and how often the owner was told of this session in a day.
	known, told := map[string]bool{}, 0
	recs, err := s.Store.OfTypeAbout(ctx, TypeModelSwitched, x.ID)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		var w SwitchRecord
		if json.Unmarshal(rec.Data, &w) != nil {
			continue
		}
		known[w.Entry] = true
		if w.Tell && now.Sub(rec.Time) < 24*time.Hour {
			told++
		}
	}
	// And of all its agent's sessions.
	agentTold := 0
	if last, err := s.Store.Last(ctx, TypeModelSwitched, 500); err == nil {
		for _, rec := range last {
			var w SwitchRecord
			if json.Unmarshal(rec.Data, &w) == nil && w.Tell && w.Agent == x.Agent && now.Sub(rec.Time) < 24*time.Hour {
				agentTold++
			}
		}
	}
	mark, changed := x.Switched, false
	var fresh []SwitchRecord
	elsewhere := map[string]bool{} // where a request alone was run again
	for _, w := range r.Switches {
		w.From, w.To, w.Why, w.Words = modelName(w.From), modelName(w.To), said(w.Why), said(w.Words)
		if (w.Kind != SwitchFallback && w.Kind != SwitchConsent && w.Kind != SwitchRefusal) || w.From == "" || w.To == "" {
			continue
		}
		// When it happened is the entry's own word: not ahead of the clock.
		if w.At.IsZero() || w.At.After(now) {
			w.At = now
		}
		if !entryWord.MatchString(w.Entry) {
			// An entry with no id of its own, or one that is no word: told
			// once by what it says.
			w.Entry = fmt.Sprintf("at-%s-%x", w.At.Format("20060102T150405.000000000"), fnv32(w.Entry+w.Kind+w.From+w.To))
		}
		if w.Local {
			elsewhere[w.To] = true
		}
		if known[w.Entry] {
			continue
		}
		known[w.Entry] = true
		rec := SwitchRecord{Session: x.ID, Name: x.Name, Agent: x.Agent, Pod: x.Pod, Mode: x.Kind, By: "harness", ModelSwitch: w}
		switch {
		case w.Local:
			rec.Quiet = "one request was run again on another model; the session stayed on its own"
		case x.Kind == "headless":
			rec.Quiet = "a job's session: its run's own record says which model answered it"
		case mark != nil:
			// Off its model already: where it is now is kept, and since
			// when it has been off, and what it first asked for.
			rec.Quiet = "the session was off its model already, since " + mark.At.UTC().Format("2006-01-02 15:04 UTC")
			moved := w
			moved.From, moved.At = mark.From, mark.At
			mark, changed = &moved, true
		default:
			moved := w
			mark, changed = &moved, true
			switch {
			case told >= TellsASession:
				rec.Quiet = fmt.Sprintf("the owner was told of this session %d times in a day already", told)
			case agentTold >= TellsAnAgent:
				rec.Quiet = fmt.Sprintf("the owner was told of this agent's sessions %d times in a day already", agentTold)
			default:
				rec.Tell = true
				told++
				agentTold++
			}
		}
		fresh = append(fresh, rec)
	}
	if mark != nil && r.Model != "" && !elsewhere[r.Model] {
		typ, how := "", ""
		switch {
		case SameModel(r.Model, mark.From):
			typ = TypeModelBack
		case !SameModel(r.Model, mark.To):
			typ, how = TypeModelSettled, "another model answers it than the one it asked for and the one its harness moved it to: somebody chose"
		}
		if typ != "" {
			if err := s.settled(ctx, x, mark, typ, how, r.Model); err != nil {
				return err
			}
			mark, changed = nil, true
		}
	}
	// The mark before the record of the switch, which is what tells the
	// owner: if either fails the hook says it all again, and neither is
	// done twice.
	// Which model answers it, as its hook says when that changes: not the
	// model a request alone was run again on.
	answers := x.Model
	if r.Model != "" && !elsewhere[r.Model] {
		answers = r.Model
	}
	// And which it started on: what its harness first asked for since its
	// start, which is what a switch says it was moved off, where the first
	// word since the start is a switch, and else the first model that
	// answered.
	started := x.ModelAtStart
	if started == "" {
		for _, rec := range fresh {
			if !rec.Local {
				started = rec.From
				break
			}
		}
		if started == "" && r.Model != "" && !elsewhere[r.Model] {
			started = r.Model
		}
	}
	if changed || answers != x.Model || started != x.ModelAtStart {
		// On the record as it is now: what the session's harness has said
		// since it was read above stays.
		to := mark
		if _, _, err := s.Store.AmendSession(ctx, x.ID, func(y *Session) { y.Switched, y.Model, y.ModelAtStart = to, answers, started }); err != nil {
			return err
		}
	}
	for _, rec := range fresh {
		data, _ := json.Marshal(rec)
		if _, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeModelSwitched + "/" + x.ID + "/" + rec.Entry,
			Type: TypeModelSwitched, Source: Source, Subject: x.ID, Time: now, Data: data}); err != nil {
			return err
		}
	}
	return nil
}

// settled records that a session is no longer said to be off its model:
// back on it, or settled otherwise (how).
func (s *Service) settled(ctx context.Context, x Session, mark *ModelSwitch, typ, how, model string) error {
	now := s.now().UTC()
	data, _ := json.Marshal(map[string]any{"session": x.ID, "name": x.Name, "agent": x.Agent, "model": model,
		"asked": mark.From, "was_on": mark.To, "since": mark.At, "how": how})
	return s.Store.Emit(ctx, dispatch.Event{ID: typ + "/" + x.ID + "/" + now.Format(time.RFC3339Nano),
		Type: typ, Source: Source, Subject: x.ID, Data: data})
}

// seenSwitched takes the mark off a session the owner has gone to: he has
// seen which model it is on, and the lists say no more of it.
func (s *Service) seenSwitched(ctx context.Context, x Session) error {
	if x.Switched == nil {
		return nil
	}
	if err := s.settled(ctx, x, x.Switched, TypeModelSettled, "the owner went to it", ""); err != nil {
		return err
	}
	_, _, err := s.Store.AmendSession(ctx, x.ID, func(y *Session) { y.Switched = nil })
	return err
}

func fnv32(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}

// ModelWords says, for a session's line, which model it started on and
// which answered it last, as far as its hook has said: nothing where it
// has said nothing.
func ModelWords(started, answers string) string {
	switch {
	case answers == "" && started == "":
		return ""
	case answers == "":
		return "started on " + started
	case started == "":
		return "answered by " + answers
	case SameModel(started, answers):
		return "on " + answers + " since its start"
	}
	return "started on " + started + ", answered by " + answers
}
