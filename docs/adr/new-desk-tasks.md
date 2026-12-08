# new-desk-tasks: An interactive agent runs tasks too, as itself, headless

Status: Proposed (2026-12-08). Amends ADR 0099 in one point (its "Not in
this round": interactive sessions), ADR 0079 and ADR 0095 in one point
(the queue's one agent), and adds to ADR 0115 (who may give an agent
headless work). The rest of each stands.

## Context

The owner wants two things of the agent he works in by hand, an
interactive agent with a cloud identity of its own, its own MCP servers,
his access to the company's tools and a credential kept for it at the
proxy (ADR 0085); in the owner's installation, the desk:

1. to create a task and have a session run it headless, as the desk, with
   the desk's access; and
2. to open an interactive session with the desk's full permissions that
   creates such tasks for him, and has them made into children it does
   not have to watch.

Today neither works. The queue's one agent (`dispatcher.queue.agent`,
ADR 0079) is a job agent with the installation's shared identity and
fewer tools. The desk cannot run tasks. What the code says, read at
6f1f2ad:

- **The chart refuses it.** `charts/carman/templates/agents.yaml` fails
  `lifecycle: sessions` on an interactive entry, as ADR 0099 left
  "interactive and desk sessions" out of its round.
- **A task's pod is made from the agent's CronJob** (ADR 0099, "The pods
  as built"): the runner asks `kube.Agents` for the agent's class, the
  CronJob whose pod template carries the label `agent`, and makes the Job
  from its job template. An interactive agent has a StatefulSet and no
  CronJob, so it has no class.
- **The router decides by that class.** `message.Service.start` makes a
  message to `agent/NAME` of an agent with no class wait for one of its
  standing sessions to take it; a message to an interactive session that
  is not running waits for its pod to open it again (ADR 0053), again by
  the class being empty. An agent given a CronJob with the label `agent`
  would turn into a job agent at the router: every message to it would
  start a Job.
- **The router decides "the lifecycle's" by agent.** `Lifecycle.Runs(agent)`
  in `Act`, in `route` (a message to a session) and in `start` (a message
  to the agent). For an agent with both kinds of session, the answer has
  to be the session's, not the agent's. The records already answer it:
  a session the lifecycle made is in them, an interactive one is not
  (`FollowUpFor`, `Successor`, `Held` and `runner.Claim` give nothing, or
  allow, for a session they do not know).
- **A task pod built from an interactive entry as a job** would take a
  job's defaults: `tools: memory` (`CMEM_ROUTINE_TOOLS`), the `worker`
  memory role, the ladder `models` (default the small model), a turn's
  cap of $2 (`budgetUSD`), and `resources`, which on an interactive entry
  are the standing pod's (in the owner's installation a 14 GiB limit).
- **The queue has one agent**, and the rule of which agent may say it
  finished an item names it (`budget.Service.QueueAgent`, `ownWork`).
- **A top-level task made by a session tells that session nothing** when
  it ends: a child's end wakes its parent, and a scheduled routine's
  failure is a notice; a task made under `addsItems` ends in the owner's
  view only.

Measured for this ADR (2026-12-08, harness 2.1.332): a headless harness
(`-p`) started with `--permission-mode auto` ran a shell command without
asking anyone and ended well (`permission_denials` empty). The lifecycle's
pods today run with `--permission-mode bypassPermissions` when the agent's
tools are `all` (`cmem routine --flags`). What auto mode does headless with
an action its classifier refuses is not measured yet (slice 2).

## Decision

### 1. An interactive agent may have `lifecycle: sessions`

Its standing pod, its home and its interactive sessions are as they are.
Beside them, its tasks run as ADR 0099's do: each session in Jobs of its
own, on a volume of its own, suspended, cold and archived as any.

