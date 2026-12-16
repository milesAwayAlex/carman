# new-account-rest-notice: An account resting at a limit is told only when no account has room

Status: Proposed (2026-12-15). The owner, reviewing his notices: yes to
"account alerts only when no account has room". Amends ADR 0096 (when
the owner is told an account rests), ADR 0088 and ADR 0131 (the owner's
line of a rest and of a line); uses ADR 0108's list of the accounts a new
session may be placed on.

## Context

Where sessions are bound to accounts (ADR 0088), the meter records an
account the API refuses for a limit as `rested` in `model.binding`, and
the dispatcher sent the owner a line each time (ADR 0096 left out only a
refusal the usage reading found with no session bound). On one day the
owner got two: account a refused for its five-hour window while accounts
b and c had room. The sessions moved to b and c, which is the bindings
working: nothing for him to do. What he does want to know is when his
sessions have nowhere to go.

## Decision

**The meter judges room on each rest and each line.** On a `rested` and
a `full` (ADR 0131) it says whether a new session of the event's model
still has an account with room by the bindings' rule (ADR 0108's
`placeable` for that model: an account that does not rest for it and has
room by its last reading, or one never read), naming those that have
(`room`), and where none has (`no_room`), which account has room again
first and when (`room_on`, `room_at`): each account's latest rest for the
model and the reset of each window its reading shows at its line (the
five-hour one at the ceiling, the week at `weekFull`, the model's own at
`ownFull`); an account whose blocking reset is not known is not counted,
and with none counted the time is not known.

**Once in a stretch.** The first rest or line that finds no room opens a
stretch for its model, kept in the meter's table (`no_room`) and taken
up from the log by a meter that starts again; a rest or a line in it
names its start (`no_room_since`). The stretch ends when a rest or line
finds room for the model, when an account read has room for it again
(looked at every minute, with the bindings' sweep; an account never read
does not end it, since a meter that starts again knows rests before
readings), or at the first reset it named. Where no account has room for
a session of any model (a shared limit, or every account at its line),
the stretch is every model's: a rest of another model in it is not told
again.

**Told, or withheld with why.** The dispatcher tells the owner of a rest
or a line only when no account has room and the stretch is new, adding
to the line which account has room again first and when. Otherwise the
event is recorded as now and its notice recorded as `notice.withheld`,
with the words it would have had and why (`rest`: "an account still has
room for a new session of MODEL (b, c)", or "no account has had room for
... since T, which was told then"). This replaces ADR 0096's exception
(a reading's refusal with nothing bound), and with it a line is no
longer told for having sessions bound: whoever found the rest, it is the
room that decides.

**Not changed:**

- A rest the API answers past its limit on extra usage (`over`) is told
  as before, room or not: it is paid for apart from the plan, and ADR
  0096 kept it told for that reason. Reversible by one line of
  `notice.Rest`.
- An event of a meter that did not judge room (no `no_room`) is taken as
  ADR 0096 had it.
- Codex's plan is one account and is not in the bindings: its refusal is
  told as today (a session or a run stopped at the plan's limit, ADR
  0067). Nothing here reads or changes it.

## Choices made here, each reversible

- Room is judged for the model the refused request asked on (the brief's
  "the model refused"); for a line of the week, for a session of any
  model. A rest found by the usage reading is judged for the model it
  asked, the cheapest.
- An account never read counts as room, as ADR 0108's list has it: it is
  where the bindings would place a session next.
- A rest found by a request of an agent an account is held for by name
  (ADR 0081) is not judged: that agent's sessions do not move with the
  bindings, so room elsewhere is none of theirs, and the rest is told as
  before.
- The stretch is kept by model: two models with no room are told apart.

## Consequences

- On a day like the one above the owner gets nothing; when the last
  account rests he gets one line saying when the first has room again,
  and nothing more until one has had room.
- `dispatcher notices` shows each rest not told, with why.
- If the dispatcher's message for the first rest of a stretch fails to
  be sent (its store failing), the stretch is spent all the same and the
  rests after it are withheld as told; the failure is in the
  dispatcher's log.
- If the first reset the meter computed is early (a reading's reset moves
  by seconds; a refusal names its own) and no account has room after it
  all the same, the next rest is told again.
