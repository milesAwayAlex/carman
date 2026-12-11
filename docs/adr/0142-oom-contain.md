# 0142: A memory kill takes one process, and the session is told which and what to do

Status: Proposed (2026-12-10); revised after its review (0 musts, 7
shoulds, 7 nits) and its re-review (0 musts, 1 should, 7 nits; section
"The review"). The platform's part of containing a kill
for memory; the node's part (the kubelet's `singleProcessOOMKill`) is the
owner's machine's. Adds to ADR 0099 (session pods), ADR 0132 (pod usage)
and ADR 0133 (build slots); the other half of ADR 0140.

## Context

A session's pod has one container, and in it the supervisor, the harness
and every command the session runs. When a command passes the
container's memory limit, the kernel's OOM killer runs in the container's
cgroup. On a node whose kubelet leaves `memory.oom.group` set on each
container (cgroup v2, Kubernetes 1.28 and later, until
`singleProcessOOMKill: true`), the kernel kills every process of the
container with it: the type check that overran, and the harness, the
supervisor and the session's turn. The pod ends `OOMKilled`; the
dispatcher wakes the session later (ADR 0140 now tells it that its pod
was killed for memory, at what limit, and escalates the third such kill
of a task). This record is the other half: the pod is not killed whole,
and the session, still at work, is told which process was.

In one installation, eight such kills in two days went to two sessions,
one of them five times in two hours: each woken without being told,
each running the same whole-repository check again.

`scripts/check-oom.sh` tried it on that installation's node on
2026-12-10 (k3s 1.36): a 256Mi pod whose shell starts a child that
allocates past the limit ends whole, `OOMKilled` (exit 137), the shell
with its child. The node kills the group.

## Decision

