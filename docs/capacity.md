# Capacity of one node: how far the session model goes

Measured and written on 2026-12-10 (task t1210-2210-c0a6862a), for the
installation's one node: 8 vCPU, 19.5 GiB of memory, a state disk of 188.7
GiB (images, homes and every local-path volume) and a root disk of 58.7 GiB
(the kubelet's own: pods' homes and scratch), with the sessions' restic
store on the owner's machine. Times are UTC, sizes GiB (2^30 bytes) unless
said. Every number here is a measurement or arithmetic on measurements;
what is neither is marked "estimate" or listed under "What was not
measured". Appendix A has the commands, so that it can be measured again.

The session lifecycle (ADR 0099) gives each session a local-path volume on
the node's disk, keeps it for 65 minutes after the session's last request,
then copies it to the store, reads the copy back, and deletes the volume. It
was built without an estimate, and on 2026-12-10 the disk filled. This
document is the estimate.

## The answer

1. **A volume per session scales on this node for every agent whose
   sessions leave megabytes, and does not for the lead as it works today.**
   The director's children, the assistant, the dreamer and the answerer
   left a median of 3 MiB each (0.22 GiB at most). The 41 such volumes on
   the node at 21:00 on 12-10 held 1.9 GiB together, and a copy of one
   takes 2 seconds of restic and one 30-second tick of the reconciler. For them the disk is
   not a limit at any rate the node's CPU and memory could run.

2. **The lead's volume is a checkout and an install: 3.6 GiB and 375,000
   inodes each.** With every copy succeeding, the node holds about 7 such
   sessions an hour sustained: 6.8 before it is out of bytes, 6.9 before
   it is out of inodes. The busiest four hours seen had 6.0 an hour and
   the busiest hour 10. So the model, repaired, carries the busiest hours
   of its first day with a tenth to spare and no room to grow, and a
   larger disk moves that bound only in proportion: 300 GiB would give 19
   an hour by bytes and 14 by inodes.

3. **What filled the disk was not the disk's size.** The copy's read-back
   (`restic dump`) moved 0.65 MiB/s against the store when measured again
   today: a full lead volume would need about 7 hours against a deadline
   of one, so the rate at which lead volumes could leave the node was
   zero, and 64 GiB of room lasts 14 hours at the day's rate of lead
   sessions. The same volume was backed up in 53 seconds and restored in
   94: the store carries 81 MiB/s up and 96 down. Read back by restore, a
   lead copy takes about 4 minutes, and one copy at a time carries 15 an
   hour.

4. **What would make it not scale, in the order it would happen:** the
   store not answering (the owner's machine asleep or away, copies paused
   as on 12-10: the disk then lasts 10 hours at the mean rate and 3 at
   the busy one, after which the admission line stops all new sessions);
   lead volumes growing, since nothing enforces the 5Gi claim (three
   checkouts in one session were seen); a rate four times the first day's
   mean; and sessions that wait on a volume for up to 24 hours
   (`coldAfter`), each holding 3.6 GiB.

5. **The alternative: a shared work tree for the lead, as the director's
   children have.** One mirror of the repository and one package store on
   a shared volume (5.6 GiB, once), a work tree per session (0.88 GiB and
   186,000 inodes while it lives), and a session volume that holds only
   transcripts and work not pushed (megabytes). Measured by
   t1210-2158-80bd22c2: a session then starts in 65 to 85 seconds instead
   of 215, for 75 to 100 CPU-seconds instead of 150. The node then holds
   26 lead sessions an hour by bytes and 14 by inodes (43 if a work tree's
   node_modules goes when its pod does); a copy is seconds; and with the
   store away the node holds weeks of sessions, not hours. The bound
   moves to CPU and memory, where it is for every other agent: about 6
   lead sessions an hour at their mean time in a pod, with five at once.

**The decision.** Keep a volume per session as the model. Move the lead
onto a shared work tree (in work: t1210-2158-80bd22c2), and until then run
it on per-session volumes with the read-back by restore and the admission
line, which carry today's load. Do not grow the disk for this. Set the
limits in section 3 from the numbers there: most stand, the copy
deadline and the state disk's lines change, and four things the platform
does not limit today should be limited: inodes and the root disk (both in
the admission slice in flight), a volume's size, and heavy commands at
once.

## 1. What was measured

### The node

