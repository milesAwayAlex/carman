# new-leave-at-the-line: An account at its weekly line is used up for the sessions bound to it too

Status: Proposed (2026-12-10). The owner: "can we make the accounts with
99% weekly limit used to be considered used up? i don't really want to
hit the refusals, so compacting as soon as we hit 98 or 99% and stopping
using the account sounds like a safe move. is it hard to build? if it is
don't do it, but if it's easy, nice to have". Amends ADR 0088 (when a
binding moves).

## Context

Where sessions are bound to accounts (ADR 0088), an account whose
seven-day window is at 98% by its last reading, or whose model's own
weekly limit is at 97%, takes no new session. The sessions already bound
to it stay until the API refuses it, or answers it past the limit on
extra usage. A refused session's turn is cut, and is sent again on
another account with its whole prompt written there anew; one answered
on extra usage is paid for apart from the plan. The way a session leaves
an account past a limit with `extraUsage: compact` already exists: a
large session whose harness can be asked stays, the pod's watcher types
/compact, and it moves small; a small one moves at once.

## Decision

**A reading at the line moves the sessions bound there.** With
`egress.model.accounts.leaveFull`, when the last reading of an account
(an answer's headers, or a reading in the dispatcher's log) shows its
week at `weekFull` or past it, the account is used up for every session
bound to it; at `ownFull` of a model's own weekly limit, for that
model's sessions. They leave it as from an account past a limit and
answered on extra usage, by the same path: a large session that can be
asked is kept to be compacted (`leaving`, marked `line`, the watcher's
words saying the account is nearly at its weekly limit), within the same
bounds of requests and time, and moves when it has; a small one, and one
that cannot be asked, moves at once. They are moved when a reading
shows it (an answer of the account's, or the dispatcher's log, looked at
every minute), not only when they next ask.

**Only to an account with room.** A session leaves an account at its line
only for one that does not rest for its model and has room by its
reading (the five-hour window under its ceiling, the week under its
line, the model's own under its line). Where none has, it stays, is
told once (`stays`, `line`), and is not asked to compact for nothing; it
leaves at the next reading after one has room.

**Nothing rests.** The API has refused nothing: the account does not rest,
and nothing is withheld from what its answers say. A line ends when a
reading shows the window under it, or at its reset; a session kept to be
compacted then stays (`stays`: under its line again).

**Recorded and told.** The account is recorded once for each reset as
`full` (in `model.binding`, or `model.binding.would` in shadow), with how
many sessions the limit binds there; the table keeps what was told, so a
meter that takes it up does not tell it again. Where bindings decide and
some session is bound there, the owner is told in a line, as of a rest.
Each session's move is `moved` with `line`.

**Values.** `weekFull` (0.98) and `ownFull` (0.97) are the lines, used
also for new sessions and by the account rules (ADR 0078), as before.
`leaveFull` not set is on where `extraUsage` is `compact`, off
otherwise; set, it is what it says (on without `compact`: every session
moves at once, uncompacted).

## Consequences

- A session no longer reaches the refusal at the end of an account's
  week where another account has room: it moves a little earlier, small
  if it can be compacted.
- Near the end of every account's week there may be nowhere to go: the
  sessions then stay, as before this, and the refusal or extra usage
  comes as before.
- A person's hold of an account at its line (`account hold`, ADR 0078's
  manual mode, for everybody) brings the sessions to it, and the next
  reading moves them off again, as a refusal does after a hold; a hold
  for named agents is above the bindings, and their sessions stay.
- The compaction asked for at the line is paid for within the plan, on
  the account at its line: it brings that account a little further
  toward its limit.
