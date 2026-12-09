# new-unattended-limits: The dispatcher's own wakes are not held by the run limit, and an agent's task that names no budget gets its ceiling

Status: Proposed (2026-12-09). Amends ADR 0117 (an item's, top-level
task's or message's task's budget when it names none) and the run limit
on messages (DESIGN.md, Messages). ADR 0115's children are unchanged.

## Context

The owner, 2026-12-09: "i want the agents to be able to work without me.
make sure the caps are high enough." An audit of every limit that can
hold an agent's work while he is away found two that leave headless
work waiting for him.

1. **The run limit counts the dispatcher's own messages.**
   `dispatcher.messages.runsPerSender` (24 runs in `runsPeriod`, three
   hours) counts every run a message starts, for any sender but the
   owner, answers excepted. The dispatcher sends as `dispatcher`: a
   child's end told to its parent's session, revive's "your last turn
   did not finish", nudges, and the escalation and hand-over notices.
   All of these share one counter for the whole installation. With the
   limit at 2, the audit's probe saw the third dispatcher wake held
   (`message.held`). Past the limit every later wake, for every agent,
   waits until the owner runs `dispatch lift dispatcher`: a lead task
   never hears that its child finished, and the nudge that would notice
   the stall is held too. Three lead tasks with four children each,
   finishing within three hours, plus revives, come to about 15 to 25
   wakes.

2. **A task that names no budget gets less than its maker's ceiling.**
   An agent with `addsBudget` that names no budget gave
   `min(addsBudget, sessions.messageBudget)`: with the desk's 100M
   ceiling and the 20M default, 20M. The audit measured one slice with
   its reviews at 5 to 15M weighted tokens, and a multi-slice piece at 30
   to 40M (the 0117 builder used 18.2M, the 0118 builder 26.9M). A
   top-level task at its budget is held and asks its giver, who is the
   owner.

## Decision

1. **The dispatcher's own messages are not counted against the run
   limit, and are not held by it.** The limit is there to stop a
   session in a loop, or one told to by text it read, starting runs
   until the plan's limit. The dispatcher's messages are bounded by its
   own rules (one tell per child's end, revive's backoff and its three
   tries, the nudge's schedule). An agent's message is still counted
   against its sender, as before. A message the dispatcher sends on for
   another sender (a forward to the session that took a task over)
   counts against that sender (`counts_as` on the message), so the
   forward is no way around the limit.

2. **An agent with `addsBudget` that names no budget gets that
   ceiling.** This covers a top-level task, a queue item or a message's
   task. An agent with no ceiling gets `sessions.messageBudget`, as
   today. A named budget above the ceiling is refused, as today.
   Children are unchanged: they are given what ADR 0115 gives them. The
   ceiling is what the installation already let the agent give on the
   owner's behalf, so the default spends nothing he had not allowed.
   `lifecycle.task.created` still says `budget_default`.

Neither changes the chart or its defaults.

## Consequences

- A dispatcher wake held under the old rule is released by `dispatch
  lift dispatcher`. The audit found none: all 18 counted runs in the log
  were from sessions. After the change, no new ones are held.
- A desk hand-over without `--budget` can now spend up to 100M before it
  asks the owner. The budget's 80% warning and the per-turn
  `budgetUSD` still apply.
- `budget.Service.MessageBudget` is gone. The queue's item keeps
  budget 0 where its agent has no ceiling, and the task made of it takes
  the message budget.

## Considered

- **Raising `runsPerSender` to about 200**, the audit's stop-gap. This
  keeps one shared counter for unrelated agents' wakes and still ends at
  the owner. Not chosen.
- **Counting the dispatcher's wakes per addressee task.** This bounds
  something the dispatcher's own rules already bound. Not chosen.
- **Making the desk always name `--budget`.** This depends on every
  maker remembering it, and the ceiling is already the owner's word on
  what it may give. Not chosen.
