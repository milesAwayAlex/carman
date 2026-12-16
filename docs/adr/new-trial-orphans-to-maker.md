# new-trial-orphans-to-maker: What a trial's dispatcher made stays its maker's, and what is left over goes to its maker first

Status: Proposed (2026-12-15). The owner asked for it built ("leftover
alerts attributed to the trial and sent to its maker first"). Amends
ADR 0130 (whose everything is in the sandbox, and the orphans' notice),
with ADR 0054 (trials) and ADR 0138 (a session asks the session that
made its task).

## Context

Twice in one morning the owner was told "8 (then 6) objects in the
agents' sandbox with no owner alive". They were Jobs (`lifecycle-start-*`,
`message-*`) and session claims that a trial's dispatcher had started. The
API server had written that dispatcher's pod as their maker
(`made-by/pod-uid`, ADR 0130 section 1). The trial was redeployed while it
lived, a rollout replaced the dispatcher's pod, and the watch found the
maker pod gone. No session had recorded that pod (`session.started`), so
the owner fell to "the pod by its name" (ADR 0130 section 2): an owner that
ended when the watch first saw it gone. Two hours later the objects were
told to the owner as orphans, while the trial and the session that had
stood it up were both alive.

Under ADR 0130 a pod of the sandbox that is listed is "whatever that pod's
entry belongs to": the trial dispatcher's Deployment, and so the session
that made it. The pod's ownership was lost only when the pod went. Every
object of a trial carries `trial=NAME` (ADR 0054), but any agent can
write a label, and a label that decided ownership would let one session
hide its objects under another's trial, or take a trial over.

Every orphan went to the owner, even when the session that left it, or
the session that made that session's task, could have removed it in a
minute and knew why it was there. ADR 0138 already gives the path from a
session to the session above it for its messages to the owner.

## Decision

### 1. What a pod of the sandbox made stays its workload's when the pod goes

ADR 0130 already takes the owner of an object that a listed pod of the
sandbox made from the workload that pod is part of. For a trial's
dispatcher, that is its Deployment, and so the session that stood the
trial up. That answer is kept after the pod has gone. For each pod of the
sandbox that a listed object names as its maker, the watch keeps in its
mark the workload the pod was part of (its UID and `KIND/NAME`), that
workload's `trial` label, and the workload's owner as last seen. It keeps
them for as long as a listed object names the pod. Once the pod has gone:

- **While the workload is listed** (the trial's Deployment, after a
  rollout replaced its pod), the object is that workload's, alive while
  the workload's owner is. It becomes an orphan `orphanAfter` (2h) after
  that owner ended, as the trial's own objects do.
- **Once the workload has gone too** (a trial taken down but for what its
  dispatcher made), the object is that owner's as last seen
  (`workload_gone`, `workload`). It ended when the watch first found the
  workload gone, or when the owner ended, if that was earlier. So what
  `trial.sh down` did not take is told `orphanAfter` after the trial went
  down, to its maker first (section 2).

The owner carries `workload` (the workload's `KIND/NAME`), `trial` (the
workload's trial label, a claim) and `via` (the pod that made the
object), for the words alone. Everything that decides
ownership was written by the API server: the maker pod's UID, and the
controller references that `top` follows only from objects no pod made.
A label decides nothing, so another session cannot put its objects under
a trial, nor take a trial's objects as its own, by labelling them.

A maker pod that went before any pass saw it (one that lived under five
minutes), or that went before a mark from before this change, is the pod
by its name, as before. Reversible: the rule is in the watch alone, and it
changes no object and no policy.

### 2. A leftover goes to the session that made it first

An orphan of the sandbox whose owner is a session (a session's own, or a
trial's whose maker is one) is not told to the owner at once. The
dispatcher sends a message of its own to that session. If that session is
gone (closed, forgotten from the records, its conversation's archive
forgotten, or a job's run that ended), the message goes to the first
session above its task that is not gone, by ADR 0138's path: the session
that made a top-level task, or a child's parent task's latest session,
and so on up. A session whose task finished is resumed for the message,
as for any message (ADR 0101). The message caused by it says, for one
group (one owner in one namespace):

- how many objects, made by whom, which ended when; for a trial, that
  the trial is down where it is;
- each object and what it holds (the first thirty by name), with the
  agent's `sandbox/keep` reason where one is set;
- that nothing was deleted, and the command that removes them all
  (`kubectl --context sandbox -n NS delete KIND/NAME ...`);
- for each object made by a pod of the sandbox, the pod and its workload,
  with the workload's trial label as a label (a claim), and, where the
  workload is gone, since when;
- for a trial label on a workload still listed, that the trial's own
  `scripts/trial.sh sandbox down NAME` takes it all where the session
  stood that trial up and is done with it: the label is a claim, so the
  message names the trial without saying the session made it;
- how to say why one stays (`sandbox/keep`);
- from when the owner is told of what is still there (the first pass
  after that time);
- where it came to a session above, that the session it is about is
  gone, and why (ADR 0138's `passed`).

What was sent, to whom, and the sessions passed are recorded as
`sandbox.leftover` (not told). The watch keeps each object's
`asked` (when, which session, and whose the object was) in its mark for
as long as the object is listed. An object whose owner has changed since
(a trial stood up again by another session) is told to its new maker
afresh. The groups taken by one session in a pass are one message to
it. A session is sent at most one such message in `ownerAfter`, and a
group is told at most once in `ownerAfter`. What turns up in between (a
controller of a gone session's still making objects) waits for the next
message. The command that removes the objects
leaves out those an agent marked to keep, and names them apart. Their
reasons are quoted as an agent's words, not an instruction, on one line,
200 characters at most: the message comes in the dispatcher's voice, and
may reach a session other than the one whose agent wrote the reason.

The owner is told, through the `sandbox.orphan` notice as before, in
these cases:

- **at once**, where no session can take it: every session up the path
  is gone, the owner is not a session (no owner, a gone pod no session
  recorded, a run, a standing agent's pod, a user, a place), or the
  sessions cannot be read (failing open, as in ADR 0138);
- **`dispatcher.sandbox.ownerAfter` (1h) after the session was told**,
  where the object is still there and still an orphan. The notice says
  how many were told first, and when. An object whose owner came back in
  the meantime (the session resumed for the message and is still
  running) waits until it ends. Once the hour has passed, it is the
  owner's when the object is next an orphan, and the session is not told
  again.

What is removed within the hour is never told to the owner. Objects with
no owner keep their grace (`unownedAfter`), and then go to the owner as
before: nothing says whose they are. The installation's namespace is the
deploy's and the dispatcher's, and its orphans go to the owner as before.

Reversible: `ownerAfter` is a value (any duration but zero; the chart
refuses others), and without messaging the watch tells the owner at once,
as before.

## Consequences

- A trial redeployed while it lives no longer makes its dispatcher's
  Jobs and claims orphans. They are told only when the trial's maker has
  ended, or its dispatcher's Deployment is gone. The same holds for any
  workload of the sandbox whose pods make objects.
- The session that left something hears of it first, with the command
  that removes it, in a message that wakes or resumes it. A resumed
  session's follow-up costs a turn of the model. A session's leftover now
  reaches the owner an hour later than before at the soonest, three hours
  after its owner ended.
- A message is sent before the watch records it in its mark. A pass that
  stops in between sends it again at the next pass.
- The watch's mark holds a line for each pod of the sandbox that made
  something listed, and for each leftover told to a session.
- A session whose own controller keeps making objects after it ended (a
  trial whose maker ended while its dispatcher runs) is woken once an
  hour at most. So is a session above many children's: it gets one
  message for all of them. The owner is told hourly of what is still
  there.
- What remains forgeable: a session that may exec into a pod of the
  sandbox (agents have `pods/exec` there) can act with that pod's token.
  What it makes then names that pod as its maker, and is told to that
  pod's workload's owner, not to the session that made it. This is ADR
  0130's rule for a listed pod; this decision keeps it after the pod has
  gone.

## Checks

- `internal/dispatch/owners`:
  - A trial's dispatcher's Jobs and claims, made by a pod that a rollout
    replaced and by the pod that runs, are the session's that stood the
    trial up (session, task, trial, via). The watch's mark keeps them
    across a restart. They are alive while the Deployment is listed and
    the task open, and are told only once the Deployment is gone
    (`orphanAfter` after) or the task ended.
  - Another session's object labelled with the trial's name is that
    session's, and changes nothing of the trial's.
  - What a pod no pass saw made is that pod's, as before.
  - A leftover is told first to its session (`sandbox.leftover`, the
    message's words), and not to the owner within `ownerAfter`, across a
    restart too. After that it is the owner's, once, saying whom it was
    told to. What is removed in the hour is never his.
  - With no session to take a leftover, it is the owner's at once. With
    one session's makers not read, that session's alone is his.
  - A session is told once in `ownerAfter`. Two gone sessions' leftovers
    taken to the session above are one message.
  - A new maker is told afresh.
  - The message names the trial's `down` while the trial is up, leaves
    what is marked to keep out of the command, and bounds its reason.
- `internal/dispatch/pgxdispatch`: the message goes to the session.
  Once that session is closed, it goes to the one above, saying why. With
  every one gone, it goes to nobody (the owner gets nothing from
  messaging).
- `internal/dispatch/lifecycle/records`: a session as its own first maker
  is described (known, agent, task, gone once forgotten).
- `internal/dispatch/notice`: the owner's notice says how many were told
  first, and when, within the bound.
- `internal/chartcheck` and `cmd/dispatcher`: `ownerAfter` reaches the
  dispatcher (`DISPATCHER_SANDBOX_OWNER_AFTER`); one that is no duration,
  or zero, is refused.
