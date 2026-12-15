package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// accountCmd is `dispatcher account [hold NAME 'WHY' [--now]]`: which of
// the model's accounts the proxy holds, and telling it to hold another
// (ADR 0078, the manual mode).
func accountCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string) error {
	own := os.Getenv("DISPATCHER_SESSION")
	if len(pos) == 0 {
		var a api.AccountHeld
		if err := c.Do(ctx, http.MethodGet, "/v1/model/account", url.Values{"session": {own}}, nil, &a); err != nil {
			return err
		}
		for _, l := range accountLines(a) {
			fmt.Println(l)
		}
		for _, l := range shadowLines(ctx, c, time.Now()) {
			fmt.Println(l)
		}
		return nil
	}
	if pos[0] == "proof" {
		return proofCmd(ctx, c, pos[1:], flags)
	}
	if pos[0] == "replay" {
		// The log's refusals through the rule that would move a binding.
		last := 3000
		if v := one(flags, "last", ""); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return errors.New("--last is how many readings to read, a number")
			}
			last = n
		}
		readings, err := meter.LastOfFirst(last, func(n int) ([]api.Record, error) { return eventsOf(ctx, c, meter.TypeUsageObserved, n) },
			func(r api.Record) []byte { return r.Data })
		if err != nil {
			return err
		}
		for _, l := range replayLines(readings) {
			fmt.Println(l)
		}
		return nil
	}
	_, now := flags["now"]
	var agents []string
	for _, a := range strings.Split(one(flags, "for", ""), ",") {
		if a = strings.TrimSpace(a); a != "" {
			agents = append(agents, a)
		}
	}
	if (pos[0] == "release" && len(agents) > 0) || (pos[0] == "hold" && len(agents) > 0 && len(pos) >= 3) {
		req := api.AccountRequest{For: agents, Now: now, Session: own, Release: pos[0] == "release"}
		if req.Release {
			req.Why = strings.Join(pos[1:], " ")
		} else {
			req.Account, req.Why = pos[1], strings.Join(pos[2:], " ")
		}
		var a api.AccountHeld
		if err := c.Do(ctx, http.MethodPost, "/v1/model/account", nil, req, &a); err != nil {
			return err
		}
		if req.Release {
			fmt.Printf("no account is held for %s any more: their requests go out on the account held for everybody (%s); the meter follows within a quarter of a minute\n", strings.Join(agents, ", "), a.Held)
		} else {
			fmt.Printf("account %s is held for %s: their requests go out on it and everybody else's on the account held (%s); the meter follows within a quarter of a minute\n", req.Account, strings.Join(agents, ", "), a.Held)
			fmt.Println("a request that account refuses is refused: none goes to the other account")
		}
		fmt.Println("only the conversations of the agents named lose their prompt cache")
		return nil
	}
	if pos[0] != "hold" || len(pos) < 3 {
		return errors.New("say: dispatcher account, dispatcher account hold NAME [--for AGENT,AGENT] 'WHY' [--now], dispatcher account release --for AGENT,AGENT, or dispatcher account replay [--last N]")
	}
	var a api.AccountHeld
	if err := c.Do(ctx, http.MethodPost, "/v1/model/account", nil,
		api.AccountRequest{Account: pos[1], Why: strings.Join(pos[2:], " "), Now: now, Session: own}, &a); err != nil {
		return err
	}
	fmt.Printf("the proxy is told to hold account %s; its meter follows within a quarter of a minute (dispatcher account says when it has)\n", a.Held)
	fmt.Println("every live conversation loses its prompt cache at its next call to the model, this one too: the first call after is dearer")
	if len(a.Busy) > 0 {
		fmt.Printf("in the middle of a turn now: %s\n", strings.Join(a.Busy, ", "))
	}
	return nil
}

func accountLines(a api.AccountHeld) []string {
	var out []string
	switch {
	case a.Held == "":
		out = append(out, "the log names no account as held: the proxy holds the one a person put there")
	default:
		l := fmt.Sprintf("the proxy is to hold account %s, since %s", a.Held, a.Since.UTC().Format("2006-01-02 15:04 UTC"))
		if a.By != "" {
			l += ", said by " + a.By
		}
		if a.Why != "" {
			l += ": " + a.Why
		}
		out = append(out, l)
	}
	switch {
	case a.Said.IsZero():
		out = append(out, "the proxy's meter has not said which accounts it has (it does where egress.model.accounts.mode is manual)")
	default:
		l := fmt.Sprintf("the meter holds account %s and has credentials for: %s (said %s ago)", a.Holds, strings.Join(a.Has, ", "), time.Since(a.Said).Round(time.Second))
		if a.Held != "" && a.Holds != a.Held {
			l += "; it has not followed yet"
		}
		out = append(out, l)
	}
	switch a.Binding {
	case "live":
		out = append(out, "sessions are bound to accounts: a session's requests go out on its own account, and the account held is where requests with no session go; told to hold an account (the one held too), every session comes to it")
	case "shadow":
		out = append(out, "sessions are bound to accounts in shadow: worked out and recorded, and every request goes out on the account held")
	}
	for _, agent := range sortedKeys(a.For) {
		out = append(out, fmt.Sprintf("for agent %s the proxy is to hold account %s (dispatcher account release --for %s ends it)", agent, a.For[agent], agent))
	}
	if len(a.Busy) > 0 {
		out = append(out, "in the middle of a turn: "+strings.Join(a.Busy, ", ")+" (a change of account loses every live conversation's prompt cache; with sessions in a turn it needs --now)")
	}
	return out
}
