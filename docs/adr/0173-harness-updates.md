# 0173: The harness's version has one source, the image, from the channel and a minimum

Status: Proposed (2026-12-22). Adds to ADR 0041 (the warm image) and ADR
0045 (the harness's settings); the vetting of a new version before pods
get it is a later slice of this record.

## Context

The owner runs Claude Code 2.1.356 on his own machine while staying on
the stable channel: the harness's `minimumVersion` setting beside
`autoUpdatesChannel: stable` ("stay on this version until stable catches
up"). The newer release knows newer models for the work and scoped
tiers. He asked for the same for the installation's agents (2026-12-22),
and then for one way the version is chosen: one setting, the harness
built into the image, updates with the channel, sessions and leads kept
up regularly.

How the version was chosen until now, and what each kind of pod ran on
2026-12-22 (read from the pods by the host):

- `agent-env` installed the harness at a pod's start with its vendor's
  installer from `HARNESS_CHANNEL` (stable), where the home had none,
  bounded by `AGENT_HARNESS_INSTALL_SECONDS`; a job linked the warm
  image's copy (ADR 0041) instead, and an interactive agent kept the copy
  in its home, which updated itself along the channel.
- The installation has set `AGENT_HARNESS_INSTALL_SECONDS: "0"` in
  `agent.env` since 2026-12-15, the line out being too slow to install
  within the bound; the warm job took the same value as "install off", so
  the warm tag held the plain agent image. Every job and session pod
  (director, lead, task sessions) ran the Dockerfile's pin, 2.1.323.
- The standing pods desk and platform ran 2.1.352 from their homes'
  own copies, which had updated themselves on stable on 2026-12-18.

So two populations, neither on the channel by design, and a version that
moved, where it moved, with no check by anyone.

### What was measured (2026-12-22, scratch homes, no model)

On the 2.1.356 release binary (linux-arm64, its manifest's checksum), with
`autoUpdatesChannel: stable` and the stable channel at 2.1.352:

- The release's code is bytecode; its strings are those of 2.1.323's
  readable source: an update target below `minimumVersion` is skipped
  ("Skipping update to X: below your minimumVersion setting"), and
  `claude update` says "The stable channel is at 2.1.352, which is below
  your minimumVersion setting (2.1.356). Staying on 2.1.356."
- Interactive start of a native 2.1.356 with no minimum: within ten
  seconds its updater downloaded 2.1.352 and relinked
  `~/.local/bin/claude` to it ("Update installed"). With
  `minimumVersion: 2.1.356`: "Skipping update to 2.1.352: below your
  minimumVersion setting (2.1.356)", and it stayed.
- With `env.DISABLE_AUTOUPDATER: "1"` in the settings: no update check at
  all.
- A 2.1.352 home with `minimumVersion: 2.1.356`: the updater looked for
  2.1.352 and did nothing. The setting never moves a harness up.
- `claude -p` (a task session's, a job's) made no update check in 90 s,
  with or without the minimum.
- The vendor's installer given the channel (`install.sh stable`, as a
  pod's start did) with `minimumVersion: 2.1.356` in the home's settings
  installed nothing, printed "successfully installed! Version: 2.1.352"
  and exited 0. Given the version (`install.sh 2.1.356`), it installed it.
- The npm package's binary in the image is the native release's, byte for
  byte (2.1.323's checksum is its manifest's).
- Models: 2.1.352 and 2.1.323 do not refuse `claude-opus-5-6` or
  `claude-sonnet-5-6`. Through the installation's meter each answered a
  turn on the real model; they print `[claude-code:unrecognized_model]`,
  send it as an unknown model (`max_tokens` 32000 where the known ones
  get 128000; 2.1.352 leaves out the per-turn-control beta) and count its
  cost as unknown. 2.1.356 knows both (128000, list price), and its
  `opus` and `sonnet` aliases name them where 2.1.352's name the 5.5
  models.

## Decision

1. **One setting.** The harness comes from the vendor's channel
   (`HARNESS_CHANNEL` in `agent.env`, stable unless said), with an
   optional minimum, `agent.harness.minimumVersion` (empty by default):
   while the channel is behind it, the harness is held at it; once the
   channel passes it, nothing more changes and the channel is followed.
   It is given to every agent's pod, the dreamer's and the warm job's as
   `HARNESS_MINIMUM_VERSION`; one that is not a version, or an `env` that
   sets that variable itself, fails the render. Unset, the render is what
   it was.
2. **Built into the image.** The warm job builds the higher of the
   channel's version and the minimum, giving the installer the minimum by
   name where it is the higher, and rebuilds when either moves (so when
   the channel passes the minimum). A failed install is tried twice more,
   a while apart. `AGENT_HARNESS_INSTALL_SECONDS` no longer stops it: only
   a channel the installer refuses does. Its line says `minimum=` where
   one is named, and `fallback=VERSION` where the agent image's own copy
   is older than what it built.
3. **Every pod runs the image's copy.** A job, a task's session, a lead,
   a standing or attended agent: its start links the warm build's copy,
   else the image's own (the Dockerfile's pin), where the installer would
   put it, and installs nothing where the image has one, so no start
   waits on the line out. A standing home that kept a copy of its own is
   pointed at the image's at its own next start (the old copy is left
   unused); a `~/.local/bin/claude` that is not a link is left, said. Only
   an image with no copy at all installs at the start, the installer given
   the channel or the minimum by name as the warm job does.
4. **The settings say it.** Every pod's harness settings say
   `autoUpdatesChannel` (as before) and `minimumVersion` (the minimum,
   where one is named), and a harness linked from the image does not
   update itself (`DISABLE_AUTOUPDATER` in the settings' `env`): the image
   is the one source, and nothing moves a pod below the minimum. What a
   start put there is taken away when it is no longer said; what the user
   set stays.
5. **The fallback.** The Dockerfile's pin is what pods run where the warm
   tag holds no build; it is raised to 2.1.356, the minimum asked for
   now, and kept at or above any minimum an installation names. The warm
   job's `fallback=` says when it has fallen behind.
6. **Vetting** (a later slice): the warm job builds a candidate, the
   first-harness checks of the parity matrix that have caught version
   breaks run on it in a trial, it is promoted on a pass and held on a
   failure (the owner told once, with what failed), every promotion and
   hold recorded, and the gap between what pods run and the channel shown.
   Until then, a new version reaches pods at the warm job's next run, as
   before; 2.1.356 was checked by hand (below). Built as ADR
   new-harness-vetting.

## 2.1.356 against carman (2026-12-22)

The changelog from 2.1.348 to 2.1.356 was read for hooks, settings,
headless runs, auto mode, the Stop and StopFailure hooks, compaction,
model switching and account dialogs. What touches carman:

- 2.1.354 adds Opus 5.6 and Sonnet 5.6 and makes them the `opus` and
  `sonnet` defaults; effort starts at medium on them. The chart names
  models by ID and an effort for every agent, so the aliases' move
  changes nothing here; a tier moved to a 5.6 model is a change of the
  tiers, not of this record.
- 2.1.352: with a custom certificate (every pod trusts the proxy's), some
  model requests use paths under `/v1/messages/`; the binary names
  `/v1/messages/evaluate_safeguards` and `/v1/messages/threads/`. The
  meter refuses a POST under `/v1/messages/` other than `count_tokens`
  and `cache_touch` (ADR 0113). Desk and platform have run 2.1.352
  through it since 2026-12-18; the trials below run through it.
- 2.1.353: `x-api-key` is no longer sent with `ANTHROPIC_AUTH_TOKEN` and a
  custom base URL. Pods give the placeholder as `CLAUDE_CODE_OAUTH_TOKEN`,
  so nothing changes.
- 2.1.349 and 2.1.352: a command with a long `sleep`, or over a minute
  old, may move to the background, and a `PostToolUse` hook then sees
  little or no output; not in `claude -p`.
- 2.1.353: native installs, from 2027-01-06, stay on their version when a
  channel moves back below 2.1.353; `claude install VERSION` still
  installs it. The warm job names a version or the channel to the
  installer in a new home each time, so a rollback of the channel is
  still followed.
- 2.1.354, 2.1.355 and 2.1.356 fix `claude -p` with background work and
  with a usage-limit update after the result ("No messages returned").

The first harness's column of `scripts/check-parity.sh` ran in trials on a
base whose harness is the 2.1.356 release (the warm image with the
binary laid over the image's copy), on main 8d11c47c; the last run of the
matrix (2026-12-21, main ec7cef56) was on the image's 2.1.323.

Every row run passed on 2.1.356; none failed. The trials' real model
use was claude-haiku-5-5 only (the classifier rows): 2.9k input, 13.1k
output, 205k cache-write and 1.31M cache-read tokens, about 0.45M
weighted, beside six one-turn calls of 5.6 and 5.5 models through the
installation's meter for the model measurements (about $0.2 at list).

| check | 2.1.356 (main 8d11c47c) | last run, 2.1.323 (main ec7cef56) |
|---|---|---|
| check-lead-tasks.sh | pass | pass |
| check-lead-tasks.sh model | pass (classifier on claude-haiku-5-5; step 4 included) | fail x2 (check bug at step 4) |
| check-cut.sh | pass (twice) | pass |
| check-unheard.sh | pass | pass |
| check-model-switch.sh | pass | pass |
| check-session-model.sh | pass | pass |
| check-skills.sh | pass | pass |
| check-attended.sh | pass | pass |
| check-attended.sh model | pass | pass |
| check-attended-director.sh | pass | pass |
| check-attended-director.sh model | pass | pass |
| check-session-life.sh | pass | pass |
| check-trial-messages.sh | pass | pass |
| check-stand-in.sh | pass | pass |
| check-trial-proxy.sh | pass | pass |
| check-proxy-reach.sh | pass | pass |
| check-session-runner.sh | pass | pass |
| check-session-schedule.sh | pass | pass |
| check-queue.sh | pass | pass |
| check-run-report.sh | pass | pass |
| check-trial-agents.sh | pass | pass |
| check-timed.sh | pass | pass |
| check-session-attach.sh | pass | pass |

Not run on 2.1.356, as rows that do not exercise the harness's own
behaviour: check-reading, check-improve, check-backup-copy,
check-session-tier(-trial), check-account, check-switch, check-binding,
check-proof, check-compact. A trial of this slice with the minimum set
to 2.1.356 passed check-skills, and its job pods' settings said
`autoUpdatesChannel: stable`, `minimumVersion: 2.1.356` and
`DISABLE_AUTOUPDATER: 1`, their harness 2.1.356 linked from the image.

Seen in the trials: a standing pod's 2.1.356 asks
`claude-haiku-4-5-20251001` for work of its own in the background (two
requests a pod), which the meter for trials refused, with no effect on
any check.

## Consequences

- With the minimum set to 2.1.356, a deploy that builds the agent image
  (its pin now 2.1.356) and runs the warm job puts every job and session
  pod on 2.1.356 at its next start, without lifting
  `AGENT_HARNESS_INSTALL_SECONDS`; that value no longer does anything
  where the image has a copy, and can be removed from the definition.
- Standing pods (desk, platform, studio) start from `agent.image`, not the
  warm tag: at their own next restart they run the image's own copy, the
  pin, not the channel. Moving them to the warm tag as well is one line
  in `agents.yaml`, left out here because it changes the render with no
  minimum set.
- A version reaches pods unvetted at the warm job's next run until the
  vetting slice is built: the same as before for jobs, new for standing
  homes, which until now updated themselves.
- A standing session's 2.1.356 sends a few background requests to
  `claude-haiku-4-5-20251001`, its own small model, which the meter
  counts; naming the installation's own small model to the harness
  (`ANTHROPIC_DEFAULT_HAIKU_MODEL`) is a later choice, not made here.
- Reversible: remove `agent.harness.minimumVersion` (the settings lose
  what was put there at each pod's next start), and the agent-env and
  warm-harness changes revert as one.
