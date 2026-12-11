# new-lead-shared-tree: A lifecycle agent's sessions share one work tree: a mirror per repository, a worktree per task, one pnpm store

Status: Proposed (2026-12-10). The owner agreed to it "if it helps the
system scale"; the measurements below say it does. Adds to ADR 0099 (a
session's volume and its tiers), ADR 0119 (a work tree shared by
`workFrom`), ADR 0124 (the caches' bound) and ADR 0128 (shared Go caches).

## Context

A lifecycle agent's session has a volume of its own (ADR 0099), and an
agent that works on a large repository clones it there and installs its
dependencies at each task. On one installation the lead agent, whose
tasks are on a private pnpm monorepo, left 2 to 4.6 GiB per session (41
sessions in 23 hours; the median task 23 minutes): pnpm finds the pod's
home on another file system than the checkout and puts its store at the
root of the session's volume, so each volume holds the repository's
history, a store of every package the install needed, and the
`node_modules` that link into it. A volume leaves the node only after a
cold copy that reads back, and lead-sized copies did not read back within
their deadline; 28 finished lead volumes held 55 GiB of a 189 GiB disk.
The attended director's children share one tree (ADR 0119, ADR 0128) and
leave about 0.05 GiB each.

### Measured first

One lead-like checkout and install of that monorepo, both ways, on one
machine (a pod with two cores, ext4), on 2026-12-10. Lead-like: a cone-mode sparse
checkout of the admin application, the libraries, `config` and `scripts`
(the root's files with them), and `pnpm install --frozen-lockfile
--filter 'APP...' --filter ROOT` (pnpm 10.34.5; the repository keeps a
lockfile per package). Time is wall-clock; CPU is user plus system of the
commands and their children.

Today's way, each session: a partial clone (`--filter=blob:none`) and an
install into a store at the root of the same volume, as pnpm makes it in
the lead's pods, so that the install downloads every package once and
links to it.

Shared way: once, a full bare clone (the mirror); each session, a fetch
of the mirror and a worktree of it, and an install from the store beside
it on the same file system.

| | Disk the session adds | Wall | CPU | New inodes |
|---|---|---|---|---|
| **Today, a session** | **3.59 GiB**: `.git` 0.37, the store 2.34, checkout and `node_modules` 0.88 | **215 s**: clone 71, install 144 | **149 s**: 30 + 119 | about 375,000 |
| Shared, once: the mirror | 3.2 GiB | 504 s | 209 s | |
| Shared, the first session (store empty) | 0.88 GiB, and the store 2.34 GiB | 152 s: worktree 3, install 149 | 146 s | |
| **Shared, each later session** (two runs) | **0.88 GiB** | **64 s, 84 s**: fetch and worktree 5, 4; install 59, 80 | **78 s, 102 s** | about 186,000 |

Today's way ran on the pod's session volume (the node's state disk), the
shared way on the pod's home disk, both virtual disks of one VM; two runs
of the shared install differ by 20 s, which is the noise of a node where
other sessions run. The real lead volumes on that node held 4.3 to 4.8
GiB: their sessions installed more than this one install set, or built.

The 0.88 GiB a later session adds is its sparse checkout and the
directories and symbolic links of its `node_modules` (726,000 entries);
the package files are hard links into the store and take no more room
or inodes. Its session volume then holds only its transcripts and notes
(about 0.05 GiB, as the director's children). So a later session costs
74% less disk (0.93 GiB with its volume, against 3.59) and 61 to 70% less
time (64 to 84 s against 215) than today, and 32 to 48% less CPU, past the
threshold the owner set (half of each), and the more sessions run at
once the more is saved, since the store and the mirror are paid once.

Also measured: two installs at once into one empty store both succeed,
and each is complete (an offline install of each after finds nothing
missing): 235 and 239 s, the store 2.4 GiB as for one install, and
`pnpm store status` finds its packages untouched. pnpm takes its store from `npm_config_store_dir`.

(First, today's way was tried with the store in the pod's home, which
pnpm cannot link from, and every file copied: 11.3 GiB and 296 s for the
same install, an upper bound that no lead pod has, set aside.)

## Decision

### 1. One claim per agent: `sharedWork: SIZE`

On a `lifecycle: sessions` entry, `sharedWork: 40Gi` makes a claim of the
agent's own, `shared-work-NAME`, of `sessions.volume`'s class and
`ReadWriteOnce`, with `helm.sh/resource-policy: keep` (it holds work that
may be pushed nowhere yet: neither an uninstall nor removing the word
deletes it). Every pod of the agent's sessions mounts it at
`/home/agent/work` (the same path everywhere: a worktree records absolute
paths), with `AGENT_SHARED_WORK=/home/agent/work` and
`npm_config_store_dir=/home/agent/work/.pnpm-store`. The render fails on
an entry that is not `lifecycle: sessions` (an interactive agent, a job,
an attended agent, which has `workFrom`) or a size that is not one.

The dispatcher's Job policy (ADR 0099) admits the claim to a session's
Job only where the Job's pod label names that agent; no other agent's
pod, no Job of another kind and not the backup mount it. These rules are
rendered only where an entry names `sharedWork`.

On this installation's single node, local-path makes the claim a
directory of the node's disk, not bounded by its size; the size is what
the claim asks, and the sweep and the trim below are what bound it. On a
cluster of several nodes a local-path volume belongs to one node, and
every pod that mounts it is scheduled there: the agent's sessions then
run on that node or wait for it. A class that gives `ReadWriteMany`
(a network file system) lets them run anywhere; git and pnpm work there,
more slowly, and the locks below are `flock`, which a Linux NFSv4 client
carries to the server. A claim per node is not built.

### 2. The tree, and `dispatcher tree add`

```
~/work/mirrors/NAME.git        a bare clone; the remote's branches under refs/remotes/origin
~/work/mirrors/NAME.git.lock   held while it is cloned, fetched, or a worktree is added or removed
~/work/tasks/TASK/NAME         the task's worktree, on the branch task/TASK
~/work/swept/TASK/             what the sweep kept of the task's worktrees
~/work/.pnpm-store             pnpm's store
```

`dispatcher tree add --task ID URL [--sparse DIR,DIR] [--base BRANCH]`
(`internal/sharedtree`) takes the mirror's lock, clones the mirror if it
is missing (a full bare clone made beside and renamed into place, so a
clone cut off leaves nothing half made) or fetches it with `--prune`,
then finds the task's worktree or makes it: on `task/ID` from the
remote's default branch (or `--base`), not tracking it, sparse if asked.
The mirror's only `refs/heads` are the tasks' branches, so a fetch with
`--prune` never touches one, and `git push origin HEAD:refs/heads/NAME`
from a worktree updates the mirror's `refs/remotes/origin/NAME` for every
session. The worktree is named by the task's id, not the session's: a
woken session, and the session that takes the task over at a hand-over,
find it. A child task is a task of its own and has its own.

A session refreshes its base by running `tree add` again (it fetches
under the lock and finds the worktree) or with `git fetch` in its
worktree (git's own ref locks: a fetch that meets another may fail with
"cannot lock ref" and is run again).

### 3. The sweep

Each session pod's supervisor sweeps a minute after its start and every
hour while it runs (`dispatcher tree sweep` does it by hand), one sweep at
a time of all the pods (a lock file; a second finds it held and does
nothing). For each task under `tasks/`, it takes the task's lock
(`.locks/TASK.lock`, which `tree add` holds too, so that a task is never
added and swept at once; one held is left for the next sweep) and then
asks the dispatcher (a pod of the agent reads its agent's tasks): a task
that is open, finished less than an hour ago (`AGENT_SHARED_WORK_AFTER`,
for the follow-up that comes soon), finished with a session in a pod or
held (a follow-up of a finished task resumes its session, the task left
finished: ADR 0101), unknown to the dispatcher, or not read, is kept. Of
a settled one, each worktree in turn, under its mirror's lock:

- `refs/swept/TASK/NAME` is made to hold its HEAD, so its commits stay in
  the mirror whatever branch it was on, and its branch stays;
- what no remote may keep is kept in `swept/TASK`: a bundle of that
  ref's commits that the default branch does not have (pushed or not: a
  branch pushed, merged by squash and deleted on the remote is in no
  mirror made again), from which a mirror made again gets them back; a
  patch of its uncommitted changes,
  staged or not; and a tar of its untracked files, a repository inside
  it whole. Not the files it ignores: dependencies, build output, a
  machine's settings and credentials (`.env`), as ADR 0099's archive
  leaves them;
- `swept.json` is written with what was kept, and only then is the
  worktree removed (`git worktree remove`); once the last is, the task's
  directory goes.

The keeping and removal of a worktree, once begun, are not cut by the
pod's end (the next task is not begun). What an earlier sweep kept of a
repository and was not put back is never written over: the task's
worktrees then stay, and the sweep says why. A worktree with a
submodule checked out is not swept either, and the sweep says why: the
submodule's commits and changes are in its own repository, which neither
the bundle nor the patch holds, and git will not remove such a worktree;
its task's session pushes it and removes it by hand. A directory in
`tasks/TASK` that is not a worktree of a mirror is kept whole, as a tar
of its own name. What was kept, the branch and the ref go after 90 days
(`AGENT_SHARED_WORK_KEEP`, the archive's age, ADR 0100), under the
task's lock and unless the task's worktree is back; the lock's file
stays (an empty file a task), as another may be waiting on it. Nothing is pushed: a sweep does not publish a
session's work; pushing is the session's.

The sweep's git runs on worktrees other sessions of the same agent made,
with no hooks, no fsmonitor, no external diff or textconv. They are the
same principal (one account, the same tools), and every session already
reads the mirror's configuration; ADR 0099's archive runs its git in a
pod of its own because a session's volume may hold anything and the
archive's pod holds the store's credentials, which a session's pod does
not.

**A woken session whose worktree was swept** runs `tree add` as at its
first turn and gets it back where it was: at the HEAD it had, on its
branch if the branch is still there (detached, and said, if the branch
moved since), the commits fetched back from the bundle if the mirror lost
them, the patch applied and the untracked files put back, a line for
each. What was kept is removed only once all of it is back; a restore
that fails leaves it, and says so, as does `tree add` while it is there;
one that succeeds removes the ref too, the worktree's HEAD holding the
commits now.
A tar kept whole is named, not unpacked. The session installs again (from
the store, about a minute); its ignored files are gone.

A mirror is of one repository: `tree add` refuses another address whose
last element names the same mirror (two owners' repositories of one
name), and nothing that begins with a dash reaches git as an option.

### 4. The store

pnpm's store is content-addressed and written through temporary files
renamed into place; pnpm documents it as shared by many projects, and
two installs at once on an empty store were tried (above). The store is
in the home and in no work tree, so it is one of ADR 0124's caches:
where `agent.caches.bound` is set (8Gi on this installation) every pod's
supervisor trims it to the bound, oldest first, never a file a worktree
links to (more than one link) nor one used within `agent.caches.keep`.
The files of swept worktrees' packages drop to one link and become
trimmable. Two pods do not trim it at once (the trim's lock), but a trim
in one pod does not see another pod's install (its "a pnpm process runs"
check is the pod's): a file it removes as another pod's install is about
to link it makes that install fetch the package again, as ADR 0124 tried
with pnpm 10. Go's caches are not moved here; ADR 0128's are the
director's.

### 5. The session's lifecycle

- A session's volume holds its transcripts, its notes and its commands'
  output. It goes cold small and quickly, and its cold copy reads back
  within its deadline.
- Its worktree is on the claim, not its volume: kept while its task is
  open, whatever tier the session is on (hot, cold, archived), and for an
  hour after it finishes; then swept. The cold copy and the archive of
  the session have none of it (ADR 0099's archive finds no repository on
  the volume).
- The claim is in no backup. An open task's worktree is as exposed as a
  hot volume is today (ADR 0099: hot volumes are not copied); what the
  sweep keeps stays on the node. Today a session idle for a day went cold
  and its volume, checkout included, was copied off the node; now its
  unpushed work stays on the node while the task is open. The lead
  pushes its branch early (its skill says so), which covers it.

### 6. The lead's skill

The installation's `leading-a-task` is the installation's to change.
Proposed, a section "Working in the shared tree":

> Where your agent has a shared work tree (`$AGENT_SHARED_WORK` is set),
> work there, not in `/session/work`:
>
> - Make your task's worktree with `dispatcher tree add --task TASK_ID
>   URL --sparse DIR,DIR` (the directories you need; the root's files come
>   with them). It prints the worktree's path,
>   `~/work/tasks/TASK_ID/NAME`, on the branch `task/TASK_ID`. Run it
>   again at the start of every turn that follows a wake: it finds the
>   worktree, fetches, and puts back what a sweep kept if the worktree was
>   swept.
> - Install there with `pnpm install --frozen-lockfile --prefer-offline`
>   and your filter (`--filter 'APP...' --filter ROOT`). The store is
>   shared (`npm_config_store_dir`): a package another session installed
>   is linked, not downloaded. Never set another store, and never run
>   `pnpm store prune`: other sessions' worktrees use it.
> - Push your branch (`git push origin HEAD:refs/heads/BRANCH`) as soon as
>   it has a commit worth keeping, and before you finish. An hour after
>   your task finishes its worktree is removed; what is not pushed is kept
>   on the node only.
> - Stay in your own worktree. Do not change the repository's
>   configuration (`git config` without `--worktree`), run `git gc`, or
>   remove branches or worktrees: the mirror is every session's.
> - Keep `/session/work` for your plan and notes.

## Capacity

At today's rate (1.8 sessions an hour, in bursts of five, tasks open up to
a day), with the numbers above:

- **Each session:** its volume about 0.05 GiB (5Gi asked); its worktree
  0.88 GiB on the claim while its task is open and an hour after.
- **The claim:** the mirror 3.3 GiB, growing with the repository's
  history; the store 2.3 GiB for one install set, up to the trim's bound
  (8 GiB) of files no worktree links to, plus those linked; the
  worktrees: at the median task (23 minutes, plus the hour), 1.8 × 1.4 ≈
  3 at once, 2.6 GiB; a burst of five on top, 7 or 8, 7 GiB; every task
  of a day left open, 1.8 × 24 ≈ 43, 38 GiB. What the sweep keeps is the
  size of the unpushed changes, small.
- So **40Gi** holds the mirror, a store at its bound and the worktrees of
  a heavy day (3.3 + 8 + 26 GiB at 30 open tasks), and the typical load
  uses about 15 GiB; 60Gi holds every task of a day left open. The
  bound is the sweep and the trim, not the claim (local-path does not
  enforce it).
- **Against today:** 41 sessions in 23 hours left 2 to 4.6 GiB each,
  about 160 GiB a day before cold copies took them away, and 55 GiB were
  still on the node from finished sessions. With the shared tree a day's
  41 sessions add about 2 GiB of volumes, and the claim stays between 10
  and 40 GiB. Inodes, 77% used on that disk, gain 186,000 per open
  worktree instead of about 375,000 per session.

## Consequences

- A lead session starts working about two minutes sooner (215 s
  against 64 to 84 s), and the
  node's disk no longer fills from finished lead sessions.
- One session can damage another's work: the worktrees and the mirror are
  one principal's, as the director's children's are (ADR 0119). The skill
  asks a session to stay in its worktree.
- A first session on a new claim clones the mirror (8 minutes for this
  repository's full history) while it holds the lock; a second session
  waits for it (up to ten minutes) rather than cloning too.
- Nothing is pushed for a session; unpushed work of an open task, and what
  the sweep kept, are on the node only.
- The lead's skill is the installation's: the wording above is a
  proposal, and until it is taken the lead works as before. The values of
  the installation are the owner's: `sharedWork: 40Gi` on the lead's entry
  turns it on.

## Checks

- `internal/sharedtree`: a mirror and a task's worktree made, found again;
  a sparse worktree; names, options and another repository of a name
  refused; five tasks' worktrees asked for at once on no mirror make one
  clone; the sweep removes only settled tasks' worktrees (open, recent,
  live, unknown and unreadable kept), keeps a bundle, a patch and the
  untracked files (a repository inside whole) and not the ignored, and a
  woken task gets them back; the commits come back from the bundle when
  the mirror is made again, a branch pushed and then deleted on the
  remote too; a detached HEAD comes back detached with its changes; an earlier keeping not put back is never written over; with
  two repositories, the first's record is written though the second
  fails; what is not a worktree is kept whole and survives the wake; what
  was kept and the branch go after Keep, the remote's branches stay, and
  never while the task's lock is held; a worktree with a submodule is not
  swept; a second sweep does nothing. These came of the slice's two
  reviews, which found the restore, a second sweep, the forgetting of a
  task being woken and submodules losing work.
- `cmd/dispatcher`: a task's state as the sweep reads it, and the
  dispatcher's not found, an error and a task answered.
- `internal/chartcheck`: the claim, its mounts and environment for the
  entry with `sharedWork` only; the words refused amiss; the Job policy's
  claim rule and that it renders nothing of it without the word.
- Not tried on a cluster: the claim's mount in a real session pod, the
  supervisor's sweep against the dispatcher, the Job policy on a server.
