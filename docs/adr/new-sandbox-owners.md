# new-sandbox-owners: What runs in the sandbox names its maker, and the dispatcher says whose everything is

Status: Proposed (2026-12-10). The owner asked for it built. Adds to ADR
0037 (the sandbox), ADR 0054 (trials), ADR 0112 (the sandbox's volume
policies), ADR 0099 (tasks and sessions) and ADR 0124 (the dispatcher's
watches of the cluster, which tell through its notices).

## Context

In one installation the sandbox held nine Deployments, a Job and their
Services, labelled only with a name their maker chose, about 3.3 GiB of
memory and 0.6 of a CPU, for more than three hours. Nothing on them said
which agent, session or task had made them. The owner and the directing
session could only guess from the name and the time, and asked the
running sessions one by one.

What the cluster knows of a request in the sandbox, read from an agent's
pod (`kubectl auth whoami` on the `sandbox` context):

- the username, `system:serviceaccount:NAMESPACE:ACCOUNT`: the account
  `agent`, which every agent's pod shares, or an agent's own account
  where its entry has one (ADR 0118). So the account tells the agent
  only for agents with an account of their own;
- in the user's extra, from the pod's projected token, which is bound to
  the pod: `authentication.kubernetes.io/pod-name` and `pod-uid` (and
  the node's). The pod is the agent's pod, and the dispatcher knows
  whose each of its pods is: a lifecycle session's (labels `lifecycle`
  and `session`, ADR 0099), a run of a task (`dispatcher/task`), a
  standing agent's (`agent`). A session records each pod it runs in, by
  its UID, in `session.started` (data a session with `pod_uid`), so a pod
  that has gone is still known.

Neither the session nor the task is in the credential; the pod is, and
the dispatcher can say the rest. The cluster (Kubernetes 1.36) serves
`MutatingAdmissionPolicy` in `admissionregistration.k8s.io/v1`, so the
API server itself can write what it knows onto the object.

## Decision

### 1. The maker, written by the API server

`agent.sandbox.makers` (on as shipped, with a sandbox) adds a
MutatingAdmissionPolicy and a ValidatingAdmissionPolicy,
`sandbox-makers-NAMESPACE`, bound to the sandbox's namespace, for every
kind agents may make there (pods, services, config maps, secrets,
claims, Deployments, StatefulSets, ReplicaSets, Jobs, CronJobs), on
create and update:

| Key | Kind | Value |
|---|---|---|
| `made-by/pod-uid` | label | the UID of the pod whose token made it; empty when the maker is no pod's (a controller, a person's credential) |
| `made-by/account` | label | the account's name, when the maker is an account of the installation's namespace (`agent`, or an agent's own); else empty |
| `made-by/user` | annotation | the username as the API server authenticated it |
| `made-by/pod` | annotation | the pod's name, or empty |

On create they are set from `request.userInfo`, whatever the client sent;
on update they keep the old object's values (empty where it had none). So
an agent cannot name another as the maker, nor change the maker of what
another made, nor stamp itself on an object made before the policy. The
validating policy refuses any object whose four keys are not what the
mutation would have written: a backstop should another mutation run after
it, and a refusal rather than an object without its maker if the
mutation is not in force (failure policy Fail, as the volume policies).

The labels are on the object as made. A pod a controller makes (a
Deployment's, a Job's) carries the controller as its maker and an empty
pod UID; its owner is found through its owner references (section 2).
A label an agent writes into a pod template under `made-by/` is
overwritten on the pod: a template whose selector names one would never
select its pods, which only harms that workload.

The agent's name, the session and the task are not labels: the
credential does not carry them, and labels a client wrote are a claim,
not a record. The dispatcher tells them from the pod (section 2). The
policies are cluster-scoped, as the volume policies are: off
(`makers: false`) where whoever deploys may not make them, and on a
cluster older than 1.36.

### 2. Whose everything is

With a sandbox, the dispatcher reads, every `dispatcher.sandbox.every`
(five minutes), with no model, the sandbox's Deployments, StatefulSets,
ReplicaSets, Jobs, CronJobs, pods, Services and claims, then its own
namespace's pods and the workloads they belong to. Each object that is
not another's (no controller owner reference to an object listed) is an
entry, sized by what its pods ask for (CPU and memory requests of pods
not ended, and their number) and, for a claim, the storage it asks for.
Its owner is, first that applies:

- **In the installation's namespace** (only running pods are entries):
  a lifecycle session's pod (its session, and the session's task); a
  run of a dispatcher's task (`dispatcher/task`); another pod of the
  session runner (`lifecycle`); a pod of a workload the deploy made
  (`meta.helm.sh/release-name` on the workload, or on the Job's CronJob):
  the chart.
- **In the sandbox**: the maker pod named by `made-by/pod-uid`. A pod of
  the installation's namespace is its owner as above (so a lifecycle
  session's object is its session's and its task's); a pod of the sandbox
  is whatever that pod's entry belongs to (a trial's dispatcher's Jobs
  belong to whoever made the trial, ADR 0054); a pod that has gone is the
  session that recorded it in `session.started`, and failing that the pod
  by its name.
