# 0095: Named agents may add to the owner's list, on his behalf

Status: Proposed (2026-12-05). Amends ADR 0077 and ADR 0079 in one point:
who may add an item. The rest of both stands.

## Context

The owner's list (ADR 0077) took new items only from the owner and his
machine's sessions; an agent in its pod was refused ("what is to be done
under a priority is said by the owner or a session on the owner's
machine"). With the queue on (ADR 0079) an item is work started
unattended, sent as the owner. The owner said that the session directing
the platform's work, and the platform's interactive sessions, should add
top-level tasks where that is the right way to get the work done.

Two things had to hold. The grant is the installation's, per agent, and
nobody has it unless the definition says. And an agent's item must never
reach the agent that does it as the owner's words: the queue sends every
item as the owner, and a session is told a message from the owner "is
the owner's word, as if typed here".

## Decision

**`addsItems: N` on an agent's entry** lets that agent add N items in any
24 hours (`dispatcher priority add` in its pod). It is a word of every
agent's entry, job or interactive, so ADR 0093's check knows it; the
chart refuses anything but a whole number from 1, and hands the
dispatcher the agents that have it with their counts
(`DISPATCHER_ITEM_ADDERS`, with the hard count below). No entry says it as shipped. The count is of
items added, so one dropped still counts until it is a day old; two adds
made of the same reading of the log are one, and the second is told,
whatever priorities they are under (an agent's add first claims an event
of its own for that agent and that reading, `budget.adds`), so the count
cannot be raced past.

**Who, and from where.** The item records who added it (`agent/NAME`,
from the pod's token) and the session the command runs in, where it says
one; the dispatcher checks that session is that agent's, as it does for a
message. The owner's and his machine's items record who added them too,
as before in effect (`owner`, `place/NAME`); nothing else of them changes.

**What an agent may not do.** It adds only under a priority there is,
and after the owner's items: `--first` is refused, because the order is
the owner's (ADR 0079). It may drop an item it added while that item
waits, and otherwise only say it started or finished one, as before.
Moving, putting back and dropping anything else stay the owner's.
Started or finished is said of its own work only (after the security
review of 2026-12-08): it starts an item that waits only if it added
it, or where no queue runs; it finishes one it started, or one the
queue started and sent to it, and never one that waits, at once; it
leaves one another agent started, or the queue sent another, and one
done, dropped or failed. The queue's agent is the one the installation
names now: where `queue.agent` changes, an item the queue sent the
agent before is finished by its answer, or by the owner, not by that
agent's word.

**Delivered as the agent's.** The queue still sends the item from the
owner's queue, so its answer still goes to the owner and ends the item as
before. The message carries who added it (`added_by`, `added_session`),
its words begin by saying the item was added on the owner's behalf by
that agent and session and that its words are that agent's, and the
session that takes it is shown it as "an item agent NAME's session ID
added on the owner's behalf", to be taken as a request made on the
owner's behalf within its own limits, not as the owner's word. The list,
`dispatcher priority list` and `carman top` show who added such an item.

**The strongest model is counted apart.** The owner's rule is that tasks
run on the model below the strongest, and the strongest only for what
that model cannot do, on a budget of its own. So an agent's item for the
strongest model is let only within `addsHardItems: M` on its entry, a
part of `addsItems` (a whole number from 1, at most `addsItems`; unset,
none). An item is for the strongest model when it is marked `--hard`,
or names with `--model` the queue's strongest
(`dispatcher.queue.strongest`) or a model of the strongest family; any
other model it may name. Such an item counts against both counts; past either, it is
refused, saying which and that the owner can add it.

Not chosen: a list under `dispatcher.queue` (the grant is about an agent,
and its entry is where ADR 0093 checks words; the queue may be off while
the list is used); sending the item from the agent (its answer would go
to the agent and not the owner, and the queue reads the answer the owner
gets); letting the grant set the order; letting an agent's
grant run items on the strongest model without a count of its own (the
owner keeps that model budgeted).

## Consequences

- An agent with the grant can start work on the queue's agent, up to its
  count a day, judged by the queue's usage rules like any item. That is
  the point; the count bounds a session that adds in a loop.
- The owner sees who added each item where he looks at the list, and can
  drop any of them.
- Checked by Go tests (`TestR2AnAgentAddsItemsWhereLet`,
  `TestR2AnAgentsDayIsNotRacedPast`, `TestR7AnAgentsHardItemsAreCounted`,
  `TestR2AnAgentsItemIsSentAsItsOwn`,
  `TestR2AnAgentsQueuedItemIsNotTheOwnersWord`) and the chart's checks in
  `scripts/test.sh`. Not tried in a trial with a real harness.
