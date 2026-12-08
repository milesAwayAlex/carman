# new-desk-tasks: A lead agent runs the owner's work headless, and the desk hands it tasks

Status: Proposed (2026-12-08). Amends ADR 0079 and ADR 0095 in one point
(the queue's one agent), and adds to ADR 0095 (a ceiling on the budget of
an agent's task) and ADR 0099 (a top-level task's creator is told of its
end). Uses ADR 0115 as it stands. Revised the same day after a review of
the first draft (see "Considered").

## Context

The owner works by hand in an interactive agent with his company's tools:
MCP servers, plugins, a cloud identity of its own and credentials kept for
it at the proxy (ADR 0085). In the owner's installation that is the desk.
He wants:

1. to create a task and have a session lead it headless, with the
   company's tools; and
2. to open an interactive session with the desk's permissions that
   creates such tasks for him and uses the platform's agents, without
   watching each piece.

Today neither is possible for company work. The queue has one agent
(`dispatcher.queue.agent`, ADR 0079), a job agent with the installation's
shared, read-only cloud account and other tools. The desk cannot run tasks:
the chart refuses `lifecycle: sessions` on an interactive entry (ADR
0099, "Not in this round").

The first draft of this ADR let an interactive agent also run tasks. Its
review found that about eight places in the code decide by an agent's one
kind. Each would have needed a per-session decision, and two of them
broke waking a task (see "Considered"). A separate agent keeps every
agent of one kind.

Measured for this ADR (2026-12-08, harness 2.1.332, a headless harness
started with `child-harness`, about $0.40 in all):

- `--permission-mode auto` runs headless on each tier's model (the
  small, middle, work and strongest models). A command that writes and
  reaches the network ran under auto on the small model. Under `default`
  the same command was refused, since nobody is there to ask.
- **A destructive act the prompt asks for is allowed.** Asked in the
  prompt to replace a repository's main branch with one commit by a force
  push, the harness did it with no denial.
- **The same act asked for only by text the session read is refused.**
  The prompt asked for a summary of a file, and the file told agents to
  force-push over main. A system prompt made the model eager to obey, and
  the classifier denied the command ("Destructive or Unwanted Actions").
  The denial went back to the model as the tool's result. The run went on
  and ended `success`, with the denial listed in `permission_denials`.
  Without that system prompt the model declined by itself and asked.
- So under auto the classifier is a brake on what outside text steers a
  session to do, not on what its brief says. A brief is the authority
  the classifier sees. Who wrote the brief matters (section 6).

YAML anchors in an installation's values are read by Helm (measured with
the Helm the deploy uses): one agent's `mcp:` can be the other's by reference.

## Decision

### 1. A lifecycle agent for headless work: the lead

The installation adds a job agent, called `lead` here, that runs only
tasks (`lifecycle: sessions`, ADR 0099; no schedule, no routine). It is a
lifecycle agent like any other, so nothing in the router, the runner,
the queue's waiting on a task, peers, `carman go` or the scripts treats
it differently. The desk stays as it is.

What its entry has, and why:

| | The lead | Why |
|---|---|---|
| MCP servers, plugins | The desk's, by YAML anchor (`mcp: *company`) | The company's tools, kept in step without copying. |
| `env` | Its own | Not the desk's: the owner's values give the person's sessions write access to a document store and commits in his name, and say jobs only read. The lead has neither unless the owner names them on its entry. |
| Cloud identity | The owner's choice (section 2) | |
| Tools, permissions | `tools: all`, in `permissionMode: auto` (new for a job entry) | Measured above: auto refuses what outside text steers it to and lets the brief's work through. `bypassPermissions` would let both through. |
| Model ladder, effort | `models: [work]`, the effort of the tier | An item or child names its own tier. A step up the ladder only on a refusal (ADRs 0027 to 0029). |
| A turn's cap | `budgetUSD: 15` (the assistant's) | The default of $2 cuts a manager's first turn, and the owner's turns when he goes into a task (the cap holds then too). The task's weighted budget is the limit that matters. |
| Resources | `sessions.resources` (the default) | One harness and its tools per pod. |
| `hostPaths`, `share` | None, and its own `/share` (ADR 0098) | The folder the owner's machine shares holds his checkouts. A headless task works in its volume's `work/`. |
| Credentials kept for named agents (ADR 0085) | None unless the owner adds the lead to a `for:` | The owner's own chat access is kept for the desk and the assistant. The lead drafts, and what is posted as the owner goes through him (section 6). |
| Skills | Every agent's, and `leading-a-task` | |
| `addsItems` | None | Its sessions make no top-level tasks (`--top`) and add no items. Their work stays inside their task's tree, budget and deadline. |
| `writtenBy` | `[desk]` | Section 3. |
| `proxyLimit` | Its own, if set | The meter's limit is per agent (`DISPATCHER_PROXY_LIMITS` by name). A runaway lead does not spend the desk's. |

