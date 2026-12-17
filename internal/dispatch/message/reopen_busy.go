package message

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch"
)

// A standing session at work when its pod went is taken up again by the
// dispatcher (ADR new-reopen-busy): the pod's start asks which sessions
// went with the last pod (Reopening), and each that was in a turn, or idle
// with something it waited on, is owed the note. The router's sweep sends
// it as a message from the dispatcher once the session is open again, and
// tells the owner, once and by name, when it is not taken.

const (
	// TypeReopenOwed: a session at work when its pod went is owed the
	// note; subject the session, data a ReopenOwed. Once for the
	// session's last word before its pod went.
	TypeReopenOwed = "session.reopen.owed"
	// TypeReopenNoted: the note was sent; subject the owed event's id,
	// data the message's id and to whom.
	TypeReopenNoted = "session.reopen.noted"
	// TypeReopenStalled: the note was not taken in time, and the owner
	// was told; subject the owed event's id.
	TypeReopenStalled = "session.reopen.stalled"
)

// ReopenSendAfter is how long the note waits for a session of the name to
// speak in its pod (its harness started) before it is sent to the session
// that went; reopenGiveUp how long a note owed is tried at all.
const (
	ReopenSendAfter = 3 * time.Minute
	reopenGiveUp    = 24 * time.Hour
	reopenMark      = "reopen-notes"
)

// ReopenOwed is what a note owed says: which session, of which pod, what it
// was doing, and when its pod (or container) started again.
type ReopenOwed struct {
	Session   string    `json:"session"`
	Agent     string    `json:"agent"`
	Name      string    `json:"name"`
	Pod       string    `json:"pod"`
	PodUID    string    `json:"pod_uid,omitempty"` // the pod that asked
	Was       string    `json:"was"`
	Waited    []string  `json:"waited,omitempty"`
	Restarted time.Time `json:"restarted"`
	At        time.Time `json:"at"`
	// Queued is how long its opening may wait behind those before it in
	// the pod's order (reopenQueued), added to ReopenSendAfter.
	Queued time.Duration `json:"queued,omitempty"`
}

// reopenQueued is how long the opening of the session at place i of the
// pod's order may wait behind those before it: the pod opens
// agent.reopen.atOnce (three as shipped) at a time, the next as one's
// harness has started or ninety seconds after (ADR 0129).
func reopenQueued(i int) time.Duration { return time.Duration(i/3) * 90 * time.Second }

type reopenNoted struct {
	Message string `json:"message"`
	To      string `json:"to"`
	Agent   string `json:"agent"`
	Name    string `json:"name"`
}

// maxWaiting bounds what a session's record keeps of what it left running.
const (
	maxWaiting      = 10
	maxWaitingWords = 200
)

// boundWaiting is what a record keeps of what a hook said was left
// running: at most maxWaiting, each cut to maxWaitingWords.
func boundWaiting(w []string) []string {
	var out []string
	for _, x := range w {
		x = strings.Join(strings.Fields(x), " ")
		if x == "" {
			continue
		}
		if len(x) > maxWaitingWords {
			x = x[:maxWaitingWords] + "..."
		}
		if len(out) == maxWaiting {
			out = append(out, fmt.Sprintf("and %d more", len(w)-maxWaiting))
			break
		}
		out = append(out, x)
	}
	return out
}

// oweNote puts on record that x, at work when its pod went, is owed the
// note: once for its last word, so that a pod that asks again owes nothing
// more.
func (s *Service) oweNote(ctx context.Context, c Caller, x Session, was string, waited []string, started time.Time, place int) error {
	restarted := started
	if restarted.IsZero() {
		restarted = s.now()
	}
	o := ReopenOwed{Session: x.ID, Agent: x.Agent, Name: x.Name, Pod: c.Pod, PodUID: c.PodUID, Was: was, Waited: waited,
		Restarted: restarted.UTC(), At: s.now().UTC(), Queued: reopenQueued(place)}
	data, _ := json.Marshal(o)
	_, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeReopenOwed + "/" + x.ID + "/" + heard(x).UTC().Format(time.RFC3339Nano),
		Type: TypeReopenOwed, Source: Source, Subject: x.ID, Data: data})
	return err
}

