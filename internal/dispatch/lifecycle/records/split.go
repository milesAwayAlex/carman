package records

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"carman/internal/dispatch/message"
)

// AssignedTier is the operational tier. On a split the requested tier
// stays on the record, even when an explicit move or else changes sides.
func (t Task) AssignedTier() string {
	if t.Split != nil {
		return t.TierAnswered
	}
	return t.TierAsked
}
func (p Profile) AssignedTier() string {
	if p.Split != nil {
		return p.TierAnswered
	}
	return p.TierAsked
}
func (t *Task) changeTier(name string) {
	t.InheritedHard = nil
	if t.Split != nil {
		t.TierAnswered = name
	} else {
		t.TierAsked = name
	}
}

// SplitRow compares tasks by initial assignment, including those that
// later moved. The median uses finished tasks only, usage is the task's
// own (a child can itself be in another row).
type SplitRow struct {
	Tier        string   `json:"tier"`
	Side        string   `json:"side"`
	Selection   string   `json:"selection"`
	Tasks       int      `json:"tasks"`
	Done        int      `json:"done"`
	Failed      int      `json:"failed"`
	Cancelled   int      `json:"cancelled"`
	Escalations int      `json:"escalations"`
	Tokens      int64    `json:"weighted_tokens"`
	Median      *float64 `json:"median_minutes,omitempty"`
}

func (s *Service) SplitReport(ctx context.Context, c message.Caller, since time.Time) ([]SplitRow, error) {
	if err := readable(c); err != nil {
		return nil, err
	}
	tasks, err := s.Store.Tasks(ctx, TaskFilter{Since: since})
	if err != nil {
		return nil, err
	}
	type group struct {
		SplitRow
		minutes []float64
	}
	groups := map[[3]string]*group{}
	for _, t := range tasks {
		p := t.Split
		if p == nil || t.Created.Before(since) || !visible(c, t) {
			continue
		}
		selection := "drawn"
		if p.Why != "share" {
			selection = "forced"
		}
		sides := []string{p.Asked, p.Tier}
		if len(p.Weights) > 0 {
			sides = slices.Collect(maps.Keys(p.Weights))
		}
		for _, side := range sides {
			key := [3]string{p.Asked, side, selection}
			if groups[key] == nil {
				groups[key] = &group{SplitRow: SplitRow{Tier: p.Asked, Side: side, Selection: selection}}
			}
		}
		g := groups[[3]string{p.Asked, p.Answered, selection}]
		g.Tasks++
		g.Tokens += t.Usage
		g.Escalations += t.Escalations
		switch t.State {
		case Done:
			g.Done++
		case Failed:
			g.Failed++
		case Cancelled:
			g.Cancelled++
		}
		if !t.Finished.IsZero() {
			g.minutes = append(g.minutes, t.Finished.Sub(t.Created).Minutes())
		}
	}
	var rows []SplitRow
	for _, g := range groups {
		if n := len(g.minutes); n > 0 {
			slices.Sort(g.minutes)
			m := (g.minutes[(n-1)/2] + g.minutes[n/2]) / 2
			g.Median = &m
		}
		rows = append(rows, g.SplitRow)
	}
	slices.SortFunc(rows, func(a, b SplitRow) int {
		return cmp.Or(cmp.Compare(a.Tier, b.Tier), cmp.Compare(a.Side, b.Side), cmp.Compare(a.Selection, b.Selection))
	})
	return rows, nil
}
