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
sandbox's network policy and the egress proxy never see. A claim reaches
the same drivers another way, binding a PersistentVolume an
administrator made, whatever its type, if it is free: by naming it
(`spec.volumeName`), by a selector on its labels, or by asking for no
class (`storageClassName: ""`), which binds only volumes made by hand.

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
   DaemonSets, ReplicaSets and Jobs (created or changed), that of
   StatefulSets, and a CronJob's job template. The policy on pods is what holds; the
   ones on templates refuse the workload itself, so whoever makes it is
   told, rather than its controller failing to make pods in silence.
2. **A claim in the sandbox names no volume, has no selector and asks
   for a class.** A fifth policy refuses a PersistentVolumeClaim made
   with `spec.volumeName`, with `spec.selector`, or with no
   `storageClassName` or an empty one, whoever makes it: an agent, or the
   controller that makes an ephemeral volume's claim or a StatefulSet's
   from its template, so those are held too. A claim that names no class
   is given the cluster's default before admission looks at it, so it
   passes where the cluster has a default class and is refused where it
   has none. With `agent.sandbox.storageClasses` listing classes, a
   claim's must be one of them (empty, as shipped, is any). The pod
   policies, and the StatefulSet policy for its claim templates, refuse
   the same in a template, so that whoever made the workload is told; a
   template may leave the class out, as the default is given only to the
   claim. Changing the volume or the class a claim names is left to the
   control plane, which binds a claim to the volume provisioned for it
   and gives a class to a claim made before there was a default:
   `system:kube-controller-manager`, or
   `system:serviceaccount:kube-system:persistent-volume-binder` where the
   controller manager uses an account per controller. Agents act as
   neither.
3. **They look at everyone's requests in that namespace and nowhere
   else**, bound by the namespace's name, which the cluster sets. A
   controller making pods there is held as an agent is. Cluster-scoped,
   they are named for the namespace (`sandbox-volumes-PART-NAMESPACE`).
4. **`baseline` stays enforced.** The rest of `restricted` (a non-root
   user, a seccomp profile, no capabilities) would refuse images that
   agents run as they come, such as a database's. The namespace the
   chart makes says `restricted` as a warning to whoever creates a pod
   and in the audit log, and enforces only `baseline` and the volume
   types.
5. **`agent.sandbox.volumePolicy`, on unless said.** It is off where
   whoever deploys may not make cluster-scoped objects (as
   `sessions.deletePolicy` is), and then `baseline` alone holds the
   sandbox. A trial makes no policy of its own: it runs in the sandbox
   and is held by the installation's.
6. **The sandbox is never the installation's namespace.** The chart
   refuses to render with `agent.sandbox.namespace` the release's own:
   the policies would hold the installation's pods (agents' `hostPath`
   volumes among them), and the agents' Role would be over everything
   there.

## Consequences

- A pod spec in the sandbox can no longer ask the node to mount a
  network or block device, or to run a FlexVolume driver.
- `csi`, `ephemeral` and claims are allowed as `restricted` allows
  them. What they mount is decided by the CSI drivers and storage
  classes the cluster has, which stay the installation's to choose, not
  the agents'. Agents cannot make PersistentVolumes, and their claims
  cannot name one, select one, or ask for the hand-made ones.
- What remains: a volume that is `Available` in a class the sandbox's
  claims may ask for can still be bound by such a claim, as the binder
  matches any free volume of the claim's class and size before it
  provisions. A volume an administrator makes by hand is therefore
  pre-bound to its claim (`claimRef`) or kept in a class of its own that
  `agent.sandbox.storageClasses` leaves out. A cluster that installs a
  driver or a class that mounts the network the node's way has opened
  that way again.
- A claim made by a controller and refused leaves its pod pending, the
  reason in the controller's events; for an ephemeral volume the pod
  itself is refused first.
- An agent that needs another type is refused, with the reason, at the
  workload it made. That would be a change to this record, not a value.
- Creating a pod that is not `restricted` gives a warning. The scripts
  that create pods there read only whether the command succeeded.
- `scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]` tries it on a
  cluster where the chart is deployed. The refusals and the allowed
  workloads are server dry runs; then it makes one real claim and a pod
  that uses it, to see that the control plane still binds a claim, and
  removes both, failed or not. A trial cannot try it before
  a deploy: a trial may not make cluster-scoped objects.
