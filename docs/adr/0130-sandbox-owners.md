# 0130: What runs in the sandbox names its maker, and the dispatcher says whose everything is

Status: Proposed (2026-12-10; section 5 added 2026-12-11). The owner asked for it built.
Amended by ADR new-trial-orphans-to-maker (2026-12-15): what a trial's
workload made is the trial's maker's, and a leftover goes to its maker
first. Adds to ADR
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
validating policy refuses an object that carries one of the four keys
other than as the mutation would have written it, or lacks one the old
object had: a backstop should another mutation run after it (failure
policy Fail, as the volume policies). It does not refuse an object that
lacks a key the old object did not have (a create, or an update of an
object made before the policies). The API server takes up each policy and
binding on its own, a moment after it is applied, in no order a deploy
can set; were a missing key refused, every write in the sandbox would be
refused in the moment the validating policy is in force and the mutating
one not yet. So nothing is refused then, and an object made in that
moment carries no maker and is told as having no owner (section 2).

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
(`makers: false`) where whoever deploys may not make them. They are
rendered only where the API serves `MutatingAdmissionPolicy` in
`admissionregistration.k8s.io/v1` (`.Capabilities.APIVersions`), so that
a cluster older than 1.36 is not refused the whole release. `helm install`
asks the cluster; `helm template` does not, so `scripts/deploy.sh` reads
what the cluster serves of the group and tells helm (`--api-versions`),
and says when it is not served.

`made-by/user` is the username as authenticated: for a person's
credential, that person's name or address. Every agent that may read the
object (every agent, in the shared sandbox) can read it. Today the
sandbox's objects are made by the agents' accounts and the cluster's
controllers; a person who makes something there with their own
credential is named on it to every agent.

### 2. Whose everything is

With a sandbox, the dispatcher reads, every `dispatcher.sandbox.every`
(five minutes), with no model, the sandbox's pods, claims, Services,
ReplicaSets, Jobs, Deployments, StatefulSets and CronJobs, then its own
namespace's pods and the workloads they belong to, in that order:
dependents before their owners, one list after another. What is made
while a pass lists (a rollout's ReplicaSet and its pods) is then listed
with whatever made it, which was made before it; listed the other way,
the pods would be listed and their new ReplicaSet not, and the pods would
be an entry with no owner. The other way round, an object whose
controller is made after it was listed, or deleted before its kind was
listed (its dependents left for the garbage collector), names a
controller that is not listed: such an entry is not told, as it is its
owner's at the next pass or gone. An entry with no owner is also not told
before it has been seen so for a grace (section 5), should another moment
of a pass leave one alone. Each object that is not another's is an
entry, sized by what its pods ask for (CPU and memory requests of pods
not ended, and their number) and, for a claim, the storage it asks for.
An object is another's when its controller owner reference names a
listed object of a kind that makes it (a pod: a ReplicaSet, Job or
StatefulSet; a ReplicaSet: a Deployment; a Job: a CronJob; a claim: a
StatefulSet), and it carries no `made-by/pod-uid`: an agent may write
owner references, and one that names another agent's workload as the
controller of a pod it made does not put that pod there. Its owner is,
first that applies:

- **In the installation's namespace** (only running pods are entries):
  a lifecycle session's pod (its session, and the session's task); a
  run of a dispatcher's task (`dispatcher/task`); another pod of the
  session runner (`lifecycle`); a pod of a workload the deploy made
  (`meta.helm.sh/release-name` on the workload, or on the Job's CronJob):
  the chart; else what says it was made by hand from the owner's machine
  (`made-by/place`, section 5).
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
  no pod) is the host place's where it says so (`made-by/place`, section
  5), else that user's.
- Anything else has no owner: made before the policy, or by an account
  that is no pod's.

An owner is alive while its task is open or its session is running; a
session with no task (a conversation, which a message resumes in a new
pod) is alive while its lifecycle record has not ended. A session's
object whose task finished and whose session ended is the owner's ended,
from the latest of the task's finish, the session's last word and its
record's end. A run, a standing agent's or
the runner's pod is alive while the pod is; a maker pod that has gone,
and that no session recorded, ended when the watch first saw it gone.
The chart and a user are always alive. An agent that keeps something
deliberately annotates it `sandbox/keep=WHY`; that does not change whose
it is, and is said with it.

