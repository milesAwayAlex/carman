# new-pod-usage: What each pod uses, each node's pressure, and how long work waited, recorded each minute

Status: Proposed (2026-12-10). The owner asked for it built. Adds to ADR
0124 (the dispatcher reads the kubelets' stats summaries), ADR 0099 (the
pools sessions start in) and ADR 0039 (the dispatcher's tasks).

## Context

Decisions about hosting on one machine (how many sessions may run at once,
whether heavy commands take build slots, a volume per repository, a second
machine) were made on one reading of one node at one moment. What was not
known:

- how much memory and CPU each kind of pod takes over a day, and how that
  is spread (a median, a 95th percentile), by agent and by what the pod is
  for: a session, a run, a standing agent, the platform's services, what a
  task left in the sandbox;
- how often the node is short of CPU, memory or I/O, and against how many
  pods and sessions;
- how long work waits for a place in a pool, and whether pods wait to be
  scheduled. A pod the scheduler refuses holds its pool's place and tells
  nobody.

The dispatcher already reads every node's kubelet stats summary for the disk
watch (ADR 0124), with a ClusterRole for `nodes/stats`, and keeps only the
filesystems. On Kubernetes 1.36 the summary also gives each pod's working
set and CPU, and the node's pressure stall information (Linux's PSI, the
kubelet's `KubeletPSI`), as read on one installation's node: CPU some 89%
over 60 seconds, memory some 13% and full 4%, I/O some 14%, with 40 pods.

## Decision

`dispatcher.usage.enabled` (off as shipped; `every`, a minute) has the
dispatcher read each node's summary every minute, with no model, and keep
what follows in tables of its own: the pods' and nodes' readings (1, 2)
and the waits to be scheduled (3). The waits for a place in a pool and
for room among an agent's sessions (3) are the dispatcher's own records
and are kept whatever the flag says; the schema (the new tables, and
three columns on `tasks`) moves when this build is deployed, the flag on
or off.

### 1. What is read

- **Each pod** in the summary: its memory working set (what the kubelet
  evicts on and `kubectl top` shows) and its CPU in cores. CPU is the mean
  over the minute, from the cumulative counter of two readings; for a pod's
  first reading (or a counter that went back, a cgroup made anew) the
  kubelet's own rate over its last few seconds.
- **Each node**: cores used (the same mean) and had, memory working set,
  available and had (the node's capacity from the API), the share of the
  minute some task stalled for CPU, some and all tasks for memory, some and
  all for I/O (from the PSI totals of two readings; the 60-second average
  for the first), and how many pods and sessions' pods ran.

### 2. Whom each pod is for

The pods of the installation's namespace and of the sandbox are listed
each minute (not those that ended), and each pod's owner is derived from
what is recorded, never from a name:

| Pod | Kind | Owner |
|---|---|---|
| `lifecycle: session`, `session` (the dispatcher's labels, ADR 0099) | session | its agent (label), session, and task (the dispatcher's records) |
| another `lifecycle` value (a copy or move of a volume) | runner | its session, with that session's agent and task from the records |
| `dispatcher/task` | run | its agent, `task/ID` |
| `agent` and a StatefulSet | standing | its agent |
| `agent` otherwise (a CronJob's run) | run | its agent |
| anything else of the installation's namespace | service | its controller as the pod names it (StatefulSet/NAME, ReplicaSet/NAME: a ReplicaSet's Deployment is not read, nor taken from its name) |
| the sandbox, `made-by/pod-uid` (ADR new-sandbox-owners) | sandbox (trial with `trial`) | the maker pod's owner, as above; its `trial` label kept as its trial |
| the sandbox, `trial` and no maker | trial | its trial and agent, as its pods name them (ADR 0113) |
| the sandbox, no maker | sandbox | its controller; owner not known |

The maker comes first: the admission policy writes it, and whatever else
a sandbox pod's labels say, whoever made the pod wrote. A trial's pod made
by a session is counted against that session's agent and task, not the
agent its labels name.
| another namespace | other | not known: its pods are not read |

Where an owner cannot be said, the record says why (no maker on the pod,
the maker has gone, the session is not in the records, the namespace is
not read, the pod was not in the listing). A pod a controller made in the
sandbox carries the controller as its maker; its owner is found through
the workload, which the sandbox owners' watch resolves (`sandbox.owners`,
ADR new-sandbox-owners). Taking sandbox owners from those records is later
work, once both are merged; until then such pods are kept with their
ReplicaSet and the reason.

Listing the sandbox's pods is a Role there, `dispatcher-lists-pods`: pods,
list, nothing else. A list returns the pods' specs, so the dispatcher reads
what agents put in a sandbox pod's environment; it already reads its own
namespace's pods.

### 3. How long work waited

- **For a place in a pool.** A task records when it was made pending
  (submitted, or woken for its next attempt), and, from the round that
  finds its pool full to the round that finds room for it (or claims it),
  since when; the times so held add up. Its pool being full is what counts,
  not its reason: a task admission refused, whose pool then fills, waits
  for a place from then (admission is not asked while the pool is full).
  Its `task.started` says `queued`: its pool, how long it was pending, and
  of that how long its pool was full. Time held by admission with room in
  the pool, by a task it runs after, or by a start that failed, and the
  start itself, are pending but not a wait for a place. A task made
  pending by a build before this one says nothing rather than a made-up
  wait.
- **For room among an agent's sessions with a pod** (`sessions.maxLive`,
  ADR 0099). A session held for room has no dispatcher's task pending yet
  (a first session is made, and a held wake is put to the dispatcher, only
  once there is room), so the wait is in neither of the above. The runner
  already works it out to tell the session; it now also records it on
  `lifecycle.session.starting` as `room_ms`, with the agent: for a wake,
  from when it was first held (0 when it was not); for a task's first
  session, from the task's making to the session's. Not for the session
  that takes over at a hand-over (its wait for room is not told apart from
  a wait for the owner) or a compaction (never held): those say nothing.
  Recorded, like the place waits, whatever the flag says.
