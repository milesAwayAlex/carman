# new-build-slots: Heavy commands take one of a few build slots of their node, held by the dispatcher as leases

Status: Proposed (2026-12-10). The owner asked for it built, "so that it
is controlled" ("this sounds hard to control, but a good idea"). Ships in
mode `record`: counted and recorded, nothing waits, until the owner turns
it on (section 6). Adds to ADR 0099 (session pods), ADR 0034 (standing
pods), ADR 0123 (wrappers first on PATH) and ADR 0124 (the node's disk).
Revised after its review (two musts, nine shoulds; section 8).

## Context

In one installation, a single node of 6 vCPUs and about 20 GiB runs the
platform's services, standing agents' pods and up to ten session pods.
Measured there on one night:

- a harness at work takes 0.2 to 0.65 GiB and little CPU; a heavy command
  it runs (a monorepo's type check or test suite, a Go build of the
  platform cold) takes 1 to 8 GiB and up to two cores for minutes;
- four such commands at once, in four lead pods, loaded the node to 27 on
  6 vCPUs: probes timed out and the dispatcher's API was slow; seven pods
  were killed at their memory limit (3Gi, then 8Gi), each taking its whole
  session with it (a container's OOM kill ends the group);
- two heavy commands at two cores and about 4 GiB each leave 0.7 core and
  4.5 GiB for everything else; a third does not fit.

The bounds that kept a command from taking the pod with it
(`NODE_OPTIONS=--max-old-space-size=3072`, one workspace at a time) were
left to a skill, which each session had to remember, and nothing counted
heavy commands across pods. What is wanted: no heavy command runs
unslotted by accident, a dead pod never holds a slot, and waits and holds
are on record. And, since a mistake here slows every agent's work, the
owner's own sessions among them: the slots must not make the overload
they are for worse (a stampede when the dispatcher is slow), and the
owner must be able to judge them, and turn them off, without a deploy.

## Decision

### 1. Slots, per node, held by the dispatcher

`agent.buildSlots.count` (2 as shipped; 0: none) heavy commands run at
once on each node. The dispatcher holds them as **leases** in its database
(table `build_slots`, migration 6), each grant, give and lapse written with
its event in one transaction, as the lifecycle's records are:

- an agent's pod asks for a slot (`POST /v1/slots`) by its own token (the
  shared agent token, the owner and his machine take none) with what the
  command is, the harness's session, and the node it is on (`AGENT_NODE`,
  from the pod's `spec.nodeName`); a free slot is given at once,
  otherwise the lease waits, first asked first given;
- a waiter asks again every 3 seconds; a holder renews its lease six times
  in its life (`agent.buildSlots.lease`, 90s: every 15s). **A renewal, and
  a waiter's asking again, is one `UPDATE` of its own row and one read**,
  outside the dispatcher's write lock (the `meta` row every other write
  takes); the lock is taken only to ask, give, grant, record or let go,
  and a renewal takes it only when the read shows something of that to
  do (a lease to let go of, a free slot and a waiter to give it to, a
  long hold to record). Measured on Postgres with two holders and eight
  waiters: 2.8 renewals a second (8/3s + 2/15s), each one row's write and
  a read of about half a millisecond, none under the lock; before, each
  of the 4.1 a second (8/2s + 2/15s) was a write transaction queued
  behind every event and task the dispatcher writes. A renewal goes
  through while another transaction holds the lock (a test holds it);
- **a slot goes only to a waiter heard from lately**: one that asked
  within three polls (9s). A waiter whose process went without a word (a
  SIGKILL) is passed over for the next that still asks, and leaves the
  line when its lease lapses; a slot is never handed to a dead waiter, to
  idle until that lease runs out;
