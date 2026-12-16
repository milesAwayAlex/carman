# 0103: A scheduled routine runs as a session of a task

Status: Proposed (2026-12-06); its "deadline the tick's" amended by ADR new-scheduled-held (the run's time runs from its first session's start). Amends ADR 0099 in two points: a lifecycle
agent may be scheduled, and the dreamer may be put under the lifecycle.
The rest of that record, and ADRs 0100 and 0101 (follow-ups), stand.
Amended by ADR 0104 (the owner going into a routine's session).

## Context

ADR 0099 put an agent's work into tasks with sessions apart from pods,
but only for work that comes as messages or tasks: a lifecycle agent with
a schedule failed the chart's render, and the dreamer could not be
switched on at all. The first two kinds of work to move onto the
lifecycle are scheduled ones: the dreamer's consolidate and distill, and
an assistant agent's daily newsletter.

What a scheduled run is today: the dispatcher's tick (ADR 0043, 0059)
starts a Job from the agent's suspended CronJob, the Job runs
`run-routine` for each routine (`cmem routine`, with the agent's model
ladder, its tool limits and its run record, `run.usage`), and the Job's
end is the tick's end. Missed, held and late ticks, `after`, admission
and the notices of a failure all hang on that tick being a dispatcher
task.

## Decision

### The tick stays a dispatcher task; its start makes lifecycle tasks

A schedule for an agent under the lifecycle (or for the dreamer with
`dreamer.lifecycle: sessions`) carries, in its tick's payload, the
agent, its routines and a budget. The tick's start makes, for its first
routine, a lifecycle task, owner-made (the owner's definition schedules
it), its id derived from the tick's and the routine's (`tr-TICK-ROUTINE`,
so it is made once however often the start is called), its brief the
routine, its done-criterion "the routine has run to its end", its budget
`taskBudget` on the agent's entry or the dreamer's section, otherwise
`sessions.messageBudget`, its deadline the tick's. The tick's attempt then
ends waiting for that task's `lifecycle.task.finished`, by the tick's
deadline and the wrap-up's length after it (`sessions.handover.cutAfter`
and five minutes): a waiting task
holds no place of the installation's work, and the session's pod is in
the sessions' pool as any task's. Woken by the end, the next routine's
task is made; once all have ended, the tick is done, or failed if any
did not end done. Routines run in turn, the next after one that failed,
as `run-routine` runs them. Woken by the deadline, the routine's task is
finished failed (its pods ended) and the tick fails, as a Job past its
deadline does; a routine not yet begun when the deadline has passed is
not begun.

### A routine's task lands at its limits as any task (ADR 0102)

Its budget and its deadline are a task's: the session is warned at
`sessions.warnAt` of either while it has a pod (a message, which the
routine's harness reads between tool calls), and at the limit given the
wrap-up turn and asked for a hand-over; a turn still running after
`cutAfter` is cut and the dispatcher writes the hand-over. The task,
top-level, is then held for the owner, who is told with the hand-over.
A routine's run that ends after it was asked to hand over at the limit,
without a hand-over of its own (its tools may not reach the command; a
model may write its status as its answer and stop), is not finished
half-done: what it said becomes the dispatcher's hand-over, and the task
is held the same way; a limit lifted since withdraws the request, and
the run finishes its task. The tick, woken past the wrap-up, leaves a
held task as it is and fails, naming it, `dispatcher task extend ID`
and the routines after it that do not run in that tick: the owner's extension, even
after the tick, lets the routine go on. A session that takes a
routine's task over (after the owner's extension, or at its second
compaction) runs the routine again in its own conversation, given the
hand-over before the routine's words (`CMEM_ROUTINE_CARRY_FILE`) and
told not to do again what it says is done; its pod finishes the task as
the first's would. A routine's start that waited for a place is told
so the same way.

So a missed or held tick, `after`, `catchUpSeconds`, admission and the
tick's own notices are unchanged: they are the dispatcher's, for a
task it starts. With no runner loaded (no `DISPATCHER_LIFECYCLE_AGENTS`)
or an agent not under the lifecycle, the tick starts a Job as before.

### The routine is the session's first turn, run as every routine is

