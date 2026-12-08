# 0108: Where sessions are bound to accounts, work waits only when no account it may go to has room

Status: Proposed (2026-12-07). The owner, on usage being use-or-lose:
"we're not rewarded nor penalized for unspent inference"; asked whether
the queue should be held only when no account has room: "yes". Amends
ADR 0079 (the queue's usage rule), ADR 0060 (the curve, as the admission
rule applies it) and ADR 0088 (what the queue and the admission rule
judge where bindings decide).

## Context

ADR 0088 made the queue's holds and the admission rule judge the account
a new session would be placed on, in place of the account held. That is
one account: the first in the bindings' order with room by their own rule
(the five-hour window under its ceiling, the week under 98%). The queue
then held an item when that account's week was ahead of its line to the
weekly reset (ADR 0060's line), whatever the other accounts had.

On the installation, account a's week was at 39% against a line of 34%,
and the queue held its item, expected to start some eight hours later,
while account c (the one the proxy held) was at nothing of its week and
five-hour window, and account b at nothing of its week. Live bindings
would have placed work on a anyway, and moved new sessions to c and b
when a filled. The pacing line exists so that work that can wait does
not spend a week before its time and leave the owner without room. With
several accounts, the owner's room is the room of all the accounts his
sessions may be placed on. A week on one account ahead of its line takes
nothing from him while another has room, and room left unused at a reset
is lost.

## Decision

**Where bindings decide, an item or a low-priority task is admitted when
at least one account a new session of its model may be placed on has
room.** On an account, room is what it was for the one account judged
before: the item's model not refused there, its weekly windows (the
seven-day one, and the model's own week) at or under their line, and its
five-hour window under the plan's ceiling (the queue); the admission
rule's own test, threshold or curve, for a task below its priority.
Where nothing is known of any account in the list, nothing is held, as
before. An account never read is not counted while another account's
standing is known: one whose credential never works stays in the list
unread, and if it counted as room the queue would stop pacing for as long
as it is configured. One whose readings stopped (none in the admission
rule's two hours) is the same, there. The reason names it as not counted.

**The accounts judged are the bindings' own.** The meter says, beside
where a session new now is placed (`placing`, `placing_of`), every
account it may be placed on (`placeable`, and `placeable_of` for a model
whose list differs because an account's limit for that model alone rests
or is spent): those that do not rest for the model and have room by the
bindings' rule, in their order, then those never read; with none, the one
the bindings fall back to, alone, and that no account has room
(`placeable_none`, by model). The first in the list is where the session
is placed. The queue and the admission rule read one list, from one
function, and the queue takes the account placed on and the list from the
meter's one word, so neither judges an account the bindings would not
use, and the account a session is placed on is always one of those
judged. A meter that says only `placing` gives that account alone, which
is ADR 0088's rule.

**Where the bindings have room nowhere, the queue holds.** The bindings'
rule has a five-hour ceiling of its own
(`egress.model.accounts.fiveHourCeiling`) beside the plan's that the
queue applies (`dispatcher.plan.fiveHourCeiling`); the two may differ.
When the meter says no account has room for a session of the item's model,
the item is held whatever the queue's own tests say of the account the
bindings fall back to, and the reason says so: "no account has room for a
new session by the bindings' rule ...; the one a session would go to is
account a: ...". The admission rule judges that account as before, so
that work above its priority still runs.

**A held item names each account and why.** "no account a new session may
be placed on has room: the seven-day window of account a is at 39%, ahead
of its line ...; the five-hour window of account c is at 90%, at the
ceiling ...". With one account judged, the reason is as before.

**Without bindings, in shadow, or when the meter has said nothing for five
minutes, the account held alone is judged, as before.**

## Consequences

- The session goes where the bindings place it, which may be the account
  ahead of its line: the item is admitted for c's room and runs on a. That
  is meant. The bindings send new sessions elsewhere once a's five-hour
  window reaches their ceiling or its week 98%, and the owner's sessions
  go to the accounts with room. Nothing is steered toward the account
  under its line; a binding that preferred it would change where the
  owner's own sessions go, and is not done here.
- The line now paces the accounts together: work that can wait is held
  only once every account a session may go to is ahead of its line, at
  its ceiling, or refuses the model.
- Where the plan's ceiling is lower than the bindings', an account may be
  over the queue's ceiling and still be where a session is placed; the
  item is admitted for another account's room and runs there all the
  same, as with the week.
- An account newly given its credential is not counted until it is
  first read (the reading job asks each account by name every hour), even
  though the bindings may place a session there before then.
- The list is of a session of no agent in particular. An account held for
  named agents (ADR 0081) is not in it: if the queue's agent had one, the
  gate would judge the pool, not that account, as ADR 0088's single
  account did before.
- `dispatcher plan` still speaks of the account held.
