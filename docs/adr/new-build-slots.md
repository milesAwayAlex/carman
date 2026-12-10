# new-build-slots: Heavy commands take one of a few build slots of their node, held by the dispatcher as leases

Status: Proposed (2026-12-10). The owner asked for it built, "so that it
is controlled". Adds to ADR 0099 (session pods), ADR 0034 (standing pods),
ADR 0123 (wrappers first on PATH) and ADR 0124 (the node's disk).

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
are on record.

## Decision

### 1. Slots, per node, held by the dispatcher

`agent.buildSlots.count` (2 as shipped; 0: none) heavy commands run at
once on each node. The dispatcher holds them as **leases** in its database
(table `build_slots`, migration 6), each written with its event in one
transaction, as the lifecycle's records are:

- an agent's pod asks for a slot (`POST /v1/slots`) by its own token (the
  shared agent token, the owner and his machine take none) with what the
  command is and the node it is on (`AGENT_NODE`, from the pod's
  `spec.nodeName`); a free slot is given at once, otherwise the lease
  waits, first asked first given;
- a waiter asks again every 2 seconds; a holder renews its lease three
  times in its life (`agent.buildSlots.lease`, 45s: every 15s); a lease
  that is not renewed within its life **lapses**: a killed pod's slot is
  free within 45 seconds, and a waiter that stopped asking leaves the
  line. A lease is let go of by whichever call comes next (a waiter's
  ask, a renewal, a give), which waiters make every two seconds; nothing
  else needs to run;
- a lease is never held past `agent.buildSlots.maxHold` (2h): a command
  that hangs or watches gives its slot back by force, and goes on without
  one, told so;
- when its command ends, the holder gives the slot back (`POST
  /v1/slots/{id}/give`, with the exit code), and the next waiter has it.

Only the pod that holds a lease renews or gives it. Slots are counted per
node, so that a second machine adds its own; the node is the pod's word,
which is enough: anything in a pod can run the real command without the
wrapper anyway, and the slots are against accidents, not against an
agent's intent.

What is recorded (the subject is the lease): `slot.taken` (who: agent,
pod, session; what; node; `waited_ms` from asking), `slot.given`
(`held_ms`, `exit`), `slot.left` (a waiter interrupted, `waited_ms`),
`slot.lapsed` (`state`, `held_ms` or `waited_ms`, `why`: not renewed, or
held past the longest hold), and `slot.unslotted` (a heavy command that
ran without a slot, `ran_ms` and why, said by its wrapper afterwards).
`slot.` is reserved to the dispatcher: an agent cannot write it through
the log's door. A heartbeat writes the lease's row and no event, so the
log holds one event per grant and one per end, not one per renewal.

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
  shell and a Go program's start (about 20 ms);
- for a **heavy** one, takes a slot (waiting, and saying on stderr for
  what, how many are ahead and who holds the slots, once a minute), runs
  the command as its child with the slot in its environment
  (`BUILD_SLOT`, `BUILD_SLOT_PID`), renews the lease while it runs,
  passes on the signals it is sent, gives the slot back with the exit
  code and exits with the command's code;
- applies **the bounds** to a heavy command, which the skill no longer
  needs to: `NODE_OPTIONS`'s `--max-old-space-size` held to
  `agent.buildSlots.nodeHeapMiB` (3072) unless set lower,
  `npm_config_workspace_concurrency=1` and
  `pnpm_config_workspace_concurrency=1` unless set (pnpm's recursive
  runs one package at a time), and `--concurrency=1` on turbo's line
  unless it says how many. Every Node process the command starts
  inherits the heap's bound.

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

- `go test`, `go build`, `go vet`, `go install` of a **tree** (a package
  pattern with `...`); one package is not heavy;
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
  **command** (`exec`, `dlx`, `npx`, or `pnpm tsc`). A script is heavy
  when its name, its part before a colon (`test:unit`) or its first word
  (`build-all`) is one of build, test, typecheck, type-check, check-types,
  types, tsc, lint, eslint, jest, vitest, check, ci, verify, validate,
  e2e, coverage, compile; never one whose name says watch, dev, serve or
  start, nor a line that asks it to watch (`pnpm test --watch`, `npm test
  -- --watch`). Installing (`install`, `add`, `ci` of npm) is not heavy:
  it is bound by the network and the disk, and a slot would hold builds
  behind downloads. `vitest` with no command watches where it has a
  terminal; a harness's commands have none, and `maxHold` bounds the
  rest.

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
harness start through the wrapper), `make` and other build tools, a
command run in a shell that did not source `agent-env` (`env -i`,
`nix develop` putting its own Go first: the platform's `scripts/test.sh`
takes its slot itself), sessions on the owner's machine (no wrapper
there), and Go tests of one package (light by the rule above). These are
what a session would have to do on purpose or are not heavy; the skill
still says to use the package's scripts.

### 4. When the dispatcher does not answer

The wrapper **never blocks forever** on the dispatcher: when it cannot
reach it (or it answers with a server error) for
`agent.buildSlots.unreachable` (30s), counted from the first failure,
the command runs without a slot, with the bounds, and the wrapper says so
on stderr; after the command it tells the dispatcher, if it can then
(`slot.unslotted`). A refusal (no slots kept, no pod's token, a
dispatcher older than the slots, or one whose database is not yet at the
slots' schema) runs the command at once, said. While a
slot is held, a renewal that fails is tried again at the next turn; a
lease found lapsed or taken back is said once, and the command goes on.
A wait for a slot that the dispatcher answers lasts as long as the
holders hold: bounded by `maxHold`, and by each holder's command.

### 5. Seeing them

`dispatcher slots` (any agent's pod, the owner) lists each lease: held or
waiting, by whom (agent, session, pod), for what, on which node, for how
long; `--recent N` adds the last grants with their waits, lapses and runs
without a slot (from the log: the owner and the log's readers).
`dispatcher status` prints the same list, and `carman top`'s cluster pane
the holders and waiters.

## Consequences

- At most two heavy commands run at once on the node, whichever pods they
  are in; a third waits, said in its session. A lead with many subagents
  in one pod gets no more than any other pod: one slot per heavy command.
- A dead pod's slot is free within 45 seconds; a hung command's within
  `maxHold`.
- Every session's heavy commands run within the heap's bound and one
  workspace at a time, whether or not the session read its skill.
- Waits are on record: how often heavy commands wait, and how long, is
  read from `slot.taken`'s `waited_ms`, the data for changing the count
  or the machine.
- Each wrapped command costs about 20 ms more to start; a light one is
  `exec`ed, so its process, exit code and signals are its own.
- The dispatcher's schema moves to version 6: an older dispatcher build
  refuses to start on it (the rule of its migrations).
- Not checked here: that pnpm reads the workspace concurrency from
  `npm_config_workspace_concurrency` / `pnpm_config_workspace_concurrency`
  (its documented way of taking settings from the environment); a pod's
  first recursive run shows it.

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
  process; a lease of 45s is soon enough.
- **Leases in the dispatcher's memory**: a restart would forget who holds
  the slots, and the brief wants the waits on record anyway.
- **Matching by wrapping `node`**: catches a command run by its path, but
  puts every Node process, the harness among them, through the wrapper.
