# new-sandbox-volumes: The sandbox's pods mount only the volume types of the restricted level

Status: Proposed (2026-12-08). Adds to ADR 0037 (the sandbox) and ADR
0054 (a trial runs there).

## Context

Agents create pods, Deployments, StatefulSets, ReplicaSets, Jobs and
CronJobs in their sandbox (ADR 0037). The namespace enforces the
`baseline` pod security level, which refuses host namespaces, privileged
containers and `hostPath` volumes, and says nothing else about volumes.
Every other in-tree type is allowed, `nfs`, `iscsi`, `rbd`, `cephfs`,
`glusterfs`, `fc` and `flexVolume` among them. The node mounts those
itself, as root, through a node-side volume driver, before any container
starts. A flaw in such a driver (a path a FlexVolume driver does not
sanitise, a mount option it passes on) is then a way from a pod spec to
the node, which the sandbox exists to keep agents and the code they run
away from. An `nfs` volume is also a connection from the node, which the
sandbox's network policy and the egress proxy never see.

The installation's own namespace is already held for the dispatcher's
Jobs, by the volume allowlist of its Job policy (ADR 0099). Nobody's
pods in the sandbox are.

Nothing that runs in the sandbox needs these types. Every trial
(`scripts/trial.sh`: the chart under the trial values, with agents, the
egress proxy, the session lifecycle, the stream benchmark's kept
conversations) and every pod a `check-*.sh` script or the session runner
puts there mounts configMap, secret, emptyDir, projected or
persistentVolumeClaim volumes. `hostPath`, which agents' own pods may
have (`agent.hostPaths`, the shared folder of ADR 0098), is only ever in
the installation's namespace.

## Decision

1. **A pod in the sandbox mounts only the volume types the `restricted`
   level allows**: configMap, secret, emptyDir, projected, downwardAPI,
   persistentVolumeClaim, ephemeral and csi. ValidatingAdmissionPolicies
   (Kubernetes 1.30 or later) refuse anything else, with the name of
   each volume that is not allowed. There is one policy for each place a
   pod spec sits: pods (created), the template of Deployments,
   StatefulSets, DaemonSets, ReplicaSets and Jobs (created or changed),
   and a CronJob's job template. The policy on pods is what holds; the
   ones on templates refuse the workload itself, so whoever makes it is
   told, rather than its controller failing to make pods in silence.
2. **They look at everyone's requests in that namespace and nowhere
   else**, bound by the namespace's name, which the cluster sets. A
   controller making pods there is held as an agent is. Cluster-scoped,
   they are named for the namespace (`sandbox-volumes-PART-NAMESPACE`).
3. **`baseline` stays enforced.** The rest of `restricted` (a non-root
   user, a seccomp profile, no capabilities) would refuse images that
   agents run as they come, such as a database's. The namespace the
   chart makes says `restricted` as a warning to whoever creates a pod
   and in the audit log, and enforces only `baseline` and the volume
   types.
4. **`agent.sandbox.volumePolicy`, on unless said.** It is off where
   whoever deploys may not make cluster-scoped objects (as
   `sessions.deletePolicy` is), and then `baseline` alone holds the
   sandbox. A trial makes no policy of its own: it runs in the sandbox
   and is held by the installation's.

## Consequences

- A pod spec in the sandbox can no longer ask the node to mount a
  network or block device, or to run a FlexVolume driver.
- `csi` and `ephemeral` are allowed as `restricted` allows them. What
  they mount is decided by the CSI drivers and storage classes the
  cluster has, which are the installation's to choose, not the agents'.
  A claim binds only to what a storage class provisions or an
  administrator made: agents cannot make PersistentVolumes. A cluster
  that installs a driver mounting the network the node's way has opened
  that way again.
- An agent that needs another type is refused, with the reason, at the
  workload it made. That would be a change to this record, not a value.
- Creating a pod that is not `restricted` gives a warning. The scripts
  that create pods there read only whether the command succeeded.
- `scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]` tries it on a
  cluster where the chart is deployed, all as server dry runs. A trial
  cannot try it before a deploy: a trial may not make cluster-scoped
  objects.
