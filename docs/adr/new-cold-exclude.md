# new-cold-exclude: A cold copy leaves installed dependencies out

Status: Proposed (2026-12-10). Amends ADR 0099's consequence that a cold
session comes back whole: it comes back without the directories
`sessions.coldExclude` names, and is told to install them again.

## Context

On 2026-12-10 the node running the installation had 19 GiB free and lost
4 to 9 GiB an hour; the kubelet evicts at 9.4 GiB. The disk's analysis
(task t1210-2053-d051941b) found 28 finished lead sessions' volumes on
the node holding 55.4 GiB, each 2 to 4.6 GiB, of which installed
JavaScript dependencies (`node_modules` in each package of a checkout,
the pnpm store at the volume's root) were 3.2 to 3.6 GiB in the largest.
A finished session's volume leaves the node only once its cold copy
(ADR 0099) is kept, read back and compared. The read-back by `restic
dump` was the immediate fault (it fetched each blob in a request of its
own, and could not read back tens of thousands of files within the Job's
hour; now a `restic restore`), but the number of files and bytes a copy
moves twice is mostly those dependencies: a lead volume's own work (its
checkout, transcripts and notes) is about a gigabyte.

Installed dependencies are what an install makes again from the
checkout's lockfile and the registry; they are not the session's work.
The archive (ADR 0099) already drops them where a repository ignores
them, as most do; it kept one in no repository, or not ignored, whole.

## Decision

- `sessions.coldExclude` (default `[node_modules, .pnpm-store]`) names
  directories, by name at any depth. A cold copy keeps each such
  directory empty and leaves out what it holds (`restic backup --exclude
  NAME/*`); the manifest the read-back is compared with skips their
  contents the same way. The snapshot is tagged `excluded=NAME:NAME`, so
  that a later try, or a restore, does as the copy did whatever the
  values say then. Names only: the chart refuses a path, and so does
  session-tier.
- A restore removes those empty directories (an empty `node_modules`
  reads as installed to a check that only looks for the directory) and
  writes `cold-copy-left-out.txt` at the volume's root: a comment naming
  the rule, then each path left out, relative to the root. The archive's
  first step does the same to the cold copy it reduces, so that the file
  is in the archive (which keeps no empty directory, and whose list of
  ignored files comes from git, which does not list an empty one) and a
  session woken from it is told too.
- The next turn the woken session runs (its pod's first, whatever woke
  it) is told that its volume came back without them, which ones, and to
  run its install again before it builds, tests or runs anything there;
  the file is marked told once that turn has run (not if the harness
  failed to start it), so that it is said once. A resumed session's
  words for a cold restore say the same.
- A cold copy says in its Job's log how many such directories it left
  out, and their files and bytes, so that a size that surprises can be
  seen.
- An empty `sessions.coldExclude` copies volumes whole, as before.

## Consequences

- A woken session pays an install (with pnpm, a fetch from the registry
  or a warm store elsewhere) where it would have found its dependencies.
  A lead task that is woken after going cold is the rare case: the
  median lead task lasts 23 minutes and goes cold 65 minutes after its
  last request.
- A cold copy of a lead volume moves about a gigabyte instead of four to
  five, and tens of thousands of files fewer; the read-back's scratch
  room on the root disk is the same smaller size.
- What an excluded directory held is not in the store at all: a session
  that kept work there (a patched dependency, a vendored package edited
  in place) loses it when it goes cold. A patch belongs in the
  checkout (pnpm's `patchedDependencies`, `patch-package`), which is kept.
- The volumes already on the node are copied with the rule from the
  first copy after the deploy; nothing else changes them.