- **To be scheduled.** Each listed pod's making and its scheduling
  (`PodScheduled`, to the second as the API records it) are kept. A pod
  not scheduled a minute after it was made is recorded once as
  `pod.unscheduled`, with its owner and the scheduler's reason and message
  (for example `0/1 nodes are available: 1 Insufficient memory.`). The
  listing leaves out pods that have ended, so one listed unscheduled that
  a later listing no longer has is read by its name (a list by
  `metadata.name`, the only right the sandbox gives), whatever its phase:
  one scheduled since (and perhaps ended, as a short Job's pod does) is
  recorded with its wait; one deleted, or ended unscheduled, is recorded
  gone (not counted as still waiting). A dispatcher restarted in between
  does not know it, and it stays among those not scheduled yet until the
  window passes it.
  Recorded, not told to the owner: the reads say it. `pod.*` events are the
  dispatcher's alone (reserved).
- **For a build slot**, where build slots exist (ADR new-build-slots):
  their `slot.taken` (with `waited_ms`; a slot given at once has none,
  and counts as a wait of 0) and `slot.left` are read as they are;
  nothing is recorded twice.

### 4. Kept so that a week is cheap

Rows of three steps, each a bucket with its count of samples, sums and
maxima, so that means and worsts roll up exactly:

| Step | Kept | Made |
|---|---|---|
| a minute | 25 hours | each reading |
| five minutes | 8 days | from the minutes, as each bucket ends |
| an hour | 92 days | from the five minutes, as each hour ends |

The first roll after a start makes up the day before it (the minutes are
kept 25 hours), so a dispatcher down for less than a day loses no roll. Measured on Postgres 16, a pod's
row is about 0.45 KiB with its index and a node's about 0.27 KiB, and
there is a row per distinct pod per bucket: short-lived pods (copies,
turns, starts) each have their own, so with churn the five-minute and
hourly figures below may be two or three times as much. At 40 pods on the
node, one row per pod per bucket: a day of minutes about 26 MB, eight days of five
minutes about 42 MB, 92 days of hours about 40 MB; the nodes' rows under
2 MB; the starts (a row per pod made, 92 days) a few MB. About 110 MB in
all at the steady state, which the nightly dump carries.

A read takes the finest step that covers its window: a day or less from
the minutes, eight days or less from the five-minute means, longer from
the hourly ones. A percentile is of the samples of that step (a pod's
minute, or its mean over five minutes or an hour), so over a long window
it is a percentile of means; the maximum is always the most read in any
minute.

### 5. Read

`dispatcher usage pods|pressure|waits [--window 24h | --since T [--until T]]
[--by kind,agent] [--json]`, for the owner and the agents named as readers
(`dispatcher.readers`), through `GET /v1/usage/pods`, `/pressure` and
`/waits`:

- `pods`: by kind and agent (or by namespace, task, session, trial,
  object, pod): pods, samples, memory and CPU at the median, the 95th
  percentile and the most, and why the owner is not known where it is not;
- `pressure`: each node by hour: the pods and sessions that ran, CPU used
  of had and the worst minute, CPU pressure, memory used of had, the least
  free, memory pressure some and full, I/O pressure;
- `waits`: the waits for a place by pool (starts, how many waited, median,
  95th percentile, most, and the same of the whole time pending), the five
  longest; the waits for room by agent (starts and wakes, how many waited
  a second or more, median, 95th percentile, most); the waits to be scheduled by kind, and the pods recorded
  unscheduled with the scheduler's reason and whether they were scheduled
  after or deleted; the build slots' waits.

## Consequences

- One summary read per node per minute (about 220 KB of JSON on a node of
  40 pods) beside the disk watch's, a list of two namespaces' pods, and
  about one row per pod per minute.
- The ClusterRole of ADR 0124 is made when either watch is on; it is
  unchanged.
- The schema moves to this build's (the migration `0006_usage.sql`) on
  deploy, whatever `dispatcher.usage.enabled` says. As with every
  migration, a build from before it then refuses to start on the database
  (`ErrSchemaNewer`), so a rollback past this build is not a plain one.
- `dispatcher.usage` (the pods' readings) sits beside the top-level
  `usage` (the model's usage readings) and `/v1/usage/latest`; the values
  file says which is which. Renaming one (`dispatcher.podUsage`,
  `dispatcher pods`) is left to whoever next changes either.
- A pod that runs for less than a minute may be missing from the readings
  and from the starts (pods that ended are not listed).
- The pods of other namespaces (the cluster's own, services the
  installation reaches) are counted with their namespace and no owner.
- Not done: the sandbox's controller-made pods resolved through the
  sandbox owners' records; telling anyone of an unscheduled pod; a view in
  `carman top`; the wait for room of a session that takes over at a
  hand-over.
- Left from the review, as small: a counter reset is seen only when a
  counter goes down (a pod that keeps its UID across a node's restart and
  whose new counter passes the old within the minute has its first mean
  understated; the summary's `startTime` would tell); `waits` counts as
  not scheduled yet the pods made seconds before the last reading (it now
  says so; counting only those older than a minute is not done).

## Checks

- `internal/dispatch/podusage`, on one real reading of a busy node
  (Kubernetes 1.36, six CPUs, 40 pods; names replaced): each pod's working
  set equals the kubelet's `/metrics/resource` for the same reading and is
  within 15% (8 MiB at least) of `kubectl top pods`, all pods' within 3%;
  all pods' CPU within 15% of `kubectl top` (a rate metrics-server takes at
  its own moment); the node's CPU and memory are `kubectl top node`'s; the
  first pressure is the 60-second averages and the next the share between
  totals, against `/proc/pressure` read on the node; the mean CPU between
  two readings; each owner in the reading, the sandbox's maker, a maker
  gone, a trial, a trial's pod with a maker its maker's; a pod
  unscheduled recorded once with the scheduler's
  reason, and its wait once scheduled; one deleted unscheduled recorded
  so, once; one scheduled and ended between two readings (the listing,
  like the API server's, leaves out ended pods) recorded with its wait,
  and one ended unscheduled recorded gone.
- `internal/dispatch/pgxdispatch` (Postgres): a start's wait for a place,
  apart from admission with room in the pool, while held by admission
  with the pool full, and from a waking; a task pending from an older
  build says nothing; rows kept, rolled every minute and again to the same
  rows, let go after their time; percentiles by kind and agent, pressure by
  hour, waits to be scheduled, unscheduled pods, waits for room by agent
  (a start that says nothing of it not counted), slots (one given at once
  with no `waited_ms` a wait of 0).
- `internal/dispatch/lifecycle/runner`: the wait for room recorded on
  `lifecycle.session.starting` for a held wake, a wake with room (0) and a
  first session held for room.
- `internal/dispatch/api`: the reads for the owner and readers only, the
  window and grouping refused when they are not one, `pod.*` refused to an
  agent.
- `cmd/dispatcher`: the reads written for a person; the pods listed with
  the list right only, a pod by its name whatever its phase.
- `internal/chartcheck`: the settings, the ClusterRole and the sandbox's
  Role exactly, nothing unset, a duration that is not one refused.
