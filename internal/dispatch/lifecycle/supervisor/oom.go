package supervisor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/memwatch"
)

// tellGap is how long after telling the session of a kill for memory the
// next is held, kills meanwhile told together then: a command that has
// its workers killed one after another is one message, not one each.
var tellGap = time.Minute

// oomState is what the supervisor holds of kills for memory (ADR
// new-oom-contain), under mu.
type oomState struct {
	// ready: the pod's own report has been taken, after which a kill may
	// be reported; early are the kills found before it.
	ready bool
	early []memwatch.Kill
	// closed: the pod ends; a kill found now is on record only.
	closed  bool
	told    time.Time
	pending *memwatch.Kill
	timer   *time.Timer
	// telling counts the tells under way, which the pod's end waits for.
	telling sync.WaitGroup
}

// MemoryKilled is told by the pod's memory watcher that the kernel killed
// processes of the pod for memory (ADR new-oom-contain), the pod living
// on: it is put on the session's record (lifecycle.session.oom) and the
// session is told, between tool calls if a turn runs, else woken. A kill
// found before the pod's own report is held until it has been taken (a
// report before it would be refused as another pod's).
func (s *Supervisor) MemoryKilled(k memwatch.Kill) {
	s.mu.Lock()
	if !s.oom.ready {
		s.oom.early = append(s.oom.early, k)
		s.mu.Unlock()
		s.logf("the kernel killed %d process(es) for memory before the pod reported: %s", k.Kills, killedWords(k))
		return
	}
	s.mu.Unlock()
	s.memoryKilled(k)
}

// earlyKillWords says the kills held for the pod's report, for a set-up
// that failed before it: "" where there were none.
func (s *Supervisor) earlyKillWords() string {
	s.mu.Lock()
	early := s.oom.early
	s.mu.Unlock()
	if len(early) == 0 {
		return ""
	}
	var n int64
	for _, k := range early {
		n += k.Kills
	}
	first := early[0]
	return fmt.Sprintf("; the kernel killed %d process(es) for memory during it (%s): %s", n, first.Memory.Cause(), killedWords(first))
}

// oomReady is told that the pod's own report was taken: the kills found
// before it are reported and told now.
func (s *Supervisor) oomReady() {
	s.mu.Lock()
	early := s.oom.early
	s.oom.ready, s.oom.early = true, nil
	s.mu.Unlock()
	for _, k := range early {
		s.memoryKilled(k)
	}
}

func (s *Supervisor) memoryKilled(k memwatch.Kill) {
	s.mu.Lock()
	inTurn := s.inTurn
	s.mu.Unlock()
	s.report(context.Background(), runner.Report{Kind: runner.KindOOM, OOM: oomReport(k, inTurn)})
	s.logf("the kernel killed %d process(es) for memory: %s", k.Kills, killedWords(k))

	s.mu.Lock()
	defer s.mu.Unlock()
	o := &s.oom
	switch {
	case o.closed:
		s.logf("the pod ends: the session is not told of this kill here")
	case o.pending != nil:
		m := mergeKills(*o.pending, k)
		o.pending = &m // its timer tells it
	case !o.told.IsZero() && tellGap-s.now().Sub(o.told) > 0:
		o.pending = &k
		o.timer = time.AfterFunc(tellGap-s.now().Sub(o.told), s.tellPendingKill)
	default:
		o.told = s.now()
		o.telling.Add(1)
		go func() { defer o.telling.Done(); s.tellKill(context.Background(), k) }()
	}
}

// tellPendingKill tells the kills held since the last told.
func (s *Supervisor) tellPendingKill() {
	s.mu.Lock()
	k := s.oom.pending
	s.oom.pending, s.oom.timer = nil, nil
	if k == nil {
		s.mu.Unlock()
		return
	}
	s.oom.told = s.now()
	s.oom.telling.Add(1)
	s.mu.Unlock()
	defer s.oom.telling.Done()
	s.tellKill(context.Background(), *k)
}

// flushKills, as the pod ends, tells the kills held for the gap and waits
// for the tells under way, until deadline at most; a kill found after is
// on record only.
func (s *Supervisor) flushKills(deadline time.Time) {
	s.mu.Lock()
	s.oom.closed = true
	var k *memwatch.Kill
	// Held for the gap: told here, its timer stopped (one that fires
	// meanwhile finds nothing held).
	if t := s.oom.timer; t != nil {
		t.Stop()
		k = s.oom.pending
		s.oom.pending, s.oom.timer = nil, nil
	}
	if k != nil {
		s.oom.telling.Add(1)
	}
	s.mu.Unlock()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if k != nil {
		go func() { defer s.oom.telling.Done(); s.tellKill(ctx, *k) }()
	}
	done := make(chan struct{})
	go func() { s.oom.telling.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.logf("a kill for memory was not told to the session before the pod ended")
	}
}

func (s *Supervisor) tellKill(ctx context.Context, k memwatch.Kill) {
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
	p, ok := k.Killed()
	if !ok {
		return fmt.Sprintf("not one the watcher had seen: it started and was killed between two of its reads (every %s)", memwatch.Every)
	}
	w := fmt.Sprintf("most likely `%s` (pid %d, %s resident at %s UTC)", p.Cmd, p.PID, memwatch.Size(p.RSS), k.SampledAt.UTC().Format("15:04:05"))
	if k.Memory.Limit > 0 && p.RSS*4 < k.Memory.Limit {
		// Small beside the limit: what ended since the sample may have
		// ended on its own.
		w += ", though it may have ended on its own"
	}
	return w
}

// heapAdvice is a Node heap to bound a command to in a pod of this
// limit: half of it, in steps of 256 MiB; none where the limit is unknown.
func heapAdvice(limit int64) string {
	mib := (limit >> 20) / 2 / 256 * 256
	if mib < 256 {
		return "a smaller heap"
	}
	return fmt.Sprintf("a smaller heap, such as NODE_OPTIONS=--max-old-space-size=%d", mib)
}

// KillWords is what the session is told of a kill for memory in its pod:
// that it was one, which, and what to do instead of running it again.
func KillWords(k memwatch.Kill) string {
	var b strings.Builder
	n := "a process"
	if k.Kills > 1 {
		n = fmt.Sprintf("%d processes", k.Kills)
	}
	fmt.Fprintf(&b, "The pod's supervisor: the kernel killed %s of this pod for memory at %s UTC: %s. Killed: %s.",
		n, k.At.UTC().Format("15:04:05"), k.Memory.Cause(), killedWords(k))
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
	b.WriteString("The session and its pod go on; the command that was killed ended as \"Killed\" (signal 9, exit 137, or its package manager's failure), and what it was doing is not done. " +
		"Do not run it again as it was: narrow it (the affected projects or packages, not the whole repository), " +
		"bound it (" + heapAdvice(k.Memory.Limit) + "; one workspace at a time; fewer workers), " +
		"or leave the whole-repository check to CI on the pull request. If the work cannot fit in this pod, say so in your task rather than running it again.")
	return b.String()
}
