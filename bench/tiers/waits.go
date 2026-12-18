package main

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/meter"
)

// A run that waits out the plan's limit (ADR 0164, "Large cases"): a case
// larger than one five-hour window is not made again from the start after
// the reset, which would reach the limit again, but held, its trial and
// its task kept, and woken by the trial's dispatcher after the reset, as
// any session the plan's limit stopped is. The wait is in no time, and the
// first call after it (whose context the provider no longer holds in its
// cache) is reported apart, so that the run's cost can be read with and
// without what the plan's limit added to it.

// LimitWait is one wait of a run at the plan's limit.
type LimitWait struct {
	Session string    `json:"session"`
	Task    string    `json:"task"`
	From    time.Time `json:"from"`            // its session idle, limited
	Resets  time.Time `json:"resets,omitzero"` // when the limit said it resets
	To      time.Time `json:"to,omitzero"`     // woken again; none while it waits
	Seconds float64   `json:"seconds"`         // From to To, or to now while it waits
	First   *Call     `json:"first_call,omitempty"`
}

// Call is one call to the model as a session's conversation keeps it.
type Call struct {
	At       time.Time        `json:"at"`
	Tokens   map[string]int64 `json:"tokens"` // in the first provider's names, as the meter counts them
	Weighted int64            `json:"weighted"`
	// The plan's five-hour window, in whole percents used, as the answer
	// of this call and of the next said it (Codex's conversation keeps the
	// standing with each answer's use; the first harness's keeps none).
	FiveHour     *float64 `json:"five_hour_percent,omitempty"`
	FiveHourNext *float64 `json:"five_hour_percent_next,omitempty"`
}

// woken is the session event that ends its wait: a pod started for it
// again. Not a wake asked (a message's is queued while the limit still
// holds it), nor a revival (a crashed pod's retry is one too): only a pod
// made says the session goes on (review 7).
var woken = map[string]bool{"lifecycle.session.starting": true}

// limitWaits reads the run's waits at the plan's limit from the trial's
// log: from each idle report of a session of the run's tasks that says
// the plan's limit stopped it, to the session's next wake. A wait not yet
// ended runs to now.
func limitWaits(evs []event, tasks map[string]bool, now time.Time) []LimitWait {
	// In time order: the runner reads them type by type.
	evs = slices.Clone(evs)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Time.Before(evs[j].Time) })
	var out []LimitWait
	open := map[string]int{} // session -> its wait's index
	for _, e := range evs {
		if i, ok := open[e.Subject]; ok && woken[e.Type] && e.Time.After(out[i].From) {
			out[i].To = e.Time
			out[i].Seconds = e.Time.Sub(out[i].From).Seconds()
			delete(open, e.Subject)
			continue
		}
		if e.Type != "lifecycle.session.idle" {
			continue
		}
		task, _ := e.Data["task"].(string)
		d, _ := e.Data["detail"].(map[string]any)
		if !tasks[task] || d == nil || d["limited"] != true {
			continue
		}
		if _, ok := open[e.Subject]; ok {
			continue // still the same wait
		}
		w := LimitWait{Session: e.Subject, Task: task, From: e.Time}
		if s, _ := d["resets"].(string); s != "" {
			w.Resets, _ = time.Parse(time.RFC3339Nano, s)
		}
		open[e.Subject] = len(out)
		out = append(out, w)
	}
	for _, i := range open {
		if now.After(out[i].From) {
			out[i].Seconds = now.Sub(out[i].From).Seconds()
		}
	}
	return out
}

// waitedSeconds is the time the run was held: the union of its sessions'
// waits, since the plan's limit stops them all at once and a parent and
// its child wait the same hours (review 1).
func waitedSeconds(ws []LimitWait) float64 {
	type span struct{ from, to time.Time }
	var ss []span
	for _, w := range ws {
		ss = append(ss, span{w.From, w.From.Add(time.Duration(w.Seconds * float64(time.Second)))})
	}
	sort.Slice(ss, func(i, j int) bool { return ss[i].from.Before(ss[j].from) })
	var total time.Duration
	var cur *span
	for i := range ss {
		switch {
		case cur == nil:
			cur = &ss[i]
		case !ss[i].from.After(cur.to):
			if ss[i].to.After(cur.to) {
				cur.to = ss[i].to
			}
		default:
			total += cur.to.Sub(cur.from)
			cur = &ss[i]
		}
	}
	if cur != nil {
		total += cur.to.Sub(cur.from)
	}
	return total.Seconds()
}

