package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/slots"
)

// PodEnd is how a session's pod ended, on its record (ADR 0140).
type PodEnd = records.PodEnd

// PodEndWait is how long, after the reconciler first found a session's
// pod gone, it waits for the pod's Job's end, so that the session is told
// why its pod went (the Job ends seconds after its pod, and the watcher
// records it); past it, the pod's end is put on record unknown. A Job's
// end that is there and says nothing of its pod (it succeeded) is not
// waited past. When the reconciler first found it is kept in memory: a
// dispatcher that restarts waits again.
const PodEndWait = 3 * time.Minute

// EscalateKills is the kill for memory in one task that escalates the
// task, with the facts, instead of waking its session (ADR 0140).
const EscalateKills = 3

// slotsBack is how far before a Job's end its pod's build slots are read
// when the Job's start is not known.
const slotsBack = 24 * time.Hour

// podEnd is how a session's pod ended, from its Job's end in the
// dispatcher's log and the build slots its pod held then: known false
// while no failed Job's end of it is there. Settled says that its Job's
// end is there, failed or not: a Job that succeeded says nothing of its
// pod, and nothing more is waited for (review of ADR 0140, 4).
// Nth is not counted here.
func (r *Runner) podEnd(ctx context.Context, session, pod string) (e PodEnd, known, settled bool, err error) {
	if r.JobEnds == nil || pod == "" {
		return PodEnd{}, false, false, nil
	}
	ends, err := r.JobEnds(ctx)
	if err != nil {
		return PodEnd{}, false, false, err
	}
	var j *kube.JobEnded
	for i := len(ends) - 1; i >= 0; i-- {
		if ends[i].Why != nil && ends[i].Why.Pod == pod {
			j = &ends[i]
			break
		}
		// A Job its deadline ended has its pods deleted: its end may name
		// none, and is that pod's by the Job's name and the session.
		if ofJob(ends[i], session, pod) {
			j = &ends[i]
			break
		}
		// A Job's pods are named for it (JOB-xxxxx); its session's label
		// keeps another Job's whose name begins the same out.
		if ends[i].Why == nil && ends[i].Session != "" && ends[i].Session == kube.LabelValue(session) && strings.HasPrefix(pod, ends[i].Job+"-") {
			return PodEnd{}, false, true, nil
		}
	}
	if j == nil {
		return PodEnd{}, false, false, nil
	}
	e = PodEnd{Pod: pod, At: j.Ended, Limit: j.Why.MemoryLimit}
	switch {
	case j.Why.PodReason == "Evicted":
		e.Cause, e.Reason = records.EndEvicted, clip(j.Why.PodMessage, 300)
	case j.Why.Killed == "memory":
		e.Cause = records.EndMemory
	case j.Why.Killed == "deadline":
		e.Cause, e.Reason = records.EndDeadline, clip(j.Why.Message, 300)
	}
	if r.SlotRecords != nil {
		since := j.Ended.Add(-slotsBack)
		if j.Started != nil {
			since = j.Started.Add(-time.Minute)
		}
		recs, err := r.SlotRecords(ctx, since)
		if err != nil {
			return e, true, true, err
		}
		e.Heavy = heldBy(pod, recs)
	}
	return e, true, true, nil
}

// ofJob says that a pod of a session is of the Job whose end this is, by
// the session's label and the Job's name (its pods are JOB-xxxxx), where
// the end names no pod.
func ofJob(j kube.JobEnded, session, pod string) bool {
	return j.Why != nil && j.Why.Pod == "" && pod != "" && j.Session != "" && j.Session == kube.LabelValue(session) &&
		strings.HasPrefix(pod, j.Job+"-")
}

