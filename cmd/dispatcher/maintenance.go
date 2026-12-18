package main

import (
	"context"
	"encoding/json"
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
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
)

const maintenanceUsage = `dispatcher maintenance [show [ID]] [--json]   the maintenance windows: the open one, the latest, and with an ID
                                          what it held, each with whether it came back as the dispatcher checks
dispatcher maintenance open 'REASON' --expected 10m
                                          the owner's and his machine's, never an agent's in the cluster: a planned
                                          stop. While it is open, the notices a stop explains (a Job, pod or session
                                          ended, a reading not taken, a missed run) are held and recorded; at its end
                                          one notice says what failed, what came back and what has not, and what is
                                          not back 15 min after is told as usual. One at a time; 30 min at most, at
                                          which it ends whatever happens; never extended; the next an hour after its
                                          end at the earliest, three in 24 hours
dispatcher maintenance close ['WHAT YOU SAW OF THE RESUMPTION']
                                          its opener's or the owner's: the work is done. What it says is recorded; the
                                          dispatcher checks what came back for itself`

// maintenanceCmd is `dispatcher maintenance ...` (ADR
// 0135).
func maintenanceCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string, out io.Writer) error {
	_, asJSON := flags["json"]
	verb := "show"
	if len(pos) > 0 {
		verb = pos[0]
	}
	var v api.MaintenanceView
	switch verb {
	case "show":
		q := url.Values{}
		if len(pos) > 1 {
			q.Set("window", pos[1])
		}
		if err := c.Do(ctx, http.MethodGet, "/v1/maintenance", q, nil, &v); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(v)
		}
		for _, l := range maintenanceLines(v, len(pos) > 1) {
			fmt.Fprintln(out, l)
		}
		return nil
	case "open":
		reason := strings.TrimSpace(strings.Join(pos[1:], " "))
		expected := one(flags, "expected", "")
		if reason == "" || expected == "" {
			return errors.New("say: dispatcher maintenance open 'REASON' --expected 10m")
		}
		req := api.MaintenanceRequest{Action: "open", Reason: reason, Expected: expected, Session: os.Getenv("DISPATCHER_SESSION")}
		if err := c.Do(ctx, http.MethodPost, "/v1/maintenance", nil, req, &v); err != nil {
			return err
		}
		w := v.Windows[0]
		fmt.Fprintf(out, "maintenance window %s is open, until %s at the latest (its cap: it ends then whatever happens)\n", w.ID, clockOf(w.End()))
		fmt.Fprintln(out, "while it is open the notices a stop explains are held and recorded; close it when the work is done and you have seen the installation come back:")
		fmt.Fprintln(out, "  dispatcher maintenance close 'WHAT YOU SAW OF THE RESUMPTION'")
		fmt.Fprintf(out, "at its end the owner is sent one notice; what has not come back %s after it is told as usual\n", strings.TrimSuffix(v.Grace, "0s"))
		return nil
	case "close":
		req := api.MaintenanceRequest{Action: "close", Said: strings.TrimSpace(strings.Join(pos[1:], " ")), Session: os.Getenv("DISPATCHER_SESSION")}
		if err := c.Do(ctx, http.MethodPost, "/v1/maintenance", nil, req, &v); err != nil {
			return err
		}
		w := v.Windows[0]
		fmt.Fprintf(out, "maintenance window %s is closed (%s after it opened); the owner is sent one notice of what failed in it and what came back, as the dispatcher checks it\n",
			w.ID, w.End().Sub(w.At).Round(time.Second))
		fmt.Fprintf(out, "what has not come back by %s is told then as usual; another window may open from %s\n", clockOf(w.GraceEnds()), clockOf(w.End().Add(maintenance.Cooldown)))
		return nil
	}
	return errors.New("say:\n" + maintenanceUsage)
}

func clockOf(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// maintenanceLines are the windows for a person: the open one first.
func maintenanceLines(v api.MaintenanceView, one bool) []string {
	var out []string
	if len(v.Windows) == 0 {
		return []string{fmt.Sprintf("no maintenance window has been opened (one is %s at most; dispatcher maintenance open 'REASON' --expected 10m)", strings.TrimSuffix(v.Cap, "0s"))}
	}
	if !one {
		if v.Open == nil {
			out = append(out, "no maintenance window is open")
		}
	}
	for _, w := range v.Windows {
		l := fmt.Sprintf("window %s: opened by %s at %s for %q, expected %s", w.ID, w.By, clockOf(w.At), w.Reason, w.Expected)
		switch {
		case w.OpenAt(v.Now):
			l = "OPEN " + l + fmt.Sprintf("; ends at %s at the latest (%s left)", clockOf(w.End()), w.End().Sub(v.Now).Round(time.Minute))
		case w.Closed != nil && w.Closed.Cap, w.Closed == nil:
			l += fmt.Sprintf("; ended at its cap at %s", clockOf(w.End()))
		default:
			l += fmt.Sprintf("; closed by %s at %s, after %s", w.Closed.By, clockOf(w.End()), w.End().Sub(w.At).Round(time.Minute))
		}
		out = append(out, l)
		if w.Closed != nil && w.Closed.Said != "" {
			out = append(out, fmt.Sprintf("  the closer said (its word; the dispatcher checks for itself): %s", w.Closed.Said))
		}
		switch {
		case w.Settled != nil:
			out = append(out, fmt.Sprintf("  settled at %s: %d held came back, %d told as usual", clockOf(w.Settled.At), len(w.Settled.Back), len(w.Settled.Told)))
		case !w.OpenAt(v.Now):
			out = append(out, fmt.Sprintf("  what is not back by %s is told then as usual", clockOf(w.GraceEnds())))
		}
	}
	if one {
		if len(v.Held) == 0 {
			out = append(out, "  held: nothing (or not yours to read: the owner and his machine read what a window held)")
		}
		for _, h := range v.Held {
			state := "NOT BACK"
			if h.Back.OnDemand {
				state = "idle" // not needed back: woken on demand
			} else if h.Back.Back {
				state = "back"
			}
			out = append(out, fmt.Sprintf("  %-8s %s at %s: %s (%s); its notice: %s; event %s", state, h.Kind, h.Moment.UTC().Format("15:04:05"), h.What, h.Back.How, h.Title, h.Event))
		}
	}
	return out
}

// windowSessions is what the maintenance windows read of the lifecycle's
// sessions (ADR new-after-stop-noise): their records, once the runner has
// them, and the messages asked for at a time.
type windowSessions struct {
	sessions *sessionRunning
	messages func() *message.Service
}

func (w windowSessions) Session(ctx context.Context, id string) (records.Session, bool, error) {
	rec := w.sessions.records.Load()
	if rec == nil {
		return records.Session{}, false, nil
	}
	return rec.Session(ctx, id)
}

func (w windowSessions) Children(ctx context.Context, task string) ([]records.Task, error) {
	rec := w.sessions.records.Load()
	if rec == nil || task == "" {
		return nil, nil
	}
	return rec.Children(ctx, task)
}

func (w windowSessions) Timed(ctx context.Context, session string) ([]message.Timed, error) {
	m := w.messages()
	if m == nil {
		return nil, nil
	}
	all, err := m.Timed(ctx, message.Caller{Owner: true}, "")
	if err != nil {
		return nil, err
	}
	var out []message.Timed
	for _, t := range all {
		if t.To == message.SessionAddress(session) {
			out = append(out, t)
		}
	}
	return out, nil
}
