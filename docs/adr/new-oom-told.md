# new-oom-told: A session woken after its pod was killed for memory is told so, and is not retried blind

Status: Proposed (2026-12-10). Amends ADR 0099 (Revive's wake of a failed
turn) and ADR 0136 (the note of commands that ended with a pod).

## Context

On 2026-12-09 and 12-10 the pods of two lead sessions were killed for
memory eight times: one session five times in two hours (12-09 22:31,
22:36, 22:51; 12-10 00:14, 00:23), the other three (12-10 00:35, 00:44,
08:45). Each kill was a type check or a test run reaching the pod's 8Gi
limit; with `memory.oom.group` set, the kernel ended every process in the
container, the harness with them.

The dispatcher knew the cause three seconds after each kill: the Job's
end (`job.ended`) carries `termination: OOMKilled`, `killed: memory`. The
session path did not read it. The reconciler, finding the pod gone, put
the turn on record as failed with the fixed words "its pod ended during
the turn", and Revive woke the session about three minutes later with:

> The dispatcher: your last turn did not finish (its pod ended during the
> turn). Go on with your task T from where it stopped (try 1 of 3). ...

So the session ran the same command again. Its count of tries was reset
by any turn that ended well, so nothing stopped the loop, and neither task
was escalated.

Two more defects were found on the way. Revive sent "try 2" and "try 3"
to sessions that were already working again in a new pod: the failed-turn
mark clears only when the next turn ends well, so a revived turn longer
than 8 minutes was sent a second "your last turn did not finish", and one
longer than about 40 minutes would have had its task escalated (five such
tries since 12-09). And the owner's notice of the failed Job ("agent-lead
failed ... OOMKilled, killed for its memory") did not say that the session
would be woken again.

The decision on what to build is in `/share/oom/REPORT-t1210-2210.md`
(section 3, item 1). Containing the kill to one process (the kubelet's
`singleProcessOOMKill`), build slots on, and per-pod measurement are
separate items there.

## Decision

**The reconciler takes the cause of a pod's end from its Job's end.** The
Job watcher's `job.ended` now carries the session its Job ran (`session`,
from the Job's labels) and its container's memory limit
(`why.memory_limit`, from the last pod's spec). When the reconciler finds a
session's pod gone, it reads the latest Jobs' ends for that pod
(`why.pod`) and puts on the session's record a `PodEnd`: the pod, when its
Job ended, the cause (`memory` for `OOMKilled`; `evicted` when the pod's
reason is `Evicted`, with the kubelet's words; `deadline` for the Job's
deadline), the limit, and the heavy commands the pod held build slots for
when it went. Those come from the build slots' log (ADR 0133): each
`slot.taken` of that pod not followed by its `slot.given` or `slot.left`.
A kill for memory is numbered among its task's kills, counted over all
of the task's sessions (`Nth`). The failed turn keeps the pod it ran in
(`TurnPod`). The Job ends seconds after its pod, so the reconciler waits
for its end up to `PodEndWait` (3 minutes after it first found the pod
gone) and then goes on without it, as before. The same end read again
keeps its number and its escalation.

A pod whose supervisor said it was ending (an eviction with its grace)
is not seen by the reconciler; Revive, before it wakes the session, looks
up the end of the failed turn's pod the same way and records it.

**Revive's message says it.** For a kill for memory:

> The dispatcher: your last turn did not finish. Your pod was killed for
> memory at 08:45 UTC: it reached its memory limit of 8Gi, and the kernel
> ended every process in it, your harness with them. This is the 1st
> memory kill in your task T; the 3rd escalates it to the owner instead of
> waking you. The heavy commands it held build slots for:
> `scripts/typecheck.sh` (since 08:42 UTC). Kept: /session (your working
> directory, with its checkouts), this conversation, your timed messages
> and your child tasks. Not kept: the turn that ran and its command's
> output, the home, /tmp and /work, and every process in the pod
> (background shells, registered commands). Do not run it again as it was:
> narrow it to the projects your change affects, bound it (one heavy
> command at a time, a smaller heap), or leave a whole-repository check to
> CI on the pull request. If the work cannot fit in the pod, escalate:
> dispatcher task state T escalated 'WHY'. Go on with your task T from
> where it stopped (try 1 of 3).

The second kill says "the next one escalates it". With no slot held, the
message says so, and that the command was one the last turn ran. An
eviction is said as such, with the kubelet's words, as the node running
short and not the pod's own limit; it is not counted as a kill for memory.
A deadline is said with the Job's words. A pod whose end is not known is
told as before. The note of registered commands that ended with the pod
(ADR 0136), which wakes a session that was between turns, carries the
same words.

**The third kill for memory in a task escalates it instead of waking the
session**, at once, with the facts: the limit, the times of the three
kills, the heavy commands, and what the session keeps. Its kill is marked
escalated, so that the owner who sets the task open has the session woken,
told of the kill, and a fourth kill escalates again. A third kill while
the session was between turns is put on record as a failed turn ("its pod
was killed for memory between turns") and the note is not sent, so that
Revive escalates it the same way and wakes it, told, when the owner sets
the task open. A task waiting on something of its own is escalated at its
third kill as well. A failure to escalate is tried again at the next pass.

**Revive sends no further try, and does not escalate, while the revived
session is in a turn** (its record on a pod, in a turn), **or while a wake
of it is on its way** (the note of its commands waiting for room or a
place). The failed-turn mark stays until a turn ends well, as before; if
the revived turn fails, the tries go on from where they were. The hold is
bounded: once an hour (HoldLimit) has passed with nothing heard of the
session (no model request, no wake, no try), a turn that asks nothing of
the model or a wake that does not come has its task escalated, once
(an owner's conversation is held on, as it may wait on him in its turn; a
scheduled run is failed). A wake whose pod is killed before a turn began
in it makes that pod the failed turn's, so that the session is told of
its end, and its task escalated at its third kill.

**The owner's notice of a failed session Job says what follows**: for a
kill for memory, the limit ("killed for its memory at its limit of 8Gi");
for an eviction, that the node ran short; and that, if the session was in
a turn or had commands running, the dispatcher wakes it again (a few
minutes after the pod is found gone, later on a later try) and tells it why
its pod ended (and, for memory, not to run the same command again, and
that at the task's third kill the task is escalated instead). A scheduled
routine's run is said not to be woken again: its run is failed, and the
next starts afresh.

## Consequences

- A session woken after a kill knows the cause, the limit, how many kills
  its task has had, and which heavy commands ran; the five-kills loop ends
  at the third kill with the owner told the facts.
- The count is per task and is not reset by a turn that ends well, unlike
  the tries. It is kept on the sessions' records (the latest ten ends of
  each), so a hand-over carries it.
- Revive reads the latest 500 Jobs' ends for a failed turn whose pod has
  gone and whose end is not on record, at most once a minute per such
  session; a turn that failed in a pod that still runs it (the model's
  error) is not looked up. When the log cannot be read the session is woken
  as before.
- The heavy commands are known only where the build slots are on or in
  mode record and the command goes through their wrapper. With the slots
  off, the message says that none was held.
- A pod gone without its Job's end (a Job deleted by hand, or not yet
  ended) is put on record up to three minutes later than before; one whose
  Job is on record as succeeded is not waited for. When the reconciler
  first found a pod gone is kept in memory, so a dispatcher that restarts
  waits again.
- Containing a kill to the process that overran (the kubelet's
  `singleProcessOOMKill`) is a separate decision; after it, a kill for
  memory would end one command, not the pod, and would not reach this
  path.
