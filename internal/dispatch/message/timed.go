package message

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
)

// A message at a time (ADR 0074): a sender asks the
// dispatcher for a message to be sent later, to itself or to anyone it may
// write to. What was asked is an event, so it outlasts the dispatcher; at
// its time it is sent as the sender would send it then.

const (
	// TypeTimed: a message was asked for at a time. ID message.timed/ID.
	TypeTimed = "message.timed"
	// TypeTimedDone: what became of it, once: sent, cancelled or refused.
	// ID message.timed.done/ID.
	TypeTimedDone = "message.timed.done"

	// TimedAhead is how far ahead a message may be asked for.
	TimedAhead = 7 * 24 * time.Hour
	// TimedPending is how many one agent's sessions together, the owner's
	// machine's, or the owner may have waiting for their time.
	TimedPending = 20
	// TimedGiveUp is how long sending one may fail (the store, the
	// cluster) before it is given up, refused, and its sender told.
	TimedGiveUp = time.Hour

	timedMark = "messages.timed"
)

func init() { Types = append(Types, TypeTimed, TypeTimedDone) }

// Timed is a message asked for at a time.
type Timed struct {
	ID    string    `json:"id"`
	From  string    `json:"from"`
	To    string    `json:"to"`    // as resolved when asked
	Given string    `json:"given"` // as the sender wrote it: resolved again at the time
	Body  string    `json:"body"`
	Asked time.Time `json:"asked"`
	At    time.Time `json:"at"`
	// The sender, to send as at the time.
	Owner           bool   `json:"owner,omitempty"`
	Host            bool   `json:"host,omitempty"`
	Agent           string `json:"agent,omitempty"`
	Pod             string `json:"pod,omitempty"`
	PodUID          string `json:"pod_uid,omitempty"`
	Session         string `json:"session,omitempty"`
	AgainAfterLimit bool   `json:"again_after_limit,omitempty"`
	Kind            string `json:"kind,omitempty"`
	// Root is the request of its sender's turn when it asked for it (ADR
	// 0127), which the message carries when it is sent.
	Root *Request `json:"root,omitempty"`
}

// asker is who proved themselves when it was asked for: the owner, or an
// agent (the owner's machine is one). The limit on how many wait is theirs,
// whatever session they named.
func (t Timed) asker() string {
	if t.Owner {
		return Owner
	}
	return AgentAddress(t.Agent)
}

// TimedDone is what became of a message asked for at a time.
type TimedDone struct {
	How     string `json:"how"` // sent, cancelled, refused
	Message string `json:"message,omitempty"`
	Why     string `json:"why,omitempty"`
	By      string `json:"by,omitempty"` // who cancelled it
}

// timing keeps sending and cancelling one message apart, and remembers
// which are done.
type timing struct {
	mu      sync.Mutex
	done    map[string]bool
	sending map[string]bool // being sent now: not to be cancelled
	// failing: since when sending one has failed, in this dispatcher.
	failing map[string]time.Time
}

var (
	clockRe = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)
	stamps  = []string{time.RFC3339, "2006-01-02T15:04Z", "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"}
)