| What | Value | How |
|---|---|---|
| CPU | 8 vCPU (6 until the morning of 12-10) | `nproc` in the probe's pod |
| Memory | 19.5 GiB | `/proc/meminfo` |
| State disk | 188.7 GiB ext4, 12.58 M inodes (one per 16 KiB) | `df`, `df -i` |
| Root disk | 58.7 GiB, 21 used at rest | `df` |
| Eviction | 5% free of either disk: 9.4 GiB and 2.9 GiB; then 10% wanted back | the kubelet's configuration |
| Image collection | from 80% used of the image filesystem (the kubelet's default is 85%) down to 70% (default 80%), images unused for 2 minutes; read 12-15 | the kubelet's configuration |
| State disk in use, 12-10 22:57 | 149 GiB, 33 free; 8.24 M inodes, 4.34 M free | `df` from a session's pod |

The state disk at 21:00 on 12-10, 162 GiB used (the host's `du`): session
volumes 59.0, containerd 41.0, the desk's home 30.3, the registry 13.8, the
platform's home 9.7, the services' database 2.9, the rest about 1. Without
session volumes that is **about 100 GiB that does not go with sessions**,
and 4.2 M inodes (8.27 M in use at 23:18, less the 4.07 M in the 92
session volumes then on the node). With finished pods kept 12 hours and
not three days the images should fall by 10 to 15 GiB; that was not
measured, so the model uses 100.

### What finished pods cost the image filesystem

A finished pod's containers stay on the node, exited, until the pod is
removed, and the kubelet's image collection counts the image of every
container it knows, exited or not, as in use. So each finished pod keeps
its image for as long as its Job is kept (`ttlSecondsAfterFinished`; the
pod's emptyDirs and logs stay on the root disk as long, ADR 0124). What
that costs is the distinct images the kept pods name, not their number:
the agent image is about 1.6 GiB, a deploy makes a new one, and pods of
the same deploy share it (layers shared between images are counted
once). On 2026-12-16, 99 finished pods kept 15 old agent images in use,
about 10 to 20 GiB, which image collection could not free: the warm
image's runs (every deploy's and two a day) and the tool cache's were
kept 14 days and a day by their templates, whatever
`agent.keepFinishedSeconds` said. Since ADR new-finished-pods-ttl every
Job the platform makes is kept at most that value: at 12 hours and five
deploys a day, about three agent images beyond the current one, about 5
GiB (an estimate). The images such pods keep are counted in the
"containerd" figure above.

### Sessions: how many, how long

From the dispatcher's log, 2026-12-07 23:00 to 12-10 22:53. The lead and the
director's children began on 12-09 at 21:00, so for them the log holds 26
hours, not three days: the rates below are of one busy day.

| | lead | director | assistant, dreamer, answerer |
|---|---|---|---|
| Sessions started | 47 | 111 | 15 (five a day) |
| An hour, over the 26 hours | 1.8 | 4.3 | 0.2 |
| An hour, on 12-10 alone | 1.3 | 3.9 | |
| An hour, the busiest four hours (12-09 22:00 to 12-10 02:00) | 6.0 | 9.5 | |
| The busiest hour | 10 | 11 | 3 |
| Start to end, median / mean / 90th / longest, minutes | 21 / 86 / 223 / 1092 | 21 / 25 / 48 / 89 | 10 or less |
| Time in a pod, median / mean, minutes | 13 / 50 | 16 / 26 | 5 to 11 |
| Pods at once, the most | 5 (the cap) | 7 (with the owner's conversation) | 3 |

Session pods at once, all agents: none 59% of the time, 1 to 4 for 21%, 5
to 9 for 18%, 10 to 12 for 2%. The director's sessions waited for room
among its five (`sessions.maxLive`) at 6 of 31 starts, 38 minutes at the
95th percentile and 42 at most; the lead's never.

### What a session leaves on the disk

Volumes on the node at 21:00 on 12-10 (70 volumes, 59.0 GiB; the host's
`du`), by the agent of the session:

| | Volumes | Together | Median | 90th | Largest |
|---|---|---|---|---|---|
| lead | 29 | 57.1 | 1.68 | 4.30 | 4.61 |
| director | 37 | 1.9 | 0.003 | 0.19 | 0.22 |
| others | 4 | 0.01 | 0.002 | | 0.003 |

The 84 cold copies the log records as kept agree: the director's 57 were
0.5 to 365 MiB (median 2 MiB), the lead's 13 were 88 MiB to 2.5 GiB. The
lead's grew over the day as its sessions took to installing the whole
workspace: four of the six made after 08:00 on 12-10 were 3.7 to 4.6 GiB. The
director's largest hold a test database's files (0.19 GiB), not a
checkout: its checkouts are work trees in the shared tree (ADR 0119).

What is in a lead volume:

| | GiB on disk | Files | Inodes |
|---|---|---|---|
| A finished lead session's volume, three checkouts (the probe's) | 3.56 | 829,086 (1,067,193 paths) | 373,596 |
| of which node_modules | 1.62 | 714,566 | |
| of which the package store (.pnpm-store) | 0.82 | (hard links of the above) | |
| the same without both | 1.87 | 56,944 | |
| One checkout and install, made new (t1210-2158-80bd22c2) | 3.59 | 892,841 | about 375,000 |
| of which .git / the store / checkout and node_modules | 0.37 / 2.34 / 0.88 | | |

A lead volume is 10 KiB an inode; the disk was made with one inode per 16
KiB; so lead volumes use inodes 1.6 times as fast as bytes. Neither the
disk watch nor the kubelet's eviction reads inodes.

The cost of making one (t1210-2158-80bd22c2, in a pod held to two cores):

| | Disk | Inodes | Wall | CPU |
|---|---|---|---|---|
| Today: a clone and an install on the session's volume | 3.59 GiB | 375,000 | 71 + 144 s | 30 + 119 s |
| Shared: the mirror, once | 3.3 GiB | | 504 s | 209 s |
| Shared: the package store, once | 2.34 GiB | | 149 s | 143 s |
| Shared: each session after (fetch, work tree, install) | 0.88 GiB | 186,000 | 5 + 59 to 80 s | 74 to 98 s |

### Memory and CPU

The dispatcher's usage records (ADR 0132) are not switched on in this
installation: `dispatcher usage pods` has nothing. What there is: two
readings of the kubelet, and the notes in the installation's values.

| | 12-10 05:50 (6 vCPU) | 12-10 22:57 (8 vCPU) |
|---|---|---|
| Node CPU in use | 5.96 cores, 99%; some task waited for CPU 90% of the minute | 3.5 cores, 43% |
| Node memory in use | 11.4 GiB | 6.5 GiB |
| Session pods | 10: 0.04 to 1.06 GiB, 0.30 mean | about 9 |
| A sandbox stack a lead session had started | 4.0 GiB, 1.6 cores | none |
| Five copies at once (dump read-back) | 0.47 GiB, 0.66 cores | none |
| The standing pods, the services and the system | 4.0 GiB, 2.2 cores | 4.0 GiB (by subtraction, at 0.3 a session pod) |

- A session's pod holds 0.2 to 0.4 GiB idle and about 0.56 in a turn (the
  values' note, and the readings above).
- What a turn runs beside the harness is what counts. A lead session's
  type check took 7.7 GiB and was killed at the pod's 8Gi limit (12-10
  08:45). Four lead builds at once took the node, then of 6 vCPUs and with
  no CPU limit on the pods, to a load of 27 (12-10 00:12).
- Heavy commands are counted but not held (`buildSlots.mode: record`). In
  the 2.3 hours recorded (12-10 20:28 to 22:46) the director's children
  ran 358 of them, `go test` and `go build`: 2.6 at once on average, 6 at
  most, and 285 would have waited for one of two slots, 99 minutes
  together.

### The copy path

Timed on 12-10 from 22:57, by the host, in a pod made from the session
tiers' own Job template (restic 0.19.1, two connections, an empty cache),
with no other copy running (`scripts/capacity-probe.sh`):

| What | Size | Time | Rate |
|---|---|---|---|
| Backup of 256 MiB of noise | 256 MiB sent | 3.2 s | 81 MiB/s up |
| Restore of it, 2 connections / 5 | 256 MiB | 2.7 s / 2.8 s | 96 MiB/s down |
| A director volume: backup | 198 MiB, 1,317 files; 32 MiB sent | 2.1 s | |
| restore | | 1.8 s | |
| dump as a tar | | 3.3 s | |
| A lead volume: backup | 3.56 GiB on disk, 829,086 files, 15.7 GiB as restic counts hard links; 355 bytes sent, the rest was in the store | 52.8 s | 15,700 files/s |
| restore, 2 connections | 1,067,193 paths, 2.47 GiB fetched | 93.8 s | 27 MiB/s |
| restore, 5 connections | | 76.7 s | 33 MiB/s |
| dump as a tar, stopped at 300 s | 195 MiB received | 300 s | 0.65 MiB/s |
| The lead volume without node_modules and .pnpm-store: backup | 1.87 GiB, 56,944 files | 3.5 s | |
| restore | 62,410 paths, 1.70 GiB | 14.1 s | 124 MiB/s |
| The comparison's manifest of a tree (Python, SHA-256), in a session's pod | 50,000 files, 0.13 to 0.26 GiB | 1.2 to 1.9 s | 26,000 to 43,000 files/s |

From the log, the copies as they ran on 12-09 and 12-10, read back by dump:

| Volume | Copy, start to cold |
|---|---|
| The director's, 0.5 to 80 MiB, under 1,000 files | 30 to 60 s (one or two ticks of the reconciler) |
| lead, 0.75 GiB, 34,500 files (five of them) | 25 to 36 minutes |
| lead, 2.2 GiB, 111,582 files | 56 minutes |
| lead, 2.5 GiB, 42,517 files | 40 minutes, at the third try |
| lead, 1.5 and 1.6 GiB, on 12-10 after 19:39 | cut at 54 minutes, still reading back |
| A lead volume restored for a wake, 2.5 GiB (restore, then dump) | 39 minutes |

Of 106 copy Jobs, 87 succeeded and 19 failed; all the failures were the
lead's, and no lead volume left the node after 03:45 on 12-10. Before
`tierJobs: 1` (05:46) up to 11 copies ran at once.

So the store and the network are not slow: they carry a full lead volume
in a minute and a half. The dump is slow, because it asks the store for a
file's data one request at a time, and a lead volume has 829,086 files.
At 0.65 MiB/s the probe's volume would take 65 minutes for its 2.47 GiB
if hard links were sent once, and about 7 hours as a tar that repeats
them.

### What was not measured

- **Memory and CPU by kind of session over time.** Two readings only. In
  particular the CPU-seconds of a lead session's builds and tests, which
  is most of what a lead session costs the node, are not known; nor is a
  copy Job's own memory and CPU on a full lead volume (restic ran with all
  8 cores open to it).