What the dispatcher found is recorded as `sandbox.owners` when it
changes (the entries, each with its owner and size; not told): what runs
and whose, for `dispatch log --type sandbox.owners`. An entry with no
owner, once it has been seen so for `dispatcher.sandbox.unownedAfter`
(section 5) and names no controller that is not listed, or whose owner
ended more than
`dispatcher.sandbox.orphanAfter` (two hours) ago, is an orphan: recorded
as `sandbox.orphan` and told to the owner through the notices (`today`,
normal importance), once per object. A pass's orphans are one event,
grouped by owner and namespace (what has no owner in the sandbox and what
has none in the installation's namespace are two groups), and one notice
of a few sentences, within the 900 characters the installation's
`notify-owner` takes, however many there are (the first pass after the
deploy tells everything already in the sandbox): how many objects, of how
many owners, and what they ask for together; that nothing was deleted;
any `keep` reasons, quoted and marked as the agent's words (an agent
wrote them, not the dispatcher); for the sandbox only, the command that
removes them; the two largest and whose they are; and where each object
is, with its owner, its size and its reason: the pass's record
(`dispatch log --type sandbox.orphan`). Where that does not fit, the
largest named are one, then none; the command is given in its shape
(`delete KIND/NAME`); and the reasons quoted are one, then none, their
number still said. The installation's own namespace is the deploy's and
the dispatcher's: no command is given for it. What was told is kept in a mark of the log, as the disk watch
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

### 5. A grace, and what is made by hand (2026-12-11)

At 23:02 one evening the owner was told of a pod, `capacity-probe`, in
the installation's namespace, made five minutes before by a measurement
his own machine ran by hand: "no label of the dispatcher's and no
workload the deploy made". It was his, and short-lived; the notice was
noise. Two changes:

- **A grace.** An entry with no owner is told only once the watch has
  seen it with no owner for `dispatcher.sandbox.unownedAfter` (30m, a
  chart value): from the first pass that saw it so, kept in the watch's
  mark (`unowned`, by UID) and recorded with the entry in
  `sandbox.owners`, however long ago it was made. One that ends, or
  gains an owner, within the grace is never told; one that loses its
  owner again starts a new grace. It replaces the five minutes from the
  object's making, which covered only the moment between a pass's
  lists. The first pass after a deploy tells nothing with no owner;
  the pass after the grace does, in one notice as before. What an ended
  owner left is unchanged (`orphanAfter`).
- **A label for the host place.** What a person makes by hand from the
  owner's machine says so with the label `made-by/place`, its value the
  host place's name (`dispatcher.host.place`, ADR 0049), the place
  whose sessions hold the host role's token. In the installation's
  namespace it is read on the pod, its workload or a Job's CronJob,
  after the dispatcher's labels and the deploy's release, and only on an
  object with no owner reference; in the sandbox only where one of the
  owner's own credentials made the object (no `made-by/pod-uid`, and a
  `made-by/user` listed in `dispatcher.host.users`), so an agent's
  object is its pod's whatever it is labelled, and nobody else's
  credential is taken at its word, whatever kind of user it is. Such an entry is the
  place's (owner kind `place`), alive while the installation has the
  place (`DISPATCHER_PLACE`, with the host role's token); naming a place
  it does not have, its owner ended when the watch first saw that, and
  it is told `orphanAfter` later. The check scripts put the label on the
  pods they make (`DISPATCHER_PLACE`, else `host`), and the deploy
  README says how to put it on a probe run by hand.
- **Only the owner's credentials write the label.** A label is a claim
  any holder of update rights can make, and this one hides an object
  from the owner. `dispatcher.host.users` lists the Kubernetes usernames
  of the owner's own credentials (as `kubectl auth whoami` gives them on
  his machine; the local values list k3s's admin certificate,
  `system:admin`); empty, nobody's. The guard does not rest on agents'
  credentials being service accounts, nor on who has rights where:
  - In the sandbox the makers' policies (section 1) take the label as
    the client wrote it only from a request by one of them; anyone
    else's is written empty on create and as the old object had it on
    update, so an agent can neither put it on its own object or a
    person's, nor change or drop the owner's. The validating policy
    holds it as written. An agent's check script that labels its pods
    so (the scripts label what they make, wherever they run) has the
    label emptied, not refused. The watch takes the label only where
    `made-by/user` is one of the listed users.
  - In the installation's namespace, where no makers are written, a
    ValidatingAdmissionPolicy, `made-by-place-NAMESPACE` (failure policy
    Fail, rendered with the makers' policies and the watch, on any
    cluster that serves ValidatingAdmissionPolicy v1), refuses a
    request by anyone else that puts the label on a pod or workload,
    changes it or drops it. An object with an owner reference is
    admitted (a controller makes it from a template, whose label it
    copies); the watch does not read the label on such an object. Today
    only the deploy, the dispatcher and the owner make objects there;
    the policy keeps the label the owner's should another be let make
    them.
  - The dispatcher is told the same list (`DISPATCHER_HOST_USERS`).
  Where `agent.sandbox.makers` is off (whoever deploys may not make
  cluster-scoped policies), the label is not guarded at home, and in the
  sandbox no maker is written, so it is never taken there.
