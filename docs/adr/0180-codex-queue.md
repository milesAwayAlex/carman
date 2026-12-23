# 0180: A message starts a turn in an idle Codex, by Codex's own queue

Status: Proposed (2026-12-23). Changes ADR 0148's row on waking an idle
session and its slices C2 and C3 where they type a line into Codex's
window; rests on ADR 0075's watcher, ADR 0117's messages that never wait
and ADR 0127's causes.

## Context

A session on Claude Code keeps a listener, a hook that waits and wakes it,
so a message starts a turn in an idle session whether or not a person is
at its window. No hook of Codex's waits (ADR 0148). The pod typed a line
into Codex's window instead, and only where nobody was at it, since a line
typed into a window a person is using could join what they are writing. A
person at an idle Codex was told on the status line that a message was
waiting, "but codex has no listener", once a minute, and it came only with
the next line they sent.

Three ways to start the turn were named. The first was tried against the
stand-in, with the release the image pins (0.177.4) and no model:

- **`codex queue --thread ID --message TEXT`** writes the text to a database
  in `CODEX_HOME`. Every open Codex looks there each ten seconds and, where
  that conversation is idle, starts a turn with it, not through the
  composer.

| case | what happened |
|---|---|
| idle, the prompt empty, a client attached | the turn starts by itself, 1 to 10 s after |
| a line half typed | the turn starts; the line stays in the prompt, can be typed on, and is sent whole when Enter is pressed |
| a menu open; tmux's copy mode; a `!` command | the turn starts, the menu stays open |
| busy | held, and started after the turn's `Stop` |
| two queued | two turns, in order |
| Codex closed | kept, and run when the conversation is next opened, by `codex exec resume` too |
| opened again, no line typed yet | starts |
| after `/new` | runs in the conversation it was queued for, in the background |
| after a turn an error cut | starts |
| after a turn the person interrupted (Esc) | does not start until the next turn they send has ended, nor after Codex is opened again |
| the hooks | called as for a typed line; a refused tool call, a blocked `Stop` and added context hold; nothing in the prompt's hook says who sent it |
| the prompt's hook refuses the line | no request to the model, no `Stop`; Codex shows the reason and is idle |
| what listens in the pod | nothing new: Codex's one loopback port asks for a token |

- **Codex's app server**, the window a client of it: not built. It would put
  a server and a protocol marked experimental between every window and its
  session, for what the queue does with a command.
- **Typing the line where the prompt is empty, a person there or not**: not
  built. Between the look and the keys a person can begin to type, and
  their line would be changed.

## Decision

1. **The pod queues the platform's line in Codex.** For an idle session on
   Codex that messages wait for, the pod's supervisor (a session's pod) or
   its watcher (a standing pod) runs `codex queue` on the session's own
   conversation (`harness.CodexQueue`). The line is `message.WakeLine`: a
   message came, from whom, and that the platform wrote the line and nobody
   typed it. It carries none of the message's own text.
2. **The turn is the message's.** The prompt's hook knows the line
   (`message.IsWakeLine`) and takes the messages as woken by it, `wake` and
   not a typed prompt, so the turn's cause is the message (ADR 0127), with
   a person at the window or not. A person who typed the very line would get
   the same: the messages, and a turn that is not theirs.
3. **Handed over once.** The hook takes the messages as any hook does, by
   the dispatcher's one hand-over. A line that finds nothing waiting (the
   messages came with another turn first) is refused at the prompt's hook,
   and no turn runs. Where the dispatcher does not answer, the turn goes on
   and its `Stop` asks again. A turn that did not take the messages is begun
   again after a minute (in a standing pod two), then after twice as long
   each time, an hour at most; a new message is not held back by one before
   it.
   A line left in the queue (the person took the message with a line of
   theirs and stopped that turn) is also run by a later headless turn's
   Codex, as it ends, and cut there: in a headless turn the hook refuses
   the line and takes nothing, since a message taken then would be lost.
4. **Where Codex starts none, as before.** The conversation's last turn was
   interrupted by a person (`harness.CodexInterrupted`), the line could not
   be queued, or no turn began within 30 seconds: `agent-wake` types the
   same line where nobody is at the window and its prompt is empty. A
   person who is there is told, once for each message: "A message from X
   waits for this session. It comes with the next line you send."
   (`message.WakeTell`.)
5. **An idle Codex is told as idle.** The dispatcher says that a message
   waits only of a session it has as idle at a terminal, and Codex calls no
   hook in two cases. For a turn a person stops, the pod reads the end from
   the conversation, and the supervisor or the watcher (at its second look)
   tells the dispatcher the session is idle; until then a message was held
   for a turn that did not run. A session said busy by the hook of a
   command that outlived its turn, or by the first hook of a turn stopped
   or refused at once, is told as idle in the same way; not while another
   conversation of the window (after `/new`) is in a turn. The word
   says since when it is so, and changes nothing where a prompt was taken
   or a turn began after that, so that it does not end a turn just begun
   (ADR 0127). For a window just opened on a session, whose
   first hook comes with its first turn, the supervisor says it is idle
   there; until then the message waited for the person's first line. (Every
   opening in a standing pod is a turn.)
6. **Whom the message is from** comes with the dispatcher's look for the
   pod (`from` beside `messages` in `/v1/attend`). From a dispatcher that
   does not say it the words name nobody.

## What holds

- What a person has typed is neither changed nor sent.
- The deny rules, the gate and the messages of the turn's end are Codex's
  hooks, called for this turn as for a typed one.
- Nothing outside the pod can queue text: the queue is a file in the
  session's home. The commands of the session's own model run as the same
  user and could write it, as they could type into the window (tmux)
  before; what they queue that is not the platform's line is a prompt like
  one typed there, and gains no more than the session has.
- A session on Claude Code is as it was, but for the words told where its
  listener does not run.

## Consequences

- A message for an idle session on Codex starts its turn some 20 to 45
  seconds after it was sent: the dispatcher lists a session as unheard after
  20 seconds idle, the pod looks each 5 or 10, and Codex each 10. On Claude
  Code the listener takes it at once.
- The behaviour is of the release pinned. `check-session-attach.sh`,
  `check-attended.sh` and `check-unheard.sh` with `HARNESS=codex` try it in
  a real Codex, with a person at the window, a draft, a menu and a stopped
  turn; a release that changes it falls back to decision 4.
- The hook, the supervisor, the watcher and `agent-wake` are in the image:
  a pod that runs has it when it is replaced.
- A left line cut in a headless turn may leave the conversation with an
  interrupted turn at its end; the next message is then as in decision 4,
  until a turn has ended.
- On the owner's machine nothing changes: no watcher there wakes a session.
