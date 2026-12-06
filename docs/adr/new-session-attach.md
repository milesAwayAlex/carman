# new-session-attach: The owner goes into a lifecycle session, wherever it is

Status: Proposed (2026-12-06). Amends ADR 0099 (a person attaching, one of
its wakes, is built), ADR 0103 (going to a routine's session is no longer
out of this round) and ADR 0091 (two rules on whose word a start takes).

## Context

The owner's vision: a session is a unit he can go to, wherever it is.
Under ADR 0099 a task's session lives on its own volume and is in a pod
only while it works; it is suspended hot, copied cold, archived. He can
write to such a session (a message wakes it, ADR 0100 and 0101), but not go
into it: `carman go` and `scripts/deploy.sh CONTEXT agent resume` look for
a job's conversation on the shared sessions volume, and a lifecycle
session's conversation is on its own (ADR 0103 lists this as a limit). So
the dreamer's question in a scheduled run's report can be answered only by
message, and ADR 0097's record of the owner's words, which needs a
conversation the dispatcher records him as opening, has no path while the
dreamer is under the lifecycle.

ADR 0099 already lists "a person attaching" among the wakes, and ADR 0057
and 0071 give the way to a session: `carman go`, a view of one window of a
pod's tmux (`agent-view`), attached again after a dropped connection.

## Decision

### Where it shows

The dispatcher's list of peers (`/v1/peers`) says, of each session the
lifecycle's records have, its task (id, title, state) and its tier (pod,
held, hot, cold, archive, forgotten, passed), and the session its task went
on in when it handed it over. `carman go --list` and `carman top` show such
a session with its tier and task (`suspended (hot), task t1206-... open:
TITLE`), not as a job's kept conversation.

### Going to one

`carman go WORD` for a lifecycle session asks the dispatcher to attach the
owner (`POST /v1/lifecycle/attach`, as the owner where his token is at
hand, else as his machine; nobody else), and is told where the session is:

- A session that handed its task over is not gone to: the answer names the
  session that has the task now, and `carman go` goes there, saying so.
- A session whose task has finished is resumed for a follow-up by the
  caller (ADR 0101), its task left as it is, under the follow-up's budget
  (`sessions.followUpBudget`); a cut at that budget ends his conversation
  as any follow-up's.
- A session with a pod (tier pod or held) is gone to in that pod.
- Any other (hot, cold, archived, forgotten) is woken for him: a wake of
  kind `attach`, the dispatcher's task `lifecycle-attach/SESSION/UNIX`, in
  the sessions' pool ahead of every other wake (priority 200), not held for
  room (`sessions.maxLive`): he is at his terminal, waiting, and the pod
  is his. Its Job is the session's as any wake's (ADR 0099). A cold or
  archived session's volume is restored first, as for any wake; a
  forgotten one gets a new volume, and its conversation starts again at
  his terminal (no turn of its brief runs for it).
- A session in a pod only to compact it is not gone to there (that pod
  opens nothing at a terminal): he is told it compacts and waits for it to
  go, then it is woken for him.