The session's pod is made from the agent's own CronJob, as any lifecycle
session's: the routine runs with the same image, env, credentials,
tools and model ladder as in a Job. Its supervisor sees the task's
routine and, for the session's first turn, runs `run-routine ROUTINE` in
the session's work directory, in place of a harness turn on the brief.
`cmem routine` there runs the ladder in one conversation (the harness's
`--session-id` for the first attempt and `--resume` for the next, the
session's id as the conversation's), so the session's conversation is
the routine's, and every later turn resumes it. The dreamer's
restrictions are its harness flags (`tools`, allowed commands), which
`cmem routine` gives as before, for the routine and for every later
turn (a pod that cannot read them runs no turn, where it ran with the
harness's defaults before); the sessions' shared caches (Go's and npm's,
writable) are mounted only into the pods of agents whose tools are all,
so the dreamer's pod shares nothing writable with other agents'; who it may write to (ADR 0070) is the
dispatcher's rule by agent, which holds for any pod known as the
dreamer's; and ADR 0097's opener check finds a lifecycle pod opened by
the dispatcher for its task, never by the owner, so a scheduled run
cannot record the owner's word.

The run's report becomes the task's result (its first line, then the
whole, cut at 60 KiB), and `run.usage` is emitted by `cmem routine` as
before, its routine, kind, effort and model, with the session's id
added: `dispatch status`, the plan and the meter's comparison keep their
input. A routine's task is finished by the session's pod, through its
report of the turn's end (`finish` in the idle report: done, or failed
when the run did not finish), since a restricted routine's prompt knows
no task commands; only a session of a task that has a routine may finish
it so. The run is over by then, so the finish does not wait for children
the run left unsettled (a `tools: all` agent may make some): the
reconciler cancels them after the grace, as at a deadline. The routine
is run only while its task is open: a run that failed before its
conversation began leaves no transcript, and a message to its session
afterwards is a turn of its own, not the routine again off its schedule. A routine's turn that failed on the model's API is not revived
(a Job's backoff limit is 0 too): its task is failed with the error.

A failed routine's task is a notice to the owner (`notice`, on
`lifecycle.task.finished` with a routine and state failed), naming the
tick and the task. The tick failing is a notice of its own as before.

### What changes for the owner

- A routine's conversation is a session. It is in `carman queue` and
  `dispatcher task list` as a task under the tick's name, with its
  result, cost and sessions, and stays there after it finished.
- He can write to it: a message to `session/ID` once the routine has
  finished is a follow-up (ADR 0101): turns of the same session on the
  finished task, which stays finished, each follow-up under its own
  budget (`sessions.followUpBudget`), resumed from whichever tier the
  session is in. The routine is not run again in it. A question in the
  routine's report can be answered in the same conversation that asked
  it, the next day if need be.
- Not in this round: going to such a session interactively. `scripts/
  deploy.sh agent resume` and `carman go` look for a job's conversation
  on the shared sessions volume; a lifecycle session keeps its own on its
  volume. Until they look there (interactive sessions are not in ADR
  0099's round either), the owner answers by message, and the dreamer's
  record of the owner's words in a conversation he opened (ADR 0097) has
  no path while the dreamer is under the lifecycle.
- An agent with `tools: all` that tells the owner of its own failure
  with `notify-owner` will be followed by the routine's failure notice
  too, as a failed Job was followed by the tick's.

### The definition

On the agent's entry: `dispatched: true` (the dispatcher's schedule,
the CronJob a template), `lifecycle: sessions`, `routines`, `schedule`;
optionally `taskBudget: N` (weighted tokens). For the dreamer:
`dreamer.lifecycle: sessions` with `dreamer.dispatched: true` and the
dispatcher on, optionally `dreamer.taskBudget`. Everything ADR 0099
needs for any lifecycle agent holds: the dispatcher's wider Role and the
admission policies (the chart gives them), the meter
(`agent.modelCredential: proxy`), the backup for the cold tier.
`taskBudget` without a schedule under the lifecycle fails the render.

## Consequences

- The tick's attempt ends "waiting" at once, so `dispatch status` shows
  it waiting on a task, not running, while its routines run; the
  routine's own record is the lifecycle task's.
- Each routine is its own task and session, so consolidate and distill
  of one night are two conversations, not one Job's two.
- The session's pod is a lifecycle Job, not the CronJob's: a `run.missed`
  for that CronJob is not expected (it is suspended when dispatched).
- A tick whose routines outlive its deadline fails at the deadline, the
  routine's task with it, as a Job did.
- The tick's start reads the records once per wake; a tick of three
  routines is four wakes.

Checked by `scripts/check-session-schedule.sh CONTEXT` in a trial with
the stand-in: a scheduled routine runs as a session, finishes its task
and its tick, records `run.usage` with its session, and a message
afterwards is a turn of that session.
