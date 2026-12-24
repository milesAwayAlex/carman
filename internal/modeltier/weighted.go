package modeltier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"carman/internal/harness"
)

// A weight belongs to the router. Only Config is for the harness.
type candidate struct {
	Config struct {
		Model  string `json:"model"`
		Effort string `json:"effort,omitempty"`
	} `json:"config"`
	Weight int `json:"weight"`
}

// expand preserves the names used by fixed starts, releases and existing
// task records. The chart uses the same projection for static starts.
func expand(raw map[string]json.RawMessage) (Set, error) {
	s := make(Set)
	for name, data := range raw {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if _, flat := fields["model"]; flat {
			var t Tier
			if err := dec.Decode(&t); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			if t.Group != "" {
				return nil, fmt.Errorf("%s: group is derived from the map", name)
			}
			s[name] = t
			continue
		}
		var entries map[string]candidate
		if err := dec.Decode(&entries); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("%s names no model", name)
		}
		names := slices.Sorted(maps.Keys(entries))
		primary := names[0]
		if _, ok := entries[string(harness.Claude)]; ok {
			primary = string(harness.Claude)
		}
		weights := make(map[string]int)
		total := 0
		for _, h := range names {
			if k, err := harness.Of(h); err != nil || string(k) != h {
				return nil, fmt.Errorf("%s: unknown harness %q", name, h)
			}
			v := entries[h]
			if v.Weight < 1 || v.Weight > 10000-total {
				return nil, fmt.Errorf("%s: weights must be positive integers totaling at most 10000", name)
			}
			total += v.Weight
			id := name
			if h != primary {
				id = name + "-" + h
				if _, ok := raw[id]; ok {
					return nil, fmt.Errorf("%s: generated tier %s is already defined", name, id)
				}
				if _, ok := s[id]; ok {
					return nil, fmt.Errorf("%s: duplicate generated tier %s", name, id)
				}
			}
			weights[id] = v.Weight
			s[id] = Tier{Group: name, Harness: h, Model: v.Config.Model, Effort: v.Config.Effort}
		}
		if len(entries) > 1 {
			t := s[name]
			t.Weights = weights
			s[name] = t
		}
	}
	return s, nil
}

func (t Tier) Routed() bool { return t.Split != nil || len(t.Weights) > 1 }

// Choose the largest deficit at the next total. Integer arithmetic
// keeps exact ties in candidate order, with the fixed choice first.
func mostBehind(names []string, weights, counts map[string]int) string {
	total, next := 0, 1
	for _, name := range names {
		total += weights[name]
		next += counts[name]
	}
	best := ""
	high := 0
	for _, name := range names {
		if d := weights[name]*next - counts[name]*total; best == "" || d > high {
			best, high = name, d
		}
	}
	return best
}

// Use a whole number of cycles so even small weights get their turn.
// Preserve the 100-place window when the ratio divides 100.
func window(names []string, weights map[string]int) int {
	if len(weights) == 0 {
		return 100
	}
	sum, gcd := 0, 0
	for _, name := range names {
		w := weights[name]
		sum += w
		for w != 0 {
			gcd, w = w, gcd%w
		}
	}
	cycle := sum / gcd
	return ((99 + cycle) / cycle) * cycle
}