- **A told object stays told across the change.** A mark kept from
  before the grace has the entries already told and no record of since
  when they had no owner; the first pass takes such an entry as seen so
  for the grace already, so it is not forgotten as told and told again
  30 minutes after the deploy.

A hand-made object with the label is never told while the place is,
however long it runs: the owner asked for that (for as long as the place
exists); an object of his he forgets is his to find in
`sandbox.owners`.

## Consequences

- Every object an agent makes in the sandbox says which pod made it, by
  the API server's word. With the dispatcher's log, that is the agent,
  the session and the task.
- An update of an object made before the policy writes empty values; the
  watch still calls it ownerless.
- Two more cluster-scoped policies, evaluated on each write in the
  sandbox; nothing elsewhere.
- A probe made by hand that lives less than the grace is never told;
  what is to stay says so with `made-by/place`, and is then never told
  while the place is the installation's (section 5).
- A listing of the sandbox and of the installation's pods every five
  minutes (eight lists and six), and one at each task's finish.
- At most one notice per pass, once per object, of a few sentences
  however many objects it tells; the list is in the pass's record. Right
  after the first deploy, everything already in the sandbox has no maker
  and is told at once, in one notice; ten tasks that end together are one
  notice too.
- What is made in the moment of a deploy before the mutating policy is
  in force carries no maker, and is told as having no owner.
- What an agent's pod made with another account (a pod in the sandbox
  running under the sandbox's default account, with its own token) is
  that pod's, and so whoever made that pod's.

## Checks

- `internal/chartcheck`: the policies are rendered only with a sandbox,
  `makers` on and MutatingAdmissionPolicy v1 served, bound to the
  sandbox's namespace, for exactly the kinds of the agents' Role, on
  create and update; the mutation and the validation write and check the
  same four keys from `request.userInfo` and the old object, and the
  validation admits a key absent where the old object had none, and
  `made-by/place` from the object only under the owner's credentials
  (`dispatcher.host.users`); the policy `made-by-place-NAMESPACE` at home
  (its kinds, Fail, Deny, the owner, controlled and unchanged as the only
  ways through), rendered with the makers and the watch and also where
  MutatingAdmissionPolicy is not served; the dispatcher's Role in the
  sandbox reads and does nothing else; the settings reach the dispatcher,
  the owner's users included.
- `internal/dispatch/owners`: against fake listings, each kind of owner
  (the chart, a session's pod and its task, a run, a trial's dispatcher's
  Job through its maker, a gone pod through `session.started`, a
  StatefulSet's claim, a user, none), alive and ended (a conversation
  while its record has not ended), an orphan told once and again after it
  came back, a pass's orphans in one event grouped by owner and namespace,
  a restart, a kept object, the listing recorded only on a change, the
  kinds listed dependents first, an object with no owner not told
  before the watch has seen it so for the grace, however old (a probe
  that ends within it never), nor one whose controller is not listed
  (being made or collected), what carries `made-by/place` the place's
  while it is (at home on the pod or its workload with no owner
  reference; in the sandbox only from one of the owner's credentials,
  whatever kind of user, and not another person's) and ended once it is
  not, entries told before the grace was recorded not told again after
  the deploy, the grace's clock kept across a restart, a controller reference followed only where it
  fits, a watch that cannot list told once, and what a task's finish
  answers.
- `cmd/dispatcher`: what the watch is told of a session, its record's end
  included, and the owner's users (`DISPATCHER_HOST_USERS`).
- `internal/dispatch/notice`: a pass's orphans are one notice that says
  how many, of how many owners, and their size, names the largest and its
  owner, quotes the agent's reason to keep one, gives the command that
  removes them for the sandbox only and points at the pass's record; two
  hundred orphans of thirty owners, with long names and reasons, are a
  notice within the bound, with no list; and every notice the dispatcher
  composes, from inputs of any length, is within it.
- `scripts/check-sandbox-makers.sh CONTEXT [NAMESPACE]`, on a cluster:
  server dry runs of a pod, a Deployment and a config map carry the
  caller's pod UID and account whatever labels the client wrote; a config
  map made with no label of its own is admitted and carries its maker (a
  fault of the mutating policy would refuse it); an update of an object
  made before the policies (a dry run, so left as it is) is admitted with
  an empty maker, also where the update names another maker, or is said
  not tried where none is left (read from the API server's answer to a
  patch: `kubectl label -o json` in a server dry run prints the object as
  the client changed it, not as the server answered); and a real config
  map keeps its maker through an update that tries to change it, and is
  removed at the end; a server dry run labelled `made-by/place` by an
  account's credential carries it empty.
