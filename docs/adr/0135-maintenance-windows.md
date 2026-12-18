# 0135: A planned stop tells the owner once, at its end

Status: Proposed (2026-12-10). Amended by ADR new-after-stop-noise: a
lifecycle session idle at the stop, woken on demand, is not needed
back. Asked for by the owner after a planned stop of the cluster's VM
sent him five notices of expected failures.
Adds to ADR 0043 (notices), ADR 0049 (the owner's machine as a place)
and ADR 0096 (every notice recorded).

## Context

On 2026-12-10 the owner's machine session (the host place) stopped the
cluster's VM to give it 8 CPUs. Every pod died with it. When the VM came
back the dispatcher recorded the ends of the Jobs that had been running
and, as it should for any failure, told the owner of each: four agent
session pods (exit 255) and a session's copy, five notices in all. Every
one was expected, and the work came back by itself or was woken. The
owner: "if it's noise from a planned stop, was there a real need to send
them to me? ... could we consider setting up a system of maintenance
windows, ... designed for these exact cases. a host agent running
maintenance can trigger it on condition that it will oversee the
resumption of the operations itself. let's think how we can make this
safe and avoid such noise".

What maintenance takes here, as measured: a deploy about 7 minutes; a
VM stop and start about 2; a standing pod's start up to 15 with a large
home; the restart above took about 4 from the stop to the pods running.

The danger in holding notices is that a real failure is hidden: by a
window opened for something else, opened again and again, or left open;
or by a failure that has nothing to do with the stop, held because it
happened at the same time.

## Decision

### 1. A window

A maintenance window is a planned stop of the installation (its VM, its
node, its services), kept as events in the dispatcher's log
(`maintenance.opened`, `maintenance.closed`, `maintenance.settled`, the
window's number their subject), so that it outlives the dispatcher's own
restart, which a planned stop usually includes. Nobody writes these
events by hand: `/v1/events` refuses `maintenance.*` from every role,
the owner's included (`api.Reserved`). They are made only through
`POST /v1/maintenance`, which applies the rules below.

`dispatcher maintenance open 'REASON' --expected 10m`, `dispatcher
maintenance close ['WHAT YOU SAW']`, `dispatcher maintenance [show
[ID]]`; the owner runs the same as `scripts/deploy.sh CONTEXT dispatch
maintenance ...`. `carman top` shows an open window on the line above
every pane (`MAINTENANCE until 08:10`) and first among what runs, with
who opened it, why and how long is left.

### 2. Who, how long, how often

- **Who opens one**: the owner, or his machine (the host place, by its
  token), with a reason (300 characters at most) and an expected
  length. Never an agent in the cluster: the route admits the owner's and
  the host's tokens only, and an agent's pod token is refused there. The
  window records who opened it (`owner`, `place/NAME`) and, from his
  machine, the session that did.
- **One at a time.** Two openings at one moment take the same number;
  the log keeps the first, and the other is refused.
- **The cap is 30 minutes**, and the expected length may not exceed it.
  The longest maintenance here is a deploy (about 7 minutes) that
  restarts a standing pod whose start, with a large home, takes up to
  15: 22 minutes. A VM stop and start with the standing pods' starts is
  about 17. Thirty covers both with 8 minutes to spare. The owner's
  first figure, 42, would leave 20 minutes beyond the longest work in
  which a real failure is silent; a longer piece of work is done in
  parts or is told as usual.
- **It ends at the cap whatever happens.** The end is fixed when it
  opens (`ends`, the opening plus the cap); no call extends it; past it
  the window is not open whether or not anybody closed it, and the
  dispatcher records it closed by `cap`. A dispatcher that was itself
  down past the cap closes it on its return, at the cap's time, before
  it reads what followed.
- **It closes** when its opener (or the owner) says so, with what it saw
  of the resumption. That is recorded as the closer's word (`said`) and
  shown as such; it is never told as the dispatcher's finding, which the
  dispatcher makes for itself (section 4). The machine does not close
  the owner's window, nor one machine another's.
- **Not opened again at once.** After a window's end, none opens for an
  hour (`Cooldown`), nor before the dispatcher has settled it (told what
  it held and did not come back, section 4), and no more than three open
  in any 24 hours. With
  the 30-minute cap, at most a third of any hour and an hour and a half
  of a day are covered; and since a window holds only failures that
  happen within it (section 3), a new window never holds what followed
  the last one: what failed in the hour between is told as usual, and
  what the last one held and did not come back is told at its grace's
  end (section 4), which falls before another may open.

### 3. What a window holds

While it is open the dispatcher records every failure exactly as it
does without one (`job.ended`, `task.overran`, `run.missed`, ...). What
changes is only whether the notice it gives is sent. A notice is held
when the event is of a kind a planned stop explains and its own moment
(when the Job ended, the tick that was missed, since when a reading
fails) falls between the window's opening and its end:

- a Job or pod of the installation that ended failed (`job.ended`): a
  session's pod, a job's, a session's copy;
- a task whose Job's end was never heard, or that did not start in time
  (`task.overran`, `task.not-started`);
- a scheduled routine's session task that ended failed
  (`lifecycle.task.finished`);
- a reading that could not be taken: the nodes' disk
  (`node.disk.unread`), the sandbox's listing (`sandbox.unread`), the
  usage reading's Job;
- a schedule's run that did not happen (`run.missed`,
  `schedule.missed`).

Nothing else is held, ever: a message to the owner (an agent's, a
session's, the dispatcher's of its own), a model switched by a harness, a
disk under a line (`node.disk.low`), objects with no owner
(`sandbox.orphan`). A call of `notify-owner` by an agent or a job does not
go through the dispatcher's notices at all and is never held. The window
explains only what the dispatcher sees of the installation's own
namespace and node: it watches no other namespace's Jobs, and what it
reports of the sandbox (orphans) is not held. A failure whose moment is
before the window opened is not held, so that a window opened while
something is already failing does not hide it; one whose moment is after
its end is told at once, with one exception: a Job that was running at
the window's end and ended failed within the grace after it (the cluster
marks a Job the stop killed failed only once it is back, which may be
after the opener closed the window) is held too, and, as every hold, told
after the grace unless it came back.

