package harness

import (
	"math/rand"
	"testing"
	"time"
)

// M8: found in review, three times over: a rule on the tasks given and taken
// up that let work go unsaid in an order nobody had thought of. So the rule
// is held to a model of Codex 0.177.4's queue of a subagent's tasks, over
// many made-up histories, each looked at in a moment of its own:
//
//   - a turn begins on what waits, and has all of it; v2's mail that comes
//     during a turn waits, v1's input is had at once;
//   - what a turn has it says on file a moment later, and loses if it is
//     interrupted before;
//   - v1 is interrupted by a call that gives a task, v2 by one of its own;
//   - a mark is written up to 2 ms after what it says was done.
//
// Work that waits is never let go unsaid. What was lost may hold, where
// calls and interruptions come within moments of each other; between calls
// a second or so apart, hardly ever.
func TestM8TheRuleOnTasksAgainstAModelOfCodex(t *testing.T) {
	base := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	type task struct {
		mark      codexMark
		delivered int
	}
	const seconds = 3000
	unsaid, idle, held := 0, 0, 0
	for seed := range int64(40000) {
		r := rand.New(rand.NewSource(seed))
		v1, apart := seed%2 == 1, []int{6, 60, seconds}[r.Intn(3)]
		stop := 1 + r.Intn(4*apart)
		// The tasks: v2's of two callers, each one's in their order; the
		// words of some the same.
		var tasks []task
		last, interrupted := map[string]int{}, map[int]bool{}
		for i := range 1 + r.Intn(5) {
			from := ""
			if i > 0 && !v1 {
				from = []string{"", "sibling"}[r.Intn(2)]
			}
			given := last[from] + 1 + r.Intn(apart)
			last[from] = given + r.Intn(3)
			tasks = append(tasks, task{codexMark{at: at(last[from]), from: from, text: uint64(1 + r.Intn(8))}, given})
			if i > 0 && v1 && r.Intn(3) == 0 {
				interrupted[given] = true
			}
		}
		if !v1 {
			for range r.Intn(3) {
				interrupted[2+r.Intn(3*apart)] = true
			}
		}
		// What becomes of them, up to the moment.
		var turns []codexTurn
		var waiting, had []codexMark
		runs, says, ends := false, 0, 0
		for now := 1; now <= stop; now++ {
			if runs && interrupted[now] && !turns[len(turns)-1].at.After(at(now)) {
				turn := &turns[len(turns)-1]
				turn.ended, turn.aborted, runs, had = at(now), true, false, nil
			}
			for _, k := range tasks {
				if k.delivered == now {
					waiting = append(waiting, k.mark)
				}
			}
			switch {
			case len(waiting) == 0:
			case !runs:
				began := now + r.Intn(2)
				says = began + r.Intn(20)
				ends = says + 1 + r.Intn(apart)
				runs, had, waiting = true, waiting, nil
				turns = append(turns, codexTurn{at: at(began)})
			case v1:
				had, waiting = append(had, waiting...), nil
				if says <= now {
					says = now + r.Intn(10)
				}
				ends = max(ends, says+1)
			}
			if runs && now == says {
				for _, k := range had {
					k.at = at(now)
					turns[len(turns)-1].took = append(turns[len(turns)-1].took, k)
				}
				had = nil
			}
			if runs && now == ends {
				turns[len(turns)-1].ended, runs = at(now), false
			}
		}
		// What the files say of it in that moment. A turn that is on file is
		// seen without the rule, and a call not yet answered is its caller's,
		// which works.
		written := len(turns) == 0 || !turns[len(turns)-1].at.After(at(stop))
		if runs && written {
			continue
		}
		if !written {
			turns = turns[:len(turns)-1]
		}
		a, open := &codexAgent{turns: turns}, false
		for _, k := range tasks {
			if k.delivered <= stop {
				a.given = append(a.given, k.mark)
				open = open || k.mark.at.After(at(stop))
			}
		}
		if open {
			continue
		}
		waits := a.waits()
		switch {
		case runs || len(waiting) > 0:
			if !waits {
				if unsaid++; unsaid <= 3 {
					t.Errorf("history %d (v1 %v), at %d ms: work waits, and nothing says so\ngiven %+v\nturns %+v", seed, v1, stop, a.given, turns)
				}
			}
		case apart == seconds:
			if idle++; waits {
				held++
			}
		}
	}
	if unsaid > 0 || idle < 1000 || held*200 > idle {
		t.Errorf("%d let go unsaid; of %d with nothing left, calls seconds apart, %d held", unsaid, idle, held)
	}
}
