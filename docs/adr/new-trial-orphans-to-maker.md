# new-trial-orphans-to-maker: A trial's workload's objects are the trial's, and what is left over goes to its maker first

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
object of a trial carries `trial=NAME`: `scripts/trial.sh` puts it on what
it renders, and the trial's dispatcher puts its selector's labels on what
it makes (ADR 0054). The trial is up while the objects that `trial.sh`
made from an agent's pod are listed.

Every orphan went to the owner, even when the session that left it, or
the session that made that session's task, could have removed it in a
minute and knew why it was there. ADR 0138 already gives the path from a
session to the session above it for its messages to the owner.

## Decision

### 1. What a trial's workload made is the trial's

An object of the sandbox is the trial's when it carries `trial=NAME` and
the API server wrote that an account of the sandbox's own namespace made
it (`made-by/user` is `system:serviceaccount:SANDBOX:...`). A pod of the
sandbox (a trial's dispatcher, which runs as `trial-dispatcher` there)
made it, whether that pod is still listed (and labelled with the same
trial) or has gone. An agent's pod of the installation, or a person, never
makes an object the trial's this way, whatever it is labelled.

The trial's owner is its **maker**: the owner of the trial's own objects.
Those are the objects labelled `trial=NAME` that are part of no other
listed object and that no account of the sandbox made (what `trial.sh`
applied from an agent's pod or a person's machine). The maker is the first
of them whose owner is alive, else the one whose owner ended last. Objects
with no maker known, or whose maker is a gone pod that no session recorded,
are passed: an agent's pod may put any trial's name on what it makes. The
entry's owner is the maker's own (a session and its task, a user, a
place), with `trial` naming the trial and `via` the pod of the sandbox
that made the object. So the trial's objects are grouped, told and
answered at a task's finish (`MadeFor`) as the maker's.

- **While the trial is up** (any of its own objects is listed), an
  object of its workload is alive while its maker is. It becomes an
  orphan `orphanAfter` (2h) after the maker ended, as the trial's own
  objects do.
- **Once the trial is down** (none of its own objects is listed), the
  owner is its maker as the watch last found it while the trial was up.
  The watch keeps that in its mark for as long as an object of the
  trial's workload is listed. The owner ended when the watch first found
  the trial down, or when the maker ended, if that was earlier
  (`trial_down`). So what `trial.sh down` did not take is told
  `orphanAfter` after the trial went down, to its maker first (section 2).
  A trial that is down and that this watch never saw up (a mark from
  before this change) is owner kind `trial`, of no session known
  (`trial/NAME`), ended when first found so.

Reversible: the rule is in the watch alone, and it changes no object and
no policy.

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
- for a trial still up, its own `scripts/trial.sh sandbox down NAME`;
- how to say why one stays (`sandbox/keep`);
- when the owner is told of what is still there;
- where it came to a session above, that the session it is about is
  gone, and why (ADR 0138's `passed`).

What was sent, to whom, and the sessions passed are recorded as
`sandbox.leftover` (not told). The watch keeps each object's
`asked` (when, and which session) in its mark for as long as the object
is listed.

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
  ended, or the trial is down.
- The session that left something hears of it first, with the command
  that removes it, in a message that wakes or resumes it. A resumed
  session's follow-up costs a turn of the model. A session's leftover now
  reaches the owner an hour later than before at the soonest, three hours
  after its owner ended.
- A message is sent before the watch records it in its mark. A pass that
  stops in between sends it again at the next pass.
- An agent's pod in the sandbox could label its own objects with a live
  trial's name to put them under that trial's maker until the trial ends.
  The objects are then told to that maker, and an hour later to the owner.
  The trial's own objects must be made by no account of the sandbox, so
  such a pod cannot make itself a trial's maker.
- A trial whose own objects are all down while a leftover stays is
  remembered by the watch's mark; a mark from before this change has no
  maker for such a trial (`trial/NAME`, told to the owner).

## Checks

- `internal/dispatch/owners`: a trial's dispatcher's Jobs and claims, made
  by a pod gone in a rollout and by the pod that runs, are the trial's
  maker's (session, task, trial, via), alive while the trial is up and its
  task open, and told only once it is down (`orphanAfter` after) or its
  maker's task ended. What a gone pod made with no trial's label, and the
  trial's label on what an agent's pod made, are as before. A trial down
  with no maker known is `trial/NAME`. A leftover is told first to its
  session (`sandbox.leftover`, the message's words), not to the owner
  within `ownerAfter`, across a restart too; it is the owner's after, once,
  saying whom it was told to. What is removed in the hour is never his.
  With no session to take it, or the makers not read, it is his at once.
  The message for a trial says its `down` while it is up.
- `internal/dispatch/pgxdispatch`: the message goes to the session, past
  it once it is closed to the one above (saying why), and with every one
  gone to nobody (the owner gets nothing from messaging).
- `internal/dispatch/lifecycle/records`: a session as its own first maker
  is described (known, agent, task, gone once forgotten).
- `internal/dispatch/notice`: the owner's notice says how many were told
  first, and when, within the bound.
- `internal/chartcheck` and `cmd/dispatcher`: `ownerAfter` reaches the
  dispatcher (`DISPATCHER_SANDBOX_OWNER_AFTER`); one that is no duration,
  or zero, is refused.
