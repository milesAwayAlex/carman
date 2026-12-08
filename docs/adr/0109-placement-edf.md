# 0109: A new session goes to the account whose room for its model expires soonest

Status: Proposed (2026-12-07). Amends ADR 0088 (the order in which a new
session's accounts are tried). Built in shadow: the rule of ADR 0088 still
places, and where this rule would have placed each session is recorded
beside it. It decides only where the installation says
`egress.model.accounts.placement: soonest-reset`. ADR 0088 records the
owner's "in general the 5-hour bound accounts should be preferred over
the 7-day ones"; this rule drops that preference. It goes live on his
word, not by this record.

## Context

ADR 0088 places a new session on the first account with room in an order:
accounts whose answers carry a five-hour window first, then the week that
ends soonest, then by name. The reason given was that an unused five-hour
window is lost within hours, while a week's room is not. The owner has
since said that usage is use-or-lose and that Fable's own week is to be
spent to 99%. Other rules were proposed: the owner's
"(tokens remaining)/(time till reset)*(number of active agents) per model
tier", a largest-deficit rule (required rate less the burn the account
already carries), and ADR 0077's rule 3 (room ÷ hours to the reset).

These were compared by replaying the dispatcher's log from 2026-11-27
08:00 to 2026-12-07 06:40 UTC: three accounts, one of which changed plan
mid-week and lost its five-hour window; two early resets; one account
added on 12-05. The same work was replayed at the same times: each
session's spend in list-price dollars, by model, from `model.usage`. Each
rule placed sessions at first sight and after a lapse, moved them only on
a refusal, and was charged in points at each account's measured price per
point (ADR 0105). The replay of the real routing tracks the readings
within 2 to 5 points of the week after 12-01. The full report and the
scripts are in the platform agent's share (`/share/placement.md`,
`/share/placement-replay/`).

What it found:

- At the logged demand, every rule loses about the same room at resets,
  $2.35k to $2.65k of shared week over the ten days. Of the room the
  accounts were given, about a third was used. The loss is set by how much
  work there was, not by where it went. Fable's own weeks on the two older
  accounts were spent to 100%.
- With 1.5× and 2× the demand, compared over nine shifts of the demand in
  time and paired, the soonest-expiring room first (earliest deadline
  first, or first-expired-first-out) matched a fluid bound in which
  requests move freely. The rule of ADR 0088 lost $150 to $260 more and
  moved twice as many sessions (27 against 14 at 2×). The cause is its
  first criterion: a five-hour window is a rate cap, not a store that
  expires. A week holds about seven five-hour windows of the 34 it spans,
  and an account with no five-hour window is put last whatever its
  deadline.
- The largest-deficit rule lost the most room in every scenario and every
  shift: $230 to $260 more than the soonest reset. The owner's formula
  lost $40 to $80 more. Both spread work in proportion to room ÷ time.
  That is water-filling, which is right when the work exceeds what every
  account needs to reach its target. Below that, it spends room that lasts
  while room that expires soon is lost. Rule 3 ranks the same way.
- Keeping Opus off the shared room an account's Fable room needs (ADR
  0105's reserve) changed no placement on this data. Neither did
  projecting the burn already bound to an account.

The replay depends on its assumptions. Work that stalled is dropped, not
done later. Work never done because of a limit is not in it. Accounts
before 12-03 are attributed as ADR 0105 §2 says. Readings are taken as
perfect.

## Decision

**The order.** Among the accounts a session may use, after those
`bindingOrder` names, the rule `soonest-reset` tries first the account
whose room for the session's model expires soonest. That is the reset of
its week, or of the model's own limit where an answer of that model gave
one ending sooner. Deadlines are taken in order and grouped: a
deadline within an hour of its group's first joins the group, so that
which accounts tie does not depend on their names. Within a group, the
account with more of that window left comes first, then by name. An account never read comes after every account
read, as before. A week whose reset has passed since its reading counts
from its next reset.

**Nothing else changes.** Room is judged as in ADR 0088: the five-hour
window under its ceiling where the account has one, the week under 98%,
the model's own limit under 97%. So is what happens when no account has
room, resting, trying a resting account, extra usage, holds and moves.
The queue and the admission rule (ADR 0108) judge the accounts
in the order of the rule that places.

**Shadow, then live.** `egress.model.accounts.placement`:

- `five-hour-first`: ADR 0088's order, and nothing more is recorded.
- `shadow` (as shipped): ADR 0088's order places. Each placement record
  (`model.binding` or `model.binding.would`) carries `rule`, plus
  `other_rule`, `other_to` and `other_why`: where `soonest-reset` would
  have placed the session and why.
- `soonest-reset`: this rule places, and the five-hour rule's choice is
  recorded beside it the same way.

`dispatcher account` says, for the last 24 hours, where the other rule
would have placed the sessions and how many of them on the same account,
a line for each rule recorded as the other (both, in the day after the
setting changes). A placement that is the hourly try of a resting account
is no rule's choice, and carries no other rule.

Edge cases, as built:

- *An account with no five-hour window* is ordered by its deadline like
  any other, and has no five-hour check.
- *A mid-week reset* leaves the reset time and empties the window: the
  order is unchanged, except among accounts that share its deadline, where
  more room comes first.
- *A plan change* (a window gone, prices changed) changes nothing the rule
  reads: it reads percentages and resets from the answers.
- *A new account* is ordered once an answer gives its resets, and until
  then is tried only when no account read has room.
- *The owner's reserve* (ADR 0077 rule 1) is not part of placement. It
  stays with the plan and the queue.

Not chosen: the owner's formula, the largest deficit and room ÷ time, for
the reasons above; a projection of the burn bound to an account, and the
ADR 0105 reserve, which bought nothing measurable; moving sessions when
the order changes, since every move costs the session's prompt cache.

## Consequences

- With `soonest-reset`, an account whose week ends first takes the new
  sessions until its five-hour window or its week has no room, then the
  next.
- What decides the account the proxy holds (ADR 0077's plan, ADR 0078's
  rules) is not changed. The same argument applies to the plan's rule 3
  and is left for its own record.
- Placement cannot spend room for which there is no work. Fable's own week
  is spent to 99% by work opened on Fable when its room would otherwise
  expire (ADR 0105 §5), not by placement.

## The checks

`internal/dispatch/meter/binding_placement_test.go` covers the order
under both rules. It checks an account without a five-hour window, a
model's own limit ending first, resets within the hour, a mid-week reset,
a week over since its reading, the order the installation names, room
judged as before, an account never read, the fallback with no room, and
the other rule recorded beside each placement. `cmd/dispatcher`'s
binding test covers the line in `dispatcher account`. `scripts/test.sh`
renders the chart's value.
