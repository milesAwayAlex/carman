package records

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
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
	t.Follow = modeltier.Follow{}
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

// Start uses the assignment, not the tier guessed from an answer. This
// works on profiles written before Follow was kept too.
func (p Profile) Start() modeltier.Start {
	follow := p.Follow
	// A weighted draw recorded the map even before Follow existed.
	if follow.Group == "" && p.Split != nil && len(p.Split.Weights) > 0 && p.AssignedTier() == p.Split.Answered {
		follow.Group = p.Split.Asked
	}
	return modeltier.Start{Tier: p.AssignedTier(), Harness: harnessOf(p), Model: p.Model, Effort: p.Effort, Follow: follow}
}

// RefreshProfile checks the charge recorded at assignment on every
// dispatch path, including setup before the first report. Keep the last
// settings and warn once if following would introduce an ungranted model.
func (s *Service) RefreshProfile(p *Profile, tiers modeltier.Set) string {
	// An old fixed assignment to the strongest tier is evidence even
	// after its model was retired. Never infer it from the new model alone.
	if !p.ChargeKnown && p.Split == nil && p.Start().Follows() {
		if s.strong(p.Model) || p.AssignedTier() == cmp.Or(s.StrongestTier, "hard") && s.strong(tiers[p.AssignedTier()].Model) {
			p.HardRequest = true
		}
	}
	before := *p
	note := p.Refresh(tiers)
	// A pre-upgrade split already recorded the original grant decision.
	authorized := p.Attended || p.HardRequest || p.Split != nil && p.Split.Hard
	if !authorized && p.Model != before.Model && s.strong(p.Model) && !s.strong(before.Model) {
		*p = before
		const why = "strongest model not granted, keeping last settings"
		if p.Follow.Missing && p.Follow.Change == why {
			return ""
		}
		p.Follow.Missing, p.Follow.Change = true, why
		return why
	}
	return note
}

// Refresh changes only the launch settings. In particular TierAnswered
// on a split identifies the selected side, even after an effort override.
func (p *Profile) Refresh(tiers modeltier.Set) string {
	a, note := tiers.Refresh(p.Start())
	p.Model, p.Effort, p.Follow = a.Model, a.Effort, a.Follow
	if a.Follows() {
		p.HarnessName = a.Harness
	}
	if a.Follows() && !a.Follow.Missing && p.Split == nil {
		p.TierAnswered = tiers.Answered(a.Model, a.Effort, a.Tier)
	}
	return note
}
