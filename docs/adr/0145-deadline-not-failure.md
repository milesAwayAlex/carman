# 0145: A session's pod at its deadline is not a failure; one wake per session

Status: Proposed (2026-12-11). Amends ADR 0099 (a session's pods and its
wakes), ADR 0136 and ADR 0140 (how a pod's end is read and told), and the
change that withholds a Job the dispatcher ended on purpose (8743ff9).

## Context

On 2026-12-11 the owner was told three times that a Job of an agent's
had failed, and none was a failure of work:

1. 09:03 UTC, "agent-lead failed: DeadlineExceeded, exit code 0,
   Completed, killed for its deadline". A lead session's pod
   (`lifecycle-start-5e5f4df7-...`) had run since 12-10 21:03 and reached
   its Job's deadline (`sessions.podDeadline`, 12h). The session was idle
   and held, with two registered commands (watchers given `--timeout
   24h`). Its supervisor, ended, ended the commands and told the session
   their ends (exit 143), which woke it in a new pod at once; it started
   its watchers again and was fine.
2. 09:18 UTC, "agent-lead failed: BackoffLimitExceeded, exit code 1".
   Those two messages were routed in the same second, by two of the
   dispatcher's goroutines. Each looked for a wake of the session already
   open, found none, and submitted its own (`message/1211-0903-a2fe...`,
   `message/1211-0903-8e7c...`); only then was the first message recorded
   as waiting "by the task already open for it". Both Jobs were made. The
   second pod found the session's volume held by the first, waited the
   fifteen minutes a pod waits for it, and failed; its message had been
   taken by the first pod.
3. 19:22 UTC, "agent-director failed: DeadlineExceeded, killed for its
   deadline". The owner's conversation director/main, idle while he was
   away, reached its pod's deadline (`sessions.attended.podDeadline`,
   24h).

The deadline is the design's: one pod of a session runs at most
`podDeadline` (ADR 0099, ADR 0118 §7), and the session goes on in the
next. A held pod is no exception: a registered command outlives the pod
only by being ended with it and telling the session so. What follows an
end is in place already: a turn the end cut is on record as failed (the
supervisor's report, or the reconciler's, ADR 0136) and Revive wakes the
session three times, then escalates its task (ADR 0099, 0140); the
commands' ends wake it (ADR 0099); a message wakes an idle one. The
notice of the Job's end did not know that, and said "failed".

The change that withholds a Job the dispatcher ended on purpose (8743ff9)
kept "a Job that fails of itself, its pod's own deadline included" told.
ADR 0140 put a deadline among the causes a session is told of, but the
reconciler matched a Job's end to the pod by the pod it names, and the end
of a Job its deadline ended names none (its pods were deleted), so it was
not found.

## Decision

**A session's pod ended by its Job's deadline is an ordinary end of the
pod.** A `job.ended` of a Job that ran a lifecycle session's pod (its
`session` label: a start, wake, attach or message wake) and that the
cluster says was killed for its deadline, and that the dispatcher did not
end on purpose (no `job.ending` mark), is not told where the session
runner runs (which puts it on record and tells of cut work; without it,
it is told as before): its notice is recorded
as `notice.withheld` with `pod_deadline` (why), titled "a session's pod
reached its deadline", and is not damped. `dispatch status` shows it as
ended at its deadline. A Job of no session at its deadline (the backup, a
CronJob's) is told as before, as is a session's pod that failed of itself.
A scheduled routine's run among them is withheld too: a run its pod's end
cut is failed by Revive, which is told as the routine's failure.

**The runner puts the end on the session's record, and tells the owner
only of cut work nothing takes up.** Each minute, after the reconciler,
`PodDeadlines` reads the latest Jobs' ends (those of the last day) for
such a pod's. Once the session's record has taken the pod's end (it no
longer has the session on that pod, or five minutes have passed:
`PodEndWait`, 3m, and 2m), it records `lifecycle.session.pod.deadline` with the Job,
the pod where known, how long it ran, whether a turn was cut (the failed
turn's pod is the Job's, or the record still had the session in a turn
there), the registered commands that ran when it ended, what wakes the
session now (it runs again in another pod; a wake of it on its way;
Revive, for a cut turn of an open task; its commands' ends; nothing until
the next message), and whether what was cut is taken up by itself. The
pod's end goes on the session's record (`PodEnds`, cause `deadline`, its
Job, `noted`), once: the transaction that records it refuses a second (a
later pass, another dispatcher), and the same end read again by the
reconciler keeps the mark.

Where a turn was cut and nothing takes it up by itself (its task is not
open: waiting on something of its own, escalated, or held, which Revive
does not wake), the owner is told so by a message from the dispatcher. What he is to be
told is put on record with the end first (`untold`); a pass then takes
the tell on record for two minutes (`telling`, a lease: no other pass or
dispatcher tells it meanwhile), sends it, and clears it on record
(`lifecycle.session.pod.deadline.told`). A message that failed, or a
dispatcher stopped before it went, is sent at a later pass once the lease
has passed; one that went whose clearing failed is not sent again by that
process (by another only after the lease, at least once):

> Session 5e5f4df7 of task T (TITLE, agent lead): its pod reached its
> Job's deadline at 2026-12-11 09:03 UTC, after 12h0m0s and ended during a
> turn, which was cut. Its registered commands ended with it: ...
> Nothing wakes it again by itself: nothing: its task T is waiting, and
> the dispatcher wakes a cut turn's session only for an open task. To have
> it go on, send it a message (dispatcher send session/ID 'GO ON'), or set
> its task open; `dispatcher task show T` shows it.