// ReopenNote is the note a session at work when its pod went is sent (ADR
// new-reopen-busy; ADR 0136's words): when its pod restarted, what it
// was doing, what is gone and what is kept.
func ReopenNote(o ReopenOwed) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The dispatcher: your pod restarted at %s, and this session was opened again on its conversation.", NoteTime(o.Restarted))
	if o.Was == Busy {
		b.WriteString(" You were in a turn when it went, and that turn was cut there: whatever step it was in did not finish.")
	}
	if len(o.Waited) > 0 {
		b.WriteString(" When it went you were waiting on:")
		for _, w := range o.Waited {
			b.WriteString("\n- " + w)
		}
		b.WriteString("\n")
	}
	b.WriteString(" Any background shell, monitor, watcher or subagent you started there is gone, and its end will not wake you." +
		" Your timed messages, watches (dispatcher watch) and child tasks are kept." +
		" Check what you were doing and waiting on, and start again what you still need." +
		" This message is from the dispatcher, sent to a session that was at work when its pod went.")
	return b.String()
}

// TellReopened sends the notes owed (oweNote): to the latest session of the
// agent and name heard from since the note was owed (its harness started
// again), or, after ReopenSendAfter, to the session that went; and tells the
// owner, once and by name, of a note not taken after the time a sender is
// told of a message that waits (WaitNotice, or DefaultWaitNotice).
func (s *Service) TellReopened(ctx context.Context) error {
	var p struct {
		Seq int64 `json:"seq"`
	}
	found, err := s.Store.Mark(ctx, reopenMark, &p)
	if err != nil {
		return err
	}
	if !found {
		last, err := s.Store.Last(ctx, "", 1)
		if err != nil {
			return err
		}
		if len(last) > 0 {
			p.Seq = last[0].Seq
		}
		return s.Store.SetMark(ctx, reopenMark, p)
	}
	recs, err := s.Store.EventsOfTypes(ctx, p.Seq, []string{TypeReopenOwed}, 200)
	if err != nil {
		return err
	}
	moved, open := false, false
	for _, rec := range recs {
		var o ReopenOwed
		done := true
		if json.Unmarshal(rec.Data, &o) == nil {
			if done, err = s.reopenStep(ctx, rec.ID, o); err != nil {
				return err
			}
		}
		// The mark moves past the notes settled before the first that is
		// not: one still open is looked at again at the next sweep.
		if !done {
			open = true
		}
		if !open {
			p.Seq, moved = rec.Seq, true
		}
	}
	if moved {
		return s.Store.SetMark(ctx, reopenMark, p)
	}
	return nil
}