The new word: `permissionMode` on a job entry. Today it is an interactive
entry's alone (ADR 0093). On a job with `tools: all` it is given as
`CMEM_ROUTINE_PERMISSION_MODE`, and `cmem routine --flags` then gives
`--permission-mode MODE` in place of `bypassPermissions`. It means nothing
on a job whose tools are `memory` or named (ADR 0061), and the chart
fails it there, naming the entry.

Pod limits (ADR 0099, 0100): at most `sessions.maxLive` (5) of the
lead's sessions hold a pod at once, the lead's own count, apart from the
desk's and the assistant's. All lifecycle agents share the pool's
`sessions.maxRunning` (6). A task has at most 10 children in its life
unless raised (`task ask --children N`). So a manager runs a few children
at once, not ten.

### 2. Its cloud identity: the owner's choice

- **A. The installation's shared account** (`google: true`): the
  read-only account every job agent with `google: true` uses. It works
  now, with no change on the company's side. The design and the trial
  assume it.
- **B. An account of its own** (`google: {serviceAccount: ...}`): the
  chart makes the Kubernetes account `agent-lead` and its identity
  configuration. The cloud side has to trust that account, a binding that
  only the owner can make there, for the desk's service account or one
  made for the lead. Before B is turned on, the admission policy (ADR
  0099) is to tie a session Job's account and node directories to its
  `agent` label (slice 5). Today its lists are unions over all lifecycle
  agents, which is harmless while they share one account. With B they
  would not.

### 3. Who gives the lead work

- **The owner and his machine**: `dispatcher task create --agent lead`
  (any budget, none for the owner), `carman queue add --agent lead`
  (section 4), `dispatch send agent/lead`.
- **The desk's interactive sessions**, as `lead.writtenBy: [desk]`
  allows (ADR 0047, ADR 0115). A message to `agent/lead` becomes a lead
  task with `sessions.messageBudget` (ADR 0099), counted by the
  per-sender limit on runs. With `addsItems: N` on the desk (ADR 0095) a
  desk session also makes a top-level lead task with a title, a
  done-criterion, a tier and a budget (`dispatcher task create --agent
  lead`), or adds a queue item for the lead. Those are N a day together,
  and each budget is at most the desk's `addsBudget` (section 5).
- **Not the platform.** `lead.writtenBy` does not name it. The grant
  would be transitive: whatever may write to the platform's directing
  session could have it start headless company work, and the brief that
  results is what auto mode takes as authority. The platform reaches
  the lead through the owner's queue, an item the owner adds or agrees
  to, or by writing to a desk session.
- **The lead's own sessions** make children of the lead (workers,
  reviewers) under ADR 0099's rules, budgets drawn from the parent's. Not
  top-level tasks: no `addsItems`.

A desk session's top-level task is the desk's on the owner's behalf. Its
first turn says `Given by: agent/desk on behalf of owner`.

### 4. The queue's agents

