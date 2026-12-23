package harness

import (
	"math/rand"
	"testing"
	"time"
)

// M8: found in review, time after time: a rule that told what became of a
// subagent's tasks from its files, and let one go unsaid in an order nobody
// had thought of. So the rule is held to a model of how Codex 0.177.4 hands
// a subagent its tasks, over many made-up histories, each looked at in some
// moments of its own, as a session's Stops do:
//
//   - a task is on its way for up to 2 s after its call said it was given,
//     then waits; an agent at rest begins a turn on what waits at once;
//   - a turn has what waits as it begins, and may take more in as it goes
//     (v1's at once); it says so on file later;
//   - an interruption, at any time, or a failure drops what the turn had
//     and had not said, and the next turn begins on what still waits; a
//     turn may fail on the first of what it had, or before it says any;
//   - a v1 call may be refused, and say of its task what one taken in does;
//   - a person may give the agent a message of their own (in words of their
//     own: the same as those of a task on its way are taken for that task);
//   - a line is written some milliseconds after what it says.
//
// Work that waits is never let go unsaid. One that has none is held only
// where something was dropped or refused since it was last at rest for
// codexBegins, and not once it has been so again.
func TestM8TheRuleOnTasksAgainstAModelOfCodex(t *testing.T) {
	base := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	const (
		begins        = int(codexBegins / time.Millisecond)
		takes, before = 1, 2 // a turn that fails, having said what it takes or before that
	)
	type task struct {
		text            uint64
		said, comes     int // when the call's mark says it was given, and when it comes to the agent
		person, refused bool
		fails           int
	}
	waited, unsaid, clean, held, dropped, stuck := 0, 0, 0, 0, 0, 0
	for seed := range int64(15000) {
		r := rand.New(rand.NewSource(seed))
		v1, apart := seed%2 == 1, []int{6, 60, 3000}[r.Intn(3)]
		if seed%30 < 2 {
			apart = 25000 // with rests between
		}
		var tasks []task
		interrupted, over := map[int]bool{}, 0
		for i := range 1 + r.Intn(6) {
			over += 1 + r.Intn(apart)
			k := task{text: uint64(1 + r.Intn(4)), said: over, comes: over + r.Intn([]int{1, 5, 2000}[r.Intn(3)])}
			switch {
			case i > 0 && r.Intn(8) == 0:
				k.person, k.text = true, k.text+100
			case r.Intn(2) == 0:
				k.said = k.comes + r.Intn(5) // the mark after the task
			}
			if r.Intn(6) == 0 {
				k.fails = 1 + r.Intn(2)
			}
			k.refused = v1 && !k.person && r.Intn(10) == 0
			tasks = append(tasks, k)
			if i > 0 && r.Intn(3) == 0 {
				interrupted[k.comes+r.Intn(2)*r.Intn(30)] = true
			}
		}
		over += 1 + r.Intn(2*apart)
		stops := map[int]bool{over: true}
		for range 3 {
			stops[1+r.Intn(over)] = true
		}
		var marks []codexMark
		var waiting, had []task
		// A turn runs from the moment it takes what waits, is on file from
		// filed, says what it had at says, and ends at ends.
		runs, filed, says, ends := false, 0, 0, 0
		// lost is the last time something was dropped or refused; rested, that
		// the agent was at rest for so long since; rests, since when it is.
		lost, rested, rests := 0, true, 0
		var last time.Time
		for now := 1; now <= over; now++ {
			mark := func(kind codexMarkKind, text uint64) {
				marks = append(marks, codexMark{kind: kind, at: at(now), text: text})
			}
			drop := func() {
				if len(had) > 0 {
					had, lost, rested = nil, now, false
				}
			}
			if runs && interrupted[now] {
				if now < filed {
					filed = now
					mark(codexBegan, 0)
				}
				drop()
				mark(codexEnded, 0)
				runs, rests = false, now
			}
			for _, k := range tasks {
				if k.said == now && !k.person {
					mark(codexGiven, k.text)
					last, rests = at(now), now
					if k.refused {
						lost, rested = now, false
					}
				}
				if k.comes == now && !k.refused {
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
				mark(codexBegan, 0)
			}
			if runs && now == says {
				for len(had) > 0 && had[0].fails != before {
					mark(codexTook, had[0].text)
					failed := had[0].fails == takes
					if had = had[1:]; failed {
						ends = now
						break
					}
				}
				if len(had) > 0 {
					ends = now
				}
			}
			if runs && now == ends {
				drop()
				mark(codexEnded, 0)
				runs, rests = false, now
			}
			if !runs && now-rests > begins {
				rested = true
			}
			if !stops[now] {
				continue
			}
			waits, open := len(waiting) > 0 || runs, false
			for _, k := range tasks {
				if k.person {
					// Whose word is on no file until it is taken up.
					open = open || k.comes <= now && runs && filed > now
				} else if !k.refused {
					waits = waits || k.said <= now && k.comes > now
				}
				// A call whose mark is not written yet is its caller's, which works.
				open = open || !k.person && k.said > now && k.comes <= now
			}
			for _, k := range waiting {
				open = open || k.person
			}
			if open {
				continue
			}
			works := func(when time.Time) bool {
				a := &codexAgent{filed: true, last: last, marks: append([]codexMark(nil), marks...)}
				return a.works(when)
			}
			bad := false
			switch {
			case waits:
				if waited++; !works(at(now)) {
					unsaid++
					bad = true
				}
			case rested || lost == 0:
				if clean++; works(at(now)) {
					held++
					bad = true
				}
			default:
				dropped++
			}
			if !waits && works(at(now+begins+1)) {
				stuck++
				bad = true
			}
			if bad && unsaid+held+stuck <= 3 {
				t.Errorf("history %d (v1 %v), at %d ms: waits %v, lost at %d, rested %v\ntasks %+v\nmarks %+v", seed, v1, now, waits, lost, rested, tasks, marks)
			}
		}
	}
	if unsaid+held+stuck > 0 || min(waited, clean, dropped) < 1000 {
		t.Errorf("of %d with work that waits, %d let go unsaid; of %d with none, %d held; of these and %d with some dropped, %d held after a rest", waited, unsaid, clean, held, dropped, stuck)
	}
	t.Logf("%d with work that waits, %d with none, %d with some dropped", waited, clean, dropped)
}
