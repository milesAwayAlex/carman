package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/maintenance"
)

// What a maintenance window gives the owner (ADR 0135):
// at its end one notice of what failed in it, what came back and what has
// not; after its grace, the notice of each that has still not come back,
// as it would have gone.

// summary is the notice at a window's end, from its maintenance.closed.
func (n *Notifier) summary(ctx context.Context, r dispatch.Record) (Notice, error) {
	var c maintenance.Closed
	if err := json.Unmarshal(r.Data, &c); err != nil {
		return Notice{}, err
	}
	w, found, err := n.Maintenance.Window(ctx, c.ID)
	if err != nil {
		return Notice{}, err
	}
	no := Notice{Urgency: "whenever", Importance: "low", Event: r.ID}
	if !found {
		no.Title = "A maintenance window ended"
		no.Text = "Maintenance window " + line(c.ID, 20) + " ended; the log has no opening of it."
		if !n.NoCarman {
			no.Text += " The record: " + n.record(r) + "."
		}
		return no, nil
	}
	held, err := n.Maintenance.Held(ctx, w)
	if err != nil {
		return Notice{}, err
	}
	var back, not []maintenance.Held
	idle := 0
	for _, h := range held {
		if h.Back.Back {
			back = append(back, h)
			if h.Back.OnDemand {
				idle++
			}
		} else {
			not = append(not, h)
		}
	}
	// A session idle when its pod went, which is woken on demand, is not
	// needed back (ADR 0165): counted with what is back,
	// and said apart.
	idleWords := ""
	if idle > 0 {
		idleWords = fmt.Sprintf(" (%s idle when its pod went, not needed back: woken when something calls for it)", many(idle, "session"))
		if idle > 1 {
			idleWords = fmt.Sprintf(" (%d sessions idle when their pods went, not needed back: woken when something calls for them)", idle)
		}
	}
	ended := "closed by " + line(w.Closed.By, 60)
	if w.Closed.Cap {
		ended = "at its cap of " + ago(maintenance.Cap)
	}
	took := w.End().Sub(w.At)
	expected := ""
	if e := w.ExpectedLength(); e > 0 && took > e+e/2 && took-e >= 5*time.Minute {
		expected = fmt.Sprintf(", expected %s", ago(e))
	}
	no.Text = fmt.Sprintf("Maintenance window %s, opened by %s at %s (%s), ended at %s, %s, after %s%s.",
		w.ID, line(w.By, 60), at(w.At), line(w.Reason, 120), at(w.End()), ended, ago(took), expected)
	switch {
	case len(held) == 0:
		no.Title = "Maintenance ended: nothing failed"
		no.Text += " Nothing that a stop explains failed while it was open."
		if !w.Closed.Cap {
			no.Text += fmt.Sprintf(" A Job the cluster marks failed after the end is held until %s and told then if not back.", at(w.GraceEnds()))
		}
	case len(not) == 0:
		no.Title = fmt.Sprintf("Maintenance ended: %d failed, all back", len(held))
		no.Text += fmt.Sprintf(" While it was open %s failed (%s), and the notices were held; all have come back, as the dispatcher checked%s.", many(len(held), "thing"), kinds(held), idleWords)
	default:
		no.Urgency, no.Importance = "today", "normal"
		no.Title = fmt.Sprintf("Maintenance ended: %d failed, %d not back yet", len(held), len(not))
		no.Text += fmt.Sprintf(" While it was open %s failed (%s), and the notices were held. Back, as the dispatcher checked: %d%s. Not back yet: %s. What is not back by %s is told then as usual.",
			many(len(held), "thing"), kinds(held), len(back), idleWords, names(not, 3), at(w.GraceEnds()))
	}
	no.Text = fit(no.Text, fmt.Sprintf(" The detail: %s.", n.command("show maintenance "+w.ID, "maintenance show "+w.ID)))
	return no, nil
}

