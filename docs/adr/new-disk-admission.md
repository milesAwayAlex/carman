# new-disk-admission: The disk is a place: under a line no new session starts, and a copy that cannot leave is told

Status: Proposed (2026-12-10). The build the decision of task
t1210-2053-d051941b (why the node's disk fills fast, and how it stays
healthy, which the owner asked for) recommended. Adds to ADR 0124 (the disk watch), ADR 0099 (the session
lifecycle and its storage tiers) and ADR 0132 (waits for a place).

## Context

On 2026-12-10 one node's free disk space fell from 26 to 17 GiB in 70
minutes. The disk did not fill because it is small: finished lead
sessions each left a volume of 2 to 4.6 GiB (28 of them held 55.4 GiB),
and a volume leaves the node only after a successful copy to the store,
and no lead-sized copy had passed its read-back for hours. Each doomed try
held the store's one place (`sessions.tierJobs: 1`) for most of an hour,
and the director's small volumes waited behind it.

Nothing held new work back. The disk watch (ADR 0124) only tells the
owner, and at night nobody acts on it. The kubelet's eviction, at its own
threshold, would evict the egress proxy and the databases and free almost
nothing: most of the disk is volumes that outlive their pods. Inodes were
a second limit (77% used) that neither the watch nor the kubelet's
thresholds as set read.

## Decision

### 1. Under a line, no new session starts

`dispatcher.disk.admitBelow` (a size; the 25Gi line as shipped; null for
none) takes effect with `dispatcher.disk.enabled`.

- **The hold.** At each pass the watch takes the lowest of its readings:
  each node's lowest free space, and each filesystem's inodes free taken
  as bytes at their share of its size (below). Under `admitBelow`, a hold
  begins: `disk.held`, with the node, the filesystem, what it had free and
  the line. It ends at a pass that read every node whole with each above
  the line by its margin (a tenth of it, a GiB at least, as a crossing's
  recovery: 27.5 GiB for 25Gi): `disk.released`. A pass that cannot read,
  or reads part of a node, holds on: a watch gone blind near the line is
  no reason to start work. The hold is kept in the watch's mark, so a
  restarted dispatcher holds as soon as its first pass has read the mark,
  even if that pass then fails; each event's ID is the count of holds,
  so a pass that stops before its mark records nothing twice. (A mark
  lost while the log is kept would reuse an ID the log already has: the
  hold would act but not be recorded or shown. Crossings share that
  weakness since ADR 0124.) With no line set, a hold the mark keeps is released (`off`).
- **What is held.** The dispatcher's admission, beside its other rules,
  asks the session runner of every task of the sessions' pool. A
  task's start (a new session that never had a pod: its claim, made at
  its beginning, takes no room until a pod uses it) and a wake of a
  session whose volume has left the node (cold or archived, to be
  restored; forgotten, to be made anew) are refused with the reason
  `for disk: new sessions wait while a node's free disk space is under
  25.0 GiB (dispatcher.disk.admitBelow); held since 21:40 UTC, 17.2 GiB
  free at the last reading; they start, in order, once it is back above
  27.5 GiB free`. They stay pending, as a task waits for a place in its
  pool, and the dispatcher starts them in its order (priority, then
  submission) once admission admits them again. A task held back holds
  back none after it.
- **What is not held.** What runs is let finish. A wake of a session whose
  volume is on the node (it adds little), a wake to compact, a hand-over's
  successor that takes its predecessor's volume, a person's wake at his
  terminal (attach), and every pod of the owner's conversations
  (attended, in their own pool or not) start as before. So do Jobs and
  runs that are not a lifecycle session's: their homes are emptyDirs that
  go with the pod.
- **Where it is seen.** The session's record says since when its start
  waits for disk (`DiskSince`, once, with a `disk.waiting` event); when
  the hold lets it go, the first admission that admits it moves that
  time to `DiskWaited` (`disk.released` on the session), and its start
  clears both;
  `dispatcher task show` and the list say `waits for disk since 21:40
  UTC`, and such a task is not shown stalled. `dispatcher status` and
  `carman top` say the hold, since when, why and how many wait for disk;
  a held start reads `waiting for disk: ...` there. The session's first
  turn is told how long it waited for disk, apart from a place in its
  pool. The time held is not added to ADR 0132's waits for a place.
