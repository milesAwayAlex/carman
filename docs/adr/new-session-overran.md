# new-session-overran: A session's pod whose Job runs past its deadline is held, not overrun

Status: Proposed (2026-12-18). Amends ADR 0146 (a session's pod at its
deadline is an ordinary end, told once) and ADR 0099 (a wake's attempt
timeout is its pod's deadline and ten minutes), and adds to the
dispatcher's contract (ADR 0039) one event acted on from outside.

## Context

Twice a session's pod was told to the owner as a task that "ran too long
... counted failed; the dispatcher never heard that its Job ended", and
its Job then ended by its own deadline, told correctly as an ordinary end
(`notice.withheld`, `pod_deadline`, ADR 0146):

1. `message/1216-2147-742c9928c582`, the wake of a lead session's pod:
   started 2026-12-16 21:47:51Z, `task.overran` and `task.failed` at
   12-17 09:57:51Z (12h10m), its Job ended `DeadlineExceeded` at 11:53:24Z
   (14h05m33s).
2. `lifecycle-attach/689bc97c-.../1797457673`, an owner's conversation:
   started 12-16 21:47:53Z, overran at 12-17 21:59:01Z (24h11m), its Job
   ended at 23:53:20Z (26h05m27s).

The two limits are set from the same number. The runner makes a session's
Job with `activeDeadlineSeconds` its pod's deadline (`podDeadlineOf`: 12h,
24h for the owner's conversations) and submits its attempt, or a
message's wake asks `Place`, with `TimeoutOf`: that deadline and ten
minutes, counted from `task.started`, a moment before the Job's
`status.startTime`. Both events of the log say `attempt_timeout`
43,800s and 87,000s. So the rule "the Job's own deadline fires first"
held on paper, by ten minutes.

It did not hold on the cluster. Kubernetes applies a Job's
`activeDeadlineSeconds` when its Job controller next syncs the Job: at a
timer it sets for the deadline, or at a change of the Job or its pods, or
when the controller starts again. Every earlier session Job at its
deadline in the log ended 3-13 seconds late; these two, made in the same
minute, both ended 2h05m late, at xx:53:2x twelve hours apart. What made
them late is not known, and the log fits two readings: the controller's
timer lost time (it counts the node's monotonic time, which stops while a
node is suspended; the log has stretches of 10-17 minutes with no event
at all that night, adding up to about two hours), or the timers were lost
and each Job was ended at the next event that made the controller look at
it (the second at 23:52Z, when the node was restarted, in a maintenance
window; nothing in the log says what made it look at the first at
11:53Z). Either way the dispatcher counts by the clock, and its limit
passed first.

No grace fixes that: in the first reading the lateness is the time the
node was suspended, in the second the time to some later event, and
neither is bounded by anything the dispatcher knows; a grace of hours
would delay as much the telling of a pod that really hangs.

## Decision

**An overrun of a session pod's attempt is held while the cluster says
its Job still runs past its deadline.** Of the two ways the brief named
(the limit from the deadline plus a grace, or the overrun held while the
Job is known running), the second, because the first cannot be made to
hold (above).

- The dispatcher's contract gains `task.overdue` (`dispatch.TypeOverdue`),
  emitted from outside as `task.finished` is: subject the task, data
  `{attempt, until, why}`. While its attempt is the task's current one
  and running, the attempt is not overrun before `until` (the later of
  its own limit and its holds); nothing else changes, and no transition is
  recorded: the event is the record. A hold of another attempt, or of a
  task not running, does nothing; a new attempt starts with none (the
  in-memory dispatcher and Postgres alike: `tasks.held_until`, migration
  0008). `task.*` events are the dispatcher's and the owner's alone to
  emit through the API, as before.
- The session runner, each minute and first in its pass (`HoldOverdue`,
  before the reconciler and `PodDeadlines`, so that their time does not
  put it off), lists the cluster's Jobs of sessions' pods
  (`lifecycle=session`, its own by the client's selector). One that has
  not ended (no `Complete` or `Failed` condition), that names its
  attempt, and whose `status.startTime` plus `activeDeadlineSeconds` is
  five minutes away or past, has its attempt held twenty minutes ahead,
  renewed once less than half is left: `task.overdue` with the Job, how
  far past its deadline it is and the deadline by the cluster's clock.
  Holding from before the deadline puts the hold in the log fifteen
  passes before the attempt's limit (ten minutes after the deadline), so
  that a pass or two late, or a stall of the dispatcher across the
  deadline, does not let the limit pass first; a Job the cluster ends on
  time is held for nothing, as its end comes first.
- **What is told.** The Job's own end, when the cluster gets to it, is
  the one end told, as ADR 0146 says: a `job.ended` killed for its
  deadline, withheld, and the pod's end put on the session's record.
  Nothing is told while the hold runs.
- **A task that really hangs is still told.** The runner does not hold
  an attempt whose Job the cluster no longer has, or has ended without
  the dispatcher hearing of it: the attempt is overrun at its limit and
  told "ran too long", as before. Nor one whose Job has run twice its
  deadline: the last hold passes within twenty minutes after that, and
  the overrun is told. So a pod that hangs while its Job runs on is told
  up to its deadline again later than before (12 hours more for a
  session, 24 for an owner's conversation; before, ten minutes after its
  deadline): the runner has only the clock to tell a late cluster from a
  hang, the lateness seen was two hours, and a tighter bound would bring
  back the false "ran too long" whenever the cluster is later than it.
  A dispatcher that cannot list the Jobs holds nothing, and the overrun
  is told as before.

Reversible: the hold's numbers (five minutes before, twenty, twice the deadline)
are constants of `runner/overdue.go`; without the runner (no cluster) no
hold is made and the dispatcher behaves as before. The column is nullable
and an older build ignores it.

## Consequences

- The two notices above would not have been sent. Each attempt would
  have been held from 11h55m on, its Job's end at 14h05m (26h05m) withheld
  as a pod's deadline, the session's record taking the end.
- A pod ends later than `podDeadline` by the clock whenever the cluster
  is late; the dispatcher no longer pretends otherwise. The pod still
  ends by its Job's deadline as the cluster counts it; the dispatcher
  does not end it itself, which would need a right to change Jobs it
  does not have (a change to the Job, an annotation, would make the
  controller sync it and end it at once; that is a new right, the owner's
  word, and not taken).
- The log has a `task.overdue` every ten minutes or so while a pod runs
  past its Job's deadline: `dispatcher log --type task.overdue` shows when
  the cluster ran late, and by how much.
- An attempt held past its limit holds its place in its pool as it did
  while it ran: it runs.
- A dispatcher down across the fifteen minutes before an attempt's limit
  may overrun the attempt before the runner's first pass after its
  start; that is told as before. A hold that comes after its attempt was
  overrun does nothing and is not reported.
- Checked: `internal/dispatch/dispatchtest/suite.go`
  (`R10_AnAttemptKnownRunningIsHeldNotOverrun`, both dispatchers: overrun
  at its hold's end, not at its limit; another attempt's hold and an
  earlier one do nothing; a held attempt that finishes is done; a hold
  from before a start holds nothing); `internal/dispatch/lifecycle/runner/overdue_test.go`
  (the 12-16 lead pod's Job: not held six minutes before its deadline,
  held at five, not again each pass, renewed with half left, still held
  two hours on, not once ended; a Job that ended, a volume's, one of no
  attempt and one at twice its deadline never held; a hold the log
  refused is an error and made at the next pass; and the runner's hold,
  through the in-memory dispatcher's own `Emit`, keeps an attempt past its
  limit from being overrun). The Postgres dispatcher runs the same suite
  where `scripts/test.sh` has Postgres.

## Open points

- A Job of a run for a message on an agent with no lifecycle, or of a
  routine, has the same two limits (its template's deadline and
  `Overrun`) and could be late the same way; it is not held here.
- The overrun's notice could say, where the runner held the attempt,
  how long the Job ran past its deadline.