**The template.** The chart renders, for such an agent, a suspended
CronJob `agent-NAME` (never scheduled) whose pod spec is the agent's, as
a job's, from the same entry. Its metadata carries the label
`template: sessions`. `kube.Agents` reads that label: the agent stays
interactive, its `Class` stays empty (so the router treats it as today),
and the template is given as `SessionClass`, which the runner's `Class`
takes first. No other CronJob carries the label.

What a task's pod of such an agent has, and from where:

| | A task's pod | Why |
|---|---|---|
| Cloud identity | The agent's account (`serviceAccountName: agent-NAME`) | The trust on the cloud side is the account's, not the pod's: nothing changes there. |
| MCP servers, plugins, `env`, skills kept for it, credentials kept for it (ADR 0085), `/share` (ADR 0098) | The agent's | They are the agent's, and the proxy and the meter know a pod by its `agent` label. |
| `hostPaths` | The agent's | The admission policy (ADR 0099) already lets a session's Job have its agent's node directories. A task writes in its own volume's `work/`; the skill says a task does not work in a shared checkout the person may have open. |
| Home | None of the standing pod's | A Job's home is its own. What the person set up by hand in the standing home (a login, a tool's configuration) is not there: a task has what the definition gives. |
| Resources | `sessionResources` on the entry, else `sessions.resources` | `resources` on an interactive entry is the standing pod's; a task's pod is a harness and its tools (ADR 0099: 400 MB request, 3 GB limit). |
| Model | The entry's `models` ladder if given, else `[model]` | A tier's name stands for a model (ADR 0106); an item or a child names its own tier as before. |
| Effort | The entry's `effort`, as every start the platform makes (ADR 0082) | Unchanged. |
| Permissions | Every tool, in the entry's `permissionMode` (default `auto`) | An interactive agent's tools are not named (ADR 0061); its mode says how it works. `cmem routine --flags` gives `--permission-mode MODE` where `CMEM_ROUTINE_PERMISSION_MODE` is set, in place of `bypassPermissions`. A task acting with the owner's access keeps the classifier the person's sessions have. |
| A turn's cap in dollars | `budgetUSD` on the entry, default as a job's | The weighted-token budget of the task is the real limit; the per-turn cap stays a backstop. |
| Memory role | `worker` unless the entry's `memoryRole` says | No person is at a task's keyboard: nothing it notes is the owner's word (`--human` is the laptop role's). When the owner goes into a task's session (ADR 0104) what he says there is not recorded as his word; ADR 0097's check is not extended here. |
| Image | The job image (the warm image, ADR 0041) | As every lifecycle pod. |

The entry's words for this: `lifecycle`, `models`, `addsItems`,
`addsHardItems` are already words of both kinds of entry (ADR 0093).
`budgetUSD` and `hardChildren`, today a job's words, become words of an
interactive entry that says `lifecycle`; `sessionResources` is new, of
any entry that says `lifecycle`. On an interactive entry without
`lifecycle`, each still fails the render, named.

### 2. Messages: an agent's name keeps reaching its people

A message to `agent/NAME` reaches its interactive sessions, as today. The
owner and the agents its `writtenBy` lists write to the desk expecting the
sessions a person attends; turning those messages into headless tasks
acting with the owner's access would widen what `writtenBy` grants without
anybody saying so. Work for the agent's tasks is given as a task
(`dispatcher task create --agent NAME`, `carman queue add --agent NAME`),
never by writing to the agent.

A message to `session/ID` goes where the session is: the lifecycle's
routing (wake, follow-up, successor) for a session the lifecycle's
records know, the standing pod's (ADR 0053) for one they do not. The
three `Runs(agent)` checks in `internal/dispatch/message` become checks of
the session (`Lifecycle.Owns(ctx, session)`), and the agent-level check
stays only where no session is named.

The queue's message to such an agent carries `task: true`, set by the
queue alone (`SendQueued`): the router makes it a task
(`message.lifecycle`), as it does today for a lifecycle job agent. Nobody
else's message carries it.

A task's session may write to `agent/NAME`, its own agent: that reaches
the interactive sessions, which is how a task can ask the person's
session something.