// calls are the model's answers a session's conversations kept, in time
// order: Codex's token_count events (each answer's own use, and the
// plan's standing it said), the first harness's assistant entries (each
// with its usage; an answer streamed in several entries is one call, by
// its message's id).
func calls(dir string) []Call {
	var out []Call
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		// The first harness writes an answer as one entry a content block,
		// each with the usage so far: the last of a message's id is its
		// call, within its own file (review 9).
		byID := map[string]int{}
		var mine []Call
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var l struct {
				Timestamp time.Time `json:"timestamp"`
				Type      string    `json:"type"`
				Payload   struct {
					Type string `json:"type"`
					Info *struct {
						Last map[string]any `json:"last_token_usage"`
					} `json:"info"`
					RateLimits *struct {
						Primary *struct {
							Used    *float64 `json:"used_percent"`
							Minutes int64    `json:"window_minutes"`
						} `json:"primary"`
						Secondary *struct {
							Used    *float64 `json:"used_percent"`
							Minutes int64    `json:"window_minutes"`
						} `json:"secondary"`
					} `json:"rate_limits"`
				} `json:"payload"`
				Message *struct {
					ID    string         `json:"id"`
					Model string         `json:"model"`
					Usage map[string]any `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &l) != nil || l.Timestamp.IsZero() {
				continue
			}
			switch {
			case l.Type == "event_msg" && l.Payload.Type == "token_count" && l.Payload.Info != nil && l.Payload.Info.Last != nil:
				// Codex: the input counts the cached part, which the meter
				// counts apart as a cache read.
				in, cached, outp := num(l.Payload.Info.Last["input_tokens"]), num(l.Payload.Info.Last["cached_input_tokens"]), num(l.Payload.Info.Last["output_tokens"])
				cached = min(max(cached, 0), in)
				c := Call{At: l.Timestamp, Tokens: map[string]int64{"input_tokens": in - cached, "cache_read_input_tokens": cached, "output_tokens": outp}}
				if rl := l.Payload.RateLimits; rl != nil {
					// The five-hour window: the one of 300 minutes, else
					// the primary.
					for _, w := range []*struct {
						Used    *float64 `json:"used_percent"`
						Minutes int64    `json:"window_minutes"`
					}{rl.Primary, rl.Secondary} {
						if w != nil && w.Used != nil && (w.Minutes == 300 || w.Minutes == 0 && w == rl.Primary) {
							v := *w.Used
							c.FiveHour = &v
							break
						}
					}
				}
				c.Weighted = meter.Weighted(c.Tokens)
				mine = append(mine, c)
			case l.Type == "assistant" && l.Message != nil && l.Message.Usage != nil && l.Message.Model != "<synthetic>":
				// A synthetic entry (the harness's own words, such as its
				// limit's) is no call.
				c := Call{At: l.Timestamp, Tokens: map[string]int64{}}
				for _, k := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens"} {
					c.Tokens[k] = num(l.Message.Usage[k])
				}
				c.Weighted = meter.Weighted(c.Tokens)
				if i, ok := byID[l.Message.ID]; ok && l.Message.ID != "" {
					c.At = mine[i].At // the call's time is its first entry's
					mine[i] = c
					continue
				}
				if l.Message.ID != "" {
					byID[l.Message.ID] = len(mine)
				}
				mine = append(mine, c)
			}
		}
		// A call that used nothing (a refusal written as an answer) is none.
		for _, c := range mine {
			if c.Weighted > 0 {
				out = append(out, c)
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func num(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

// firstCalls gives each ended wait the first call its session's
// conversations kept after it was woken (transcripts/SESSION/...), and
// the plan's five-hour standing the next answer said.
func firstCalls(ws []LimitWait, transcripts string) {
	if transcripts == "" {
		return
	}
	for i := range ws {
		if ws[i].To.IsZero() {
			continue
		}
		cs := calls(filepath.Join(transcripts, ws[i].Session))
		for j, c := range cs {
			if !c.At.After(ws[i].To) {
				continue
			}
			first := c
			if j+1 < len(cs) && cs[j+1].FiveHour != nil {
				v := *cs[j+1].FiveHour
				first.FiveHourNext = &v
			}
			ws[i].First = &first
			break
		}
	}
}
