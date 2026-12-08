package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// Sessions bound to accounts, in shadow (ADR 0088):
// what `dispatcher account` says of it, from the log, and the replay of
// the log's refusals through the rule that tells a refusal.

func eventsOf(ctx context.Context, c *api.Client, typ string, last int) ([]api.Record, error) {
	var out []api.Record
	err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {typ}, "last": {strconv.Itoa(last)}}, nil, &out)
	return out, err
}

// shadowLines reads the bindings' records of the last day and says them:
// what was done where they decide, what would have been done in shadow.
// Nothing when there are none, or when the caller may not read the log.
func shadowLines(ctx context.Context, c *api.Client, now time.Time) []string {
	told, err := eventsOf(ctx, c, meter.TypeBindingWould, 1000)
	if err != nil {
		return nil
	}
	done, _ := eventsOf(ctx, c, meter.TypeBinding, 1000)
	told = append(told, done...)
	tallies, _ := eventsOf(ctx, c, meter.TypeBindingTally, 1000)
	tables, _ := eventsOf(ctx, c, meter.TypeBindingTable, 1)
	return bindingLines(told, tallies, tables, now)
}

func tokensOf(t map[string]int64) int64 {
	return t["input_tokens"] + t["cache_read_input_tokens"] + t["cache_creation_input_tokens"] + t["output_tokens"]
}