- A claim a StatefulSet's controller made from its claim template is the
  StatefulSet's.
- An object a person or a tool outside the pods made (`made-by/user` with
  no pod) is that user's.
- Anything else has no owner: made before the policy, or by an account
  that is no pod's.

An owner is alive while its task is open or its session is running; a
session's object whose task finished and whose session ended is the
owner's ended, from the later of the two. A run, a standing agent's or
the runner's pod is alive while the pod is; a maker pod that has gone,
and that no session recorded, ended when the watch first saw it gone.
The chart and a user are always alive. An agent that keeps something
deliberately annotates it `sandbox/keep=WHY`; that does not change whose
it is, and is said with it.

What the dispatcher found is recorded as `sandbox.owners` when it
changes (the entries, each with its owner and size; not told): what runs
and whose, for `dispatch log --type sandbox.owners`. An entry with no
owner, or whose owner ended more than `dispatcher.sandbox.orphanAfter`
(two hours) ago, is an orphan: recorded as `sandbox.orphan` and told to
the owner through the notices (`today`, normal importance), once per
object, one notice for each owner's orphans found in a pass, naming the
objects, their size, the owner, since when it ended, and any `keep`
reason. What was told is kept in a mark of the log, as the disk watch
keeps its own (ADR 0124): a restart tells nothing twice, and an object
that goes and comes back (the same name, a new UID) is told again. A
watch that cannot list for an hour is `sandbox.unread`, told once until
it lists again.

The dispatcher reads the sandbox through a Role there
(`dispatcher-reads-the-sandbox`: get and list of those kinds, nothing
else) and its own namespace's Deployments, StatefulSets, ReplicaSets and
pods through its Role. It needs no cluster-wide right.

### 3. Deleting, not in this slice

Nothing is deleted. An orphan could be, by the same watch, once it has
been told and the owner has not answered within a set time, or by a
command the owner runs: `dispatcher sandbox remove` deleting the told
orphans of one notice. Under the owner's policy a deletion of what the
work did not make needs his word: the watch would only ever delete what
it has told him of and he let go (a word on the notice's task, or a
setting that says orphans of a finished task go after a day), never an
object whose owner is alive, the chart's, or a user's. The dispatcher's
Role in the sandbox would then gain `delete`, held by a policy to
objects with a `made-by/pod-uid` whose owner it has told of, as
`dispatcher-admission.yaml` holds its deletes at home.

### 4. A task's end says what it leaves

When a session finishes its task (`dispatcher task finish`, any final
state), the dispatcher lists the sandbox at once and answers with the
entries whose owner is that task, and the client prints them: each
object, its size, the command that removes them, and how to say why one
is kept (`kubectl --context sandbox annotate KIND NAME
sandbox/keep='WHY'`). The finish is not refused or delayed: the task is
finished either way, and what it leaves is told to the owner after
`orphanAfter`. The guidance that goes with it, for the lead's skill
(`leading-a-task`, the installation's definition) and every agent's
instructions: before finishing, remove what the task made in the sandbox,
or annotate why it stays; a trial is taken down with `scripts/trial.sh
down` unless the owner is to look at it.

## Consequences

- Every object an agent makes in the sandbox says which pod made it, by
  the API server's word. With the dispatcher's log, that is the agent,
  the session and the task.
- An update of an object made before the policy writes empty values; the
  watch still calls it ownerless.
- Two more cluster-scoped policies, evaluated on each write in the
  sandbox; nothing elsewhere.
- A listing of the sandbox and of the installation's pods every five
  minutes (eight lists and four), and one at each task's finish.
- One notice per owner's orphans per pass, once per object. Right after
  the first deploy, everything already in the sandbox has no maker and
  is told at once, in one notice.
- What an agent's pod made with another account (a pod in the sandbox
  running under the sandbox's default account, with its own token) is
  that pod's, and so whoever made that pod's.

## Checks

- `internal/chartcheck`: the policies are rendered only with a sandbox and
  `makers` on, bound to the sandbox's namespace, for exactly the kinds of
  the agents' Role, on create and update; the mutation and the validation
  write and check the same four keys from `request.userInfo` and the old
  object; the dispatcher's Role in the sandbox reads and does nothing
  else; the settings reach the dispatcher.
- `internal/dispatch/owners`: against fake listings, each kind of owner
  (the chart, a session's pod and its task, a run, a trial's dispatcher's
  Job through its maker, a gone pod through `session.started`, a
  StatefulSet's claim, a user, none), alive and ended, an orphan told
  once and again after it came back, a restart, a kept object, the
  listing recorded only on a change, a watch that cannot list told once,
  and what a task's finish answers.
- `internal/dispatch/notice`: the orphan's notice names the objects, the
  size and the owner.
- `scripts/check-sandbox-makers.sh CONTEXT [NAMESPACE]`, on a cluster:
  server dry runs of a pod, a Deployment and a config map carry the
  caller's pod UID and account whatever labels the client wrote, and a
  real config map keeps its maker through an update that tries to change
  it, and is removed at the end.
