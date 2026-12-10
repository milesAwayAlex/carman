# new-maker-extends: The agent that made a top-level task on the owner's behalf may give it a later budget, within its addsBudget, or a later deadline

Status: Proposed (2026-12-10). Amends ADR 0102 in who gives a top-level
task more, and ADR 0117 and ADR 0120 in what `addsBudget` bounds.

## Context

ADR 0102 lets three parties give a task more (`dispatcher task extend`):
the owner, his machine, and the session of its parent task. A top-level
task has no parent, so only the owner gives it more. ADR 0117 and ADR
0120 let an agent with `addsItems` make top-level tasks on the owner's
behalf, each with a budget of at most its `addsBudget`.

On 2026-12-10 the desk made a top-level task for a lead agent under its
`addsBudget`. The task spent its budget and was held for the owner. The
owner raised the desk's `addsBudget` tenfold and told the desk to give
the lead more. The desk's `task extend` was refused: "a task is given more
by the owner, his machine, or its parent task's session". Every raise of
such a task was therefore the owner's to make by hand, though he had
already allowed the agent to give a task that much on his behalf.

## Decision

1. **The maker gives a later budget or deadline.** A top-level task made
   by an agent on the owner's behalf (its creator `agent/NAME`, on behalf
   of the owner: `task create` with no parent, or a message from that
   agent made into a task under its grant) may be given more by any
   session of that agent, not only the one that made it, since that
   session may have ended. A job agent's pod, which has no session, may
   give it more as well.

2. **Within `addsBudget`, as making the task would be.** `addsBudget` is
   the largest budget of a task the agent makes (ADR 0117, ADR 0120). The
   whole new budget the maker gives is held to it, so the extension,
   added to what the task had, is counted as what the agent adds. A
   budget past it is refused, and the refusal names the room left:

   > a budget of 6000 weighted tokens for task T is more than the
   > installation lets agent/desk give a task it makes on the owner's
   > behalf (addsBudget: 5000); its budget is 2000, so there is room for
   > 3000 more: give at most --budget 5000, or ask the owner

   At the ceiling (or past it, where the owner gave more), the refusal
   says there is no room and to ask the owner. An agent whose entry has no
   `addsBudget` gives as it could make: any budget. A deadline has no
   ceiling, as it has none when the agent makes the task. The maker gives
   more, not less. An agent whose `addsItems` was taken away gives nothing
   more: the task is the owner's again.

3. **Only budget and deadline.** More children, and children on the
   strongest model, stay the owner's. A task held at the cap of
   hand-overs goes on as it is when the owner lets it, not the maker. A
   task held at its budget or deadline goes on when the maker's grant
   lifts the limit, as with the owner's grant, but the maker's grant does
   not reset the count of hand-overs the cap counts: it counts from when
   the owner (or a parent's session) last let the task go on. A task
   handed over as many times as the cap since then is the owner's to let
   go on, whether the cap or a limit holds it; otherwise a maker's later
   deadline at each hold would let a looping task go on without end. The
   maker gives a later deadline, not an earlier one.

4. **What stays as it is.**
   - A child: its parent's session gives it more, as before, whoever made
     the top-level task above it.
   - The owner's tasks, his machine's, the dispatcher's own (a routine's
     tick, the dreamer's questions) and a queue item's task: the owner's.
     A queue item's task has the owner as its creator, and the agent that
     added the item is recorded apart (ADR 0117), so it is not the
     agent's to extend.
   - An attended agent's top-level task, the owner's conversation (ADR
     0118): the owner's. No agent can make one, and the check holds even
     where the entry became attended later.
   - The task's own session, and a session of a task under it, give it
     nothing: an agent's top-level task for itself would otherwise raise
     its own budget. They ask, as before (`dispatcher task ask`). A call
     that names no session is refused while any live session of the agent
     works under the task.

5. **Recorded and counted as now.** `lifecycle.task.extended` says `by`
   (`agent/NAME`) and `by_maker: true`; the task's interventions name the
   agent. The live session's notice that it was given more ("Task T was
   given a budget of N weighted tokens by agent/desk. Go on with it.") is
   counted against the giving session's runs (ADR 0120), as a parent's
   is. The tasks under it that are still held are told to the giving
   session.

6. **The owner is told who else may.** When an agent's top-level task is
   held at its budget or deadline and the owner is told, the notice adds
   that the agent which made it may give it a budget within its
   `addsBudget`, or a deadline, too.

## Consequences

- A lead's task made by the desk goes on when the desk gives it more,
  within what the owner already allowed the desk to give a task. Raising
  `addsBudget` is how the owner lets the desk give more.
- A maker can raise one task several times, each time up to the ceiling,
  not past it. Over a day an agent may hold up to `addsItems` tasks each
  at `addsBudget`, as it could before by making them at that budget.
- The run limit bounds a loop of extends from one session, as it bounds
  a parent's (ADR 0120).

## Later work

- **The ask still goes to the owner.** A top-level task's session that
  asks for more (`dispatcher task ask`) asks the owner, who then tells the
  maker. The ask could go to the maker's latest live session instead,
  with the owner as the fallback.
- **The maker is not told its task is held.** Only the owner is told at
  the limit; the maker learns when the owner tells it or when it looks.
- **A queue item's adder.** The agent that added a queue item is not its
  task's maker. It could be given the same right within its `addsBudget`,
  if the owner wants items treated as the agent's own tasks.