While the pod comes, `carman go` asks again every two seconds and says what
the session is waiting for: a place among the sessions' pods, its volume
being restored from the store (with the copy's size), its pod starting, and
how long it has waited. The same request a second time starts no second
wake; one asked within a minute of the last is the same.

### The opening is the owner's, by his token

Once the pod is there and its supervisor has reported it, the dispatcher
records the opening itself (`session.opening`, ADR 0091), as the caller its
token is (the owner, or his machine), how (`carman go`, attached to a
lifecycle session), where from (as said), and the pod it is for (its name,
as ADR 0097 requires: a word for a start in that pod only, once). Such a
word waits as long as the pod may live (12 hours), not the five minutes
another opening waits: he may wait for a turn that runs before his start
comes, and it is taken in that pod once.

Two rules of ADR 0091 change:

- **A change of a session's kind in the same pod is a start.** Attaching
  starts the harness interactively in a pod where it ran headless; leaving
  goes back. Each is a start of its own, with its own opener.
- **An interactive start in a pod of a Job the dispatcher started for a
  task takes only a word that names that pod.** A headless start there stays
  the dispatcher's, whatever word waits (ADR 0097).

And a lifecycle session's supervisor now names its pod's task and attempt
when it says the session is there, so that every headless start of a
lifecycle pod is recorded as the dispatcher's, for that task (it was
"nobody said": a Job's pod was known by the Job's name and a dash, and
Kubernetes cuts a long Job's name to 58 characters, the dash with it, when
it names the pod, as it does every lifecycle Job's). A word may name the
pod itself, not only its Job (ADR 0097 said so; only a Job's name was
matched).

So in a dreamer's session the owner went into, the present start is his,
and ADR 0097's check passes; in a scheduled run, a run for a message, or
the headless turns after he has left, it is the dispatcher's, and does not.

### In the pod

`carman go` runs `agent-view SESSION SESSION` in the pod, with its beat, as
for a standing agent's session (ADR 0071). In a lifecycle session's pod,
`agent-view` first runs `dispatcher attach SESSION`, which asks the pod's
supervisor to open the session for a person and waits until it is open
(saying so while a turn of the session runs: he is let in when it ends).

The supervisor opens the harness interactively, in the pod's tmux, in a
window named for the session: `claude --resume ID` on the session's model
and effort, with the agent's flags (its limits, as every turn of its has),
in the session's working directory, as an interactive session of the
dispatcher's hooks (its listener, its messages). The harness's first-start
questions (onboarding, trust in the directory and in each one its flags
add, the warning of its permission mode) are answered in the home as the
job's own start answered them, so that he lands in the conversation.

While it is open:

- The supervisor takes no message for the session: the harness's hooks do,
  between tool calls, at a turn's end, and by its listener when it is idle,
  as in any interactive session.
- The session is not suspended: the grace does not run, and the pod stays.
  Registered commands, the gate at each turn's end, a hand-over and the
  limits hold as for any turn.
- The records say so: `lifecycle.session.attached` (the pod) when it opens,
  `lifecycle.session.left` when it is ended, the tier staying pod.

### Leaving

He leaves by leaving the view (closing the window his `carman go` is in,
or the view's own ending). When no client has been at the session's window
for fifteen seconds (a dropped connection that `carman go --keep` attaches
again comes back within that) and no turn of it runs, the supervisor ends
the interactive harness, says the session is headless again, and the
normal suspension resumes: the grace counts from his leaving, and what
comes for the session meanwhile is a headless turn as before. Ending the
harness himself (`/exit`) is leaving too. A pod opened for him that he
never reaches is left after five minutes the same way.

Between turns the supervisor waits for messages a few seconds at a time
(`attachPoll`, 3 s), and looks between those waits for a person asking to
go in: ending a wait under way would lose a message the dispatcher had
just handed over. A harness at his terminal that is ended there takes its
listener with it, as any interactive session's does; a message that
listener had just taken is lost the same way, a gap this record does not
close.

## Not chosen

- Keeping the interactive harness until the grace ends: what came for the
  session after he left would be a turn of a start recorded as his.
- A second pod beside the one that runs the session: one pod at a time has
  the volume (its lock), and a turn in progress would be two writers of one
  conversation.
- Letting him into a turn that runs: a headless turn has no terminal. He
  waits for its end, told so.
- Holding his wake for room (`sessions.maxLive`): he would wait at a
  terminal for another session to suspend, with nothing to do about it.

## Consequences

- The owner can answer a routine's question in the conversation that asked
  it, the next day, and the dreamer can record his words there.
- A session he is in holds a pod for as long as he is there, up to the
  pod's deadline (`sessions.podDeadline`, 12 h).
- A follow-up's budget bounds a conversation he has with a finished task's
  session; `dispatcher task` does not extend a follow-up.
- What a follow-up's first turn is told (how it was resumed, what an archive
  dropped) goes to its next headless turn; the interactive harness is not
  told, and `dispatcher attach` shows it to him before the view opens.
- Checked by `scripts/check-session-attach.sh CONTEXT` in a sandbox trial
  with a real harness and the stand-in (no model): a suspended session is
  woken by `carman go` and he is attached in its pod on its conversation
  (about 45 s from hot to his screen), the start recorded as the owner's;
  a turn typed there runs on the session's volume and a message sent
  during it reaches the harness between tool calls; past the grace with
  him there it stays; he leaves (his terminal closed), the pod records it
  some 18 s later and suspends the session the grace after he left, its
  next start the dispatcher's. The dreamer's scheduled consolidate cites
  the owner and memory refuses it as opened by the dispatcher; in that
  session, gone into by the owner, the same note is taken, its evidence
  saying the owner opened the conversation.
