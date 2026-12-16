# new-finished-pods-ttl: Every Job the platform makes is kept no longer than the installation keeps a finished run

Status: Proposed (2026-12-16). Built by task t1216-2111-292d9a5a, which
the director made from the host's survey of a disk hold. Supersedes the
retention of the warm image's runs in ADR 0041 ("30 runs, for 14 days");
adds to ADR 0042 (Jobs from CronJob templates), ADR 0124 (what fills a
node) and ADR 0141 (the hold on new sessions).

## Context

In one installation the image filesystem stayed under the line under
which no new session starts (ADR 0141, 28Gi) for hours, and the kubelet's
image collection could not help: 99 finished pods (95 completed, 4
failed), some five days old, kept 15 old agent images in use, about 10 to
20 GiB. The installation sets `agent.keepFinishedSeconds` to 12 hours.

A finished pod's containers stay on the node, exited, until the pod is
removed, and the kubelet counts the image of every container it knows,
exited or not, as in use: a finished pod keeps its image on the node for
as long as its Job is kept. A Job's `ttlSecondsAfterFinished` is when the
cluster removes it and its pods.

What was found, from the installation's Jobs and the chart:

- **No TTL failed to take.** Every one of those pods was a Job's, and every
  Job had a TTL the cluster honours (tried in the sandbox: a Job with a
  20-second TTL was removed with its pod within a minute of its end). None
  was an orphan, and none a lifecycle session's.
- **Two templates set a TTL of their own, longer than the installation's.**
  The warm image's (`agent-warm`, 14 days, from ADR 0041's "30 runs, for
  14 days") and the tool cache's (`tool-cache`, a day, "a day of hourly
  runs"). Every Job made from them carried it: their scheduled runs, which
  the dispatcher makes (ADR 0059), and `scripts/deploy.sh`'s `warm run` and
  `tools run`, which every deploy makes. Neither kind has an owner, so the
  CronJob's history limit (30, 24) prunes neither; only the TTL does. Each
  warm run's pod runs on the deploy's `agent.image`, so 14 days of deploys'
  agent images stayed in use: one day of thirteen deploys left thirteen
  such pods.
- **Every other template** (agents', the dreamer's, the backup's, the
  session tiers', the usage reading's, the notices') says
  `agent.keepFinishedSeconds`; a watch's says an hour.
- **The dispatcher copies the template's spec as it is** (ADR 0042),
  sessions' Jobs and volume jobs too. Any CronJob of the namespace its
  selector takes may be a class: one an installation adds with no TTL
  would give Jobs that nothing ever removes, since they have no owner.
- **The deploy script's own Jobs** are made from the templates (`agent
  run`, `dreamer run`, `warm run`, `tools run`) or removed by it, or say a
  TTL of 0 (`conversations`, a resumed conversation's).

## Decision

1. **Every Job template the chart renders keeps a finished run
   `agent.keepFinishedSeconds`**, the warm image's and the tool cache's
   among them. A watch's keeps it an hour, or less where the
   installation's value is less: a watch runs every few minutes and what
   it saw is in the dispatcher's log. No template may set a longer one.
   `scripts/deploy.sh CONTEXT warm log` and `tools log` show the runs of
   that time, not of 14 days or a day; the dispatcher's log keeps every
   run's end (`job.ended`, 180 days) as before, and a managed cluster's
   logging the lines.
2. **The dispatcher holds every Job it makes to it.** The chart gives it
   the value (`DISPATCHER_KEEP_FINISHED`); a Job made from a template with
   no TTL, or a longer one, is given the installation's, after any
   amendment (a session's); a shorter one, and 0, stay. The same for the
   session runner's volume jobs. Unset or 0, the template's stands, as
   before.
3. **The dispatcher does not delete finished pods or Jobs whose TTL did
   not take.** Nothing showed such a pod: with (1) and (2), every Job the
   platform makes carries the installation's TTL and the cluster removes
   it. What is left is a Job made before the value was lowered, which
   keeps the TTL it was made with (the cluster reads it from each Job),
   and so goes within the old value; and a cluster whose TTL controller is
   off. To delete either the dispatcher would need to delete Jobs or pods
   beyond the lifecycle's own (its admission policy holds its deletes to
   those labelled `lifecycle=session` or `volume-job`), or to patch Jobs:
   new access, which is the owner's to give, for a case seen once and
   bounded. The Jobs made before this change with a longer TTL are removed
   once, by hand, on the owner's side.

Reversible: the value and each template's line; a longer retention for a
kind of run is a template's TTL again, and this decision's test says why
it fails.

## Consequences

- At the installation's 12 hours a finished pod keeps its image half a
  day: about three agent images beyond the current one at five deploys a
  day, about 5 GiB (an estimate, `docs/capacity.md`), not 14 days of them.
- Fewer of the warm job's lines are kept in the cluster: 12 hours of
  them, where ADR 0041 had wanted 14 days to choose the job's frequency.
- An installation's own CronJob used as a class has its Jobs removed after
  `agent.keepFinishedSeconds`, though its template says nothing.

## What would make us look again

- A finished pod, of a Job of the platform's, seen past its time: then a
  sweep by the dispatcher of its own finished Jobs past the value, with
  the delete right that needs, given by the owner.
- A kind of run whose log is wanted longer than the installation keeps
  runs: a place for its lines that is not a pod on the node.

## Checks

- `internal/chartcheck`
  (`TestR6_EveryJobIsKeptNoLongerThanTheInstallationKeepsFinishedRuns`):
  every CronJob template rendered with every kind of Job (agents, the
  dreamer, the backup, the session tiers, the warm image, the tool cache,
  a watch, the usage reading, the notices) keeps a finished run exactly
  `agent.keepFinishedSeconds`, a watch's an hour or less; as shipped, at
  12 hours and at 10 minutes; and the dispatcher is told the value.
- `internal/dispatch/kube`
  (`TestR6_AJobTheDispatcherMakesIsKeptNoLongerThanTheInstallationSays`):
  a Job from a template with no TTL or a longer one is given the
  installation's, a shorter one and 0 kept, none given with no value, and
  what an amendment set held to it.
- `internal/dispatch/lifecycle/runner` (`TestR6_Volumes`): a volume job
  is held to it.
