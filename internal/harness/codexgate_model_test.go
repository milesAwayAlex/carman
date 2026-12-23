package harness

import (
	"math/rand"
	"testing"
	"time"
)

// M8: found in review, time after time: a rule that told what became of a
// subagent's tasks from its files, and let one go unsaid in an order nobody
// had thought of. So the rule is held to a model of how Codex 0.177.4 hands
// a subagent its tasks, over many made-up histories, each looked at in a
// moment of its own, and again when the agent has been at rest for a while:
//
//   - a task is on its way for up to 2 s after its call said it was given,
//     then waits; an agent at rest begins a turn on what waits at once;
//   - a turn has what waits as it begins, and may take more in as it goes
//     (v1's at once); it says so on file later;
//   - an interruption or a failure drops what the turn had and had not said,
//     and the next turn begins on what still waits;
//   - a person may give the agent a message of their own (in words of their
//     own: the same as those of a task on its way are taken for that task);
//   - a line is written some milliseconds after what it says.
//
// Work that waits is never let go unsaid; and an agent with none, at rest
// for codexBegins, never holds.
func TestM8TheRuleOnTasksAgainstAModelOfCodex(t *testing.T) {
	base := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	type task struct {
		text           uint64
		said, comes    int  // when the call's mark says it was given, and when it comes to the agent
		person, failed bool // a person's, of whom there is no call; one that makes the turn fail
	}
	unsaid, held, waited, rested := 0, 0, 0, 0
	for seed := range int64(60000) {
		r := rand.New(rand.NewSource(seed))
		v1, apart := seed%2 == 1, []int{6, 60, 3000}[r.Intn(3)]
		stop := 1 + r.Intn(4*apart)
		var tasks []task
		interrupted := map[int]bool{}
		for i, now := 0, 0; i < 1+r.Intn(5); i++ {
			now += 1 + r.Intn(apart)
			k := task{text: uint64(1 + r.Intn(4)), said: now, comes: now + r.Intn([]int{1, 5, 2000}[r.Intn(3)]), failed: r.Intn(6) == 0}
			if i > 0 && r.Intn(8) == 0 {
				k.person, k.text = true, k.text+100
			} else if r.Intn(2) == 0 {
				k.said = k.comes + r.Intn(5) // the mark after the task
			}
			tasks = append(tasks, k)
			if i > 0 && r.Intn(3) == 0 {
				interrupted[k.comes] = true
			}
		}
		a := &codexAgent{given: map[uint64]int{}, took: map[uint64]int{}, events: map[uint64]int{}}
		var waiting, had []task
		// A turn runs from began, which is on file a little later; it says
		// what it had at says, and ends at ends.
		runs, filed, says, ends := false, 0, 0, 0
		for now := 1; now <= stop; now++ {
			end := func() { a.working, a.ended, runs, had = false, at(now), false, nil }
			if runs && interrupted[now] && now >= filed {
				end()
			}
			for _, k := range tasks {
				if k.said == now && !k.person {
					a.given[k.text]++
					a.last = at(now)
				}
				if k.comes == now {
					waiting = append(waiting, k)
				}
			}
			if !runs && len(waiting) > 0 {
				filed = now + r.Intn(4)
				says = filed + r.Intn(20)
				ends = says + 1 + r.Intn(apart)
				runs, had, waiting = true, waiting, nil
			} else if runs && len(waiting) > 0 && (v1 || r.Intn(3) == 0) {
				had, waiting = append(had, waiting...), nil
				if says < now {
					says = now + r.Intn(10)
				}
				ends = max(ends, says+1)
			}
			if runs && now == filed {
				a.began, a.working = true, true
			}
			if runs && now == says {
				failed := false
				for _, k := range had {
					a.took[k.text]++
					failed = failed || k.failed
				}
				if had = nil; failed {
					ends = now
				}
			}
			if runs && now == ends {
				end()
			}
		}
		// A call whose mark is not written yet is its caller's, which works.
		waits, open := len(waiting) > 0 || runs, false
		for _, k := range tasks {
			if !k.person {
				waits = waits || k.said <= stop && k.comes > stop
				open = open || k.said > stop && k.comes <= stop
			}
		}
		person := false
		for _, k := range append(waiting, had...) {
			person = person || k.person // its own caller's word is on no file until it is taken up
		}
		if open || person {
			continue
		}
		if waits {
			if waited++; !a.works(at(stop)) {
				if unsaid++; unsaid <= 3 {
					t.Errorf("history %d (v1 %v), at %d ms: work waits, and nothing says so\n%+v\n%+v", seed, v1, stop, tasks, *a)
				}
			}
		} else if rested++; a.works(at(stop).Add(codexBegins + time.Millisecond)) {
			held++
		}
	}
	if unsaid > 0 || held > 0 || waited < 5000 || rested < 5000 {
		t.Errorf("of %d with work that waits, %d let go unsaid; of %d at rest since, %d held", waited, unsaid, rested, held)
	}
}
