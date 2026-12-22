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
   promoted.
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
   trials lists (ADR 0157).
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
   told once, with the rows that did not pass and the end of each one's
   output. A vetting task that ends with no verdict, or runs past its
   deadline, holds it too, said so. A held candidate is not vetted again
   until something changes: another version, or another agent image (a
   deploy). A verdict for a candidate no longer current is recorded and
   not acted on, and a newer candidate ends the older one's vetting
   task. The owner's `promote` takes any version (the warm job builds it
   where no candidate's build is at hand, and the channel's is then a
   candidate again); his `hold` holds a version on every agent image,
   ends its vetting, and is not told back to him; the promoted version
   is not held: promote the one to go back to.
6. **The gap.** Each warm run reports the channel's version. `dispatcher
   status` and `carman top` show the version promoted, the channel's,
   the candidate and its state, and since when pods have been behind
   the channel. Behind it for longer than `behindAfter` (7 days) with no
   candidate in vetting, the owner is told once for that gap
   (`harness.behind`).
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
  one does not reach them at all; the owner hears of it once.
- The warm tag holds only a promoted version: a deploy builds the
  promoted version on the new agent image without vetting (the harness
  is the same), and a new agent image makes a held candidate a new one.
- The vetting task is the installation's, made on the owner's behalf by
  the dispatcher; its session's model and budget are its tier's.
- Reversible: `enabled: false` gives back ADR 0173's warm job; the warm
  tag stays where it was.
