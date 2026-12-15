# 0124: Agents' caches are held to a size, and the dispatcher tells the owner well before a node's disk fills

Status: Proposed (2026-12-09). The owner asked for it built. Adds to ADR
0034 (a standing agent's home), ADR 0099 (the caches a lifecycle agent's
sessions share) and ADR 0043 (the dispatcher's notices).

## Context

In one installation, a single-node cluster whose volumes (local-path) and
container store were on one filesystem of 189 GiB, free space fell under
the kubelet's eviction threshold (about 10 GiB there). The kubelet evicted
the pods that were running, among them the egress proxy and the
databases, and the cluster had to be restarted. Nobody was told
before it happened. What held the disk:

- a standing agent's Go build cache, 46 GiB, in a home whose claim asks for
  20Gi: local-path does not enforce a claim's size;
- another standing agent's home, 30 GiB on a 20Gi claim;
- the container store's unused images and a builder's cache, 34 GiB.

Go trims its build cache by itself only of entries unused for five days
(`trimLimit` in `cmd/go/internal/cache`), and many worktrees and
race-detector runs fill it well within that. npm, pnpm and pip keep theirs
without a bound. Nothing in the installation read the node's free space.

What a trim can safely remove was tried, not assumed:

- **Go.** Go sets an entry's time when a build uses it, if that time is
  more than an hour old (`mtimeInterval`); its own trim removes entries by
  that time, and treats a missing entry as a miss. An entry whose time is
  older than the hour plus a margin was not used within the margin.
- **npm** (10.9, cacache). With an index entry left and its content
  removed, every later install of that package fails with `ENOENT`, in
  the default mode as well as `--prefer-offline`, until the cache is
  verified. With the index entry removed and the content left, the install
  is a miss and fetches again.
- **pnpm** (10.34). With content files removed and the package's index
  left, an install fetches the package again; with the index removed, it
  is a miss.

## Decision

### 1. Bounded caches in agents' pods

`agent.caches.bound` (a size, for example `4Gi`; unset as shipped) holds
each regenerable cache of an agent's pod to it: Go's build cache
(`GOCACHE`, else `~/.cache/go-build`), npm's (`npm_config_cache`, else
`~/.npm`), pnpm's store (`npm_config_store_dir`, else
`~/.local/share/pnpm/store`) and pip's (`PIP_CACHE_DIR`, else
`~/.cache/pip`). A setting is not followed out of the home: a cache is
taken only where it is, links resolved, within the home or the caches the
platform mounts for sessions to share (`sessions.cache`), not the home
itself nor in a work tree (a directory with `.git`) below it, and only
where it has its tool's layout (Go's two-hex-digit directories, npm's
`_cacache`, pnpm's `vN/files`, pip's `http`, `http-v2` or `wheels`). A
cache over the bound is brought down to three quarters of it, oldest
first, and never by what was used or written within `agent.caches.keep`
(an hour):