// ParseAt reads a time a sender wrote: a clock time in UTC (15:40, the
// next time it is that), a date and time in UTC (2006-01-02T15:04Z), or how
// long from now (90m, 1h30m).
func ParseAt(text string, now time.Time) (time.Time, error) {
	now = now.UTC()
	t := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(text), " UTC"), "Z")
	if m := clockRe.FindStringSubmatch(t); m != nil {
		var h, min int
		fmt.Sscanf(m[1]+" "+m[2], "%d %d", &h, &min)
		at := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, time.UTC)
		// The minute that is now is today's: sent at once.
		if at.Before(now.Truncate(time.Minute)) {
			at = at.Add(24 * time.Hour)
		}
		return at, nil
	}
	if d, err := time.ParseDuration(strings.TrimPrefix(t, "+")); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("%w: %q is in the past", ErrInvalid, text)
		}
		return now.Add(d), nil
	}
	for _, layout := range stamps {
		if at, err := time.Parse(layout, strings.TrimSpace(text)); err == nil {
			return at.UTC(), nil
		}
		if at, err := time.Parse(layout, t); err == nil {
			return at.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%w: %q is not a time: write a clock time in UTC (15:40), a date and time in UTC (2026-01-02T15:04Z), or how long from now (90m, 1h30m)", ErrInvalid, text)
}

// SendAt records a message to be sent at a time, as the caller. The
// addressee and the right to write to it are looked at now, so that a
// mistake is said at once, and again at the time, when they decide.
func (s *Service) SendAt(ctx context.Context, c Caller, session, given, body, at string, o SendOptions) (Result, error) {
	if strings.TrimSpace(body) == "" {
		return Result{}, fmt.Errorf("%w: a message needs a body", ErrInvalid)
	}
	if len(body) > 64<<10 {
		return Result{}, fmt.Errorf("%w: a message is at most 64 KiB; put more in a file or a repository and send where it is", ErrInvalid)
	}
	now := s.now().UTC()
	when, err := ParseAt(at, now)
	if err != nil {
		return Result{}, err
	}
	if when.Before(now.Add(-time.Minute)) {
		return Result{}, fmt.Errorf("%w: %s is in the past", ErrInvalid, when.Format("2006-01-02 15:04 UTC"))
	}
	if when.After(now.Add(TimedAhead)) {
		return Result{}, fmt.Errorf("%w: %s is more than %d days from now, the furthest a message can be asked for", ErrInvalid, when.Format("2006-01-02 15:04 UTC"), int(TimedAhead.Hours()/24))
	}
	if c.Host && session == "" {
		return Result{}, fmt.Errorf("%w: say which session sends this (--session ID, or DISPATCHER_SESSION)", ErrInvalid)
	}
	if !c.Owner {
		_, known, err := s.Act(ctx, c, session)
		if err != nil {
			return Result{}, err
		}
		if session != "" && !known {
			// A message at a time is sent as a session the dispatcher has
			// heard from, not as any name a caller writes.
			return Result{}, fmt.Errorf("%w: the dispatcher knows no session %s of yours to send as", ErrInvalid, short(session))
		}
	}
	t := Timed{ID: newID(), From: from(c, session), Given: given, Body: body, Asked: now, At: when,
		Owner: c.Owner, Host: c.Host, Agent: c.Agent, Pod: c.Pod, PodUID: c.PodUID, Session: session, AgainAfterLimit: o.AgainAfterLimit, Kind: o.Kind}
	if !c.Owner {
		// The request it carries is its sender's turn's now, when it is
		// asked for, not when it is sent (ADR 0127).
		r := s.RequestOf(ctx, c, session)
		t.Root = &r
	}
	if t.To, err = s.Resolve(ctx, given); err != nil {
		return Result{}, err
	}
	if why := s.attendedRule(c, t.To); why != "" {
		return Result{}, fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	if !c.Owner {
		target, err := s.targetAgent(ctx, t.To)
		if err != nil {
			return Result{}, err
		}
		if !s.mayWrite(c.Agent, target) {
			return Result{}, fmt.Errorf("%w: %s", ErrForbidden, s.refusal(c.Agent, target))
		}
		// What it would start is looked at now too (ADR 0117), and again
		// when it is sent.
		if why, err := s.startRule(ctx, c, t.To, ""); err != nil {
			return Result{}, err
		} else if why != "" {
			return Result{}, fmt.Errorf("%w: %s", ErrForbidden, why)
		}
	}
	pending, err := s.pendingTimed(ctx)
	if err != nil {
		return Result{}, err
	}
	n := 0
	for _, p := range pending {
		if p.asker() == t.asker() {
			n++
		}
	}
	if n >= TimedPending {
		return Result{}, fmt.Errorf("%w: %d messages of %s already wait for their time, the most there may be; cancel one (dispatcher timed cancel ID) or wait", ErrInvalid, n, t.asker())
	}
	data, _ := json.Marshal(t)
	if err := s.Store.Emit(ctx, dispatch.Event{ID: TypeTimed + "/" + t.ID, Type: TypeTimed, Source: Source, Subject: t.ID, Data: data}); err != nil {
		return Result{}, err
	}
	return Result{ID: t.ID, To: t.To, State: "timed",
		Detail: fmt.Sprintf("to be sent to %s at %s (in %s); `dispatcher timed` lists what waits for its time, `dispatcher timed cancel %s` cancels this", t.To, when.Format("2006-01-02 15:04:05 UTC"), when.Sub(now).Round(time.Second), t.ID)}, nil
}

// timedDone says what became of a message asked for at a time, if anything.
func (s *Service) timedDone(ctx context.Context, id string) (bool, error) {
	if s.timed.done[id] {
		return true, nil
	}
	recs, err := s.Store.OfTypeAbout(ctx, TypeTimedDone, id)
	if err != nil || len(recs) == 0 {
		return false, err
	}
	if s.timed.done == nil {
		s.timed.done = map[string]bool{}
	}
	s.timed.done[id] = true
	return true, nil
}

// pendingTimed are the messages that wait for their time, oldest first. The
// mark is moved past those at the front that are done.
func (s *Service) pendingTimed(ctx context.Context) ([]Timed, error) {
	s.timed.mu.Lock()
	defer s.timed.mu.Unlock()
	var p struct {
		Seq int64 `json:"seq"`
	}
	if _, err := s.Store.Mark(ctx, timedMark, &p); err != nil {
		return nil, err
	}
	out := []Timed{}
	after, front := p.Seq, p.Seq
	for {
		recs, err := s.Store.EventsOfTypes(ctx, after, []string{TypeTimed}, 200)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			after = r.Seq
			var t Timed
			bad := json.Unmarshal(r.Data, &t) != nil
			done := bad
			if !bad {
				if done, err = s.timedDone(ctx, t.ID); err != nil {
					return nil, err
				}
			}
			if !done {
				out = append(out, t)
			} else if len(out) == 0 {
				front = r.Seq
			}
		}
		if len(recs) < 200 {
			break
		}
	}
	if front != p.Seq {
		p.Seq = front
		if err := s.Store.SetMark(ctx, timedMark, p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Timed lists the messages that wait for their time: the caller's own, or
// all of them for the owner.
func (s *Service) Timed(ctx context.Context, c Caller, session string) ([]Timed, error) {
	if !c.Owner {
		if _, _, err := s.Act(ctx, c, session); err != nil {
			return nil, err
		}
	}
	all, err := s.pendingTimed(ctx)
	if err != nil {
		return nil, err
	}
	out := []Timed{}
	for _, t := range all {
		if c.Owner || t.From == from(c, session) {
			out = append(out, t)
		}
	}
	return out, nil
}

// CancelTimed cancels a message that waits for its time: its sender may,
// and the owner.
func (s *Service) CancelTimed(ctx context.Context, c Caller, session, id string) (Timed, error) {
	if !c.Owner {
		if _, _, err := s.Act(ctx, c, session); err != nil {
			return Timed{}, err
		}
	}
	recs, err := s.Store.OfTypeAbout(ctx, TypeTimed, id)
	if err != nil {
		return Timed{}, err
	}
	var t Timed
	if len(recs) == 0 || json.Unmarshal(recs[0].Data, &t) != nil {
		return Timed{}, fmt.Errorf("%w: no message %s waits for a time", ErrUnknown, id)
	}
	if !c.Owner && t.From != from(c, session) {
		return Timed{}, fmt.Errorf("%w: message %s was asked for by %s", ErrForbidden, id, t.From)
	}
	s.timed.mu.Lock()
	defer s.timed.mu.Unlock()
	if s.timed.sending[t.ID] {
		return Timed{}, fmt.Errorf("%w: message %s no longer waits: it is being sent now", ErrInvalid, id)
	}
	claimed, err := s.finishTimed(ctx, t, TimedDone{How: "cancelled", By: from(c, session)})
	if err != nil {
		return Timed{}, err
	}
	if !claimed {
		return Timed{}, fmt.Errorf("%w: message %s no longer waits: it was sent or cancelled (dispatcher message %s)", ErrInvalid, id, id)
	}
	return t, nil
}

func (s *Service) finishTimed(ctx context.Context, t Timed, d TimedDone) (bool, error) {
	data, _ := json.Marshal(d)
	claimed, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeTimedDone + "/" + t.ID, Type: TypeTimedDone, Source: Source, Subject: t.ID, Data: data})
	if err == nil {
		if s.timed.done == nil {
			s.timed.done = map[string]bool{}
		}
		s.timed.done[t.ID] = true
		delete(s.timed.failing, t.ID)
	}
	return claimed, err
}

// SendDue sends each message whose time has come, as its sender would send
// it now: the addressee is resolved and the right to write to it judged at
// this moment. The message has the id it was asked for under, so one that
// was sent just before the dispatcher stopped is not sent twice. One that
// cannot be sent is told to whoever asked for it. One whose sending fails
// holds no other back: it is tried again at the next pass, and the
// failures are returned together.
func (s *Service) SendDue(ctx context.Context) error {
	pending, err := s.pendingTimed(ctx)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	var errs []error
	for _, t := range pending {
		if t.At.After(now) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if err := s.sendTimed(ctx, t, now); err != nil {
			errs = append(errs, fmt.Errorf("message %s: %w", t.ID, err))
		}
	}
	return errors.Join(errs...)
}

// sendTimed sends one. The lock is not held while it is sent, which may
// start a run: the message is marked as being sent, so that it is not
// cancelled meanwhile, and what became of it is recorded under the lock.
func (s *Service) sendTimed(ctx context.Context, t Timed, now time.Time) error {
	s.timed.mu.Lock()
	if done, err := s.timedDone(ctx, t.ID); err != nil || done || s.timed.sending[t.ID] {
		if done {
			delete(s.timed.failing, t.ID)
		}
		s.timed.mu.Unlock()
		return err
	}
	if s.timed.sending == nil {
		s.timed.sending = map[string]bool{}
	}
	s.timed.sending[t.ID] = true
	s.timed.mu.Unlock()
	d, err := s.sendTimedNow(ctx, t, now)
	s.timed.mu.Lock()
	defer s.timed.mu.Unlock()
	delete(s.timed.sending, t.ID)
	if err != nil {
		// The store, or the cluster: tried again at the next pass, until
		// it has failed for TimedGiveUp.
		if s.timed.failing == nil {
			s.timed.failing = map[string]time.Time{}
		}
		since, ok := s.timed.failing[t.ID]
		if !ok {
			s.timed.failing[t.ID] = now
			return err
		}
		if now.Sub(since) < TimedGiveUp {
			return err
		}
		d = TimedDone{How: "refused", Why: fmt.Sprintf("sending it failed from %s to %s: %v", since.Format("2006-01-02 15:04 UTC"), now.Format("2006-01-02 15:04 UTC"), err)}
		// Recorded sent on this last try, its routing failing after: it
		// is sent, and the router routes it again.
		if _, sent, serr := s.message(ctx, t.ID); serr != nil {
			return errors.Join(err, serr)
		} else if sent {
			d = TimedDone{How: "sent", Message: t.ID}
		}
	}
	claimed, err := s.finishTimed(ctx, t, d)
	if err != nil || !claimed || d.How != "refused" {
		return err
	}
	return s.tellNotSent(ctx, t, d.Why, now)
}

// sendTimedNow sends it, or finds it sent, and says what became of it.
func (s *Service) sendTimedNow(ctx context.Context, t Timed, now time.Time) (TimedDone, error) {
	if _, sent, err := s.message(ctx, t.ID); err != nil {
		return TimedDone{}, err
	} else if sent {
		return TimedDone{How: "sent", Message: t.ID}, nil
	}
	c := Caller{Owner: t.Owner, Host: t.Host, Agent: t.Agent, Pod: t.Pod, PodUID: t.PodUID}
	if !c.Owner && !c.Host && t.Session != "" {
		// The sender proved who it was when it asked, and is not asked to
		// again (send's act); its session may be in another pod of its
		// agent by now, which the message names, or in none.
		if x, ok, err := s.Store.GetSession(ctx, t.Session); err != nil {
			return TimedDone{}, err
		} else if ok && x.Agent == c.Agent && x.PodUID != "" {
			c.Pod, c.PodUID = x.Pod, x.PodUID
		}
	}
	note := fmt.Sprintf("Sent at the time its sender asked for: asked at %s for %s.", t.Asked.UTC().Format("2006-01-02 15:04 UTC"), t.At.UTC().Format("2006-01-02 15:04 UTC"))
	if late := now.Sub(t.At); late > 2*time.Minute {
		// The dispatcher was not running at its time, or could not send
		// it then.
		note += fmt.Sprintf(" It is %s late: it could not be sent at its time.", strings.TrimSuffix(late.Round(time.Minute).String(), "0s"))
	}
	res, err := s.send(ctx, c, t.Session, t.Given, note+"\n\n"+t.Body, "", false, SendOptions{AgainAfterLimit: t.AgainAfterLimit, Kind: t.Kind, id: t.ID, Root: t.Root, timed: true})
	switch {
	case err != nil && (errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrUnknown)):
		return TimedDone{How: "refused", Why: err.Error()}, nil
	case err != nil:
		return TimedDone{}, err
	case res.State == "refused":
		return TimedDone{How: "refused", Why: res.Detail}, nil
	}
	return TimedDone{How: "sent", Message: t.ID}, nil
}

// tellNotSent tells whoever asked for a message that it was not sent at
// its time, and why.
func (s *Service) tellNotSent(ctx context.Context, t Timed, why string, now time.Time) error {
	if t.Owner || t.From == "" {
		return nil // the owner sees it in the log (dispatcher message ID)
	}
	// Counted against the asker, as the timed message itself would be.
	m := Message{ID: newID(), From: Dispatcher, Agent: Dispatcher, To: t.From, CountsAs: t.From, Sent: now,
		Body: fmt.Sprintf("The message you asked at %s to have sent to %s at %s (%s) was not sent: %s\n\nIt began: %s",
			t.Asked.UTC().Format("15:04 UTC"), t.Given, t.At.UTC().Format("15:04 UTC"), t.ID, why, firstWords(t.Body, 200))}
	data, _ := json.Marshal(m)
	if err := s.Store.Emit(ctx, dispatch.Event{ID: TypeSent + "/" + m.ID, Type: TypeSent, Source: Source, Subject: m.ID, Data: data}); err != nil {
		return err
	}
	_, err := s.Route(ctx, m)
	return err
}

func firstWords(text string, n int) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > n {
		return string(r[:n]) + "…"
	}
	return text
}

// TimedStatus is a message asked for at a time and what became of it, for
// `dispatcher message ID`.
func (s *Service) TimedStatus(ctx context.Context, id string) (Timed, *TimedDone, bool, error) {
	recs, err := s.Store.OfTypeAbout(ctx, TypeTimed, id)
	var t Timed
	if err != nil || len(recs) == 0 || json.Unmarshal(recs[0].Data, &t) != nil {
		return Timed{}, nil, false, err
	}
	done, err := s.Store.OfTypeAbout(ctx, TypeTimedDone, id)
	if err != nil || len(done) == 0 {
		return t, nil, true, err
	}
	var d TimedDone
	_ = json.Unmarshal(done[0].Data, &d)
	return t, &d, true, nil
}