- a lease that is not renewed within its life **lapses**, counted only
  while the dispatcher was heard from: a killed pod's slot is free within
  90 seconds. **A lease is not lost to the dispatcher's own outage**: the
  dispatcher notes when calls reach it, and after a gap of more than two
  renewals (30s: it was down, restarting, or out of reach), or when its
  process starts, no lease lapses for a lease's life. A holder whose
  command still runs renews into nothing during the outage and keeps its
  slot after; a waiter keeps its place. Just after such a gap, a waiter
  first in line that has not asked again yet holds those behind it for a
  few polls, so that the first to ask after the outage is not the first
  given. (A holder's own pod cut off from the dispatcher while others
  reach it is not an outage: its lease lapses as a dead pod's would.) A
  lease is let go of by whichever call comes next, which waiters make
  every three seconds; nothing else needs to run;
- **a hold past `agent.buildSlots.maxHold` (2h) is recorded and shown,
  not taken back**: a command whose wrapper still renews (its process
  lives) keeps its slot, its hold is recorded once (`slot.overheld`), the
  wrapper says so on stderr, and `dispatcher slots` and `carman top` mark
  it. Taking the slot back would make the node's heavy commands one more,
  the overload the slots are for, without stopping anything; a hung
  command is the owner's to see and end;
- when its command ends, the holder gives the slot back (`POST
  /v1/slots/{id}/give`, with the exit code), and the next waiter heard
  from lately has it.

Only the pod that holds a lease renews or gives it. Slots are counted per
node, so that a second machine adds its own; the node is the pod's word,
which is enough: anything in a pod can run the real command without the
wrapper anyway, and the slots are against accidents, not against an
agent's intent.

What is recorded (the subject is the lease): `slot.taken` (who: agent,
pod, session; what; node; `waited_ms` from asking; in mode record
`running`, how many heavy commands ran on its node with it), `slot.given`
(`held_ms`, `exit`, `waited_ms`, and in mode record `would_wait_ms`),
`slot.left` (a waiter interrupted and not run again within the minute its
place was kept, `waited_ms`), `slot.lapsed` (`state`, `held_ms` or
`waited_ms`, `why`), `slot.overheld` (`held_ms`), `slot.unslotted` (a
heavy command that ran without a slot, `ran_ms` and why, said by its
wrapper afterwards) and `slot.mode` (the owner's mode, and who set it).
`slot.` is reserved to the dispatcher: an agent cannot write it through
the log's door. A renewal writes the lease's row and no event, so the log
holds one event per grant and one per end, not one per renewal.

The slots survive a restart of the dispatcher: they are rows, and a
holder renews against the new process as against the old.

### 2. A wrapper in the agent image, first on PATH

The image carries `build-slot` (`/usr/local/lib/agent-slot/build-slot`)
and links to it under each name a heavy command is run by: `go`, `npm`,
`npx`, `pnpm`, `pnpx`, `yarn`, `turbo`, `tsc`, `jest`, `vitest`, in
`/usr/local/lib/agent-slot/bin`. Where the installation keeps slots
(`AGENT_BUILD_SLOTS`, the count, given to every agent's pod: a job, a
lifecycle agent's template and so every session Job, a standing pod),
`agent-env` puts that directory first on PATH, ahead of the tool cache's
wrappers (ADR 0123), each time it is sourced. The wrapper finds the next
command of its name on PATH (not itself) and hands both to `dispatcher
slot run`, which:

- runs a command that is **not heavy** at once, by `exec`: the cost is a
  shell and a Go program's start (about 20 ms, more with a long PATH);
- for a **heavy** one, takes a slot (waiting, and saying on stderr for
  what, how many are ahead and who holds the slots, at once and then once
  a minute), runs the command with the slot in its environment
  (`BUILD_SLOT`, `BUILD_SLOT_PID`), renews the lease while it runs,
  passes on the signals it is sent, gives the slot back with the exit
  code and exits with the command's code;
- runs the command under a **guard**: a second process of its own program
  (`dispatcher`, as `build-slot-guard`), started with the kernel's
  parent-death signal (`Pdeathsig`, from a thread kept for the purpose),
  which starts the command, passes on what the wrapper passes it, and
  reaps for everything under it (`PR_SET_CHILD_SUBREAPER`). **A wrapper
  killed with SIGKILL** (a harness's, `timeout -s KILL`), which cannot
  pass the signal on, takes its command with it: the guard is told (or
  sees its parent change within a second), sends SIGTERM to every process
  under it, SIGKILL ten seconds later, and gives the slot back at once
  (`slot.given` with why). A SIGKILL to the whole group kills all three
  as before. The command stays in the wrapper's process group, so a
  terminal's ^C and a group's signal reach it as they did;
- applies **the bounds** to a heavy command, which the skill no longer
  needs to: `NODE_OPTIONS`'s `--max-old-space-size` set to
  `agent.buildSlots.nodeHeapMiB` (3072) where the environment sets none,
  or a size that is not one (said); **a higher size the environment sets
  is left as it is and said on stderr** (a project that needs 6 GiB for
  its type check is not made to fail; the slot still counts it);
  `npm_config_workspace_concurrency=1` and
  `pnpm_config_workspace_concurrency=1` unless set (pnpm's recursive runs
  one package at a time), and `--concurrency=1` on turbo's line unless it
  says how many. Every Node process the command starts inherits the
  heap's bound.

`scripts/test.sh`, the platform's own checks, takes a slot for its whole
run itself (`dispatcher slot run --always`), before it clears the
environment; the `go test` and `go vet` it runs are part of it.

The tool cache's wrapper (ADR 0123) of a name that is also wrapped here
comes after this one on PATH; it skips this one when it looks for the
image's command, so that the two never hand a command back and forth (a
tool with no current version yet would otherwise loop).

### 3. What is heavy

Matched by the command's name and its arguments (`slots.Match`), so that
the record says what ran (`pnpm run typecheck`, `go test ./...`), never the
whole line:

- `go test`, `go build`, `go vet` and `go install` of **any package or
  pattern**, or none (the package in the directory): one package compiles
  its whole tree of dependencies cold, 1 to 8 GiB (`go build
  ./cmd/dispatcher`), and telling a warm cache from a cold one is not the
  wrapper's to guess. Not `-n` (it only prints), nor `go run`, `go
  generate`, `go list`, `go env`, `go version`, `go mod`. A single `go
  test -run X ./pkg` with a warm cache is slotted too, and pays a wait
  when the slots are full: the price of not guessing;
- `tsc`, unless it watches (`--watch`, `-w`) or only says something
  (`--version`, `--help`, `--init`, `--showConfig`);
- `jest` and `vitest` running tests, unless they watch, list or only say
  something (`vitest watch`, `dev`, `list`; `--watch`, `--watchAll`,
  `--listTests`);
- `turbo` running tasks that build, check or test (`turbo run build`,
  `turbo lint`), not its other commands (`daemon`, `prune`, `watch`, ...)
  nor a task that develops (`dev`);
- npm, pnpm and yarn running such a **script** (`run`, the script by its
  name alone, `test`, the recursive and workspace forms) or such a
  **command** (`exec`, `dlx`, `npx`, or `pnpm tsc`). A script's name is
  split into **whole words** at `:`, `-`, `_` and `.`: it is heavy when
  its part before a colon is one of build, test, tests, typecheck,
  type-check, check-types, types, tsc, lint, eslint, jest, vitest, check,
  ci, verify, validate, e2e, coverage, compile (`test:unit`,
  `e2e:serve-docs`), or its first word is build, test, lint, typecheck or
  compile (`build-all`, `build:dev`, `build:development`); never when a
  word is `watch` (`build:watch`, `watch:build`) or its first word is
  dev, develop, serve, start or preview (`dev:api`, `start:prod`), nor a
  line that asks it to watch (`pnpm test --watch`, `npm test --
  --watch`). (Before the review, a substring matched: `test:device`,
  `lint:devtools`, `test:restart` and `build:dev` were light.)
  Installing (`install`, `add`, `ci` of npm) is not heavy: it is bound
  by the network and the disk, and a slot would hold builds behind
  downloads. `vitest` with no command watches where it has a terminal; a
  harness's commands have none.

**One command, one slot.** A heavy command's children are part of it: a
script that runs tsc, a turbo that runs eight packages' lints, a
`scripts/test.sh` that runs `go test` are each one slot. The wrapper
inside a slotted command sees `BUILD_SLOT_PID`, the wrapper that holds the
slot, alive, and runs the command at once: **nested calls never wait for
a slot their own parent holds**, so they cannot deadlock. A heavy
command that runs without a slot (below) is marked the same way
(`BUILD_SLOT=none`): what it runs inside asks for no slot either, and
`scripts/test.sh` run so does not start itself again. (Most do not
even reach the wrapper: npm, pnpm and yarn put the package's
`node_modules/.bin` first on PATH for a script.) A process that outlives
the command that held the slot (a daemon it started) finds the holder
gone, and takes a slot of its own for its next heavy command.

**What escapes**, and is left so: a command run by its path
(`./node_modules/.bin/tsc`, `node node_modules/typescript/bin/tsc`), Node
itself (the harness is a Node program: wrapping `node` would put every
harness start through the wrapper), other tools run through a package
runner (`pnpm exec next build`, `vite build`, `storybook build`,
`playwright test`, `eslint` by name; a script that runs them is matched
by its own name), `make` and other build tools, a command run in a shell
that did not source `agent-env` (`env -i`, `nix develop` putting its own
Go first: the platform's `scripts/test.sh` takes its slot itself), and
sessions on the owner's machine (no wrapper there). These are what a
session would have to do on purpose, or are left to the scripts' names;
the skill still says to use the package's scripts.

### 4. When the dispatcher does not answer, or answers slowly

The wrapper **never blocks forever**, and **never stampedes**:

- **a first ask that has had no answer at all** (no connection, a server
  error, no reply) for `agent.buildSlots.unreachable` (30s) runs the
  command without a slot, with the bounds, said on stderr and told to
  the dispatcher afterwards if it can (`slot.unslotted`): there may be no
  dispatcher;
- **a command that has its place in the line waits through an outage**:
  once the dispatcher has answered, its silence (server errors, refused
  connections, timeouts, 429 too many requests) is waited through, the
  command keeping its place (the dispatcher keeps it too, section 1),
  asking again from 2s doubled to 30s apart, each wait jittered by a
  fifth so that waiters do not ask in step, and said once a minute. Only
  after `agent.buildSlots.outage` (10 minutes) without an answer does it
  run without a slot, and then **one at a time by its place**: the
  command with n waiters ahead of it runs n minutes after the first,
  give or take a jittered half minute. If the dispatcher answers
  meanwhile, it goes on as before;
- **a slow answer is not a failure**: an ask is waited for a minute once
  the dispatcher has answered (a first ask, for what is left of its 30s);
- **429 is asked again**, not a refusal; other refusals (no pod's token)
  run the command at once, said; a dispatcher that keeps no slots, or has
  them off, or an older one, runs it at once and says nothing.

The case this is for: the node at load 27, the dispatcher's API slow or
restarting, two holders and six waiters. Before the review all six ran
after 30s, eight heavy commands; now they wait, the holders keep their
slots, and only a dispatcher gone for ten minutes lets them run, a
minute apart.

While a slot is held, a renewal that fails is tried again at the next
turn (each waited for a minute); a lease found lapsed is said once, and
the command goes on.

### 5. A wait longer than a tool call

A harness stops a foreground command after its tool's time (two minutes
by default, ten at most); a session that runs the same command again
would go to the end of the line, and behind two long test suites always
be the newest. So:

- the wrapper says, as it starts to wait, that the wait may outlast the
  tool call and to **run the command in the background** if so, and that
  its place is kept;
- **a waiter stopped while it waits keeps its place for a minute**
  (60s): the wrapper gives the lease back with
  `keep`, the dispatcher marks it left (no slot is given to it, it counts
  ahead of nobody), and the same command (`what`) of the same session and
  pod asked again within the minute has its place back, said ("in the
  place it had kept"). Not run again, it leaves the line, recorded
  (`slot.left`). The same holds for a waiter killed without a word,
  whose lease the same command of the same session takes back once it
  has not asked for three polls.

### 6. A mode, at run time: off, record, on

`agent.buildSlots.mode` is the installation's mode (`record` as shipped);
the owner sets his at run time with `dispatcher slots mode
off|record|on`, and takes it away with `default` (`POST /v1/slots/mode`,
the owner's alone, recorded as `slot.mode`). The dispatcher keeps it in
its database (`build_slot_settings`) and reads it at each ask (kept for
three seconds): **no deploy, no restart of the dispatcher or of any
agent's pod**.

- `on`: as above, a heavy command waits for its slot;
- `record`: every heavy command is given a lease that holds at once, and
  runs at once, with the bounds and the guard, and nothing said. The
  dispatcher notes the leases that held its node's slots when it asked;
  if they were as many as the slots, it would have waited for enough of
  them to end, and when they have, how long that took is kept, and
  recorded at its end (`slot.given`'s `would_wait_ms`; `at_least` where
  its command ended first). This is an estimate (a real wait would have
  moved later commands), good enough to judge by;
- `off`: every ask is refused as "no slots": every command runs at once,
  as if the wrapper were not there, and nothing is counted.

Why `record` first: the owner's word was "this sounds hard to control, but
a good idea". In record mode nothing in anyone's session waits; after a
day or two `dispatcher slots` says, day by day, how many heavy commands
ran, how long they would have waited, and how long the longest held, and
the owner turns them on (or off) by that.

### 7. Seeing them

`dispatcher slots` (any agent's pod, the owner) says the mode and whose it
is, lists each lease (held or waiting, by whom: agent, session, pod; for
what, on which node, for how long; marked past the longest hold, stopped
with its place kept, or in mode record), and **a line a day** (UTC, the
last 7, `--days N`; `GET /v1/slots/summary`): how many heavy commands ran
in a slot, how many waited (in mode record, would have), the waits' p50,
p95 and longest, how many ran without a slot, the longest hold, and how
many held past the longest hold, lapsed or gave up waiting. `--recent N`
adds the last grants with their waits, lapses, long holds and runs
without a slot (from the log: the owner and the log's readers).
`dispatcher status` prints the list, and `carman top`'s cluster pane the
holders and waiters, the mode where it is not on, and a long hold.

### 8. The review, and what is left

The review of the first version (two musts, nine shoulds, eight nits) is
answered above: the stampede when the dispatcher is slow or restarting
(section 4), the command left running by a killed wrapper and the lease
lost to an outage (sections 1 and 2), the write lock taken by every poll
(section 1, measured), a slot given to a dead waiter (section 1), the
wait longer than a tool call (section 5), the hold past maxHold (section
1), Go's packages and the scripts' words (section 3), a heap lowered
(section 2), the summary (section 7) and the mode (section 6). Of the
nits, the wrapper's shell compares its own directory by name before it
resolves one (fewer forks per call), and a command that is there but may
not be run exits 126, not 127. Left, as small and unlikely, or for
later:

- the wrapper resolves the next command on PATH at each call (a few
  forks per PATH entry ahead of it); a cache per name would save them;
- a SIGINT sent to the wrapper by another process, while its stdin is a
  terminal, is not passed on (it is taken for the terminal's ^C, which the
  command had already);
- `BUILD_SLOT_PID` is checked by pid alone: a daemon started under a slot
  whose holder is gone and whose pid is reused runs its later heavy
  commands as nested, unslotted; and a tool that keeps PATH but drops the
  environment (`env -i PATH=$PATH`, a tmux server started earlier) makes
  a nested call ask for a second slot, which with two such parents
  holding both waits until one ends;
- a pod may ask any number of leases (no cap per pod): the slots are
  against accidents;
- a first ask stopped in flight leaves a lease the wrapper does not know;
  it is passed over once it stops asking (section 1) and lapses;
- what a lease says of its command (`what`, at most 120 characters) is
  readable by whoever reads the slots: a script's name goes there;
- whether newer npm warns on `npm_config_workspace_concurrency` (it is
  pnpm's setting; npm 10 here says nothing), and that pnpm reads
  `pnpm_config_workspace_concurrency`, are to be checked on the image's
  npm and pnpm before turning the slots on; a project's `.npmrc`
  `workspace-concurrency=` loses to the environment.

## Consequences

- In mode `on`, at most two heavy commands run at once on the node,
  whichever pods they are in; a third waits, said in its session with how
  to wait. A lead with many subagents in one pod gets no more than any
  other pod: one slot per heavy command. In mode `record`, as shipped,
  nothing waits and the waits are recorded.
- A dead pod's slot is free within 90 seconds of the dispatcher being
  heard from; a killed wrapper's at once. The dispatcher's outage frees
  nothing and starts nothing: waiters keep their places for ten minutes.
- A hung command keeps its slot past the longest hold; it is recorded and
  shown, for the owner to end.
- Every session's heavy commands run within the heap's bound (where their
  environment sets none) and one workspace at a time, whether or not the
  session read its skill.
- Waits are on record and summed by day: the data for turning the slots
  on, changing the count, or the machine.
- Each wrapped command costs about 20 ms more to start; a light one is
  `exec`ed, so its process, exit code and signals are its own. A heavy one
  runs under the guard, one more small process.
- A renewal is a row's write outside the lock: about 3 a second with ten
  heavy commands on the node.
- The dispatcher's schema moves to version 6: an older dispatcher build
  refuses to start on it (the rule of its migrations). The migration's
  number clashes with another slice's 6: whichever merges second
  renumbers.

## Alternatives considered

- **A semaphore in each pod** (flock on a file): bounds one pod, not the
  node, which is what was overloaded.
- **Kubernetes' own scheduling** (a heavy command as a Job with a
  resource request): the right shape for a pool of build machines later,
  but the command needs the session's work tree and tools, and a Job per
  type check costs a pod's start and a copy of the tree.
- **A lock held by an open connection** (Postgres advisory lock per slot,
  a long poll): frees a dead pod's slot at once, but holds a database
  connection per waiter and holder and ties the slots to one dispatcher
  process; a lease is soon enough.
- **Leases in the dispatcher's memory**: a restart would forget who holds
  the slots, and the brief wants the waits on record anyway.
- **Matching by wrapping `node`**: catches a command run by its path, but
  puts every Node process, the harness among them, through the wrapper.
- **Failing open after 30s whatever the state** (the first version): runs
  every waiter at once exactly when the dispatcher is slowest, which is
  when the node is overloaded.
- **Taking the slot back at maxHold** (the first version) or killing the
  command then: the first makes the node's heavy commands one more, the
  second ends a legitimate long suite; recording and showing the hold
  leaves the choice to the owner.
- **A long poll for waiters**: fewer asks, but a request held per waiter
  and the dispatcher's own wake-up machinery for one table; a row's write
  every three seconds is cheap once it takes no lock.
- **The mode as a value only**: a change would need a deploy, and agents'
  standing pods keep the old environment until they restart.
