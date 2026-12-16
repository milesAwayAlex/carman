# new-disk-line-after-hour: The hold's notice waits as the first disk line does

Status: Proposed (2026-12-15). Adds to ADR 0124 (the disk watch) and ADR
0141 (the hold on new sessions under a line).

## Context

The owner chose to have the disk watch's first line told only once free
space has stayed under it for `dispatcher.disk.after` (an hour as
shipped), and not when it came back above the line within that time; the
last line is told at once (ADR 0124, "Every line but the last waits").
The notice that led to it was ordinary churn: the filesystem that holds
the container images and the sessions' volumes fell 0.4 GiB under its
first line and was back above it 25 minutes later.

That notice was the hold's too. ADR 0141 holds new sessions under
`dispatcher.disk.admitBelow` on the volumes' disk, and tells the hold
with the crossing of the same reading, or on its own when no crossing is
told with it. The installation's hold line is its first line (both come
from the same capacity model), so with only the line's notice delayed the
same churn would still be told at once, as the hold's own notice. Neither
ADR says what the hold's notice does when the crossing it was told with
waits.

## Decision

The hold acts at once, as before: new sessions wait from the reading
under its line. Its notice waits as a first line's does:

- A hold that begins with a crossing told in the same pass (the last
  line, or a line whose wait ended) is told in that crossing's notice, as
  before.
- Otherwise its notice waits (`disk.held` records `waiting`). It is told
  with the first crossing told on its filesystem meanwhile (the last line
  crossed, or the first line once its wait ends), or on its own once it
  has held for `dispatcher.disk.after` (`disk.held.after`, which says
  since when, the free space then, and how long). One that ends sooner is
  recorded (`disk.held.after` with `withheld`, which the notices record as
  `notice.withheld`) and not told.
- With `dispatcher.disk.after` at `0s` both are told at once, as before.

Smaller choices in ADR 0124's addition, each reversible by a change to
the watch alone: a waiting line ends when a reading is at or above the
line itself (not the line and its margin, which governs only when a line
told may be told again), so free space that hovers at the line is not
told until the last line; a time the watch could not read, or a restart,
does not end the wait (a disk under the line before and after it is
taken to have stayed under it); and a crossing withheld is recorded as a
`node.disk.low` with `withheld` beside the notices' own `notice.withheld`,
so that the log keeps the lowest reading of each crossing whether or not
it was told.

## Consequences

- The owner is not told of a hold that ends within the hour; sessions
  that waited for disk meanwhile are seen in `dispatcher status`, `carman
  top` and their task's reason, as before, and their first turn is told
  how long they waited.
- A hold that lasts is told an hour after it began, not when it began.
  New work waits unannounced for that hour; what runs is let finish, and
  a disk that keeps filling passes the last line, which is told at once,
  with the hold.
- A hold whose line is under a line already told (lines 25Gi and 15Gi,
  the hold at 20Gi) still waits: the owner knows the disk is low, but not
  that new work is held. Reversible, if that proves wrong, by telling such
  a hold at once.
- One more event type (`disk.held.after`) among those the notices read.

## Checks

- `internal/dispatch/disk` (`after_test.go`): a hold at the first line
  acts at once and is told with the crossing an hour on; a hold released
  within the hour is recorded withheld, as its crossing is; a hold at a
  line that is not the watch's is told on its own after the hour; a hold
  waiting when the disk falls under the last line is told with that
  crossing.
- `internal/dispatch/notice` (`disk_test.go`): a hold whose notice waits
  is not told at its start; `disk.held.after` is told with its words, not
  when a crossing told it, and recorded withheld when it ended sooner.
