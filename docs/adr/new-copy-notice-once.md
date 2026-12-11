# new-copy-notice-once: A session's storage step that keeps failing is told once, and sessions failing the same way in one notice

Status: Proposed (2026-12-11). Amends ADR 0141 (section 3, "Told
once") and the dispatcher's notices of failed Jobs (ADR 0042, 0096).

## Context

Between 2026-12-10 23:40 and 12-11 02:40 UTC the owner was sent 20
notices "copy-SESSION-EPOCH failed", from the cold copies of six
sessions (26767e5c x4, 81e02a52 x4, f4f872d2 x4, 4a1cec0a x3, d9b5636b
x3, 7f2cd5db x2). Each was the dispatcher's notice of a failed Job
(`job.ended`): the session tiers run each try of a copy as a Job of its
own (`copy-SESSION-EPOCH`, started neither by a CronJob nor by a task, so
"by hand" to the notices), and each Job that failed was told at once, as
any Job of no schedule is. The damping of scheduled Jobs (DESIGN.md) did
not apply, and ADR 0141's notice of the third failed copy in a row came
on top.

All six failed the same way: the copy's read-back of a snapshot an
earlier try had kept, taken before `sessions.coldExclude` (ADR 0139),
was refused, its room counted with pnpm's hard links once per name
(15.6 to 22.1 GiB against a scratch of 10 GiB). Each notice said only
"BackoffLimitExceeded, exit code 1, Error": the reason was in the
dispatcher's log, not in the notice. The owner said his Slack was
useless that night.

## Decision

A failed Job of the session tiers is told once per session and kind of
failure.

- **Which Jobs.** A volume Job (label `lifecycle=volume-job`) with a
  session label: the job watcher records the session in `job.ended`
  (`step_of`), and the step is the Job's name before the session (copy,
  restore, archive, forget; an archive's `-fetch` and `-reduce` Jobs are
  its step's). Every other Job is told as before.
- **Why, told.** The notice carries the reason in session-tier's own
  words: the line its `fail` writes to the termination log
  (`session-tier: WHY; restic said: ...`), cut before "; restic said:"
  and to 300 characters, with a store's address (`s3:...`,
  `rest:http...`) replaced and identifiers (snapshot ids, session ids) cut
  to their first eight characters. What restic said (which can name the
  store, its project, its account and hosts) stays in the log, as ADR
  0048 asks. A Job the cluster ended (killed, evicted, at its deadline,
  never started) or one that did not end through `fail` (exit code other
  than 1 or 2) is told by the cluster's words, as before, which are then
  its kind.
- **Kind of failure.** The step, and the reason with its numbers and
  identifiers (hex of six characters or more with a letter, uuids) taken
  out, before it is cut: two sessions whose copies "take 15.7 GiB" and
  "take 22.1 GiB" fail the same way.
- **One notice for many.** The first failure of a kind is held ten
  minutes (`StorageWindow`); every session whose step fails the same way
  meanwhile is named in the same notice ("The copy to the store of 3
  sessions failed the same way"). A session that first fails a way the
  owner was already told of waits for a batch of an hour
  (`StorageBatch`), told with the others of that hour as failing "as told
  at T for others". The list of sessions is cut ("and 12 more") to keep
  the text within 900 characters.
- **Once.** A session's further failures the same way are recorded as
  `notice.withheld` with why (`told_once`), which `dispatcher notices`
  shows, and not sent; so is ADR 0141's notice of the third failed copy
  in a row for a session whose copy's Jobs were told (it is still told
  for a copy whose Jobs' ends were not, one overdue).
- **Again, once, when the owner needs to act.** A told session whose
  step fails again six hours or more after its first failure (the
  copy's backoff reaches six hours after about seven and three quarter
  hours of tries; the volume is on the node, since the copy Job mounts
  it) is told once more, of high importance, naming every session of
  that kind that has itself failed for six hours, still fails (a failure
  within the last six hours and a quarter) and was not told twice yet,
  each with since when and its tries. A session of the kind that has
  failed for less is told again at its own six hours.
  Nothing more is told of those failures after that: the disk watch
  tells the node's disk when it runs short (ADR 0124, 0141).
- **Forgotten.** A session's step that succeeds (its last Job's end
  succeeded) is forgotten: its next failure is told afresh. So is a
  session told of whose step has not failed for twelve hours (woken, its
  copy abandoned; or the copies paused, as on 12-11 with the store unset).
- **Kept.** The groups, their sessions and what was told are kept in
  the dispatcher's mark `notices.storage`, with the place in the log of
  the latest event taken in, so that a pass read again after a restart
  counts nothing twice; the notice's ID is made of the event that began
  its batch (and `/again` for the second), so it is sent once.

A Job of a step that the dispatcher ended on purpose is withheld as
before (its `job.ending`, DESIGN.md), and is not a failure of its kind. A step
failure held by a maintenance window is held as before (ADR 0135); one
not back after the window's grace is taken in then as above, told once
with the others of its kind, its records' IDs the window's. ADR 0141's
`cold.failed` is decided once: read again after a restart, past the place
the state has reached, it is not given again.

## Consequences

- The night of 12-10 would have given the owner two notices with the
  reason (23:59, naming 7f2cd5db; about 00:59, naming the five others as
  failing as told) and, had nothing changed, one at about 05:50 naming
  the six as still failing, instead of twenty without it.
- A new failure's notice comes up to ten minutes later than before, and
  a session failing a known way up to an hour later. Storage steps are
  retried, not urgent: told "today".
- A session that first fails after the others' second notice is told in
  its batch, and once more at its own six hours.
- A notice says less of why than the log: what restic said is read with
  `dispatch log --type job.ended`, which the notice names.
- A change of the words session-tier prints is a new kind: told once
  more.