### 3. The queue's agents

`dispatcher.queue.agents` lists the agents an item may name, each a
lifecycle agent or one that takes messages; `queue.agent` stays the
default and is in the list whether or not it is written there. An item
names its agent with `--agent NAME` (`dispatcher priority add`, `carman
queue add`); one that names none is the default's. The chart refuses a
name in the list that is neither kind; the dispatcher refuses an item
naming an agent not in the list, saying the list.

ADR 0115 holds for an agent's item: an agent adds an item for itself, or
for an agent whose `writtenBy` names it. The owner and his machine name
any agent in the list.

The rest of the queue reads the agent per item: it is recorded on the
item at its add and in `queue.started`, the queue sends it there, waits
on its task where that agent is the lifecycle's, and `ownWork` lets the
agent the queue sent an item to (by `queue.started`) say it finished it,
while that agent is still in the list; ADR 0095's rule for an agent
removed from the queue (the answer or the owner finishes the item) holds
for each. Admission, the running count (`queue.running`), the models and
the hard rule are the queue's, whatever the agent.

### 4. The person's session makes tasks, and is told of their end

An interactive session of an agent with `addsItems: N` makes top-level
tasks for its own agent (`dispatcher task create --agent NAME`, its own
agent passing ADR 0115) or adds items to the queue (`--agent NAME`), N a
day together as ADR 0095 counts them. A task it makes has a budget
(ADR 0115: `sessions.messageBudget` unless it names one) and starts as
soon as the sessions' pool has room; an item waits its turn under the
owner's priorities and the queue's rules. The skill says which to use:
a task when the owner asked for the work now, an item when it should
wait its turn.

When a top-level task made by a session ends, that session is told, in a
message from the dispatcher, as a parent is of a child (`lifecycle.task.finished`
with `creator_session`). A session that is not running reads it when it
is next open. The task is not the session's child: it is not settled with
it, and the session's own end does not cancel it. The session that made it
may cancel it, as its creator may today.

Those tasks' sessions make children of their own agent as ADR 0099 lets
any task: workers and reviewers, each with a budget drawn from the
parent's (half of what is left unless asked), depth at most three, one
child on the strongest model per task without a grant (`hardChildren`
beyond it).

### 5. Who may give the agent headless work, and with what

With `lifecycle` on the desk, these may start a session acting with the
desk's identity and the owner's access:

- the owner and his machine (any time, any budget);
- the desk's own interactive sessions, under its `addsItems`;
- the queue, for an item naming the desk;
- an agent whose `writtenBy` on the desk's entry names it and which has
  `addsItems` (ADR 0115). In the owner's installation that is the
  platform: its directing session already writes to the desk's
  sessions, and with this change could also start a desk task. ADR
  0115's reasoning holds (writing to an agent and giving it a task are
  the same grant), but what the desk does headless is more than what it
  does with a person there. The owner agrees to it with the values, or
  takes the platform out of the desk's `writtenBy`.

**Credentials kept for the agent.** A credential kept for named agents
(ADR 0085) is put on a request from any pod of theirs: a desk task's pod
too. In the owner's installation the owner's own chat access is kept for
the desk and the assistant, so a desk task can post as him, as the
assistant's tasks already can. What limits it is not the proxy: the skill
that goes with that credential (draft first, post only what the owner
asked for in that session or the brief), the brief's own rules, the
classifier of `permissionMode: auto`, the task's budget, and the owner's
view of what ran. A request for it from a task's pod is recorded as from
the agent's pod, as any is.

### 6. What the owner sees and does

- `carman queue` and `carman top`: the queue's items with the agent each
  goes to; the task trees, a desk task with its children under it, its
  progress line, tier and tokens.
- `carman go`: to a task's session, woken for him (ADR 0104), or to the
  desk's standing sessions as before.
