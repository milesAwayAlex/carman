# Sessions live apart from pods: a task's session runs, suspends hot, goes cold and is archived

Status: Proposed (2026-12-05). Being built behind a switch; nothing changes
for an agent whose entry does not turn it on.

## Context

Platform work has been done by standing sessions in a standing pod: five
sessions alive for eight days, with 19-40 MB transcripts and four to eight
compactions each. Scheduled agents already run one Job per run and can be
resumed (ADR 0040), and ADR 0040 recorded the direction the owner agreed: a
session is the lasting thing (a conversation, a working directory and a
profile); pods are disposable places where it runs for a while. The owner,
2026-12-05: a regular session "starts with a task/prompt, and ends in the
archive", "should be no less efficient than running a host session",
compacts before its prompt cache lapses, and is suspended so that a pod's
memory is freed; "the main thing i want to achieve is a session as a unit,
separate from the pod". He asked for it built behind a switch, reviewed,
and discussed before it is deployed.

Measured the same night:

- A conversation resumed with the same id, model and account within the
  hour reads its cache whole, in a new pod too (215k read, 0.8k written,
  after 32 minutes and a pod restart). A changed host name, working
  directory path, skill set, MCP set, hook context, time zone or harness
  version (2.1.330 against 2.1.332) is sent as a small addition after the
  conversation and does not break it. Another account or model, a
  compaction at the first request, a new id, or more than an hour does.
- A platform session is 2.5-6.5 MB of conversation and 14-49 MB of working
  directory compressed. The large rebuildable things (Go build cache, module
  caches, harness versions) are shared, not per session.
- A job reaches its first main-model request 5-14 s after its message or
  schedule.
- An idle harness holds 290-640 MiB.
- Replaying eight days of the platform sessions under this design: pod time
  84 of 908 session-hours; input-priced cost 37% of what it was; but about
  four times the compactions if every session is taken as having an open
  task, which task records are to correct.

## Decision

### Three facts about a session, kept apart

- **The task's state:** open, waiting, escalated, done, failed, cancelled.
- **Activity:** a turn running, idle, no harness.
- **Storage tier:** pod, hot, cold, archive.

The dispatcher's records are the source of truth for all three. What a
session writes about itself is its own word and is not used for them.

### Records

A **task**: id, title, brief, done-criterion, creator (who, by the token, and
on whose behalf), parent task, manager profile (agent), model and effort,
budget and deadline, state and what it waits on, its sessions in order,
children, result (first line, report, links), usage, interventions.

A **session** (beside what the dispatcher keeps now): its task, tier, the
profile (model and effort, kept; and, for the record, the image digest,
harness version, flags and MCP set its first start had, working directory,
home), its volume, last request time and prompt size (from
the meter), wake conditions, registered commands, cold copy reference.