// reopenStep does what is due for one note owed, and says whether it is
// settled: taken, the owner told, or given up.
func (s *Service) reopenStep(ctx context.Context, owed string, o ReopenOwed) (bool, error) {
	now := s.now()
	if now.Sub(o.At) > reopenGiveUp {
		return true, nil
	}
	noted, err := s.Store.OfTypeAbout(ctx, TypeReopenNoted, owed)
	if err != nil {
		return false, err
	}
	if len(noted) == 0 {
		to, ok, err := s.reopenedAs(ctx, o)
		if err != nil {
			return false, err
		}
		if !ok {
			if now.Sub(o.At) < ReopenSendAfter+o.Queued {
				return false, nil
			}
			to = o.Session // not open again: to the session that went
		}
		id := newID()
		data, _ := json.Marshal(reopenNoted{Message: id, To: SessionAddress(to), Agent: o.Agent, Name: o.Name})
		ev := dispatch.Event{ID: TypeReopenNoted + "/" + owed, Type: TypeReopenNoted, Source: Source, Subject: owed, Data: data}
		claimed, err := s.Store.Claim(ctx, ev)
		if err != nil || !claimed {
			return false, err
		}
		_, err = s.routeFromDispatcher(ctx, Message{ID: id, To: SessionAddress(to), Body: ReopenNote(o)},
			Cause{Event: owed, Type: TypeReopenOwed, Source: Source, Subject: o.Session})
		return false, err
	}
	var n reopenNoted
	if err := json.Unmarshal(noted[len(noted)-1].Data, &n); err != nil || n.Message == "" {
		return true, nil
	}
	if _, sent, err := s.message(ctx, n.Message); err != nil {
		return false, err
	} else if !sent {
		// Claimed, and the send failed (or the dispatcher went between
		// the two): sent again, with the same id, at each sweep until it
		// is on record.
		_, err := s.routeFromDispatcher(ctx, Message{ID: n.Message, To: n.To, Body: ReopenNote(o)},
			Cause{Event: owed, Type: TypeReopenOwed, Source: Source, Subject: o.Session})
		return false, err
	}
	waits, err := s.undelivered(ctx, n.Message)
	if err != nil || !waits {
		return !waits, err
	}
	after := s.WaitNotice
	if after <= 0 {
		after = DefaultWaitNotice
	}
	sent := noted[len(noted)-1].Time
	if now.Sub(sent) < after {
		return false, nil
	}
	return true, s.tellStalled(ctx, owed, o, n, sent)
}

// reopenedAs is the session of the note's agent and name heard from in the
// pod since the note was owed: the one its pod's start opened again.
func (s *Service) reopenedAs(ctx context.Context, o ReopenOwed) (string, bool, error) {
	all, err := s.Store.Sessions(ctx, o.Agent, o.At.Add(-time.Minute))
	if err != nil {
		return "", false, err
	}
	best, at := "", time.Time{}
	for _, x := range all {
		if x.Name != o.Name || x.Pod != o.Pod || x.Kind != "interactive" || x.State == Ended || heard(x).Before(o.At) {
			continue
		}
		if h := heard(x); best == "" || h.After(at) {
			best, at = x.ID, h
		}
	}
	return best, best != "", nil
}

// tellStalled tells the owner, once for the note, that a session at work
// when its pod went has not taken it up.
func (s *Service) tellStalled(ctx context.Context, owed string, o ReopenOwed, n reopenNoted, sent time.Time) error {
	m, ok, err := s.message(ctx, n.Message)
	if err != nil {
		return err
	}
	why := "for a reason not recorded"
	if ok {
		if why, err = s.whyWaiting(ctx, m); err != nil {
			return err
		}
	}
	data, _ := json.Marshal(map[string]any{"session": o.Session, "agent": o.Agent, "name": o.Name, "message": n.Message, "why": why})
	ev := dispatch.Event{ID: TypeReopenStalled + "/" + owed, Type: TypeReopenStalled, Source: Source, Subject: owed, Data: data}
	claimed, err := s.Store.Claim(ctx, ev)
	if err != nil || !claimed {
		return err
	}
	doing := "in a turn"
	if o.Was != Busy {
		doing = "idle, waiting on " + strings.Join(o.Waited, "; ")
	} else if len(o.Waited) > 0 {
		doing += ", and waiting on " + strings.Join(o.Waited, "; ")
	}
	who := o.Agent + "/" + or(o.Name, short(o.Session))
	body := fmt.Sprintf("Session %s was at work when its pod %s restarted at %s (%s). The dispatcher sent it a note to take its work up again (message %s, at %s), "+
		"and it has not taken it in %s: it waits %s.\n\n"+
		"Nothing of its conversation is lost. Go to it (carman go %s), or send it a message, and it goes on. You are told this once for that restart.",
		who, o.Pod, NoteTime(o.Restarted), doing, n.Message, sent.UTC().Format("15:04 UTC"), s.now().Sub(sent).Round(time.Minute), why, who)
	return s.fromDispatcher(ctx, Owner, body, CauseOf(ev))
}