- **An upload of a lead volume that the store has none of.** The probe's
  volume was already there (355 bytes were new). At the measured 81 MiB/s
  its 2.47 GiB would add 30 seconds.
- **The read-back's comparison on a full volume.** Timed on 50,000 small
  files and scaled: 30 to 45 seconds a tree, two trees a copy. Estimate.
- **The whole copy as the in-flight Job will run it** (unlock, backup,
  restore, compare, forget). Its parts are measured; the sum, 4 minutes,
  is arithmetic. t1210-2123-226621bc measured the whole command against a
  stand-in store on loopback only.
- **How fast the store grows.** restic keeps a chunk once, so a lead copy
  adds what its session changed, not 3.6 GiB; the number was not read.
- **Why 8.9 GiB came back between 09:30 and 11:05 on 12-10**, and what
  wrote 8.3 GiB between 20:16 and 21:26 (carried over from
  t1210-2053-d051941b).
- **Three days.** The log has one busy day of the lead and the director's
  children. Rates of an ordinary week are not known.

## 2. The model

A volume is on the node from its session's start until its copy is kept:

    stay = run + hold + wait for the lane + copy

and what a kind of session holds on the node at a steady rate is

    held = rate x size x stay

For the lead: run 1.44 h (mean), hold 1.08 h (`bindingLapse`, 65 minutes),
copy 4 minutes by restore, so **stay is 2.6 hours**; size 3.6 GiB and
375,000 inodes for a session that installs (2.0 GiB is the mean of the
volumes seen on 12-10, a day on which the lead's sessions were still
growing). For the others: 0.02 GiB, stay 1.5 hours. `scripts/capacity-model.py`
is this arithmetic.