Every hold is recorded as `notice.withheld`, as every notice not sent
already is (ADR 0096), with the notice's words, and with `window` (the
window's number) and `event_seq` (where in the log the event is).
`dispatcher notices` lists them.

### 4. At its end, and after

At the window's end (closed, or the cap) the owner is sent **one
notice**, of a few sentences: who opened it, when, why, when and how it
ended; how many things failed and of what kind; how many came back as
the dispatcher checked; the first few that have not; when what has not
will be told; and the command for the detail (`scripts/deploy.sh CONTEXT
dispatch maintenance show N`, the notices' way of giving a link). It is
of low importance when all came back or nothing failed, of normal
importance otherwise, and kept within the 900 characters the
installation's `notify-owner` takes (counted here as bytes, which are
never fewer than characters, so that it fits however the command
counts).

What came back is the dispatcher's own check, from its log and its
tasks: a task that runs again or is done; a task that overran, only when
it is done, or a new attempt of it started since and none has overrun
since (the attempt that overran may still be the one running); a
session's pod whose session
has a pod again since (a task of the same session started: it was
woken, or opened again); a Job without a task whose template has a Job
that succeeded since and did not start before the failed one (for one
made by name alone, as a session's copy is, `OP-SESSION-SECONDS`, a Job
of the same name less its number); a reading taken since by the reading
job itself (`usage.observed` of its source, not the meter's, which any
agent's call gives), or a watch whose place in the log says it reads
again; a missed run, only when a Job of its CronJob started at or after
the missed tick succeeded since (a tick missed and not run again is not
back, whenever its next tick is: the nightly backup missed is told); a
schedule's missed ticks, when the task the dispatcher submitted for the
latest tick runs or is done. A routine's failed task does not come back
by itself. A hold whose event the log does not have where the hold says
is not back, and is told as such after the grace.

What is held is what a stop explains by its kind and moment, not only
what the stop caused: any Job of the namespace that ended failed in the
window is held, whatever made it fail. The guard against hiding a
failure that has nothing to do with the stop is the check above and the
grace: one is told unless the dispatcher sees it back, so a real failure
reads as back only when its task runs a new attempt, its session has a
pod again or its kind has a Job that succeeded since.

**After a grace of 15 minutes** from the end (the longest start of a pod
here, so that what was started at the end has its full time), each held
failure that has still not come back is told as it would have been, with
a sentence saying the window held it; the window is then recorded
`maintenance.settled`, with what came back and what was told. A failure
of the window's time recorded after that is told at once: nothing is
held once a window is settled. With notices off, the holds, the notice
at the end and what is told after are each recorded as `notice.withheld`
under IDs of their own.

`dispatcher maintenance show N` lists what the window held, each with
what failed, when, whether it came back and how the dispatcher knows,
its notice's title and its event; the owner and his machine read it, an
agent sees only the window (not what the closer said, nor what was
settled).

The notice at the end counts what was held by then. A Job the cluster
marks failed after the end (section 3) is not in it; when nothing was
held, the notice says that such a Job is held to the grace and told then
if not back.

### 5. The worst case

A real failure of a held kind, during a window, is told at most 45
minutes after it happened (the cap and the grace); one of any other
kind is told at once; a window opened on top of a failure holds nothing
of it. Every hold is in the log with its window.

## Consequences

- A planned stop like the one of 2026-12-10 gives one notice instead of
  five, and the four sessions that came back are not told again.
- The host's session doing maintenance has to open the window before the
  stop and close it after; forgetting to close costs at most the cap.
- The numbers (cap, grace, cooldown, three a day) are constants of the
  dispatcher, not values: changing them is a change of this decision.
- `carman top` and `dispatcher maintenance` show the window; an agent in
  the cluster can see one is open (to know why its peers vanished), and
  cannot open, close or forge one.
- The windows the notifier holds by are read by its one process (the
  dispatcher runs one replica, recreated on a deploy); two instances at
  once for a moment could hold an event against a window the other has
  just settled.
- Not done: holding notify-owner calls (they never pass through the
  dispatcher's notices), and knowing what is "back" for a standing
  agent's pod, which is not a Job and gives no notice of its own when it
  dies.