// fit is text cut so that with its tail it is within Most bytes, the tail
// whole: bytes, not characters, as the smaller whatever notify-owner
// counts; cut at a character's start, with "…" for what was cut.
func fit(text, tail string) string {
	if len(text)+len(tail) <= Most {
		return text + tail
	}
	room := max(0, Most-len(tail)-len("…"))
	for room > 0 && !utf8.RuneStart(text[room]) {
		room--
	}
	return text[:room] + "…" + tail
}

// settle tells, once a closed window's grace has passed, what it held and
// has not come back, as it would have been told; and records the window
// settled.
func (n *Notifier) settle(ctx context.Context) error {
	if n.Maintenance == nil {
		return nil
	}
	now := n.now()
	for _, w := range n.windows {
		// One that ended at its cap with no close recorded (an older one
		// CloseAtCap no longer looks at) is closed here first.
		if w.Closed == nil && !now.Before(w.Ends) {
			if err := n.Maintenance.CloseWindowAtCap(ctx, w); err != nil {
				return err
			}
			continue // settled at a later pass, after its notice
		}
		if w.Settled != nil || w.Closed == nil || now.Before(w.GraceEnds()) {
			continue
		}
		held, err := n.Maintenance.Held(ctx, w)
		if err != nil {
			return err
		}
		var back, told []string
		for _, h := range held {
			if h.Back.Back {
				back = append(back, h.Event)
				continue
			}
			no, ok := n.Compose(ctx, h.Record)
			// A session's storage step is told once, as out of a window
			// (ADR 0143).
			if ok && !h.Missing {
				if done, err := n.storageEnded(ctx, h.Record, no, w.ID); err != nil {
					return err
				} else if done {
					told = append(told, h.Event)
					continue
				}
			}
			if h.Missing {
				title := h.Title
				if title == "" {
					title = "A held notice could not be checked"
				}
				no, ok = Notice{Title: line(title, 120), Urgency: "today", Importance: "normal", Event: h.Event,
					Text: fmt.Sprintf("A notice about %s (%s) was held, and the event is not in the log where the hold says, so whether it came back could not be checked.", line(h.Event, 200), line(h.About, 60))}, true
				if !n.NoCarman {
					no.Text += " The window: carman show maintenance " + w.ID + "."
				}
			}
			if !ok {
				continue
			}
			no.Text = fit(no.Text, fmt.Sprintf(" (Held in maintenance window %s, and not back within %s of its end.)", w.ID, ago(maintenance.Grace)))
			if err := n.give(ctx, h.Record, no, giving{window: w.ID}); err != nil {
				return err
			}
			told = append(told, h.Event)
		}
		if err := n.Maintenance.Settle(ctx, w, back, told); err != nil {
			return err
		}
	}
	return n.readWindows(ctx)
}

func many(k int, what string) string {
	if k == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", k, what)
}

// kinds counts the held by kind: 4 Jobs or pods, 1 reading.
func kinds(hs []maintenance.Held) string {
	words := map[maintenance.Kind][2]string{
		maintenance.KindJob:      {"Job or pod", "Jobs or pods"},
		maintenance.KindTask:     {"task", "tasks"},
		maintenance.KindSession:  {"session's task", "sessions' tasks"},
		maintenance.KindReading:  {"reading", "readings"},
		maintenance.KindSchedule: {"scheduled run", "scheduled runs"},
		"":                       {"hold not checked", "holds not checked"},
	}
	order := []maintenance.Kind{maintenance.KindJob, maintenance.KindTask, maintenance.KindSession, maintenance.KindReading, maintenance.KindSchedule, ""}
	count := map[maintenance.Kind]int{}
	for _, h := range hs {
		count[h.Kind]++
	}
	var out []string
	for _, k := range order {
		switch c := count[k]; {
		case c == 1:
			out = append(out, "1 "+words[k][0])
		case c > 1:
			out = append(out, fmt.Sprintf("%d %s", c, words[k][1]))
		}
	}
	return strings.Join(out, ", ")
}

// names are the first few held: what failed.
func names(hs []maintenance.Held, most int) string {
	var out []string
	for i, h := range hs {
		if i == most {
			out = append(out, fmt.Sprintf("and %d more", len(hs)-most))
			break
		}
		out = append(out, line(h.What, 80))
	}
	return strings.Join(out, "; ")
}
