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
	"sort"
	"strconv"
	"strings"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/notice"
)

// noticeCmd records a call of the installation's notify-owner
// (notice.called), as the image's wrapper of it does after it ran:
//
//	dispatcher notice [--urgency U] [--importance I] [--link URL] [--exit N] [--way W] [--first-failed WHY] TITLE TEXT
//
// The session is DISPATCHER_SESSION's, the task TASK_ID's; --way and
// --first-failed say which way the command sent it and why its first
// way failed, as it said.
func noticeCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string) error {
	if len(pos) == 0 || len(pos) > 2 {
		return errors.New("say: notice [--urgency U] [--importance I] [--link URL] [--exit N] TITLE [TEXT]")
	}
	req := api.NoticeCall{Title: pos[0], Urgency: one(flags, "urgency", ""), Importance: one(flags, "importance", ""),
		Link: one(flags, "link", ""), Session: session(flags), Task: os.Getenv("TASK_ID"),
		Way: one(flags, "way", ""), FirstFailed: one(flags, "first-failed", "")}
	if len(pos) == 2 {
		req.Text = pos[1]
	}
	if v := one(flags, "exit", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("--exit is a whole number: %w", err)
		}
		req.Exit = &n
	}
	if one(flags, "maker", "") != "" {
		return noticeToMaker(ctx, c, req)
	}
	var out map[string]string
	if err := c.Do(ctx, http.MethodPost, "/v1/notices", nil, req, &out); err != nil {
		return err
	}
	fmt.Println("recorded", out["id"])
	return nil
}

// ForOwnerExit is the exit code of notice --maker where no maker takes
// the notice: the wrapper then runs the installation's notify-owner.
const ForOwnerExit = 3

// noticeToMaker asks the dispatcher, before notify-owner runs, whether
// the session that made the caller's task takes the notice (ADR
// 0138): if so, it is sent there, and what the dispatcher
// said is printed; else it exits ForOwnerExit, printing nothing.
func noticeToMaker(ctx context.Context, c *api.Client, req api.NoticeCall) error {
	var res struct {
		ID, To, State, Detail string
	}
	if err := c.Do(ctx, http.MethodPost, "/v1/notices/maker", nil, req, &res); err != nil {
		return err
	}
	if res.State == "owner" || res.State == "" {
		os.Exit(ForOwnerExit)
	}
	if res.State == "refused" {
		return fmt.Errorf("the notice was refused for the session that made your task: %s", res.Detail)
	}
	fmt.Printf("notify-owner: not sent to the owner: %s (message %s)\n", res.Detail, res.ID)
	return nil
}

// noticesCmd lists the records of notices to the owner, the latest last:
// those the dispatcher sent or withheld, with who raised each and why, those
// it sent that did not go out (failed), and the calls of notify-owner
// agents and jobs made themselves.
func noticesCmd(ctx context.Context, c *api.Client, flags map[string][]string, w io.Writer) error {
	last := one(flags, "last", "20")
	var all []api.Record
	for _, typ := range notice.Types {
		var recs []api.Record
		if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {typ}, "last": {last}}, nil, &recs); err != nil {
			return err
		}
		all = append(all, recs...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	if n, err := strconv.Atoi(last); err == nil && len(all) > n {
		all = all[len(all)-n:]
	}
	if one(flags, "json", "") != "" {
		return json.NewEncoder(w).Encode(all)
	}
	if len(all) == 0 {
		fmt.Fprintln(w, "no notice is recorded")
		return nil
	}
	for _, r := range all {
		fmt.Fprintln(w, noticeLine(r))
	}
	return nil
}

// noticeLine is one record of a notice, in a line.
func noticeLine(r api.Record) string {
	when := r.Time.UTC().Format("2006-01-02 15:04")
	switch r.Type {
	case notice.TypeCalled:
		var c notice.Called
		_ = json.Unmarshal(r.Data, &c)
		who := c.By
		if c.Session != "" {
			who += ", session " + short(c.Session)
		} else if c.Claimed != "" {
			who += ", says session " + short(c.Claimed)
		}
		if c.Task != "" {
			who += ", task " + c.Task
		}
		how := "exit unknown"
		if c.Exit != nil {
			how = "exit " + strconv.Itoa(*c.Exit)
		}
		if c.Way != "" {
			how += ", by " + c.Way
		}
		if c.FirstFailed != "" {
			how += ", the first way failed: " + oneLine(c.FirstFailed, 160)
		}
		return fmt.Sprintf("%s  called    by %s (notify-owner, %s): %s", when, who, how, oneLine(c.Title, 120))
	case notice.TypeReplaced:
		var m map[string]string
		_ = json.Unmarshal(r.Data, &m)
		return fmt.Sprintf("%s  replaced  the notice of %s: its words held %s", when, m["event"], m["why"])
	}
	var f notice.Failed
	_ = json.Unmarshal(r.Data, &f)
	g := f.Given
	word := "sent    "
	switch r.Type {
	case notice.TypeWithheld:
		word = "withheld"
	case notice.TypeFailed:
		word = "failed  "
	}
	why := g.About
	if b := g.Because; b != nil {
		why = b.Type
		if b.Source != "" {
			why += " from " + b.Source
		}
		if b.Event != "" {
			why += " (" + b.Event + ")"
		}
	}
	line := fmt.Sprintf("%s  %s  raised by %s, on %s: %s", when, word, orNone(g.RaisedBy), orNone(why), oneLine(g.Title, 120))
	if g.Damped != "" {
		line += " (withheld as " + g.Damped + ")"
	}
	if g.Once != "" {
		line += " (withheld: " + g.Once + ")"
	}
	if len(g.Sessions) > 1 {
		line += fmt.Sprintf(" (%d sessions)", len(g.Sessions))
	}
	if len(g.Carries) > 0 {
		line += fmt.Sprintf(" (naming %d earlier that did not go out)", len(g.Carries))
	}
	if r.Type == notice.TypeFailed {
		how := fmt.Sprintf("did not go out after %d attempts", f.Attempts)
		if f.Attempts == 1 {
			how = "did not go out after 1 attempt"
		}
		if f.Why != "" {
			how += ": " + oneLine(f.Why, 160)
		}
		if f.MayHaveGone {
			how += "; it may have gone, killed while it ran"
		}
		line += " (" + how + ")"
	}
	return line
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func orNone(s string) string {
	if s == "" {
		return "(not said)"
	}
	return s
}

func oneLine(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > most {
		s = string(r[:most]) + "…"
	}
	return s
}

// routineNotice is for run-routine where it has notify-owner but cannot
// send a message. There is no message id to reply to in this case.
func routineNotice(id, session, task, pod string, checkout bool) string {
	if !checkout && session == "" && pod != "" {
		how := " While the cluster keeps the log: carman why pod/" + pod
		if id == "" {
			how = " No resumable conversation was found." + how
		}
		return how
	}
	if id == "" {
		return " No resumable conversation was found."
	}
	if !checkout {
		return " To read and answer them: carman go " + id
	}
	if session != "" {
		return fmt.Sprintf(" To answer, write to its session: scripts/deploy.sh CONTEXT dispatch send session/%s 'ANSWER'. Its report is the result of task %s.", session, task)
	}
	return " To read and answer them as the agent that ran it: scripts/deploy.sh CONTEXT agent resume " + id
}
