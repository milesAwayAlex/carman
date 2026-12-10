# new-go-cache: An attended agent that shares a standing agent's work tree keeps Go's caches there, so that its children build warm

Status: Proposed (2026-12-10). Adds to ADR 0119 (the work tree shared by
`workFrom`) and ADR 0124 (the caches' bound). The owner asked for it, if
simple.

## Context

An attended agent with `workFrom: AGENT` (ADR 0119) runs each of its
children in a pod of its own, which mounts the standing agent's `~/work`
at the same path. Each pod's home is new, so Go's build cache
(`~/.cache/go-build`) and module cache (`~/go/pkg/mod`) are empty at
every start. Measured on one installation for the platform's own
repository (build, vet and compile the tests): 133 CPU-seconds cold, 14
to 18 warm, with 253 MB of build cache and 50 MB of modules. A child
that builds pays the cold figure each time its pod starts, on a node
whose CPU was the resource short.

`sessions.cache` (ADR 0099) would give the sessions a shared cache, but it
is one directory for every lifecycle agent with all tools: an agent with
less reach and one with more would compile from one another's cache.

## Decision

The entry names Go's two caches under the shared tree, in its `env`:

```yaml
env:
  GOCACHE: /home/agent/work/.cache/go-build
  GOMODCACHE: /home/agent/work/.cache/go-mod
```

The conversation and every child take them (a child runs from the
entry's template). Go makes the directories at the first build. This is
values only; the chart and the trim are as they were. What was checked:

- **Builds at once.** Go documents its build cache as safe for many
  processes of one machine at once (operating system file locks; at worst
  work done twice, never a corrupt cache), not for a network file
  system; its module cache takes a lock per module version while it
  downloads. The pods sharing the tree are on one node (the claim is
  `ReadWriteOnce`, ADR 0119) and the volume is a local file system.
  Tried: three cold builds of `cmd/cmem` at once on one build cache and
  one module cache all succeeded with identical binaries; a build after
  them with `GODEBUG=gocacheverify=1` (each cached result checked against
  a fresh one) passed, as did `go mod verify`; a warm build took 1.0 s.
- **Who else reaches it.** Only what already reaches the tree: the
  standing agent's own pod, and the sessions of the entries whose
  `workFrom` names it, which the Job policy alone admits (ADR 0119); the
  backup mounts the home read-only and copies only the paths
  `backup.sessionPaths` names. No other agent and no sandbox pod mounts
  the claim. A cache another principal could write would let it put
  compiled code into a build; here the principals are the ones that can
  already write the checkouts, hooks and scripts the builds run (ADR
  0119, "Auto mode is no boundary here").
- **The trim.** ADR 0124's trim takes a cache within the home that is not
  in a work tree (a directory with `.git` between it and the home).
  `~/work` holds the checkouts but is not one, so `GOCACHE` there is taken
  as it is set, and the supervisor of each of the agent's session pods
  trims it to `agent.caches.bound` at its start and every
  `agent.caches.every` (the entry's env is the pod's, which the
  supervisor reads). A pass holds the cache's lock, so pods do not trim
  it at once. A `GOCACHE` inside a checkout is still not followed. The
  standing agent's own pod does not take it: its `GOCACHE` is its own.
- **The module cache** is not trimmed (ADR 0124): it grows by the modules
  the repositories in the tree require (50 MB for the platform's). Its
  files and directories are read-only, as Go makes them: removing it
  takes `go clean -modcache` with `GOMODCACHE` set, or a `chmod -R u+w`
  first, not `rm -rf` alone.

## Consequences

- A child that builds what an earlier pod built takes the warm figure:
  about two CPU-minutes saved per cold start for the platform's
  repository, and tests of unchanged packages are cached results.
- The cache stays on the standing agent's home claim between pods, up to
  the bound (and a quarter over it between passes), where the pods' own
  homes held a copy each only while they ran. The disk watch of ADR 0124
  sees it as it sees the rest of the claim.
- Nothing is shared with other agents; the lead and the owner's
  conversations still build cold. A cache per agent for every lifecycle
  agent would need the chart to mount one per agent; that is ADR 0099's
  later work, not this.
- Deployed together with `fsGroupChangePolicy: OnRootMismatch` (merged
  with ADR 0125's slice): without it, the kubelet changes the group of every file of
  a volume it mounts with an `fsGroup`, and a cache of many small files
  on the standing home would lengthen every start of the pods that mount
  it.

## Checks

- `internal/cachetrim`: a Go cache beside the checkouts of a shared tree
  is found by its setting and trimmed oldest first, the checkouts and the
  module cache beside it untouched; one named inside a checkout, or not
  named, is not taken.
- `internal/chartcheck`: an attended entry with `workFrom` whose env names
  the two caches has them in its pods' container environment beside the
  caches' bound; the standing agent's pod does not.