1. **The node kills the one process** (the owner's machine). The kubelet's
   `singleProcessOOMKill: true` (Kubernetes 1.32 and later; on k3s a
   drop-in in `/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/`, then a
   restart; pods made after take it). `memory.oom.group` is then not set,
   and the kernel kills the process with the most memory in the
   container: the type check, not the harness. The chart cannot set it;
   `scripts/check-oom.sh CONTEXT` checks it.

2. **The supervisor watches the container's memory.events.** Every 5 s it
   reads `/sys/fs/cgroup/memory.events` (the container's own cgroup, with
   the pod's cgroup namespace) and samples the five processes with the
   most resident memory (`/proc/N/statm`; the command line of those five
   only). When `oom_kill` rises, it:
   - reports `lifecycle.session.oom` to the dispatcher: the kills, the
     counts, the limit (`memory.max`), the peak (`memory.peak`, where the
     kernel has it), the last sample with those gone since marked (the
     first gone is most likely the one killed: the kernel kills the
     largest), and whether a turn ran;
   - tells the session, as a message to itself (the path a registered
     command's exit takes: between tool calls in a turn, a wake when
     idle), that a process was killed for memory, which, why (the pod at
     its limit; or the node out of memory, where the pod's peak stayed
     below 90% of its limit: the kernel's global OOM killer counts in
     `oom_kill` too), and what to do: not run it again as it was, but
     narrow it (the affected projects), bound it (a heap of half the
     pod's limit, one workspace, fewer workers), or leave the
     whole-repository check to CI; and if the work cannot fit in the pod,
     say so in its task.
   The command lines of the sample go to the dispatcher's log and the
   session: one that holds what looks like a credential (`secret.Find`)
   is kept as its program only.
   Kills within a minute of the last told are told together, once, with
   their count; each is on record at once. A kill found before the pod's
   own report (during its set-up) is held until that report is taken,
   since one before it would be refused as another pod's. As the pod
   ends, kills held for the gap are told and tells under way are waited
   for, within the end's deadline shared with the reports; a kill found
   after is not told, and is on record if its report is sent before the
   pod ends. A set-up that fails before the pod's report says the kills
   held in its failure's reason.
   The command lines of the sample withhold, besides what `secret.Find`
   knows, a value after `--password`, `--token`, `--secret` and the like,
   and `-u USER:PASSWORD`. Where `memory.oom.group` is 1
   at the pod's start the watcher does not run (a kill ends it with the
   pod) and the supervisor's log says why; where there is no cgroup v2
   memory controller, likewise.

3. **The build-slot wrapper says it on stderr.** In mode `on`, where the
   wrapper stands between the command and its caller, a command that
   failed while the container's `oom_kill` rose has one line more on
   stderr: where it ended by signal 9 (or 137, as a shell says it),
   `build slot: CMD was killed for memory: the pod reached its memory
   limit of L (its peak so far P); oom_kill A to B. Do not run it again
   as it was: ...`; where it ended otherwise (a package manager or task
   runner says its child's kill with a code of its own: pnpm and npm 1,
   make 2), as a possibility, since `oom_kill` counts every process of
   the pod (a registered command beside it, an MCP server): `CMD failed
   while the kernel killed a process of this pod for memory: ...; the
   pod's supervisor says which. If it was one of this command's, do not
   run it again as it was: ...`. The session reads it as part of the command's output, before the
   supervisor's message reaches it. In mode `record` and `off` the command
   replaces the wrapper (exec) and nothing is said.

4. **The check.** `scripts/check-oom.sh CONTEXT [NAMESPACE]` makes the
   256Mi pod in a namespace one may make pods and exec into (an agent's
   sandbox), and passes when the child is killed, the shell is alive, and
   `memory.events` says `oom_kill 1` and `oom_group_kill 0`; it fails
   saying the node lacks `singleProcessOOMKill` when the container ended
   whole `OOMKilled`, with the reason and code when it ended otherwise
   (an image that cannot start), and with the waiting reason when the
   container never ran (an image not pulled, a pod not scheduled). `--local` checks its own reading against a stand-in for kubectl
   (in `scripts/test.sh`).

## Capacity

The watcher's cost per pod, measured with the benchmark
(`go test -bench Check ./internal/dispatch/memwatch`, 2 vCPUs, arm64): one
read of `memory.events` and one sample of `/proc` takes about 0.1 ms with
10 processes in the container and 1.6 ms with 160. At one read every 5 s
that is 0.002% to 0.03% of one core per pod; a session's pod usually runs
20 to 60 processes. No memory to speak of (five processes kept). Ten
session pods: well under a thousandth of a core.

The interval bounds what the sample can say: a process that starts and is
killed within 5 s is not in it ("not one the watcher had seen"). A heavy
command that reaches gigabytes takes longer than that to grow.

## Consequences

- With the node setting, a memory overrun costs one command, not the
  session: its turn goes on, reads "Killed" with the wrapper's line, and
  is told by the supervisor what to do.
- Without it, nothing changes at run time (the watcher does not run);
  the check says so at deploy.
- A container may be left running after losing a child, which is what is
  wanted for a session's pod. A process that the kernel picks other than
  the command (the harness, if it were the largest) is told the same way;
  the turn that loses its harness fails as before and is woken (Revive).
- A node pressure eviction (the node, not the pod, out of memory) is not
  this: the kubelet evicts a whole pod, which this does not change. The
  kernel's global OOM killer, where the node runs out before the kubelet
  evicts, kills one process in some pod; that pod's watcher sees it and
  says the node ran out, not the pod.
- `memory.peak` is the container's high-water mark over its life: after
  the pod once came near its limit, a later kill by the node's global OOM
  killer is told as the pod's limit. That errs toward the pod, which
  asks the session for the same care.
- Which process was killed is the watcher's inference (the largest of
  the last sample that is gone since); one small beside the limit is said
  possibly to have ended on its own.
- The PASS path of `scripts/check-oom.sh` has not been seen on a real
  node yet (the node it was tried on group-kills), and the stand-in's
  answer for it is a guess: once the setting is on, its output replaces
  the stand-in's.

## The review

Of `a0cb0be`, by a second session: no musts; the shoulds, all taken:
a tell under way at the pod's end was not waited for, and a kill found
after the flush was lost (S1); a kill before the pod's own report was
refused (S2); a package manager's failure was not said (S3); the heap
advised was a fixed 3 GiB whatever the limit (S4); a global OOM kill was
told as the pod's limit (S5); any end of the trial's container was read
as the missing setting (S6); the supervisor's package was not in the race
run, and tests were missing for S1 and S2 (S7). Of the nits: the
comments say why `oom_kill` and not `oom` is read (N1), a missing
`oom_group_kill` is said as absent (N2), a small process gone is said
possibly to have ended on its own (N3), one that ended between its
reads is dropped (N4), `BUILD_SLOT_CGROUP` is said to be for the tests
(N5), the end's two waits share one deadline (N6), and credentials are
kept out of the sampled command lines (N7).

Of `1efa1161`, by a third session: no musts; all of the above found fixed,
and no race, double or lost tell or deadlock in the state of the kills.
Its should, taken: the wrapper's wider condition said "most likely one of
its own" of a command that may have failed on its own while another
process of the pod was killed; it now says it as a possibility and points
to the supervisor's message. Its nits taken: a failed set-up says the
kills held (N1), the peak's life is noted (N2), the line's two asides are
one (N3), "on record only" is said as it holds (N4), more argument forms
of a credential are withheld (N5), a container that never ran is said as
it is (N6), and the flush racing the gap's timer is tested (N7).

## Alternatives considered

- **A guard that kills at 90% of the limit.** The kernel's single-process
  kill done worse: polling, a race with the allocation, and a second
  rule for which process. Only for a cluster whose kubelet cannot be set.
- **A warning before the limit.** The session is blocked in the tool call
  that is using the memory; a warning reaches it after the kill.
- **inotify on memory.events** instead of polling. A kill would be seen
  at once and polling only the sample would remain; the sample is what
  costs, so the saving is small, and the poll is simpler to reason about.
