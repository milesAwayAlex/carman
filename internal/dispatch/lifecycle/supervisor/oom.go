package supervisor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/memwatch"
)

// tellGap is how long after telling the session of a kill for memory the
// next is held, kills meanwhile told together then: a command that has
// its workers killed one after another is one message, not one each.
var tellGap = time.Minute

// oomState is what the supervisor holds of kills for memory not yet told.
type oomState struct {
	told    time.Time
	pending *memwatch.Kill
	timer   *time.Timer
}

// MemoryKilled is told by the pod's memory watcher that the kernel killed
// processes of the pod for memory (ADR new-oom-contain), the pod living
// on: it is put on the session's record (lifecycle.session.oom) and the
// session is told, between tool calls if a turn runs, else woken.
func (s *Supervisor) MemoryKilled(k memwatch.Kill) {
	s.mu.Lock()
	inTurn := s.inTurn
	s.mu.Unlock()
	s.report(context.Background(), runner.Report{Kind: runner.KindOOM, OOM: oomReport(k, inTurn)})
	s.logf("the kernel killed %d process(es) for memory: %s", k.Kills, killedWords(k))

	s.mu.Lock()
	defer s.mu.Unlock()
	o := &s.oom
	if o.pending != nil {
		m := mergeKills(*o.pending, k)
		o.pending = &m
		return // its timer tells it
	}
	if wait := tellGap - s.now().Sub(o.told); !o.told.IsZero() && wait > 0 {
		o.pending = &k
		o.timer = time.AfterFunc(wait, s.tellPendingKill)
		return
	}
	o.told = s.now()
	go s.tellKill(k)
}

// tellPendingKill tells the kills held since the last told.
func (s *Supervisor) tellPendingKill() {
	s.mu.Lock()
	k := s.oom.pending
	s.oom.pending, s.oom.timer = nil, nil
	if k != nil {
		s.oom.told = s.now()
	}
	s.mu.Unlock()
	if k != nil {
		s.tellKill(*k)
	}
}

// flushKills tells, as the pod ends, kills held for the gap, waiting as
// long as within at most.
func (s *Supervisor) flushKills(within time.Duration) {
	s.mu.Lock()
	t := s.oom.timer
	s.mu.Unlock()
	if t == nil || !t.Stop() {
		return // nothing held, or its timer tells it now
	}
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	s.mu.Lock()
	k := s.oom.pending
	s.oom.pending, s.oom.timer = nil, nil
	s.mu.Unlock()
	if k != nil {
		s.tellKillCtx(ctx, *k)
	}
}

func (s *Supervisor) tellKill(k memwatch.Kill) { s.tellKillCtx(context.Background(), k) }

func (s *Supervisor) tellKillCtx(ctx context.Context, k memwatch.Kill) {
	if err := s.D.Tell(ctx, KillWords(k)); err != nil {
		s.logf("the kill for memory could not be told to the session: %v", err)
	}
}

// mergeKills is two finds as one: the later's counts and memory, the
// first's sample (the one killed first is what the session is told of), and
// the kills added.
func mergeKills(a, b memwatch.Kill) memwatch.Kill {
	out := b
	out.Kills = a.Kills + b.Kills
	out.At, out.Largest, out.SampledAt = a.At, a.Largest, a.SampledAt
	return out
}

func oomReport(k memwatch.Kill, inTurn bool) *runner.OOM {
	o := &runner.OOM{Kills: k.Kills, Total: k.Events.Kill, GroupKills: k.Events.GroupKill,
		Limit: k.Memory.Limit, Peak: k.Memory.Peak, SampledAt: k.SampledAt, InTurn: inTurn}
	for _, p := range k.Largest {
		o.Largest = append(o.Largest, runner.OOMProcess{PID: p.PID, RSS: p.RSS, Cmd: p.Cmd, Gone: p.Gone})
	}
	return o
}

// killedWords says which process was most likely killed.
func killedWords(k memwatch.Kill) string {
	if p, ok := k.Killed(); ok {
		return fmt.Sprintf("most likely `%s` (pid %d, %s resident at %s UTC)", p.Cmd, p.PID, memwatch.Size(p.RSS), k.SampledAt.UTC().Format("15:04:05"))
	}
	return fmt.Sprintf("not one the watcher had seen: it started and was killed between two of its reads (every %s)", memwatch.Every)
}

// KillWords is what the session is told of a kill for memory in its pod:
// that it was one, which, and what to do instead of running it again.
func KillWords(k memwatch.Kill) string {
	var b strings.Builder
	n := "a process"
	if k.Kills > 1 {
		n = fmt.Sprintf("%d processes", k.Kills)
	}
	fmt.Fprintf(&b, "The pod's supervisor: the kernel killed %s of this pod for memory at %s UTC: the pod reached its memory limit of %s",
		n, k.At.UTC().Format("15:04:05"), memwatch.Size(k.Memory.Limit))
	if k.Memory.Peak > 0 {
		fmt.Fprintf(&b, " (its peak so far %s)", memwatch.Size(k.Memory.Peak))
	}
	fmt.Fprintf(&b, ". Killed: %s.", killedWords(k))
	if len(k.Largest) > 0 {
		fmt.Fprintf(&b, " The largest processes at %s UTC:", k.SampledAt.UTC().Format("15:04:05"))
		for _, p := range k.Largest {
			gone := ""
			if p.Gone {
				gone = ", gone since"
			}
			fmt.Fprintf(&b, "\n- `%s` (pid %d): %s%s", p.Cmd, p.PID, memwatch.Size(p.RSS), gone)
		}
		b.WriteString("\n")
	} else {
		b.WriteString(" ")
	}
	b.WriteString("The session and its pod go on; the command that was killed ended as \"Killed\" (signal 9, exit 137), and what it was doing is not done. " +
		"Do not run it again as it was: narrow it (the affected projects or packages, not the whole repository), " +
		"bound it (a smaller heap, such as NODE_OPTIONS=--max-old-space-size=3072; one workspace at a time; fewer workers), " +
		"or leave the whole-repository check to CI on the pull request. If the work cannot fit in this pod, say so in your task rather than running it again.")
	return b.String()
}
