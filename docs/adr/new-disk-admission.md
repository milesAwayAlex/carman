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

`dispatcher.disk.admitBelow` (a size; 28Gi as shipped; null for none)
takes effect with `dispatcher.disk.enabled`, with
`dispatcher.disk.admitOn` (the filesystem it reads, by the kubelet's name:
image as shipped) and `dispatcher.disk.admitInodesBelow` (a share of
inodes free, in percent: 20 as shipped).

- **What it reads.** The hold reads the filesystem `admitOn` names, the
  disk where sessions' volumes are, and no other: not the lowest of a
  node's filesystems, and not another in its place when the kubelet's
  summary stops naming it. A node whose summary does not name it, or
  names it without its figures, is not read for the hold: no hold begins
  on it and none ends. Such a summary is a failure to read, told after
  fifteen minutes as one (`node.disk.unread`: "a kubelet's stats summary
  does not name the image filesystem, which the hold on new sessions
  reads"). The other filesystems' figures, or their want, neither start
  a hold nor keep one: the kubelet's own filesystem without its figures
  does not stop a release that read the state disk whole.
- **The lines.** As `docs/capacity.md` gives them while lead sessions each
  have a volume of their own (3.6 GiB and 375,000 inodes each, five
  running at the most): 28Gi, the kubelet's eviction (9.4 GiB) and what
  the sessions running may still write (5 x 3.6 = 18 GiB); and 20% of
  the state disk's 12.58 M inodes free (2.5 M), above the 1.9 M the five
  may still make. Inodes have a line of their own because a lead volume
  uses them 1.6 times as fast as bytes: 28Gi taken as a share of
  188.7 GiB is 14.8%, past the point where the sessions running can use up
  the rest. With a work tree the lead's sessions share, both would be
  lower (15Gi, 13%). Without `admitInodesBelow`, the inodes hold at
  `admitBelow` taken as a share of the filesystem's size.
- **The hold.** At each pass the watch reads that filesystem of each node:
  its free space against `admitBelow`, its inodes free against their line.
  Under either, a hold begins: `disk.held`, with the node, the filesystem,
  what it had free and the line. It ends at a pass that read that
  filesystem of every node whole with each above both lines by their
  margins (a tenth of each, a GiB at least, as a crossing's recovery:
  30.8 GiB for 28Gi, 22% for 20%): `disk.released`. A pass that cannot
  read it, or reads part of it, holds on: a watch gone blind near the line
  is no reason to start work. The hold is kept in the watch's mark, so a
  restarted dispatcher holds as soon as its first pass has read the mark,
  even if that pass then fails; and before that pass, new starts wait
  (`for disk: the disk watch has not yet read the nodes since the
  dispatcher started`), for the seconds the pass takes, unrecorded. With
  the watch's settings refused (logged), there is no hold at all, rather
  than one no watch keeps. Each event's ID is the count of holds,
  so a pass that stops before its mark records nothing twice. (A mark
  lost while the log is kept would reuse an ID the log already has: the
  hold would act but not be recorded or shown. Crossings share that
  weakness since ADR 0124.) With no line set, a hold the mark keeps is released (`off`).
- **A hold whose reading stops.** A hold does not end on a reading it does
  not have, so a watch that cannot read keeps new sessions waiting for as
  long as it cannot. That is told, once per hold, as a hold the owner can
  act on: `node.disk.unread` then carries the hold, and its notice is of
  high importance, titled "New sessions stay held: the node disk watch
  cannot read the disk where sessions' volumes are (image)", and says
  since when new sessions are held and why, that they stay held until it
  reads above the margin again, and that setting `admitBelow` to null and
  deploying lets them start before then. It is told when the watch first
  tells it cannot read, if a hold is in force; or, if the watch had
  already told that for another filesystem, once the hold's own reading
  has stopped for fifteen minutes. A held start's reason then adds that
  the watch has not read the disk on every node since then and that the
  hold stays until it does.
- **What is held.** The dispatcher's admission, beside its other rules,
  asks the session runner of every task of the sessions' pool. A
  task's start (a new session that never had a pod: its claim, made at
  its beginning, takes no room until a pod uses it) and a wake of a
  session whose volume has left the node (cold or archived, to be
  restored; forgotten, to be made anew) are refused with the reason
  `for disk: new sessions wait while the free space of the disk where
  sessions' volumes are (image) is under 28.0 GiB
  (dispatcher.disk.admitBelow); held since 21:40 UTC, 17.2 GiB free at
  the last reading; they start, in order, once it is back above 30.8 GiB
  free`. They stay pending, as a task waits for a place in its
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
  tell (an `admitBelow` that is not among `below`, as 28Gi is not among
  25Gi and 15Gi, or the inodes' own line) is told on its own, at once. A
  release is recorded and not told. The notices name the filesystem the
  hold reads as the disk where sessions' volumes are, and each, with its
  pointer to the readings, fits within the 900 characters the owner's
  channel takes with a context name as long as a cluster's often is (a
  low that tells a hold leaves out the pods that hold most, which its
  readings name).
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
same margin. The hold reads them at their own line (`admitInodesBelow`,
above). A filesystem whose inodes are not counted (one that makes them as
it needs) is not read for them.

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
  kept from before reads as it did. Which filesystem the hold reads is
  not theirs to say: `admitOn` names it (section 1); the `admit: false`
  of an earlier draft, which left the hold reading whatever else the node
  named, is refused. Each low names its filesystem and the setting of its
  lines.