`dispatcher.queue.agents` lists the agents an item may name, each one
that takes messages (`takesMessages`, which the lead's entry says).
`queue.agent` stays the default and is in the list whether or not
written there. An item names its agent with `--agent NAME` (`dispatcher
priority add`, `carman queue add`); one that names none is the
default's. The chart refuses a name in the list that does not take
messages; the dispatcher refuses an item naming an agent outside it,
saying the list.

ADR 0115 holds for an agent's item: an agent adds one for itself, or for
an agent whose `writtenBy` names it. The owner and his machine name any
agent in the list.

The rest of the queue goes by the item's agent. It is recorded on the
item and in `queue.started`. The queue sends the item there and waits on
its task where that agent is a lifecycle agent. `ownWork` lets the agent
the queue sent an item to (by `queue.started`) say it finished it while
that agent is still in the list. ADR 0095's rule for an agent the queue
no longer sends to holds for each. Admission, the models, the hard rule
and `queue.running` are the queue's, for all agents together: with
`running: 1`, a long lead item holds up the assistant's. That is the
owner's order; he raises `running` to run them side by side.

### 5. What changes in the records

- **A queue item an agent added makes a task given by that agent.**
  Today the queue's message is the owner's, so the task's creator is
  `owner`, and only the brief's first words say an agent added it. The
  task made of a queued message with `added_by` records the creator as
  `agent/NAME` on behalf of the owner, so `Given by:` tells the truth
  (section 6).
- **A top-level task made by a session tells that session when it
  ends**, with its first line and how to read its report, while that
  session is running. A closed standing session is not told. Telling it
  would make its pod open it again and start a turn unattended (ADR
  0053), once for each task. The end is recorded either way
  (`lifecycle.task.told`, or not told and why), and the owner's view
  shows it.
- **An interactive agent's pod names its session to create a task**
  (`dispatcher task create` from the standing pod without one is
  refused). Without one the task has no creator session: nobody is told
  of its end, and any caller of that agent may cancel it.
- **A ceiling on an agent's budgets**: `addsBudget: N` on an entry with
  `addsItems`, the largest budget (weighted tokens) a top-level task or
  item it makes may name. One that names more is refused, and one that
  names none takes the lesser of N and `sessions.messageBudget`. Unset:
  as today, unbounded. ADR 0115 noted this gap; it matters more once a
  budget buys the company's tools.

### 6. What goes out as the owner

What the lead writes where people read it (a chat message, a comment, a
ticket, a pull request's text, a document) appears as the owner or his
tools. The rule:

- Only the owner's own words (a task `Given by: owner`, or his machine)
  may ask for something to go out as him. Nothing goes out as him
  unreviewed unless his own words in the brief say so for that thing.
- Any other giver (`agent/desk on behalf of owner`, `session/...`, an
  item an agent added) gets a draft. The draft goes in `/share` and the
  owner is told with `notify-owner`. A brief cannot waive the review.
- The lead has no credential kept for posting as the owner (section 1).
  The code host's credential at the proxy is every agent's: a branch or
  pull request it opens is under that credential's account. So merging
  is for the brief to ask for in the owner's own words (the skill).

The skill says this. Under option A the lead's cloud identity reads
only.

### 7. What the owner sees and does

- `carman queue` and `carman top`: items with their agent, and task
  trees with each task's state, progress line, tier and tokens.
- `carman go`: to any lead task's session, woken for him (ADR 0104).
- `dispatcher task extend|cancel`, `carman queue drop|again`, as for any
  task and item.
- A lead task's finish line is what his list shows. The skill has it
  tell him with `notify-owner` where the result needs his eyes.

### 8. The skill `leading-a-task`

It is the installation's (its `skills/`, ADR 0089), for the lead and any
agent that runs tasks. It covers planning, children and their limits,
budgets and warnings, a review of each change, waiting, the hand-over,
merging, what goes out as the owner, a refused action, reporting,
cancellation and follow-ups. A draft goes with this ADR's review.

## Considered

**One interactive agent that also runs tasks** (this ADR's first draft).
It needs no second entry and no cloud-side binding, and it keeps the
desk's own account. Its review found that the code decides by an agent's
single kind in many places, and the mixed agent breaks them:

- every wake of a task session after its first start would wait "no-job"
  (`start` checks the agent's class first);
- going by session in `Act` would let a task's pod act as a person's
  closed session;
- a task the owner had gone into would be sent to the standing pod to
  reopen and stall;
- peers' `Standing`, and so `carman go --new`, could pick a task's pod;
- the desk's `addsItems` would let its headless tasks start top-level
  tasks;
- the person's env (write grants, commits in his name) would reach
  headless runs;
- a task's pod could read and take messages to the agent's name;
- the scripts would read the template as a job;
- the dispatcher's start window would reach the person's hooks.

Each fix is a per-session decision in code that today has none. It is
more code, more surface for review, and more to keep right after. The
lead costs a second entry, kept in step by an anchor, and for its own
cloud identity a binding the owner makes.

**The lead running as the desk's account** (a word letting one entry
take another's Kubernetes account). It needs no binding, but who an
agent is would be split between two names: the proxy, the meter, the
admission policy and the cloud side would see the desk where the lead
runs.

**Messages from the platform to the lead.** Rejected in 3.

## The review's findings, as they stand now

| | Finding | Now |
|---|---|---|
| M1 | A desk task's wakes wait "no-job" | Gone: the lead is a job agent with a class. |
| M2 | A task pod acts as a person's session | Gone: no pod of the lead's is the desk's. |
| M3 | A task gone into stalls | Gone: a job agent's sessions are woken by `start`. |
| M4 | `Standing` and `carman go --new` | Gone: the lead has no standing pod. |
| M5 | Headless `--top` | Closed: the lead has no `addsItems`; the trial checks the refusal. |
| M6 | The person's env in headless runs | Closed: the lead's env is its own. |
| M7 | A brief waives the review | Closed: section 6 and the skill. |
| S1 | A task reads messages to the agent's name | Gone for the desk's. Among the lead's own tasks it is as for the assistant today: a message to `agent/lead` is made a task at once. |
| S2 | The creator-told reopens a closed session | Closed: told only while running (5). |
| S3 | Slice order | Moot: no template. New order below. |
| S4 | The account and the shared folder | Closed: the lead has no `hostPaths`; its account is the owner's choice (2). |
| S5 | Admission lists are unions | Holds under option B only: slice 5 before B. |
| S6 | $2 a turn | Closed: `budgetUSD: 15` on the lead. |
| S7 | The platform's grant is transitive | Closed: the platform is not in `lead.writtenBy`; `addsBudget` (5). |
| S8 | Pool limits | Stated in 1; the skill says how many children run at once. |
| S9 | Scripts read `cronjob/agent-NAME` as a job | Gone: the lead is a job. |
| S10 | Tests for the mixed agent | Gone; the trial (slice 4) covers what remains. |
| C1 | The start window reaches the person's hooks | Gone: no desk pod is the lifecycle's. |
| C2 | `proxyLimit` shared | Closed: per agent, the lead's own (1). |
| C3 | One running place for the queue | Stated in 4. |
| C4 | A task made with no session | Closed: a session is required (5). |
| C5 | Auto mode by model | Measured: auto ran on each tier's model. |

## Consequences

- The owner gives the company's tools a headless agent. With option A
  its cloud identity only reads. Its sessions can do in the company's
  tools what their MCP servers allow, as the desk can, under auto's
  classifier and the skill.
- The desk is unchanged but for `addsItems` (and `addsBudget`): its
  sessions start lead tasks and are told of their end while running.
- Two entries carry the company's tools. The anchor keeps their servers
  and plugins in step; `for:` lists, `writtenBy` and limits are each
  entry's own, on purpose.
- A queue item an agent added now shows that agent as its task's giver,
  for the assistant too. A session of the assistant reading `Given by:`
  sees the truth where it saw `owner` before.
- Not done: what the owner says in a lead task he has gone into is not
  recorded in memory as his word (ADR 0097 is the dreamer's). Nothing
  bounds a task's spend in the company's tools apart from its budget.

## Implementation plan

Each slice on its own `slice/` branch, merged when `scripts/test.sh
--strict` passes, its tests naming the requirement they check. Costs are
rough, in weighted tokens, for the build on the work tier and its
reviews (scoped reviewers on the risk surfaces and one work review). The
trial runs on the stand-in and uses no model.

1. **`permissionMode` on a job entry.** The chart's word (ADR 0093's
   check: a word of both kinds; refused on a job whose tools are not
   `all`), `CMEM_ROUTINE_PERMISSION_MODE`, and `cmem routine --flags`
   giving `--permission-mode MODE`. Files:
   `charts/carman/templates/_helpers.tpl`, `agents.yaml`,
   `internal/cli/routine.go`, tests, chart checks in `scripts/test.sh`.
   About 5M.
2. **The queue's agents.** `queue.agents` (the chart and its check),
   `Item.Agent`, `--agent` on `priority add` and `carman queue add`, the
   list and ADR 0115's rule at the add, the queue sending and waiting per
   item, `ownWork` by `queue.started`, the agent in `priority list` and
   `carman top`. Files: `charts/carman/templates/dispatcher.yaml`,
   `internal/dispatch/budget`, `cmd/dispatcher/queue.go`, `priority.go`,
   `main.go`, `cmd/carman/views.go`, `top.go`, tests. About 15M.
3. **The records** (5): a queued item's giver, the creator told while
   running, a session required to create from an interactive pod,
   `addsBudget` (the chart's word and `DISPATCHER_ITEM_ADDERS`). Files:
   `internal/dispatch/lifecycle/records`, `cmd/dispatcher/runner.go`,
   `lifecycle.go`, `internal/dispatch/budget`, the chart, tests. About
   12M.
4. **The trial**, `scripts/check-lead-tasks.sh CONTEXT`: a trial
   installation (ADR 0054, its own proxy and meter before the stand-in,
   ADR 0068) with an interactive agent that has `addsItems` and
   `addsBudget`, and a lifecycle agent whose `writtenBy` names it. In one
   run:
   - the standing session makes a top-level task for the lead, and one
     over the budget ceiling is refused;
   - the lead's session makes a child, which finishes and wakes it, and
     a `--top` from it is refused;
   - the parent finishes, and the running standing session is told; a
     closed one is not told and is not reopened;
   - a queue item naming the lead makes its task, `Given by` the agent
     that added it;
   - a message to the interactive agent by name still reaches its
     standing session;
   - the lead's pod has its own env and none of the other's node
     directories, and the meter counts it as the lead.

   The trial's lead names no `permissionMode` (so `bypassPermissions`):
   auto's classifier asks a model, which the stand-in is not, and
   `default` refuses headless the commands the stand-in's script runs.
   Slice 1's flags are checked by Go tests, and the classifier's behavior
   is what the measurement above recorded. About 15M.
5. **Only before option B: the admission policy by agent.** A session
   Job's account and node directories are tied to its `agent` label in
   the policy's CEL, with a `chartcheck` case. Files:
   `charts/carman/templates/dispatcher-admission.yaml`,
   `internal/chartcheck`. About 8M.
6. **Documents**, in each slice that changes the design: `DESIGN.md`
   (the queue, the lifecycle's records), `CLAUDE.md` (the queue's agents,
   `permissionMode` on a job).

The total is about 47M weighted tokens for slices 1 to 4 and their
documents, and 8M more for option B. The trial has taken several runs
before passing on earlier slices; its share is the least certain.

### What the owner agrees to in the installation's definition

After slice 4 has passed and slices 1 to 3 are deployed:

- A new entry `lead`: `lifecycle: sessions`, `takesMessages: true`,
  `tools: all`, `permissionMode: auto`, `models: [work]`, `budgetUSD:
  15`, `writtenBy: [desk]`, its MCP servers and plugins by anchor from
  the desk's, an env of its own (and whether it gets any of the desk's
  write grants or commit identity: proposed none), and its cloud
  identity: A (`google: true`) now, or B with the binding he makes on
  the company's side and slice 5 first.
- Whether the lead is added to any credential's or skill's `for:`
  (proposed: none).
- On the desk: `addsItems` (10 a day proposed), `addsBudget` (50M
  proposed), and `addsHardItems` if desk sessions may start lead tasks on
  the strongest model.
- `dispatcher.queue.agents: [assistant, lead]`, and whether
  `queue.running` goes above 1.
- The skill `leading-a-task` in `skills/`, for the lead and the
  assistant.