What the sessions may use of the state disk: 188.7, less 100 that does not
go with sessions, less the 25 GiB line under which no session starts:
**64 GiB**. Of its inodes: 12.58 M, less 4.2 M, less the same share for
the line (1.67 M): **6.7 M**.

### Disk, the state disk: bytes and inodes

Lead sessions an hour: 1.3 on 12-10, 1.8 over the 26 hours, 6.0 in the
busiest four hours, 10 in the busiest hour.

| Lead sessions an hour | 1.3 | 1.8 | 6.0 | 10 | The most that holds |
|---|---|---|---|---|---|
| **Today** (dump read-back): GiB held | grows 4.7 an hour | 6.5 an hour | 22 an hour | 36 an hour | none: 64 GiB last 14 h, 10 h, 3 h, 1.8 h |
| **Read back by restore**: GiB held | 12 | 17 | 56 | 93 | 6.8 an hour (12 at 2.0 GiB a volume) |
| M inodes held | 1.3 | 1.7 | 5.8 | 9.7 | 6.9 an hour |
| **and dependency directories left out of the copy**: GiB held | 12 | 17 | 55 | 91 | 7.0 an hour |
| **and the admission line** | the same; past the line sessions wait, and the node is not evicted | | | | |
| **A shared work tree for the lead**: GiB held, with its 5.6 | 8 | 10 | 19 | 28 | 26 an hour |
| M inodes held | 0.6 | 0.8 | 2.8 | 4.7 | 14 an hour (43 if node_modules goes with the pod) |
| The director's children and the rest, at 4.3 an hour | 0.13 GiB | | | | hundreds an hour |

- Leaving dependency directories out of a copy does not change what is on
  the node: the volume is as large until it is deleted. It shortens the
  copy (below) and halves what is sent and kept.
- The steady state takes one stay, 2.6 hours, to reach. The busiest hour
  seen (10), of sessions of the median length (21 minutes, so a stay of
  1.5 hours), fits for as long as it lasts: 10 x 3.6 x 1.5 = 54 GiB.
- A session that waits (a lead waiting on its children, or on the owner)
  keeps its volume until `coldAfter`, 24 hours: three were waiting at 23:00
  on 12-10, and one session of the day lasted 18 hours. Each is 3.6 GiB
  and 375,000 inodes outside the table.
- The hot hold is 42% of the stay: of the 56 GiB at 6 an hour, 23 are
  volumes of finished sessions waiting out their 65 minutes.

### The copy lane

One copy at a time (`tierJobs: 1`); the lane holds while rate x copy time
is under 1.

| Read-back | A full lead copy | Lead copies an hour, one at a time | Lane in use at 1.8 / 6.0 / 10 an hour, with the director's 4.3 |
|---|---|---|---|
| dump (today) | never: 7 h against a deadline of 1 h | 0 (2 an hour for volumes of 0.75 GiB) | over 1 at any rate |
| restore | 53 + 94 + 60 to 90 to compare + 30 of fixed work: **about 4 minutes** | 15 | 0.16 / 0.44 / 0.70 |
| restore, dependency directories left out | 4 + 14 + 5 + 30: **1 minute** | 60 | 0.07 / 0.14 / 0.20 |
| shared work tree (megabytes) | one tick, 30 s | 120 | 0.05 / 0.09 / 0.12 |

With the dump read-back the lane was the first thing to bind, at any rate
of full lead volumes and at about two an hour of the small ones of 12-09.
That is what filled the disk. Read back by restore it stops being the
bound: 15 an hour against 6.8 that the disk holds.

A wake of a cold lead session waits for its restore: 39 minutes as
measured on 12-10 (2.5 GiB, restore and a dump); about 2.5 minutes by
restore (94 s and the comparison); 14 seconds and an install (60 to 144 s)
with the dependency directories left out; one tick with a shared work
tree, and the same install.

### The store: bandwidth, and its absence

Bandwidth does not bind. Ten lead copies an hour read back 36 GiB an
hour, 10 MiB/s of the 96 measured.

The store's absence does. It is on the owner's machine: when that sleeps,
is away, or copies are paused (07:44 to 19:42 on 12-10), nothing leaves
the node, and the disk is the buffer:

| Lead sessions an hour | 1.3 | 1.8 | 6.0 |
|---|---|---|---|
| Per-session volumes: hours until the 64 GiB are used | 14 | 10 | 3 |
| Shared work tree: hours, if work trees are swept without the store | weeks | weeks | weeks |

A night is 8 to 12 hours. With per-session lead volumes and the store away
for a night, the node reaches the line at the mean rate; the line then
holds every new session of every agent until the store is back.

### The root disk

Pods' homes and the copy Jobs' scratch are emptyDirs on the root disk:
58.7 GiB, 36 free at rest, evicted at 2.9. Three things use it:

- A session pod's home: 0.1 to 1.8 GiB seen; one measurement run held 10.7.
- The read-back by restore (in flight) restores the whole volume into the
  Job's scratch: up to 3.6 GiB a copy (5 if a volume reaches its claim),
  times `tierJobs`.
- A wake's restore compares in the same way.