- **Told.** A hold that begins with a crossing of the watch's lines is
  told in that crossing's notice, which then says new sessions are held
  and when they start again; one that begins at a line the watch does not
  tell (an `admitBelow` that is not among `below`) is told on its own, at
  once. A release is recorded and not told.
- **Copies first.** While held, the session tiers give the store's places
  to copies, which free the node, before archives and forgets. A restore
  a wake waits for still goes first: under the hold the wakes that reach
  the store are those not held (a person's at his terminal, the owner's
  conversations) and those asked before the hold, and they are not to
  wait behind a queue of copies that may each run for most of an hour.

Several nodes: the lowest node holds every new session, since the
dispatcher does not choose the node a pod lands on.

### 2. Inodes are read and told

The watch reads each filesystem's `inodesFree` and `inodes` from the
kubelet's summary, where it counts them, and tells at the same lines taken
as shares of the filesystem's size: on a filesystem of 188 GiB, the 25Gi
line is 13.3% of its inodes free. A crossing is `node.disk.low` with its
inodes' figures (an ID apart from the bytes'), once per crossing, with the
same margin, and holds new sessions as free space does. A filesystem
whose inodes are not counted (one that makes them as it needs) is not
read for them.

### 2a. Each disk at its own lines; a pod's emptyDirs limited

