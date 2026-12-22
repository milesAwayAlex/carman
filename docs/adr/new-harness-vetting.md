# new-harness-vetting: A new harness version is vetted before pods get it

Status: Proposed (2026-12-22). Builds decision 6 of ADR 0173 (its slice
B), and adds to ADR 0041 (the warm image), ADR 0059 (the dispatcher's
schedules) and ADR 0148 (the check matrix).

## Context

ADR 0173 made the image the one source of the harness's version: the warm
job builds the higher of the channel's version and
`agent.harness.minimumVersion`, and every pod links that copy. A new
version then reached pods at the warm job's next run with no check by
anyone. The owner asked (2026-12-22) that sessions and leads get version
updates regularly, with agents making sure an upgrade is safe, and that
the installation keep up.

What has caught a version's break in this installation is the first
harness's column of the check matrix (`scripts/check-parity.sh`), run in
trials on an image with the new release; the run for 2.1.356 (ADR 0173)
took the rows that exercise the harness's own behaviour. Until now that
was done by hand, and the week the installation ran 2.1.323 behind the
channel nobody was told.

## Decision

1. **A candidate, not warm.** With `agent.harness.vetting.enabled`, the
   warm job asks the dispatcher which version is promoted, and keeps the
   warm tag on that version (built again on a new agent image as before,
   or moved to a vetted candidate's build). Where the version it would
   build (the channel's, or the minimum where the channel is behind it)
   is another, it builds that onto the candidate tag
   (`agent.harness.vetting.candidateTag`, `candidate`) and tells the
   dispatcher; pods keep starting from warm. Nothing is promoted yet the
   first time: what the warm tag holds, else the agent image's own copy
   (the Dockerfile's pin, which comes with a deploy), is taken as
   promoted. So with vetting on, `agent.harness.minimumVersion` and the
   image's pin no longer move pods: each only names a candidate, or, the
   first time, what is adopted, and pods stay on the promoted version,
   though it is below the minimum or the pin, until a candidate passes or
   the owner promotes one (ADR 0173 had both move them at once).
2. **Who says what.** Only the warm job's pod, by its own token for the
   dispatcher (agent `agent-warm`), reports what it saw and built
   (`POST /v1/harness/report`); only a pod of the vetting task's own
   session gives a verdict (`POST /v1/harness/vetted`); only the owner
   promotes or holds by hand (`dispatcher harness promote|hold VERSION
   'WHY'`). The `harness.*` records are the dispatcher's: nobody emits
   them.
3. **Vetting is an agent task.** A candidate (a version on an agent
   image's digest) that is neither promoted, held nor in vetting is
   recorded (`harness.candidate`) and given to a task of the agent
   `agent.harness.vetting.agent` names (a lifecycle agent), on the check
   tier, within `budget` and `deadline`. Its session checks out the
   platform's repository at the commit deployed, and runs
   `harness-vet`, which runs the rows in trials on the candidate image,
   `parallel` at once, and gives the verdict itself. A job was weighed
   and not taken: the rows need what only an agent's session pod has
   (a checkout, the toolchain of its home, BuildKit, the sandbox's
   context and the build slots), and making a job of the agent image
   carry all of that is a larger change than the vetting. The session's
   own model use is one short check-tier session; the rows' real model
   use is the trials' allowance, on the cheapest model the meter for
   trials lists (ADR 0157). A task that could not be made is tried again
   each minute, five tries in all, before the candidate is held. Because
   a candidate is a version on an agent image, a new agent image makes the
   same version a new candidate, and ends the vetting of the one on the
   image before.
4. **The rows.** The rows of the matrix that exercise the harness's own
   behaviour and have caught version breaks: `check-lead-tasks.sh`
   (and `model`), `check-cut.sh`, `check-unheard.sh`,
   `check-model-switch.sh`, `check-session-model.sh`, `check-skills.sh`,
   `check-trial-messages.sh`, `check-attended.sh` (and `model`),
   `check-attended-director.sh model`, `check-session-life.sh`.
   `agent.harness.vetting.rows` names others. Each row is its own
   `check-parity.sh` run with a trial of its own name, so that rows run
   side by side; `parallel` (2) bounds them to what the node holds.
   The row `smoke` (the candidate's harness says its version and answers
   one turn) is for a trial of this path, not for an installation.
5. **Promote or hold.** A verdict that names every row asked, each
   passed, promotes the candidate (`harness.promoted`), and the
   dispatcher starts the warm job, which moves the warm tag to the
   candidate's build: pods started after that take it. Any row not
   passed holds it (`harness.held`), the warm tag left, and the owner is
   told once, with the rows that did not pass and the end of the output of
   as many of the first four as the notice has room for, saying how many
   more there are. A vetting task that ends
   with no verdict, is escalated, or runs 15 minutes past its deadline,
   holds it too, said so, and is ended. A session that finishes its task
   before its verdict lands is ordinary: a pass then still promotes the
   candidate, unless the task was cancelled or failed, or the owner or the
   channel has said otherwise since. A verdict recorded with no decision
   (the dispatcher stopped between the two) is decided from at the next
   minute. A held candidate is not vetted again until something changes:
   another version, or another agent image (a deploy). A verdict for a candidate no longer current is recorded and
   not acted on, and a newer candidate ends the older one's vetting
   task; so does a channel that goes back to another version while one is
   in vetting, so that a release taken back is not promoted by its pass.
   Reports are ordered by when each run read the channel (`at`), and one
   older than the latest is recorded and changes nothing. The owner's
   `promote` takes any version (the warm job builds it where no
   candidate's build is at hand), and sets aside the version it replaces:
   that one is not taken again on the same agent image until the owner
   promotes it, while a newer version, or a channel's version that was
   never promoted, is a candidate as before (on another agent image it is
   one again; `hold` keeps it out on every image). The owner's `hold`
   holds a version on every agent image, ends its vetting, and is not told
   back; the promoted version is not held: promote the one to go back to.
6. **The gap.** Each warm run reports the channel's version. `dispatcher
   status` and `carman top` show the version promoted, the channel's,
   the candidate and its state, and since when pods have been behind
   the channel. Behind it for longer than `behindAfter` (7 days) with no
   candidate in vetting, the owner is told once for that gap
   (`harness.behind`), with what stands in the way: a hold, a version set
   aside, a promotion the warm job has not carried out, or no candidate
   built.
7. **Standing pods on the warm image.** With vetting on, standing and
   attended agents start from the warm tag too (ADR 0173's one line),
   so that they take the promoted version at their next start.
8. **The small model.** `agent.harness.smallModel` names the model the
   harness uses for its own background requests
   (`ANTHROPIC_DEFAULT_HAIKU_MODEL` to every agent's harness): 2.1.356
   asks `claude-haiku-4-5-20251001`, which the installation's meter
   refuses. Empty by default.
9. **Off unless said.** `agent.harness.vetting.enabled` is false by
   default and needs the warm job, the dispatcher and a lifecycle agent
   named; with nothing set the render is unchanged. Off by default
   because a vetting run spends an agent's session, the trials' allowance
   and an hour or more of the node, and the agent that runs it is the
   installation's choice.

## Consequences

- With vetting on, a new release reaches pods a vetting run after the
  warm job first sees it (twice a day, then about an hour), and a broken
  one does not reach them at all; the owner hears of it once for each
  agent image it is tried on.
- The warm tag holds only a promoted version: a deploy builds the
  promoted version on the new agent image without vetting (the harness
  is the same), and a new agent image makes a held candidate a new one.
- Where the agent image changes more often than a vetting run takes (about
  an hour or more), each deploy ends the run under way and starts another,
  and no candidate reaches a verdict until deploys pause for that long; the
  gap is not told meanwhile, as a candidate is always in vetting. And a
  version held for a real break is vetted, and told as held, again after
  each such deploy, not once: the owner's `hold` stops both. An
  installation that deploys several times a day should expect this.
- The `harness.*` records are kept as long as the log is, not pruned: the
  promotion, the holds and the candidates' numbers are read from them.
- The vetting task is the installation's, made on the owner's behalf by
  the dispatcher; its session's model and budget are its tier's.
- Reversible: `enabled: false` gives back ADR 0173's warm job; the warm
  tag stays where it was.
