package slots

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"carman/internal/dispatch"
)

// Day is a day's heavy commands (UTC), for judging whether the slots are
// worth their waits: how many ran in a slot, how long they waited (in
// mode record, how long they would have), how many ran without one, the
// longest hold.
type Day struct {
	Day string `json:"day"`
	// Runs are the heavy commands that ended holding a slot that day;
	// Recorded those of them given in mode record (they did not wait).
	Runs     int `json:"runs"`
	Recorded int `json:"recorded,omitempty"`
	// Waited is how many of them waited at all (or would have); the
	// waits' p50, p95 and longest, over every run.
	Waited    int   `json:"waited"`
	WaitP50MS int64 `json:"wait_p50_ms"`
	WaitP95MS int64 `json:"wait_p95_ms"`
	WaitMaxMS int64 `json:"wait_max_ms"`
	// AtLeast: some would-be waits are at least what is said (the
	// command ended before it would have had its slot).
	AtLeast bool `json:"at_least,omitempty"`
	// Unslotted are the heavy commands that ran without a slot (no answer
	// from the dispatcher).
	Unslotted     int   `json:"unslotted"`
	LongestHoldMS int64 `json:"longest_hold_ms"`
	// Overheld held past the longest hold; Lapsed were not renewed (their
	// pod or process went); Left gave up waiting.
	Overheld int `json:"overheld,omitempty"`
	Lapsed   int `json:"lapsed,omitempty"`
	Left     int `json:"left,omitempty"`
}

// Summarize is the days of events, the latest first, from since.
func Summarize(events []dispatch.Event, since time.Time) []Day {
	days := map[string]*Day{}
	waits := map[string][]int64{}
	get := func(t time.Time) *Day {
		k := t.UTC().Format(time.DateOnly)
		if days[k] == nil {
			days[k] = &Day{Day: k}
		}
		return days[k]
	}
	for _, e := range events {
		if e.Time.Before(since) {
			continue
		}
		var r Record
		if json.Unmarshal(e.Data, &r) != nil {
			continue
		}
		d := get(e.Time)
		switch e.Type {
		case TypeUnslotted:
			d.Unslotted++
		case TypeOverheld:
			d.Overheld++
		case TypeLeft:
			d.Left++
		case TypeLapsed, TypeGiven:
			if e.Type == TypeLapsed {
				d.Lapsed++
			}
			if r.State == Waiting {
				continue
			}
			d.Runs++
			d.LongestHoldMS = max(d.LongestHoldMS, r.HeldMS)
			wait := r.WaitedMS
			if r.Mode == ModeRecord {
				d.Recorded++
				wait = 0
				if r.WouldWaitMS != nil {
					wait = *r.WouldWaitMS
				}
				d.AtLeast = d.AtLeast || r.AtLeast
			}
			if wait > 0 {
				d.Waited++
			}
			waits[d.Day] = append(waits[d.Day], wait)
		}
	}
	var out []Day
	for k, d := range days {
		w := waits[k]
		slices.Sort(w)
		if len(w) > 0 {
			d.WaitP50MS, d.WaitP95MS, d.WaitMaxMS = rank(w, 50), rank(w, 95), w[len(w)-1]
		}
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b Day) int { return -compareStrings(a.Day, b.Day) })
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// rank is the p-th percentile of sorted, by nearest rank.
func rank(sorted []int64, p int) int64 {
	i := (p*len(sorted)+99)/100 - 1
	return sorted[max(min(i, len(sorted)-1), 0)]
}

// Summary is the last days' Day each (today among them), the latest
// first.
func (s *Service) Summary(ctx context.Context, days int) ([]Day, error) {
	if s.Config.Slots < 1 {
		return nil, fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	if days < 1 || days > 31 {
		return nil, fmt.Errorf("%w: days is 1 to 31: %d", ErrInvalid, days)
	}
	_, now, err := s.Store.Leases(ctx)
	if err != nil {
		return nil, err
	}
	y, m, d := now.UTC().Date()
	since := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-days)
	events, err := s.Store.Records(ctx, since)
	if err != nil {
		return nil, err
	}
	return Summarize(events, since), nil
}
