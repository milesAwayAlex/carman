# 0120: The dispatcher's own wakes are not held by the run limit, and an agent's task that names no budget gets its ceiling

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

1. **A wake the dispatcher sends because of an agent's act counts
   against the session whose act caused it. A wake the dispatcher sends
   of its own accord is not counted, and is never held by the limit.**

   The limit is there to stop a session in a loop, or one told to by
   text it read, starting runs until the plan's limit. An agent's own
   message is counted against its sender, as before. The dispatcher's
   message carries the causing session (`counts_as`), and a run it
   starts counts against that session. Each session keeps its own count:
   the shared `dispatcher` counter does not come back. The wakes an
   agent's act causes:
   - a forward to the session that took a task over: the original's
     sender, through any number of forwards;
   - `task ask`, told to the giver: the asking session;
   - `task extend` by a parent, told to the child: the parent's session.
     An equal `--deadline` or `--children` is not refused, so this can
     repeat. The owner's extend counts against nobody;
   - a `dispatcher watch` notice when the watched session goes idle: the
     watcher;
   - what `/v1/limited` tells watchers and unanswered senders, past a
     session's first stop in five hours: the session the pod said
     stopped. A pod may call it again with a fresh key, and that repeat
     is its own act. A session's first stop in five hours is the plan's
     and is told uncounted, so a genuine stop spends nothing of the
     stopped session's count, however many parties wait on it. The
     uncounted stop is claimed once per five-hour window
     (`session.limited.free`), and the next one is allowed only five
     hours after it, so of a burst of calls at once only one is told
     uncounted. A stop recorded before stops said their time ages by
     its stored time;
   - the notice that a timed message was not sent: whoever asked for it.

   A timed message at its time, and a message sent again after the
   plan's limit, are sent as their original sender and count against it,
   as before. A loop of asks and extends between a parent and a child is
   therefore held at the limit, on each side's own count.

   A held ask or extend is said in the command's answer, as a held
   message is in `dispatcher send`'s: the acting session is running, so
   telling it costs no run. A held ask is not counted as asked, so the
   session may ask again at once, rather than being refused for an hour
   with no word of the hold. Other held notices (a watch's, a stop's
   tells, a timed message not sent) are recorded as `message.held` and
   wait for `dispatch lift`; nobody is told.

   What the dispatcher sends of its own accord stays uncounted. Each has
   a bound of its own:
   - a child's end: once per child. Children are at most `maxChildren`
     each, counting finished ones, and the tree is three deep: with the
     default 10, at most 110 parent wakes per top-level task;
   - revive: three tries, after 2, 8 and 32 minutes. A turn that ends
     well resets them, so a session that breaks its own harness gets at
     most one revive per two turns;
   - the nudge: asked once, then the owner is told. It is armed again
     only when the task changes, after 30 minutes of nothing: at most
     about 48 a day per task;
   - a decision's escalation: once per decision task;
   - a hold at a limit, and hand-over asks: once per hold, with
     hand-overs at most `sessions.handover.max`;
   - limit warnings: once per threshold;
   - a follow-up stopped at its budget: once per follow-up;
   - a hand-over request withdrawn: once per request, and only after the
     owner lifted the limit that made it;
   - tasks still held under a task given more: once per extend, to the
     extender itself, which is running;
   - a session cut by an error of the API: five tries at most, the wait
     doubling (ADR 0080).

   Messages that never start a run are not counted, as before: those to
   a running session, and notices that never wait.

   A forward held on its sender's count is now told to that sender,
   once, where telling costs no run, with how to have it lifted. Before,
   it was held silently on the `dispatcher` count.

2. **An agent with `addsBudget` that names no budget gets that
   ceiling.** This covers a top-level task, a queue item or a message's
   task. An agent with no ceiling gets `sessions.messageBudget`, as
   today. A named budget above the ceiling is refused, as today.
   Children are unchanged: they are given what ADR 0115 gives them. The
   ceiling is what the installation already let the agent give on the
   owner's behalf, so the default spends nothing he had not allowed.
   `lifecycle.task.created` still says `budget_default`.

Neither changes the chart's defaults. The chart now refuses an agent
named `dispatcher`, the name of the dispatcher's own messages.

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

## Later work

- **A genuine second stop within five hours is counted.** A plan's
  window starts at first use after its reset, not at the stop, so a
  session under heavy work can really stop twice in five hours. The
  second then spends some of the stopped session's count, and where
  that count is spent, its watchers and senders are held. Using the
  previous stop's reset time instead would let a pod that writes its own
  words choose a near reset, so the five-hour rule stays.
- **A held ask, asked again, is held again.** A held ask is not counted
  as asked, so the session may ask again at once. While its count is
  spent, each repeat is another held message, and a lift delivers them
  all at once. The client's words could tell it to wait for the lift or
  for its count to free, instead of inviting a repeat.
- **Nobody is told of a held notice.** A held watch notice, a stop's
  tells or a timed message not sent waits for `dispatch lift`, and
  nothing tells the owner that a lift waits.
- **Watching needs no right.** `dispatcher watch` needs no right over the
  session it watches, and nothing caps how many watches there are. The
  count now bounds the wakes a watch causes. Whether watching should
  need `writtenBy` is open.
- **Answers are uncounted.** One received message can be answered any
  number of times, each at depth 1, and each answer can wake its
  addressee. This was so before this ADR; only the addressee's budget
  bounds it.
- **The count is per session, not per agent.** Every child and every
  follow-up session starts with a fresh count. This was so before.
- **No test lists every sender.** Nothing tests each place that sends as
  the dispatcher together with whether it counts, so a new place could
  be added without deciding.

## Considered

- **Raising `runsPerSender` to about 200**, the audit's stop-gap. This
  keeps one shared counter for unrelated agents' wakes and still ends at
  the owner. Not chosen.
- **A limit on dispatcher wakes per addressee.** This would bound
  every row above without a shared counter. It also holds a session's
  wakes that it did not cause itself, such as its children's ends.
  Counting against the cause holds the session that loops. Not chosen.
- **Making the desk always name `--budget`.** This depends on every
  maker remembering it, and the ceiling is already the owner's word on
  what it may give. Not chosen.