// heldBy are the heavy commands a pod held build slots for at the end of
// the slots' records: taken, and neither given back nor left (a lapse is
// the pod gone with it).
func heldBy(pod string, recs []dispatch.Event) []records.Heavy {
	type held struct {
		records.Heavy
		lease string
	}
	var out []held
	for _, ev := range recs {
		var rec slots.Record
		if json.Unmarshal(ev.Data, &rec) != nil || rec.Pod != pod {
			continue
		}
		lease := cmpOr(rec.Lease, ev.Subject)
		switch ev.Type {
		case slots.TypeTaken:
			if !slices.ContainsFunc(out, func(h held) bool { return h.lease == lease }) {
				out = append(out, held{records.Heavy{What: clip(rec.What, 120), Since: ev.Time}, lease})
			}
		case slots.TypeGiven, slots.TypeLeft:
			out = slices.DeleteFunc(out, func(h held) bool { return h.lease == lease })
		}
	}
	hs := make([]records.Heavy, len(out))
	for i, h := range out {
		hs[i] = h.Heavy
	}
	return hs
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// memoryKills are the kills for memory on record over a task's sessions,
// earliest first, but that of the pod named.
func (r *Runner) memoryKills(ctx context.Context, taskID, but string) ([]PodEnd, error) {
	t, ok, err := r.Records.Task(ctx, taskID)
	if err != nil || !ok {
		return nil, err
	}
	var kills []PodEnd
	for _, id := range t.Sessions {
		s, ok, err := r.Records.Session(ctx, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		for _, e := range s.PodEnds {
			if e.Cause == records.EndMemory && e.Pod != but {
				kills = append(kills, e)
			}
		}
	}
	slices.SortFunc(kills, func(a, b PodEnd) int { return a.At.Compare(b.At) })
	return kills, nil
}

// counted is a pod's end with its place among its task's kills for
// memory, and those before it.
func (r *Runner) counted(ctx context.Context, taskID string, e PodEnd) (PodEnd, []PodEnd, error) {
	before, err := r.memoryKills(ctx, taskID, e.Pod)
	if err != nil || e.Cause != records.EndMemory {
		return e, before, err
	}
	e.Nth = len(before) + 1
	return e, before, nil
}

// notePodEnd puts on a session's record how the pod of its failed turn
// ended, where the reconciler did not (its supervisor said the pod was
// ending, as at an eviction with its grace): the session given back as
// it is then, and whether an end is on record.
func (r *Runner) notePodEnd(ctx context.Context, s Session) (Session, PodEnd, bool, error) {
	if e, ok := records.PodEndOf(s, s.TurnPod); ok || s.TurnPod == "" {
		return s, e, ok, nil
	}
	// Its turn failed in a pod that still runs it (the model's error): no
	// end to read.
	if s.Pod == s.TurnPod && (s.Tier == records.TierPod || s.Tier == records.TierHeld) {
		return s, PodEnd{}, false, nil
	}
	e, ok, _, err := r.podEnd(ctx, s.ID, s.TurnPod)
	if err != nil || !ok {
		return s, e, false, err
	}
	if e, _, err = r.counted(ctx, s.Task, e); err != nil {
		return s, e, false, err
	}
	s, err = r.Records.SessionEvent(ctx, s.ID, "pod.end", e, func(x *Session) error { records.AddPodEnd(x, e); return nil })
	return s, e, err == nil, err
}

// ordinal is n as "1st", "2nd", "3rd", "4th".
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

func clock(t time.Time) string { return t.UTC().Format("15:04 UTC") }

// heavyWords say the heavy commands a pod held build slots for.
func heavyWords(e PodEnd) string {
	if len(e.Heavy) == 0 {
		return "It held no build slot when it went (only commands the slots' wrapper knows take one, and the slots may be off here), " +
			"so the command that used the memory is one your last turn ran: look at what it started."
	}
	parts := make([]string, len(e.Heavy))
	for i, h := range e.Heavy {
		parts[i] = fmt.Sprintf("`%s` (since %s)", h.What, clock(h.Since))
	}
	return "The heavy commands it held build slots for: " + strings.Join(parts, ", ") + "."
}

// keptWords say what a session keeps when its pod goes, and what not.
const keptWords = "Kept: /session (your working directory, with its checkouts), this conversation, your timed messages and your child tasks. " +
	"Not kept: the turn that ran and its command's output, the home, /tmp and /work, and every process in the pod (background shells, registered commands)."

// rerunWords say what to do instead of running a heavy command again as
// it was, and when to escalate.
func rerunWords(taskID string) string {
	return "Do not run it again as it was: narrow it to the projects your change affects, bound it (one heavy command at a time, a smaller heap), " +
		"or leave a whole-repository check to CI on the pull request. If the work cannot fit in the pod, escalate: dispatcher task state " +
		taskID + " escalated 'WHY'."
}

// PodEndWords are what a session is told of its pod's end (ADR
// 0140): how it ended, the heavy commands it held build slots
// for, what is kept, and what to do now; "" when its end is not known.
func PodEndWords(taskID string, e PodEnd) string {
	var b strings.Builder
	switch e.Cause {
	case records.EndMemory:
		limit := "its memory limit"
		if e.Limit != "" {
			limit = "its memory limit of " + e.Limit
		}
		fmt.Fprintf(&b, "Your pod was killed for memory at %s: it reached %s, and the kernel ended every process in it, your harness with them. ", clock(e.At), limit)
		if e.Nth > 0 {
			fmt.Fprintf(&b, "This is the %s memory kill in your task %s", ordinal(e.Nth), taskID)
			if left := EscalateKills - e.Nth; left == 1 {
				b.WriteString("; the next one escalates it to the owner instead of waking you")
			} else if left > 1 {
				fmt.Fprintf(&b, "; the %s escalates it to the owner instead of waking you", ordinal(EscalateKills))
			}
			b.WriteString(". ")
		}
		b.WriteString(heavyWords(e) + " " + keptWords + " " + rerunWords(taskID))
	case records.EndEvicted:
		fmt.Fprintf(&b, "Your pod was evicted from its node at %s: the kubelet took it off the node", clock(e.At))
		if e.Reason != "" {
			fmt.Fprintf(&b, ", saying %q", strings.TrimSuffix(e.Reason, "."))
		}
		b.WriteString(". Your pod did not reach its own memory limit")
		if e.Limit != "" {
			b.WriteString(" (" + e.Limit + ")")
		}
		b.WriteString(": the node as a whole ran short, and other pods share it. ")
		if len(e.Heavy) > 0 {
			b.WriteString(heavyWords(e) + " ")
		}
		b.WriteString(keptWords + " If your last turn ran a heavy command, " + strings.ToLower(rerunWords(taskID)[:1]) + rerunWords(taskID)[1:])
	case records.EndDeadline:
		fmt.Fprintf(&b, "Your pod ran past its deadline and was ended at %s", clock(e.At))
		if e.Reason != "" {
			fmt.Fprintf(&b, " (%s)", strings.TrimSuffix(e.Reason, "."))
		}
		b.WriteString(". " + keptWords)
	default:
		return ""
	}
	return b.String()
}

// killsEscalation is why a task is escalated at its EscalateKills-th
// kill for memory, instead of its session being woken: the facts.
func killsEscalation(s Session, e PodEnd, before []PodEnd) string {
	times := make([]string, 0, len(before)+1)
	for _, k := range append(slices.Clone(before), e) {
		times = append(times, k.At.UTC().Format("01-02 15:04"))
	}
	limit := ""
	if e.Limit != "" {
		limit = " at its limit of " + e.Limit
	}
	heavy := "it held no build slot"
	if len(e.Heavy) > 0 {
		ws := make([]string, len(e.Heavy))
		for i, h := range e.Heavy {
			ws[i] = h.What
		}
		heavy = "its heavy commands: " + strings.Join(ws, ", ")
	}
	return fmt.Sprintf("session %s's pod was killed for memory%s, the %s memory kill in this task (UTC %s); %s. "+
		"It is not woken again blind: it keeps /session, its conversation, timed messages and children. "+
		"Setting the task open wakes it, told of the kills; or give it narrower work, or leave the whole-repository check to CI",
		short(s.ID), limit, ordinal(e.Nth), strings.Join(times, ", "), heavy)
}

// escalateKills escalates a session's task at its EscalateKills-th kill
// for memory, with the facts, and marks that kill escalated.
func (r *Runner) escalateKills(ctx context.Context, t Task, s Session, e PodEnd) error {
	_, before, err := r.counted(ctx, t.ID, e)
	if err != nil {
		return err
	}
	// Escalated first, then marked: an escalation that failed is tried
	// again at the next pass; a mark that failed after it, on a task set
	// open again, escalates it once more rather than not at all.
	if err := r.escalate(ctx, t, s, killsEscalation(s, e, before)); err != nil {
		return err
	}
	_, err = r.Records.SessionEvent(ctx, s.ID, "pod.end.escalated", map[string]any{"pod": e.Pod, "nth": e.Nth}, func(x *Session) error {
		for i := range x.PodEnds {
			if x.PodEnds[i].Pod == e.Pod {
				x.PodEnds[i].Escalated = true
			}
		}
		return nil
	})
	return err
}

// killsFirst escalates the task of a session whose failed turn's pod was
// its task's third kill for memory (ADR 0140), before anything
// else Revive would do: a wake, a try, or holding off for a turn that
// runs. It says whether it did. How the pod ended is put on record here
// when its supervisor said it was ending and the reconciler did not see
// it go; a failure to read it leaves the end unknown, and the session is
// woken as before.
func (r *Runner) killsFirst(ctx context.Context, t Task, s Session) (Session, PodEnd, bool, error) {
	if s.TurnFailed.IsZero() || s.Profile.Harness == "" {
		return s, PodEnd{}, false, nil
	}
	ns, end, known, err := r.notePodEnd(ctx, s)
	if err != nil {
		return s, PodEnd{}, false, nil
	}
	if known && escalates(end) {
		return ns, end, true, r.escalateKills(ctx, t, ns, end)
	}
	return ns, end, false, nil
}

// escalates says whether a pod's end escalates its task instead of a wake.
func escalates(e PodEnd) bool {
	return e.Cause == records.EndMemory && e.Nth >= EscalateKills && !e.Escalated
}