The disk watch applies the state disk's lines to it today: it told the
owner at 23.4 and 23.8 GiB free (12-10 22:27 and 22:47), 20 GiB above
eviction, because of the one measurement run. The admission slice in
flight (t1210-2128-03b33058) gives the root disk lines of its own, 10Gi
and 7Gi, keeps the hold off it, and bounds a pod's home at 12Gi. The
numbers here agree: eviction at 2.9 (the kubelet of this node is set to
5%, not its default of 10%), a read-back's scratch of up to 5, and 2 to
spare, is 10. The read-back by restore, on main since this was measured
(1cd509c, 0645120) and not yet deployed, bounds its scratch at twice the
claim and does not start one that would leave under 12Gi free there
(`tierScratchReserve`).

### Memory

Of 19.5 GiB, 4.0 are the standing pods, the services and the system; keep
1.5 free for the page cache, which the copies and the installs need: 14
for sessions and what they run.

| | GiB |
|---|---|
| Ten session pods and four conversations, all in a turn, at 0.56 | 7.8 |
| Left for what turns run | 6.2 |
| One type check with no bound on its heap (measured) | 7.7 |
| One heavy command with Node's heap held to 3 GiB (`nodeHeapMiB`), estimate | 3.5 |
| One sandbox stack a lead session starts (measured) | 4.0 |

- **Steady state:** fits. At the busiest four hours' rates the lead has 5
  pods and the director 4 on average: 5 GiB, 9 with the base.
- **Five leads at once:** their pods are 2.8 GiB. Two type checks without
  a bound are 15.4 GiB and do not fit beside anything; the pods' limits
  (8Gi each, 40 together) do not prevent it, since each pod is within its
  own. Two heavy commands held to 3 GiB heaps fit unless every other pod
  is in a turn (7.0 of the 6.2 to 9.8 left, by how many are); a sandbox
  stack beside them does not.
- So memory is held by the number of heavy commands at once, not by the
  pods' limits or the pools: `buildSlots` with its mode on. Two is what
  the memory gives.

### CPU