A cut turn of an open task is taken up by Revive, whose wake says the pod
ran past its deadline (ADR 0140) and, after three tries, escalates the
task with why; a wake that fails is a Job that fails of itself, told as
before. A session that has ended, or a scheduled run, is not told here.

The reconciler (ADR 0140) now also matches a Job's end that names no pod
to the session's pod by the Job's name (its pods are `JOB-xxxxx`) and the
session's label, so that a pod its deadline ended and the reconciler found
gone is on record with that cause.

**Two wakes of one session at once start one pod.** A message for a
session with no pod looks for a wake of it already open and submits its
own under the session's lock in the database
(`Store.Exclusive("message.wake/SESSION")`, a Postgres advisory lock): from
the look to the record of the task it submitted (`message.task`), one
holder at a time, whichever goroutine or dispatcher routes it. The second
message finds the first's task and waits on it ("by the task already open
for it") before any Job is made. The lock is held by a connection of its
own, made for it apart from the dispatcher's pool and closed after (its
end frees the lock), so that holders and waiters of any number of keys
take none of the pool's connections, which the holder's work uses: a lock
held in a pooled connection deadlocked as soon as as many sessions were
woken at once as the pool has connections (review, 1). A connection is
made per wake of a session with no pod, a few milliseconds; the look and
the submit take milliseconds.

**A wake's Job made in a race that finds the session taken ends well.**
A message's wake whose pod finds the session's volume held asks the
dispatcher, every ten seconds while it waits (report kind `taken`, with
the pod that holds it as the volume's lock names it, and when its wake
was asked), whether the holder has taken the session. It has when the
session's record has it on that pod (in a pod or held, not ended) and that
pod was woken no earlier than this wake was asked: such a pod took the
wake's message at its start, or takes it as it listens. Then the waiting
pod ends at once with exit 0, saying why in its log, and the dispatcher
records the note (`lifecycle.session.wake.taken`: the pod, the holder, when
each was asked and woken, the message). The Job succeeds; nothing is told.
The pod before, still ending, was woken before the wake was asked: the pod
waits for it as before. If the holder ends before taking the message after
all, the message is a lost one, and the runner wakes the session again
with it (ADR 0136, review M1). A wake that never finds the volume, nor the
session taken, still fails after fifteen minutes.

## Consequences

- The three notices of 2026-12-11 would not have been sent. Each end is
  in the dispatcher's log as `notice.withheld` (`pod_deadline`) and
  `lifecycle.session.pod.deadline`; with the lock, the second message
  would have waited on the first's wake, and no second Job been made.
- The owner hears of a pod's deadline only where it cut a turn that
  nothing takes up, or where Revive's tries end in an escalation.
- A pod that reaches its deadline while the owner is attached to it ends
  under him as before (ADR 0118 §7); going to it again wakes it. This is
  not told either.
- `podDeadline` stays what bounds one pod: 12h for sessions, 24h for the
  owner's conversations. A registered command's `--timeout` longer than
  what is left of its pod's deadline is cut at the deadline, and its end
  wakes the session; the session starts it again if it still needs it.
- The lock holds no row; a dispatcher that dies holding it frees it with
  its connection. Each wake of a session with no pod opens one more
  connection to the database while it is made (and a connect), outside
  the pool's bound: wakes of many sessions at once use as many connections
  more. A hook on the pool's connections (none today) would not apply to
  it.
- An end is looked for among the latest 500 Jobs' ends of the last day: a
  dispatcher away longer, or a day with more Jobs, can miss one, whose
  notice is withheld all the same. Its key names the schema, so trials and tests on one
  database do not share it.
- A wake started for an attach (the owner going to a conversation) or to
  compact does not ask whether the session is taken: an attach wake is
  his, and a compaction's ends at once on a held volume as before.
- Checked: `internal/dispatch/pgxdispatch/lifecycle_messages_test.go`
  (eight messages for one session sent at once through two dispatchers
  on one database make one wake's task, the rest waiting on it; without
  the lock seven or eight were made; `Exclusive` holds one holder at a
  time per key, six keys held at once on a pool of two connections each
using the pool, no other key held up, and a wait ends with its context);
  `internal/dispatch/lifecycle/runner/taken_test.go` (taken only by the
  session's pod woken since the wake was asked; not by the pod before,
  another pod, a session gone hot; a pod of another session refused);
  `cmd/dispatcher/supervise_test.go` (a waiting wake asks, goes on asking
  after an error or a no, and ends with no unlock and no error when told
  the session is taken; never told, it fails as before);
  `internal/dispatch/notice/deadline_test.go` (a lead's and the owner's
  conversation's pods at their deadline withheld as such, not damped; a
  Job of no session at its deadline and a session's pod killed for memory
  told; without the session runner, told as before);
  `internal/dispatch/lifecycle/runner/deadline_test.go` (a held
  pod's end, on record once its last reports are in, with its commands
  and what woke it, not told, not twice; a cut turn of an open task taken
  up by Revive, which says the deadline, and of a waiting task told to
  the owner once; a tell that failed on record and told at a later pass,
  once; a tell another took not told again while its lease runs; an idle pod's on record after the wait for its record;
  the reconciler's read of a deadline Job's end that names no pod).

## Open points

- A message's wake and an attach wake of the same session can still both
  be made; the second pod waits for the volume (an attach wake's does not
  ask whether the session is taken).
- `dispatcher run --detach --timeout` could say, when a command's timeout
  goes past its pod's deadline, when the pod will end.
