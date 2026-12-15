# new-sandbox-in-pod: Codex's sandbox in a pod: what it lacks is not a user namespace

Status: Proposed (2026-12-14). An experiment and its answer: no pod of an
installation changes, and nothing in the chart. Slice A7 of ADR 0148;
builds on ADR 0147 (its sixth answer) and on decision 9 of ADR 0148.

## Context

Codex's automatic review of commands needs its own sandbox, and the
sandbox does not start in an agent's pod (ADR 0147: "No permissions to
create a new namespace"). Decision 9 of ADR 0148 therefore refuses an
entry whose effective mode is `auto` on a Codex tier, unless its owner
releases that tier to bypass, and left one thing to try: whether a pod
with a user namespace of its own (`hostUsers: false`) and the least
bubblewrap needs would start it.

## What was tried

`scripts/check-codex-sandbox.sh CONTEXT`, on a local k3s 1.36 (one node,
arm64, kernel 6.18), in an agent's sandbox namespace, which enforces the
Pod Security level `baseline`; Codex CLI 0.177.4 as ADR 0147 pins it. The
check takes the pod of a trial's agent as the chart makes it (a user that
is not root, every capability dropped, no new privileges, the runtime's
default seccomp profile) and makes it again with each setting below and
no other. In each, `codex sandbox` runs one command as a turn's command
would be run, with no model asked and no sign-in in the trial.

| The pod | The sandbox |
|---|---|
| As the platform makes it | Does not start: bubblewrap may make no namespace |
| With a user namespace of its own | Does not start, the same |
| With a user namespace and `/proc` unmasked | Does not start, the same |
| With no seccomp profile | Starts; sees the pod's processes in `/proc` |
| With a user namespace and no profile | Starts, the same |
| With a user namespace, `/proc` unmasked and no profile | Starts, with a `/proc` of its own |

Not tried, because the namespace's admission refuses the pod: a profile
named `Unconfined`, and `CAP_SYS_ADMIN` added. Not tried, because it is a
file on the node and not a setting of a pod: a profile of the node's own
(`Localhost`; the kubelet looked for it under `/var/lib/kubelet/seccomp`).
A pod that names no profile passes `baseline` and, on a kubelet that is
not told to give the default to such pods, runs with none.

## What was answered

1. **A user namespace of the pod's own is not what the sandbox lacks.**
   Such a pod starts on this cluster, and bubblewrap fails in it as it
   does without. What refuses is the runtime's default seccomp profile:
   to a container with no capability it refuses `unshare` whatever is
   asked of it (a call that changes nothing, `unshare(0)`, is refused
   under the profile and answered without it), and the kernel's own rule
   for making a user namespace is never reached.
2. **With no profile it starts, and holds.** Every capability is still
   dropped, the user is still not root, and no new privileges still
   holds. Under Codex's read-only policy a write in the working directory
   is refused; under `workspace-write`, which the automatic review runs
   commands under, a write in the working directory is done and one
   beside it refused; a socket cannot be opened, where the pod itself
   opens one.
3. **`/proc` is where the pod's user namespace counts.** In a pod whose
   `/proc` is masked, as every pod's is, the sandbox cannot mount one of
   its own and goes on with the pod's: the command sees the pod's
   processes, and what a process of the same user may read of them.
   Kubernetes unmasks `/proc` only for a pod with a user namespace of its
   own; there the sandbox has its own and sees only itself.
4. **The least is five calls.** In a pod with no profile, the default
   profile's rules were laid by hand as a filter
   (`deploy/codex-trial/codex-seccomp`, from the names in
   `deploy/codex-trial/seccomp-default`), and gave the pod's own failure
   word for word. With five calls more the sandbox starts: `unshare`,
   `clone` with the flags that make a namespace, `mount`, `umount2` and
   `pivot_root`. With any one of them left out it does not. What
   `CAP_SYS_ADMIN` would add to the profile is not enough: `pivot_root`
   is in no rule of it.
5. **Not answered.** The filter was the trial's own program, not a
   profile the kubelet loaded; the rules are containerd 2.2.0's, and the
   node's own release could not be read from the namespace. The
   automatic review itself was not run: it asks a model, and waits on the
   stand-in's second API (slice A4 of ADR 0148).

## Decision

1. **Decision 9's refusal stands.** A pod as the platform makes it does
   not start the sandbox, so an entry whose effective mode is `auto` does
   not start on a Codex tier unless its owner releases that tier
   (`permissionModeFor`). The owner's word on the day of this record, as
   the directing session relayed it, is that bypass is fine on Codex for
   now; the release is his to set in his installation's definition.
2. **No pod gives up its seccomp profile.** A pod with no profile is the
   one setting found that a namespace at `baseline` admits and that
   starts the sandbox. It is not offered: every process of the pod, the
   harness and the agent's free shell included, would lose the whole
   filter so that one program's children gain a narrower one.
3. **What would give auto mode on Codex is a profile of the node's own,
   and it is not built here.** The default profile with the five calls
   more, named by the pods of entries on a Codex tier whose effective
   mode is `auto` and by no other pod, with a user namespace of the
   pod's own and `/proc` unmasked. Three things stand before it. The
   file has to be on every node, which is an act on the cluster's nodes
   and outside what the chart or a trial may do (on a cluster of one's
   own, a file under the kubelet's directory; on a managed one, a
   DaemonSet that may write the node's disk, or an operator made for
   it). The five calls are what the default profile closes to keep a
   container's processes from making user namespaces and mounting in
   them, which is a part of the kernel that a pod's processes otherwise
   do not reach; the pod's own user namespace is the mitigation, and
   whether it is enough is the owner's to weigh. And `/proc` unmasked is
   refused by a namespace at the level `restricted`. It is a slice of
   its own, at the owner's word, with a hard-tier review of the pod's
   settings; its first step is the profile loaded by a kubelet, and its
   check is the one ADR 0148 names (a turn against the stand-in under
   automatic review that refuses a scripted act).
4. **The matrix.** The parts of `check-lead-tasks.sh` (part 9 and
   `model`), `check-attended.sh` (`model`) and `check-attended-director.sh`
   that try auto mode are `n/a` on Codex, with this record as the
   reason, until a record gives auto mode there.
   `scripts/check-codex-sandbox.sh` joins the checks that are Codex's
   only: it fails where the sandbox starts in a pod as the platform
   makes it, which is when this record is to be read again.

## What others do

SURVEY

## A host with nested virtualization

NESTED

## Alternatives considered

- **`seccompProfile: Unconfined`, or `CAP_SYS_ADMIN` in a pod with a
  user namespace of its own.** Both need a namespace that admits them
  (the level `privileged`), the first is the pod with no profile said
  aloud, and the second does not start the sandbox by the profile's
  rules as they were laid here.
- **Codex's older Landlock mode.** ADR 0147 found that this release
  refuses to restrict the file system without bubblewrap.
- **A reviewer of the platform's own behind the managed hook.** ADR 0148
  weighed it and put it after this experiment; it stays there, behind a
  profile of the node's own, which is the smaller thing to build.
- **Running the experiment's pods by a setting of the chart**
  (`agent.hostUsers`, a profile's name). A value that is there can be
  set; the check makes its own pods from the trial's, and the chart
  offers nothing that an answer of "not built" would then have to take
  back.