Of 8 cores, the system, the standing pods and the services took 2.2 at
05:50 (1.4 of it the system and the cluster's own, by subtraction), and 14
harnesses in a turn take about 1.4: **4.5 cores for what turns run**. A
lead's or a director's pod may use 2.

- **Steady state:** an install is 150 CPU-seconds today, 75 to 100 on a
  shared tree: at 6 lead sessions an hour that is 0.25 and 0.15 of a core.
  The installs are not what loads the node; the builds and tests are, and
  those were not measured per session. At 22:57, with nine session pods
  and the director's children running their tests, the node used 3.5
  cores.
- **Five leads at once:** five installs are 3.5 cores for four minutes and
  fit. Five builds at the pods' limits ask for 10 cores of the 4.5 left:
  each takes twice as long, and everything else on the node with them. On
  6 vCPUs and no limits this reached a load of 27 and the kubelet's probes
  timed out.
- Two heavy commands at once at 2 cores each is 4 of the 4.5. A third fits
  when they are `go test` (under a core each on average), not when they
  are builds of the lead's.

### What binds first

| | Binds first | At | Then |
|---|---|---|---|
| Today's settings, as on 12-10 | the copy lane | any rate of full lead volumes: none leaves | the state disk's bytes, 14 hours later at 1.3 an hour |
| Read back by restore, with or without the dependency directories | the lead's five pods, the state disk's bytes and its inodes, within a tenth of each other | 6.0 (5 pods / 0.83 h in a pod), 6.8 and 6.9 lead sessions an hour | past the pool sessions wait; past the disk the admission line holds every agent |
| The same, the store away | the state disk | 3 to 14 hours | the admission line: every agent's new sessions wait |
| A shared work tree for the lead | CPU and the lead's five pods | about 6 lead sessions an hour | inodes at 14 an hour, bytes at 26 |
| Five leads at once, any of the above | memory, at the second type check with no bound | | CPU, at the third build |
| The director's children, at any rate seen | CPU: 2.6 heavy commands at once at 9.5 sessions an hour; and the five pods (`maxLive`), waited for up to 42 minutes | | never the disk |

## 3. The limits

What the platform sets that bears on this, what it is now (the
installation's value; the chart's default where they differ), and what the
numbers above give.

| Limit | Now | The model gives | Why |
|---|---|---|---|
| `sessions.maxRunning` (session pods at once) | 10 (chart 6) | 10 | 10 x 0.56 = 5.6 GiB in turns, and the pool was never waited for (39 starts). More pods are not what the node lacks; what they run is (`buildSlots`). With the director at 8 below, the lead's 5 and its 8 share the 10. |
| `sessions.maxLive` (one agent's session pods at once) | 5, one number for all | lead 5; director 8; so a number an agent, or 5 until there is one | Lead: 5 x 3.6 = 18 GiB being written and 10 cores at their limits; five is what the admission line below is sized for. Director: its children hold 0.3 GiB and megabytes of disk, had 4.1 pods on average in the busy hours, and waited for room 6 times in 31, up to 42 minutes; 8 would be passed 2% of the time. |
| `sessions.attended.maxRunning` | 4 | 4; 5 when the desk's pod (1.4 GiB) is gone | As the values' note says; the readings agree (conversations 0.5 to 1.5 GiB). |
| `dispatcher.maxRunning`, `dispatcher.queue.running` | 3, 2 | no change | Scheduled work leaves megabytes and runs one or two at a time. |
| `sessions.volume.size` (the claim) | 5Gi, not enforced by local-path | per-session lead volumes: 6Gi and enforced, or it is not a limit; with a shared tree 1Gi | The largest seen is 4.61 GiB and nothing stops 10. The line below assumes 3.6 a session. An enforced size needs a quota on the volume's directory (not tried) or a check by the dispatcher of each volume's size. |
| `sessions.bindingLapse` (the hot hold) | 65m | 65m for the cache; for a finished session's volume 10m, if lead volumes stay per session | The hold is 42% of a lead volume's stay: 23 of 56 GiB at 6 an hour. A wake inside the hour would cost a 2.5-minute restore (16 follow-ups in 173 sessions). With a shared tree the hold costs megabytes: leave it. |
| `sessions.coldAfter` (a waiting session's volume) | 24h | 4h with per-session lead volumes; 24h with a shared tree | Each waiting lead is 3.6 GiB and 375,000 inodes for a day; 90% of lead sessions end within 3.7 hours, and a restore is minutes. |
| `sessions.tierJobs` | 1 | 1 | In use 0.70 at 10 lead sessions an hour by restore, 0.20 with the dependency directories left out. A second would put two restored volumes (7 GiB) on the root disk at once and two restics on all cores. |
| `sessions.tierDeadlineSeconds` (the copy deadline) | 3600 | 1800 | The largest good copy is 4 to 6 minutes, and a wait for the nightly backup's lock is at most its 15 minutes. At 3600 one stuck copy held the only lane for 54 minutes, twice. |
| `backup.connections` | 2 | 2 | Five restored 18% faster (77 s for 94) on a second, warmer run. The dump was slow at any number; the restore is fast at two. |
| `sessions.tierResources` | 256Mi requested, 2Gi limit, no CPU limit | a CPU limit of 2, once the dependency directories are left out | restic had all 8 cores open to it for the 53 s of a full backup; a copy should not take the node from five sessions. Held to 2 cores a full copy would be slower (not measured) and the one lane nearer its bound; without the dependency directories the backup is 4 s at any limit. Its memory on a full lead volume was not measured. |
| `agent.keepFinishedSeconds` | 43200 (chart 259200) | 43200 | A kept pod pins its image: at 5 deploys a day and 1.6 GiB an image, 12 hours pin about 5 GiB (estimate); three days pinned 20. Every Job the platform makes is held to it since ADR new-finished-pods-ttl; before, the warm image's runs were kept 14 days and the tool cache's a day ("What finished pods cost the image filesystem"). |
| `dispatcher.disk.below`, state disk | 25Gi, 15Gi | 28Gi, 15Gi with per-session lead volumes; 15Gi, 12Gi with a shared tree | First line: eviction (9.4) and what the sessions already running may still write, 5 x 3.6 = 18. Second: eviction, one more volume, 2 to spare. With work trees of 0.88: 9.4 + 4.4. |
| `dispatcher.disk.admitBelow` (in flight) | 25Gi, read on the state disk | the first line above: 28Gi, then 15Gi with a shared tree | The same arithmetic: under it nothing new may start, and what runs must be able to finish above eviction. |
| the same lines, root disk | 25Gi, 15Gi, the state disk's numbers; in flight 10Gi, 7Gi of its own, not read by the hold | 10Gi, 7Gi, as in flight | Eviction is at 2.9 and a read-back's scratch is up to 5. At 25 the watch told twice on 12-10 with 20 GiB to spare. |
| a pod's home and a copy's scratch (emptyDirs on the root disk) | no limit; in flight 12Gi a home, 8Gi a work directory; on main the scratch at twice the claim, and `tierScratchReserve` 12Gi | as in flight and on main | One home held 10.7 GiB in a measurement run and 1.8 otherwise; the scratch holds one restored volume, 3.6, or 5 at the claim. The limits end the pod at fault; ten homes at 12 would not fit in the 26 GiB above the line, which is what the line is for. The reserve keeps a read-back above the root disk's first line. |
| inodes (in flight: the lines as shares, 13.3%) | not read today | 20% free (2.5 M) with per-session lead volumes; 13% with a shared tree | Five running leads may still make 5 x 375,000 = 1.9 M, and at none free every write on the disk fails; the kubelet does not evict for inodes here. |
| `agent.caches.bound` | 8Gi a cache | 8Gi | The caches in use are at 4.8 (Go's, shared) and 2.3 (the package store): their bounds can add 9 GiB to the 100 that does not go with sessions. |
| Memory limit, lead | 8Gi, 2 CPU | 8Gi, 2 CPU, and `buildSlots` on | One pod at 8 fits when the others are not all in a turn (6.2 to 9.8 left); two do not, and a limit on each pod cannot say so. It stays as the line that ends one runaway. |
| Memory limit, director and its children | 6Gi, 2 CPU | 6Gi, 2 CPU | Their pods were 0.18 to 1.06 GiB; `go test` is the peak and was not measured alone. |
| Memory limit, other sessions | 3Gi | 3Gi | Not near it in either reading. |
| `agent.buildSlots.count`, `mode` | 2, record | 2, **on** | Memory: 6.2 to 9.8 GiB left, 3.5 a heavy command with its heap held. CPU: 4.5 cores left, 2 a command. In record mode nothing is held: five type checks may start together. On, the director's children would have run 2 heavy commands at once where they ran 2.6: about a fifth slower in their tests on the evening of 12-10. A weight a command (a `go test` half of a build) would give that back. |
| `agent.buildSlots.nodeHeapMiB` | 3072 (applied only with the mode on) | 3072 | Two at 3.5 GiB fit; the type check without it took 7.7. |

Not limits, and they should be read: the size of each session's volume at
its end (so that the task list can name the largest), and per-pod memory
and CPU (`dispatcher.usage`, built in ADR 0132 and not switched on here):
the second would turn every estimate in "Memory" and "CPU" into a
measurement within a week.

## 4. Does it scale

**A volume per session, for sessions that leave megabytes: yes.** The
director's children and the scheduled agents, 126 sessions, never held 2
GiB; a hundred times the rate would hold 13 GiB by the model and would be
stopped by CPU long before. Nothing in sections 2 and 3 gives a reason to
change the model for them.

**A volume per session, for the lead as it works: to about 7 sessions an
hour (6.8 by bytes, 6.9 by inodes), with every copy succeeding and the
store there.** That is four to five times the day's mean (1.3 to 1.8) and
a tenth above the busiest four hours seen (6.0): its first day's busiest
hours used nine tenths of it. Beyond that it scales with the disk in
proportion and no better: each lead session an hour costs 9.3 GiB and
1.0 M inodes of standing room.

**What would make it not:**

1. The store away. The disk is then a buffer of 3 to 14 hours, after which
   the admission line stops every agent, not only the lead. This is the
   one that will happen: the store is on a machine that sleeps.
2. A copy path that cannot keep up. It could not on 12-10; by restore it
   can, by a factor of two at the busiest rate. It stays one lane with one
   stuck copy able to hold it for the whole deadline.
3. Larger volumes. Nothing bounds one; the lead's grew from 0.75 to 4.6
   GiB in a day. Every number above goes with the volume's size.
4. More lead sessions. The lead has run for one day. Four times the mean
   of that day is past the bound.
5. Waiting sessions, each a volume for up to a day.

**The alternative: a shared work tree for an agent whose sessions check
out and install.** The lead's pods mount one volume for the agent with a
mirror of each repository and one package store; a session's work is a git
work tree there, its node_modules hard links into the store; the session's
own volume holds its transcripts and, at its end, the work not pushed, as
the archive already reduces a volume (ADR 0099) and as the director's
children already work (ADR 0119).

| | A volume a session | A shared work tree |
|---|---|---|
| On the node whatever the rate | 0 | 5.6 GiB (mirror 3.3, store 2.3) |
| A session, while it stays | 3.6 GiB, 375,000 inodes | 0.88 GiB, 186,000 inodes |
| A session, cold | 1.9 GiB in the store with the dependency directories left out | megabytes |
| To start a session | 215 s, 150 CPU-s | 65 to 85 s, 75 to 100 CPU-s |
| A cold copy | 4 minutes (1 with the dependency directories left out) | one tick |
| A wake from cold | 2.5 minutes, or 14 s and an install | one tick, a work tree (5 s) and an install (60 to 80 s) |
| Held at 6 lead sessions an hour | 56 GiB, 5.8 M inodes | 19 GiB, 2.8 M inodes |
| The most that holds, by bytes / inodes | 6.8 / 6.9 an hour | 26 / 14 an hour (43 if node_modules goes with the pod) |
| The store away | 3 to 14 hours | weeks |
| Five running sessions may still write | 18 GiB | 4.4 GiB |

What it costs: one volume shared by an agent's sessions, so one session
can fill it for the others (the bound caches and a sweep answer that; a
size that holds is still wanted); a sweep of work trees whose task is
settled, which is new code and deletes files; installs at once into one
store (two at once were measured and both passed); and work not pushed
must be put on the session's volume before its tree is swept. Inodes stay
the nearest bound: remove a work tree's node_modules when its pod ends (an
install puts them back in 60 to 80 seconds).

**What follows, in order:**

1. Deploy the read-back by restore (t1210-2123-226621bc; on main at
   1cd509c) and set the store again. It is what lets any lead volume
   leave: 4 minutes for 7 hours.
2. Ship the admission line (in flight, t1210-2128-03b33058) with the
   state disk at 28Gi and inodes at 20% while lead volumes are per
   session; its lines for the root disk and its limits on homes stand.
3. Turn the build slots on (`dispatcher slots mode on`): the one burst the
   node cannot take is two heavy commands without a bound, and nothing
   prevents it today.
4. Move the lead to a shared work tree (in flight, t1210-2158-80bd22c2),
   with the sweep. Then lower the state disk's lines to 15Gi and 12Gi.
5. Switch on the usage records and have each session's volume size
   recorded at its end; measure again after a week, with this document's
   appendix.
6. Leave the disk at 192 GiB. Nothing here is cured by size: by restore
   and per-session volumes a 300 GiB disk holds 14 lead sessions an hour
   in place of 6.8, and with the store away 27 hours in place of 10.

## Appendix A: the measurements, to run again

The session rates, lengths, pods at once and copies, from the dispatcher's
log (any session of an agent named in `dispatcher.readers`):

    n=29000; : > log.txt    # an event before the window: dispatcher log --after N --limit 1 shows its time
    while :; do dispatcher log --after $n --limit 1000 > page; [ -s page ] || break
        cat page >> log.txt; n=$(tail -n 1 page | awk '{print $1}'); done
    scripts/capacity-sessions.py log.txt 2026-12-07T23:00:00Z
    dispatcher usage waits --window 72h      # waits for room and for a place
    dispatcher usage pods --window 72h --by kind,agent   # empty until dispatcher.usage is on

The disk, from any pod with a volume on the state disk (a session's
`/session` is one) and a home on the root disk:

    df -h /session /home/agent; df -i /session /home/agent
    grep -E 'MemTotal|MemAvailable' /proc/meminfo; cat /proc/pressure/cpu

The disk watch's readings and the build slots, from the same log:

    grep -E ' node\.disk\.(watched|low|recovered) ' log.txt
    grep -E ' slot\.(taken|given) ' log.txt    # held_ms, would_wait_ms, running

Each volume's size and what is in one, on the node (the host):

    du -sk /var/lib/rancher/k3s/storage/pvc-*_session-*
    du --inodes -s /var/lib/rancher/k3s/storage/pvc-*_session-* | awk '{s+=$1} END {print s}'
    kubectl top node; kubectl top pods -A

The copy path, where kubectl reaches the installation's namespace, with no
copy running (15 to 20 minutes; it forgets its snapshots and deletes its
pod):

    scripts/capacity-probe.sh CONTEXT NAMESPACE LARGE_SESSION_PVC SMALL_SESSION_PVC > probe-out.txt

A session's pod cannot reach the store (no credential, and the network
policy refuses it), so this one is the host's to run.

The comparison step, anywhere (the function `manifest` of
`deploy/agent/session-tier`, on 50,000 small files):

    mkdir t && python3 -c 'import os
    for d in range(500):
        os.makedirs("t/%d" % d)
        for i in range(100): open("t/%d/%d" % (d, i), "wb").write(os.urandom(2700))'
    sed -n '/^manifest() {/,/^}/p' deploy/agent/session-tier > manifest.sh
    time sh -c '. ./manifest.sh; manifest t' > /dev/null

A lead session's checkout and install both ways: t1210-2158-80bd22c2's
report has the commands (a blob-less sparse clone and a filtered `pnpm
install`, timed with `/usr/bin/time -v`, `du -s` and `du --inodes -s`
before and after).

The model:

    scripts/capacity-model.py                       # the tables of section 2
    scripts/capacity-model.py disk=300 inodes=19.66e6  # another disk
    scripts/capacity-model.py rate_busy=12 lead_gib=4.6

## Appendix B: the probe's output, 2026-12-10 22:57 to 23:17

The lines of `scripts/capacity-probe.sh`'s output that section 1 uses (the
volumes are named /lead and /director; the two numbers alone are the
bytes of tar a dump sent; its last step failed on a stale lock left by a
copy stopped at 21:56, and the host removed the lock and the four
snapshots afterwards: none is left):

    == restic restic 0.19.1 compiled with go1.26.4 on linux/arm64; nproc 8; load 4.54 6.00 6.95 13/1322 25
    /lead: 3729504 KiB, 829086 files, 1067193 entries
    /lead node_modules: 1702888 KiB, 714566 files
    /lead .pnpm-store: 856260 KiB
    /director: 203108 KiB, 1317 files, 1351 entries
    cache after open: 1464 KiB
    TIMING rand-backup-c2 rc=0 ms=3228 load=3.79 5.62 6.77
    SUMMARY {'files_new': 1, 'total_files_processed': 1, 'total_bytes_processed': 268435456, 'data_added': 268447113, 'data_added_packed': 268467620, 'total_duration': 3.147438919}
    Summary: Restored 2 files/dirs (256.000 MiB) in 0:01
    TIMING rand-restore-c2 rc=0 ms=2663 load=3.79 5.62 6.77
    Summary: Restored 2 files/dirs (256.000 MiB) in 0:01
    TIMING rand-restore-c5 rc=0 ms=2794 load=4.52 5.74 6.81
    TIMING director-backup-c2 rc=0 ms=2070 load=4.52 5.74 6.81
    SUMMARY {'files_new': 1317, 'total_files_processed': 1317, 'total_bytes_processed': 207136064, 'data_added': 173953543, 'data_added_packed': 33897273, 'total_duration': 1.982900543}
    Summary: Restored 1351 files/dirs (197.540 MiB) in 0:00
    TIMING director-restore-c2 rc=0 ms=1785 load=4.32 5.68 6.78
    207845888
    TIMING director-dump-c2 rc=0 ms=3284 load=4.32 5.68 6.78
    TIMING lead-backup-c2 rc=0 ms=52824 load=5.18 5.67 6.72
    SUMMARY {'files_new': 829086, 'total_files_processed': 829086, 'total_bytes_processed': 16890163417, 'data_added': 355, 'data_added_packed': 298, 'total_duration': 52.715543067}
    Summary: Restored 1067193 files/dirs (2.472 GiB) in 1:32
    TIMING lead-restore-c2 rc=0 ms=93785 load=4.73 5.44 6.53
    restored: 3729216 KiB
    Summary: Restored 1067193 files/dirs (2.472 GiB) in 1:15
    TIMING lead-restore-c5 rc=0 ms=76714 load=5.42 5.55 6.46
    204692992
    TIMING lead-dump-c2-300s rc=0 ms=300073 load=4.83 4.51 5.70
    TIMING lead-nodeps-backup-c2 rc=0 ms=3535 load=4.69 4.48 5.69
    SUMMARY {'files_new': 0, 'total_files_processed': 56944, 'total_bytes_processed': 1825666766, 'data_added': 915693, 'data_added_packed': 207997, 'total_duration': 3.41192446}
    Summary: Restored 62410 files/dirs (1.700 GiB) in 0:12
    TIMING lead-nodeps-restore-c2 rc=0 ms=14072 load=5.30 4.62 5.71
    restored: 1964344 KiB, 56944 files
    TIMING forget rc=11 ms=600822 load=2.44 2.87 4.22
    session volumes together: 4072945 in 92 volumes
    373596 the probed lead volume

The store is an S3 gateway over a directory on the owner's machine,
listening on its loopback; the node reaches it through the VM's user-mode
network, which forwards each connection in user space. The gateway has
run unchanged since 12-09 21:06. The VM, and with it the forwarding, was
restarted once (12-10 07:44, for 8 vCPUs); copies were slow before it and
after.

The data behind section 1 that is not in the log: `/share/disk/` (the
host's readings of 12-10 21:00 for t1210-2053-d051941b), `/share/measure/`
(the kubelet at 05:50) and `/share/capacity/probe-out.txt`, in the
director's shared folder.
