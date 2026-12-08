# new-routine-result: A routine states its result; its run's last words are not taken for it

Status: Proposed (2026-12-08). Adds to ADRs 0027 to 0029 (`cmem
routine` and its ladder), 0044 (what a restricted routine is told of its
limits) and 0103 (a scheduled routine as a session).

## Context

A routine's result is what its run reports: the task's result for a
scheduled routine run as a session (ADR 0103: `FinishOwn` with the
report's first line and the report), the `routine.report` event, and
what the run's log ends with. `cmem routine` took it from the harness's
output: the last `result` line of the stream.

A harness started with `claude -p` does not end at its first answer when
something it started is still running: a task it left in the background,
or a reminder it set for itself. It answers again when that ends, and
prints a `result` for each part. A Stop hook (memory's reminder at the
end of a turn) can also have the model speak again before the part
ends. The last result is then the answer to whatever woke it last.

On 2026-12-07 the scheduled newsletter routine published its issue, and
then a reminder it had set, in case its research agents hung, fired in
the same run. The run ended on "This was a leftover reminder I had set
... I stopped it without doing anything else", and that was the task's
result: what the owner's view and notices said of the day's issue. The
same kind of fault in the queue (an item's note was a reply to a Stop
hook's reminder) was mended by taking the task's own finish (ADR 0079);
a routine's task has no finish of its own to take, since its session's
pod finishes it from the report.

Which part of a stream is the routine's answer cannot be read from the
stream: the answer may be the first part (a reminder after it), a middle
one (research first, then the issue, then the reminder) or the last.
Only the routine knows.

## Decision

1. **A routine states its result.** `cmem routine-result [TEXT]`, in a
   routine's run, keeps TEXT (or standard input, for a heredoc) as the
   run's result: its first line what came of the routine, the rest the
   report it would end with. A statement replaces the one before; at
   most 60 KiB as given (more is refused, not cut). Outside a routine's
   run it is refused.
2. **The stated result is the run's result.** `cmem routine` names a
   file for it to its harness (`CMEM_ROUTINE_RESULT`): in a session,
   `routine-result.md` beside the report the supervisor reads; outside
   one, a directory of the run's own. It is cleared before each attempt
   that begins a conversation (a ladder's next attempt outside a session,
   a session's first, one that took the task over), which knows nothing
   of what was stated before; an attempt that goes on in the session's
   conversation (its pod was cut) keeps it. After the run, a stated
   result is the report, the `routine.report` event and, in a session,
   the task's result, whatever the harness said after it, and the run's
   log prints it whole (where `run-routine` finds the questions for the
   owner). Where none was stated, the last words are the result, as
   before. A run that did not finish reports what was stated with "The
   run did not finish: ..." after it, as it does the last words.
3. **Every routine is told.** The routine's prompt ends with how to state
   the result, and that it is the result whatever is said after it,
   stated again only if a later wake changes it. A restricted harness
   that has no memory command is allowed `cmem routine-result` alone
   (`Bash(cmem routine-result *)`), and its limits say so; one with
   memory has it already. Tried on a restricted harness (dontAsk, that
   one rule): a heredoc and a quoted argument of several lines, with `;`
   and `|` inside, both ran.

## Consequences

- A reminder, a background task's end or a hook's reminder after the
  answer no longer replaces a routine's result.
- A routine that does not state its result (an older prompt, a model
  that does not do it) is as before. Whether routines do it is visible
  in each run's log ("The routine stated its result: ...").
- A long report is said twice (stated, and usually ended with), which
  costs its tokens once more.
- The routines' own files need no change: the words are added by
  `cmem routine` to every routine.
- Not done: a message's run (`agent-resume --message`) and a task's turn
  still answer with the turn's last words; for the queue's tasks the
  task's finish is taken instead (ADR 0079).
