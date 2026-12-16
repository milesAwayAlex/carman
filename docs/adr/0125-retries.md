# 0125: A task may ask to be tried again after a failed attempt, and a notice does

Status: Proposed (2026-12-10). Adds to ADR 0039 (the dispatcher's
contract, where failed was final) and ADR 0043 (the dispatcher's notices).
A notice's retries are changed by ADR new-lost-notice (five, the wait
doubling from two minutes), which adds `retry_doubles`.

## Context

The dispatcher's contract had no automatic retry: an attempt that failed
ended its task. Most of the dispatcher's work is right to be so: a
routine's run that failed is a notice to the owner, and its schedule
starts the next one.

A notice is not. It is one task of class `notify` per event, whose Job
runs the installation's `notify-owner` through the egress proxy. A
deploy restarts the proxy, and a notice sent meanwhile is refused its
connection: the Job fails (`BackoffLimitExceeded`, its limit being 0),
and the notice is never sent. Nothing tells the owner of a notice that
failed: the dispatcher only logs it, since a notice of a failed notice
would go the same way.

A Job's own `backoffLimit` would try the pod again within seconds (10,
20, 40), sooner than a proxy that drains for up to 40 seconds may be back,
and a loop in the pod's command would not outlast the pod itself (evicted,
its node short of disk).

## Decision

A task may ask to be tried again: `retries`, how many times more (at most
10), and `retry_after`, how long it waits first, together. An attempt
whose `task.finished` says failed, while its task has retries left, does
not end the task: the dispatcher records `task.retrying` (keyed by the
attempt, with the finished event and the wait) and the task waits, as a
task that asked to wait does, for an event `task.retry` about it, which
nothing emits, until `retry_after` has passed; then its next attempt
starts as a woken one does, through the limit and admission. Once the
retries are spent, a failed attempt ends the task as before. An overrun is
not tried again: the dispatcher never heard that its work ended, and it
may still be running.

Nor is a failed attempt whose work may have been done all the same, which
its `task.finished` says (`may_have_worked`). The Job watcher says so when
the Job's last pod exited 0 (the Job controller checks a Job's deadline
before its pods' success, so a command that ends just as its deadline
passes leaves a Job failed `DeadlineExceeded`), and when its deadline
killed it after its container started, or with no pod left to say. It
does not when the command failed on its own (a refused connection), was
killed for its memory, or never started (its pod not placed, its image or
volume not ready). Where it cannot be known whether the work was done, it
is done once rather than perhaps twice.

The retries are counted by the `task.retrying` events, which the log keeps
while the task is not ended; nothing new is kept in the tasks' table.

A notice's task asks for three retries, two minutes apart: one that fails
for a proxy's restart or a node's pressure is sent within about six
minutes. `notify-owner` hands on its command's exit code, so a notice its
command posted is not sent again. One case is left where a notice may
reach the owner twice: the command posted, lost the answer and exited
non-zero. ADR 0043's "sends nothing twice" holds but for it; the
installation's command can tell such a repeat by `TASK_ID`, the same in
every attempt. A notice whose task ends failed is logged as not gone out;
one that is tried again, as a warning.

Nor is a failed attempt whose command refused what it was given, which
would be refused the same again: its command exited 65 (sysexits'
`EX_DATAERR`), and its `task.finished` says `refused`, with why in its
message. The installation's `notify-owner` refuses a text of more than
900 characters ("keep it to a few sentences"), with the exit code it
fails to send with, 1; the image's wrapper of it hands that refusal on as
65. The dispatcher composes no notice past that bound (ADR 0130's first
`sandbox.orphan` notice, which listed every object, was refused four
times), and a refused one ends failed at once.

## Consequences

- A notice outlasts a deploy's restart of the egress proxy.
- `task.failed` is no longer every failed attempt: a failed attempt that
  is tried again is a `task.retrying`.
- A notice that went out as its Job's deadline passed is not sent again;
  one whose pod was killed for its deadline mid-send is not either, and
  may be lost.
- Other classes are as before; a submitter that wants retries asks.
- A task's command that exits 65 for another reason is not tried again
  either.
