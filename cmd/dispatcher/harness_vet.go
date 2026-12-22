package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/improve"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/pgxdispatch"
)

// harnessVetting is the harness's vetting (ADR new-harness-vetting),
// where the values switch it on (DISPATCHER_HARNESS_VETTING): nil where
// they do not, or where it cannot run, said in the log.
func harnessVetting(work context.Context, d *pgxdispatch.Dispatcher, lifecycle *records.Service, logger *slog.Logger) *harnessvet.Service {
	raw := os.Getenv("DISPATCHER_HARNESS_VETTING")
	if raw == "" {
		return nil
	}
	cfg, err := harnessvet.ParseConfig(raw)
	if err != nil {
		logger.Error("the harness's vetting is off", "error", err)
		return nil
	}
	if lifecycle == nil {
		logger.Error("the harness's vetting is off: it needs the session lifecycle, and no agent says lifecycle: sessions")
		return nil
	}
	s := &harnessvet.Service{Log: d, Tasks: vetTasks{lifecycle}, Config: cfg, Logger: logger,
		StartWarm: func(ctx context.Context, id string) error {
			return d.Submit(ctx, dispatch.TaskSpec{ID: id, Class: cfg.WarmClass, Priority: 100, AttemptTimeout: time.Hour, StartBy: time.Now().Add(6 * time.Hour)})
		},
		Commit: func(ctx context.Context) string {
			rs, err := d.Last(ctx, improve.TypeDeployed, 1)
			if err != nil || len(rs) == 0 {
				return ""
			}
			var dep improve.Deployed
			if json.Unmarshal(rs[len(rs)-1].Data, &dep) != nil {
				return ""
			}
			return dep.Commit
		}}
	go s.Run(work)
	logger.Info("vetting each new version of the harness before pods get it", "agent", cfg.Agent, "tier", cfg.Tier, "rows", len(cfg.Rows), "parallel", cfg.Parallel)
	return s
}

// vetTasks are the vetting's tasks, in the lifecycle's records.
type vetTasks struct{ rec *records.Service }

func (v vetTasks) Make(ctx context.Context, t harnessvet.Task) error {
	_, err := v.rec.CreateAs(ctx, message.Owner, "", records.NewTask{ID: t.ID, Title: t.Title, Brief: t.Brief, Done: t.Done,
		Agent: t.Agent, Tier: t.Tier, FixedTier: true, Budget: t.Budget, Deadline: t.Deadline})
	return err
}

func (v vetTasks) State(ctx context.Context, id string) (string, string, bool, error) {
	t, ok, err := v.rec.Task(ctx, id)
	if err != nil || !ok {
		return "", "", ok, err
	}
	words := t.Waits
	if t.Result != nil {
		words = t.Result.First
	}
	return t.State, words, true, nil
}

func (v vetTasks) End(ctx context.Context, id, why string) error {
	t, ok, err := v.rec.Task(ctx, id)
	if err != nil || !ok || records.Finished(t.State) {
		return err
	}
	_, err = v.rec.Cancel(ctx, message.Caller{Owner: true}, "", id, why)
	return err
}

func (v vetTasks) TaskOf(ctx context.Context, session string) (string, bool, error) {
	s, ok, err := v.rec.Session(ctx, session)
	if err != nil || !ok {
		return "", ok, err
	}
	return s.Task, true, nil
}

// harnessVetCmd: what reaches the dispatcher of the harness's vetting.
//
//	dispatcher harness show [--json]
//	    the version promoted, the channel's, the candidate and its state,
//	    and since when pods have been behind the channel
//	dispatcher harness promote VERSION 'WHY'
//	dispatcher harness hold VERSION 'WHY'
//	    the owner's: a version promoted (the warm tag moved to it at once)
//	    or held on every agent image
//	dispatcher harness promotion
//	    the warm job's: the version promoted, and its build, as JSON
//	dispatcher harness report FILE
//	    the warm job's: its run's report (JSON), answered with what the
//	    dispatcher took of it
//	dispatcher harness vetted FILE
//	    harness-vet's: the verdict (JSON: candidate, rows), from a pod of
//	    the vetting task's own session
func harnessVetCmd(ctx context.Context, c *api.Client, word string, pos []string, flags map[string][]string, out io.Writer) error {
	switch word {
	case "show":
		var v api.HarnessView
		if err := c.Do(ctx, http.MethodGet, "/v1/harness", nil, nil, &v); err != nil {
			return err
		}
		if len(flags["json"]) > 0 {
			return json.NewEncoder(out).Encode(v)
		}
		for _, l := range harnessLines(v) {
			fmt.Fprintln(out, l)
		}
		return nil
	case "promote", "hold":
		if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" {
			return fmt.Errorf("say: dispatcher harness %s VERSION 'WHY'", word)
		}
		var d harnessvet.Decision
		if err := c.Do(ctx, http.MethodPost, "/v1/harness/decide", nil, api.HarnessDecision{Action: word, Version: pos[0], Why: pos[1]}, &d); err != nil {
			return err
		}
		if word == "promote" {
			where := "the warm job builds it"
			if d.Image != "" {
				where = "the warm job moves the warm tag to " + d.Image
			}
			fmt.Fprintf(out, "promoted %s: %s, and pods started after that take it\n", d.Version, where)
		} else {
			fmt.Fprintf(out, "held %s on every agent image, until it is promoted by hand\n", d.Version)
		}
		return nil
	case "promotion":
		var a harnessvet.Answer
		if err := c.Do(ctx, http.MethodGet, "/v1/harness/promotion", nil, nil, &a); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(a)
	case "report", "vetted":
		if len(pos) != 1 {
			return fmt.Errorf("say: dispatcher harness %s FILE", word)
		}
		b, err := os.ReadFile(pos[0])
		if err != nil {
			return err
		}
		var body, answer any
		if err := json.Unmarshal(b, &body); err != nil {
			return fmt.Errorf("%s is not JSON: %w", pos[0], err)
		}
		if err := c.Do(ctx, http.MethodPost, "/v1/harness/"+word, nil, body, &answer); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(answer)
	}
	return errors.New("say: dispatcher harness show|promote|hold|promotion|report|vetted")
}