- `dispatcher task extend ID --budget N`, `task cancel ID`, `carman queue
  drop|again`: as for any task or item.
- The task's own report: the skill tells a task's manager to say what came
  of it as its finish line, and to tell the owner (`notify-owner`) where
  it needs his eyes.

### 7. A skill: leading a task headless

The installation's skill (its `skills/`, ADR 0089) says how a task's
session leads its work: splitting it into children, budgets, a review for
each change, waiting, merging, reporting, acting for the owner. It is the
installation's text, generic, for every agent that runs tasks; a draft
goes with this ADR's review.

## Not chosen

**A second agent, a job agent copying the desk.** No change to the
router or the chart's refusal: a lifecycle job agent `desk-tasks` with
the desk's MCP servers, env and plugins. It needs a cloud identity: its
own account (`agent-desk-tasks`) is not trusted by the cloud side, and
trusting it is an action of the owner's on the company's side, outside
this repository. Sharing the desk's account would need a word letting one
entry run as another's account, which splits who an agent is between two
names. And every list that names the desk would have to name the copy:
kept credentials (`for:`), skills (`for:`), `writtenBy`, the meter's
limits. Two entries kept in step by hand drift. It is less code now and
more to keep after.

**Messages to `agent/NAME` become tasks**, as for a lifecycle job agent.
Rejected in 2: they are how the owner and the platform reach the person's
sessions.

**Tasks in the standing pod**, as new tmux sessions there: ADR 0099's
point is a session apart from a pod. The standing pod's memory would be
shared by every task, and nothing would suspend them.

**Every desk task through the queue.** The person's session would wait
on the queue's order and its single running place for work the owner
asked for now.

## Consequences

- The desk can be given work that runs without the person, with the
  person's access, from the queue, from his machine and from its own
  sessions. That is the point. Each task holds a budget; each turn a
  dollar cap; the agent's `addsItems` counts a day's tasks; the pool
  (`sessions.maxRunning`, `maxLive`) bounds what runs at once.
- An interactive agent has two pod templates. A change to its entry
  changes both at the next deploy; a running standing pod takes it at its
  restart, a task at its next wake (ADR 0099: not pinned).
- The router asks the lifecycle's records whether a session is theirs: one
  read more for a message to a session of an agent the lifecycle runs.
- A desk task's pods take node directories (`hostPaths`), which on a
  shared cluster tie them to the node that has them, as the standing pod
  is tied.
- Not done: what the owner says in a task's session he has gone into is
  not marked as his word in memory; a task the person's session made does
  not appear in that session's own view of children; nothing bounds the
  size of a budget an agent names (ADR 0115).

## Implementation plan