A node may have more than one disk. The one this was written on has a
state disk of 189 GiB (the container images and the volumes, sessions'
among them: the kubelet's image filesystem) and the VM's root disk of
58.7 GiB (the system, /nix, and the kubelet's own filesystem, node, with
every pod's emptyDirs, logs and writable layers). The watch took the
lowest of them against one set of lines, so the root disk was told at 25Gi,
43% of it free, while nothing was wrong; and the hold, at 25Gi, would have
held sessions for a disk their volumes are not on.

- **Lines per filesystem.** `dispatcher.disk.filesystems` gives a
  filesystem lines of its own, by the kubelet's name (node, image,
  container). Each such is told apart, at its own lines, with its own
  crossings and recoveries (their IDs name it: `.../fs/node/...`); the
  others share `below`, the lowest of them told, as before, so a mark
  kept from before reads as it did. `admit: false` keeps a filesystem out
  of the hold, which then reads the rest; a node whose summary names none
  of the rest (one disk, the kubelet's) is held on what it has. Each low
  names its filesystem and the setting of its lines.
- **As shipped:** `node: {below: [10Gi, 7Gi], admit: false}`. The root
  disk's system takes about 10 of its 58.7 GiB; 10Gi free is room for
  about one more home at its limit (below), and 7Gi comes before the
  kubelet's own eviction on that filesystem (10% by its default, 5.9 GiB).
  The hold reads the state disk at 25Gi, as the volumes are there.
- **A pod's emptyDirs.** An agent's pod that is not interactive has its
  home and /work as emptyDirs on the root disk; one session's home held
  14 GiB on 2026-12-10, and an ordinary one 11 (Go's build cache 7.6 of
  it, after the suite ran a few times). `agent.emptyDirLimits` (home
  12Gi, work 8Gi; null for none) gives them a sizeLimit: past it the
  kubelet evicts that pod, and the node does not fill. Six sessions' pods
  (`sessions.maxRunning`) at these limits would not fit the root disk at
  once: the limits bound the pod at fault, and the root disk's lines tell
  what the pods hold together. Smaller limits would evict an ordinary
  session that builds. An evicted session's pod ends as a stopped one does;
  the session goes on in its next pod, with an empty home.

### 3. A copy that cannot leave is told, and does not block the rest

- **Order.** Of the steps on the store due at once, a restore a wake
  waits for goes first (ADR 0099), then those not tried yet before those
  that failed, then the one that waited longest. A session whose copy
  keeps failing (its backoff doubling from 15 minutes to six hours) takes
  the place only when nothing untried waits.
- **Told once.** Each failed copy records how many in a row (`tries`), its
  agent and task, and the volume's size where known. The third in a row
  is told to the owner, today: the session, its agent and task, the
  volume's size, that it stays on the node and is tried again after the
  others, and where the reasons are. It is told again only after a copy
  of it succeeded and three failed again. The failure's own words, which
  may name the store, stay in the log (ADR 0048).
- **The volume's size.** A session's pod measures its volume as it ends:
  a walk of `/session` as `du` counts it (each file's blocks, a file of
  more than one link once, links not followed), at most 20 seconds (the
  session is still on record as on its pod meanwhile), five seconds when
  the pod is being stopped, ended if the pod is stopped during it, and
  nothing said if it takes longer. What cannot be read below the top is
  left out: the size may be low, not high. It goes with the `hot` report, and the record keeps it
  (`VolumeBytes`, `VolumeMeasured`). Task show and the task list name the
  size of each session's volume that is on the node, so the largest are
  seen; the notice above names it.

## Consequences

- At night the platform holds new work instead of waiting for the owner.
  New tasks of lifecycle agents, and wakes of cold sessions, wait while
  the disk is short, possibly for hours if copies keep failing; the owner
  is told of the hold and of each copy that cannot leave. Running work
  is not stopped.
- The hold is only as fresh as the watch's reading (every
  `dispatcher.disk.every`, 5 minutes): a fall within one interval is
  admitted until the next pass.
- A walk of each session's volume as its pod ends. Cheap beside what the
  session did in it; bounded.
- The queue on the store can starve a copy that keeps failing while new
  copies keep coming; it is told, and the owner decides.
- Not done: holding a claim to its size, freeing volumes by hand, a
  shared work tree for the lead (all in the decision's recommendation);
  starting a copy sooner than its time while the disk is held.

## Checks

- `internal/dispatch/disk`: a hold under the line and its release above
  the margin, held again on a fall; the hold told with the crossing of its
  reading or on its own; inodes told and held at the lines as shares, and
  not read where not counted; a hold kept across a restart, a blind pass
  and a partial reading; a hold switched off; the gate held from the
  mark by a pass that then fails; the kubelet's inodes read
  (`TestDiskAdmission_*`).
- `internal/dispatch/lifecycle/runner`: what is held and what is not; the
  record's mark once and cleared at the start, the start told how long it
  waited for disk, let go by the hold and then waiting for a place told
  both apart; a start again of a session that had its pod not held; the
  volume's size from the `hot` report; a task
  waiting for disk not stalled.
- `internal/dispatch/lifecycle/supervisor`: the volume measured as `du`
  counts it, a link once, a link not followed, a walk past its time not
  known.
- `internal/dispatch/lifecycle/tiers`: a failed copy after an untried one,
  the third failure's event with its tries and size; while the disk is
  pressed, a restore first and then copies before an archive that
  waited longer; not pressed, the archive before the copy.
- `internal/dispatch/notice`: the crossing that tells a hold, a hold told
  on its own, a release not told, the inodes' words, the copy told once at
  its third failure with its size and without the failure's words; each
  within the notice's bound.
- `cmd/dispatcher`, `cmd/carman`: the hold's line in status and top with
  how many wait, a held start's words, task show and the list (the wait,
  the volume's size); the rule asked only once the runner is there; the
  settings read.
- Each filesystem at its own lines: the root disk told at its own and not
  holding, the state disk at the shared lines and holding, each recovered
  apart; a node with one disk held on it; the setting read and refused
  where wrong; the low's words naming its filesystem and setting
  (`internal/dispatch/disk`, `cmd/dispatcher`, `internal/dispatch/notice`);
  the chart's filesystems and emptyDir limits (`internal/chartcheck`).
- `internal/chartcheck`: `admitBelow` given with the watch on (25Gi as
  shipped), none with null or the watch off, a value that is not a size
  refused.
