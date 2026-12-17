# new-copy-notices: An empty volume needs no copy, and a failure a retry fixes is told only if the retry fails

Status: Proposed (2026-12-17). Amends ADR 0099 (the cold tier: a volume
with nothing to keep) and ADR 0143 (a session's first failure, and its
success after a told failure).

## Context

Two notices of copies to the store reached the owner in one night that
he could do nothing with.

**An empty volume.** A session that never started (held for disk until
its task failed) left an empty volume. Its copy ran `restic backup` of
an empty directory, which restic refuses ("Fatal: unable to save
snapshot: snapshot is empty"), so every try failed the same way, at the
backoff's waits. ADR 0143 told it once, and again after six hours as
"still fails": a notice of high importance about a volume that held
nothing.

**A failure the next try fixed.** Another session's copy failed once in
three seconds: restic's first request to the store, a Stat of the
repository's config, was answered "Access Denied", and session-tier
said "the repository can be neither read nor made". Its next try, 47
minutes later, succeeded. ADR 0143 told the first failure when its
ten-minute window ended. A copy is tried again by itself; the scheduled
Jobs' failures are already damped (told only when the run before failed
too, DESIGN.md), and ADR 0152 rides out an outage of the way to the owner
for an hour before it tells.

What "Access Denied" says. restic's S3 client says "Access Denied." for
any 403 to a request whose answer has no body, as a Stat (HEAD) is: the
words name no reason, and the store's own (a refused credential, a
signature or clock it rejects, a policy, a front that refuses) is not in
the answer. The records showed a moment's refusal: copies of other
sessions succeeded seconds before it and shortly after, the installation
was idle, and the copies of the hours before had succeeded, so neither
load nor a lasting clock skew.

## Decision

### 1. A volume with nothing to keep is not copied

- **Nothing to keep.** A volume whose root holds nothing, or only
  directories (not links) named in `sessions.coldExclude`, whatever they
  hold, and an empty `lost+found` (a filesystem just made has one): a
  cold copy would keep nothing of it but empty directories that its
  restore removes (ADR 0139). What cannot be read counts as something.
- **Recorded empty.** `session-tier copy` makes no snapshot and reads
  nothing back; it says `{"copy":...,"snapshot":"","empty":true,...}`,
  and why in its log. The dispatcher records the session cold
  (`lifecycle.session.cold` with `empty`), its copy on the record empty
  (`Copy.Empty`, no snapshot), and deletes the volume as after a copy
  that read back.
- **Without restic, where nothing is to be forgotten.** The copy's Job
  is given `SESSION_FIRST_COPY=1` when the session's record names no copy
  in the store (no cold copy, or an empty one) and no session whose
  volume it holds (`SESSION_FROM`): an empty volume is then recorded
  with no restic command at all. Otherwise the empty copy forgets the
  cold copies it replaces, as a copy that read back does (a store with no
  repository yet has none to forget).
- **Woken.** A wake of a session whose cold copy is empty gives it a new,
  empty volume at once (`lifecycle.session.restored` with `empty`): no
  Job, no turn on the store, no `cold-copy-left-out.txt`.
- **Not archived.** An empty cold copy has nothing in the store to
  reduce or forget: the session stays cold, its record the only trace.

### 2. A first failure of a kind a retry can fix waits for that retry

- **Which.** A session's first failure of a step the tiers try again by
  themselves (copy, archive, forget; a restore is tried again only at the
  next wake, and is told as before) whose session-tier line, with what
  restic said, speaks of the store as passing: refused ("Access Denied",
  forbidden, too many requests, slow down), unreachable (a connection
  refused or reset, a name not resolved, no route), failing (service
  unavailable, bad gateway, internal server error), slow (a timeout, a
  command ended at nine tenths of the Job's time) or locked (a lock not
  got in time). A Job the cluster ended is told by the cluster's words, as
  before.