// harnessLines say the harness's versions in a few lines, for dispatcher
// status and harness show.
func harnessLines(v api.HarnessView) []string {
	var out []string
	pods := v.Promoted
	if v.Report != nil && v.Report.Warm.Version != "" {
		pods = v.Report.Warm.Version
	}
	line := fmt.Sprintf("harness: promoted %s", or(v.Promoted, "none yet"))
	if pods != v.Promoted {
		line += fmt.Sprintf(", pods start from %s", or(pods, "the image's own"))
	}
	if r := v.Report; r != nil {
		line += fmt.Sprintf("; %s channel %s (asked %s)", r.Channel, or(r.ChannelVersion, "unread"), clockOf(r.At))
		if r.Minimum != "" {
			line += ", minimum " + r.Minimum
		}
	} else {
		line += "; the warm job has not reported yet"
	}
	out = append(out, line)
	if !v.BehindSince.IsZero() {
		l := fmt.Sprintf("  behind the channel since %s (%s; told after %s with no candidate in vetting)", clockOf(v.BehindSince), v.Behind, v.BehindAfter)
		if v.Told != nil && v.Told.Since.Equal(v.BehindSince) {
			l += "; told " + clockOf(v.Told.At)
		}
		out = append(out, l)
	}
	if c := v.Candidate; c != nil {
		l := fmt.Sprintf("  candidate %s on agent image %s: %s", c.Version, shortDigest(c.Base), c.State)
		switch {
		case c.State == harnessvet.SetAside && c.Decision != nil:
			l = fmt.Sprintf("  candidate %s on agent image %s: promoted, then set aside by the owner at %s, on promoting %s: %s", c.Version, shortDigest(c.Base), clockOf(c.Decision.At), c.Decision.Version, c.Decision.Why)
		case c.State == harnessvet.Vetting:
			l += fmt.Sprintf(" (task %s, since %s, %d rows)", c.Task, clockOf(c.At), len(c.Rows))
		case c.Decision != nil:
			l += fmt.Sprintf(" by %s at %s: %s", c.Decision.By, clockOf(c.Decision.At), c.Decision.Why)
		case c.Ended != nil:
			l += fmt.Sprintf(" at %s: %s", clockOf(c.Ended.At), c.Ended.Why)
		}
		out = append(out, l)
	}
	for _, a := range v.Asides {
		if c := v.Candidate; c != nil && c.State == harnessvet.SetAside && c.Version == a.Version {
			continue // said above
		}
		out = append(out, fmt.Sprintf("  %s set aside by the owner at %s, on promoting %s: %s", a.Version, clockOf(a.At), a.For, a.Why))
	}
	for _, h := range v.Holds {
		if h.Key == "" {
			out = append(out, fmt.Sprintf("  %s held by the owner at %s: %s", h.Version, clockOf(h.At), h.Why))
		}
	}
	return out
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// harnessStatus is dispatcher status's part: nothing where the vetting is
// off.
func harnessStatus(ctx context.Context, c *api.Client, out io.Writer) {
	var v api.HarnessView
	if err := c.Do(ctx, http.MethodGet, "/v1/harness", nil, nil, &v); err != nil {
		if !strings.Contains(err.Error(), harnessvet.ErrOff.Error()) {
			fmt.Fprintf(out, "harness: not shown: %v\n", err)
		}
		return
	}
	for _, l := range harnessLines(v) {
		fmt.Fprintln(out, l)
	}
}
