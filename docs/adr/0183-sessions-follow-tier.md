# 0183: Sessions follow their tier on the same harness

Status: Proposed (2026-12-24). Changes the lifetime of the model and
effort in ADR 0099's session profile. Extends ADRs 0106, 0172 and 0179.

## Why

A long-lived conversation could stay on a retired model across every
wake. Repeating the original request could route it to another harness,
which cannot continue the conversation. A standing pod can also outlive
several changes to the tiers.

## Decision

Keep the assigned tier and the harness together. At each harness start
use that pair's current model and effort from the dispatcher. Resume the
same conversation. A process already running, including an open terminal,
finishes on its existing settings. A change of model can cost one uncached
read of the conversation.

* Keep the request and initial routing decision for accounting. Look up
  the assigned side of a split, without drawing again. For a weighted map
  remember its name as well as the fixed name used for permissions. That
  lets the same harness acquire or lose a qualified name as the map
  changes. Retain the original release checks. An ordinary hand-over
  inherits the assignment. A named move or a provider fallback by rule
  can start a different conversation on another harness as before.
* A concrete model with no assigned tier stays pinned. Matching an
  answer to a tier never assigns it. The special routing rule for new
  headless work naming the strongest model still applies (ADR 0172).
  A queue item keeps its original selection. Hold dispatch if the named
  side is gone or has changed harness. The resulting task's session
  follows the pair from its first launch.
* Record the original strongest-model charge on fixed tasks and queue
  items as well as splits. Carry it through dispatch and inheritance.
  A rename cannot free a slot. A move keeps the earlier charge for
  accounting and classifies the new assignment separately.
* For a non-attended task with no evidence that the strongest model
  was granted, keep the last settings and warn once if a refresh
  would promote it to that model. Retry on later starts. An older
  fixed assignment whose tier now selects the strongest model reserves
  a slot even when the original charge is unknown. For an older
  unsplit session, assignment to the configured strongest tier is
  evidence of a rename. A recorded negative decision takes precedence.
  An entry already using the strongest model can follow a rename
  without a new child grant.
* For an explicitly named task tier, take the first available effort
  from the task override, tier, entry and installation default. An
  entry's own explicit effort takes priority over its default tier.
  Removing an effort can clear it.
* If the pair is gone, keep the last model and effort and record the
  warning once. Check again on each start. Without a usable previous
  selection, refuse a missing tier. A failed standing resume on a tier
  must never fall through to starting a fresh conversation.

## Where the decision is made

For tasks and attended conversations the runner prepares the pod with
the current settings. The dispatcher updates the profile under the
session lock when the pod reports and on a supervisor's `launch` report
before a headless turn or attach, even within one pod. On a failed
launch lookup (five second timeout) the supervisor logs the problem and
uses the last good reply so it can still deliver work it already took.

On a standing pod `agent-open --run` identifies the local conversation
and asks `GET /v1/attend/settings` for the current tiers and that
conversation's saved selection. Only the agent's own standing sessions
on that pod name qualify. Retry a temporary lookup failure twice.
A configured dispatcher must answer. Standalone
use without a dispatcher retains local resolution. The SessionStart hook
records the selection once the harness has supplied the conversation id,
including on a container restart with the same pod UID.

A blank model in the standing pod's list means the entry supplied
the default. A later explicit choice in the list takes effect at the
next start, even when the window was already open. A concrete entry
default is read at each start. A session already assigned a tier
keeps that tier. An explicit open by name can choose another harness
and its own conversation. This includes resetting to the entry default.
A wake with an id uses that conversation on its own harness. A saved
choice for the other harness applies on the next open by name.
Where only a name is available and both harnesses have a transcript,
use the one written most recently.

This decision covers lifecycle and standing sessions. A job outside the
session lifecycle that resumes from a transcript alone has no recorded
tier assignment and retains its previous behavior.

The session record keeps the latest selection separately from what the
harness reports answering. A transition is reported once in a lifecycle
pod or launch event (`tier_change`) or standing `session.started` event.
The current pair, model, effort and latest change remain visible in
`carman go --list` and `carman top`.

## Existing records and rollout

Use a recorded assignment and harness on old profiles, including the
chosen side of a split. Profiles from before the second harness ran
on Claude. Older records, including queued items and tasks waiting to
start, cannot distinguish explicit effort from a previous tier default.
Where the pair is known, follow its effort too.

On old standing sessions, use the tier in the list or the default
entry tier when its model column is blank. An explicit concrete model
there stays pinned. If the whole row is missing, mark the recovered
row and retain the last known model. A switch inside the harness
alone does not change the recorded assignment.

The new fields are optional in existing JSON records. Update the
dispatcher first, then the agent image. Standing pods on OnDelete need
the new image once. Later tier edits reach them through the dispatcher.
Rolling the images back restores the prior launch behavior.

## Evidence

In an isolated home, Codex 0.177.4 through `child-harness` sent a
different model and reasoning effort on `resume` to a local Responses
fixture. Both turns completed with one thread id and the second request
included both prompts. The CLI also emitted a model-change warning as an
error item before the turn. The reader test covers that sequence.