As built (`internal/dispatch/lifecycle/records`, tables `lifecycle_tasks` and
`lifecycle_sessions` of the dispatcher's migration 5): each change to a
record is written with its event in one transaction, of types
`lifecycle.task.*` and `lifecycle.session.*`, a prefix only the dispatcher
writes. The runner and the tiers change a session only through
`SessionEvent(id, kind, detail, change)`, which appends
`lifecycle.session.KIND`. A session's id is a UUID the dispatcher chooses.
Its last request, prompt and usage come from the meter: each `model.usage`
record says, by session, the end of its last answered request, that
request's prompt (input, cache written and cache read tokens) and the
weighted tokens of its answers (ADR 0064's weights); the dispatcher takes
them in each minute, each record once. A budget is in weighted tokens; a
task's usage is its own sessions', and a tree's is summed on reading. A task
that finishes ends its sessions in the records, on record, their tiers
left for the tiers to take on; a hand-over ends one and starts the next.
A task finished or cancelled by anyone but its own session (the owner,
a parent, the reconciler, the dispatcher at a deadline) has its sessions'
pods ended at once: the runner deletes their pods (`Stop`, found by the
session's labels). Not their Jobs: a Job deleted while it runs is never
told ended, and the dispatcher's attempt would hold its place in the
sessions' pool until its timeout (12 h); the Job ends of itself once its
pod has gone (no retries), and its end is recorded as any other. A session that finishes its own task keeps its pod to
the end of that turn: every reply to a supervisor's report says the
session has ended, and the supervisor then ends the pod; one that still
has a pod ten minutes after it ended has it ended by the runner's
reconciler. A task
has a done-criterion from its creation (R1); one the dispatcher makes of a
message gets a stated default.

**Who creates a task.** A top-level task: the owner, his machine, or an
agent whose entry says `addsItems: N` (ADR 0095): the same
grant, a count of its own, N top-level tasks in any 24 hours, recorded as
the agent's (and its session's) on the owner's behalf; of them, one that
names the strongest model counts against `addsHardItems` as an item does
(a task that names no model takes its agent's, which is not counted). The dispatcher
itself makes one of a message to an agent under the lifecycle, its sender
the creator, once: its id is the message's (`tm` and the message id), and
a message routed again (after a restart) finds the task made then. The
message layer claims `message.lifecycle` only once the task is there; an
error that is not final (the runner not wired yet, the database not
answering) has the router pass that message by and route it again at its
next passes, about five minutes in all, then give it up on record; the
messages after it go on. The router starts only once the runner is wired,
and a dispatcher that will run no sessions (no cluster) refuses such a
message at once. A child: a session of a task, under its own task only, with no
grant, except for the strongest model (below).

**Limits on what sessions make** (from the review of the build, S4). A task
has at most `sessions.maxChildren` children (10), counting every child it
ever had, cancelled ones too, so that cancelling does not reopen room;
past it a child is refused, for every creator, the owner too (he changes
the setting). An agent has at most `sessions.maxLive` sessions that hold
a pod (5: on the tier pod or held; a suspended session, hot or cold,
holds nothing, so an open task waiting for days takes no place). A task
is never refused for it: it is recorded, and when its first session would
pass the limit (counted in the transaction that makes the session, other
tasks' sessions only, so that a hand-over, which ends one session and
starts the next of the same task, is not held) it waits, `waiting for
room: ...`, with no session; each minute the dispatcher starts such tasks
oldest first while their agent has room, and sets them open. A new
session is on the tier pod from its record, so it holds its place while
its pod starts. A wake for work of a suspended session past the limit is
not started: its attempt fails to start with the reason, and the
dispatcher keeps it pending and tries again. A wake only to compact is
not held: it is one short turn, and its hour does not wait. A task made
of a message keeps the message's id, and its first session is given it
to answer when it starts, however late (only the dispatcher sets it, not
a caller of the API). A child on the strongest model is
within a grant as ADR 0095's hard items are: `hardChildren: N` on the
agent's entry, N children on it in any 24 hours by the agent's sessions,
none unless named; the owner's and his machine's children are not
counted. Past it, a child that names the strongest model is refused, and
one that names no model does not take its parent's (as a child of the same
agent otherwise does) but the agent's own, its `lifecycle.task.created`
saying `model_not_inherited`. A task the dispatcher makes of a message
has a budget of `sessions.messageBudget` weighted tokens (20M) unless the
message gives one. Enforcement of a budget and a deadline when they are
reached (the hand-over, then escalation) is the hand-over's.

**Who acts as a session** (S5). A lifecycle agent's pod is made for one
session and carries its label, so the caller's claim is checked against
it, as a report is: in messaging (`message.Act`, asked of the runner for
an agent under the lifecycle) and so on the tasks API, a pod made for a
session acts as that session only, and a session of the records only from
a pod made for it. A sibling's session id is refused, whether or not that
session has a pod. The pod's labels are read once per pod (by its UID,
which must be the caller's).

### States and transitions

1. **Start.** A task is created; the dispatcher creates the session record
   with an id it chooses (`--session-id`), sets its model and effort, creates the
   session's volume and starts one pod for it. The harness runs the brief.
2. **Idle.** The turn ends. A `Stop` hook is the suspension gate: if the
   harness owns background shells, native subagents are in flight, or
   processes run that are not registered, it blocks the stop and says so:
   wait for them, end them, or register them. At the second refusal they are
   ended, on record.
3. **Hot.** After a grace (90 s) with nothing for the session, its pod ends.
   The volume stays; the transcript is on the volume. Held, instead of hot,
   while registered commands run: the pod stays with no harness.
4. **Wake.** A message, a timer, a child task ending, a registered command
   exiting, a person attaching, or compaction falling due starts a pod on
   the volume and resumes the session by its id, on its model and effort, so
   that its cache is read if the hour has not passed. Events within about
   30 s are given together.
5. **Compaction before the lapse.** At last request plus 50 minutes, a hot
   session whose task is open and whose prompt is 200k tokens or more is
   woken only to compact. The harness's own idle compaction cannot fire once
   its pod is gone.
6. **Cold.** When the account binding has lapsed (65 minutes) and either the
   task is finished or nothing woke the session for 24 hours, its volume is
   copied to the installation's restic repository (the one the backup uses),
   tagged with the session, and deleted. A wake restores it to a new volume
   first, and the session goes to the preferred account.
7. **Archive.** 14 days after the task finished, the cold copy is reduced to
   the transcript and the record; a working directory with anything not
   pushed is kept.
8. **End.** A session ends when its task is finished and its children are
   settled. A session at its second compaction, its budget or its deadline
   writes a hand-over and its task continues in a new session.

### Keeping a task going

The runner looks at open tasks each minute (`Revive`; waiting, escalated
and finished ones are left alone). A task with no session five minutes
after it was made (the dispatcher stopped between recording it and
starting its session) is begun. A session whose first pod never came is
started again (`lifecycle-start/ID/N`) once its last start has ended,
not while it waits for a place. A session whose last turn failed (the
harness or the model's API ended it in error, which the supervisor
reports with the turn's idle; or its pod ended during the turn, which the
reconciler finds) is sent a message from the dispatcher saying so, which
wakes it. Each at most three times, 2, 8 and 32 minutes after the failure
or the try before; 32 minutes after the third, the task is escalated to
the owner, and setting it open again gives it three tries more. A turn
stopped at the plan's usage limit is woken once the limit has reset, when
its words say when (as ADR 0067 sends a message again), and not before. A
turn that ends well clears the count. A compaction's turn that fails is not
counted: the tiers try compaction again themselves.

### The tiers as built

- A session that has ended (its task gone on in a new session) is not
  compacted, and goes cold once its binding lapses, as a finished task's.
- The compaction is a headless turn on the session (`claude -p --resume ID
  /compact`, the runner's wake of kind `compact`). Measured the same night:
  it compacted a suspended 354k-token session in 11 s, 41 minutes after its
  last request, its request reading the whole prefix from the cache; the
  next prompt was about 41k, written to the cache once by the request after.
- Compaction is asked at most once between two wakes for work (a wake to
  compact does not move the last wake), and only while the cache lives: a
  compaction that brings no request before the binding lapses is recorded
  as failed, and the session goes cold as any other. Within that window it
  is tried again: each try is a wake named by the tiers
  (`compact-SESSION-UNIX`, the dispatcher's task
  `lifecycle-compact/SESSION/NAME`), so a wake refused is asked again at
  the next look, one lost to a restart between its record and its
  submission is asked for again under the same name, and a pod that came
  and went with no request (it found the volume held by a wake for work,
  or its harness failed) is followed by another, three in all. A pod for
  a try that is no longer asked for (the compaction done, failed, or a
  later try) is told so at its start and runs no turn. A compaction that
  a wake for work overtook is recorded compacted, saying so.
- A cold copy is read back whole from the store and compared, file by file,
  with the volume before the volume is deleted; the record keeps the
  repository, the snapshot and its size. The copies are snapshots under the
  host name `sessions`, tagged `session=ID`, `copy=NAME` and the tier, so
  the nightly backup's forget never touches them. Without a backup store
  nothing goes cold; compaction still runs.
- A session woken while its copy is being made keeps its volume and the copy
  is abandoned; one woken after the copy and before its volume went is woken
  on that volume. The volume of a session a pod has is neither copied nor
  deleted.
- The archive keeps the transcripts, `record.json` (the session's record and
  its task's) and all that is not pushed: for each repository (a worktree
  too, its `.git` naming the pod's path) with commits on no remote (on a
  branch or a detached HEAD), changes, untracked files or a stash, a git
  bundle of all its refs and HEAD, a patch and a tar of its untracked
  files; and every file in no repository, as it is. It does not keep the
  files a repository ignores: they are build output, caches and a machine's
  settings, credentials among them (`.env`, `.local/`), which are not to be
  kept for months. `ignored.tsv` lists the ignored paths it dropped, with
  their sizes, and the result names their count and bytes; `kept.tsv` says
  why each repository was kept. A directory whose `.git` git cannot read is
  kept whole, since nothing can say what it ignores. The cold copy stays a
  whole copy of the volume until then.
- Reducing reads the session's own repositories, and a session could have
  written anything into a `.git/config` (an fsmonitor, an external diff, a
  filter, hooks, an include), so the archive is three Jobs on a scratch
  volume of its own (`session-ID-scratch-UNIX`, labelled as a session's
  volume), one after the other: `archive-fetch` restores the cold copy
  there and `archive` keeps what was reduced, both from `session-tier` with
  the store's credentials; between them `archive-reduce` runs in a pod of
  its own from the bare template `session-reduce`: an account with no
  annotations and no token, no variable, secret or volume but the scratch,
  none of the labels the egress proxy (`app.kubernetes.io/component:
  agent`) or the store's identity policy (`app: session-tier`) admits, and
  a NetworkPolicy with no rule (`session-reduce-reaches-nothing`) that
  denies it all traffic; no other policy of the chart selects it. The
  dispatcher refuses to run the reduce from a template that is not bare
  (`VolumeJob.Bare`), and the step refuses a credential in its
  environment. Before git reads them, each git directory's config in the
  copy is cut to the keys that name the repository, its layout and
  remotes (not `core.worktree`), and git runs with no system or user
  configuration, `core.fsmonitor=false`, no hooks, no transport, no
  external diff or textconv, and submodules left alone. The keep refuses a
  link in place of what was reduced. The scratch volume goes, with the
  three Jobs, when the archive is kept or fails. Copy and restore run
  nothing of the volume's. What is left: the deny-all policy holds only
  where the cluster enforces NetworkPolicy; in a trial the sandbox's
  policy that lets its pods reach each other selects the reduce's pod too.
- Every restic command a tier Job runs waits for a lock another holds
  (`--retry-lock`, `BACKUP_RETRY_LOCK`, 20 minutes), and the nightly
  backup's forget, prune and check wait for a tier Job's (10 minutes). A
  Job killed mid-copy leaves a lock restic takes as stale after 30 minutes;
  a night that falls in that time fails, and says so.
- A hot session's volume is in no backup for now (decided 2026-12-05): a
  session lost with its volume before it went cold is lost. For the owner:
  whether the nightly backup should copy hot volumes.
- A cold copy forgets the cold copies it replaces (an earlier round's, one
  abandoned for a wake) once it reads back, and an archive forgets all the
  session's other copies; the nightly backup's prune removes their data. A
  wake of an archived session restores the archive: its conversation
  resumes, and its working directories are bundles to be put back.
- A step's Job is named for the step and the time it started
  (`copy-SESSION-UNIX`), so no Job of an earlier step answers for a later
  one; a copy abandoned for a wake has its Job deleted, and the step that
  watches a copy reads the record again under the session's lock, so it
  does not make that Job again. A failed restore refuses the wake, saying
  when it is tried again, for the same backoff.
- Every ten minutes the reconciler sweeps: the volumes labelled
  `lifecycle=session` and the Jobs labelled `lifecycle=volume-job` that no
  session's record names (its volume, a step's volume or Job) and that are
  older than an hour are deleted, each as `lifecycle.session.swept`. That
  takes a volume a first start or a restore made before a crash kept its
  name off the record. The objects are listed before the records are read
  (all of them at once, so a session changing tier is still named), and a
  volume a pod mounts is left. A finished copy's or archive's Job, which
  `agent.keepFinishedSeconds` kept three days, goes an hour after its step
  is recorded, its log with it.
- The reconciler's guards against a step and a wake on one session at once
  are in the dispatcher's process: one replica of the dispatcher, as the
  chart runs it. A second replica needs the record's step taken in the
  database first.
- Each step is a `lifecycle.session.*` event written with the record's
  change, the step in flight kept on the record, so a restart carries it
  on; the Jobs (`session-tier`) are idempotent by the copy's name. A failed
  step is tried again after 15 minutes, doubling to six hours.

### Running shells

Nothing may run past a turn's end unless registered: `dispatcher run --detach
--timeout T -- CMD`. A small supervisor, the pod's first process, owns it,
logs it to a file on the volume and reports its exit, which wakes the
session. Waiting is done by the platform: a time is a timed message; another
agent is a child task. External watches (CI, a pull request, a rollout) are
left for later.

### The pods as built

- **One Job per pod**, made by the dispatcher's starter from the job
  template of the agent's own CronJob (suspended: a lifecycle agent has no
  schedule and is not interactive), as ADR 0040 makes a resumed job's. What
  the template has stays current (image, credentials, proxy, mounts); the
  runner replaces the command with the supervisor (`dispatcher
  supervise`), mounts the session's volume at `/session` in place of the
  shared conversations volume and the shared caches at `/var/cache/agent`,
  sets the pod's deadline (12 h, `podDeadline`) and no retries, and gives
  the model and effort. A session's pod takes `sessions.resources` where
  the agent's entry gives none: a request of 400 MB, the harness and a
  little (280-400 MB idle, about 560 MB in a turn), and a limit of 3 GB
  for the tools a turn runs in the same pod. The shared caches' claim is
  ReadWriteOnce unless `sessions.cache.accessMode` says otherwise, which
  holds the sessions' pods to one node.
- **Their own places.** The sessions' pods are counted in a pool of the
  dispatcher's own (`TaskSpec.Pool`, `dispatch.Config.Pools`): at most
  `sessions.maxRunning` (3) run or start at once, apart from
  `dispatcher.maxRunning`, so a pod that lives for hours (held by a
  registered command, or waiting for its volume) holds no place of the
  installation's other work; admission is given the pool's running tasks
  only (so the usage rules count no session pods among what runs), and the
  reserve of ADR 0059 leaves them alone. Within the pool a
  wake to compact (priority 100) goes ahead of a message's wake (50) and a
  first start (0), as its window is fifteen minutes.
- **The volume** is a PVC `session-ID` (`-2`, `-3` for a later one), its
  layout: `projects/` (the harness's transcripts), `work/` (the working
  directory), `commands/N.log` and `N.exit` (registered commands),
  `supervisor.log`, `last-turn.jsonl`. It is locked (`/session/.lock`) so
  that only one pod works on it. A pod to compact that finds it held ends
  at once, and well (no failed Job; the tiers try again while it is due);
  any other waits for the pod that holds it, fifteen minutes at most (an
  ending pod takes a minute, a compaction's turn seconds), and fails once
  that is over, what it was started for not given. Deleting it first removes the runner's
  ended pods on it, with their Jobs: an ended pod holds a claim.
- **The supervisor** is the pod's first process and its reaper. It runs
  the harness a turn at a time (`claude -p --session-id ID`, then `--resume
  ID`), reports each step to the dispatcher (`POST /v1/lifecycle/report`,
  the pod's agent only, for a session of that agent and a pod labelled for
  it), and, between turns, is the session's listener: what arrives for the
  session wakes a turn in the same pod. It ends the pod after the grace with
  nothing for the session, and holds it while a registered command runs.
- **Every wake is a message to the session**: a timer is a timed message,
  a child's end a message from the dispatcher, a registered command's exit
  one the supervisor sends the session itself. A message for a hot session
  starts a pod (`TASK_LIFECYCLE=wake`); one for a lifecycle agent with no
  session makes a task (`message.lifecycle`), whose session answers it.
  `writtenBy` says who may write to the agent; the pods the tasks of its
  messages run in are bounded by the agent's sessions with a pod
  (`sessions.maxLive`), each task with a default budget; past the limit a
  message's task waits for room, and its sender is told so.
  Messages that arrive within 3 s of each other, up to 30 s after the
  first, are given in one turn.
- **What goes on record of a command line** (a registered command's, in
  its events and the session's record, which an archive's `record.json`
  keeps; the processes the gate saw) is 200 characters at most: a line may
  carry what should not be kept. A registered command's exit tells the
  session the last 20 lines of its output (4 kB at most).
- **The first turn** tells the session how to work with its task:
  `dispatcher task progress`, `state` (waiting, open, escalated),
  `create` for a child and `settle` for each, `show`, and that it must end
  its task, `finish ... done` or `failed`, or escalate it.
- **`dispatcher run`** registers a command: the dispatcher's client, in the
  image already, asks the supervisor at its socket. (The contract said
  `carman run`; nothing an installation runs on a cluster carries the
  project's name, so it is the client's own command.) The gate is the dispatcher's `Stop` hook,
  which asks the supervisor what runs: the harness's background shells (by
  their shell-snapshot command line), native subagents launched to run
  async and not yet notified (from the transcript), and other processes
  that are not registered.
- A pod that ends without saying so (killed, evicted, at its deadline)
  leaves its session at pod or held; a reconciler each minute finds no live
  pod for it and sets it hot, on record.
- **The dispatcher's rights.** It makes the volumes, so its Role in its own
  namespace has `persistentvolumeclaims` get, list, create and delete, and
  Jobs and pods delete (the ended ones on a volume it deletes), when an
  agent says `lifecycle: sessions`, beside what it had (Jobs get, list,
  watch, create; pods get, list; CronJobs get, list). A trial's
  dispatcher has the same in the sandbox (`sandbox.yaml`). That is a new
  right, which the owner grants with the deploy, and it is wide: RBAC
  cannot name objects made later, so it reaches every PVC, pod and Job of
  the namespace, the memory library's volume and the dispatcher's own
  database volume among them. Only the dispatcher's code holds it to its
  own: before each delete it reads the object and refuses one not
  labelled as the runner's (a volume named `session-...` and labelled
  `lifecycle=session` that no live pod mounts; pods and Jobs labelled
  `lifecycle=session` or `volume-job`), and the delete names the uid it
  read, so an object made again under the name is not the one deleted. A
  refusal is recorded (`lifecycle.session.delete.refused`) and the object
  left; the cold step's delete is then dropped. Narrowing it is for later:
  the sessions in a namespace of their own, or an admission policy that
  lets the dispatcher delete only objects with those labels. Until a trial's has it,
  `sessions.volume.madeElsewhere` (a trial's setting, off by default) takes
  a session's volume as made by the trial's check; off, a refused create is
  an error on the session's record.

### Children

A session that needs other work done creates a child task through the
dispatcher. The tree is kept by the dispatcher and shown to the manager at
each wake. A task cannot finish with unsettled children: each is collected,
cancelled or handed to the owner by name. Children draw on the parent's
budget and deadline; depth at most three. A native subagent is for work
that needs the parent's disk, or is short and needed in the same turn.

As built: a top-level task is at depth 1, so a tree is the task, its
children and theirs. A child's budget is at most what its parent has left
(its budget less what its tree used), and its deadline no later than the
parent's. `dispatcher task settle ID collect|cancel|hand` is the parent's
session's or the owner's; collect takes only a finished child; a handed
child goes on, a root of the owner's view. A child that finishes tells its
parent's latest session in a message from the dispatcher, which is the
wake. A finished task with children not settled (cancelled, or failed by
the dispatcher) leaves them to a reconciler that runs each minute and
cancels them, on record, 10 minutes after the parent finished, giving the
owner that time to take one. Who cancels: the owner, his machine, the
parent's session, or whoever created the task (not its own session, which
fails it instead).

**The owner's view** (`carman queue`, `dispatcher task list`): the tasks
as trees, a tree with an escalated, failed or stalled task first; each
task's state, what it waits on, its age, its latest session's tier, its
children finished of all, the tokens of its tree and its progress line
(`dispatcher task progress`). Stalled: not finished nor escalated, and
nothing happened to it (its record, its latest session's request) for two
hours. An agent reads only the tasks it does or made, and the sums in its
view are of those, so it may show less spent than a budget counts. Nobody
emits a `lifecycle.*` event by hand, the owner neither: the records change
only with their events.

### The profile inside the hour

What a session keeps from start to end is what its prompt cache needs: its
model, its effort, and the account it is bound to (the meter keeps that).
The image and the harness's version, flags and MCP servers are the agent's
current ones at each wake, from the agent's CronJob, and are not pinned. Each
pod's are recorded in its `lifecycle.session.pod` event, and the session's
profile keeps what its first start said.

Measured (2026-12-05, haiku, one account): a resumed session moved from
harness 2.1.332 to 2.1.330 read its whole conversation from the cache (a
resume sends the request's recorded shape again). New sessions of one
harness version share about 34k tokens of tools and static system prompt,
whatever their directory or home; each new session writes about 4.5k of its
own. The first new session on another version wrote about 39k (nothing
read), and the next one on that version shared the 34k again. So a new
harness costs about 34k tokens written once per account, and nothing on
resume.

### The switch

`lifecycle: sessions` on an agent's entry; parameters under `sessions:` in
the chart (grace, the compaction point, size and input, the binding's lapse, the
cold and archive ages, volume size and class). An agent without it runs as today.

## Not in this round

Interactive and desk sessions, external watches, continuation sessions for
large cold transcripts, the owner's notifications beyond what exists.

## Consequences

To be written as the slices land.
