# new-task-limits: An agent hands a task only to an agent it may write to, and only the owner's task has no budget

Status: Proposed (2026-12-08). Adds to ADR 0099 (tasks and their
children) and ADR 0095 (agents that add work on the owner's behalf); uses
ADR 0047's `writtenBy` as it stands.

## Context

Two reviews of the session lifecycle found two limits that the ADRs did
not state and the code did not keep.

**A child for another agent.** A session of agent A's task could make a
child naming any agent B under the lifecycle (`dispatcher task create
--agent B`). The child runs as B: B's tools, B's kept credentials at the
egress proxy (ADR 0085), the account held for B, with A's brief. The only
check was that B runs its sessions under the lifecycle. ADR 0047 says who
may have an agent do something by writing to it (the owner, its own
sessions, an answer, the agents its `writtenBy` lists), and a message to a
lifecycle agent already becomes a task of that agent (ADR 0099). The child
was a way round that rule. So was a top-level task by an agent with the
grant of `addsItems` (ADR 0095): it named any agent under the lifecycle.

**A task with no budget.** Only a task the dispatcher made of a message was
given a default budget (`sessions.messageBudget`). A task made with
`dispatcher task create` and no `--budget` had none, and so did its
children unless they asked for one: no budget held its tree, only the cap
on hand-overs. For the owner that is ADR 0099's design. For his machine's
sessions and an agent with `addsItems` (ADR 0095) nothing said so.

## Decision

**An agent makes tasks, a child of its session's task or a top-level task
by its grant, for itself or for an agent whose `writtenBy` names it.** A
child that names no agent is its parent's agent's, as before; a decision
child (`--decide`) is too. A child naming another agent is refused unless
that agent's `writtenBy` (the list the dispatcher already reads for
messages, `DISPATCHER_WRITERS`, the dreamer's `dreamer.writtenBy` among
them) names the session's agent, with a refusal that says so. The owner and
his machine make a child for any agent, as they may write to any. The
dispatcher's own tasks (of a message, of a routine) are not children made
by a session and are unchanged.

`writtenBy` rather than a list of its own: writing to an agent under the
lifecycle already makes a task there, with the sender's words as its brief,
on a model or tier the message may name. A child is no more than that and
in two ways less: its budget and deadline are drawn from its parent's, and
it counts against its parent's children and its agent's hard grant. A
top-level task an agent makes by its grant is held to the same test: it is
the owner's work, but the agent chose whom it goes to. Its own agent needs
no list, as its own sessions may write to it. A second list would let an
installation allow the child and refuse the message, which buys nothing,
and would be one more list to keep in step. An installation that wants an
agent to write to another but not hand it work has no way to say so; none
does today.

**Only the owner's task may have no budget.** A task made by anyone but the
owner (his machine's sessions, an agent's top-level task under
`addsItems`, a session's child) that names no budget and has no parent's to
draw on is given `sessions.messageBudget` (20M weighted tokens), as a
message's task is. A child under a parent with a budget is given half of
what the parent has left, as before; under a parent with none (the
owner's), the default. A budget named is kept. `lifecycle.task.created`
says `budget_default` where the default was given, here or by the
dispatcher for a message's task. The owner's tasks, and
his own children under them, may still have none.

## Consequences

- The installation's agents are not affected. Its lifecycle agents are the
  assistant and the dreamer; their `writtenBy` names only the platform,
  whose sessions are interactive and belong to no task, and which is the
  one agent with `addsItems`: its top-level tasks for either still pass. The director gives
  the assistant work through the queue, which sends a message, and a
  message's task is made by the dispatcher (unchanged). A `--decide` child
  is its parent's agent's on the hard tier, which this does not touch. No
  values change is needed.
- A session that wants another agent's help and may not hand it a child
  writes to the owner, or to an agent that may write to the other; the
  refusal says so.
- The owner's machine's top-level tasks now carry a budget unless one is
  named. The owner raises a task's with `dispatcher task extend`.
- Under a task with no budget, a child's default can be raised by its
  parent's session without bound: `task extend` gives a child from its
  parent's remainder, and the owner's task has no budget to run out of.
  The owner bounds that tree by giving its root a budget.
- Not done: a budget an agent names is not bounded. An agent with
  `addsItems` may name a top-level task's budget of any size; the grant
  counts tasks, not tokens. A ceiling per grant would be a further value on
  the entry.
- Tests: `TestR2ASessionMakesChildrenOnlyForAgentsItMayWriteTo` and
  `TestR7ATaskMadeByAnyoneButTheOwnerHasABudget` in
  `internal/dispatch/lifecycle/records`.