func tokenCount(n int64) string {
	switch {
	case n >= 10_000_000:
		return fmt.Sprintf("%.0fM", float64(n)/1e6)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

// byAccount says a count for each account, in the accounts' order.
func byAccount[T any](m map[string]T, say func(T) string) string {
	var out []string
	for _, n := range sortedKeys(m) {
		out = append(out, n+" "+say(m[n]))
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

func bindingLines(told, tallies, tables []api.Record, now time.Time) []string {
	since := now.Add(-24 * time.Hour)
	// Which is said: what the bindings did, where they decide now (the
	// table as last kept says), else what they would have done.
	live := false
	var table *meter.BindingTable
	if len(tables) == 1 {
		var t meter.BindingTable
		if json.Unmarshal(tables[0].Data, &t) == nil {
			table, live = &t, t.Live
		}
	}
	placed, turns, lapsed, diverted := map[string]int{}, map[string]int{}, 0, 0
	// What the other placement rule would have done (ADR 0109), by that
	// rule: the 24 hours after the setting changes hold records of both.
	type judgement struct {
		to          map[string]int
		same, count int
	}
	others := map[string]*judgement{}
	var moves, words []meter.Would
	cache := int64(0)
	for _, r := range told {
		var w meter.Would
		if r.Time.Before(since) || json.Unmarshal(r.Data, &w) != nil || w.Live != live {
			continue
		}
		switch w.Kind {
		case "adopted", "held", "woke":
			words = append(words, w)
		case "placed":
			placed[w.To]++
			if w.Turns != "" {
				turns[w.Turns]++
			}
			if w.OtherTo != "" {
				j := others[w.OtherRule]
				if j == nil {
					j = &judgement{to: map[string]int{}}
					others[w.OtherRule] = j
				}
				j.to[w.OtherTo]++
				j.count++
				if w.OtherTo == w.To {
					j.same++
				}
			}
		case "moved":
			moves = append(moves, w)
			cache += w.CacheTokens
		case "lapsed":
			lapsed++
		case "diverted":
			if w.From != "" && w.To != "" {
				diverted++
			}
		}
	}
	type sum struct{ requests, tokens int64 }
	would, went, byTurns := map[string]sum{}, map[string]sum{}, map[string]sum{}
	add := func(m map[string]sum, k string, row meter.BoundTally) {
		if k == "" {
			k = meter.Unbound
		}
		s := m[k]
		s.requests, s.tokens = s.requests+row.Requests, s.tokens+tokensOf(row.Tokens)
		m[k] = s
	}
	for _, r := range tallies {
		var t struct {
			Live bool               `json:"live"`
			Rows []meter.BoundTally `json:"rows"`
		}
		if r.Time.Before(since) || json.Unmarshal(r.Data, &t) != nil || t.Live != live {
			continue
		}
		for _, row := range t.Rows {
			add(would, row.Would, row)
			add(went, row.Actual, row)
			add(byTurns, row.Turns, row)
		}
	}
	if len(placed) == 0 && len(moves) == 0 && len(would) == 0 && len(words) == 0 {
		return nil
	}
	out := []string{"sessions bound to accounts, in shadow (what would have been done; every request went out as held), the last 24 hours:"}
	if live {
		out = []string{"sessions bound to accounts (each session's requests go out on its account; one with no session on the account held), the last 24 hours:"}
	}
	if table != nil {
		{
			t := *table
			bound := map[string]int{}
			for _, b := range t.Bindings {
				if now.Sub(b.Last) <= 65*time.Minute {
					bound[b.Account]++
				}
			}
			l := fmt.Sprintf("  bound now (as kept %s): %s", t.At.UTC().Format("15:04 UTC"), byAccount(bound, strconv.Itoa))
			var rests []string
			for _, n := range sortedKeys(t.Rests) {
				for _, k := range sortedKeys(t.Rests[n]) {
					if u := t.Rests[n][k]; u > now.Unix() {
						rests = append(rests, fmt.Sprintf("%s for %s until %s", n, strings.TrimPrefix(k, "own/"), time.Unix(u, 0).UTC().Format("01-02 15:04 UTC")))
					}
				}
			}
			if len(rests) > 0 {
				l += "; resting: " + strings.Join(rests, ", ")
			}
			out = append(out, l)
		}
	}
	out = append(out, fmt.Sprintf("  sessions placed: %s; plain taking turns would have placed: %s", byAccount(placed, strconv.Itoa), byAccount(turns, strconv.Itoa)))
	for _, rule := range sortedKeys(others) {
		j := others[rule]
		out = append(out, fmt.Sprintf("  by the rule %s they would have been placed: %s (%d of %d on the same account)", rule, byAccount(j.to, strconv.Itoa), j.same, j.count))
	}
	say := func(s sum) string { return fmt.Sprintf("%s tokens in %d requests", tokenCount(s.tokens), s.requests) }
	sort.Slice(words, func(i, j int) bool { return words[i].At.Before(words[j].At) })
	for _, w := range words {
		switch w.Kind {
		case "adopted":
			out = append(out, fmt.Sprintf("  %s: bindings began to decide; the %d sessions at work stayed on account %s", w.At.UTC().Format("01-02 15:04"), w.Requests, w.To))
		case "held":
			out = append(out, fmt.Sprintf("  %s: the proxy was told to hold account %s; %d sessions bound elsewhere came to it", w.At.UTC().Format("01-02 15:04"), w.To, w.Requests))
		case "woke":
			out = append(out, fmt.Sprintf("  %s: account %s showed %s allowed again; its rest (until %s by the refusal) ended", w.At.UTC().Format("01-02 15:04"), w.From,
				strings.TrimPrefix(w.Limit, "own/"), time.Unix(w.Until, 0).UTC().Format("01-02 15:04 UTC")))
		}
	}
	switch {
	case len(would) > 0 && live:
		out = append(out, "  went out on:            "+byAccount(went, say))
		out = append(out, "  by taking turns it would have been: "+byAccount(byTurns, say))
	case len(would) > 0:
		out = append(out, "  would have gone out on: "+byAccount(would, say))
		out = append(out, "  by taking turns:        "+byAccount(byTurns, say))
		out = append(out, "  went out on:            "+byAccount(went, say))
	}
	cost := "which would have had"
	if live {
		cost = "which had"
	}
	over := 0
	for _, w := range moves {
		if w.Over {
			over++
		}
	}
	refusal := "moves on the API's refusal"
	if over > 0 {
		refusal = fmt.Sprintf("moves on the API's refusal, or off an account answered past its limit on extra usage (%d of them)", over)
	}
	out = append(out, fmt.Sprintf("  %s: %d, %s %s tokens of prompt cache written again; side requests sent elsewhere: %d; bindings lapsed: %d",
		refusal, len(moves), cost, tokenCount(cache), diverted, lapsed))
	sort.Slice(moves, func(i, j int) bool { return moves[i].At.Before(moves[j].At) })
	if len(moves) > 8 {
		out = append(out, fmt.Sprintf("    (the latest 8 of %d)", len(moves)))
		moves = moves[len(moves)-8:]
	}
	for _, w := range moves {
		did := "refused"
		if w.Over {
			did = "past its limit and answered on extra usage"
		}
		l := fmt.Sprintf("    %s session %s (%s, %s) from %s to %s: %s %s, resting until %s", w.At.UTC().Format("01-02 15:04"), shortID(w.Session), w.Agent, w.Model,
			w.From, w.To, strings.TrimPrefix(w.Limit, "own/"), did, time.Unix(w.Until, 0).UTC().Format("01-02 15:04 UTC"))
		if w.Compacted != "" {
			// Kept there to be compacted first (ADR 0088): what came of it.
			l += fmt.Sprintf("; %s, after %d more requests there", w.Compacted, w.Requests)
		}
		out = append(out, l)
	}
	return out
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func countOf(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// replayLines puts the log's readings through the rules of sessions bound
// to accounts as they came: each refused call through the rule that tells
// the API's refusal of an account (meter.Classify), and each reading after
// it through the rule that ends a rest when the account itself shows the
// limit allowed again (meter.Shows). It says what each would have done to
// sessions bound there: the check of those rules against what the real
// API has answered.
func replayLines(readings []api.Record) []string {
	type key struct {
		account, limit, model string
	}
	type rest struct {
		key
		until       int64
		first, last time.Time
		ended       time.Time
		n           int
		models      map[string]bool
		over        bool // its first reading: answered all the same, on extra usage
		// The readings of the other kind (refused where it began answered,
		// answered where it began refused), and when the first of them was.
		turned   int
		turnedAt time.Time
		back     bool // the last reading was of the first kind again
	}
	var rests []*rest
	resting := map[key]*rest{}
	nothing := map[string]int{}
	refusals := 0
	for _, r := range readings {
		var rd meter.Reading
		if json.Unmarshal(r.Data, &rd) != nil {
			continue
		}
		// An account that rests shows the limit allowed again: the rest is over.
		for k, h := range resting {
			if k.account != rd.Account || !r.Time.After(h.last) {
				continue
			}
			limit := k.limit
			if k.model != "" {
				limit = "own/" + k.model
			}
			if allowed, says := meter.Shows(rd.Info, limit, rd.Model); says && allowed {
				// Before its reset: the account's own word ended it. After:
				// it was over at the reset.
				if r.Time.Unix() < h.until {
					h.ended = r.Time
				}
				delete(resting, k)
			}
		}
		if rd.Refused == nil && rd.Info.Status != "rejected" {
			continue
		}
		refusals++
		// What the answer was: the proxy marks a 429 as refused and, since
		// it records it, says the status; a rejected standing of the
		// proxy's without that mark was an answer, on extra usage.
		status := http.StatusTooManyRequests
		if rd.Code != 0 {
			status = rd.Code
		} else if rd.Refused == nil && strings.HasPrefix(r.Source, "meter/") {
			status = http.StatusOK
		}
		got, why := meter.Classify(status, rd.Info, true, r.Time)
		if len(got) == 0 {
			nothing[why]++
			continue
		}
		for _, g := range got {
			k := key{account: rd.Account, limit: g.Limit}
			if g.Own {
				k.model = rd.Model
			}
			h := resting[k]
			if h == nil || r.Time.Unix() >= h.until {
				h = &rest{key: k, until: g.Until, first: r.Time, models: map[string]bool{}, over: g.Over}
				resting[k] = h
				rests = append(rests, h)
			}
			h.last, h.n = r.Time, h.n+1
			h.models[rd.Model] = true
			if g.Over != h.over {
				if h.turned == 0 {
					h.turnedAt = r.Time
				}
				h.turned++
			}
			h.back = h.turned > 0 && g.Over == h.over
		}
	}
	out := []string{fmt.Sprintf("the log's refused calls (%d readings) through the rule that tells a refusal:", refusals)}
	for _, h := range rests {
		account := h.account
		if account == "" {
			account = "(the one account of then)"
		}
		when := h.first.UTC().Format("2006-01-02 15:04:05")
		if h.n > 1 {
			// The clock alone where it ended the day it began.
			to := "15:04:05"
			if h.last.UTC().Format("2006-01-02") != h.first.UTC().Format("2006-01-02") {
				to = "01-02 15:04:05"
			}
			when += fmt.Sprintf(" to %s, %d refusals", h.last.UTC().Format(to), h.n)
		}
		until := "until " + time.Unix(h.until, 0).UTC().Format("01-02 15:04 UTC")
		if !h.ended.IsZero() {
			until = fmt.Sprintf("until %s, when its own answer showed the limit allowed again (the refusal named %s)", h.ended.UTC().Format("01-02 15:04:05 UTC"), time.Unix(h.until, 0).UTC().Format("01-02 15:04 UTC"))
		}
		// Refused, or answered all the same: past the limit, on extra usage.
		did := "refused"
		if h.over {
			did = "answered past its limit, on extra usage,"
			when = strings.Replace(when, " refusals", " such readings", 1)
		}
		// An episode of both: said as its two parts, with when it turned.
		if h.turned > 0 {
			at := h.turnedAt.UTC().Format("15:04:05")
			if h.turnedAt.UTC().Format("2006-01-02") != h.first.UTC().Format("2006-01-02") {
				at = h.turnedAt.UTC().Format("01-02 15:04:05")
			}
			when = strings.Replace(strings.Replace(when, " such readings", " readings", 1), " refusals", " readings", 1)
			// "from" only where it stayed so to the end.
			from := "from " + at
			if h.back {
				from = "first at " + at
			}
			if h.over {
				did = fmt.Sprintf("answered past its limit, on extra usage, %s, and refused %s (%s),", times(h.n-h.turned), from, countOf(h.turned, "refusal"))
			} else {
				did = fmt.Sprintf("refused %s, and answered past its limit, on extra usage, %s (%s),", times(h.n-h.turned), from, countOf(h.turned, "such reading"))
			}
		}
		if h.model != "" {
			out = append(out, fmt.Sprintf("  %s: account %s %s %s for its own limit (%s): it rests for that model %s. Sessions whose own model that is move, once each; the others stay, and their side requests on it go elsewhere",
				when, account, did, h.model, h.limit, until))
			continue
		}
		out = append(out, fmt.Sprintf("  %s: account %s %s for %s (asked on %s): it rests %s. Every session bound there moves, once each; none comes back at the reset",
			when, account, did, h.limit, strings.Join(sortedKeys(h.models), ", "), until))
	}
	for _, why := range sortedKeys(nothing) {
		out = append(out, fmt.Sprintf("  %d refused calls move nothing: %s", nothing[why], why))
	}
	if len(rests) == 0 && len(nothing) == 0 {
		out = append(out, "  none in the readings read")
	}
	return out
}
