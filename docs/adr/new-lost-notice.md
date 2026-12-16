# new-lost-notice: A notice that could not be sent is tried for about an hour, and one that still fails is recorded and told

Status: Proposed (2026-12-15). Changes ADR 0043 in one sentence ("A
notice's failure is logged and not itself told") and ADR 0125's retries of
a notice's task; adds to ADR 0096 a record, `notice.failed`.

## Context

A Job failed; the dispatcher handed its notice on (`notice.sent`) and
started the notice's task. That task's one attempt ran until its Job's
deadline (300 seconds) killed it. The Job watcher said its work may have
been done (`may_have_worked`, ADR 0125: a command killed while it ran may
have sent), so the task was not tried again and ended failed. Nothing of
the installation's `notify-owner` was recorded (`notice.called` is written
after the command ends), so the notice had most likely not gone. The owner
was never told, and `dispatcher notices` showed it `sent`. The way out of
the cluster was failing on and off at the time (name lookups).

It was not the only one: notice tasks had ended failed before, most killed
at their deadline after one attempt, some whose command failed on its own
until their retries (three, two minutes apart) were spent. Each was only a
line in the dispatcher's own log (ADR 0043: "A notice's failure is logged
and not itself told").

What took the time is not known (the pod's log is gone), but the task's
command runs the pod's whole setup first (`agent_setup`: the readiness
wait, the installation's start steps, the harness's install, which waits
without bound where the image has no copy of it), then the installation's
command, which may take up to its own bound of its two ways (an
installation's command that tries a second way when the first fails may
take minutes). Together they can pass
300 seconds, and the deadline then kills an attempt that never sent.

## Decision

**An attempt that hangs ends on its own, saying whether it sent.** The
notice task's command bounds each part within its Job's deadline, now 420
seconds: the setup to 120 seconds (cut, the notice is still tried), the
installation's command to 210 (`NOTIFY_OWNER_TIMEOUT`, which the image's
wrapper of `notify-owner` reads), and the record to 15, as before. The
wrapper says what a cut command did by what it wrote to
`NOTIFY_OWNER_RESULT` (ADR 0096): a way named (not `none`) is a notice
sent, exit 0; nothing, or `none`, is not sent, exit 75 (EX_TEMPFAIL). An
attempt that ends on its own with a failure is tried again, as before; one
the deadline still kills is still not, since it may have sent.

**A notice's task is tried for about an hour.** Five retries, the first two
minutes after the failure and each wait twice the one before (2, 4, 8, 16
and 32 minutes; a task's new `retry_doubles`): an outage of the way to the
owner (the proxy, the cluster's DNS, the messaging service) of up to about
an hour is ridden out, and a short one costs a few minutes, as before.

**One that still fails is recorded.** The notice task's `task.failed`
gives `notice.failed`: the notice as its `notice.sent` kept it (its words,
who raised it and why), how many attempts, how the last one ended, whether
it may have gone (killed while it ran) or its words were refused.
`dispatcher notices` lists it as `failed`; its words are withheld from a
reader as a `notice.sent`'s are (ADR 0096, 0134). A task whose Job failed
at its deadline as its command ended well (exit 0) went, and is not
recorded so.

**And told, once, by the next notice that goes.** The next notice the
dispatcher hands on names the notices that did not go out at the end of
its text ("An earlier notice did not reach you: “TITLE” (TIME). See:
... dispatch notices."; three named at most, the
others counted; one that may have gone says so), within the channel's 900
characters, and its `notice.sent` says which (`carries_unsent`). Only one
notice at a time carries them: once its task is done they are forgotten;
if it fails, they are carried by the next, with it. Where no notice comes
within 15 minutes of the last failure to tell them, a notice of its own,
"Notices that did not reach you", carries them; one of those that fails is
not itself named, since it said nothing more, and each of those that fails
in a row doubles the wait before the next (a cause that is not an outage,
such as words the command refuses, would otherwise give one every 15
minutes); a notice that goes ends the doubling. What is to be told is kept
in a mark (`notices-unsent`), at most 50, the oldest dropped from it but
not from the log and counted in the line ("N older, too many to keep").
Nothing is carried while notices are off.

**A message is named by its sender.** A notice of a message to the owner
carries the message's words in its title, which `dispatcher notices`
withholds from a reader whose agent did not take part (ADR 0096, 0134);
the line that names it in another notice, read whole, says "a message to
you from SENDER" instead. Its `notice.failed` keeps it whole, withheld as
its `notice.sent` is.

**No notice is sent twice for one event.** The notice that failed is never
handed on again: the next one names it, and its words are in the log.

## Why the next notice, not `carman top` or `carman inbox`

ADR 0043 makes notices the way the owner is told of failures, and ADR
0096 makes the log, read by `dispatcher notices`, their record. A notice
that did not go out is a failure of that way, so it is told by that way
once the way works again, and recorded where every notice is. `carman
top` and `carman inbox` are read only when the owner looks; `carman inbox`
holds messages, and a message to the owner is itself a notice, which
would go the way that failed. Showing the unsent in `carman top` as well
is a reversible addition left for later.

## Consequences

- A notice in an outage arrives late, up to about an hour and a half, and
  is not lost silently: it is in `dispatcher notices` as `failed` and named
  to the owner when the way works again.
- A notice killed at its deadline may still have gone; it is told as one
  that "may have reached you", not sent again.
- A command cut after it sent but before it wrote its way to
  `NOTIFY_OWNER_RESULT` is taken for not sent and tried again: a notice
  then reaches the owner twice. The installation's command writes its way
  right after the send; the window is that small, and the installation's
  own command already sends twice when an answer from the messaging
  service is lost.
- An installation's `notify-owner` that writes no way is taken, when cut,
  for one that did not send.
- A notice task that never starts (held pending) is neither sent nor
  recorded as failed; it waits, shown by `dispatch status`, and goes when
  it starts. A start-by for notice tasks would make it a failure; not done
  here.
- Reversible: the bounds, the retries and their doubling, the wait before a
  notice of its own, and how many are named or kept are constants in the
  chart and `internal/dispatch/notice`; the carrying can be removed without
  touching the records.