- **As shipped:** `node: {below: [10Gi, 7Gi]}`. The root
  disk's system takes about 10 of its 58.7 GiB; 10Gi free is room for
  about one more home at its limit (below), and 7Gi comes before the
  kubelet's own eviction on that filesystem (10% by its default, 5.9 GiB).
  The hold reads the state disk (`admitOn: image`) at 28Gi, as the
  volumes are there. Where a node has one disk the kubelet gives image
  that disk's figures; an installation whose kubelet names no image sets
  `admitOn: node`.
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
- **Not standing agents.** The limits are not on standing agents' pods
  (`interactive: true`: the desk's, the platform's) or their homes, which
  are volumes of their own (`home-agent-NAME-0`, a claim on the state
  disk) holding the owner's work trees: no sizeLimit touches them, and
  this decision never evicts them. Nor a pod's mount of such a home
  (`workFrom`). They are on every other agent's pod, the pods of the
  owner's attended conversations with a lifecycle agent (such as the
  director's) among them: there an eviction ends the turn at his
  terminal, and the conversation goes on in its next pod with an empty
  home; its work is on its session's volume, which the limit does not
  count.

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
- A watch that cannot read the hold's disk keeps a hold in force until it
  can: told to the owner with what to do, never silent; and one that
  could not read it before a hold began starts none meanwhile (told as
  unread).
- A walk of each session's volume as its pod ends. Cheap beside what the
  session did in it; bounded.
- The queue on the store can starve a copy that keeps failing while new
  copies keep coming; it is told, and the owner decides.
- Not done: holding a claim to its size, freeing volumes by hand, a
  shared work tree for the lead (all in the decision's recommendation);
  starting a copy sooner than its time while the disk is held.

## Checks

- `internal/dispatch/disk`: the hold reading only the filesystem
  `admitOn` names, neither released nor begun on another's figures when
  the summary stops naming it, which is told as unread; a hold whose
  reading stops told once with the hold, its words saying so, and
  released though the root disk's figures are missing; the inodes held at
  their own share; a restarted dispatcher holding until the first pass
  (`TestDiskAdmission_TheHoldReadsTheFilesystemItNamesAndNoOther`,
  `_AHoldWhoseReadingStopsIsToldAndStays`, `_InodesHoldAtTheirOwnShare`,
  `_ARestartedDispatcherHoldsUntilItHasRead`); a hold under the line and
  its release above the margin, held again on a fall; the hold told with the crossing of its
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
  within the notice's bound; the longest disk notices (a low that holds,
  an unread with a hold, a hold of inodes) within 900 characters with a
  63-character context name, their pointer whole
  (`TestDiskAdmission_TheDiskNoticesFitWithARealContext`).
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
- `internal/chartcheck`: `admitBelow` given with the watch on (28Gi as
  shipped, on image, inodes at 20), none with null or the watch off, a
  value that is not a size, a filesystem that is not the kubelet's, a
  share that is not one and `admit: false` refused; a standing agent's
  pod not limited, its home a volume.
- `internal/dispatch/lifecycle/runner`: a start before the first reading
  waits and is not recorded as held
  (`TestDiskAdmission_AStartBeforeTheFirstReadingWaits`).