- **Held.** It is recorded as `notice.withheld` with why ("told only if
  the session's next try fails too") and kept in `notices.storage` as
  held.
- **The next try decides.** If it fails, of any kind, the session is
  told as ADR 0143 tells a first failure (its window or batch), from its
  first failure's time, its tries counting both. If it succeeds, the held
  failure is forgotten and never told.
- **Not for ever.** A held failure with no next try for twelve hours (the
  session woken, the copies paused) is forgotten, as a told one is.
- **Once.** The held failure's own Job's end taken in again (a
  maintenance window's settling read again after a restart) is not its
  next try.

### 3. A success after a told failure is said in the next notice

A session told failing whose step then succeeds is kept in the mark
`notices.storage-recovered`, and the next notice the dispatcher hands on,
whatever it is about, ends with a line: "Since told failing, these
succeeded: the copy to the store of session 5e5e5e5e at 03:18 UTC (told
failing at 03:03 UTC)." (three named at most, the others counted), within
the channel's 900 characters (the notice's body is cut, not this line or
ADR 0152's line of notices that did not reach him), its `notice.sent`
naming them (`carries_recovered`). It is not a notice of its own. Only a
failure whose notice went (notices on) is said so; twenty kept at most,
and a notice handed on forgets only those it named.

## What is reversible, and was decided here

No document said these; each is a change to one function or constant:

- "Nothing to keep" is judged at the volume's root only: a volume holding
  `work/` and nothing else is copied (restic keeps its one directory).
  Widening it to "no file or link outside the left-out directories" would
  lose empty directories a session made; not needed for the case seen.
- An empty cold copy is not archived. It could instead go to an archive
  of `record.json` alone; the dispatcher's record holds the same.
- The words a retry may fix are a list (`internal/dispatch/notice`,
  `passing`). Taking a lasting failure for a passing one costs one try's
  delay of its notice (15 minutes and a window), since its next try fails
  too; missing a passing one costs a notice, as before.
- The recovered line is forgotten once a notice carrying it is handed on:
  if that notice then fails to go out, the line is lost with it (ADR 0152
  names the failed notice, not the line). Carrying it again until a
  notice's task is done, as ADR 0152 does, is a later addition.

## Consequences

- The night's two notices would not have gone: the empty volume would
  have gone at its first copy, and the refused copy's failure would have
  been recorded withheld, its success at 03:18 settling it.
- A failure of a kind a retry can fix is told about 25 minutes later than
  before when the retry fails too (the backoff's 15 minutes, the Job, and
  ADR 0143's window), and not at all when it does not.
- A session whose copy was abandoned for a wake after it kept a snapshot,
  and whose volume is later empty, keeps that snapshot in the store: the
  dispatcher does not know of it, so the empty copy, told it is the
  first, forgets nothing. Any later copy of a volume with something to
  keep forgets it.
- One more mark (`notices.storage-recovered`) and one more field on a
  notice's record (`carries_recovered`).
- The dispatcher is to be deployed with or before the agent image that
  carries the new `session-tier`: an older dispatcher reads an empty
  copy's line, which names no snapshot, as no result, and tries it again
  at the backoff, as the empty volume failed before.
- A volume is now deleted on what the copy's Job sees at its mount, where
  before an empty-looking one failed and stayed. A copy of a volume with
  something in it already trusts that mount (it is copied, read back
  against the mount and deleted), so this adds no new trust; the size the
  session's last pod measured (`VolumeBytes`) is not set against it, as
  left-out directories may be most of a volume.
- A failure held by a maintenance window is taken in after the window's
  grace, after its next try's success may have been: it is then held for
  a try that has already succeeded, and the session's next failure within
  twelve hours is told as its second. Bounded; not worth a look back
  through the log at each settling.

## Checks

- `scripts/check-session-tier.sh`: an empty volume, and one holding at
  its root only left-out directories and an empty `lost+found`, recorded empty with no snapshot and,
  with `SESSION_FIRST_COPY=1`, no restic run (a restic that fails, first
  on the path, is never called); a file or another directory beside them
  (a link named as one, a `lost+found` that holds a file) copied as
  before; an emptied volume's copy forgetting the copies before
  it; no repository yet, nothing to forget.
- `internal/dispatch/lifecycle/tiers` (`TestR6_AnEmptyVolumeNeedsNoCopy`,
  `TestR6_AnEmptyCopyIsToldOfCopiesBefore`): recorded cold and
  empty, the volume deleted, never archived, woken on a new volume with
  no Job; the first copy's Job told so, not one with a copy before.
- `internal/dispatch/notice` (`TestR10StorageARetryFixesItUntold`,
  `TestR10StorageTheNextTryFailsToo`, `TestR10StorageSuccessToldInTheNext`,
  `TestR10StorageRetryableKinds`, `TestR10StorageCarriedLinesBothFit`,
  `TestR10StorageHeldReplayedAndGroupTold`,
  `TestR10StorageNoSuccessLineForAWithheldNotice`): the night's refusal never told once its
  next try succeeded; told as from its first failure when the next try
  fails, of the same or another kind; a lasting failure told at its first
  as before; a success after a told failure a line in the next notice,
  once, beside ADR 0152's line, both whole; a held failure taken in again
  not its own next try; a held session of a kind told before told in the
  hour's batch; no such line for a failure whose notice was withheld.
