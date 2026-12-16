# new-scheduled-held: A scheduled run held before it starts waits for its start; its time runs from its start, and one never started did not run

Status: Proposed (2026-12-16). Amends ADR 0103 (a scheduled routine as a
session: "its deadline the tick's") and adds to ADRs 0043 and 0059 (what
did not happen, and a start later than `startWithin`) and ADR 0141 (what
the disk's hold does to a scheduled run).

## Context

A lifecycle agent's daily routine, scheduled at 14:00 with a run of 2h10m
and `startWithin` of 12 hours, failed one day without ever running. Its
tick's start made the routine's task with a deadline of 2h10m from the
tick (16:10) and waited for it until that and the wrap-up's 15 minutes;
the task's session was made at once, and its start waited for disk (ADR
0141: the disk where sessions' volumes are had been under `admitBelow`
since 13:39 and stayed so all day). At 16:25 the tick was woken by its
deadline, the routine's task was finished failed ("passed its time with
the routine unfinished"), and the owner was told the routine failed. The
tick's `start_by` (02:00 the next day) was never used: the tick's own task
had started at 14:00, as a tick of a lifecycle agent holds no place and
waits for its routines.

The wait was the platform's (the disk's hold; equally a full sessions'
pool, the admission rule, a model no account has room for, room among the
agent's sessions), and the run had not begun. Counting it against the
run's time made a run that never started a failure.

The owner's rule (2026-12-16): a scheduled run that has not started for a
reason of the platform's does not count that wait against its time: its
deadline runs from when its session starts, and it waits until its
schedule's `start_by` or the schedule's next run, whichever is first. If
it still has not started then, it is recorded and he is told once that it
did not run and why (the hold and since when), not that it failed. A run
that started and then ran out of time fails as before. Every kind of
scheduled start is to be checked for the same fault.

## Decision

### 1. A routine as a lifecycle task: its time runs from its session's start