Each slice on its own `slice/` branch, merged when `scripts/test.sh
--strict` passes; tests name the requirement they check. Costs are rough,
in weighted tokens, for the build on the work tier and its review (a
scoped reviewer per risk surface and one work review, per the
installation's skill); a trial on the stand-in uses no model.

1. **The template** (chart). Lift the refusal; render the suspended
   CronJob `agent-NAME` labelled `template: sessions` for an interactive
   entry with `lifecycle`, from the entry as a job's with: tools `all`,
   `CMEM_ROUTINE_PERMISSION_MODE` from `permissionMode`, `models` or
   `[model]`, `sessionResources` or `sessions.resources`, the `worker`
   role. Words: `budgetUSD`, `hardChildren`, `sessionResources` (ADR
   0093's check). The admission policy's lists (ADR 0099) take the
   template; `internal/chartcheck` renders an installation with such an
   agent and checks the policy names exactly what the templates name.
   `queue.agents` in the chart, its check. ADR 0099's status line says it
   is amended here.
   Files: `charts/carman/templates/agents.yaml`, `_helpers.tpl`,
   `dispatcher.yaml`, `dispatcher-admission.yaml`, `values.yaml`,
   `internal/chartcheck`, `scripts/test.sh` (chart checks).
   Cost: about 10M.
2. **Permission mode for a task** (`cmem routine --flags`). With
   `CMEM_ROUTINE_TOOLS=all` and `CMEM_ROUTINE_PERMISSION_MODE=MODE`,
   `--permission-mode MODE`; `bypassPermissions` only where the mode says
   it. Measure, with `child-harness` on the cheapest model that runs auto
   mode, what a refused action does headless (the turn ends, or goes on
   told), and write it in this ADR.
   Files: `internal/cli/routine.go` and its tests.
   Cost: about 4M, and under $1 of the model.
3. **The router by session** (dispatcher). `kube.Agents` reads the label
   into `AgentInfo.SessionClass`; the runner's class takes it first;
   `Lifecycle.Owns(ctx, session)`; the three checks in
   `internal/dispatch/message` by session; a `SendOptions.Task` that only
   `SendQueued` takes, as with its model and scope today, recorded on the
   message. Tests: a message to `agent/NAME` of an agent with both waits
   for its standing sessions; one to its interactive session that is not
   running waits for its pod to open it; one to its lifecycle session
   wakes it in a Job of the template; the queue's makes a task; no other
   way of sending (the API, a reply, a timed message) sets it.
   Files: `internal/dispatch/kube/identity.go`,
   `internal/dispatch/message/message.go`, `cmd/dispatcher/runner.go`,
   `cmd/dispatcher/main.go`, tests beside each.
   Cost: about 15M (a risky change: routing and who acts as whom).
4. **The creator told** (records). A top-level task made by a session
   tells it when it ends; `creator_session` on the event. Tests in
   `internal/dispatch/lifecycle/records`.
   Cost: about 5M.
5. **The queue's agents** (dispatcher, `carman`). `Item.Agent`, `--agent`
   on `priority add` and `carman queue add`, the list, ADR 0115's rule
   for an agent's item, `queue.started`'s agent used by the queue and by
   `ownWork`, the agent shown in `priority list` and `carman top`.
   Files: `internal/dispatch/budget`, `cmd/dispatcher/queue.go`,
   `cmd/dispatcher/priority.go`, `cmd/dispatcher/main.go`,
   `cmd/carman/views.go`, `cmd/carman/top.go`, tests.
   Cost: about 15M.
6. **The trial** (`scripts/check-desk-tasks.sh CONTEXT`): a trial
   installation (ADR 0054, with its own proxy and meter in front of the
   stand-in, ADR 0068) with an interactive agent that says `lifecycle`
   and `addsItems`, and a second agent in the queue's list. In one run:
   a message to the agent by name reaches its standing session and makes
   no task; an item naming it makes a task whose pod runs as the agent's
   account, with its MCP configuration, env and `agent` label, the meter
   counting it as the agent; the standing session makes a top-level task
   with `dispatcher task create`, whose session makes a child that
   finishes; the parent finishes and the standing session is told; the
   owner cancels a second task. Ended after.
   Cost: about 12M to write and get passing; the trial uses no model.
7. **Documents.** `DESIGN.md` (the lifecycle and the queue sections),
   `CLAUDE.md` (the agents paragraph), with slices 1, 3 and 5 as each
   changes the design.

Total about 60M weighted tokens, in six merges. The skill is the
installation's and is not in this repository.

### What the owner agrees to in the installation's definition

After slice 6 has passed and the slices are deployed:

- On the desk's entry: `lifecycle: sessions`; `addsItems: N` (a first
  value of 10 a day is proposed) and, if the desk may make items on the
  strongest model, `addsHardItems`; optionally `sessionResources`,
  `budgetUSD` (the assistant's is 15) and `hardChildren`.
- That the platform, named in the desk's `writtenBy` and holding
  `addsItems`, may then give the desk headless tasks (5), or the
  platform taken out of the desk's `writtenBy`.
- `dispatcher.queue.agents: [assistant, desk]`.
- The skill `leading-a-task` in `skills/`, for every agent or for the
  agents that run tasks.
