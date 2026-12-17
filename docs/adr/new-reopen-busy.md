# new-reopen-busy: A standing session at work when its pod went is taken up again by the dispatcher; one that was idle is left idle

Status: Proposed (2026-12-16). Amends ADR 0136 for a standing pod's
start: the note is the dispatcher's message, and only to a session that
was at work.

## Context

A standing pod that restarts (a node's restart, an eviction, a container
killed) opens its sessions again at its start (ADR 0129), and ADR 0136
gives each one resumed on a conversation from before the container a
first prompt, the note: the pod restarted, background work there is gone,
check what you waited on. Found after a restart of the machine under the
cluster:

- The standing pod's image is the one it was made with: its StatefulSet
  is `OnDelete`, so a deploy never replaces it, and a restart of its
  container keeps the image. The pod had been made before ADR 0136 was
  merged: its `agent-open` had no note to give, every session was
  resumed with no prompt, and none ran a turn. Whatever a standing pod's
  start does is as old as the pod; what the dispatcher does is as new as
  the last deploy.
- The session that stalled was idle on the dispatcher's record, as its
  last turn had ended five minutes before; but that turn had left a
  command running in the background (the harness's `run_in_background`),
  whose end would have woken it. The command went with the container.
  On resuming, the harness wrote that command's end into the
  conversation as a line for the transcript alone, not as a turn. The
  dispatcher, asked what went with the pod, said "idle", which says
  nothing of what the session was waiting on.
- ADR 0136 gives the note to every session resumed on a conversation
  from before the container, idle or not: each runs a turn and writes the
  model's prompt cache again, including those with nothing to take up.

## Decision

**What a session waited on is on its record.** At the end of each turn,
a standing pod's session's hook (`Stop`, not supervised) says what the
harness left running behind the turn: its background shells (the
processes of the harness's shells under it, as a lifecycle pod's stop
gate finds them) and the subagents its conversation launched in the
background and has not been told ended (the same reading). The
dispatcher keeps it on the session's record (`waiting`), until the
session next says it is busy, idle or started. A session's open child
tasks (made by it, not finished) are read from the tasks when asked.

**Busy is wider.** When the pod asks which sessions went with the last pod
(`GET /v1/attend/reopen`), each comes with what it waited on (`waited`):
what its record says it left running, if it was idle, and its open child
tasks. A session was at work if it was busy (in a turn), or idle with
anything it waited on. Those come first in the order to open, then the
rest as before.

**The dispatcher gives the note, as a message.** For each session at
work, the same call puts on record that a note is owed
(`session.reopen.owed`, once for the session's last word: a pod that asks
again owes nothing more). The router's sweep sends it, a message from the
dispatcher to the session, once an interactive session of that agent and
name has spoken in the pod since (its harness started: the note goes to
that session), or, if none has, to the session that went, three minutes
after, and ninety seconds more for each three before it in the pod's
order (the pod opens three at a time). The note is claimed
(`session.reopen.noted`, with the message's id) before it is sent; one
claimed whose message is not on record (the send failed, or the
dispatcher went between the two) is sent again with the same id at each
sweep. The message
says when the pod restarted, whether the session was in a turn (cut
there) or what it was waiting on, what is kept and to check what it
waited on (`message.ReopenNote`). It reaches the session as any message
does: its listener takes it, which starts a turn; with no listener, the
pod's watcher types a line (ADR 0075); a session not opened is opened
for it by the watcher (ADR 0053). So a pod of any image since ADR 0129
has its sessions at work taken up, with nobody at them.

**A session that was idle with nothing it waited on is left idle.**
`agent-open --start-one`, the pod's start with the dispatcher's answer,
no longer gives the note as a first prompt: the dispatcher's message is
the note, and only where it is owed. `agent-open --all` (the start when
the dispatcher did not answer) and `--reopen` (the watcher, for a
message) give the note as ADR 0136 says: without the dispatcher's word
nothing says what the session was doing, and a session opened for a
message runs a turn anyway.

**A note not taken is told to the owner, once, by name.** If the note
has not been delivered (taken into a turn) after the time a message's
sender is told it waits (`dispatcher.messages.waitNotice`, ten minutes;
that time even where that notice is off), the owner is sent one message
from the dispatcher: which session (`AGENT/NAME`), when its pod
restarted, what it was doing, why the note waits, and how to take it up
(`session.reopen.stalled`, once for the note). A note that is never sent
(the dispatcher's own failure) is tried again at each sweep for a day.

## Reversible, and decided here

- Open child tasks count as work waited on, so a session waiting only on
  a child gets a turn, though the child's end would wake it anyway: the
  brief that asked for this names them, and a turn is cheap beside a
  stall. Dropping them is one line in `Reopening`.
- The owner's notice reuses `waitNotice`'s time rather than a value of
  its own; a value can be added without changing a record.
- Three minutes for a harness to start before the note goes to the
  session that went: a pod opens three at a time and waits ninety
  seconds at most for each (ADR 0129).
- A session resumed in an image from between ADR 0136 and this one is
  given the note twice (its first prompt, then the message), each a turn;
  a session that was idle runs one turn there, as before.

## Consequences

- After a restart, a session that was in a turn, or idle with a command,
  a subagent or a child task it waited on, runs one turn with the note,
  whatever image its pod runs; one that was idle with nothing is opened
  and stays idle, writing no prompt cache.
- What a session left running is known only from a pod with this hook:
  until a standing pod is restarted on purpose onto an image with it
  (`scripts/deploy.sh CONTEXT agent restart NAME`), only its sessions in a
  turn and those with open child tasks are taken up.
- The note comes as a message, so it is in the log (`message.sent` from
  the dispatcher, delivered or waiting with why), and the owner is told
  by name when it is not taken.
- Codex's sessions: every open of one is a turn already (ADR 0148, slice
  C2); one at work also gets the dispatcher's note, a second turn.
- A standing pod's sessions cannot register commands (`dispatcher run`
  refuses there: no supervisor, ADR 0136), so there are none to count
  among what a session waited on; if they ever can, they join `waited`.
- The reopen call, a `GET`, now writes: the notes owed, once each for a
  session's last word, so a pod that asks again owes nothing more. A
  second restart before the session has spoken owes nothing new: the
  note it is sent says the first restart's time.
- A Stop that fails (`StopFailure`) clears what was left running; such a
  session is told to go on by the dispatcher anyway (ADR 0080).
- The start's fallback to `agent-open --all` after `dispatcher reopen`
  failed part way gives ADR 0136's first prompt to those not yet opened,
  among them any the dispatcher owes the note: two notes, on that rare
  path.
- Checked: `internal/dispatch/pgxdispatch/reopen_busy_test.go` (what a
  session waited on, kept and cleared; busy, waiting and idle in the
  answer and its order; the note owed once, sent to the session that
  spoke since or after the wait, its words, nothing for an idle one; the
  owner told once by name when it is not taken, not when it is);
  `internal/dispatch/lifecycle/supervisor` (what a harness left behind);
  `cmd/dispatcher/reopen_test.go` (the reason said with what it waited
  on); `scripts/test.sh` (`--start-one` gives no note, `--all` does);
  `scripts/check-unheard.sh` part 5, in a trial with a real harness and
  the stand-in: a pod killed with one session in a turn (an answer under
  way), one idle
  with a command in the background, one idle, and one in a turn whose
  directory is gone; the first two take the note in a turn, the idle one
  runs none, and the owner is told of the last by name.