- **The task.** The first routine of a tick is made with the run's time
  to run from its start (`records.Task.RunFor`, the tick's attempt
  timeout) and no deadline. As the dispatcher starts its session's pod
  (the runner's Job for the start, `lifecycle.session.starting`, which
  comes only once the disk's hold, the pool, the admission rule and room
  among the agent's sessions have let it), the records set its deadline,
  in the same transaction: that moment and `RunFor`
  (`lifecycle.task.began`, with how long it waited since its making).
  `dispatcher task show` says `2h10m0s from its session's start` until
  then. A task is made with `RunFor` or with a deadline, never both.
- **Several routines in a tick** share one time, as they did in the one
  Job that ran them all, but a hold before any of them is not counted:
  each routine after the first is made with what is left of the run's
  time (the timeout less what those before it ran, each from its start
  to its end; a deadline the owner extended counts from the extension,
  his grant being new time) to run from its own start, and the rule for
  its start below. One with nothing left is not begun, and the tick fails as
  before ("passed its time before the routine began"): that run started
  and ran out of time.
- **Its time to start.** The tick waits for a routine's start until the
  earlier of its `start_by` (the schedule's `startWithin`; the first
  routine's only, as it bounds the run's start) and the schedule's next
  tick (the starter reads it from the schedule the
  tick's ID names) of those still ahead when the routine's task is made.
  With neither (none known; or both past: the tick's own task held in its
  pool past its `start_by`, which the dispatcher told as not started and
  then starts late as a Job's tick, ADR 0059, or routines before it that
  ran long), the routine has its own time (what is left of the run's)
  from its making to start.
- **The tick's wait.** Not begun, the tick waits for the routine's end
  until its time to start, or sooner, after the time the run would have
  from now and the wrap-up's length, to read again whether it has begun
  (and so has a deadline): woken so, it waits on. Begun, it waits until
  the deadline and the wrap-up's length, as before; woken past that, a run
  that started and ran out of time fails as before.
- **Not run.** Not begun by its time to start, the routine did not run.
  The records cancel its task and record `lifecycle.routine.not-run` in
  one transaction (`records.Service.NotRun`), refused if its run began
  since the tick read it (the tick then reads it again and waits for it):
  so no run that began is told as not run, and none ended so goes untold.
  The event is recorded once (its ID the task's),
  with the tick, the routine and agent, until when it waited and by what
  (`start_by`, the next run, its own time), why its session did not start
  and since when (the disk's hold in its own words, which say since when
  the hold is in force, and since when this session waited; room; the
  admission rule's reason; a full pool; a start that failed), the
  schedule's next run, and the routines after it, which do not run in this
  tick. The owner is told once from that event ("The routine R of A did
  not run": its session never started, why, since when, until when,
  "nothing of it ran, and it did not fail"). The routine's task's result
  is `did not run: ...`, which is not told again (a cancelled routine's
  end gives no notice). Its session ends with it, and its start's task,
  still waiting in the dispatcher, is ended there (failed, as a start of
  an ended session is refused), so that it is not shown held for disk
  for the rest of the hold.
  The tick's own task in the dispatcher ends `failed` with the message
  `the routine R did not run: ...`: the dispatcher has no third end, its
  `task.failed` is not told, and adding one is a migration of the
  dispatcher's tables for a word in `dispatch status` (reversible later).

### 2. A dispatched CronJob template: its time already runs from its start

A tick of a schedule whose class is a suspended CronJob (`dispatched:
true`, the dreamer, the backup, the warm job, the usage reading) is a task
that waits pending while a full pool or the admission rule (a window, a
refused model, an account) holds it; its attempt timeout, and so the Job
it makes and its `activeDeadlineSeconds`, are counted from its
`task.started`, after those holds. The disk's hold does not hold Jobs (ADR
0141). So the fault above cannot happen to it: a Job's tick held before it
starts is never failed for that wait. (A suite test holds a task past
its `start_by` and longer than its timeout, and finds it overrun only its
timeout after its start, on both implementations.)

It differs on one point, by ADR 0059: not started by its `start_by`, it is
told once as not started (`task.not-started`: "was to start by ... and has
not; it is still waiting to", why it is held), and still starts late,
rather than not at all. That stays: the chart's scheduled Jobs (a backup,
the warm image, the usage reading, a routine run as a Job) do the work of
the latest state whenever they run, so a late run is the same run, and
ADR 0059 chose that over dropping a night's backup. Its notice now also
says since when it has waited (its tick, which its ID names) and that its
time counts from its start. The schedule's next tick does not end it: an
earlier tick still held is started too when the hold ends, as before.

Reversible: if the owner wants a Job's tick to end unrun at its `start_by`
(or the next tick) as a routine's does, that is a dispatcher-wide change
of `StartBy`'s meaning (it is also a trigger's and `dispatcher submit
--start-within`'s) and of a final state, for a decision of its own.

### 3. A queue item: no time to start by, and no deadline counted before its start

An item of the owner's queue is no schedule's run: it has no `start_by`
and no next run, and is sent when the queue has room. Sent to a lifecycle
agent, it is a task made of a message, with the item's budget and no
deadline; a session the platform holds from starting (for disk, for room,
for the pool) waits as long as the hold lasts, the item stays started,
and its task is open and not stalled (ADR 0141's wait for disk is not a
stall). Sent to an agent whose runs are Jobs, it is a dispatcher's task
whose time runs from its start, as in 2. So nothing counts a wait before
its start against it, and nothing ends it for one; it needs no change.

### 3a. The dreamer's questions to the answering agent: a deadline that is the owner's wait

The dreamer's questions sent first to an answering agent (ADR 0121) are a
task made at the message with a deadline past which the questions go on
to the owner. That deadline is not the run's time but how long the owner
waits for answers he might give himself: if the answering agent's session
is held from starting until then, the questions going on to him is what
is meant. It is left as it is.

### 4. What is not a hold of the platform's here

The run begins as the dispatcher starts its session's pod: the Job is
made and its volume is the session's. A pod that then waits to be
scheduled by the cluster, or for its image, is inside the run's time, as
for any started task (ADR 0132 records such waits). A wait for a place
before a hand-over's successor or a wake of a begun session is a begun
run's, and counts.

## Consequences

- A scheduled routine held for hours starts later and runs its whole time;
  the day's run may then end after the next one began. Its next run's own
  start waits behind the same hold, in order.
- A routine never started by its `start_by` (or the next run) is told once
  as not run, with the hold and since when; the owner is no longer told a
  failure for it. A run that started and ran out of time is told failed as
  before.
- The tick wakes once per (run's time and wrap-up) while held, to read
  whether its routine has begun: four dispatcher events each time, a few a
  day at most.
- A task in flight when this is deployed keeps the deadline it was made
  with (it has no `RunFor`, and is taken as begun).
- The dispatcher's own record of a not-run tick says `failed`, with words
  that say it did not run.

## Checks

- `internal/dispatch/lifecycle/runner` (`routines_held_test.go`): the
  incident's run, held for disk past 2h25m, waits on, and once started has
  its whole time from then, then fails as a started run past its time
  (`TestR2_AHeldRunsTimeRunsFromItsStart`); held until its `start_by`, it
  did not run: its task cancelled with the hold and since when, the event
  once, the tick ended saying so, and the same on a start again
  (`TestR10_ARunNeverStartedDidNotRun`); the next run before `start_by`
  bounds it, and its own time where neither is known or both have passed
  (`TestR2_TheNextRunBoundsAHeldRun`); a begun run is not ended as not run,
  and a task is not made with both a time from its start and a deadline
  (`TestR2_ARunThatBeganIsNotEndedAsNotRun`); the words of each hold
  (`TestR2_AHeldRunWaitingForRoomOrThePoolSaysSo`); a run that began
  between the tick's read and its end is not told and is waited for
  (`TestR10_ARunThatBeganAsItWasEndedIsNotToldNotRun`); a tick's second
  routine held past the run's whole time is not failed, has the time left
  from its own start, and at its `start_by` did not run, its held start
  ended in the dispatcher (`TestR2_ARoutineAfterTheFirstHeldIsNotFailed`);
  a tick started again mid-wait waits on, and a task made before this
  change fails past its deadline as before
  (`TestR2_ATickStartedAgainMidWaitWaitsOn`); the existing routine tests
  with the time begun by the start and the second routine given the rest.
- `internal/dispatch/pgxdispatch`
  (`TestR2ARoutinesTimeBeginsAtItsStartOnPostgres`): on the Postgres
  records, the deadline set by the session's start, and a not-run's
  cancel and event in one transaction, refused once begun.
- `internal/dispatch/dispatchtest`
  (`R2_AHeldScheduledJobsTimeRunsFromItsStart`, on the in-memory and the
  Postgres dispatcher): a Job's tick held past its `start_by` and its
  timeout is told not started once, starts late, and overruns only its
  timeout after its start.
- `cmd/dispatcher` (`scheduled_held_test.go`): a tick's next run read from
  its schedule (cron, an interval, a name with an `@`); a queue item's lifecycle task held for disk for a day
  stays started, open and not stalled; task show's time from its start.
- `internal/dispatch/notice`: the not-run notice's words, not a failure,
  its task's cancelled end not told again, the Job's not-started notice
  saying since its tick
  (`TestR10_AScheduledRunHeldBeforeItStartsIsToldItDidNotRun`); within the
  bound with the longest inputs (`TestR10_EveryNoticeFitsTheBound`).
