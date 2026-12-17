# 0136: A session opened again after its pod went is told first what of its ended there

Status: Proposed (2026-12-10). Amends ADR 0129: a session it opens again
is given a first prompt, and so runs a turn. Amended by ADR
new-reopen-busy: at a standing pod's start with the dispatcher's word,
the note is the dispatcher's message, and only to a session at work.

## Context

On 2026-12-10 a deploy restarted the desk's and the platform's standing
pods, and each pod opened its sessions again on their conversations (ADR
0129). Nothing told a session that what it had running beside it in the
old pod (a background shell, a `Monitor`, a loop watching something) had
ended with the pod. Some sat idle waiting for a watcher that no longer
existed, and the director messaged each one.

A session that is opened again in a standing pod is resumed with no
prompt: its harness waits at the prompt, and the session does not run
until a message comes.

Commands registered with `dispatcher run --detach` exist only in a
lifecycle session's pod, where the supervisor runs them (ADR 0099). A
standing pod runs no supervisor, and `dispatcher run` refuses there ("this
is not a lifecycle session's pod"), so a standing pod's sessions never have
registered commands. A lifecycle session's pod that ends without saying
so (its node gone, the container killed) takes its registered commands
with it. Their exits are never reported, so they never wake the session,
and its record keeps them as running. That record also counts toward the
attended pool's room (`idleForRoom`).

## Decision

**A standing pod's session opened again is given a first prompt.**
`agent-open --start-one` (the pod's start), `agent-open --all` (the
pod's start when `dispatcher reopen` did not finish) and `agent-open
--reopen` (the watcher, for a message that waits) tell the window's
`agent-open --run` how the session is being opened again. Before it resumes the conversation, `--run`
asks `dispatcher reopen --note CONVERSATION-FILE --ran FILE`. FILE is
one `--run` touches, per session name, each time it starts a harness
(`ran/NAME` beside the remembered sessions' list), after it has asked. If
the conversation was last written before this container started (read
from `/proc`, as `dispatcher reopen` reads it, to the second at best; a
write up to two seconds after counts as before), and FILE was not written
since it started either, its harness ran in a pod or container that has
gone, and the note is given to the harness as its first prompt, one
argument after `--resume ID`:

> The dispatcher: this pod restarted at 2026-12-10 20:14 UTC, and this
> session was opened again on its conversation. Any background shell,
> monitor or watcher you started there is gone, and its end will not wake
> you. Your timed messages, watches (dispatcher watch) and child tasks are
> kept. Check what you were waiting on, and start again what you still
> need.

If the conversation or FILE was written since the container started (its
harness ran and ended in this container; FILE covers a harness that resumed
the conversation and wrote nothing to it), or the start or the
conversation is not known, there is no note, and the session is resumed as
before. If the harness exits within ten seconds of a start with the note,
`--run` resumes the conversation again without it before it would start a
new one, so that a harness that refused the argument does not lose the
conversation. A session opened
any other way (`agent-open NAME`, `carman go`) is not asked about.
A session the harness cannot resume and starts new is given no note.

**A lifecycle session whose pod went without saying so is told by a
message.** When the reconciler finds the pod gone, and the session's
record (read again then) still has registered commands running, the
dispatcher sends the session a message, which wakes it in a new pod. Then
it sets the session hot, as before, and records those commands as ended
at that moment (`exited` set; no code). The message goes first: if it
cannot be sent, the session is left as it was and the next pass (a
minute later) tries again. If the message went but the record then
could not be written (a store error), the runner remembers it, and the
next pass writes the record without telling the session again. No message goes to a session that has ended,
to a follow-up's (it ends with its pod), or to a scheduled routine's run
(Revive fails that run rather than take it up again):

> The dispatcher: your pod ended without saying so (found gone at
> 2026-12-10 20:31 UTC); this message wakes you in a new one, on your
> conversation. These commands you registered with `dispatcher run
> --detach` were running and ended there; their ends will not wake you:
> - `scripts/test.sh --strict` (since 2026-12-10 20:02 UTC)
>
> Any other background shell, monitor or watcher you started there is
> gone too. Your timed messages, watches (dispatcher watch) and child
> tasks are kept. Check what you were waiting on, and start again what you
> still need.

A session with no command running gets no message: the stop gate ended or
refused any other background work at its last turn's end, and a turn that
was cut is taken up by Revive as before. Both notes are built by one
function (`message.EndedNote`), and each is a few lines long.

The message is routed as any message to the session. Its pod's wake (the
task that started that pod for an earlier message) may still be on record
as running when the reconciler finds the pod gone; the message then waits
for that wake, as a second message does. A message that waited for a
wake that has since ended, and was not taken, is now counted lost, as the
wake's own message is when the pod ends before its turn (review M1): the
runner wakes the session again with it (`wakeAgain`), or the wake for a
failed turn (Revive) gives it to the session. Before, such a message
waited until something else woke the session.

## Consequences

- A session opened again after a deploy, a restart of the node or the
  container, or an eviction starts with a turn that checks what it was
  waiting on. A session left waiting on a watcher that is gone does not
  stall.
- ADR 0129 said a session opened again writes the model's prompt cache
  again when nobody may come to it. A session resumed with no prompt makes
  no model call, so that was not so. It is now: every session opened again
  on a conversation from an earlier container runs one turn, writing the
  cache and spending its tokens, including a session that had nothing
  running and answers that it waits on nothing. `agent.reopen.atStart:
  false` still opens none at the start.
- The turn starts when the harness starts, so the hooks report the session
  busy at once. A message that arrives during it waits for the turn to end,
  as it would for any turn.
- A lifecycle session's registered commands no longer stay "running" on its
  record after its pod has gone, so the session no longer counts as busy
  for room in the attended pool.
- The note's time is when this container started, which is close to, but
  not exactly, when the old pod went. For a lifecycle session it is when
  the reconciler found the pod gone, within a minute or two of the end.
- Any message that waited for a wake whose pod then went is now given to
  the session by a wake of its own (`message.Service.Waits` counts it
  lost), not only the dispatcher's note.
- Checked: `internal/dispatch/message/endednote_test.go` (the note with no
  command and with some); `cmd/dispatcher/reopen_test.go` (`--note`:
  before and after the container's start, within the two seconds, start
  or file unknown, a harness started here that wrote nothing (`--ran`),
  this machine's `/proc`);
  `internal/dispatch/lifecycle/runner/runner_test.go` (a pod found gone
  with commands running: told only the running ones, then on record as
  ended; the message refused, left for the next pass; told once, whether
  the next pass reads a new list or the old one, or the record failed after
  the message went; one with none: not told);
  `internal/dispatch/pgxdispatch/lifecycle_messages_test.go` (through the
  message service: a message that waited for a wake whose pod went after
  its first message was taken is lost, for the runner); `scripts/test.sh`
  (`--start-one` and `--reopen` pass how they open to the window;
  `--run` gives the note as one argument after `--resume`, asks for it only
  when opened again with `--ran`, keeps that a harness ran, gives no prompt
  where there is no note, and resumes again without the note a harness
  that refused it).
- Tried with harness 2.1.332 in a terminal (tmux): `claude --name N
  --model M --resume ID 'NOTE'` resumed conversation ID, showed its earlier
  turn, and ran NOTE as its next prompt in the same conversation file.

## Open points

- A standing pod's sessions cannot register commands (no supervisor). If
  they ever can, the pod's start would list them in the note the same way,
  taken from wherever they are recorded.
- A lifecycle pod that is ended gracefully (a drain, SIGTERM) already tells
  the session each command's exit through its supervisor. That message
  says only that the command was ended, not that the pod is going.