- **Go:** only its entries (`*-a`, `*-d` in the 256 two-hex-digit
  directories; an executable's entry is a directory, removed whole), never
  `README`, `trim.txt` or the fuzz corpus, which nothing makes again; only
  entries whose time is older than `keep` plus Go's hour. A build that used
  an entry within `keep` keeps it, in this pod or another that shares the
  cache. A scan of a large cache takes a while, and a build that starts
  during it sets the time of old entries it uses: each entry's time is
  read again just before it is removed, and one whose time changed since
  the scan stays (so with every cache's files: what was written or had its
  time set since the scan stays). A build that holds an entry longer than `keep` after looking it up
  is the one exposure; it then fails and is run again.
- **npm:** content is removed only when no index entry names it. Index
  files go first, oldest first and older than `keep`; the content only
  they named has its time set to now and goes at a later pass, once it is
  older than `keep`, after any install that read the index has had `keep`
  to read it. Content no index names and older than `keep` goes at once,
  and an install that put an index entry for such content while it went
  (written since the pass began) loses that entry too, so that it is a
  miss and not `ENOENT`. One window is left, on a cache pods share: an
  install in another pod that finds such content in place, while this
  pass removes it, and writes its index entry only after this pass looked
  again. It is milliseconds wide and needs a package fetched again at the
  moment its old copy is removed; the install then fails until `npm cache
  verify`.
- **pnpm and pip:** files older than `keep`, oldest first, and only the
  files of the tool's own layout: pnpm's `vN/files/XX/HASH…` and
  `vN/index/XX/HASH…` (seen with pnpm 10.34: its store holds those and
  `vN/projects`, links to the projects, which are left), pip's
  `http-v2/a/b/c/d/e/SHA224[.body]` (and `http`) and
  `wheels/ab/cd/ef/REST/FILE` (pip's own code). A directory a setting
  names that is not the tool's cache loses nothing. A file with a
  second link (a project's `node_modules` links into pnpm's store) frees
  nothing and is left. pip's HTTP cache keeps a response's metadata and
  its body apart (`NAME`, `NAME.body`): the two go together, and neither
  while the other was written within `keep`, since metadata without its
  body is not known to be a miss. pip was not tried as npm and pnpm were
  (it was not to be had where this was built).
- npm, pnpm and pip do not record when a file was used, so their caches
  are not touched while a process of the tool runs in the pod (its program
  or the script its interpreter runs, from `/proc`). That is best effort:
  it reads the pod's own processes once, before the pass, so neither a
  tool in another pod sharing the cache nor one started during the pass is
  seen. An npm index bucket that cannot be read to its end stops the npm
  pass, since content named after the line not read would look unnamed.
- Go's module cache is not trimmed: its directories are read-only, and Go
  does not notice part of a module missing. The watch sees it grow.

It runs as `dispatcher caches trim` (the dispatcher's client is in every
agent image): in a standing agent's pod at its start and every
`agent.caches.every` (an hour) beside its sessions (`agent-session`, the
log in `/tmp/agent-caches.log`); in a lifecycle session's pod by its
supervisor, at its start and every `every`, on the caches its sessions
share (`sessions.cache`, ADR 0099) and its own. A pass holds a lock on the
cache (`.trim.lock` in its directory), taken before it measures the
cache, and one that finds it held leaves the cache to the other without
walking it, so that pods sharing it do not each bring it down to the
mark. A pass says what it did only when a cache was over the bound. Job pods get the setting too and
do nothing with it: their homes are gone with the pod.

### 2. The disk watch

`dispatcher.disk.enabled` (off as shipped) has the dispatcher read every
node's filesystems every `dispatcher.disk.every` (five minutes), with no
model, and tell the owner through its notices when the lowest falls under
each line of `dispatcher.disk.below` (`25Gi`, `15Gi`).

- **What it reads.** Each kubelet's stats summary
  (`https://ADDRESS:10250/stats/summary`, the node's InternalIP and its
  kubelet's port from the node's status): the node's filesystem (pods'
  writable layers, logs, emptyDir volumes) and the runtime's image and
  container filesystems, the same numbers the kubelet's eviction compares
  with its thresholds. The lowest of them counts. The summary also names
  the three pods that hold most of their own storage, for the notice.
- **What it needs.** A ClusterRole the chart makes only when the watch is
  on, `dispatcher-node-disk-NAMESPACE`, bound to the dispatcher's own
  account: `nodes` get and list (the nodes' names and addresses) and
  `nodes/stats` get (which the kubelet asks the API server about, by its
  webhook authorisation). No new credential: the dispatcher's projected
  account token, sent to the kubelet, whose certificate is checked against
  the cluster's CA as the API server's is. The kubelet's port must be
  reachable from the dispatcher's pod (no policy of the chart limits the
  dispatcher's egress).
- **Not the API server's node proxy** (`nodes/proxy`), which reads the same
  summary without reaching the kubelet directly, but lets its holder run
  commands in any pod of the node. **Not the node's conditions**:
  `DiskPressure` is set at the eviction threshold, which is too late. **Not
  the free space of a volume** (a statfs in a pod): it is the volume's
  filesystem, which is the kubelet's only where they happen to share one.
- **Once per crossing.** Falling under a line is `node.disk.low`, with the
  node, the filesystem, what it had free of what, the line, and the pods
  holding most; the notices tell it at once (`now`; the lowest line of
  high importance), without the node's name, which is often its host's
  (ADR 0048), and say where the log has it. A line is told again only after free space has come
  back above it by a tenth of it (a GiB at least), recorded as
  `node.disk.recovered` and not told; a fall past two lines between two
  readings is one notice, for the lower.
- **Every line but the last waits** (added 2026-12-15, the owner's
  choice over lowering the first line). A crossing of a line that is not
  the last is told only once the lowest has stayed under it for
  `dispatcher.disk.after` (an hour as shipped; `0s` tells at once): the
  notice says since when. On a filesystem that holds images, the
  kubelet's image collection starts at its high threshold (85% used by
  default; 80% on the installation this was written for, with 70% as its
  low, read from the kubelet's configuration) and frees images no
  container uses, so ordinary churn crosses a first line set from a
  capacity model and comes back within minutes. A crossing whose lowest
  came back above the line (the line itself, not its margin) within that
  time is recorded as `node.disk.low` with `withheld` (why, the lowest
  reading and since when, and what it had when it came back), which the
  notices record as `notice.withheld` and do not tell; a later fall waits
  afresh. The last line is told at once, as before, and a line that waited
  goes with it. The wait is kept in the mark: a restart or a time the
  watch could not read does not end it, and a reading that lacks a
  filesystem does not end it either (the filesystem it lacks may be the
  one under the line). The hold's notice waits likewise (ADR
  new-disk-line-after-hour). What was told is kept in a mark
  of the log, as the lines themselves (so that lines changed in the
  values neither break the watch nor tell a crossing again), and each
  event's ID is made from the line and the count of crossings: a restart
  tells nothing twice, a pass that stops between the event and the mark
  emits the same ID again, which the log keeps once, and a deeper line
  crossed after such a pass has an ID of its own.
- **A watch that cannot read is told.** Failing to read for fifteen
  minutes (refused, unreachable, a certificate the CA did not sign, a
  summary that names a filesystem without its free space or size, or has
  no node filesystem) is `node.disk.unread`, told once until it reads
  again, in words of the failure's kind; the error itself, which may name
  addresses, stays in the log (ADR 0048). What a partial summary does give
  still counts for the lines. The notice is told at once (`now`), as a
  crossing is, since the kubelet can lose the disk's figures as it fills;
  it gives the last reading of the nodes it no longer reads and its age,
  and is of high importance when that reading was already under a line. A
  failure after a gap longer than fifteen minutes and two of the watch's
  intervals (the dispatcher was down) is counted from then. The first reading after each start is recorded as
  `node.disk.watched`, which says the watch reads, and what.
- Notices are subject to `dispatcher.notices.enabled` as every other:
  withheld (`notice.withheld`) while it is off.

### 3. What else can fill a node, and what this covers

| What | Bounded by this | Seen by the watch |
|---|---|---|
| Go build cache, npm's, pnpm's, pip's in a standing agent's home | yes, by `agent.caches` | yes |
| The caches lifecycle sessions share (Go build, npm) | yes, in their pods | yes |
| Go's module cache | no (unsafe to trim in part) | yes |
| Checkouts and worktrees in standing homes; a claim's size is not enforced by local-path | no | yes |
| Sessions' volumes (`session-ID`), until the tiers move them to the store | no (ADR 0099's tiers) | yes |
| Finished Jobs' pods, kept `agent.keepFinishedSeconds` with their emptyDir homes and logs | no | yes, and named among the pods holding most |
| The container store's images and a builder's cache | no (the kubelet's image collection acts only past its own high threshold) | yes (image filesystem) |
| The node's registry (the warm image, ADR 0041) | no | yes, where it is on the node's disk |
| Kept trials (ADR 0054) and what agents run in the sandbox | no | yes |

The watch reads the node as the kubelet does, so whatever fills the
kubelet's or the runtime's filesystem is seen; a volume on a disk of its
own (a cloud disk per claim) is not, and does not evict the node's pods
either.

## Consequences

- An hourly walk of each cache in each pod that has one; the first pass on
  a large cache takes a while, in the background.
- A bound too small makes builds cold: what was removed is built again. A
  few GiB keeps a day's builds of one repository; the log says when a
  cache stays over because everything in it is recent.
- The installation's first ClusterRole beyond its admission policies. A
  shared cluster may refuse it; the watch is then left off, or reads
  nothing and says so.
- One more reason for the owner to be told at once; at most one notice per
  line crossed per node, and one when the watch stops reading. A first
  line is told an hour late, or not at all when the disk comes back: a
  disk that fills fast passes the last line first, which is told at once.
- Not done: holding a claim to its size (local-path cannot), collecting
  the container store's images, the registry's old tags or kept trials,
  and reporting each trim to the dispatcher.

## Checks

- `internal/cachetrim`: each tool's rule against a fake cache tree (Go's
  entries oldest first and none used within `keep` or since the scan, npm's content only
  after its index, pnpm and pip by age and not a linked file, pip's pairs
  together, nothing while the tool runs, one pass at a time, where each
  cache is found, a setting naming a work tree, the home or a directory
  outside the home not followed, and a work tree given to the trim
  losing nothing).
- `internal/dispatch/disk`: the lines and once per crossing, the margin, a
  restart and a pass that stopped before its mark, lines changed between
  passes, a deeper crossing after a lost mark, the unread watch told
  once, and the kubelet read through a TLS server standing for both the API
  server and a kubelet (the token, the CA, a refusal, a certificate for
  another address, a summary lacking a filesystem's figures), a watch read
  less often than fifteen minutes that still tells it cannot read, and the
  last reading in the unread event; a line that is not the last told only
  after `after` under it, withheld when it came back sooner, a fall after
  that waiting afresh, the last line at once with the waiting one, and the
  wait kept across a restart and a reading that lacks a filesystem
  (`after_test.go`).
- `internal/dispatch/notice`: the notices' words, and that an unread
  watch's notice carries no address, is told at once, and is of high
  importance with its last reading under a line.
- `internal/chartcheck`: with the values unset nothing of either is in the
  render (the chart's values, every file of `deploy/values`, an
  installation with a standing agent, lifecycle sessions sharing caches and
  a job), the settings reach every agent's pod, the ClusterRole is exactly
  the reading above, and values that are not sizes or durations are
  refused.
